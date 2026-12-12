# minimax 存量 OAuth 凭据 provider 名迁移 - 测试记录

- 日期：2026-12-12
- 版本：0.2.21（随 0.2.22 一并发布上线）
- 关联需求：`doc/2-需求/2026-12-12_190000_minimax provider名与原生条目撞车解耦需求.md`
- 关联前序测试：`doc/5-tests/2026-12-12_192000_minimax provider名解耦_测试记录.md`

## 一、问题现象

0.2.20 把 `ProviderID` 改成 `minimax-oauth` 并热重载生效后：

- 管理面板「认证文件」里 4 个 OAuth 账号仍在，但「排除模型 / 模型别名」显示「尚未配置」。
- `GET /v1/models` 共 55 个 ID，无任何 MiniMax OAuth 模型。
- `POST /v1/chat/completions` 传 `minimax/MiniMax-M3`、`minimax/MiniMax-M3.1-Flash`、`MiniMax-M3` 均返回
  HTTP 400 `unknown provider for model`。
- `GET /v8/management/routing/model-definitions/minimax-oauth` → `{"error":"unknown channel"}`。
- 插件面板本身正常：`version=0.2.20 prefix=minimax total=4`，4 账号 `status=active`，`test.ok=true`。

## 二、根因（宿主 v8.1.17 源码实证）

| 环节 | 源码位置 | 结论 |
| --- | --- | --- |
| 凭据文件解析入口 | `internal/watcher/synthesizer/file.go` `synthesizeFileAuths` | 只按文件 `metadata["type"]` 决定 provider，再调 `ParseAuths` |
| 插件标识符匹配 | `internal/pluginhost/auth_provider.go` `authProviderEntry` / `recordAuthProviderForTarget` | 按 Identifier / Identifiers / AuthEntries 匹配 |
| 模型注册 | `internal/pluginhost/adapters.go` `ModelsForAuth` + `authModelProviderMatches` | 用 `normalizeProviderID(auth.Provider)` 匹配插件标识符 |
| executor 候选 | `sdk/cliproxy/service_executors.go` `HasExecutorCandidateProvider` | 按 executor identifier + credential providers 匹配 |
| 落盘覆盖 type | `internal/pluginhost/auth_provider.go` `mergedStorageJSON` | 回写插件凭据时 `out["type"] = provider` |

**因果链**：存量 4 个凭据文件的 `type` 仍是旧名 `minimax`，而插件标识符已是 `minimax-oauth`。
热重载只对宿主内存里已有的 auth 对象重新注册 executor 与模型，**不会重新解析磁盘凭据文件**，
于是 `ModelsForAuth` 匹配失败 → 不注册模型；候选 provider 判定同样失败 → 请求不路由到插件
executor。面板仍显示账号，是因为 `ListAuthFiles` 只读 auth 对象本身。

**生产旁证**：5 个账号中唯一 `type` 已是 `minimax-oauth` 的
`minimax-oauth-kTnOvDgXmwm7ruf6.json` 能正常进插件，其余 4 个旧名账号全部缺席。

## 三、修复

新增 `minimax/internal/plugin/auth_migrate.go`，在注册生命周期末尾**后台**把旧 provider 名的
凭据迁移到当前 `ProviderID`：

- 只替换 `type` 一个字段，`access_token` / `refresh_token` / `id` / `label` / `region` /
  `disabled` 等原样保留。
- 走宿主 `host.auth.save` 回调而非直接写盘：宿主 `saveAuthFile` → `buildAuthsFromFileData`
  （重新 `ParseAuths`）→ `os.WriteFile` → `upsertAuthRecordsForPath`（同路径旧 auth 先
  `Remove` 再 `Register`）→ `postAuthPersistHook` → `handleAuthUpdate` 重新注册模型与
  executor。这是唯一不需要重启容器就能让改名生效的正规通道。
- 后台 goroutine 执行：该回调会再次进入本插件解析，同步执行等于在宿主等待 `plugin.register`
  返回时反向回调宿主持锁路径。
- 幂等；不触碰其他插件凭据、`runtime_only` 条目、无绝对路径条目；单个文件损坏只记调试日志。

## 四、单元测试

```
cd minimax && go test ./... 
```

新增 4 个用例，全部通过：

