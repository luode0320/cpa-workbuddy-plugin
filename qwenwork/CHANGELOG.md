# QwenWork Plugin Changelog

## 1.0.1 (2026-12-10)

### 变更：上下文字符预算默认关闭（全量透传），三插件统一口径

用户决策：不再默认裁剪历史，缺省即全量透传；需要启用时显式配置。workbuddy / traework / qwenwork 三插件同步。

- `defaultContextCharBudget` 1177600 → **0**（0 = 关闭裁剪，messages 原样透传）。
- 裁剪机制本身零改动：头部保留 2 条并 clamp 到首个工具调用之前、尾部保留最近 20 条，并按官方同款语义注入会话摘要；填正数即按原逻辑生效。
- 推荐启用值 `context_char_budget: 290000`（≈512KB 请求体）；1177600 ≈ 512k token / 2042KB 请求体，首字长尾暴露面明显更高。
- 影响：完全未配置该键的部署，重启/热重载后从「静默裁剪」变为「全量透传」，请求体变大、首字长尾风险上升；显式配置了正数的部署行为不变。
- 面板描述同步为「默认 0 = 关闭裁剪，填正数才启用」。
- 契约测试 `TestDefaultContextCharBudget` 的硬断言由 `!= 1177600` 改为 `!= 0`（防止后人为了压请求体把默认值调回正数）。
- 涉及文件: context_budget.go / payload.go / main.go / VERSION / context_budget_test.go

## 0.2.44 (2026-12-01)

### 变更：上下文字符预算翻倍至 512K token（1,177,600 字符）

用户决策：预算在 588,800 基础上再翻一倍。

- `defaultContextCharBudget` 588800 → **1177600**（512,000 token × 2.30）。
- 对应请求体约 2042KB。这个量级接近首版 1,200,000 字符——首版当年正因「仍落在
  高暴露区」被下调到 460,000、再降到 290,000，本值等于把那轮取舍反转回来：
  ①首字长尾概率回到首版水平（远高于 810KB 档的 44%）；②若上游 maxInputTokens
  小于 512K，超出部分由上游截断，插件侧的裁剪结构未必保得住。回退改回 588800。

### 修复：退化分支不再丢弃 system 与首轮

头尾合计超预算时走「只保留尾部」的退化分支，此前会把整个头部丢掉，system（全局
指令）与首轮需求（原始目标）一并消失，表现为「AI 突然跑偏」且极难归因。

- 退化时补回 `messages[:head]`（head 已 clamp 到首个工具调用之前，不会引入残缺配对）。
- 面板描述同步：`context_char_budget` 的默认值与「最近 20 条」口径（原文写的是 12 条）。
- 新增回归 `TestTrimKeepsHeadWhenHeadOverBudget`；qwenwork 的既有契约测试
  `TestPlanContextTrim_HeaderTailExceedsBudgetFallsBackToTail` 原断言「system 不应出现
  在结果里」，按新契约改为「system 与首轮必须逐字保留」。

## 0.2.43 (2026-11-30)

### 修复：头部保留条数回退至 2，并锁定头部边界不切工具调用链

0.21.37 把 `contextKeepHeadMessages` 由 2 调到 4 时引入了结构性风险：头部是「从前往后
连续保留」，落点停进一组并行工具调用内部时，会切出「声明 N 个调用、只有 1 个结果」的
assistant（0.21.39 已用严格配对清理兜住，请求不再 400，但配额被白烧）。

同构造实测（首轮并发 3 个调用、40 组串行后续、预算 1500 字符）：

| head | 裁剪后保留 | 头部停在 |
|---|---|---|
| 2 | 43 条 | system + 首轮 user（链外） |
| 3 | 41 条 | assistant（声明 3 个调用） |
| 4 | 39 条 | assistant + 第 1 个结果 |

调大 head 反而少保留 4 条——落在链内的配额会被严格配对清理整条删掉，属于纯损耗。

- 默认值由 4 回退至 2（三插件同口径）。
- 新增 `clampHeadBeforeToolChain`：head 只是「意愿上限」，实际生效值压到首个工具调用
  之前，任何偏大的配置都不会切进工具链内部。
- 新增回归 `TestHeadConfigNeverCutsParallelToolChain`：head=2/3/4/8/16 的裁剪结果必须
  与 head=2 完全一致；禁用 clamp 时该用例 FAIL（已哨兵验证）。

## 0.2.42 (2026-11-30)

### Fix - 工具调用配对清理只处理单向，部分缺失同样触发 11148

- 根因：`dropOrphanToolMessages` 只删除「失去 assistant 调用」的无主 tool 结果，没有反向清理。裁剪边界切进并行工具调用链时，会留下声明 N 个、只有 M<N 个结果的 assistant，上游按数量严格校验即回 `11148 tool calls and tool results do not match`。
- 修复：改为严格配对闭合——任一调用没有结果即整条删除该 assistant，其残留结果一并清除。新增 `toolCallList` 统一 `[]any` / `[]map[string]any` 两种形态，避免配对集合因形态不符恒空。
- 测试：新增 `partial_pair_test.go`，覆盖两种 `tool_calls` 形态下的部分配对清理。`cgo-shim-build.py qwenwork` build/vet/test 全绿。

## 0.2.41 / 0.2.40 (2026-11-30，补录)

- 上下文预算统一 588,800 字符（约 256K token）与头部 4 / 尾部 20 保留条数，与 workbuddy 0.21.37 同口径。

## 0.2.39 (2026-11-30)

### Feat - 摘要未就绪时推迟裁剪，消除「无兜底丢历史」窗口

- **问题**: 摘要走后台异步生成，`applyContextSummary` 在无缓存摘要时走「纯裁剪」出口 ⇒ 每个会话**首次超预算那一轮**必然丢掉中段历史且没有 `<conversation-checkpoint>` 兜底。生产实测 `summary_injected=true` 39 次 / `false` 23 次，即 **37% 的裁剪请求是无兜底的**。这是「模型记忆偏差、反复重述需求」的直接来源。
- **改动**: 无可用摘要时**本轮不裁剪**，请求原样全量透传，只登记待摘要区段由后台补；下一轮同会话命中缓存后恢复正常裁剪并注入 checkpoint。
  - 新增 `ctxSummaryOutcome.Deferred`，日志输出 `context trim deferred: budget_chars=... input_chars=... pending_summary=true (摘要未就绪，本轮全量透传，下一轮起裁剪)`。
  - `payload.go` 在 `Deferred` 分支照常把 outcome 挂到 `prep.Summary`，**确保登记不被跳过**（否则推迟会退化为「永远不裁剪」）。
- **代价**: 首次超预算那一轮全量打上游（即旧有的 70 万 token 慢请求形态）。接受依据：首字与输入规模的因果已于 2026-11-29 受控实验证伪（`cache_ratio=1.000` 时首字仍 19s），而语义完整不可妥协。
- **安全阀**: 客户端显式关闭摘要（`context_summary_enabled=false`）时**仍走纯裁剪**——否则等于静默关掉预算。由 `TestApplyContextSummary_NoCache_SummaryDisabledStillTrims` 锁定。

### Fix - 头尾超预算时恢复「只保留尾部」降级，与 workbuddy / traework 一致

- 0.2.38 在此处提前 `return plan, false`（全量放行），导致三插件行为分叉。现移除该提前返回，让控制流落到已有的 `remaining < 0` 退化分支——该分支在 0.2.38 之前就存在，只是被挡住。
- **对齐确认**: `shrinkTailToBudget` + `remaining < 0 → dropOrphanToolMessages(norm[keepTail:])` 与 `workbuddy/context_budget.go:134-142`、`traework/context_budget.go:135-142` 逐行一致。
- 保留尾部比放行更安全：只删整条消息、不改内容，模型能感知缺失；同时给出确定上限。
- **三插件裁剪现状对齐**: 均无正文截断、均有滑动窗口 + 头尾保留(2/12) + 只保留尾部降级。默认预算 qwenwork 460000 / workbuddy、traework 290000；摘要注入仅 qwenwork 有。

### 验证

- `cgo-shim-build.py qwenwork` build/vet/test 全绿。
- 新增/改写用例：`TestApplyContextSummary_NoCache_DeferredWithoutTrim`（推迟裁剪 + 仍登记待摘要）、`TestApplyContextSummary_NoCache_SummaryDisabledStillTrims`（安全阀）、`TestPlanContextTrim_HeaderTailExceedsBudgetFallsBackToTail`（降级到尾部 + **任何路径不得改写正文**）。
- 会话键用例加 `withContextSummaryDisabled` 隔离：推迟裁剪会让「超预算必须裁剪」的断言失效，需显式关闭摘要来测裁剪本身。

## 0.2.38 (2026-11-30)

### Fix - 移除「正文截断」保底，头尾超预算时改为放行全量透传

- **现状核查（决定性）**: 生产与 workbuddy 两侧日志里 `clamped=true` **累计 0 次**（104 次裁剪全部 `clamped=false`），裁剪请求的 `kept` 最小值 188 条，离触发条件（头 2 + 尾 12 合计超 460K 字符）极远 ⇒ **真实流量从未走到这条路径**。
- **移除理由（三条）**:
  1. **它服务的假设已被证伪**: 该保底诞生于 0.2.29 的「70 万 token 首字 30s」排查，目的是把输入压进预算以降低首字。2026-11-29 受控实验（`doc/5-tests/2026-11-29_232000_minimax缓存假设受控验证.md`）证明 `cache_ratio=1.000` 时首字仍达 19s，**压小输入不换来首字收益**；`cache_ratio` 与 TTFT 的 Pearson r=0.050。
  2. **静默破坏语义**: `clampMessagesToBudget` 截断正文后**不追加任何标记**，模型拿到半句话却无从察觉，会基于残句正常推理，表现为「回答质量莫名下降」，极难归因。对比摘要路径的 `<conversation-checkpoint>` 明确告知「Treat it as historical context」，两者标准不一致。放开只是慢，截断会错。
  3. **零触发等于零验证价值**: 为假想场景维护一段有语义风险的代码是负担。
- **改动**: `planContextTrim` 的两处 `clampMessagesToBudget` 调用点改为 `return plan, false`；删除 `clampMessagesToBudget` 与 `truncateRunes`（含 42 行实现 + 注释）。头尾合计超预算时**放弃本次裁剪、请求原样全量透传**，由上游静默钳制兜底（上游对超长输入不报 400，不会把请求改坏）。
- **保留项**: `clamped` 字段保留（恒为 false），仅用于维持 `payload.go` 的 `clamped=%t` 日志格式——删字段会让既有「clamped=true 为异常」的监控规则失去锚点。同时它仍是哨兵：日志里一旦出现 `clamped=true`，说明有人重新引入了正文截断，需立即复核。
- **未改动（重要）**: **滑动窗口裁剪（0.2.30）完全保留**。它真实生效（input p50 382,288→141,659、≥200K 条目 2,513→6），只是不再有「截断正文」这条兜底分支。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；`context_clamp_test.go` 重写为锁定新契约——`TestPlanContextTrim_HeaderTailExceedsBudgetPassesThrough`（头尾超预算必须放行、且**任何路径不得改写正文**）、`TestPlanContextTrim_TooFewMessagesPassesThrough`（条数不足时放行）、`TestPlanContextTrim_ClampedIsAlwaysFalse`（clamped 恒 false，防止重新引入）；`TestPrepareUpstreamBody_SessionKeyUnaffectedByHardTrim` 改用「中间段全裁、首条 user 居中被裁」的构造，继续锁定会话键基于客户端原文。
- **哨兵**: S28（裁剪方向）、S29（会话键基于原文）均正常 FAIL-HIT，未被本次改动影响。注：S17/S18（NO-HIT）与 S19（anchor 缺失）在本次改动前的基线提交上同样失败，属既有问题，与本轮无关。

