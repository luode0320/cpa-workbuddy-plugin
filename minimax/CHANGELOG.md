# Changelog

## 0.2.17 (2026-12-12)

### Fix - 终结态判定补齐输出协议兜底与两处边界误判

- 背景：0.2.16 已修复 oauth 账号 Messages 上游 + openai 客户端的流式尾误报并完成生产验收；本版按建议卡字面口径收口，不改变已验证的生产路径。
- 改动：
  1. 终结观测 `terminalTap` 改为「上游路由协议 + 输出协议」双轨：已知上游协议为唯一权威判据（Messages 认 `message_stop`、Chat Completions 认 `[DONE]` 或非空 `finish_reason`、Responses 认 `response.completed`/`response.incomplete`）；仅当上游协议未知时才按客户端输出协议兜底，输出协议不得压过上游事实。
  2. 修复空 `finish_reason` 被误判为终结：`"finish_reason":""` 不再算终结事件，只认非空取值。
  3. 修复无换行终结尾行漏判：上游发出终结事件后直接关流且尾行不带换行时，收流前补扫一次缓冲区。
- 回归：新增 `TestMessagesUpstreamTerminalAcrossOutputFormats`，覆盖 Messages 上游 + openai/claude/openai-response 三种输出协议干净收口与无换行尾行；新增 `TestTerminalByProtocol`、`TestTerminalTapFlushUnterminatedLine`、`TestTerminalTapKnownRouteIsAuthoritative`、`TestTerminalTapUnknownRouteUsesOutputFallback` 覆盖协议判据、空 `finish_reason`、尾行 flush 与兜底边界。
- 边界：真实断流（无终结事件）仍按上游故障收口，不洗成成功；非 oauth 的 API Key 账号不受影响。

## 0.2.16 (2026-12-12)

### Fix - oauth 账号 openai 流式请求仍报 "Chat Completions stream ended before a terminal state"

- 现象：0.2.15 上线后生产真机验收 `minimax/MiniMax-M3.1-Flash` 流式请求，客户端在正常输出
  `message_delta(stop_reason=end_turn)` 与 `message_stop` 之后，尾部仍被追加
  `Chat Completions stream ended before a terminal state`，插件不可用。
- 根因：`resolveExecution` 的 oauth 分支只把 `baseURL` 换成账号网关、`EndpointPath` 换成 mavis
  `/messages`，却没有把 `route.Protocol` 从 `RouteChatCompletions` 同步切成 `RouteMessages`。
  openai 输入优先选中 chat-completions 路由，请求体按 OpenAI 协议构造、发给 Anthropic Messages
  端点；上游返回 Messages SSE 却由 chat-completions 转换器解析，`terminalTap` 又按客户端输出
  协议 openai 匹配 `[DONE]`/`finish_reason`、看不到 `message_stop`，最终把完整收尾误判成断流。
- 修复：
  1. `resolveExecution` 的 oauth 分支同步设置 `route.Protocol = catalog.RouteMessages`，让请求构造、
     鉴权头、流式/非流式转换器统一按 Messages 上游处理，再由 apix 转回客户端协议。
  2. `terminalTap` 改为按实际上游协议判定（`newTerminalTap(res.route.Protocol)`）：Messages 匹配
     `message_stop`，Chat Completions 匹配 `[DONE]`/`finish_reason`，Responses 匹配
     `response.completed`/`response.incomplete`；终结事件由上游发出，不再按客户端输出协议误判。
- 边界：非 oauth 的 API Key 账号不受影响，仍按目录路由协议处理；真实断流（无终结事件）仍按上游
  故障收口，不被洗成成功。
- 新增用例：`TestOAuthOpenAIStreamUsesMessagesProtocol`，覆盖 oauth 账号 + openai 输入 + stream 的
  生产故障组合，断言上游 URL、Bearer、`anthropic-version`、Messages 请求体与干净流尾。

## 0.2.15 (2026-12-12)

### Fix - 0.2.14 对流式收尾的误补偿（客户端完整答案后追加一条上游错误）

- 现象：0.2.14 上线后，真实流式请求在正常输出之后仍追加
  `Chat Completions stream ended before a terminal state`；日志出现
  `upstream execution failed ... err=Chat Completions stream ended before a terminal state`，
  该账号被宿主按默认分支冷却。
