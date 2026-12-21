# Changelog

## 0.4.5 (2026-12-21)

### Fix - 上游 502 不再透传 nginx HTML，也不再逐个账号记模型冷却

- **根因**：上游华为网关瞬时返回 502 时，错误正文是 nginx 生成的整段 HTML；
  插件把 `upstreamStatusError` 原文放进错误信封与流内错误帧，客户端只能看到一串标签。
  同时 502 被记到具体「账号 × 模型」的模型冷却上，宿主也会对返回 502 的凭据再记一次
  自己的模型冷却，生产表现为「每失败一次就多冻一个账号，逐个账号轮流冷却」。
- **修复**：
  - 新增 `deveco/cooldown_global.go`：5xx 归类为网关级瞬时故障，只拉全局闸门
    （15 秒起、2 分钟封顶、任一成功清零、到期只放一个试探），不再对具体账号 × 模型记冷却。
  - 新增 `deveco/gate.go`：闸门期间统一返回可读中文文案（不含 HTML，带真实状态码与剩余秒数）；
    流式路径异步发错误帧后关流，避免宿主同步 RPC 重入等待。
  - `deveco/scheduler.go`：闸门期间调度层直接拒绝取号（`deveco_upstream_transient`），
    宿主不会对任何账号记模型冷却、也不逐个换号；混合候选不阻断其它 provider 回退。
  - `deveco/executor.go`、`deveco/executor_cooldown.go`、`deveco/executor_error.go`、
    `deveco/stream.go`、`deveco/envelope.go`：5xx 改走全局闸门与可读错误文案；
    信封补 `retryable` 字段对齐宿主 `pluginabi.Error`（宿主当前未消费，仅 ABI 语义标注）。
  - 连接层超时等非 5xx 失败仍走原有模型级冷却。
- **回归测试**：`TestGlobalTransientFailureClassification`、`TestGatewayGateBlocksWhileArmed`、
  `TestGatewayGateClearsOnSuccess`、`TestGatewayGateEscalatesAndCaps`、
  `TestGatewayGateDisabledByConfig`、`TestGatewayGateReleasesOneProbeAfterExpiry`、
  `TestGatewayGateReopensProbeAfterRearm`、`TestStreamFailureMessageHidesHTML`、
  `TestExecutorErrorEnvelopeHidesHTML`、`TestSchedulerKeepsAccountsWhileGatewayGateArmed`、
  `TestSchedulerPickRejectsWhileGatewayGateArmed`、`TestSchedulerPickAllowsProbeAfterGatewayGateExpiry`、
  `TestSchedulerPickDoesNotGateMixedProviders`。
- **涉及文件**：`deveco/cooldown_global.go`、`deveco/gate.go`、`deveco/scheduler.go`、
  `deveco/executor.go`、`deveco/executor_cooldown.go`、`deveco/executor_error.go`、
  `deveco/stream.go`、`deveco/envelope.go`、`deveco/failure_transient_test.go`、
  `deveco/gate_test.go`、`deveco/scheduler_test.go`、`deveco/VERSION`、`deveco/config.go`。
- **边界**：502 本体是上游网关瞬时故障，本版只修正冷却归属、对外文案与闸门，
  不保证消除上游 502；宿主自身对单次失败凭据的瞬时冷却由宿主配置决定。

## 0.4.4 (2026-12-15)

### Feat - 面板每个账号卡片新增独立「刷新配额」

- **背景**：此前只有顶部的全量「刷新配额」会把所有账号一起打上游，只想更新单个账号配额时无法避免误刷新其它账号。
- **实现**：
  - `POST /v0/management/plugins/deveco-provider/refresh` 支持 `auth_index`（query 或 body `{"auth_index": "..."}`）；指定时仅该账号回源，其余账号继续读持久化快照；不指定时保持全量回源。
  - `deveco/panel.html`：账号卡片操作区新增「刷新配额」按钮，点击只刷新该账号并 toast 结果；无快照提示文案改为指向卡片按钮；全量刷新补充 `error` 字段判断。
  - 指定 `auth_index` 不存在或凭据不可读时返回 404 + error，面板提示失败而不是静默成功。
