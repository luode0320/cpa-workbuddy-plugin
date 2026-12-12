# MiniMax 渠道 503 auth_unavailable（missing provider baseURL）根因诊断

- 日期：2026-12-12
- 现象：`minimax-flash` 全部请求 503 `auth_unavailable: no auth available (providers=minimax, model=minimax-flash; last upstream error: missing provider baseURL)`；面板 4 个账号全部显示「1 个模型冷却 / 未获授权 / 上游 HTTP 401」。
- 影响面：minimax 名下 4 个登录授权（oauth）账号 100% 不可用；同样波及 config.yaml 里 `openai-compatibility` 下 name=minimax 的 API Key 账号。

## 一、证据链

### 1. 面板与接口实况

- `GET /v0/management/plugins/minimax-provider/accounts`：4 个 oauth 账号 `unavailable=true / status=error`。
- `GET /v0/management/auth-files`：每个账号 `status_message="missing provider baseURL"`，冷却记录 `scope=model, model_key=minimax/MiniMax-M3.1-Flash, reason=unauthorized, http_status=401, retry_at=08:26:25Z`。

### 2. 日志实况

```
[2026-12-12 15:56:23] [config_reload.go:144]     provider updated: minimax (disabled true -> false)
[2026-12-12 15:56:25] [conductor_execution.go:3571] 401 | 3ms | upstream execution failed:
  provider=minimax model=minimax/MiniMax-M3.1-Flash auth=provider=minimax
  auth_file=minimax-oauth-ymV7UPT-wIz3QWC8.json err=missing provider baseURL
```

同一条请求（request_id `39b96e15`，`POST /v1/responses`）在 28ms 内把 4 个账号逐个打失败，随后整池进入冷却。

### 3. 代码定位（宿主 v8.0.32 模块缓存）

- `internal/runtime/executor/openai_compat_executor.go:99-102`：`resolveCredentials` 只从 auth 的 `Attributes["base_url"]` 取值，为空即返回 `statusErr{401, "missing provider baseURL"}`。
- `openai_compat_executor.go:980-989`：`resolveCredentials` 实现，不回落任何默认地址。
- `internal/pluginhost/rpc_client.go:46-58`：插件返回的错误信封被打包成 `rpcError{statusCode}`，401 原样透传给宿主。
- `sdk/cliproxy/auth/conductor_cooldown.go:2118-2127`：`hasUnauthorizedAuthFailure` 只要 `Unavailable && Status==error && 401` 就判为终态未授权。
- `sdk/cliproxy/auth/conductor_cooldown.go:984-1000`：401 的模型级冷却固定 `now.Add(30 * time.Minute)`，不是可重试的短冷却。
- `sdk/cliproxy/auth/conductor_selection.go:606-612`：全部账号终态未授权时，对外只抛 `auth_unavailable` 503。

### 4. 触发条件（三件事同时成立）

1. `config.yaml` 的 `openai-compatibility` 里存在一条 `name: "minimax"` 的原生条目（`base-url: https://api.minimax.cn/v1`）。
2. `sdk/cliproxy/service_executors.go:94-111` 的 `hasNativeOpenAICompatExecutorConfig` 命中该条目 → `service_executors.go:332-341` 判定「保留原生 compat executor」→ `registerOpenAICompatProviderExecutor` 用 `key = "minimax"` 注册原生 executor。
3. 插件 4 个 oauth 凭据文件**都没有 `base_url` 字段**（实测 `base_url_count=0`），但宿主 `executorKeyFromAuth` 对 `a.Provider="minimax"` 一律返回键 `minimax`，于是插件凭据被路由到原生 compat executor，直接 401。

### 5. 为什么此前可用

- 15:39 / 15:47 / 15:49 的三次 config reload 里 minimax 条目都是 `disabled: true`，`hasNativeOpenAICompatExecutorConfig` 因 `compat.Disabled` 跳过它，插件 executor 始终持有 `minimax` 键。
- 15:56:23 该条目被改成 `disabled: false`，注册顺序立即反转，故障开始。

## 二、根因

插件 `minimax-provider` 的 oauth 凭据（Attributes）不带 `base_url`；宿主一旦为同一 provider 名注册了原生 OpenAI-compat executor，`executorKeyFromAuth` 就会把这些凭据路由到该 executor，而它只从 `Attributes["base_url"]` 取地址，取不到即恒报 401 `missing provider baseURL`。401 在宿主语义里是终态未授权，于是「一个配置开关」被放大成「整池账号各冷 30 分钟、对外 503」。

## 三、修复方案（插件侧，已实施）