- 根因：授权账号走 Anthropic Messages 路由，上游以 `message_stop` 收尾后直接关闭、
  不发 `[DONE]`。插件侧的 `protocol.stream` 依赖 SSE 解码器输出帧，而 apix 的
  `publicStreamConverter.Finish` 在返回错误时用 `frame(events, err == nil)` 组装收尾帧，
  事件被写进永不关闭的缓冲；cpa 的 Chat 输出分支因此收不到 `message_stop`，
  于是 `Finish()` 报「缺终结态」，宿主判定失败并冷却账号。`message_stop` 与报错同时出现
  是这两个缺陷叠加的结果。
- 修复：`pumpStreamContext` 新增原生终结观测器 `terminalTap`，直接看上游原始字节，
  判定客户端协议要求的终结事件（messages 的 `message_stop`、openai 的 `[DONE]` /
  `finish_reason`、responses 的 `response.completed` / `response.incomplete`）是否已到达。
  到达时本次交换按正常收口：不追加错误，不把账号判成上游故障。
- 边界：没有观测到终结事件时保持 0.2.14 的判定，断流仍按上游过载 / 可重试归类，
  真实断流不会被洗成成功。
- 新增用例：`TestExecuteStreamTerminalEventClosesCleanWithoutDone`（终结事件后无 `[DONE]`
  必须干净关闭）、`TestExecuteStreamTerminalMissingStillFails`（缺终结事件仍须失败收口）。

## 0.2.14 (2026-12-12)

### Fix - 上游限流 / 短时断流被放大成整 provider 不可用（全部请求 503）

- 现象：`minimax/MiniMax-M3.1-Flash` 连续失败，连发 8 次非流式请求全部返回
  `auth_unavailable: no auth available (providers=minimax ... last upstream error: Chat Completions
  stream ended before a terminal state)`，日志显示 4 个账号在 3 秒内依次各失败一次后被全部冷却。
- 根因：流式路径里上游返回 HTTP 200 却没给出终结事件（短时断流 / 限流），插件只把一条纯文本
  错误写给下游，既没有状态码也没有可重试语义；宿主 CPA 对「无状态」失败走默认分支做冷却，
  于是一次上游抖动就被放大成整个 provider 进入冷却。非流式路径同样缺 `Retryable` / `HTTPStatus`。
- 修复（①流式）：`pumpStreamContext` 在终结阶段保留错误分类，新增
  `errclass.StreamTerminatedUpstream`：上游 200 提前结束、且还没有任何事件发往客户端时，
  归类为「上游过载 / 可重试」并带 HTTP 503，让宿主换号重试而不是冷却账号；
  已经发过事件的半截流保持原分类，避免重复投递（§7）。新增 `streamLimits.endsShort()`
  以开流时刻判定短时断流窗口（30s），并记录 `emittedAny` 决定能否重试。
- 修复（②非流式）：`handleExecute` 里上游状态 < 400 但响应体无法转成客户端协议时，
  同样补 503 与可重试语义。
- 新增用例：`TestExecuteStreamShortDropClosesAsOverload`（断流必须以错误收口）、
  `TestExecuteStreamCompleteClosesClean`（带终结事件的完整流不得被误判为过载），
  既有 `TestExecuteStreamEOFWithoutTerminalFails` / `TestExecuteStreamCloseAfterFinishFlushesTerminal` 保持通过。

## 0.2.13 (2026-12-12)

### Fix - 面板时间字段缺少时区标注，令牌到期被误读成"已过期"

- 根因：后端 `token_expires_at` / `quota.fetched_at` / `modtime` 一律返回 UTC（RFC3339 带 Z），
  面板 `fmtTime` 虽已走 `toLocaleString` 换算本地时区，但界面上没有任何时区标注，
  北京用户看到 `2026/12/12 07:17:44` 会与 UTC 原值 `2026-12-11T23:17:44Z` 混淆，
  误判为"到期时间已过去、账号却仍 active"（2026-12-12 02:41 实测，实际还剩 4h36m）。
- 修复：`fmtTime` 保持本地时区渲染，并在括号内补出 UTC 原值，例如
  `2026/12/12 07:17:44（2026-12-11 23:17:44 UTC）`；覆盖令牌到期、订阅到期、额度刷新时间与页面更新时间。