- **回归测试**：`TestApplyQuotasOnlyTargetAuthIndex`。
- **涉及文件**：`deveco/management.go`、`deveco/dashboard.go`、`deveco/dashboard_accounts.go`、`deveco/dashboard_quota.go`、`deveco/panel.html`、`deveco/quota_persistence_test.go`。

## 0.4.3 (2026-12-15)

### Fix - 书签授权在非中国站页面直接拦截，换票错误可定位

- **根因**：用户在 `sg.devecostudio.huawei.com`（华为国际站，`siteId=5`）页面点击书签，
  书签用相对路径在同源取到国际站 tempToken；插件 `exchangeTempToken` 固定请求中国站
  `temptoken/check` + `site=CN`，华为对非本中国站签发的票据返回 200 空体，
  原错误只报 `temptoken/check returned a non-jwt payload`，看不出是站点不匹配。
- **修复**：
  - `deveco/auth_bookmarklet.go`：书签取票前校验
    `location.hostname === cn.devecostudio.huawei.com` 且 `window.siteId` 为空或 `1`；
    非中国站页面直接提示原因与处理方式，不再把国际站票据送进回调。
  - `deveco/upstream_auth.go`：`temptoken/check` 返回 200 空体时明确报
    「票据无效、已被使用，或不是中国站签发」并提示回中国站重新取票；
    非 JWT 响应保留 `non-jwt payload` 判据并附长度。
  - `deveco/auth_bridge_page.go`、`deveco/panel.html`：引导页与面板补充
    「仅支持中国站（cn.devecostudio.huawei.com，siteId=1）」、被跳到国际站时的处理办法，
    以及旧版书签需重新拖装。
- **回归测试**：`TestBookmarkletRejectsNonCNStation`、
  `TestExchangeTempTokenRejectsEmptyBody`、`TestExchangeTempTokenRejectsNonJWTPayload`。
- **涉及文件**：`deveco/auth_bookmarklet.go`、`deveco/upstream_auth.go`、
  `deveco/auth_bridge_page.go`、`deveco/panel.html`、`deveco/auth_bridge_test.go`、
  `deveco/upstream_auth_test.go`。

### Fix - 上游零产出流被记成成功请求

- **根因**：`deveco/stream.go` 的 `pumpStream` 在流正常关闭后无条件走
  `recordExecutorOutcome(req, nil)`，把「上游一帧没输出就关流」也记成成功，
  还顺带清掉「账号 × 模型」的失败计数。宿主在同一情形下判
  `empty_stream: upstream stream closed before first payload` 失败，两边结论相反。
- **修复**：新增 `shouldFailEmptyStream` 判据
  （`readErr == nil && !downstreamGone && emitted == 0`），
  零产出时记 `errUpstreamEmptyStream` 失败并打一条 `upstream stream produced no output` 日志。
  流行为不变——刻意不发错误帧，理由见下条。
- **不做的事**：不给宿主补发错误帧。插件错误帧经 `callHostStreamEmit` 会变成纯文本，
  丢掉 `Code`/`Retryable`；而 `Retryable` 并不参与宿主重试判据
  （`isRequestRetryRoundError` 只看状态码与瞬时传输关键词，`empty_stream` 两者都不命中），
  所以发错误帧换不到任何重试，只会把下发给客户端的 `retryable:true` 降级成 `false`。
- **已知限制**：用量面板的 `failed` 字段仍不会记成失败。该字段来自插件适配器的
  `reporter.PublishFailure`，只有流里出现 `chunk.Err` 才触发，而宿主的 `empty_stream`
  判定发生在适配器之后。在现有插件 ABI 下二者不可兼得，本轮选择保住错误语义。
- **回归测试**：`TestShouldFailEmptyStream`（四种终止形态）、
  `TestClassifyFailureIgnoresEmptyStream`（零产出不进冷却表）。

### Docs - 校正 0.4.2 根因的证据边界

- 日志里 `use of closed network connection` 共 16 次，16/16 都带 `err=Post` 前缀，
  属**请求发起阶段**失败，不能作为「流读取中途断开」的证据；三处相关表述已校正。

## 0.4.2 (2026-12-14)

### Fix - 上游流中途断开被记成成功请求