1. **主修（决定宿主路由）**：`minimax/internal/plugin/auth.go:parseOAuthRecord` 材料化属性时补 `"base_url": oauthAgentOrigin(region)`（cn → `https://agent.minimaxi.com`，intl → `https://agent.minimax.io`）。宿主执行时按 `executorKeyFromAuth` 选 executor，而 `hasNativeOpenAICompatExecutorConfig` 只要看到 `Attributes["base_url"]` 非空就返回 true；补上该属性后同名原生 compat executor 不再被注册，插件 executor 稳定持有 `minimax` 键。注意：该属性只用于路由判定，真实上游 URL 仍由插件按区域拼装为账号网关 mavis Messages 端点。
2. `minimax/internal/plugin/auth.go:resolveCredential`：oauth 类型凭据在没有 `base_url` 时按区域补 `oauthAgentOrigin(entry.Region)`，保证 API Key 侧解析出口同样恒带端点，并为老版本宿主留兜底。
3. `minimax/internal/plugin/executor.go:resolveExecution`：同步在解析出口补一次（防御老版本宿主或其它调用路径），并写明该约束的成因。
4. 回归用例 `TestOAuthRecordCarriesDerivedBaseURL`：无 API Key、无 base_url 属性的 oauth 凭据经 `ParseAuth` 材料化后，属性里必须带账号网关 `base_url`。已实测该用例在撤销 `auth.go` 改动后失败（`base_url = ""`）、恢复后通过。

## 四、未采取/不采取

- **不改宿主**：`missing provider baseURL` 属上游实现，本仓库非范围。
- **不删 config.yaml 的 minimax 原生条目**：用户本轮明确只要求排查根因，且删条目属于生产配置变更。长期修法是让插件凭据恒带 `base_url`（本次修复），而不是依赖该条目永远 `disabled`。
- **不改宿主 401 语义**：插件侧无法把错误名压成非 401（宿主 `rpcError` 只透传 statusCode，401 必然进终态未授权），因此只能从「不让请求落到 compat executor」这一层解决。

## 五、残留风险

- 修复需要发布新版本并热重载插件才能在生产生效；在热重载前，只要 `openai-compatibility` 的 minimax 条目处于启用状态，故障就会复现。
- 已人工清除冷却 2 次，期间真实请求再次触发同样的 401 并重新冷却（现状：4 个账号均为 `reason=unauthorized`，各约 30 分钟），说明冷却清除不解决问题。
- **旧凭据需重新材料化**：`base_url` 写进的是宿主 auth 条目的 Attributes，已存在的 4 个凭据条目不会自动更新。热重载后需通过面板「刷新」或重新导入触发 `ParseAuth`，新属性才会生效。
- **运行时版本未核实**：容器镜像构建于 2026-11-27，本地模块缓存为 v8.0.32，代码语义按 v8.0.32 判读，实际运行版本本次未取得直接证据。

## 六、发布与生产验证（2026-12-12 16:18 - 16:50）

### 6.1 发布链

| 环节 | 结果 |
| --- | --- |
| 代码 commit | `1a19c6c`（0.2.18 首修：ParseAuth + resolveCredential + resolveExecution） |
| 代码 commit | `3de9854`（0.2.19 补修：RefreshAuth 为存量凭据补 base_url） |
| registry commit | `3a5eeb6`（0.2.18）、`3892a97`（0.2.19） |
| CI run | `48951497903`（0.2.18）、`48952866728`（0.2.19），Release job 均 success，darwin/arm64 cancelled 属 allow_partial 常态 |
| 平台产物 | 各 5 个（linux/amd64、linux/arm64、windows/amd64、windows/arm64、darwin/amd64） |
| 生产 install | `POST /v0/management/plugin-store/minimax-provider/install` 均 200 `restart_required=false` |
| 热重载 | 0.2.18：`active_version=0.2.18 retired_version=0.2.17`；0.2.19：`active_version=0.2.19 retired_version=0.2.18` |
| 落盘校验 | `minimax-provider-v0.2.19.so` sha256 `d59da6d7…7091e06` 与本地 release zip 内 `.so` 逐字节一致 |
| 容器 | `RestartCount=0`、`State=running`，未重启 |

### 6.2 生产效果（真实请求证据）