- 后端返回契约不变（仍为 UTC RFC3339），只在渲染层补标注。
- 新增用例：`TestPanelTimeRendersLocalZoneWithUTCNote` 锁住渲染约束，
  `TestPanelTimeFormatterOutput` 用 Node 实跑面板 `fmtTime` 断言输出形态与空/非法输入。
## 0.2.12 (2026-12-12)

### Test - 补齐授权账号令牌续期重试的用例覆盖

- 0.2.11 只在实现里给出 401/403 续期重试，没有任何用例保护；本次补 `oauth_retry_test.go`：
  `TestExecuteOAuthRenewsRejectedToken` 锁定「403 → 续期 → 用新令牌重发一次并成功」，
  `TestExecuteOAuthRenewFailureKeepsRejectedStatus` 锁定「续期被拒不再用同一令牌重发、直接交给宿主熔断」，
  `TestOAuthTokenStubSplitsRenewAndInference` 锁定测试桩把续期端点与推理端点分开计数。
- 测试隔离：续期去重缓存按凭据 ID 全局共享，续期失败用例改用独立凭据 ID，
  避免命中上一条用例缓存导致「没有真实重试」的假通过。
- 无代码行为改动，仅新增用例。

## 0.2.11 (2026-12-12)

### Fix - 授权账号（OAuth 登录）无法推理，请求全部失败

- 根因：`resolveExecution` 只从 `AuthAttributes["api_key"]` 取密钥，而登录授权账号没有该属性，
  一律被判 `selected auth has no api key`，宿主随即 failover 到其它 provider，
  表现为 `/v1/models` 能看到 `minimax/MiniMax-M3.1-Flash` 但所有请求都失败。
- 凭据来源：改为在无 `api_key` 时从宿主下发的 `StorageJSON`（凭据文件原文）读取 `access_token`，
  并把这次执行标记为授权账号执行。
- 上游端点：授权账号推理固定走账号网关的 Anthropic 兼容端点
  `https://agent.minimaxi.{com,io}/mavis/api/v1/llm/v1/messages`（该网关的
  `/chat/completions` 实测返回 503 `direct_route_not_configured`），鉴权用
  `Authorization: Bearer <access_token>` + `anthropic-version`；计数走同路径 `/count_tokens`。
- 令牌续期：非流式、流式、`count_tokens` 三条路径在上游返回 401/403 时先续期一次再重发，
  续期失败才提示重新授权。
- 目录兜底：插件在无 API Key 的空闲状态不装载动态目录，此前授权账号会再被判
  `model not in routable catalog`；现在仅对带 `access_token` 的记录用配置快照解析内置模型。
  API Key 记录在空闲态仍然不触达上游（`TestKeylessIdleBlocksUpstreamOperations` 保持不变）。
- 凭据解析：`resolveCredential` 不再用空 key 去匹配已配置的键，避免授权账号拿到别的账号区域或 base-url。
- 测试：新增 `TestOAuthAuthRecordFromStorage`、`TestExecuteOAuthRecordUsesAccountGateway`（锁定端点与 Bearer）、
  `TestExecuteOAuthRecordWithoutStorageFails`（无令牌仍按授权失败且不触达上游）。

## 0.2.10 (2026-12-12)

### Fix - 面板快照落盘的两处边界缺陷

- 后台刷新任务遍历被取消时改为 break 而非直接返回：账号数增长到单轮超时后，
  已取回的数据仍会落盘，避免快照长期写不进磁盘。
- 落盘合并新增宿主账号清单剔除：宿主已删除的账号不再被保留，
  避免热重载后旧实例把已删账号写回 sidecar。
- 测试：新增 `TestBuildDashboardReadsQuotaFromDisk`，锁定「打开面板直接读持久化数据」
  这条核心路径（此前无任何用例经过 `buildDashboard`）。

## 0.2.9 (2026-12-12)

### Feat - 面板数据持久化，打开面板直接读落盘快照

- 新增插件自有 sidecar `data/minimax-panel.json`，把每个账号的额度快照（积分余额、
  订阅到期、Token Plan 额度窗口）与探活结果持久化；参照 workbuddy 的 credits_snapshot.go，
  磁盘是跨重启的唯一真相源。