- **根因**：`deveco/stream_frames.go` 的 `streamFrames` 只看 `scanner.Scan()` 的返回值，
  没有取 `scanner.Err()`。上游流读取中途断开时扫描循环直接退出、函数返回 nil，
  于是 `pumpStream` 走 `recordExecutorOutcome(req, nil)` 把这次请求记成**成功**：
  客户端拿到半截答案、用量面板记成功、模型级冷却也不触发，
  下一轮继续打同一个已经坏掉的上游。
- **修复**：`streamFrames` 改为返回 `error`，把 `scanner.Err()` 原样交回；
  `pumpStream` 收到非 nil 错误时记为失败（`recordExecutorOutcome(req, readErr)`）、
  给下游补一帧错误、并把该次请求计入模型级冷却。
  `scanStreamFrames` 同步收集路径行为不变（读取错误按空结果处理）。
- **回归测试**：新增 `TestStreamFramesReportsTruncatedStream`
  （`truncatingReader` 先吐一帧正常内容再返回 `io.ErrUnexpectedEOF`）
  与 `TestStreamFramesNormalCompletionReturnsNoError`
  （读到 `[DONE]` 属于正常终止，不返回错误）。
  已做反向验证：把 `return scanner.Err()` 退回 `return nil` 后，
  `TestStreamFramesReportsTruncatedStream` 稳定失败。
- **注释口径校正**：`stream_frames.go` 与 `stream_test.go` 原注释写的
  「191 条成功请求 / 比值 >= 0.993」与实际生产口径不符，
  已按实测改为「225 条成功请求 / 比值 100% >= 0.97，p50 = 0.9987」。

### 上线实测（0.4.1 热重载后）

- 0.4.1 于 2026-12-14 17:06:10（CST）经 `plugin-store install` 热重载生效：
  `plugin hot reloaded plugin_id=deveco-provider active_version=0.4.1 retired_version=0.4.0`，
  容器 `RestartCount=0` 未重启，生产落盘 `.so` 的 sha256 与 release zip 内 `.so` 完全一致。
- **首字延时已回落**：上线后首条成功请求的 `ttft/latency` 比值 **0.7757**，
  对比修复前 225 条样本的 p50 **0.9987**（100% >= 0.97）。
  即首帧不再等到整段生成结束才送达。

## 0.4.1 (2026-12-14)

### Fix - 首字延时（TTFT）根因：流式首帧被缓冲到整段响应结束

生产实测 205 条成功请求的 `ttft/latency` 比值 **100% ≥ 0.97**（p50 = 0.9986），
即客户端拿到第一帧时整段响应已经结束 —— 首字延时等于总耗时，
这是「首字延时很高、推理耗时很长」的直接成因。

- **根因**：`deveco/stream_frames.go` 的 `scanStreamFrames` 先把整条上游 SSE 流读完、
  再把分片逐个返回；`deveco/stream.go` 的 `pumpStream` 再把这些分片逐帧推给宿主。
  宿主只能在全部生成结束后才收到第一帧。
- **修复**：新增 `streamFrames(stream, emit)` 逐帧回调版本，`pumpStream` 改用它；
  上游吐第一帧就立刻推给客户端，首字延时回到真实值。
  `scanStreamFrames` 保留给「宿主不持有流 id」的同步收集路径（该路径本就需收齐全部分片）。
- **回归测试**：新增 `TestStreamFramesEmitsFirstFrameBeforeStreamEnds`
  （用逐行投递的 reader 模拟上游慢慢生成，验证首帧在上游流仍打开时送达）、
  `TestStreamFramesStopsOnEmitFalse`（下游断开后立即停止读上游）、
  `TestScanStreamFramesStillCollectsAllFrames`（同步收集路径行为不变）。
  已做反向验证：把实现退回「读完整个流才回调」后，核心用例稳定失败。
- **未改动**：上下文规模、thinking 开关、请求超时、账号轮换策略均未调整。
  生产实测证明上下文大小与 thinking 都不是失败的决定变量（见下）。

### 本轮生产实测结论（口径纠正，不改代码）

- **受控对照推翻「thinking 是决定变量」**：同账号、同 8K 上下文下，
  不传 thinking 与 `thinking:{"type":"enabled"}` 均 HTTP200；
  带 thinking 只是响应体变大（1500 → 4454/5879 字节）、耗时增加。