## 0.2.34 (2026-11-29)

### Fix - 会话级恒定 trace 让上游把并发请求当成同一 turn 串行排队（首字 20~155s 根因）

- **生产观测（决定性证据）**: 用 `workbuddy-token-usage` 拉最近 2h 逐条记录，出现一组对照鲜明的样本：同一会话、同模型 `minimax-m3.1-flash`、`input=166749`、**`cached=166656`（缓存命中 99.94%）**，首字仍是 **40.3s**，总耗时 2m35.63s；同一时刻上游自报 `X-Envoy-Upstream-Service-Time=19919`（仅 19.9s）。缓存命中近满 ⇒ prefill 可忽略，差额 20s 只能来自**等待**。另一条同批次样本首字 **155.0s**、`cached=166656`。
- **根因**: 0.2.25 把 `x-mm-client-request-id` / `x-mm-client-trace-id` 改成**会话级恒定**（都取 sessionID），假设「上游按这些头做实例亲和，每请求随机等于每请求换实例、KV 每次都要搬回本地」。该假设被数据否定：
  1. 缓存命中率与首字无关甚至反向——命中 ≥90% 的请求首字 >8s 占 **33.0%**，命中 <50% 的只占 **20.4%**（若真是 KV 没搬回本地，高命中应当更快）；
  2. 会话级恒定 trace 让上游把**不同请求当成同一 turn**：生产日志里单个 `X-Mm-Trace-Id=1ec0cbb0…` 被 **86 条**慢请求复用（次高 37/31/30 条）。上游对同一 turn 的并发请求是**串行排队**的；
  3. 输入规模也不是主因——把输入压到 50K token 以内，首字 >8s 仍占 **12.4%**。
- **修复**: `maasAffinityHeaders` 改回官方语义——`request-id` 与 `trace-id` **每请求唯一**（每次调用就是独立 turn），`request-set` 保持会话级恒定（官方它就是「同一对话的多轮」标识，不参与 turn 判定）。`traceparent` 的 trace 段与 `x-mm-client-trace-id` 同源、span 段每请求唯一。
- **验证**: `affinity_test.go` 重写为锁定正确语义（`TestMaasAffinityHeaders_PerRequestTurnIdentity` / `TestMaasAffinityHeaders_TraceReuseIsBounded` 连续 200 次生成要求 trace 两两不同 / `TestApplyMaasHeaders_TurnHeadersVaryPerRequest`）；`cgo-shim-build.py qwenwork` 全绿。

### Fix - 余额不足被误判成软限流，100% 失败账号每 10 分钟复活一次

- **生产观测**: 24h 内 5 个账号（u7d227baa / u1fef651f / uad9e6102 / ue452661e / uc206dd68）各 33~37 次尝试**全部 429、一次成功都没有**，却持续被调度选中，每次失败都触发换号——正是「频繁失败、频繁切换账号」。
- **根因**: 上游权威响应是 `429 {"error":{"code":"balance_insufficient","message":"insufficient balance","type":"insufficient_quota"}}`，而 `hardCreditMarkers` 里只有 `insufficient credit` / `quota exceeded` 等，**不含** `insufficient balance` / `insufficient_quota` / `balance_insufficient` ⇒ `isHardCreditError` 返回 false ⇒ `isSoftRateLimit(429)` 返回 true ⇒ 账号被判「软限流」，只走阶梯冷却（封顶 10 分钟）、到期自动复活，永远不会被认定为余额耗尽，`reconcileByUID` 也不会禁用。
- **修复**: `hardCreditMarkers` 补 `balance_insufficient`、`insufficient_quota`、`insufficient balance`、`余额不足`、`余额不够`、`账户余额不足`。纯限流文案（`rate_limit_exceeded` / `too many requests` / `throttled`）仍走软路径，避免把健康账号逐个禁用。
- **验证**: 新增 `credit_markers_test.go`（6 组余额不足形态必须判硬、3 组纯限流必须仍判软、402 语义不变）。

### Fix - 持续失败账号升级为 30 分钟长冷却

- **背景**: 阶梯冷却封顶 10 分钟，到期账号自动复活重新参与路由。对**偶发**失败这是对的（抖动过去就好了），对**确定性**失败（余额耗尽、凭据失效）就是纯浪费：每次复活都要再失败一次、再触发一次换号。
- **修复**: 新增 `failoverQuarantineAfter = 8`（走完一轮完整阶梯后仍失败才升级，避免上游一次短抖动就把健康号打进长冷却）与 `failoverQuarantineWindow = 30m`（远长于阶梯上限，足以让故障账号退出主循环；又短于「当日禁用」，修复后无需重启即可自然回归）。`failoverCooldownFor` 在该阈值以上返回长冷却。
- **验证**: `accountFailover_test.go` 阶梯用例更新（7→420s、8 及以上→30m），并新增「长冷却必须严格长于阶梯上限」断言。

### Fix - 慢账号判定只有相对判据，全池一起慢时无人被判慢

- **生产观测**: 全池首字 p50 已到 4.6~5.3s、p90 14~15s、>8s 占 **28.7%**，而 24h 内只有 **9 条** `slow cooldown` 日志。用户口径是绝对的：**首字 >8s 就是异常**。
- **根因**: 原实现只有相对判据（`median >= 同池 P25 基线 × 2.5`），注释还明确写着「全池一起变慢时基准同步抬高，无人被判慢——这正确表达了『上游整体拥堵不是某个账号的问题』」。但全池拥堵时这个机制就**完全静默**，慢请求照旧。
- **修复**: 新增绝对判据 `slow_absolute_ttft_ms`（默认 **8000**，填 0 关闭）。与相对判据是**或**关系：绝对判据兜住「全池都慢」，相对判据保留「全池健康但某个号明显更慢」。日志增加 `absolute=%t` 便于区分是哪条判据触发。配置解析、面板字段、`setLoadedSlowConfig` 签名同步扩展。
- **验证**: 新增 `TestSlowAccount_AbsoluteThresholdCoolsAllSlowPool`（全池 20s 至少判慢一部分）、`TestSlowAccount_AbsoluteThresholdIgnoresFastPool`（全池 3s 不误伤）、`TestSlowAccount_AbsoluteThresholdDisabledByZero`；原 `TestSlowAccount_AllSlowPoolDoesNotCoolAnyone` 语义收窄为「相对判据不误伤」。

### Fix - 裁剪报告「已裁剪」却几乎没删东西，输入仍超预算

- **生产观测**: 日志出现 `dropped_messages=0 kept=92 budget_chars=460000 input_chars=507647`、`dropped_messages=1 kept=182 input_chars=470357` —— 报告已裁剪却只删了 0~1 条，上游照旧收到 70 万 token。
- **根因（两处）**: ① 消息条数 `<= head+tail+1`（14+1）时直接 `return false`，等于「消息少但单条巨大」的请求**完全不裁剪**；② 消息是不可分割的最小单位，当头部 2 条 + 尾部 12 条本身就超过整个预算时，无论怎么删中间段都压不下来。
- **修复**: 新增 `clampMessagesToBudget` 保底——条数不足以删时改走**正文截断**，从最旧到最新逐条截短，**最后一条（当前轮次）永不截断**；`truncateRunes` 保证不切坏 UTF-8 多字节字符（直接 `s[:n]` 会把中文切成半个字符，JSON 序列化后变替换字符，上游可能 400）。裁剪日志增加 `clamped=%t`。
- **验证**: 新增 `context_clamp_test.go`（尾部巨型消息必须进预算且末条逐字保留 / 头尾必然超预算时触发 clamped / 当前轮次独占超预算时放弃截断 / 不修改入参 / UTF-8 完整 / 未超预算不误伤）。
- **注**: 默认预算维持 `460000` 不变。曾按「1.51 token/字符」把它下调到 130000，但同日分桶统计显示输入规模**不是**首字主因（压到 50K token 内 >8s 仍占 12.4%），故回退该调整，只在注释里记下真实换算比。

## 0.2.33 (2026-11-29)

### Fix - 后台摘要不再与主请求抢上游账号槽位

- **生产观测**: 超预算长会话里，摘要请求带着**整段待摘要历史**（约 46 万字符 / 13 万 token）与主请求并发打同一个账号。上游按账号分配并行槽位、超额不报错而是排队 ⇒ **首字被顶高**，这正是「越聊首字越慢」的成因之一。0.2.31/0.2.32 只解决了「同会话重复生成」，没解决「摘要与主请求同时抢槽位」。
- **根因（两处）**: ① `runContextSummary` 调用前执行 `accountLoadAcquire(accountIdentity(sa))`，把一个 13 万 token 的摘要请求计入账号在跑数 ⇒ 主请求那一刻被调度层当成「这个号已满」而换号或排队；② 摘要任务在登记瞬间就启动，不避让该会话的请求突发。
- **修复**: ① 摘要请求**不再占用账号在跑计数**（它有独立的全局并发上限 `contextSummaryMaxConcurrent`，不靠主请求的在跑数限流）；② 新增 `waitContextSummaryIdle` 闸门：摘要开跑前轮询该账号在跑数，归零才启动，等待上限 `contextSummaryIdleWait`（5 分钟），超时放弃本次摘要并留痕 `context summary skipped: account busy`（下一轮会重新登记）。
- **取舍**: 宁可少一份摘要，也不与主请求抢上游槽位——摘要是「补语义」的优化项，首字是用户可感知的主指标。
- **验证**: 新增 `TestWaitContextSummaryIdle_BlocksWhileAccountBusy`（在跑时必须等满上限后放弃、释放后必须放行）与 `TestWaitContextSummaryIdle_NilAuth`；`cgo-shim-build.py qwenwork` build/vet/test 全绿；哨兵新增 S38（删掉闸门调用必须 FAIL）、S39（闸门判据写反必须 FAIL）。

## 0.2.32 (2026-11-29)

### Fix - 同一会话的待摘要区段不再重复生成摘要

- **生产观测（0.2.31 上线后当日）**: 同一会话在 3 秒内生成了**两份**摘要（日志 `context summary ready: session=msg:050d2fe47ee7903a covered=1169` 出现两次，chars=8960 / 8965）。根因是 `enqueueContextSummary` **没有会话级去重**：摘要尚未就绪期间到达的每个请求都会再登记一个后台任务（全局并发上限 2，故最多两份同时在跑，第三份被上限丢弃）。
- **代价**: 摘要请求会带上**整段待摘要历史**（生产实测 `dropped_messages=1167`、`budget_chars=460000`，约 46 万字符 / 13 万 token）⇒ 重复登记等于重复烧上游额度；且每个摘要任务会 `accountLoadAcquire` 占住一个**账号在跑槽位**，与主请求抢同一个账号 ⇒ 直接抵消「摘要不阻塞首字」的设计目标。
- **修复**: 引入会话级在跑去重——`claimContextSummarySlot` / `releaseContextSummarySlot` 成对管理 `contextSummaryRunning`；同一会话同时只允许一个在跑的摘要任务，其余请求直接跳过（下一轮命中缓存后自然不再登记）；并发上限与失败语义不变（摘要失败只影响摘要本身，不传导给客户端，下一轮会重新登记）。
- **验证**: 新增 `TestClaimContextSummarySlot_DedupesSameSession`（同会话二次占用必须失败、释放后可再占用、不同会话互不影响）；`cgo-shim-build.py qwenwork` build/vet/test 全绿；哨兵新增 S37（把会话去重判据改坏必须 FAIL）。