- 新增后台刷新任务，每小时刷新全部账号额度并落盘；插件注册时立即载入磁盘快照，
  随插件停止关闭。打开面板不再需要先手动点「刷新」，重启后数据不丢。
- 面板数据读取路径改为「先读落盘快照、缺失才回退内存镜像」，进面板不主动打上游。
- 手动刷新、模型测试、账号删除三处写入点同步落盘；删除场景直接移除条目，
  不走键级合并，避免旧数据残留。
- 快照缺失、文件损坏、版本不认识一律按「未刷新」处理，不伪造 0 积分。
- 测试：新增 `TestPanelSnapshotRoundTrip`、`TestPanelSnapshotMergeKeepsDiskOnlyAccounts`、
  `TestDeletePanelSnapshotEntry`、`TestPanelSnapshotCorruptFileTreatedAsEmpty`。

## 0.2.8 (2026-12-11)

### Feat - 授权账号每 8 小时自动续期并签到

- 新增后台保活定时任务，每 8 小时对所有登录授权账号自动续期 access_token 并签到领取积分，
  避免令牌过期后账号持续显示 error；任务启动时立即执行一次，随后每 8 小时一次，随插件停止关闭。
- 保底续期间隔由 24 小时调整为 8 小时，与自动任务周期对齐；到期前 10 分钟提前续期保持不变。
- 测试：新增 `TestKeepAliveOAuthRecordRefreshesThenClaims`（先续期再签到）、
  `TestOAuthRefreshEightHourBaseline`（9 小时未续期触发刷新）。

## 0.2.7 (2026-12-11)

### Fix - 授权账号原生「支持的模型」弹窗发布内置模型

- 拆分 `model.static` 与 `model.for_auth`：`model.static` 继续保持 keyless idle 空列表语义；
  `model.for_auth` 按宿主下发的 AuthID 发布内置与声明模型。宿主 `adapters.go` 确认为
  OAuth/Both scope 的插件逐账号调用 `ModelsForAuth` 并填 `AuthID`，本插件注册声明
  `ExecutorModelScopeOAuth`，因此修复后授权账号原生「支持的模型」弹窗不再为空。
- `handleModelsForAuth` 优先复用已有动态目录；keyless 空闲状态用 `m.cfg` 快照解析内置模型兜底，
  不丢 `ModelPrefix` 等默认值；无 AuthID 时回退静态视图，兼容既有调用方。
- 面板 `/models` 对所有账号统一返回 `inference:true` 与可选模型，移除误导性的
  「授权账号不可推理」降级说明；旧前端兜底分支保留但不再触发。
- 测试：新增 `TestModelForAuthPublishesBuiltinsKeyless`、`TestModelStaticKeylessStaysEmpty`，
  改写 `TestHandleModelsOffersInferenceForOAuthAccount`。
- 说明：本次只解决宿主弹窗模型来源；OAuth 账号真实推理端点协议仍在调试中。

## 0.2.6 (2026-12-11)

### Feat - 面板新增「测试模型」弹窗，顶部汇总精简为四项

- **测试模型**：卡片按钮由「探活 / 检查授权」统一改为「测试模型」，点击后按 workbuddy 面板同形态
  弹窗选择模型（`GET /v0/management/plugins/minimax-provider/models?auth_index=...`），
  点选模型后经 `POST /test {auth_index, model}` 发起一次真实最小推理，弹窗内就地展示成功 / 失败、
  模型与耗时；`model` 是可选字段，缺省仍按内置 M3.1-Flash 兜底，向后兼容原有调用。
- **授权账号如实说明**：登录授权账号无法做推理测试——授权令牌以 `Authorization: Bearer`、
  `x-api-key`、anthropic-messages 三种形态请求 `api.minimax.io` / `api.minimaxi.com` /
  `api.minimax.cn` 的推理端点均返回 401（1004 / authentication_error），只有额度与签到接口接受它。
  因此 `/models` 对该类账号返回 `inference=false` 与原因文案，弹窗内改为提供「检查授权状态」，
  不再用空列表让用户误以为功能没做完。