- **受控对照推翻「账号状态是原因」**：同账号连续 5 次全部成功；
  换账号立刻 502，但 45 秒后同一账号又成功 → 502 是时间窗口性的网关级故障。
- **502 是上游阶段性故障**：183 次失败里 90% 聚成 13 个时间窗，
  每窗持续 2~45 分钟，窗与窗之间请求正常。
- **「49.9% 失败率」是口径错误**：tracker 的 `failed=true` 记录的是「一次上游尝试」，
  不是「一个客户端请求」。按宿主访问日志，99 个出现过上游失败的客户端请求
  **最终 99 个全部返回 200**，代价是耗时 p50 207s、max 1010s。
- **上游限流信号**：上游用 `HTTP 200 + SSE error frame` 返回
  `UserSessionLimitExceeded: New session request rate exceeded`，
  密集探测时会出现（新建会话 6 次限流 1 次，复用同一会话 6 次限流 0 次）。
  生产日志中该特征 0 次出现（生产流量密度低），**本版不据此改动会话策略**。
- **`exitSessionQueue` 释放语义**：按账号+模型释放，不按 Chat-Id
  （随机 Chat-Id 释放同样返回 `{"code":200,"message":"success","data":true}`）；
  但不带 Chat-Id 会 HTTP400，因此 Chat-Id 是必填校验字段。现有释放逻辑有效。

### 新增

- `scripts/deveco_prod_monitor.py`：生产只读监控脚本，
  一键输出客户端层面失败率、TTFT 与总耗时关系、错误类型分布、
  失败时间聚类、换号重试放大倍数与代价。
  内置口径纪律：宿主日志 CST / tracker UTC 的 8 小时差、
  tracker 失败记录是「上游尝试」而非「客户端请求」、
  `failure_status` 字段不可用于失败分类。

## 0.4.0 (2026-12-14)

### Feat - 令牌续期双保险：7 小时主动 + 24 小时兜底，宿主 401 应急不误拦

- 删除宿主入口的「未到期跳过」：定时调度、401 应急续期、管理端强制刷新三条路径在插件侧
  收到的请求完全一致，入口一律真换票，保住 401 救急路径（详见
  `doc/4-bugs/2026-12-14_092000_deveco换票节奏20分钟空打与24小时兜底无锚点根因分析.md`）。
- 新增插件自起续期循环（每分钟 tick、每小时槽位判定、世代号守卫、热重载实例守卫）：
  距上次成功换票满 7 小时（8 小时承诺间隔 − 1 小时判定粒度）即换票，
  实际间隔落在 [7h, 8h]，满足「每 8 小时至少主动续一次」。
- 24 小时兜底改为「距上次换票满 24 小时」：上游换票响应无任何有效期字段、
  access token 为不可反解的加密二进制，「到期前 24 小时」无锚点可用，经裁定改用距上次换票口径，
  作为阈值配置失守时的最后保险。
- `refreshed_at` 三处持久化：凭据顶层 `refreshedAt`、metadata `refreshed_at`、落盘白名单；
  续期结果原子写回并保留原有顶层键，只改受管字段。
- 彻底移除死配置 `refresh_interval_seconds`：不再下发、不再暴露面板配置，
  落盘时从物理文件删除陈旧值，杜绝宿主按 20 分钟节奏空打上游。
- 从 `toAuthData` 移除 `metadata["disabled"]=false` 硬编码，避免后台续期把手工禁用账号重新启用。
- 新增手动「保号刷新」入口 `POST /renew`（单账号或全量、force 忽略 due 判定）
  与 `GET /renew/status`，面板加「保号刷新」按钮。
- 单元测试从仓库根 `test/deveco/` 迁入 `deveco/`，CI 的 `go test ./...` 直接执行；
  补 401 应急回归、7h/24h 判据、refreshedAt 往返用例；6 项变异验证全部被杀。

## 0.3.1 (2026-12-14)

### Fix - 502 与超时风暴：失败分类、响应头超时、错误状态码透传、调度拒绝