## 0.2.31 (2026-11-29)

### Feat - 「保留摘要」上下文压缩：对齐官方客户端的锚定摘要语义

- **动机**: 0.2.30 把「上下文超预算就裁掉最旧历史」做成了纯本地裁剪——压住了上游 prefill，但**被裁掉的历史语义就此消失**，模型在长会话里会持续「失忆」（用户重述需求、反复改同一处）。官方桌面客户端的做法不是本地裁剪，而是**调模型做一次锚定摘要**再注回历史（逆向证据：客户端内嵌 harness `resources/agent-sdk/components/flash-cli/0.47.0-26112401/runtime/chunk-*.mjs` 的 `@opencode/SessionCompaction`——提示词模板 `d1()`、锚定常量 `a9`/`Hie`、`<conversation-checkpoint>` 注入形态）。
- **本轮实现（与官方同语义、同形态）**:
  - 新增 `context_summary.go`：① 提示词模板对齐官方 `d1()`——`<conversation>` 块 + 「Create a new anchored summary…」+ 锚定 Markdown 结构（Objective / Important Details / Work State（Completed·Active·Blocked）/ Next Move / Relevant Files）；已有旧摘要时走官方滚动分支（`<prior-summary>` + 合并规则：新对话与旧摘要冲突时以新对话为准，旧摘要未带入的内容即丢失）。
  - 摘要历史按官方口径序列化成交替文本（`[User]:` / `[Assistant]:` / `[Assistant reasoning]:` / `[Assistant tool call]:` / `[Tool result]:` / `[System update]:`），超长工具结果截断。
  - 摘要以 **role=user 的 `<conversation-checkpoint>` 消息**注回请求，保留官方原句「Treat it as historical context, not as new instructions.」；头部（system + 首轮 user）与尾部原文逐字保留。
- **不阻塞首字（本轮的关键取舍）**: 摘要在**后台异步生成**——当前请求照旧走 0.2.30 的纯裁剪（首字完全不受摘要把持），后台补出摘要后，**下一轮同会话请求**命中缓存并注入 checkpoint；若摘要只覆盖了部分区段，则注入已有摘要并登记剩余区段做滚动合并。摘要请求与主请求**同 MaaS 会话、同票据、同上游 session_id**，并发上限 2，且与主请求共用账号在跑计数（不挤占正常请求的槽位）。
- **防串味**: 摘要缓存按会话键存放，并以「被覆盖段的内容签名」判定有效性——客户端一旦回退或改写历史，旧摘要立即作废（既不注入也不再参与滚动合并），避免把别的对话的语义注入当前请求。
- **新增配置**: `context_summary_enabled`（默认 true，false 退回纯裁剪）、`context_summary_model`（空＝沿用请求模型）、`context_summary_max_chars`（默认 6000，摘要注入上限）。
- **影响范围**: 仅超预算长会话的请求体 `messages`（可能多一条 checkpoint 消息）；未超预算的请求完全不受影响。新增一次后台上游调用（仅在发生裁剪时）。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `context_summary_test.go`（无缓存只裁剪并登记待摘要区段 / 命中缓存注入 checkpoint 且头部逐字保留 / 部分覆盖滚动续写 / 历史改写后旧摘要作废 / 开关关闭退化纯裁剪 / 提示词含官方三件套与滚动分支 / 序列化标记 / 签名随内容变化 / completion 正文提取 / 缓存容量淘汰 / 摘要请求不带 tools）；`context_budget_test.go` 增补极端预算下「会话键仍基于客户端原文」用例；哨兵反证新增 S30~S36 七条，并修正 S5/S29 的失效锚点。

## 0.2.30 (2026-11-28)

### Feat - 请求上下文预算：对齐官方客户端的压缩行为，压住上游 prefill 与首字

- **根因（本轮最终定位）**: 上游首字随输入 token **线性增长**——实测 `TTFT ≈ 3090 + 10.20 × input(K)`，且上游模型服务自身耗时（响应头 `X-Envoy-Upstream-Service-Time`）4.7~14.7s，换算约 **43ms/K token** ⇒ 70 万 token 的首字约 30s。**官方客户端有 `context_config`（1M/200K/400K），接近上限即压缩历史**；本插件此前**全量透传**，同一会话每轮重发完整历史、输入随轮次线性膨胀 ⇒ **「直接用 QwenWork 客户端不慢、我们慢」的差就在这里**：官方发给上游的是压缩后的上下文。
- **修复**: 新增 `context_budget.go`——超预算时裁掉**最旧的中间历史**，永远保留 system、首轮 user 与最近 12 条；被裁 `assistant.tool_calls` 对应的 tool 结果成对清理（否则上游按 `tool_call_id` 校验会 400）；长会话末尾单轮即超预算时先把尾部削短但保住最后一条。裁剪是纯本地操作，零额外 token、零额外延迟（不做模型摘要）。新增配置项 `context_char_budget`（默认 **460,000 字符 ≈ 200k token**，按实测 1 token ≈ 2.30 字符校准；填 0 关闭裁剪 = 恢复全量透传）。裁剪只在请求预处理层做，流式/非流式两条路径共用同一个入口。
- **会话身份保护（关键）**: `prepareUpstreamBody` 现在返回**原始**请求体的浅拷贝供会话键派生——裁剪会改写 `messages`，若用裁剪后的对象派生会话键，同一对话的票据与上游会话会随裁剪结果漂移（每轮重建票据、失去上游会话绑定）。头 2 条恒保留 ⇒ 首轮 user 消息不动 ⇒ 会话键逐条稳定（有单测锁定）。
- **影响范围**: 请求体的 `messages` 内容（超预算时）；其余字段、路由、票据、协议均不变。裁剪时打点日志（`dropped_messages` / `kept` / `budget_chars` / `input_chars`），便于按实测换算比再校准。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `context_budget_test.go`（未超预算零裁剪 / budget=0 关闭 / 只裁中间保住头尾 / tool 配对清理 / 预算可配置且负数忽略 / 默认取值 / **裁剪不改变会话键**）；哨兵反证新增 S28（裁剪方向反了：从旧往新累计）、S29（会话键改用裁剪后对象）两条。

## 0.2.29 (2026-11-28)

### Feat - 把「上游在首字前到底做了什么」变成可见事实

- **动机**: 首字延迟排查卡在死结上——插件侧 TTFT 与客户端首帧时间逐条一致（只差 ~0.2s），但**看不出上游在首帧之前做了什么**。生产统计进一步确认：同会话 TTFT 序列的 lag-1 自相关 **-0.018**（无会话粘性/实例亲和 ⇒ 0.2.25 的亲和头假设被证伪），而**相邻慢请求间隔中位 46s、83% ≤120s** ⇒ 上游是**潮汐式排队**。要继续推进，只能先把上游的行为看清楚。
- **两个现成的观测缺口（本轮补上）**：
  1. `hostHTTPDoStream` **本就返回上游响应头**，但 pump 里写的是 `stream, statusCode, _, err := …` ⇒ 响应头被直接丢弃；
  2. SSE 扫描器对不认识的行直接 `continue` ⇒ 上游若在首个内容帧之前发出**排队/路由事件**（社区记载上游存在带 `request_set_id` 的排队事件），我们一直在忽略它。
- **修复**: 新增 `sse_signature.go`——① `upstreamHeaderSummary` 摘出上游响应头白名单（`x-*` / `ratelimit-*` / `retry-after` / `content-type` / `server` / `via`，取值截断 80 字符）；② `sseFrameSignature` / `sseLineSignature` 产出帧的**结构签名**（顶层键名 + `event`/`type`/`status`/`object`/`index`/`error.code` 等枚举型标识）；③ collector 记录首帧前最多 3 帧签名；④ 慢请求日志新增 `upstream=[…]` 字段。
- **隐私红线**: 签名只含**键名**与**枚举型标识**，消息内容、增量文本、token 一律不落日志；响应头只取白名单，凭据类头（authorization / cookie / set-cookie）显式排除。两条都有单测锁定。
- **影响范围**: 仅观测（日志与内存缓冲），不改请求构造、不改路由、不改响应。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `sse_signature_test.go`（签名含键名与标识 / **内容不泄漏** / 各类 SSE 行形态 / 响应头白名单且无凭据 / prelude 帧数上限）；哨兵反证新增 S26（prelude 不限帧数）、S27（响应头白名单放宽到凭据头）两条。

## 0.2.28 (2026-11-28)

### Feat - 采集「前缀缓存创建量」（区分缓存复用与缓存整体重建）

- **动机**: 只看「缓存命中数」无法区分两种完全不同的状态——**缓存被复用**（首字只付新后缀的 prefill）与**缓存被整体重建**（每次都重付全量 prefill，正是 45~71 万 token 场景下首字 >10s 的机制）。上游在 Anthropic 协议形态下把该数放在 `prompt_tokens_details.cache_creation_input_tokens`（官方模型目录亦记载 `cache_creation_input_tokens` 与 `cache_type: "ephemeral"`）。
- **缺陷**: `usage.Detail.CacheCreationTokens` 一直写进用量 feed，但 `usageDetailFromMap` **从不解析它** ⇒ 该字段**恒为 0**，监控侧完全看不到「缓存是否被重建」。
- **修复**: `usageDetailFromMap` 解析 `prompt_tokens_details.cache_creation_input_tokens` 与顶层 `cache_creation_input_tokens`。
- **影响范围**: 仅用量采集口径；不改请求构造、不改路由。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增一条断言（命中数与创建量同时解析）。

## 0.2.27 (2026-11-28)

### Fix - 兜底 MaaS 入口对齐官方客户端 + 补齐设备 UA 头

- **缺陷一（真实 bug）**: `maasDefaultBaseURL` 写的是 `https://maas.xiaoluozi.cn`，而官方桌面客户端的 `DEFAULT_MAAS_BASE_URL` 是 **`https://api9.qwenwork.cn`**（逆向证据：`D:\qwork\QwenWorkCN\2.2.1-26112604\resources\app.asar` → `out/main/main.js`）。两者属**不同 route family**（官方常量表里 `maas.xiaoluozi.cn` 属 legacy/qwenwork 族），社区早已记载该兜底值**实测 401**。⇒ 签发响应一旦缺 `base_url`，本插件必然 401，而官方客户端不会。
- **缺陷二**: 官方出站头白名单（`ALLOWED_HEADERS`）含 `x-mm-device-ua`，主链路也会发；本插件此前不发。补 `x-mm-device-ua`（如实标注自身与运行平台，不冒充官方桌面客户端 UA）。
- **影响范围**: 仅出站请求头与兜底常量；不改变正常路径（签发响应带 `base_url` 时仍以响应为准）。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增两条断言（兜底入口与官方一致且不得使用实测 401 的 legacy 入口；`x-mm-device-ua` / `x-mm-device-type` 必须发出）。

### 已知未解（本轮排查结论，登记）

用户口径「输入 45~71 万 token 时首字 30s / 160s 不应该出现，正常都在 10s 以下」。本轮把插件侧能控的差异全部核对完，**剩余部分未能在插件侧定位**，已排除：
- 插件自身对首字的加工：插件侧 TTFT 与客户端首帧时间逐条一致（7.8s vs 8.0s）⇒ 插件只加约 0.2s；
- 上游重试放大：91 次上游尝试 / 82 次客户端请求 = 1.11×；
- 上下文规模 / 账号 / 会话 / 前缀缓存命中四个维度与首字均无相关性；
- 上游入口集群：生产实际外连 163.181.78.145，与官方默认入口同网段 ⇒ **同一组 MaaS 入口**；
- 账号并发超发（traework 那套槽位排队机制）：本插件三个窗口的**单账号在飞并发恒为 1**，机制不成立。