- **顶部汇总精简**：移除「订阅 Key」「即付即用」「区域 国际/中国」三张汇总卡，只保留
  账号总数 / 启用 / 停用 / 授权账号；这几项本就由卡片徽章表达，首屏改为直接露出账号。
- 后端保留 `dashboardCount` 的 `subscription` / `api` / `cn` / `global` 字段，兼容其它调用方。
- 测试：新增 `TestHandleModelsExplainsOAuthAccount`、`TestHandleModelsOffersInferenceForApiKeyAccount`、
  `TestHandleModelsRequiresAuthIndex`。
## 0.2.5 (2026-12-11)

### Feat - 授权账号令牌自动续期（含 401 续期重试与每日主动续期）

- **续期契约**：按 MiniMax Code 官方开源仓库 `packages/oauth-core/src/oauth-client.ts` 的
  `refreshToken()` 实现：`POST {account}/oauth2/token`，请求体为
  `application/x-www-form-urlencoded`，字段 `grant_type=refresh_token`、`refresh_token`、
  `client_id=mcode-public`、`scope=agent.default`、`audience=agent-backend`；
  响应缺少 `refresh_token` 时沿用旧值（与官方 `parseTokenGrant` 口径一致）。
- **写回**：续期成功后更新凭据的 `access_token` / `refresh_token` / `expires_at` 并记录
  `refreshed_at`，经宿主 `AuthSave` 写回同名凭据文件，使新令牌重新被账号索引。
- **401/403 续期重试**：签到（`fetchSignin`）、会员信息（`fetchOAuthMembership`）、
  Token Plan 剩余额度（`fetchOAuthRemains`）在收到 401/403 时先续期一次并重试原请求；
  续期失败仍返回「登录已过期，请重新授权」。
- **主动提前续期**：令牌进入到期前 10 分钟窗口，或距上次续期满 24 小时，会在签到、
  额度刷新、检查授权前先续期，不再等到 401 才发现过期；并发续期按凭据收敛为一次请求。
- **面板区分两个时间口径**：授权账号卡片新增「令牌到期」（`expires_at`），额度区保留
  「订阅到期」（`token_plan_expires_at`），两者不再共用同一字段。
- **脱敏**：`refresh_token` 与新 `access_token` 不写入任何日志与错误信息。
- 测试：新增 `TestOAuthRefreshWritesBackAndRetriesOnce`（续期成功写回并重试一次）、
  `TestOAuthRefreshFailureKeepsExpiredMessage`（续期失败保留原文案）、
  `TestOAuthRefreshSkippedWithoutRefreshToken`（缺少 refresh_token 不发起续期）、
  `TestOAuthRefreshBeforeExpiry`、`TestOAuthRefreshDailyBaseline`、
  `TestOAuthRefreshSkippedWhenFresh`。
## 0.2.4 (2026-12-11)

### Fix - OAuth 授权确认后仍提示「宿主拒绝了该凭据」

- **现象**：浏览器授权页已显示「授权已确认」，宿主 OAuth 弹窗仍报
  `认证失败：保存登录凭据失败：宿主拒绝了该凭据`，授权账号一个都没落盘。
- **根因**：宿主 `host.auth.save` 先把待保存的 JSON 交给插件 `ParseAuth` 解析并建索引，
  解析报错就整次保存失败。`ParseAuth` 原先只认 `api_key`，遇到 OAuth 记录（`key_type=oauth`、
  只有 `access_token`）直接返回 `minimax auth record has no api key`，于是宿主拒绝写入；
  而 `HostBridge.AuthSave` 出于脱敏会把宿主错误折叠成一句「宿主拒绝了该凭据」，真因不可见。
- **修复**：`ParseAuth` 增加 OAuth 分支，`access_token` 非空即按授权账号解析并回传
  `region` / `key_type=oauth` / `priority`；既无 `api_key` 又无 `access_token` 的记录仍然拒绝。
- **配套**：`config` 新增 `KeyTypeOAuth` 并在 `ResolveKeyType` 识别 `oauth`，凭据类型不再被
  归一化成「即付即用」；面板徽章与汇总计数单列「授权账号」，`key_type=oauth` 的签到按钮恢复正常显示。
- 测试：新增 `TestAuthParseAcceptsOAuthRecord`（OAuth 记录可解析、空记录仍拒绝）、
  `TestResolveKeyTypeOAuthAndConfigRejects`（`oauth` 不进 `api-keys` 配置）。