- **401 `missing provider baseURL` 已消除**：全量日志中该错误最后一次出现于 `2026-12-12 16:31:43`（0.2.19 热重载之前），此后任意真实请求、任意账号均未再出现该错误。
- 4 个账号的冷却原因由 `reason=unauthorized / http_status=401` 全部变为 `reason=not_found / http_status=404`，`status_message` 变为上游 HTML 页面原文。**注意：本节当时据此推断「请求已由插件发往账号网关」，该推断已在第七节被推翻**——404 页面归属确认落在 `agent.minimaxi.com`，但更可能是宿主原生 compat executor 按它自己的路径规则发出的请求，而不是插件 executor。
- **通道仍未恢复**：`POST /v1/chat/completions`（model `minimax-flash`）现返回 404，上游返回 hailuoai Next.js 的 404 页面。**订正：此前写的「带 `model_not_found`」没有日志证据**——`docker logs` 中 provider=minimax 的失败记录里 `model_not_found` 计数为 0，该字样属于早期误记，已删除。

### 6.3 0.2.19 才生效的原因（0.2.18 的缺口）

0.2.18 只修了「新解析路径」：`base_url` 只写进 `parseOAuthRecord` 的返回值，而生产 4 个凭据是 0.2.17 及更早版本材料化、属性由宿主持久化的，热重载后属性仍为空。宿主 `internal/watcher/clients.go` 的 `addOrUpdateClientLocked` 按文件内容 sha256 做短路（`auth file unchanged (hash match), skipping reload`），文件不变就不会重新调用 `ParseAuth`；`RefreshAuth` 又把 `req.Attributes` 原样透传，于是存量凭据永远补不上。0.2.19 在 `RefreshAuth` 里对缺失的 `base_url` 按区域补齐，打通了存量凭据的重新材料化路径。

### 6.4 剩余问题（下一轮继续）

- 404 的归属尚未定论：需区分「插件出站 URL 拼接」与「模型 ID 映射到上游 `model_not_found`」两类可能。已取得的关键事实：`TestExecuteOAuthRecordUsesAccountGateway` 证明进入插件后出站 URL 恒为 `https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages`；在生产主机直连该路径返回 401（说明路径存在、缺鉴权），而 `/anthropic/v1/messages`、`/v1/messages`、`/v1/chat/completions` 返回 404 HTML。因此 404 更可能来自模型名到上游 ID 的映射，而非路径拼接。
- `GET /v1/models` 中 provider `minimax` 当前只暴露 `minimax/MiniMax-M3`，插件目录里的 `MiniMax-M3.1-Flash` 未出现在该 provider 下，需与 404 一并核查。
> 本节原结论「404 更可能来自模型名映射」已被第七节实验推翻，保留仅作过程记录。

## 七、404 根因定位与宿主版本核实（2026-12-12 16:50 - 17:00）

### 7.1 归因前提的修正

用户明确：本插件**不使用 api_key**，四个账号都是免费授权（OAuth）账号。据此撤回早前「`resolveExecution` 没有进入 oauth 分支」的断言——它是建立在一个并非事实的前提上的。

已核对的事实与边界：

- 生产凭据文件实测为 `api_key: ""`、`key_type: "oauth"`、`region: "cn"`，且 `executor.go` 正是以 `api_key` 为空作为进入 oauth 分支的触发条件。
- 但宿主内存里的 `AuthAttributes` 无法从外部读取（`auth-files` 管理接口不返回 `attributes`），所以「执行时 `api_key` 属性确实为空」**只能从代码推导，未经观测**。
- 代码层面已排查过会把 `api_key` 塞进 oauth 属性的路径：`ParseAuth` 的 oauth 分支（`parseOAuthRecord`）只写 `region` / `key_type` / `priority` / `base_url`；`RefreshAuth` 只在缺失时补 `base_url`。未发现 oauth 凭据被写入 `api_key` 的实现。


### 7.2 决定性证据（最终结论）：用真实令牌直连插件自己的上游路径返回 200

在生产主机用凭据文件里的真实 `access_token`（只在远端读取，未回显）直连插件本应使用的端点：

```
POST https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages
Authorization: Bearer <真实令牌>
Content-Type: application/json
anthropic-version: 2023-06-01
{"model":"MiniMax-M3","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}
→ 200 {"id":"076c40a7…","type":"message","model":"MiniMax-M3","content":[{"text":"Hi! How can I help you today",...}],"stop_reason":"max_tokens"}
```

结论：**凭据有效、上游路径正确、上游协议也正确**，插件 executor 拼装出的这条请求路径端到端可用。因此生产 404 不可能来自「插件 executor 正常执行并发出请求」，只可能来自请求走了别的路径（原生 compat executor）或插件内部走到了非 oauth 分支。

适用范围：该实验只验证了 `MiniMax-M3` 这一个上游模型 ID。`minimax-flash`、`minimax/MiniMax-M3.1-Flash` 的 `UpstreamID` 由目录动态发现决定，未逐个复验。

### 7.2b 路径对照表（用于确认 404 归属域）