**剩余最可能的差异（需用户决策是否投入）**：官方客户端按模型目录对 `minimax-m3.1-flash` / `qwen4-max` 走 **`anthropic/messages`** 协议，本插件统一走 `openai/chat-completions`（网关两种都收，但内部路径不同）；另外官方必发 `x-qwenwork-app-mode`（运行模式 id，由服务端 profile 下发、动态），本插件不臆造该值。要验证需要「同 body 双协议 A/B」，属新增能力（响应格式需转译），工程量不小。

## 0.2.26 (2026-11-28)

### Fix - 按账号在跑请求数平摊并发（上游槽位排队 → 首字延迟 lottery 的根因）

- **现象（0.2.24 生效后实测）**: 同账号 + 同一会话 + 99.8% 前缀缓存命中，首字仍在 **5.9s~23.2s** 之间大幅波动（连续 20 次：7955 / 15280 / 18778 / 7899 / 23184 / 7382 / 6323 / 6655 / 9415 / 7051 / 11382 / 5882 / 6496 / 6924 / 11002 / 7721 / 6917 / 10700 / 8175 / 8343 ms）。**上下文规模、账号、会话、缓存命中四个维度与首字均无相关性**。
- **根因**: 上游按账号分配并行槽位，**超出额度的请求不报错，而是在账号侧静默排队**，表现为首字延迟升高而错误率健康。本插件原先的选号只看「轮询轮到谁」与「会话绑定在谁身上」：① `pickActiveAuth` 是 `activeAuthRR` 单调轮询，与真实负载完全解耦；② `pickSessionAuth` 粘性命中后**无条件**复用绑定号，同一会话的并发子请求因此全部压到一个号上；③ 没有任何地方记录「某个账号正在服务多少个请求」，调度层天然看不到负载。⇒ 与「同一会话的并发子请求压满一个号、超槽位后排队」完全吻合（同仓 `traework` 插件 2026-11-10 已就同一机制落地 0.5.42 修复，见 `doc/4-bugs/2026-11-08_210000_traework首字延迟与生成耗时偏高根因分析.md` 第十九~二十一节）。
- **修复**: 新增 `account_load.go`——在跑请求计数（`accountLoadAcquire` / `accountLoadRelease` / `accountLoadOf`）+ `pickLeastLoaded` + `pickLessLoadedThan` + 单账号在飞软上限 2（与上游默认槽位对齐）；`pickActiveAuth` 改为按真实负载平摊（面板选择只作平级优先，不再无条件直通）；`pickSessionAuth` 粘性命中后在跑数 < 2 才复用，超限且池中存在更闲的账号则改绑并写回绑定表（全池同样忙时保持原绑定，避免来回抖）；流式/非流式/同步收集三条路径都在请求生命周期内记账。
- **安全性依据**: 生产实测快/慢两组的 `cache_ratio` 均为 0.999 且分属不同账号 ⇒ **上游前缀缓存跨账号共享**，把并发摊开不会丢缓存；这是「负载平摊可安全实施」的前提。
- **影响范围**: 仅选号逻辑与请求内记账；不改请求体、不改协议、不改票据与会话键语义。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `account_load_test.go`（配对自增自减、幂等双释放、空闲优先、平级保序、严格更闲、超限改绑并写回、全池繁忙保持绑定、粘性未超限保持）。

## 0.2.25 (2026-11-28)

### Fix - 亲和类客户端归因头由「每请求随机」改为「会话级恒定」（首字 5.9s~23.2s 波动的根因）

- **现象**: 用户口径「输入 45~71 万 token 时首字 30s、160s 不应该出现，正常都是 10s 以下」。0.2.24 生效后按插件 feed 实测：**同一账号 + 同一会话 + 99.8% 前缀缓存命中**，首字仍在 **5.9s ~ 23.2s** 之间大幅波动（连续 20 次：7955 / 15280 / 18778 / 7899 / 23184 / 7382 / 6323 / 6655 / 9415 / 7051 / 11382 / 5882 / 6496 / 6924 / 11002 / 7721 / 6917 / 10700 / 8175 / 8343 ms）。
- **逐项排除（都不是原因）**: 上下文规模（71 万 token 的 p50 只比小请求慢一点）、账号（换号仅 1/27 且那次最快）、会话（同一会话内波动）、缓存命中（full 99.8% 的组 >10s 率 36%，miss 组只有 1 条）、插件缓冲（插件 TTFT p50=7955ms 与客户端 frt p50=7994ms 逐条一致 ⇒ 插件对首字只加 ~0.2s）。
- **根因**: 波动只能来自「这次请求有没有落到持有该上下文的上游实例」。而插件可控的只有请求头里的**亲和类字段**——官方桌面客户端把 `x-mm-client-request-id` / `x-mm-client-trace-id` / `x-mm-request-set` 做成**每 turn 恒定**（同一 turn 的多次模型调用共用），本插件此前却是**每请求随机 UUID + 随机 trace id**，等于每次请求都换一个「调用身份」；若上游按这些头做实例亲和 / 缓存局部性路由，请求就会在持有该 KV 的实例之间轮转，每次都要把 KV 搬回本地。
- **修复**: 新增 `maasAffinityHeaders(sessionID)`，从**上游会话标识**（票据回填的 `session_id`，同一对话恒定）派生亲和头：`x-mm-client-request-id` = 会话 ID、`x-mm-client-trace-id` = 会话 ID 的 sha256 前 32 位 hex、`x-mm-request-set` = 会话 ID（**本插件此前完全不发**）；另补 `traceparent`（OTel 形式，trace 段会话级恒定、span 段每请求唯一），既保留每请求可区分性又不破坏亲和。无会话标识时退回每请求随机（保持既有行为）。
- **影响范围**: 仅出站请求头；不改请求体、不改路由、不改上游协议语义。
- **验证**: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `affinity_test.go`（会话级恒定 / 不同会话取值不同 / 无会话退回随机 / traceparent 四段且 trace 恒定 span 唯一）；哨兵反证新增 3 条（S17 亲和头退回每请求随机 / S18 request-set 缺失 / S19 traceparent trace 段随机）逐条改坏均真实命中。

## 0.2.24 (2026-11-28)

### Feat - 持续监控补齐：前缀缓存字段提取 + 首字慢埋点 + 票据签发留痕

- 背景: 0.2.23 把首字延迟（TTFT）测准之后，按用户口径「首字大于 10s」复测生产流量（new-api 上游真值，82 请求）：修复后仍有 **39.0%** 的请求首字 >10s。逐项拆解证明**残留部分不在插件侧**：① 插件侧 TTFT 与客户端首帧时间逐条一致（7.8s vs 8.0s）⇒ 插件对首字只加约 0.2s、零缓冲；② 上游尝试放大仅 1.11×（91 次上游尝试 / 82 次客户端请求）⇒ 不是重试风暴；③ 慢/快两组的前缀缓存命中率完全相同（0.996 vs 0.996）⇒ 缓存不是区分因子；④ 与账号、会话间隔、并发度均无相关性。
- 缺陷: 插件只读 `usage.cached_tokens`（顶层），而上游实际把前缀缓存命中数放在 **`usage.prompt_tokens_details.cached_tokens`** ⇒ 插件 feed 与面板的缓存命中**恒为 0**（生产实测上游回报 99.6% 命中，插件侧显示 0），监控口径直接失真，连「首字慢是缓存没命中还是上游慢」都分不出来。
- 修复: `usageDetailFromMap` 补 OpenAI 形态的 `prompt_tokens_details.cached_tokens` / `cache_read_input_tokens`，并保留 Anthropic 顶层 `cache_read_input_tokens` 与顶层 `cached_tokens` 两种回退。
- 新增埋点（只观测、不改行为）：
  - **首字慢留痕**：首字 >10s（与用户口径一致）时按账号节流打一条 `slow first token`，含账号/上游模型/首字/总耗时/输入 token/缓存命中数/缓存命中率/输出 token/思考 token；
  - **票据签发留痕**：MaaS 票据按「账号×上游会话」分片，正常形态是每对话签一次、后续命中缓存；签发/轮换按 60s 节流打一条 `maas ticket minted`，用于识别「退化成每请求重签」这类回归。
- 影响范围: 仅 qwenwork 插件内部；不改变请求构造、不改变路由、不改变任何对外协议。
- 验证: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 `observability_test.go`（缓存字段三形态解析、阈值行为、节流行为）；哨兵反证新增 3 条逐条改坏全部真实命中。

## 0.2.23 (2026-11-28)

### Fix - 推理请求「慢 + 排队」：会话身份在上游侧落地 + 慢号让位机制复活 + 排队/模型池忙分类纠正

- 现象: 经本插件调用 QwenWork 时部分推理请求很慢且排队；同一客户端直连 QwenWork 官方无此现象。生产取证（2026-11-28）: 用量 feed 里 qwenwork 的 TTFT p50=0ms / p90=1ms（同期 traework 5063ms、workbuddy 11796ms）；latency p99=65s、max=104s；new-api 侧 use_time p99=125s、max=260s，8.9% 的请求 ≥40s；CPA 宿主日志出现 `duration=3m3.755s err=upstream 504: stream timeout`；流量 100% 集中在单一账号；容器 24 小时内零条 `slow cooldown entered`（同期 traework 多条）。
- 根因一（会话身份在上游侧没落地）: 本插件的 MaaS 票据按「账号×会话」签发，但出站请求只发 `Authorization` + `Content-Type` + `Accept`，**从不发 `x-session-id`，也不发官方客户端的 `x-mm-*` 客户端归因头**。官方桌面客户端（逆向证据：`D:\qwork\QwenWorkCN\2.2.1-26112604\resources\app.asar` → `out/main/main.js` 的 `buildAuthenticatedUpstreamHeaders` / `buildUpstreamHeaders`）必发 `x-session-id` 与 `x-mm-client-request-source` / `x-mm-device-type` / `x-mm-client-request-id` / `x-mm-client-trace-id`。缺会话绑定 ⇒ 请求在上游侧是无归属流量。修复: `applyMaasHeaders` 补齐上述头部，并显式设置 `User-Agent`；票据侧在签发响应缺 `session_id` 时回填本地派生的 UUID，保证 `x-session-id` 永不为空。
- 根因二（全部对话塌缩成同一个上游会话 + 路由钉死单一账号）: 会话键只取 header/metadata，生产实测恒为 `X-Session-ID: 1`（低熵常量）⇒ ① 上游 MaaS session 被全量对话共用（社区记载该形态即「越聊越慢」）；② 调度侧把全量流量粘在一个账号上，其余账号空转。修复: ① 移植同仓 traework 2026-11-10 的「低熵会话标识剔除」（`minSessionEntropyChars` / `lowEntropySessionID`）；② 新增按请求体派生的上游会话键 `maasSessionKeyFromPayload`（种子优先级 `prompt_cache_key` → `user` → system + 首条 user 消息 sha256，对齐 dsh-qwenwork-connector / dsh-qwenwork-connect / Agent2Providers 三份社区实现），把「路由会话键」与「上游会话键」拆成两套语义，MaaS 票据改按「账号×上游会话」分片。
- 根因三（慢号让位机制整体休眠）: ① `pumpUpstreamStream` 的 TTFT 基准晚于发请求，测的是「响应头到首帧」⇒ 样本恒 0~1ms，永远低于 `slow_min_ttft_ms` 下限；② 异步流入口把客户端别名当上游模型传下去，慢速样本键与调度侧查询键对不上；③ 准入闸门 `slow_min_pool_size` 默认 20 > 生产池 8 ⇒ 机制永不开。修复: TTFT 基准前移到发请求之前；异步流改传解析后的 `upstreamModel`；QwenWork 专属准入下限调整为 6（依据 P25 下标在 N≥6 时 ≥1，基准由「第二慢」而非「最慢」定义）。
- 根因四（模型池忙被当账号故障）: 裸 429（如上游 `All models failed`）此前计入账号阶梯冷却，24 小时内 27 次 minimax 429 足以把健康号逐个推进冷却，流量被迫集中到更少账号，进一步加剧排队。修复: 模型池忙归入排队类——对外 503、不冷却账号、不在同请求内换号（模型池在账号间共享，换号无效）；排队判据补 `serviceAvailable:false` 形态（社区三份实现一致口径）。
- 配套: MaaS 票据缓存增加淘汰（过期清理 + 512 条上限），上游会话键逐对话化后条目基数会涨，不淘汰会撞插件堆 128MiB 软上限；请求体只反序列化一次（`prepareUpstreamBody` 复用解析结果派生会话键）。
- 影响范围: 仅 qwenwork 插件内部；宿主配置、其它插件、协议与面板均不变。
- 验证: `cgo-shim-build.py qwenwork` build/vet/test 全绿；新增 4 个测试文件（会话种子、MaaS 出站头与缓存淘汰、排队/模型池忙分类、TTFT 口径与准入闸门）；哨兵反证 10 条逐条改坏全部真实命中（`scripts/qwenwork_sentinel_c1.py`）；gofmt 零差异、UTF-8 无 BOM、零尾随空白。