### Feat - 授权账号可查积分余额、可单独签到、可检查授权

- **积分余额**：授权账号没有开放平台 API Key，额度刷新此前直接报「凭据文件不可读」，
  面板只能显示「未查询」。现按 MiniMax Code 官方账号侧链路查询：
  `POST /matrix/api/v1/commerce/get_membership_info`（网关 `agent.minimaxi.com` / `agent.minimax.io`）
  取 `has_token_plan`、`op_group_id`、`token_plan_tier` 与积分余额
  `op_credit_summary.total_remaining_amount`；再带 `X-Group-Id` 查
  `GET https://www.minimaxi.com/v1/api/openplatform/coding_plan/remains?business=Agent&device_platform=desktop`
  得到 5 小时 / 每周剩余窗口。会员信息没给积分时用签到状态接口补齐，避免只剩一个「未查询」。
- **单独签到**：`key_type=oauth` 被正确识别后，卡片上的「签到」按钮恢复显示，
  与「全部签到」一致，只对授权账号生效、API Key 账号跳过。
- **检查授权**：授权账号不走开放平台推理，卡片按钮由「探活」改为「检查授权」，
  以签到状态接口验证登录是否仍然有效，并回显「今日已签到 / 今日可签到」。
- 测试：新增 `TestFetchOAuthQuotaUsesAccountSideEndpoints`（账号侧端点、`X-Group-Id`、积分与额度窗口）、
  `TestProbeOAuthAccountUsesSigninStatus`、`TestRefreshQuotaAcceptsOAuthRecordWithoutApiKey`。

## 0.2.3 (2026-12-11)

### Fix - 面板登录恢复可用，登录默认落到国内站

- **面板「登录授权」报 JSON 解析错误**：按钮此前请求
  `POST /v0/management/plugins/minimax-provider/auth-url?region=cn`，该路径既不是插件注册的管理路由，
  也不是宿主插件 OAuth 入口（宿主契约为 `GET /v0/management/<plugin-id>-auth-url`），
  宿主返回空 404，前端裸 `resp.json()` 因此抛 `Unexpected end of JSON input`。
- **修复**：插件新增 `POST /plugins/minimax-provider/login/start` 与 `POST /login/poll` 两条管理路由，
  面板直接调用，由插件完成设备码申请、轮询与 `AuthSave` 落盘，不再依赖宿主 auth-url 入口及其
  query→metadata 行为；轮询成功后自动刷新账号列表。
- **登录默认区域**：`region` 只有显式配置时才作为登录默认值，未配置时回落国内版
  `account.minimax.cn`。此前 `Config.Region` 恒被 API Key 转发的默认值 `global` 覆盖，
  导致宿主 OAuth 页始终打开国际站。
- 测试：新增配置层 `LoginRegion` 用例、管理路由 `login/start` 默认国内站与显式区域用例、
  面板登录入口断言（禁止再出现 `/auth-url` 与裸 `resp.json()`）。

## 0.2.2 (2026-12-11)

### Fix - 面板登录的区域参数改走 query，真正落到国内版

- 0.2.1 已支持 `metadata.region` 覆盖，但面板把 region 放进了 POST body。
  宿主 `ServePluginAuthURL` 只通过 `queryValuesToMetadata` 把 **URL query** 转成 metadata
  交给插件，body 不参与，因此生产实测「显式 cn」仍返回 `account.minimax.io`。
- 面板改为 `POST /v0/management/plugins/minimax-provider/auth-url?region=cn`，
  区域随 query 传递，插件即可按国内站 `account.minimax.cn` 构造设备码与授权页。

## 0.2.1 (2026-12-11)

### Fix - OAuth 登录可指定区域（默认国内版）+ 凭据保存超时

- **区域口径纠正**：0.2.0 的登录起点只读插件配置的 `region`，生产未配置该字段时回落到
  国际站 `account.minimax.io`，导致打开的是国际版授权页。现改为三级优先级：
  请求 `metadata.region`（面板选择）> 插件配置 `region` > **默认国内版 `cn`**（与用户客户端一致）。
  面板新增区域下拉框（国内版 / 国际版）与「登录授权」按钮。