对同一批路径做无鉴权直连对照，按页面标题区分流量落点：

| 目标 | 状态 | 页面标题 |
| --- | --- | --- |
| `agent.minimaxi.com/mavis/api/v1/llm/v1/messages` | 401 | 无（JSON `{"code":401,...}`，路径存在仅缺令牌） |
| `agent.minimaxi.com/anthropic/v1/messages` | 404 | MiniMax Code: 简单指令, 无限可能 |
| `agent.minimaxi.com/v1/chat/completions` | 404 | MiniMax Code: 简单指令, 无限可能 |
| `agent.minimaxi.com/chat/completions` | 404 | **MiniMax Agent**: 简单指令, 无限可能 |
| `api.minimax.cn/anthropic/v1/messages` | 401 | 无（JSON `login fail: Please carry the API secret key in the 'X-Api-Key' field`） |
| `api.minimax.cn/v1/chat/completions` | 401 | 无（JSON） |
| `api.minimax.cn/mavis/api/v1/llm/v1/messages` | 404 | 纯 nginx 默认 404 页 |

结论：生产 404 的页面属于 **MiniMax Code** 站，说明流量落在 `agent.minimaxi.com`（账号网关），而不是 `api.minimax.cn`（开放平台）。这排除了「请求走到开放平台 anthropic 端点」的假设，因为那里会返回 401 JSON。

同时纠正两处旧误判：

1. 早前「`agent.minimaxi.com/anthropic/v1/messages` 与生产报错同源」的对照没有带鉴权头，缺少鉴别力。
2. 上表只能证明「404 来自 `agent.minimaxi.com` 域的某个非 mavis 路径」，**不能**区分是 `/chat/completions` 还是 `/anthropic/v1/messages`——生产日志里的报文在 `<title>` 之前就被截断了（见 7.6），两张 404 页又共用 hailuoai 的 CDN 资源。真正的判定依据是 7.2 的真实令牌 200 实验。

### 7.3 宿主的 executor 抢占（按本地 v8.0.32 源码判读）

- `sdk/cliproxy/service_executors.go:94-138` `hasNativeOpenAICompatExecutorConfig`：只要 `Attributes["base_url"]` 非空就直接返回 true。
- 同文件 `:330-342` 的 `default` 分支：插件声明了同名 executor 候选、但该判定为真时**不会**移除原生 compat executor，而是继续注册 `OpenAICompatExecutor` 到 provider key（`minimax`）。
- `internal/pluginhost/adapters_executors.go:272-278` `providerHasNativeExecutor`：provider 上已有非插件所有 executor 时，插件 executor 被跳过注册。
- `internal/runtime/executor/openai_compat_executor.go:150`：出站 URL 是 `baseURL + "/chat/completions"`，路径段写死。

判定链要分两段，缺一不可：

- **第一段（已证实）**：`Attributes["base_url"]` 非空时该函数立即返回 true，插件 executor 被跳过注册。这是 0.2.18/0.2.19 补的 `base_url` 带来的直接后果。
- **第二段（同样成立，不能只归因于 base_url）**：即便把凭据上的 `base_url` 去掉，config.yaml 里 `name: "minimax"` 的 openai-compatibility 条目仍会命中该函数的 candidates 循环（candidate 来自 `a.Provider` = `minimax`，与 `compat.Name` 相等），函数照样返回 true。

因此正确的表述是：**「provider 名 minimax 既有插件 executor 候选、又被 config.yaml 的原生 compat 条目覆盖」才是根因**；`base_url` 只是让这条判定更早、更无解。两者都必须处理，只去 `base_url` 不会让插件 executor 注册成功。

后果方向一致：原生 compat executor 的出站 URL 是 `baseURL + "/chat/completions"`，落点 `https://agent.minimaxi.com/chat/completions` 实测返回 MiniMax Agent 站 404，与生产现象同类。

### 7.4 已做但无效的实验

- **临时把 config.yaml 里 `name: "minimax"` 的原生 openai-compatibility 条目改为 `disabled: true`**，清冷却后复测仍 404，页面归属仍是 `agent.minimaxi.com`。原因是 `hasNativeOpenAICompatExecutorConfig` 的属性判断在 config 遍历之前返回 true；且日志未出现配置重载，实验未真正落实。配置已还原，md5 `0c9782b7…` 与备份一致。
- **重新上传凭据触发 `ParseAuth`**（用 `probe_marker` 制造哈希变化）：文件确实被改写（393 字节）、宿主记录了 `auth file changed (WRITE)`，但请求仍 404；随后已清除标记并恢复原文（标记计数 0）。

