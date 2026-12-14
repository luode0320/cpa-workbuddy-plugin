# opencode-provider 1.0.16 发布与 HTTP 499 误报修复 · 生产验收记录

- 时间：2026-12-14 21:00（CST）
- 插件：`opencode-provider`（OpenCode Go / Go Plus provider）
- 版本：1.0.15 → **1.0.16**
- 结论：修复已发布、热重载生效、生产行为验收通过；容器未重启。

## 一、缺陷与根因

tracker 曾把 opencode 的正常完成请求记为 `failed=true / failure_status=499`。

根因在插件流式收尾顺序：`opencode/executor_stream.go` 原顺序为「先同步落盘用量，再关闭下游流」。用量快照落盘实测约 62ms，期间下游流保持打开；客户端在收到 `response.completed` 后立即断开，关闭动作落入客户端取消后的请求上下文，宿主因此判定为 499。对照组 minimax 同类路径空窗约 1ms，记为成功。

定性：**CPA tracker 统计误报**，上游与客户端两侧均视为成功；不是 opencode 上游不可用。

## 二、修复内容

- `opencode/executor_stream.go`：调换收尾顺序 —— 先 `pluginabi.MethodHostStreamClose`（约第 236 行）关闭下游流，再 `commitUsage`（约第 241 行）落盘用量；加中文注释说明顺序不可颠倒。
- 未采用「忽略所有 downstream closed 错误」的宽泛忽略，避免掩盖真实流中断。
- `opencode/executor_stream_test.go`（新增 100 行）：断言下游关闭到达宿主时 usage 事件数为 0，流结束后恰好 1 条。
- 版本文件：`opencode/VERSION` = 1.0.16、`opencode/version.go` `var version = "1.0.16"`（顺带修正此前 version.go 落后于 VERSION 的历史不一致）、`opencode/CHANGELOG.md` 新增 1.0.16 章节。

## 三、本地门禁

- `python scripts/cgo-shim-build.py opencode`：build / vet / test 三段全绿。
- 变异验证：临时把 `commitUsage` 移到关闭之前，测试立即失败
  `usage was committed before the downstream close: 1 event(s) already recorded`；恢复后重新全绿 —— 证明该测试能捕获旧顺序。
- 5 个改动文件换行均为 LF。

## 四、发布链路

| 环节 | 结果 |
|---|---|
| 代码提交 | `9e3779d` fix(opencode): 流式收尾改为先关下游流再落盘用量（5 文件 +146/−4） |
| 推送 | `98aef92..9e3779d`，HEAD 与 `origin/main` 一致 |
| CI dispatch | `plugin=opencode-provider version=1.0.16 allow_partial=true`，run `49262843741` |
| CI 结果 | 顶层 `cancelled`（darwin/arm64 被 cancel，属 allow_partial 常态）；`Test (opencode)` success；linux/amd64、linux/arm64、windows/amd64、windows/arm64、darwin/amd64 go-cross 均 success |
| Release | tag `opencode-provider-v1.0.16`，id `481452671`，6 assets（checksums.txt + 5 zip） |
| 资产校验 | 5/5 `sha256sum -c` OK；下载均 HTTP=200，size 与 API 元数据一致 |
| registry | `python scripts/publish-assets.py opencode-provider 1.0.16 --allow-missing`（sha256/size 本地计算，未走 GitHub API，规避未认证限流）；`validate-registry.py` → `OK registry.json: 19 plugin(s), schema_version=2` |
| registry 提交 | `c06b61c`（66 插入 / 14 删除，仅动 opencode 条目），推送 `986e530..c06b61c` |

远端 raw 回读（只扫顶层版本与 artifacts，不扫历史 `versions[]`）：

```
REMOTE_VERSION 1.0.16
ARTIFACTS 5
HAS_VERSIONS True
VERSIONS ['1.0.16']
STALE_URLS []
PLATFORMS ['linux/amd64','linux/arm64','darwin/amd64','windows/amd64','windows/arm64']
```

## 五、生产热重载（未重启容器）

install 前启用态：`configured/registered/enabled/effective_enabled` 全 true，path 指向 `opencode-provider-v1.0.15.so`（属启用组，必须验 hot reload）。

关键处置：首次用 `?version=1.0.16` 直接 install 返回
`{"error":"plugin_manifest_invalid","message":"direct plugin version \"1.0.16\" not found"}`。
排查确认宿主进程内 registry 视图仍是 1.0.15，而**宿主侧 curl 同一 raw URL 已拿到 1.0.16**。宿主源码 `internal/api/handlers/management/plugin_store.go` 提供 `pluginStoreForceRefresh`，读 `refresh` 查询参数。加上 `&refresh=true` 后：

```
{"status":"installed", ..., "version":"1.0.16",
 "path":"plugins/linux/amd64/opencode-provider-v1.0.16.so",
 "plugins_enabled":true, "restart_required":false}
```

热重载证据：

```
[2026-12-14 20:55:31] pluginhost: plugin hot reloaded plugin_id=opencode-provider
 active_version=1.0.16 retired_version=1.0.15
 active_path=plugins/linux/amd64/opencode-provider-v1.0.16.so
```