- **凭据保存超时**：授权页确认后宿主回调 `auth.login.poll`，此前保存凭据只等
  `registerRefreshTimeout`（10s），宿主写通道尚未就绪即超时，被误报为
  「保存登录凭据失败」。现改为独立的 `oauthSaveTimeout`（90s），并把失败原因
  （写通道超时 / 繁忙 / 不可用 / 拒绝）脱敏后回传，不再只给一句笼统提示。
- 测试：新增 `TestOAuthLoginStartHonoursRegionOverride`，覆盖「配置为国际站但请求指定国内站」
  时确实打向 `account.minimax.cn`。

## 0.2.0 (2026-12-11)

### Feat - OAuth 设备码登录授权 + 每日签到 + 账号导入导出

- **OAuth 登录授权（修复此前"流程不通"）**：0.1.x 的 `auth.login.start` 无条件返回 `unsupported`，
  宿主因此显示 `failed to generate authorization url`。现按 MiniMax Code 官方开源仓库
  （`MiniMax-AI/MiniMax-Code`）实现标准 **OAuth 设备码 + PKCE(S256)** 流程：
  - 端点：`account.minimax.cn|io/oauth2/device/code` → `/oauth2/token`（国内/国际分站，不可混用）
  - 参数：`client_id=mcode-public`、`scope=agent.default`、`audience=agent-backend`（官方公开常量）
  - 授权页直接给出 `verification_uri_complete`（已带 user_code），5 分钟有效，轮询间隔 3s 起、遇 `slow_down` 自动加长
  - 登录成功后 access/refresh token 与 `real_user_id` 写入宿主账号库（`key_type=oauth`）
- **每日签到**：按官方源码 `packages/tui/src/checkin/http-gateway.ts` 实现
  `/minimax-cloud/api/v1/signin/status` 与 `/signin/claim`，网关 `agent.minimaxi.com`(国内)/`agent.minimax.io`(国际)。
  查询参数（`device_platform=web`、`biz_id=3`、`app_id=3001`、`version_code=22201`、`browser_name=mcode` 等）
  与签名头 `yy` / `x-timestamp` / `x-signature` 均照官方算法与固定常量复现，并在代码注释中标明来源。
  官方注释写明这三个归属头共享且非凭据，真正的授权是同请求上的 `Authorization: Bearer`。
- **账号导入导出**：`POST /import` 接受单对象 / 数组 / `{credentials:[...]}`；
  `GET /export` 导出单个可再导入的 JSON；`GET /export/zip` 每个账号一个 JSON 打包下载。
  导入按 `type=minimax` 校验，异类凭据拒绝导入。
- **两类账号并存**：面板同时展示 API Key 账号（订阅/按量）与 OAuth 授权账号；
  签到只对授权账号生效，API Key 账号自动跳过并计数。
- 面板新增「全部签到」「导入」「导出」「导出 ZIP」按钮，授权账号卡片单独提供「签到」动作。
- 测试：新增 6 个用例覆盖设备码请求、token 落盘、签到签名算法、导入拒绝异类凭据、
  签到跳过 API Key、导出结构；并更新旧的「登录应返回 unsupported」断言。

## 0.1.2 (2026-12-11)

### Fix - 面板自动获取管理密钥 + 补齐插件图标

- **面板鉴权（关键修复）**：0.1.1 面板打开后顶部出现红条 `missing management key`，所有数字为 `undefined`、
  账号列表为空。根因是面板请求 `/v0/management/*` 未携带 `Authorization` 头，宿主直接返回 401
  `{"error":"missing management key"}`。按仓库内 doubao / lobster 等兄弟面板的同一套方案补齐三路兜底：
  宿主主面板 `localStorage "cli-proxy-auth"`（XOR+base64，兼容 v1/v2 两种编码）→ `?key=` 参数（读后从历史抹除并落 sessionStorage）
  → 手工输入框；401 时自动弹出密钥输入框而非静默失败。
- 汇总数字兜底：接口未取到数据时按 0 渲染，不再显示 `undefined`。
- **插件图标**：注册元数据补上 `Metadata.Logo`，并改为本仓库自托管的
  `assets/icons/MiniMax.png`（取自上游 `assets/logo.png`），不依赖第三方图床；同步更新 `registry.json` 的 `logo`。