### 7.5 生产宿主版本复核（已完成）

生产宿主版本：`/CLIProxyAPI/CLIProxyAPI --version` → `a372e61`，BuiltAt `2026-11-27T13:47:56Z`。已拉取该 commit 的 `sdk/cliproxy/service_executors.go` 原文逐段比对：

- `hasNativeOpenAICompatExecutorConfig` 与 v8.0.32 **完全一致**：`Attributes["base_url"]` 非空即返回 true，判断在所有 config 遍历之前。
- `default` 分支与 v8.0.32 **完全一致**：`HasExecutorCandidateProvider(providerKey) && !hasNativeOpenAICompatExecutorConfig(...)` 才 `unregisterOpenAICompatExecutor` 并返回；否则仍走 `registerOpenAICompatProviderExecutor`。
- 差异仅在同 commit 引入了 `registerExecutor` 封装与 `copilot` 分支，与 minimax 路径无关。

结论：可以按本 commit 的语义判定根因，无需再怀疑版本差异。

### 7.6 仍缺的一环（未能取证）

生产 404 响应体的日志展示被宿主截断，只保留到 `<title>` 之前（`...prod-w...`），因此**无法**从生产报文取得页面标题，也就无法用「MiniMax Code / MiniMax Agent」区分复核。可复核的旁证有两条：

1. 宿主的出站路径由 `openai_compat_executor.go` 写死为 baseURL + `/chat/completions`；若凭据带 `base_url=https://agent.minimaxi.com`，落点正好是实测会 404 的 `/chat/completions`。
2. 若请求真由插件 executor 发出，落点应是 `/mavis/api/v1/llm/v1/messages`，该路径实测返回 401 结构化 JSON，与观察到的 404 HTML 不符。

因此根因方向（宿主原生 compat executor 抢占）证据充分，但仍属强推断，未取得直接报文级证据。

### 7.7 实施前的约束（重要）

- **不能直接删除 config.yaml 中 `name: "minimax"` 的 openai-compatibility 条目**：它挂着一个 `sk-cp-…` 的付费 Key，属于另一条独立能力，删除会牵动别的调用方。
- **该条目与 M4 别名的关系尚未证实**。实测 `/v1/models` 中对外暴露的 `minimax` 归属 `traework-provider`、`minimax-m4` 归属 `workbuddy-provider`，都不来自这条 compat 条目；`MiniMax-M4` 这个名字当前完全不出现。因此「删条目会丢 M4」这一说法**没有证据支撑，已撤回**。真正要确认的是这条 compat 条目当前对外贡献了哪些模型名。
- 「让 `hasNativeOpenAICompatExecutorConfig` 返回 false」必须同时处理两段判定（凭据属性 + 条目名匹配），单独去 `base_url` 无效（见 7.3）。
- 任何需要重启 `cli-proxy-api` 容器才能验证的方案，必须取得当轮明确确认（默认授权只覆盖热重载，不覆盖重启）。

### 7.8 结论与下一步

**强推断（尚未取得报文级直接证据）**：宿主为 provider `minimax` 保留了原生 openai-compatibility executor，请求没有进入插件的 oauth 执行路径。0.2.18/0.2.19 修的 401 是同一处冲突的另一面（原生 executor 缺少 `base_url` 时会直接以 401 失败），补上 `base_url` 后错误形态变成 404，但通道仍由原生 executor 承载。

为什么只能说强推断，而不是已锁定：

- 已确证的部分：凭据有效、插件自己的上游端点用真实令牌返回 200、宿主会把 `minimax` 绑到 `OpenAICompatExecutor`（源码语义在生产 commit `a372e61` 上逐段核对一致）。
- 未确证的部分：生产 release 构建把 `debugTrace` 编译成空实现，无法直接观测插件 executor 是否被调用；`auth-files` 管理接口也不返回 `attributes`，无法读取宿主内存里的 `AuthAttributes`。因此「插件 executor 被执行但内部走了错误分支」这一竞争假设无法从外部排除（代码层面已排查：`ParseAuth` 的 oauth 分支不写 `api_key`，`RefreshAuth` 只补 `base_url`）。


下一步有两条互斥路线，都需要用户决策：

1. **改宿主侧配置**：把 `minimax` 这条 openai-compatibility 条目改名或停用，让插件 executor 接管 provider `minimax`。代价是这条付费 Key 的调用入口要另作安排，且需要重启容器才生效。
2. **改插件侧设计**：不再与 `minimax` 这个 provider 名撞车（例如改用独立 provider 名），让插件 executor 天然不与原生条目冲突。代价是客户端模型名/前缀要跟着调整，并且要发新版本。