针对生产实测「错误率与延迟惨不忍睹」的根因链修复（详见 `doc/4-bugs/2026-12-14_001500_deveco面板不可见与推理巨慢根因分析.md`）。

- **失败分类补全**：新增 `deveco/failure_class_transient.go`，5xx 一律判为瞬时故障，
  连接层超时（`timeout awaiting response headers` / `TLS handshake timeout` /
  `use of closed network connection` 等）也判为瞬时故障；`deveco/failure_class.go`
  的 `classifyFailure` 改为「状态码 → 正文 → 网络错误」三级判定。
- **请求体错误不再冻账号**：新增 `isRequestFaultStatus`（400/409/413/422），
  判定顺序前置于正文关键词匹配。上游 400 正文常含 `invalid request`/`parameter`/`model`，
  原实现会误判成模型级故障，把健康账号冻掉。
- **冷却接线**：`deveco/executor_cooldown.go` 放行 `failureClassTransient`，
  502 与超时从此进入模型级冷却表。
- **响应头超时可配置**：`deveco/upstream.go` 移除硬编码的 60 秒，
  改为读取 `response_header_timeout_seconds`（新增配置项，默认 180 秒）。
  60 秒硬编码会在拿到响应之前掐断慢请求，把本可成功的请求变成超时失败。
- **thinking 注入改为可配置**：新增 `thinking_mode` 配置项（`auto` 默认不注入 /
  `on` 注入 enabled / `off` 不注入），`deveco/thinking_inject.go` 按配置决定。
  原实现无条件注入 `enabled`，让每个请求都背上最重的推理开销。
- **错误状态码透传宿主**：`deveco/envelope.go` 的错误信封新增 `http_status`，
  `deveco/executor_error.go`（新增）把上游真实状态码带回宿主。
  缺省状态码时宿主只能按 500 处理，会把请求体错误也轮换一遍账号。
- **调度在候选全冷却时显式拒绝**：`deveco/scheduler.go` 返回 `Reject`
  而不是 `Handled:false`。后者会让宿主回退到内建调度器，而内建调度器不认插件冷却表，
  刚冷却掉的账号会被立刻重新选中。
- **余额落盘幂等性修复**（既有缺陷）：`deveco/balance_write.go` 原先每次写入都把
  `ExhaustedAt` 刷成当前时间，而落盘精度是 RFC3339 秒级，跨秒时同一状态的内容
  必然不同，幂等写入被误判成「内容已变化」。改为只在首次判定为耗尽时写入该时刻，
  重复写入保留首次判定的时刻。

## 0.3.0 (2026-12-14)

### Feat - 面板配额持久化：进入面板不再回源上游

- 新增 `deveco/quota_persistence.go`（快照结构、版本号、落点推导）与 `deveco/quota_persistence_write.go`
  （键级合并写盘、唯一临时名 + 原子 rename、0600 权限）。
- 落点 `/root/.cli-proxy-api/.deveco-provider-quota`（与 auth 目录同盘，宿主重建容器不丢）；
  文件名不以 `deveco-` 开头、不以 `.json` 结尾，避免被宿主当成账号凭据扫描。
- 面板默认只读持久化快照，**进入面板不再打上游**；只有显式「刷新配额」才回源并原子落盘。
- 余额轮询器（`deveco/balance_scan.go`）拿到最新配额后顺带刷新快照。
- 快照缺失只表示额度未知，**不改变账号可用性状态**（不再把可用账号误判为 0）。

### Feat - 动态模型发现：补齐「面板模型多、可选模型少」的缺口

- 根因：上游按 `pluginVersion` 前缀返回不同模型视图，原实现只取 `CLI.` 视图，
  该视图只有 `openai/mep` 分组的 3 个模型；`IDE.` 等非 CLI 视图返回的 `inner/mass` 分组被整体漏掉。
- 新增 `deveco/model_discovery.go`（双视图并行发现 + 按 model id 合并去重，CLI 视图优先）与
  `deveco/model_discovery_views.go`（单视图抓取与有限重试）。