- 影响面：仅面板前端与注册元数据，执行器 / 协议转换 / 配额解析逻辑零改动。

## 0.1.1 (2026-12-10)

### Fix - 管理接口按宿主注入的 BasePath 分派，修复账号路由 404

- 现象（生产 0.1.0 首次部署实测）：`/v0/resource/plugins/minimax-provider/panel` 返回 200 可正常打开，
  但 `/v0/management/plugins/minimax-provider/accounts` 恒为 404，面板拿不到数据。
- 根因：宿主透传给插件的 `ManagementRequest.Path` 是**带管理前缀的完整路径**
  （`/v0/management/plugins/<id>/accounts`），而分派仅按 `/plugins/<id>/` 前缀匹配；
  同时 `management.register` 下发的 `BasePath` 未被接收，导致所有管理请求落到 404 分支。
- 修复：新增 `setManagementBasePath` / `loadedManagementBasePath` 接收并缓存宿主下发的前缀
  （缺省回落 `/v0/management`），分派前先剥离该前缀再匹配相对路径。
- 回归：新增 `TestManagementHandlesHostPrefixedPath`，用生产形态的完整路径覆盖
  `accounts`（200）、`refresh`（200）与未知路径（404）。

## 0.1.0 (2026-12-10)

### Feat - 新增 minimax-provider：MiniMax 订阅 / 按量密钥统一接入 + 账号面板

- 来源: 移植自 [dillonzq/cpa-minimax](https://github.com/dillonzq/cpa-minimax) v0.2.3（MIT）。上游协议实现、配额解析与协议转换的全部署名归 dillonzq。
- 改名口径: 插件 ID `cpa-minimax` → `minimax-provider`；**provider 与模型前缀保持 `minimax` 不变**（`minimax/MiniMax-M3` 等调用方式不受影响）；模块路径归入 `github.com/luode0320/cpa-workbuddy-plugin/minimax`；注册元数据（Author / Repository）归位本仓库。
- 版本号: 本仓库新插件统一从 0.1.0 起步（不沿用上游 0.2.x 谱系）；版本注入点从 `internal/plugin.pluginVersion` 改为 `main.version`（CI 统一用 `-ldflags -X main.version`），由 `main.init` 转交给 `plugin.SetVersion`。
- 新增能力: 账号管理面板（workbuddy 风格）。注册 `management_api` 能力，声明 `/plugins/minimax-provider` 下的 `accounts` / `refresh` / `test` / `delete` / `priority` 五个管理路由与 `/panel` 浏览器资源；面板以卡片展示区域（国际 / 中国）、套餐类型（订阅 / 按量）、优先级、滚动与每周额度窗口进度、最近探活结果，并支持单账号或全量刷新额度、探活、调优先级、删除插件自建账号。面板 HTML 通过 `go:embed` 内嵌进插件二进制。
- 安全约束: 面板永不返回完整 API key（仅展示末 4 位）；删除与改优先级只作用于「ID 由密钥摘要派生且自洽」的插件自建账号，人工维护的凭据一律拒绝改写或删除。
- 未改动: 执行器、协议转换（chat-completions / messages / responses / gemini）、模型发现、配额解析、错误分类、凭据清理逻辑零改动，上游全部测试随迁。
- 依赖: 锁 `github.com/dillonzq/apix v0.4.0`、`github.com/router-for-me/CLIProxyAPI/v8 v8.0.32`、`gopkg.in/yaml.v3 v3.0.1`；模块要求 Go 1.26.10+（低于该版本时 Go 工具链自动切换）。
- 工程: 新增 `Makefile` / `VERSION`，登记进 `.github/workflows/build.yml` 五处（测试矩阵、tag 触发清单、dispatch 选项、id→目录映射、Release job 的解析与显示名）。
- 验证: `go build ./...` / `go vet ./...` 通过；`go test ./...` 全绿（含新增面板用例：路由命名空间、面板 HTML、账号过滤与密钥不泄露、未知路径 404、外部凭据删除拒绝）。Windows 本机因普通用户无符号链接权限，`TestCleanupOwnershipAndDiskOnlyRecords` 自动跳过，CI 的 linux runner 正常执行。