| 用例 | 断言 |
| --- | --- |
| `TestMigrateLegacyAuthProviderRewritesTypeOnly` | type 改为 `minimax-oauth`；id/label/access_token/refresh_token/expires_at/region/key_type/disabled 全部不变；保存恰好 1 次 |
| `TestMigrateLegacyAuthProviderIsIdempotent` | 已是当前 ProviderID 时保存 0 次，文件不变 |
| `TestMigrateLegacyAuthProviderLeavesForeignRecordsAlone` | codex 凭据、runtime_only 条目、相对路径条目均不改写，保存 0 次 |
| `TestMigrateLegacyAuthProviderSkipsMalformedFile` | 非法 JSON 跳过且不中断整轮；同批合法文件仍被迁移，保存 1 次 |

全量结果：

```
ok  minimax/internal/catalog          0.039s
ok  minimax/internal/config           0.023s
ok  minimax/internal/errclass         0.016s
ok  minimax/internal/plugin          14.835s
ok  minimax/internal/protocol         0.029s
```

## 五、生产验证（未重启容器）

发布：0.2.21 提交 `052f6f8`；因 tag 重推期间被并发取消，实际随 0.2.22（`46dcbc3`，包含本修复）
上线。registry 已指向 0.2.22，5 平台资产可下载。

部署与热重载证据：

```
pluginhost: plugin hot reloaded plugin_id=minimax-provider active_version=0.2.22 retired_version=0.2.20
docker inspect -> restarts=0 status=running
```

迁移生效证据（宿主记录 5 次 WRITE 事件，5 个文件 type 全部改新）：

```
events.go:192 auth file changed (WRITE): minimax-oauth-1cXbUp13SuB4Cq9X.json, processing incrementally
events.go:192 auth file changed (WRITE): minimax-oauth-gM-iu5wx7HZyw9ir.json, processing incrementally
events.go:192 auth file changed (WRITE): minimax-oauth-lmNZW_kt0JNsvSL0.json, processing incrementally
events.go:192 auth file changed (WRITE): minimax-oauth-ymV7UPT-wIz3QWC8.json, processing incrementally

minimax-oauth-1cXbUp13SuB4Cq9X.json -> "type":"minimax-oauth"
minimax-oauth-gM-iu5wx7HZyw9ir.json -> "type":"minimax-oauth"
minimax-oauth-kTnOvDgXmwm7ruf6.json -> "type":"minimax-oauth"
minimax-oauth-lmNZW_kt0JNsvSL0.json -> "type":"minimax-oauth"
minimax-oauth-ymV7UPT-wIz3QWC8.json -> "type":"minimax-oauth"
```

模型注册（修复前无任何 OAuth 模型）：

```
GET /v1/models -> total 55
minimax-ish: ['minimax/MiniMax-M3', 'minimax/MiniMax-M3.1-Flash', 'minimax', 'minimax-m4']
```

真实推理（修复前 HTTP 400 unknown provider for model）：

```
minimax/MiniMax-M3          HTTP 200 content= '可用'
minimax/MiniMax-M3.1-Flash  HTTP 200 content= '可用'
```

插件面板与路由通道：

```
GET /v8/management/routing/model-definitions/minimax-oauth -> 200（修复前 {"error":"unknown channel"}）

accounts -> version=0.2.22 total=5 summary.oauth=5 summary.cn=5
  19a44e9e6752de30  inference=true  models=['MiniMax-M3','MiniMax-M3.1-Flash']
  ed9b3059c244feb9  inference=true  models=['MiniMax-M3','MiniMax-M3.1-Flash']
  27bd84365202ebd1  inference=true  models=['MiniMax-M3','MiniMax-M3.1-Flash']
  f7d8c0cefe26ee88  inference=true  models=['MiniMax-M3','MiniMax-M3.1-Flash']
  a0caaf732b2d3917  inference=true  models=['MiniMax-M3','MiniMax-M3.1-Flash']
```

## 六、边界确认

- 原生 `openai-compatibility` 的 `name: "minimax"` 条目（`base-url: "https://api.minimax.cn/v1"`，
  `alias: "minimax"` / `name: "MiniMax-M4"`，付费 `sk-cp-…` Key）**一字未改**，仍在生效配置中。
- 本插件不实现付费 Key 能力，不声明 `minimax` 标识符，因此不会把付费 Key 通道抢进插件。
- 容器全程 `restarts=0`，未重启。

## 七、遗留

- `darwin_arm64` 资产在本插件 0.2.22 中缺失，与 doubao 1.1.0 情况一致，属既有已知项，不影响
  生产（生产为 linux/amd64）。
- 0.2.21 的 GitHub Release 因 tag 重推期间被并发取消而资产为空；其内容已包含在 0.2.22 中。