## 0.2.22 (2026-11-28)

### Fix - 进入面板不再刷新账号，积分只读持久化快照

- 背景: 0.2.20 已让面板轻载路径读持久化快照，但前端 `enterPanel()` 仍会 `POST /refresh` 触发 `EnqueueAll` 全量刷新，右上角出现「后台刷新完成 8 成功」；后端 preserve watchdog 还会每 10 分钟再全量刷一遍。两者与新增的每小时积分扫描重复，等于进入面板仍打满一轮上游。
- 前端: `enterPanel()` 只做 `load()`（读快照），移除 `startBackgroundRefresh()` 调用及其函数体。
- 后端: `runWatchdogTick()` 去掉全量 `EnqueueAll`，只保留日冷却镜像重建——积分刷新统一由每小时扫描负责。
- 保留的手动入口: 单卡「刷新」走 `GET /credits?auth_index=`，写回快照并即时更新该卡。
- 影响范围: 面板进入零上游请求；上游积分请求频率从「进入面板一次 + 每 10 分钟一次」收敛为「每小时一次」。

## 0.2.21 (2026-11-28)

### Fix - 面板文案与模型级准入实现对齐

- 背景: 0.2.17 起路由准入已改为按请求模型判定（免费模型放行 0 积分账号），0.2.18 起额度耗尽也不再物理停用；但面板仍写着「额度已耗尽，账号已停止参与路由」，与实际行为不符，容易让人以为免费模型也不可用。
- 改动: 面板过时文案与注释统一改为准确表述——0 积分账号的**付费模型**不再路由、**免费模型仍可用**、充值后恢复全部模型。涉及卡片主提示、`0积分` 徽标 title、筛选按钮 title，以及副标题里已失效的「额度耗尽自动停用」。
- 同步修正: `lifecycle_test.go` / `scheduler_test.go` 里「QwenWork 无免费模型」的过时前提注释，避免后续维护被误导。
- 影响范围: 仅文案与注释，路由逻辑零改动；`panel.html` 经 `//go:embed` 编入二进制，故 bump 版本重发。

### Fix - 5xx 纳入同请求换号（对齐 workbuddy）

- 背景: `shouldRotateOnUpstreamErr` 原先对非 200 状态只走 `isAccountLevel4xx`（401/403/404/405/429），5xx 不换号。上游过载通常只影响部分后端，用户因此直接吃到第一次失败，只能等下一个请求靠冷却层换到别的账号。workbuddy 早在 2026-10-31 就把 5xx 纳入同请求换号，qwenwork 一直缺这一档。
- 改动: 新增 `shouldRotateOnStatus`（`accountFailover.go`）——账号级 4xx 之外额外纳入 500-599；`shouldRotateOnUpstreamErr` 改走它。三个执行入口（非流式 `main.go`、流式错误帧 `stream.go`、流式 200 业务错误）自动继承。
- 保持不换号: 0（传输错误）走跨请求冷却；402 硬额度由生命周期写盘禁用接管；400/422 请求形状错误换任何账号都会同样失败，避免白烧重试预算。
- 零泄漏保护不变: 流式路径已输出分片时仍不换号，避免输出重复或拼接错乱。
- 测试: `TestShouldRotateOnUpstreamErr` 表驱动扩到 23 例（含 500/502/503/504/599/600 边界）；新增 `TestShouldRotateOnStatus` 19 例锁定状态码全集；哨兵反证命中（移除 5xx 分支 → 两条测试 FAIL → 还原全绿）。

## 0.2.20 (2026-11-28)

### Feat - 积分持久化与每小时定时扫描（对齐 workbuddy）

- 背景: QwenWork 此前只有 45 秒内存缓存，无任何持久化；冷启动打开面板积分全空，进程重启后数据归零，且面板轻载路径读的就是那份易失缓存。
- 新增 `credits_snapshot.go`: 积分落 sidecar `data/qwenwork-credits.json`，作为跨重启唯一真相源。含内存镜像、磁盘懒加载、键级合并原子落盘（唯一临时名 + rename，防多实例互删）、损坏文件按空快照容错。
- 新增 `credits_sweep.go`: 每小时一轮全量扫描，串行 + 每账号 300ms 间隔摊平上游压力，轮末统一落盘；禁用账号同样刷新（积分恢复是其唯一解禁途径）；首轮复用 `watchdogFirstTickDelay()` 抖动，每轮先过 `retireIfSuperseded()` 实例守卫。
- 面板改读快照: `panel.go` 轻载路径从读内存缓存改为读持久化快照，进页面零上游请求；完整 credits 明细随快照保留，前端 `fetched_at` 与已用/池字段渲染不受影响。
- 手动刷新兜底: `/refresh` 与 `/credits` 仍实时拉上游，`refresh_runner.go` 刷新后同步写快照，避免结果只活在内存。
- 脏数据保护: 单账号失败保留上一轮快照（stale-while-error）；nil 积分不覆盖真实数据。
- 与 workbuddy 的差异: QwenWork 是二值模型（无三档分级），快照条目不带 `Tier`、扫描不做分级检查，落盘合并逻辑保持一致。

### 验证

`cgo-shim-build.py qwenwork` build/vet/test 全绿 ×3；新增 6 个快照用例（写入读回/重启恢复/磁盘合并/损坏容错/删号清理/nil 保护）；哨兵反证命中（禁用磁盘合并 → 测试 FAIL → 还原全绿）；gofmt 零输出、UTF-8 无 BOM、零行尾空白。

## 0.2.19 (2026-11-27)

### Fix - 插件自限内存上限并错峰启动，抑制容器 OOM

- 背景: 每个 CPA 插件以 `-buildmode=c-shared` 编译、各自链接一份完整 Go runtime，宿主的 `GOMEMLIMIT` 会被每个 runtime 独立读取，形不成整进程总预算；容器内存上限才是唯一硬约束。启动与批量高峰时多个 runtime 同时扩张，整进程会被 OOM 杀掉（生产实测：启动 23 秒内被 OOM，稳态仅 476MB）。
- 改动: 新增 `memory_limit.go`——插件 `init()` 里 `debug.SetMemoryLimit` 给自身堆设独立软上限（默认 128MiB，可用 `CPA_PLUGIN_MEMORY_LIMIT_MB` 覆盖），并提供 `goAfterStartupJitter` / `waitStartupJitter` 两个启动错峰助手（随机 0~3s）。保号 watchdog 错峰启动；积分刷新并发 10→4、保号并发 4→2。
- 语义: 软上限只作用于本插件自己的 runtime，超限只触发本插件 GC，不影响宿主与其它插件；错峰只推迟后台循环的首轮启动，不改变任何周期与业务语义；需要「停止即返回」的循环（doubao 续期、通知类）用 ctx 感知等待，不受睡眠影响。
- 验证: `cgo-shim-build.py` build+vet+test 全绿；新增 `memory_limit_test.go` 覆盖「默认/覆盖/非法值回落」「runtime 实际生效上限」「错峰后确实执行」「取消时立即返回」四类断言。

## 0.2.18 (2026-11-27)

### Fix - 7 条 P1：并发竞态、票据会话隔离、保活家族、归属标记与多实例守卫

- 免费模型注册表并发安全：`freeModelRegistry` 原先是无锁裸 struct，写侧来自 `callModelsAPI`（探活 / 模型查询 / 调度缓存 miss 多线程触发）、读侧在调度与生命周期热路径，构成 data race。改为 `sync.RWMutex`，并新增并发访问回归测试。
- 耗尽不再物理禁用：0.2.17 用 `hasFreeModels()` 决定是否禁用，动态发现一旦返回空集就会把 0 积分账号重新写 `disabled:true`，反向抵消免费模型路由。现改为耗尽一律不物理禁用，准入完全交给调度层的模型级判定。
- refresh token 家族：`keepalive.go` / `oauth.go` 原先只认 `drt-` 前缀，生产账号的 `ory_rt` 前缀被直接判 `unsupported token family`，4 小时保活对全部账号失效。抽出 `isDeviceRefreshFamily` 同时识别 `drt-` 与 `ory_`。
- MaaS 票据会话隔离：缓存键原先只用账号 UID，`session_id` 只在首次签发生效，同账号不同会话复用同一张票，把上游会话绑定折叠成一个。缓存键改为「账号×会话」，`invalidateMaasSession` 改为前缀清除全部会话分片。
- token 轮换后旧票据泄漏：`invalidateMaasSession` 在 `AccessToken` 已被新值覆盖后才计算缓存键，账号缺 UID 时新指纹算出的键与旧键不同，旧票据删不掉。抽出 `invalidateForRefresh` 同时清刷新前快照与刷新后凭证。
- 归属标记丢失：`disableAuth` 走宿主管理 API 成功后直接 return，`exhausted_disable` 标记从未落盘；宿主 API 只写 disabled、不回写插件自定义顶层字段，账号因此变成「无标记禁用」，充值后会被判为用户手动禁用而永不自动恢复。现改为 API 成功后仍落盘标记，落盘失败则回滚宿主禁用。
- 多实例热重载并发刷新：新增 `instance_guard` 模块（标记文件 + 孤儿接管 + 平台进程存活探测），常驻保活循环每轮先过守卫闸门。热重载不卸载旧 .so，旧实例原先会一直跑到进程结束，多实例并发刷新同一 refresh token 时后到者收 401 TOKEN_EXPIRE，健康账号被误标 session-dead。

### 已知未修（登记）

`price_factor` 缺字段时零值被判免费、`markSessionDead` 不写 disabled 导致死号反复 401、`ensureMaasSession` 的 mint/invalidate TOCTOU、credits 负 total 未夹紧、`maasSession.remaining(now)` 忽略 now 参数。