- 只取内层托管模型（`inner_models`），**绝不发布第三方 provider 的外层模型清单**。
- 每视图最多 2 次尝试、单次超时 4 秒，适配宿主 10 秒模型注册预算。
- 兜底清单（`deveco/model_spec.go`）扩到 5 个已验证模型：
  `DeepSeek-V4.1-Flash-1017`、`GLM-5.3`、`Qwen3_5_397B_A17B_w8a8_single`、
  `deepseek-v4.1-flash-1017`、`glm-5.2`；发现失败时仍返回非空清单。
- 规格透传不猜值（`deveco/model_specs.go`）：只有 `mep` 组的上游声称上下文与输出上限可信，
  `mass` 组缺失时留 0 表示未知，不抬升也不压低。

### Feat - 面板总览：新增总余额卡片，总览固定 5 个卡片

- 新增 `deveco/quota_total.go`（账号级余额换算与总余额汇总）与 `deveco/quota_totals_apply.go`
  （配额池 → 账号级汇总数值）。
- 总览固定 5 个卡片：账号总数、可用账号、已禁用、异常、总余额；宽屏一行 5 列
  （`repeat(5, minmax(0,1fr))`），1100px 降 3 列、720px 降 2 列。
- 总余额按账号级真实配额池求和，排除已禁用账号；未知余额显示「—」。
- 余额 0 是「已知耗尽」，与「未知」必须区分：用 `*float64` 承载，前端按 `!== undefined && !== null` 判断。

### Change - 账号卡片不再展示模型名（BREAKING）

- `accountRow.Models` 改为 `json:"-"`，**`/accounts` 接口响应体不再输出上游模型名**，
  只输出账号级汇总数值（`quota_remaining` / `quota_amount` / `quota_used`）。
- 面板（`deveco/panel.html`）移除账号卡片上的模型名与别名列表，保留测试模型入口。
- 新增账号级字段：`quota_fetched_at`、`quota_remaining`、`quota_amount`、`quota_used`、
  `quota_snapshot_missing`；`stale` 语义调整为「配额来自快照而非本次真实回源」。

### 涉及文件

- 新增：`quota_persistence.go`、`quota_persistence_write.go`、`quota_total.go`、
  `quota_totals_apply.go`、`dashboard_quota.go`、`model_discovery.go`、
  `model_discovery_views.go`、`model_spec.go`、`model_specs.go`
- 修改：`dashboard.go`、`dashboard_accounts.go`、`management.go`、`balance_scan.go`、
  `models.go`、`upstream_models.go`、`panel.html`、`config.go`、`VERSION`

## 0.2.0 (2026-12-14)

### Feat - 账号续期：贴齐上游实际到期时间 + 插件侧失败退避闸门

- 新增 `deveco/renew_gate.go`（插件侧退避闸门）与 `deveco/renew_backoff.go`（退避阶梯）。
- 根因：宿主刷新失败路径固定按 `refreshFailureBackoff`（5 分钟）重试并**覆盖**插件给出的
  `NextRefreshAfter`，插件自己算的退避窗口完全失效；现改为在 `handleRefreshAuth` 入口做闸门，
  窗口内直接拒绝续期且不打上游。
- 到期贴齐：上游给到期时刻时取 `expiresAt - renewBackoffSafetyMargin`（5 分钟），
  并钳制在 `[now + minRefreshIntervalSecs(300s), expiresAt]`；无 JWT 的凭据不参与贴齐；
  上游不给到期时刻时保留固定 1200 秒兜底节奏。
- 退避阶梯：5 分钟基数、30 分钟封顶；窗口结束时刻同时回写进 `NextRefreshAfter`。

### Feat - 余额耗尽禁用与余额刷新后启用恢复

- 新增 `deveco/balance_guard.go`、`balance_write.go`、`balance_scan.go`、`balance_loop.go`。
- 判据：用账号级 `userHourly` 折叠池；存在任一池 `Total > 0 && Remaining <= 0` 即判定耗尽；
  快照缺失、`Enabled=false`、无有效池（`Total <= 0`）时视为未知且**不动账号**。
- 归属：自有顶层键 `deveco_balance_guard` + `note` 指纹双判据，只改顶层 `disabled`、
  自有键与 `note`，其余字段逐字不动（未改键用 `json.RawMessage` 保留原始字节）。