- 回读 `/v0/management/plugins`：path=`opencode-provider-v1.0.16.so`，四项启用态全 true。
- 容器：`RestartCount=0`、`StartedAt=2026-12-14T00:30:42.370258504Z` 未变 —— **未重启**。
- 落盘二进制核对：容器内 `opencode-provider-v1.0.16.so` sha256 `a4f6f896aece363f8e903453b0d5fb7eb72964806983671880b0f69c381b43d1`，与 release zip `opencode-provider_1.0.16_linux_amd64.zip` 内 `opencode-provider.so`（16,430,304 字节）**逐字节一致**。

## 六、生产行为验收（499 复现）

复现口径：`POST /v1/responses`、`stream=true`、收到 `response.completed` 后立即 `SO_LINGER=0` 硬断（复现原 499 触发方式）。为不把管理密钥暴露在进程参数，脚本改为从环境变量取网关 key。

本次结果：

```
POST_1_0_16_abort saw_completed= True elapsed_ms= 2748 bytes= 7637
```

tracker 对应记录（`/v0/resource/plugins/workbuddy-token-usage/requests?limit=500`，数据结构为 `items`）：

```
{"time":"2026-12-14T12:57:42.61351573Z","model":"deepseek-v4.1-flash","alias":"deepseek-flash",
 "failed":false,"failure_status":0,"input_tokens":32,"output_tokens":27}
```

即同款硬断场景由修复前的 `failed=true / 499` 变为 `failed=false / 0`。

窗口核对（热重载时刻 12:55:31 UTC 为界）：

```
OPENCODE_ROWS 332   FAILED 16
FAILED_AFTER_RELOAD 0
OLDEST_FAIL 2026-12-14T10:52:12.981555624Z
NEWEST_FAIL 2026-12-14T10:57:35.571444608Z
STATUS_SET [499]
NEWEST_ROW {"time":"...12:57:57.257531244Z","failed":false,"failure_status":0}
```

结论（已被 21:00 的 24h 全窗口复核更正，见第六之二节）：该 500 条窗口内 16 条 499 均早于热重载；但混合过滤掩盖了 provider id 差异，且核对时刻之后又出现 1 条 499，故**不得据此宣称「热重载后 0 条失败」**。

## 六之二、24h 全窗口分通道复核（更正上节口径）

上节结论是 12:58 UTC 的即时核对。其后出现新的 499，且 opencode 在 tracker 中实际是**两个 provider id**，用「provider 含 opencode」混合过滤会掩盖差异。按 24h 全量（12,762 条，500/页分页）重算：

| provider id | 24h 条数 | 失败 | 其中 499 | 说明 |
|---|---|---|---|---|
| minimax-oauth | 8118 | 189 | 114 | |
| workbuddy-provider | 3011 | 11 | 5 | |
| deveco-provider | 709 | 338 | 11 | |
| openai-compatible-opencode1 | 270 | 1 | 1 | api-key 通道 |
| opencode-provider | 222 | 181 | 181 | **OAuth 通道，08:53–10:57 UTC 后零流量** |
| doubao-provider | 136 | 37 | 7 | |
| lobster-provider | 113 | 3 | 0 | |
| openai-compatible-opencode2 | 111 | 0 | 0 | api-key 通道 |
| traework-provider | 88 | 1 | 0 | |

### 关键更正

1. **81.5% 的失败率属于 `opencode-provider`（OAuth 通道，两个 gmail 凭据）**，集中 08:53:29–10:57:35 UTC（222 条里 181 条 499）。该通道 10:57:35 之后**完全没有流量**；19:01:31（本地）两个凭据被 CREATE 重建后也未再承流。因此**本次修复无法在该通道上取得行为验证**。
2. **修复后仍有 1 条 499**：`sequence 227913 / 13:00:46 UTC / openai-compatible-opencode1 / output_tokens=1 / ttft_ns=910858587（911ms）/ generation_ns=1702837（1.7ms）` —— 流刚建立就被下游切断的真实取消，属语义正确的 499，不是误报形态。
3. **误报形态的判据已由数据支撑**：修复前 181 条 499 中 **168 条 output_tokens > 60**（样本 2103 / 1355 / 208 tokens）、median TTFT 3.4s，属长响应生成完毕后客户端才断开；修复后唯一 499 的 output_tokens = 1。**「完整响应后断开被误记为失败」这一形态在修复后未再出现。**

### 尚未验证（不得宣称全绿）

- OAuth 通道当前零流量，修复对它是否有效，只能等该通道恢复承流后再取证据。
- `opencode1` / `opencode2` 两条 api-key 通道修复前本就是 0–1 次失败，样本不足以证明改善幅度。
- 会话正在持续监控中，后续新增 499 需按「output_tokens 是否远大于 1」区分误报与真实取消。

## 七、未闭环与说明

- tracker 窗口仅最近 500 条（24h 全量 `total` 已上万），「热重载后 0 失败」的口径限于该窗口；更长时间的自然流量成功率需后续复看。
- `darwin/arm64` 本版缺失（runner 长期排队，`allow_partial` 已知取舍），registry 未保留该平台槽位，避免指向不存在 URL。macOS arm64 用户需等后续版本补回。
- 复现验收为人工单次构造流量，不是自然流量统计。