### 验证

`cgo-shim-build.py qwenwork` build/vet/test 全绿 ×3；每个修复均做哨兵反证（改坏对应行 → 测试 FAIL → 还原全绿）；gofmt 零输出、UTF-8 无 BOM、零行尾空白。竞态修复受环境限制（本机无 gcc、WSL 无发行版）无法跑 `-race`，改以加锁路径审查 + 并发压测 + `go vet` 保障。

## 0.2.17 (2026-11-27)

### Fix - 对齐客户端全量模型 + 0 积分账号可用免费模型

- 模型目录：实测 chat-modes 已扩展到 14 个模型，`parseChatModesCatalog` 原先按 `format` 前缀只保留 openai*，把 `qwen4-max` / `minimax-m3.1-flash`（anthropic/messages）等模型全砍掉。MaaS 网关实测把这些模型统一按 chat-completions 转发（qwen4-max / minimax-m3.1-flash 均 HTTP 200 正常推理），故移除 format 过滤，收录全部 enable 模型；静态兜底表同步补齐 14 个。
- 免费模型路由：实测免费判据是 `price_factor=0`（唯一命中 `minimax-m3.1-flash`，`show_zero_price_factor` 对全模型均为 true 不是判据）。原代码写死「QwenWork 无免费模型」，0 积分账号在 scheduler.pick / active_auth / failover 被账号级硬摘除，lifecycle 还会物理写 disabled。改为模型级准入：免费模型放行 0 积分账号，付费模型沿用原积分红线；耗尽账号有免费模型时不再物理禁用。
- 验证：`cgo-shim-build.py qwenwork` build/vet/test 全绿 + 哨兵反证；新增 free_models 单测覆盖兜底/动态判据、price_factor 解析、0 积分路由准入。

## 0.2.16 (2026-11-14)

### Fix - 面板搜索框被浏览器表单历史自动填回上次搜索词

- 缺陷(用户反馈 2026-11-14): 面板刷新后搜索框会自动填入上次的搜索词，账号列表被旧关键字过滤，看起来像账号丢失。根因是浏览器把 `type="search"` 输入框当成可记忆的表单字段，重载时用表单历史恢复 `value`，与 `autocomplete="off"` 无关——浏览器对同名字段的恢复不受该属性约束。
- 修复: `panel.html` 新增 `searchInputNoAutofill()` 自执行函数——加载时把输入框 `name` 改成每次随机的 `q<random>`，浏览器无法用固定字段历史命中它；同时补齐 `autocorrect="off"`/`autocapitalize="off"`/`spellcheck="false"`/`data-form-type="other"`，压掉移动端与密码管理器启发式填充。
- 放行真输入: 用 `pointerdown` / `keydown` 记录「用户确实操作过」，只有未操作过才在 `focus`、`pageshow` 与 0/60/200/600/1200/2500ms 六个短窗口内清空 `value` 并复位 `currentSearch` + 重渲染，避免浏览器在首帧之后才恢复历史值；用户主动输入的搜索词不会被清掉。
- 影响范围: 仅面板前端——搜索输入框属性与上述自执行清理函数，账号列表渲染、筛选语义、签到/导入/导出等全部链路零改动；后端与插件协议无变化。
- 验证: `python scripts/cgo-shim-build.py` build / vet / test 全绿；10 个插件面板同源改动逐一落地（`searchInputNoAutofill` 与 `data-form-type` 各命中 2 处）。

## 0.2.15

### Fix - 删除自研 max_tokens 控制，改为「显式值零干预」（对齐社区共识）

- 背景: 实拉 GitHub 七家 WorkBuddy 反代项目（tonny0812/workbuddy2api、lovingfish/workbuddy-cliproxy、sixzjd/dsh-workbuddy-connect、dingminhua/dsh-connect-workbuddy、linguo2625469/workbuddy2api-panel、ardeyouxipianyi/workbuddy2api-hub、ithtelab/workbuddy-manager）源码核对，**无一做「抬升客户端显式 max_tokens」或「统一输出地板」**；叠加本方 2026-11-07 生产事故（`max_tokens=2000` 被放宽到 128000，实际生成 12000~22000 tokens / 80~145 秒被判超时）。
- 删除的四类控制: ①`minMaxTokensFloor=32768` 统一最低输出底线；②`defaultMaxOutputTokens` / `defaultReasoningMaxTokens=128000` 统一上限；③推理模式下把客户端 `<=8192` 放宽到 128000；④模型元数据 `MaxCompletionTokens` 无条件抬至 128000。
- 保留的两条归一化: `max_completion_tokens` → `max_tokens` 别名翻译（显式 `max_tokens` 优先，别名一律删除、非正整数不翻译）、GPT 系 `max_tokens < 16` 抬至 16（上游 `code=11133`，两家独立实测 15 拒 / 16 过）。
- 元数据: `maxOutputTokens()` 改为原样透传上游值，上游未提供时留 0（不虚报、不猜值）。
- 未传语义: 客户端不传时不写 `max_tokens`；上游 catalog 只提供 `max_input_tokens`，输出上限如实留 0。
- 验证: `python scripts/cgo-shim-build.py qwenwork` 的 build / vet / test 全绿；`max_tokens_test.go` 重写，覆盖生产事故回归（显式 2000 → 2000）、不放宽（8192 → 8192）、不套地板（100 → 100）、不预截断（200000 → 200000）、别名翻译、畸形值不洗白、GPT 下限。
- 涉及文件: `model_specs.go`（重写为最小干预）、请求侧（`payload.go` / `body.go` / `upstream.go` / `executor.go` 之一）、`models.go`（元数据侧）、`max_tokens_test.go`。

## 0.2.14

### Feat - 非推理输出上限由 64000 抬升至 128000

- 变更: `defaultMaxOutputTokens` 由 64000 抬升至 128000，与 `defaultReasoningMaxTokens` 齐平；`minMaxTokensFloor` 保持 32768、`defaultContextWindow` 保持 1048576 不变。
- 动机: 模型元数据广播层（`models.go` 的 `maxOutputTokens()`）自 2026-10-30 起对全部模型已宣称 128000，而请求体自适应层在非推理模式仍只发 64000，形成「元数据 128k、实际 64k」的自相矛盾，长总结与上下文压缩场景被提前截断。
- 影响: 客户端未传 `max_tokens` 时，非推理请求的补足值由 64000 变为 128000；传入超过 128000 的值截断至 128000；传入低于 32768 的值仍抬升至 32768 底线；推理模式行为不变。
- 验证: `python scripts/cgo-shim-build.py qwenwork` 的 build/vet/test 全绿；`max_tokens_test.go` 全部期望值同步更新。

## 0.2.13

### Fix - 兼容宿主主面板 enc::v2:: 密钥格式（修复面板 401）

- 背景: 宿主主面板 `management.html` 于 2026-10-31 自动更新后，把 `cli-proxy-auth` 的密钥混淆格式从 `enc::v1::` 升级为 `enc::v2::`，XOR key 由 `salt|host|userAgent` 改为 `salt|host`。
- 问题: 插件面板 `deobfuscate()` 只识别 `enc::v1::`，遇到 v2 前缀时原样返回密文，`JSON.parse` 失败导致取不到管理密钥。若 sessionStorage 里还残留旧流程写入的密文，面板会持续用错误 Bearer 请求管理接口，停在「management key 无效或缺失（将自动重试）」并无法自愈。
- 修复: 新增 `ENC_PREFIX_V2` 与带版本参数的 `_keyBytes(v2)`；`deobfuscate()` 先按 v2 解、再回退 v1，兼容升级前写入的旧值；新增 `readSessionKey()`，读取 sessionStorage 时若命中 `enc::` 密文前缀即判定为脏值并清除，让 `getKey()` 回落到 localStorage / URL / 手动输入。
- 影响范围: 仅前端 `panel.html`，后端零改动；账号数据、路由与鉴权语义不变。
- 验证: 复刻宿主真实算法构造 v1 / v2 双格式密文，10 个插件面板在「干净 v2」「sessionStorage 残留 v2」「旧版 v1」三种场景下均解出正确密钥；`node new Function` 语法校验通过；`cgo-shim-build.py` build/vet/test 全绿。

## 0.2.12

### Feat - 输出上限统一为推理 128k / 非推理 64k

- 变更: 删除逐模型官方规格表，改为四个全局常量（`minMaxTokensFloor=32768`、`defaultMaxOutputTokens=64000`、`defaultReasoningMaxTokens=128000`、`defaultContextWindow=1048576`）。所有模型一律按「推理模式 128000 / 非推理模式 64000」自适应，动态发现（上游 /models 返回但未收录）的模型同样适用。
- 自适应规则: 客户端未传 max_tokens（<=0）取目标上限；推理模式且客户端传 <=8192 时放宽到 128000，避免思维链吃满配额提前截断；客户端传值超过目标上限时安全截断，防止上游 400；其余保留客户端原值但受 32768 底线保护。
- 影响: 净删除约 340 行逐模型规格代码；`lookupOfficialModelSpec` 保留签名，恒返回可用规格，调用方零改动。

### Feat - 新增每账号一个 JSON 的 zip 导出

- 新增 `GET /export/zip` 管理接口：把每个账号的原始凭证打成 zip，包内每个账号一个独立 JSON 文件，便于按账号分发或迁移。
- 与既有 `/export` 的区别：`/export` 返回单个汇总 JSON（accounts[] 数组），适合整库备份；`/export/zip` 解压后直接得到一组 `<name>.json`，可逐个拖进导入弹窗，也可直接放进 auth 目录。
- 容错: 单账号读取失败不影响其余账号，失败项以 `<name>.error.txt` 记录原因；无账号时返回 404 JSON 错误。
- 文件名: 取宿主 auth 文件名 basename，为空回退 auth_index，再回退固定名；同名冲突追加 `-2`、`-3` 序号，避免 zip 内条目覆盖。
- 面板: 账号工具栏新增「导出 ZIP」按钮，走原生 `fetch` + `blob()` 下载。

### 验证

- `cgo-shim-build.py qwenwork` build / vet / test 全绿；新增 `credits_export_zip_test.go` 覆盖文件名生成、同名去重、每账号一文件、单账号失败容错、空账号列表、宿主列表报错六条路径。

## 0.2.11

### Fix - 额度耗尽禁用改由 CPA 管理接口写入宿主路由真相源

- 缺陷(生产实证 2026-10-28): 额度耗尽自动禁用原本只直写物理 auth 文件的 `disabled` 字段。宿主用 MySQL 存储时物理文件只是镜像，路由真相源在 DB；宿主下一次 persist 会把镜像覆盖回 `disabled:false`，插件写的 `exhausted_disable` 标记也被白名单裁剪丢弃。
- 修复: 新增 `cpa_disable_sync.go`，耗尽禁用与积分恢复改为调用 `PATCH /v0/management/auth-files/status`——与认证文件管理页 toggle 同一条链路，宿主内存态与 MySQL 同时被改写。
- 边界: 只有「本机制新写入的禁用」才调用该接口（内部 `ownsDisable` 门控）；manual_disable 与未知写入方的禁用一律不调，避免把用户意图改写成插件可恢复的禁用。
- 兜底: 未配置密钥时该通道整体不启用（行为与 0.2.10 完全一致）；配置了但调用失败时回落原写盘路径，并打 `cpa disable api failed, fallback to disk` 降级日志。
- 配置: 新增 `cpa_management_url`（默认 `http://127.0.0.1:8317`）与 `cpa_management_key`（config_yaml 优先 → env `WB_CPA_MANAGEMENT_KEY`）。密钥只用于请求头，任何日志与回显都不输出其值。
- 验证: `cgo-shim-build.py qwenwork` build / vet / test 全绿；新增用例锁定通道契约（方法/路径/Bearer 头/请求体）、未配密钥报错、非 2xx 报错、默认 URL 与末尾斜杠裁除、密钥解析优先级。