- 写盘：临时文件 + `os.Rename` 原子替换 + `chmod 0600`；不以 `host.auth.save` 作主通道。
- 同步：禁用与恢复都走「先落盘、再 PATCH 宿主管理 API」；管理 API 失败时保留落盘结果并告警、不回滚；
  `cpa_management_key` 未配置时静默只落盘。
- 手动禁用优先、永不自动恢复：只有带插件归属指纹（`DisabledByBalanceGuard == true`）的账号才允许自动解禁。
- 轮询器：`deveco/balance_loop.go`，周期默认 900 秒、下限 60 秒，独立于面板打开；
  `plugin.quiesce` / `plugin.shutdown` 必须停循环，并配世代守卫 + 活跃实例自检
  （路径前缀 `deveco-provider-v` + `.so`）；宿主查不到自身 path 时放行（未知 ≠ 已退役）。

### Feat - 模型级失败冷却

- 新增 `deveco/cooldown.go`（状态机）、`failure_class.go`（失败分类）、`executor_cooldown.go`（执行器接线）、
  `scheduler.go`（候选剔除）。
- 分类优先级：先看 HTTP 状态码（401/403 → 账号级；404/405 → 模型级；429 → 继续看响应体），
  再看响应体关键词（模型关键词优先于账号关键词）；两者都判不准 → `failureClassNone`，不进冷却表。
- 冷却只存内存、不写盘、不写 DB；键为「账号 ID × 归一化模型名」；阶梯 60 秒基数、10 分钟封顶、成功清零；
  有容量上限（512）与过期清理。
- 生效路径：deveco 声明 `Scheduler: true`，处理 `pluginabi.MethodSchedulerPick`；
  只在本 provider 候选内取号，剔除禁用与冷却候选，返回候选 `ID` 原值（含 `.json`）；
  无候选返回 `Handled:false` 让位宿主内建调度。

### Feat - 模型支持思考推理

- 新增 `deveco/thinking_mode.go`（上游 `thinking_mode` 翻译）、`thinking_inject.go`（请求体注入）。
- 上游唯一有效形态是 `thinking: {"type": "enabled"}`；`enable_thinking` 与 `reasoning_effort` 被静默忽略；
  `disabled` → 403、`auto` → 400。`thinkingPayload()` 直接返回 `{"type":"enabled"}`，不得再套 `thinking` 键。
- `thinking_mode` 的 `on` 与 `configurable` 都判为可开思考；`staticModels` 兜底三条同步补真值。
- 默认开启，但仅对上游声明支持的模型注入；客户端显式传入的 `thinking` 字段原样透传不覆盖。
- 注入落在共享请求体准备层 `prepareModelPayload`；`ThinkingSupport` 只声明 `ZeroAllowed: true`。
- `modelSupportsThinking` 只读缓存 + `staticModels` 兜底，绝不回源发现。

### 涉及文件

- 新增：`thinking_mode.go`、`thinking_inject.go`、`model_catalog_cache.go`、`balance_guard.go`、
  `balance_write.go`、`balance_scan.go`、`balance_loop.go`、`active_guard.go`、`host_bridge.go`、
  `cooldown.go`、`failure_class.go`、`executor_cooldown.go`、`scheduler.go`、`renew_backoff.go`、
  `renew_gate.go`、`config_guard_accessors.go`、`plugin_config_fields.go`、`stream_frames.go`
- 修改：`auth_data.go`、`config.go`、`executor.go`、`login_setup.go`、`model_registry.go`、`models.go`、
  `plugin.go`、`registration.go`、`stream.go`、`upstream_decode.go`、`upstream_models.go`
- 测试：`test/deveco/` 下 9 个测试文件，用例总数 181

### 测试

- 本地门禁：`python -X utf8 scripts/cgo-shim-build.py deveco`（build / vet / test 全绿）。
- 竞态：`CGO_ENABLED=1 go test -race ./...` 通过，无竞争报告。
- 生产 Linux（交叉编译 + nobody 身份执行）：181 PASS / 0 FAIL / 0 SKIP。
- 变异体验证：7 个变异体全部 KILLED。
- 风格回归：`doc/6-review/2026-12-14_002000_deveco-provider五项加固_6-review.md`，结论 `STYLE: PASS`。