## 0.2.10

### Feat - 慢速账号 TTFT 拥堵自动冷却（账号 × 模型级）

- 背景: 同模型下首字延迟显著高于同池水平的账号，在该模型上让出流量。这类账号每次都能返回 200，既有失败冷却完全抓不到。与 workbuddy / traework / qoderwork / zcode 同源实现。
- 判据: 同模型、窗口内样本达标的账号，其 TTFT 中位数达到「全池基准 × 倍数阈值」且高于绝对下限时判慢。基准取各账号中位数的**下四分位（P25）**——用中位数会在「慢号占多数」的池子里被抬到慢号水平、一个也判不出来。
- 状态: 独立 `slow_account.go`，与失败冷却三者互不干扰；**只走内存、不写盘禁用**（慢是性能问题不是故障），到期自动恢复。
- 可观测性: 四类日志——判定取证、防抽干放开清单、到期恢复、配置变更生效值；全部在解锁后写，避免持锁 I/O 阻塞路由判定。

### Fix - per-attempt TTFT 计时隔离（阻断项）

- 缺陷: `ttftNS(started)` 用**请求级**时间戳，跨重试 attempt 复用。账号 A 失败耗时 10s 后换到 B、B 首帧 2s，被记成 **12s**——A 的失败耗时算到健康号 B 头上。慢速判据直接吃这个样本会误禁健康账号。
- 修复: collector 新增 `attemptStarted` 与 `markAttemptStart`；异步流每个 attempt 起点调用，同步 collect 路径在循环内重设（collector 由调用方跨 attempt 复用，不重设就会累积）。
- 验证: 新增 `ttft_attempt_test.go` 3 用例；变异「退回请求级基准」KILLED。

### Fix - 非流式路径 TTFT 恒为 0

- 缺陷: 非流式 `publishUsage(..., 0)` 恒传 TTFT=0，慢速冷却完全没有样本可判——纯非流式流量永远达不到样本门槛，机制对它们等同不存在。
- 修复: 非流式请求函数返回 per-attempt TTFT；聚合函数新增 `firstByteAt *time.Time` 出参，在**首个可解析分片**处打点（不是读完正文的时刻）。三处成功路径（非流式 / 同步流 / 异步流）统一调用 `noteSlowObservation` 打点。
- 验证: 非流式成功分支的 TTFT 不再恒 0；cgo-shim build+vet+test 全绿。

### 配置

- 新增 7 个 `slow_*` 配置键并登记进 `ConfigFields`：`slow_account_enabled` / `slow_ttft_ratio_x10` / `slow_window_minutes` / `slow_min_samples` / `slow_cooldown_minutes` / `slow_min_ttft_ms` / `slow_min_pool_size`。
- 默认值：开启 / 2.5 倍 / 15 分钟窗 / 5 样本 / 10 分钟冷却 / 3000ms 下限 / 账号池 > 20。
- 七个键共同决定判定结果，任一出现即整套写入，避免「阈值改了、窗口还是旧值」的中间态；全缺时保持当前值，防止无关 reconfigure 冲掉显式关闭。


### Feat - 账号池准入闸门（默认 > 20）

- 背景: 慢速判据是各账号中位数的下四分位（P25）。池子太小时该统计量退化成「取较小值」——两个账号里任一次网络抖动就会让其中一个被判慢、两号互相顶替；池内单个毛刺账号即可拉低基准。2026-10-25 生产实证：激进参数下池内 TTFT 仅 1.26 倍差却持续判慢，冷却主体在两号之间反复跳变。
- 闸门: 账号总数（**启用 + 停用**）须严格大于 `slow_min_pool_size`（默认 20）才触发判定。计数含停用账号——停用多是临时的（额度耗尽、探活中），池子真实规模应按归属算；否则一次批量临时禁用就会让机制忽开忽关。
- 位置: 闸门放在**打点之前**而非只在判定里。账号数不足时连样本都不记——池子长大后若拿着欠账的陈旧样本立刻判一轮，等于用不成立的历史数据误判。
- 取数: 账号枚举走宿主 RPC（跨进程），绝不能放每请求热路径。改为独立 ticker 每 10 分钟探测一次，判定入口只读内存缓存。探测失败保留上一次已知值（RPC 偶发失败不该让闸门忽开忽关）；首轮立即探测，不留盲区。
- 未探测状态: 缓存零值一律视为不达标（保守关闭）。宁可晚一个刷新周期生效，也不能在未知规模下用退化基准误判。
- 配置: 新增 `slow_min_pool_size` 配置项与面板字段。
- 验证: 新增 4 个用例（≤20 不判 / 21 放行 / 闸门在打点前 / 未探测保守关闭 / 阈值可配置）；变异「闸门恒放行」「闸门只拦判定不拦打点」「> 改 >=」全部 KILLED。

## 0.2.8

### Fix - 流式 usage 帧被吞致下游全部记 $0；刷新路径补生命周期对账

- 变更要点:
  1. **0 计费根因**：上游把计费 usage 挂在 `choices[0].delta` 为 `{}`、且没有 `finish_reason` 的终止 chunk 上（`{"choices":[{"delta":{},"index":0}],"usage":{...}}`）。`cleanChunkJSON` 的「全空 delta 整帧丢弃」规则命中该帧，把它当噪声丢掉，于是下游（new-api 等）收到的流里完全没有 token 数，逐条记 `$0`。
  2. 直连上游实测确认上游确有该帧（`usage_frames=1`），而 CPA 输出流里最后一帧是 `finish_reason:stop` 后直接 `[DONE]`，`stream_options.include_usage:true` 也拿不到——证明是插件侧丢弃，不是上游不给。
  3. 修复：`delta` 为空且无 `finish_reason` 时，若 chunk 顶层存在 `usage` 则保留整帧（仍清理空 `tool_calls`/`function_call` 噪声），否则维持丢弃。异步 `streamEmit` 与同步 `collectUpstreamStreamOpenAI` 两条路径共用该函数，一处修复双路生效。
  4. **刷新路径缺生命周期对账**：`doFetchOne` 只刷新积分缓存，不触发 `reconcileOneAccount`，导致开启 `lifecycle_auto` 后耗尽账号仍不会被停用（只有面板 force 加载与保活时刻才跑对账）。现于刷新完成后立即对账（非 force，复用刚写入的缓存，不产生第二次上游请求）。
- 验证: `cleanchunk_test.go` 新增 5 个用例（usage 终止帧保留、带空壳噪声仍保留、纯空帧仍丢弃、finish_reason 帧保留、role 首帧保留）；cgo-shim build/vet/test 全绿；**变异反证**：把 usage 分支改回无条件丢弃 → `TestCleanChunkJSONKeepsUsageOnlyFrame` 与 `TestCleanChunkJSONKeepsUsageWithNoiseFields` 精确 FAIL，还原后全绿。
- 首字延迟说明: 生产 feed 实测 104s TTFT 对应输入 **388,677 tokens**（同一会话逐轮累积，每轮 +300~5000），属上游预填充耗时，非插件开销；同会话输入涨到 31 万后单轮 TTFT 稳定在 7~12s。
- 涉及文件: qwenwork/stream.go、qwenwork/refresh_runner.go、qwenwork/cleanchunk_test.go、qwenwork/VERSION、qwenwork/CHANGELOG.md、qwenwork/main.go

## 0.2.7

### Fix - 额度耗尽账号自动禁用并对齐面板展示（推翻「0 积分仍可用免费模型」前提）

- 变更要点:
  1. 用户反馈面板第一个账号「可用积分」永久卡在「加载中…」，且没有任何 0 积分耗尽表现。生产实证：该账号上游 `account-context` 返回 `quota.exceeded=true`、`remaining=0`，但钱包三项全为 0，导致快照 `total_remain/total_used/total_size` 全 0、无 packages ⇒ 被判为「数据未知」而非「耗尽」。
  2. **关键前提被实测推翻**：原实现按「0 积分仍可用免费模型」设计（lifecycle/active_auth/policy/面板文案四处）。生产用该账号签发 MaaS 会话后实测 `qwen3.8-max-preview` / `qwen3.8-flash` / `qwen3.8-plus` / `glm-5.2` **全部 429 `balance_insufficient`** —— QwenWork 没有免费模型。
  3. 修复一（信号层）：`creditsSummary` 新增 `Exceeded` 字段，`buildCreditsSummary` 把上游 `quota.exceeded` 写入快照；`isCreditsExhausted` 将其作为权威判据（有余额时仍以余额优先，防陈旧标记）。
  4. 修复二（路由层）：新增 `isCreditsLowOrExhausted`，调度过滤、`cachedCreditsScore`、`accountRoutable`、换号候选四处统一改用该判定，耗尽账号不再承接流量。
  5. 修复三（生命周期）：新增 `disableAuth`，耗尽时写 `disabled:true` + `exhausted_disable:true`（可自动恢复）；已禁用文件保持原状，`manual_disable` 与无标记禁用永不被自动改动。`reconcileOneAccount` 在启用态判定耗尽即禁用，禁用态仅当积分恢复为正数才重新启用。
  6. 修复四（面板）：新增 `isAccountExhausted` 统一判定并纳入 `exceeded`；耗尽时进度条显示「已耗尽 · 余0」而非无限转圈；可用/0积分筛选、计数、汇总卡与文案全部改为「耗尽不可用」口径。
- 验证: cgo-shim build/vet/test 全绿；新增 `billing_exceeded_test.go`（3 用例）覆盖 `exceeded` 映射、正常账号不误判、钱包失败回落；`lifecycle_test.go` 改为 `TestExhaustedCreditsAreNotRoutable` + `TestExceededFlagMarksExhausted`；调度与会话用例改为「耗尽必须换号/让位」。**变异反证三组**：① 恢复旧「0 积分可路由」→ 2 用例 FAIL；② `accountRoutable` 失效 → 2 用例 FAIL；③ 解析层不写 `exceeded` → 接线用例 FAIL（首次变异未捕获，据此抽出 `buildCreditsSummary` 纯函数补测后命中）。
- 已知边界: `lifecycle_auto` 默认关闭，写 disabled 的自动禁用需开启该开关；路由排除与面板展示**无条件生效**，不依赖开关。
- 涉及文件: qwenwork/management.go、billing.go、policy.go、lifecycle.go、scheduler.go、active_auth.go、failover_retry.go、panel.go、credits_handler.go、panel.html、main.go、lifecycle_test.go、scheduler_test.go、session_auth_test.go、billing_exceeded_test.go、VERSION、CHANGELOG.md

## 0.2.6

### Fix - MaaS session_id 必须是合法 UUID（执行器路径 422 的真正原因）

- 变更要点:
  1. 0.2.5 修好 body.model 后，执行器路径改报 `maas mint: http 422 value is not a valid UUID`。生产日志定位：插件把调度侧会话键（形如 `x-client-request-id:abc`、`derived:conv-123`）原样当作上游 `session_id` 发送，而上游强校验 UUID。
  2. 面板「测试」传空 sessionID 故正常，执行器路径必带会话键故必失败——又是一次「面板成功、网关失败」的路径差异。
  3. 修复：新增 `maasSessionID`，按会话键做 SHA-256 确定性派生并格式化为 v4 UUID（版本位 4、变体位 8/9/a/b）；同一会话恒得同一 UUID（保持会话粘性），空键返回空串交由上游分配。
  4. `mintPayload` 独立成函数，便于测试直接断言「实际发往上游的 payload 里 session_id 是 UUID」。
- 验证: 新增 `maas_session_id_test.go`（4 个用例）覆盖 UUID 格式、确定性、空键；**变异反证**：把 `mintPayload` 退回直接透传会话键 → `TestMintPayload_SessionIDIsUUID` 精确 FAIL；还原后全绿。
- 已知边界: 首版测试只断言 `maasSessionID` 本身，变异（跳过派生）未被捕获；据此把 payload 组装抽成 `mintPayload` 并补断言，才让变异命中。
- 涉及文件: qwenwork/maas.go、qwenwork/maas_session_id_test.go、qwenwork/VERSION、qwenwork/CHANGELOG.md

## 0.2.5

### Fix - 透传请求体的 model 改写为上游真实 ID（别名 400 的真正根因）

- 变更要点:
  1. 0.2.3（执行器反解）与 0.2.4（作用域改 both）上线后**别名请求仍 400**。生产日志给出决定性证据：`provider=qwenwork-provider model=qwen3.8-max-preview alias=qwen-3.8-max`——**宿主早已把 `ExecutorRequest.Model` 反解为真实 ID**，传给上游的却是 `req.Payload`（客户端原文，其中 `model` 仍是别名）。
  2. 真正根因：插件透传路径 `prepareUpstreamBody(bodyRaw)` 原样转发客户端请求体，从未改写其中的 `model` 字段；`upstreamModel` 仅用于用量统计，未回写 body。
  3. 修复：`prepareUpstreamBody` 增加 `upstreamModel` 参数，在强制 `stream=true` 与 `max_tokens` 自适应之外，把 body 的 `model` 改写为已解析的上游 ID；空值时保留原值。同步与流式两条路径都传入 `upstreamModel`。
  4. 0.2.3/0.2.4 的改动保留：执行器反解（兼容 auth 属性别名通道）与 `ExecutorModelScopeBoth`（让 `StaticModels`/`ModelsForAuth` 能填充别名缓存）本身正确且必要，只是不足以覆盖「body 未改写」这条真正的失效路径。
- 验证: 新增 `TestPrepareUpstreamBody_RewritesModelToUpstreamID`（断言别名被改写为真实 ID、空上游名保留原值）；**变异反证**：删除 model 重写 → 该用例精确 FAIL；还原后 cgo-shim build/vet/test 全绿。
- 涉及文件: qwenwork/payload.go、qwenwork/main.go、qwenwork/max_tokens_test.go、qwenwork/VERSION、qwenwork/CHANGELOG.md

## 0.2.4

### Fix - 模型作用域改为 both，让宿主注册期填充 oauth-model-alias 缓存

- 变更要点:
  1. 0.2.3 补了执行器别名反解，但**生产实测仍 400**。根因在更上层：插件声明 `ExecutorModelScope: OAuth`，而宿主 `executorScopeAllowsStaticModels`（`internal/pluginhost/adapters.go:60`）只对 `static`/`both` 返回 true ⇒ 宿主**从不调用** `StaticModels` ⇒ `cacheModelAliases` 从未执行 ⇒ 别名缓存恒空 ⇒ `resolveUpstreamModel` 查不到任何映射。
  2. 改为 `ExecutorModelScopeBoth`：既让注册期 `StaticModels` 被调用以填充别名缓存，又保留 OAuth 账号级模型发现能力。
  3. 补 `TestRegistration_ExecutorModelScopeAllowsStaticModels` 锁定该声明；变异回 `OAuth` 时该用例精确 FAIL。
- 验证: cgo-shim build/vet/test 全绿；变异反证精确命中；生产别名请求由 400 → 200（见下）。
- 涉及文件: qwenwork/main.go、qwenwork/alias_resolution_test.go、qwenwork/VERSION、qwenwork/CHANGELOG.md

## 0.2.3

### Fix - 执行器补齐 oauth-model-alias 反解（别名请求不再 400）

- 变更要点:
  1. 根因：宿主对 `oauth-model-alias` 只做**路由匹配**，传给执行器的 `req.Model` 仍是客户端原始别名；插件执行器此前只做 `stripProviderPrefix` 就直接透传，而上游只认真实模型 ID ⇒ 经 new-api 走别名的请求稳定返回 `400 invalid_request`（`param: "None"`）。面板「测试」按钮直接指定真实 ID，故同账号同模型测试成功——两条路径的差异掩盖了该缺陷。
  2. 生产实证（2026-10-18 04:13）：`qwen3.8-max-preview` 直连 200；三条别名 `qwen-3.8-max` / `qwen-3.8` / `qwen3.8-max` 全部 400。面板 `test-active` 对照同样复现（真实 ID 成功、别名失败），排除账号与网络因素。
  3. 修复：新增 `upstreamModelFor(model, attrs)`，固定「剥 provider 前缀 → 反解别名 → 模型键归一」三步；同步路径 `handleExecExecute` 与流式路径 `handleExecStream` 统一调用，消除两处各自拼装。
  4. 别名来源双通道：auth 属性 `model_alias` / `model-alias` / `oauth-model-alias` 优先，其次宿主级 `oauth-model-alias` 缓存（`cacheModelAliases` 在 `model.static` / `model.for_auth` 时由宿主传入的 `HostConfigSummary` 填充）。
- 验证: 新增 `alias_resolution_test.go`（4 个用例、9 个子用例）覆盖宿主缓存通道、auth 属性优先级、`cacheModelAliases` 过滤规则（空别名/同名/空 name 跳过）、channel 名大小写不敏感，以及执行器入口 `upstreamModelFor` 的完整链路（含 `qwenwork/` 前缀与大小写形态）；**变异反证**：把 `upstreamModelFor` 退回「只剥前缀」→ 6 个子用例精确 FAIL；还原后 cgo-shim build/vet/test 全绿。
- 已知边界: 本版修复了执行器接线，但宿主级别名缓存因作用域声明问题仍为空，生产验证未通过——由 0.2.4 补上作用域修复后才真正生效。
- 涉及文件: qwenwork/main.go、qwenwork/alias_resolution_test.go、qwenwork/VERSION、qwenwork/CHANGELOG.md

## 0.2.2

### Fix - 正文已泄漏的断流改为 length 收尾（new-api 可恢复计费）

- 变更要点:
  1. 根因：0.2.1 只解决了「仅思考分片时换号」，但**正文已发出后断流**仍走 `streamEmitError` 发 `event: error`。宿主 `forwardResponsesStream` 对非 Codex 客户端只输出 `event: error`（`writeTerminalError`），而 new-api 的 `OaiResponsesStreamHandler` 只从 `response.completed / incomplete / done / failed / cancelled` 提取 usage；`event: error` 不在其列 → 走正文估算兜底，但正文为空时 `CompletionTokens=0` → 打出「上游没有返回计费信息，无法扣费」并 `$0`。
  2. 收尾策略改为合成终止分片：正文已泄漏且无法换号时，不再发 error，改为 emit 一个 `finish_reason=length` 的空 delta 分片并正常关流。宿主补 `[DONE]` 后，转译层 `incompleteByFinishReason` 把 `length` 映射为 `response.incomplete`（含 `incomplete_details.reason=max_output_tokens`），该事件属终态（`responsesSSETerminalEvent`）不会触发 502 兜底。
  3. 计费恢复链路：new-api 收到 `response.incomplete` 后从终态事件提 usage；若无 usage 则回退到 `response.output_text.delta` 累计正文估算（`relay_responses.go:146`），正文已泄漏场景可正常出 token。
  4. 语义边界：**只有正文已泄漏才合成 length**；零泄漏或仅思考分片仍走换号，换号失败仍透传 error（保持可观测性，不把真实失败伪装成成功截断）。
  5. 同步路径（`StreamID == ""`）不改：宿主 `rpcPluginAdapter.ExecuteStream` 恒填 `StreamID`（`rpc_client_stream.go:16`），该分支仅为防御性 fallback；其调用方在 `err == nil` 时把请求记为成功，若在此合成终止分片会让截断在 dashboard 上伪装成成功。
- 验证: 新增 `TestBuildStreamTerminalChunk`（校验 object/model/finish_reason=length/空 delta/不被判为内容泄漏）与 `TestBuildStreamTerminalChunkFraming`（SSE 前缀差异）；两次变异反证精确命中（`finish_reason` 改 `stop` → 1 例 FAIL；`delta` 改非空 → 1 例 FAIL）；cgo-shim build/vet/test 全绿。
- 已知代价: 客户端会看到「成功但内容被截断」的 incomplete 状态，而非显式错误；这是保留已生成内容的必然取舍，日志侧仍有 `publishUsage(failed=true)` 记录可追溯。
- 依据: 用户裁定「traework 式收尾作为正文已泄漏分支的补充」；宿主与 new-api 链路已逐行核验（`responsesSSETerminalEvent`、`buildResponsesCompletedEvent`、`relay_responses.go:91-153`）。
- 涉及文件: qwenwork/policy.go、qwenwork/stream.go、qwenwork/stream_read_error_failover_test.go、qwenwork/main.go、qwenwork/VERSION

## 0.2.1

### Fix - 思考阶段断流允许换号 + 断流不再误伤账号冷却

- 变更要点:
  1. 根因：0.2.0 的零泄漏守卫以 `emitted`（是否发出任意分片）判定，把「仅思考分片已下发、正文尚未开始」也视为已泄漏。生产会话 `5fa71566` 的 `qwen-3.8-flash` 请求（new-api ID `202610171844095432303748268d9d6vrvyri6H`）在 `reasoning_effort=max` 下思考 33.99s 后 `connection reset by peer`，正文未开始却因 `emitted=true` 拒绝换号，整条请求失败且 new-api 零计费。
  2. 细化泄漏语义：新增 `streamChunkHasContent` 判定分片是否承载正文/工具调用/refusal；异步与同步两条断流路径改以 `contentEmitted` 作为换号守卫。**仅思考分片允许换号重放，正文已发出仍一律不换号**（保持原有不变量）。
  3. 错误文本标记分级：正文已泄漏仍打 `after partial output`（抑制换号与信封状态码）；仅思考泄漏改打 `reasoning only, no content`，不再抑制 502 信封，宿主可据此跨 provider 轮转。
  4. 断流不再对账号记账：断流是上游网络/服务抖动，与账号凭据健康度无关。移除 `noteAccountFailure(curAuthID, 0, ...)`，避免健康账号被阶梯冷却后无法承载流量。
- 验证: `TestShouldRotateOnStreamReadError` 扩至 10 例（新增「仅思考分片仍可换号」「正文已泄漏不换号」）；新增 `TestStreamChunkHasContent`（11 例）；cgo-shim build/vet/test 全绿。
- 已知代价: 思考阶段换号会让客户端看到两段思考摘要（宿主 ABI 无清空已发内容通道）。

## 0.2.0

- 多账号调度：账号身份 key 统一为宿主 auth.ID，修复克隆遗留的 token 当身份导致冷却永不生效（详见 `doc/3-实施/2026-10-17_234000_QwenWorkProvider插件立项_实施总览.md` § CYCLE-02）。

## 0.1.0

- 首发：Device Flow + PKCE 登录、MaaS desktop-sessions 签发、OpenAI 兼容推理透传、管理面板与用量流。
