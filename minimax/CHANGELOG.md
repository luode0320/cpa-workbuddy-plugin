# Changelog

## 0.2.32 (2027-01-02)

### Fix - 流收尾先关下游流，消除经中转层时已完成请求被宿主误记为 499

- 触发来源：持续监控生产 `minimax-oauth` / `minimax/MiniMax-M3.1-Flash` 的 499 失败；用户明确反馈「我们从来没有主动断开过」。经 `api.luode.vip`（New-API）实测 12 条短探针客户端全部收到完整 `response.completed` 并正常 EOF，但 CPA 用量统计仍把其中 3 条记为 499；直连 `cpa.luode.vip` 的同形态探针全部为成功。
- 缺陷根因：插件流收尾先关上游 HTTP 流再关下游流；中转层收到终结事件后立即断开下游连接，宿主适配器在看到下游流关闭前先收到请求上下文取消，于是把已完成的流按 `context.Canceled`（499）记账。适配器消费终结 chunk 时已记录 usage，故 499 记录常带正常 token 数。
- 修复：`pumpStreamContext` 的 `closeStreams` 改为先 `StreamCloseDownstream` 再 `StreamClose(upstreamID)`，缩短下游流结束到宿主适配器结算之间的窗口，消除取消先到导致的误记 499。
- 测试：`TestExecuteStreamHappyPathClaudeSource` 增加收尾调用顺序断言（下游关必须先于上游关）；旧顺序下该断言失败，修复后通过。
- 验证：`go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1`、`python3 scripts/cgo-shim-build.py minimax`、STYLE 6-review、HEADER/HARDCODE/POLLUTION 全通过。
- 涉及文件：`minimax/internal/plugin/executor.go`、`minimax/internal/plugin/executor_test.go`、`minimax/VERSION`、`minimax/CHANGELOG.md`。

## 0.2.31 (2027-01-02)

### Fix - 上游账号级 400「当前功能被限制」按可重试 429 交给宿主冷却换号

- 触发来源：持续监控生产 `minimax-oauth` / `minimax/MiniMax-M3.1-Flash` 推理流量，发现多波次成片 HTTP 400（2026-12-30、2027-01-02 等），窗口内成功账号与 400 账号完全不重合；本机探测复现上游返回 HTTP 400 `{"error":{"message":"当前功能被限制，请联系客服获取详情","type":"invalid_request_error","param":"","code":null}}`。
- 缺陷根因：`UpstreamStatusError` 把这类 400 按普通参数错误分类为不可重试，直接透传客户端；客户端反复重试并轮换账号无法触发宿主冷却，单账号临时限制被放大成成片失败。
- 修复：在 `minimax/internal/errclass/upstream.go` 识别「当前功能被限制」文案并归类为 `ClassRateLimit` / `StatusCode=429` / `Retryable=true`，由宿主 429 冷却该账号并换号；`invalid params (2013)` 等真实 400 仍保持 `ClassUnsupported` / 400 / 不可重试。
- 测试：`TestUpstreamStatusErrorMiniMaxCodes` 新增 400「当前功能被限制」场景（→ ClassRateLimit / 429 / Retryable=true）。
- 验证：`go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1`、`python3 scripts/cgo-shim-build.py minimax` 全绿。
- 涉及文件：`minimax/internal/errclass/upstream.go`、`minimax/internal/errclass/minimax_test.go`、`minimax/VERSION`、`minimax/CHANGELOG.md`。

## 0.2.30 (2026-12-14)

### Fix - 签到与恢复链路：共享限流、429 退避、探活三态与零点对齐

- 触发来源：用户长期诉求「CPA 日志没有任何问题，但会话突然断开」；本轮聚焦签到/积分恢复链路的可复现缺陷，不把余额耗尽冒充中断根因。
- 缺陷根因：自动签到只有一条 8 小时固定 ticker，签到时刻取决于插件启动时间，导致「过了凌晨 0 点仍未签到」；批量并发签到触发上游 429（生产实测 23/50），而恢复闸门复用 `fetchSignin(false)` 探活，签到 429 被当成「凭据失效」，恢复被永久锁死。
- 共享签到限速器（signin_limiter.go）：自动任务、手动签到、面板额度兜底与凭据探活共用同一个占用式串行闸门，带最小间隔与 429 退避重试（优先采用 Retry-After）；响应体摘要与错误分级（拒绝/限流/上游/未知）保留供人工判别。
- 探活与签到解耦（credit_disable.go）：改用会员信息接口判定凭据，结论三态化（401/403=失效、429/5xx/网络=未知、200=有效），只有「明确有效」才放行恢复，消除上游限流锁死恢复。
- 签到调度（oauth_auto_task.go）：保活只续令牌；签到按上游 UTC+8 日历日 00:05 触发，启动时覆盖全池补签（0.2.29 的限量 20 会让第 21~50 个账号整天排不上），失败按 30 分钟延迟重试并响应停止信号。
- 签到成功后即时刷新额度快照并触发分档判定，账号不必等下一次小时级快照；手动签到 `claimed` 计数改为按「今日已领取」统计，并对 429 打 `rate_limited` 标记。
- 阈值口径不变：硬禁用线 20、保活线 100、恢复线 >=100（滞回），生产池过小，抬到 100 会造成全部账号被移除与 503。
- 风格回归：两处新增枚举由 `iota` 改为显式赋值，符合团队 Go 规则；测试 double `fakeCaller.responder` 的最小加锁修复消除数据竞争（基线已复现同一 race）。
- 验证：`go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1` 全绿，RACE_COUNT=0。
- 涉及文件：minimax/internal/plugin/{accountops.go,checkin.go,credit_disable.go,oauth_auto_task.go,oauth_quota.go,signin_limiter.go,signin_limiter_test.go,signin_recovery_test.go,signin_task_test.go,credit_disable_test.go,http_operation_test.go,oauth_auto_task_test.go,oauth_quota_signin_test.go,plugin_test.go}、minimax/VERSION、minimax/CHANGELOG.md。

## 0.2.29 (2026-12-14)

### Feat - 积分分级三档（正常 / 保活 / 耗尽 / 未知）+ 恢复滞回线 + 三条线可配

- 触发来源：用户诉求「有可能是某个账号积分被消耗完了……应该要提前禁用账号，比如积分低于 100 就禁用了，避免最后耗尽的时候会话推理被中断」。
- 事实校正（先纠正口径）：
  - 「积分快照全为 None」是**读数路径错误**。面板读 `accounts.<idx>.quota.credit` 才是正确路径，读 `accounts.<idx>.credit` 才会全 None。
    生产 49 个账号真实分布：32 个余额为 0、5 个在 0.03~0.852、17 个 >=100，**20~100 保活区间当前为空档**。
  - 「余额耗尽导致会话中途断开」已被生产证据否证。402 是 0.9~2.4 秒内的快速失败并换号重试；
    HTTP/2 连接级 RST 是另一类事件（同一连接上的并发流同时被打掉）。真实缺口是**余额覆盖与恢复语义不足**，
    本轮补的是这个缺口，不把它说成中断根因。
- 四档位语义（`scheduler.go` 新增 `schedulerTier` 枚举）：
  - 正常档（>= 保活线）：正常承流；
  - 保活档（硬禁用线 ~ 保活线）：仍可路由，但**正常档候选存在时整体让位**；
  - 耗尽档（< 硬禁用线）：确定没有额度，直接剔除出候选；
  - 未知档（无积分读数）：**既不降级也不剔除**——缺数据不等于没钱，误剔除会让健康号失去流量。
- 保活档用**过滤**而非排序/压权重实现：宿主会校验返回 ID 必须在候选集内，但插件返回精确 ID，
  排序并不能阻止保活号被加权轮询选中；过滤后保活档只在正常档全空时才承流，这才是确定语义。
  **过滤发生在加权轮询之前**，避免 `schedulerIndexGuard.current` 权重镜像与候选错位。
- 恢复滞回线（`credit_disable.go`）：硬禁用线 20、恢复线 100 两条线不等，形成回差，
  消除「刚被停用 → 下一轮立刻恢复 → 再 402 → 再停用」的振荡。恢复须**同时**满足
  「积分达到恢复线」与「探活成功」，缺一不可。恢复线 100 可达：生产实测签到每日补 400~1000 分，
  领取后会员余额由 0 变 1000（签到积分与会员余额同池）。
- 三条线 YAML 可配（`low-credit-disable-below` / `credit-preserve-below` / `credit-reenable-below`，默认 20 / 100 / 100）。
  配置用 `*float64` 区分「未配置」与「显式配置 0」；次序由 `config.ResolveCreditThresholds` 统一校验
  （硬禁用线不得为负、保活线 >= 硬禁用线、恢复线 >= 保活线），非法配置回落到默认值，
  不让阈值配错导致插件整体起不来。管理面板已登记三个新配置字段。
- **硬禁用线保持 20 而不是 100**：生产池容量极小（49 个账号只剩 16 个启用），
  若把硬禁用线抬到 100，按生产分布**全部可用账号都会被移除**，直接造成无可用账号与 503。
  用户的「低于 100 提前处理」落成**保活线（降权让位）**而非硬禁用线。

### Fix - 签到解析死代码修复（上游真实结构为 {scene, days[]}）

- 根因：`checkin.go` 的 `normalizeSignin` 按顶层 `{claimable, claimed_today, day_no, points}` 解析，
  但上游这些顶层字段**一个都没有**，导致三处恒空：面板永远显示「未签到 / 无积分」、
  `oauth_quota.go` 的签到积分兜底恒不触发、`probeOAuthAccount` 的今日签到提示恒不显示。
- 上游真实结构（2026-12-13 生产 49 个账号逐个取证）：
  ```json
  {"scene": 2, "days": [{"day_no":1,"points":400,"status":3,"is_today":false}, {"day_no":2,"points":1000,"status":2,"is_today":true}]}
  ```
  状态码语义：`status=1` 未领取 / `status=2` 今日可领取 / `status=3` 已领取；
  `scene` 为空表示该账号没有签到日历（49 个账号中 23 个如此）。
- `normalizeSignin` 按日历重写，保留旧顶层结构的兼容路径；`is_today` 缺失时退回「唯一 status=2 的那天」。
- **签到积分不得写入余额字段**：待领积分尚未入账，写进 `snapshot.Credit` 会让禁用判据读到虚高读数，
  402 停用的账号下一轮就被判为「已回升」而恢复，恢复滞回线因此失效。
  故拆为独立字段 `signin_points` / `signin_claimable` / `signin_claimed_today`，`credit_note` 标为「待领签到积分」。
- 连带修正 `fetchOAuthQuota` 末尾的「无可用额度数据」判定：签到兜底命中时余额为空是口径使然，
  但面板已有可展示信息，不该被整份丢弃。

### Fix - 面板插件仓库链接 404

- `plugin.go` 的 `githubRepoURL` 写死了 `.../cpa-workbuddy-plugin/minimax`，该路径实测 HTTP 404。
  改为仓库根地址 `https://github.com/luode0320/cpa-workbuddy-plugin`（实测 200），
  与仓库内其余 15 个插件口径一致——此前误把它与 Go module 路径混为一谈。
- 测试：新增 `minimax/internal/plugin/signin_parse_test.go`、`minimax/internal/plugin/oauth_quota_signin_test.go`、
  `minimax/internal/config/credit_threshold_test.go`；`plugin_test.go` 链接断言同步、配置字段数 13 -> 16。
- 验证：`go build ./...`、`go vet ./...`、`go test ./... -count=1` 全绿；7 类变异验证全部被新用例抓住；
  `go test -race` 在本轮改动路径干净（**基线存在既有的 `hostbridge.go` WaitGroup 复用 race**，
  在 `32c3307` 干净 worktree 上同样复现，非本轮引入，未擅自修复）。
- 说明：本轮**未调整任何生产凭据状态**，**不重启生产容器**。

## 0.2.28 (2026-12-13)

### Fix - 会话突然断开双轨修复：账号网关强制 HTTP/1.1 + 截断不再被当成正常收尾

- 生产现象：`minimax-oauth` 推理会话中途断开，且 **CPA 侧无任何报错**（无 5xx、无 `do_stream failed`、无上游错误码，HTTP 层甚至是 200）。
- 根因一（连接级连坐）：一次事故窗口内 6 条并发流同时失败，**源端口完全相同**（`10.0.74.3:36746`）、HTTP 码同为 200。
  同源端口相同说明这 6 条流跑在同一条 TCP 连接上，出口为 `agent.minimaxi.com:443`；
  对端在该 HTTP/2 连接上发 RST 会一次性打掉连接上所有并发流。
- 根因二（截断被当成功）：上游「有 `stop_reason`、无原生 `message_stop`」时，apix 会自行合成成功终结帧
  （Responses 路径合成 `response.completed`）并返回 `finishErr == nil`，插件据此判为「正常收尾」，
  不进入可重试分类，宿主既不换号也不判故障——这正是「日志无报错但会话突然断开」的产品形态。
- 修复一（传输层隔离）：新增 `minimax/internal/plugin/wire_profile.go`，仅对 `agent.minimaxi.com` / `agent.minimax.io`
  返回 `HTTP1Only` 线格式；`hostbridge.go` 的 `hostHTTPReq` 增加 `WireProfile`（JSON 标签 `wire_profile`）并在
  `Do` / `DoStream` 原样透传；`executor.go` 的非流式 `send` 与流式 `open` 均带上 `upstreamWireProfile(url)`。
  宿主侧 `HTTP1Only` 会禁用 HTTP/2 协商、置空 `TLSNextProto` 并关闭连接复用，一条连接只承载一条流。
- 修复二（截断判定收紧）：`executor.go` 流尾改为「先判截断，再决定是否发送收尾帧」——
  先取 `terminalSeen := term.reached()`（上游是否发过它自己协议的原生终结事件），再取 `conv.Finish()`：
  1. `!terminalSeen && finishErr == nil` ⇒ 判定截断，**丢弃转换器合成的成功终结帧**，按 `StreamTerminatedUpstream` 关闭下游；
  2. `finishErr != nil` ⇒ 保留转换器已产出的内容事件，按原错误分类关闭；
  3. `terminalSeen` ⇒ 上游已给出原生终结事件，正常收口。
- 分类沿用既有 §7 语义：短时断流且尚未发出任何事件 ⇒ 503 可重试（宿主换号重试而非冷却账号）；已发半截内容 ⇒ 不可重试。
- 修复三（终结事件 JSON 解析）：`stream_terminal.go` 的 `terminalByProtocol` 改用 JSON 解码取 `type`，
  消除 `"type": "message_stop"` 这类合法空白被判成「无终结事件」的漏判；
  `nonemptyFinishReason` 改为 JSON 解析并同时支持顶层 `finish_reason` 与 `choices[].finish_reason`，空串不算终结。
- 测试：新增 `minimax/internal/plugin/executor_truncation_test.go`（4 组用例：三种输出协议截断带错误关闭且无 `response.completed`、
  带空白终结事件仍正常收尾、`finish_reason` 两种 JSON 形状、`type` 字段 JSON 形状）。
  `go build ./...`、`go vet ./internal/plugin/`、`go test ./... -count=1` 全绿；
  两处变异验证（退回「先发 Finish 事件」、退回字节匹配）均被新用例抓住。
- 说明：本轮**未调整任何余额阈值**，也未改动生产凭据状态；「积分低于 100 提前禁用」方案需单独一轮处理
  （当前可用账号池极小，直接抬高硬禁用线可能造成无可用账号）。

## 0.2.27 (2026-12-13)

### Fix - 执行期余额耗尽立即停用授权账号，不再等待小时级额度快照

- 生产根因（2026-12-13 实测取证）：现有低积分自动禁用只读「每小时刷新的额度快照」+ 10 分钟扫描周期，
  执行期收到上游 402/1008 时没有任何即时凭据处置，导致余额已耗尽的账号长期留在路由里持续承接请求。
- 48 小时窗口实测（`provider=minimax-oauth` 且 `402 |` 精确匹配，已剥离 `traework-provider` 的
  `model=minimax-m4` 噪声）：**66 条事件、涉及 11 个账号**；11/11 账号当前均带 `low_credit_disable` 标记，
  额度快照 `credit` 已降至 0 ~ 0.812。首次 402 到停用标记的延迟区间为 **14 分 37 秒 ~ 5 小时 15 分 08 秒**。
- 实现落点：`minimax/internal/plugin/billing_disable.go`（新增，执行期即时停用）、
  `minimax/internal/plugin/executor.go`（四个失败点挂载：非流式 HTTP>=400、非流式 200 的 `base_resp`、
  流式开流 HTTP>=400、流式开流 JSON `base_resp`）。
- 处置口径：
  1. 只认 `errclass.ClassBilling`（1008 与 HTTP 402 经同一内核归一），401/500 等一律不停用，避免误停健康账号；
  2. 用 `m.workContext()` + 10 秒独立有界上下文执行，不复用发起请求的 ctx（后者常已超时或被宿主取消）；
  3. 用宿主完整账号清单按 `entry.ID == req.AuthID` 定位物理凭据，路径取自条目本身，不猜路径；
  4. 路径必须是绝对路径且真实存在；读物理凭据原文确认是登录授权账号；
  5. 已被停用的账号不重复写盘；其余复用既有 `disableForLowCredits` 写盘。
- 只停用 OAuth 账号：API Key 按量付费、没有签到通道，误写 `low_credit_disable*` 会让它失去恢复路径。
- 复用既有归属键 `low_credit_disable` / `low_credit_disable_below` / `low_credit_disable_at`，
  不新建 reason 键空间，不另建写盘机制；恢复链路（积分回升 + 探活成功）照常生效。

### Fix - 面板快照写盘不再写回已删除账号的旧条目

- 生产 `/CLIProxyAPI/data/minimax-panel.json` 曾出现 1 个宿主早已不存在的孤儿键，
  根因是 `handleRefresh` / `handleTest` 以 `persistPanelSnapshot(nil)` 落盘，而 `nil` 的语义是「不剔除」。
- 实现落点：`minimax/internal/plugin/panel_persist.go`（新增，`persistPanelSnapshotForLive`）、
  `minimax/internal/plugin/panel.go`（两处调用点改用 live 集合）。
- 取不到宿主账号清单时**跳过落盘**，绝不退回 `nil`；清单读取超时 5 秒（`panelSnapshotListTimeout`）。

### Fix - 快照任务与 OAuth 保活循环补实例守卫

- 宿主热重载只把旧 `.so` 记入 retired 列表、不调用 `plugin_shutdown`，旧实例 goroutine 会跑到进程结束，
  多代实例同时写凭据会让同一账号反复禁用/恢复、账号池震荡。
- 实现落点：`minimax/internal/plugin/panel_snapshot.go`、`minimax/internal/plugin/oauth_auto_task.go`，
  各自补 `retireIfSuperseded` 守卫，与既有 `runCreditDisableTask` 写法一致。

### 测试

- 新增 `minimax/internal/plugin/billing_disable_test.go`（8 个用例）与
  `minimax/internal/plugin/panel_persist_test.go`（2 个用例），全部使用内存凭据夹具与注入的宿主账号清单，
  **不连生产、不连上游**。
- `go build ./...` / `go vet ./internal/plugin/` / `go test ./... -count=1` 全绿。
- 变异验证 3 个变异体全部 KILLED：移除分类把关、移除 OAuth 校验、移除 executor 四处挂载。

## 0.2.26 (2026-12-13)

### Feature - OAuth 授权账号积分耗尽自动禁用、签到积分回升后自动恢复

- 需求：用户原话「MiniMax 积分额度用完就应该禁用账号，等签到后积分够了再自动开启，就和 workbuddy、trae 这些插件一样。」
- 阈值口径沿用 workbuddy：硬禁用线 20、保活观察线 50；恢复需积分 ≥ 20 且 `fetchSignin` 探活成功；仅 OAuth 授权账号纳入，API Key 完全排除。
- 实现落点：`minimax/internal/plugin/credit_disable.go`（新增，三档分级 + 归属标记直写物理 auth 文件 + 探活恢复 + 2h 陈旧快照上限 + 10min 周期扫描）、`instance_guard.go` 与 `instance_pid_{unix,windows}.go`（新增，实例守卫防跨代同时写凭据）、`auth.go`（归属键建模防续期/导入擦除）、`oauth_quota.go`（`strOrNumField` 兼容数字形态积分）、`plugin.go` / `main.go`（扫描任务接线与实例登记）。
- 凭据写盘直写物理 auth 文件，禁用 `m.bridge.AuthSave`（宿主写死 StatusActive 会抹掉 disabled 与归属标记）。

## 0.2.25 (2026-12-13)

### Feature - 调度器改为全池按积分降序加权轮询

- 需求：用户原话「积分高的优先使用，并不是其他账号就不使用了，而是积分高的优先使用，
  这样改积分前 3 高的优先使用，不要堆积一个账号使用。」「那我们改成按照积分高到底轮询使用呢?」
  「插件内连从积分高的开始轮询都做不到吗?」
- 生产根因（2026-12-13 实测取证）：宿主内建 `round-robin` 只在**最高可用 priority 档内**轮询
  （`sdk/cliproxy/auth/selector.go` 的 `highestPriorityAuths`）。生产 9 个 minimax 账号的 priority
  被手工分成 50/30/20/0 四档，最高档欠费降级后流量压在 30 档两个号上（success 4671 / 2190），
  priority=0 的 4 个健康号 success 仅 27~29 次，积分最高的账号（1951.583）几乎不承流。
- 改动落点：`minimax/internal/plugin/scheduler.go`（新增，调度器实现）、
  `minimax/internal/plugin/scheduler_test.go`（新增，13 个调度用例）、
  `minimax/internal/plugin/plugin.go`（分发 `MethodSchedulerPick`、声明 `Scheduler` 与
  `SchedulerAcrossPriorities` 能力）。
- 调度口径（`handleSchedulerPick` 五步）：
  1. 解析宿主请求体；解析失败交回宿主内建调度器，不中断请求链路。
  2. 过滤出本 provider 且未停用的候选；无候选交回宿主。
  3. 以宿主 auth 列表建立「候选 ID → 积分」映射（积分来自 `data/minimax-panel.json` 小时级快照）。
  4. 按积分降序排名：有积分的在前，未知积分的在后。
  5. 全池平滑加权轮询（Nginx 式「累积权重最大者胜出，胜出者减去池权重总和」），
     积分越高权重越大、被选中次数越多，但**没有任何账号被排除**。
- 权重口径（`schedulerCandidateWeight`）：权重 = 积分 + 池级基数（池内最大积分的一成，至少 1）。
  基数与积分同阶但恒小于积分量级，保证「积分越高权重越高」的单调关系不被翻转，
  同时给低积分账号留出稳定承流通道。积分 ≤ 0 的账号压到最小权重 1（不排除）；
  积分未知的账号按「基数/10、至少 1」参与（缺数据不应导致账号被排除）。
- 为什么声明 `SchedulerAcrossPriorities`：宿主默认只把最高 priority 档的候选交给调度器，
  不开这个开关，生产 4 个 priority=0 的账号永远看不到积分，积分排序会被 priority 分层挡住。
- 为什么不把积分写回凭据 `priority`：积分是一小时刷新一次的快照，写回会覆盖用户手工设置的值，
  等于用陈旧数据固化路由决策；调度器只返回「这一票给谁」，不污染凭据文件。
- 为什么全部候选积分未知时交回宿主（`Handled:false`）：此时本插件没有排序依据，
  不应用自己的候选顺序覆盖宿主的跨 provider failover。
- 宿主契约（SDK v8.0.32 源码核实）：调度槽**排他单槽** —— `internal/pluginhost/scheduler.go`
  的 `schedulerRecord()` 遍历 `activeRecords()`，遇到第一个声明 `Capabilities.Scheduler` 的插件即返回；
  `Handled:false` 只回退宿主内建 selector，**不转问第二个插件**。槽位归属按 `sortRecords()`
  （priority 降序，相同则 id 字典序升序）。本插件声明后即成为宿主唯一调度器。
- **副作用如实说明**：占用全局调度槽意味着 workbuddy / traework 的 `scheduler.pick` 不再被调用。
  二者实现的是「面板选中的活动账号 + 会话粘性（session 模式，1 小时 TTL）+ 失效时切号」，
  **不是等分轮询**——退回宿主内建 round-robin 后，这些能力一并失效。
  另需注意：workbuddy / traework 对非本 provider 的候选本就返回 `Handled:false`，
  即它们原本就不处理 minimax 流量，槽位易主不影响 minimax 之外的 provider 之间的相对分配。
- 生产实测（2026-12-13）：生产声明 `Scheduler` 的插件为 workbuddy / traework / doubao / minimax，
  其中 lobster 虽 `priority: 100` 但未声明 Scheduler，不参与槽位竞争。
  按 `sortRecords()`（priority 降序 → id 字典序）判定，本插件 id `minimax-provider` 字典序最靠前，
  预期可取得调度槽；该判定仍需以发布后的生产实测为准。
- 测试（`minimax/internal/plugin/scheduler_test.go`）：13 个用例全 PASS，覆盖积分降序优先、
  加权分布、跨 priority 档分流、积分耗尽账号保底承流、未知积分参与、忽略手工 priority、
  等积分等价轮询、禁用与外部 provider 候选跳过、无积分时交回宿主、注册能力声明。
- 生产真实积分仿真（9000 次调度，9 个账号，本轮实测复验）：`ed9b`(1951.583)=23.14%、
  `27bd`(1546.277)=18.78%、`1af2`(1000)=12.89%、`f7d8`(940.568)=12.23%、
  `19a4`(868.292)=11.47%、`9cc2`(800)=10.73%、`6771`(800)=10.73%、
  `0d53`(0)=0.01%、`a0ca`(0)=0.01%；所有账号 > 0 且积分最高者拿最高份额；
  积分为 0 的账号权重被压到 1，只拿到兜底级流量。
- 版本说明：`main.go` 的 `version` 由 CI 以 `-ldflags -X main.version=<x.y.z>` 注入，
  本轮只 bump `minimax/VERSION`，不改 `main.go` 的本地兜底值 `0.0.0-dev`。
## 0.2.24 (2026-12-12)

### Feature - 面板统计行新增「可用积分」汇总卡

- 需求：用户原话「可以这一行, 加一个卡片, 展示可用积分, 一行5个卡片。」
  经问答卡裁定为「统计行补第 5 张汇总卡」——在账号总数 / 启用 / 停用 / 授权账号
  这一行新增第 5 张卡，展示全部账号的可用积分合计，不新增独立行、也不拆成每账号一张卡。
- 改动落点：`minimax/internal/plugin/panel.html`（纯前端，后端契约未变）。
  积分早已随 `quota.credit` 下发，本轮不新增接口、不改 `/accounts` 返回体。
- 汇总口径（新增前端函数 `sumAvailableCredit`）：
  1. 只累加**未停用账号**的积分——停用账号不参与路由，积分不应计入可用口径
     （对齐 coze 面板既有的 `if(!a.disabled && …)` 过滤）。
  2. 只累加**纯数字**形态的积分；带单位或说明文字的形态（例如签到积分「100 积分」）
     量纲不同，按未知处理、不参与累加。
  3. 负数按无效处理，不参与累加。
  4. 没有任何已知积分时返回 `null`，界面显示「—」，**不伪造 0 积分**
     （沿用 `panel_snapshot.go` 既有约定）。
  5. 合计保留 3 位小数（`Math.round(sum*1000)/1000`），避免浮点尾数。
- 渲染：`.summary` 栅格由 `repeat(4,…)` 改为 `repeat(5,minmax(0,1fr))`；
  `renderSummary(sum, total, accounts)` 新增 accounts 入参，第 5 项渲染为
  「可用积分 / <合计> 积分」，数值与单位分两级字号。
- 验证：新增 `TestPanelSummarySumsAvailableCredit`（口径边界）与
  `TestPanelSummaryRendersAvailableCreditCard`（真实渲染输出）两个用例，
  连同既有 `TestPanelTimeRendersLocalZoneWithUTCNote`、`TestPanelTimeFormatterOutput`
  共 4 个用例全 PASS；`go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿。
- 文档：`doc/2-需求/2026-12-12_214500_minimax面板可用积分汇总卡需求.md`、
  `doc/5-tests/2026-12-12_214500_minimax面板可用积分汇总卡_测试记录.md`、
  `doc/6-review/2026-12-12_214500_minimax面板可用积分汇总卡_6-review.md`。

## 0.2.23 (2026-12-12)

### Fix - 0.2.22 引入的回归：priority/disabled 形态不合法会让整份凭据解析失败

- 背景：0.2.22 把 `priority` 建模成裸 `*int`，`disabled` 建模成裸 `bool`。宿主
  `sdk/cliproxy/auth/priority.go` 的 `ApplyAuthPriorityMetadata` 实际同时接受 JSON 数字与
  数字字符串（`"30"`），宿主 `internal/pluginhost` 的 `parseBoolValue` 同样接受可
  `strconv.ParseBool` 的字符串。这些形态在宿主侧是合法的。
- 问题：裸 `*int` / 裸 `bool` 遇到合法但非 Go 原生类型的形态时，`json.Unmarshal` 直接报错，
  `ParseAuth` 随即返回 `invalid JSON`，**账号在宿主侧直接消失**——比优先级本身更严重。
  该回归由 0.2.22 自身引入，0.2.22 已发布上线，必须出新版本修复。
- 修复：`priority` 改用自定义类型 `priorityValue`，承载原始 JSON 字节并按宿主口径解析
  （数字按 `int(float64)` 截断，字符串按 `strconv.Atoi`，其余形态一律忽略）；
  `disabled` 改用 `boolValue`（接受布尔与可 `ParseBool` 的字符串）。
  非法形态一律按「未设定」处理，不再让整份凭据解析失败。
  写回时原样保留用户手写的形态（字符串仍写字符串），不静默改写。
  `resolvePanelPriority` 相应改为「非法形态等同未设定，继续往下回落」，不把非法值当成「已设为 0」。
- 验证：新增/扩写 `priority_persist_test.go` 至 6 个用例组（13 种 priority 形态对齐宿主口径、
  形态往返保留、`disabled` 形态、**`ParseAuth` 端到端不因形态失败**、导入路径容忍、
  面板回落）全部 PASS；`go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿。
- 文档：`doc/4-bugs/2026-12-12_190900_MiniMax面板调用优先级重写归零根因与修复.md`（补充「0.2.22 回归与 0.2.23 修复」章节）。

## 0.2.22 (2026-12-12)

### Fix - 面板「调用优先级」重写即归零（两处缺陷叠加）

- 现象：面板「调优先级」设置后当时生效，但做一次导出/导入、或等一次 8 小时自动令牌续期后，
  再打开面板优先级又显示回默认值 0。用户反馈「调用优先级好像没有持久化成功，我们经常开到默认恢复为0」。
- 根因一（真丢）：`internal/plugin/auth.go` 的 `authRecord` 是凭据文件的持久化形状，却没有建模
  `priority`。导入（`accountops.go`）、令牌续期（`oauth_refresh.go`）、登录首次落盘
  （`oauth.go`）、导出 zip（`accountops.go`）全部以它为序列化载体，「读文件 → Unmarshal →
  Marshal 写回」每走一次就把 priority 擦一次。生产实证：5 个 OAuth 凭据里只有 19:08:59 手工
  改过的那个还带 `priority:30`，其余 4 个在 17:59:57「导出→导入」后被整体重写、priority 消失；
  日志同时显示 `auth file changed (WRITE)` 四条与 `POST .../import`。
- 根因二（假丢）：`panel.go` 的 `resolvePanelPriority` 注释写「配置优先，其次记录内值」，
  实现里却没有读记录值这一步，对没有 API Key 的 OAuth 账号恒定返回类型默认值 0。
  而宿主 `ApplyAuthPriorityMetadata` 实际以凭据文件的 `priority` 覆盖插件属性值，
  所以真正生效的是文件值，面板必须显示它。
- 修复：`authRecord` 补 `Priority *int`（nil 区分「未设定」与「设为 0」）与 `Disabled bool`
  （同源缺陷：不建模会让「导出再导入」把停用账号复活）；`resolvePanelPriority` 改为
  文件值 → 配置值 → 类型默认。`handlePriority` 本身实现正确（`map[string]any` 承载原始字段、
  只替换 priority、走宿主 `host.auth.save`），仅补注释，行为不变。
- 验证：新增 `priority_persist_test.go` 四个用例（结构体往返保留 priority/disabled、
  文件值优先于配置值、未设定时回落、调优先级不擦其它字段）全 PASS；
  `go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿（plugin 包 14.758s）。
- 遗留：生产已被擦除的 4 个账号原值无法恢复，发布后需在面板重新设置一次，此后不再丢失。
- 文档：`doc/4-bugs/2026-12-12_190900_MiniMax面板调用优先级重写归零根因与修复.md`。

## 0.2.21 (2026-12-12)

### Fix - 存量 OAuth 凭据未随 provider 改名迁移，导致模型消失、推理 400

- 现象：0.2.20 把 `ProviderID` 改成 `minimax-oauth` 并热重载生效后，管理面板「认证文件」里
  4 个 OAuth 账号仍在，但「排除模型 / 模型别名」显示尚未配置，`/v1/models` 里没有任何
  MiniMax OAuth 模型，`POST /v1/chat/completions` 传 `minimax/MiniMax-M3` 返回
  `400 unknown provider for model`。
- 根因：宿主 `internal/watcher/synthesizer/file.go` 的 `synthesizeFileAuths` 只按凭据文件
  的 `type` 字段决定把记录交给哪个插件解析；0.2.19 及更早写入的 `type` 是 `minimax`。
  插件改名后宿主内存里这些账号的 Provider 仍停在旧名，而热重载只对已有 auth 对象重新注册
  executor 与模型、不会重新解析磁盘文件，于是 `internal/pluginhost/adapters.go` 的
  `ModelsForAuth` 用 `normalizeProviderID(auth.Provider)` 匹配插件标识符时不命中 →
  不注册模型；`sdk/cliproxy/service_executors.go` 的候选 provider 判定同样不命中 →
  请求不路由到本插件 executor。生产实测印证：5 个账号中唯一 `type` 已是 `minimax-oauth`
  的那个能进插件，其余 4 个旧名账号全部缺席。
- 修复：新增 `internal/plugin/auth_migrate.go`，注册生命周期末尾在后台把旧 provider 名的
  凭据迁移到当前 `ProviderID`。改写只替换 `type` 一个字段，`access_token` / `refresh_token` /
  `id` / `label` / `region` / `disabled` 等原样保留。
  - 走宿主 `host.auth.save` 回调而非直接写盘：宿主 `saveAuthFile` 会重新 `ParseAuths`、落盘、
    `upsertAuthRecordsForPath`（同路径旧 auth 先 Remove 再 Register）并触发
    `postAuthPersistHook` → `handleAuthUpdate`，从而重新注册模型与 executor。这是唯一
    不需要重启容器就能让改名生效的正规通道。
  - 迁移放在后台 goroutine 执行：该回调会再次进入本插件解析，同步执行等于在宿主等待
    `plugin.register` 返回时反向回调宿主持锁路径。
  - 幂等：已是当前 `ProviderID` 的记录不产生保存动作；其他插件的凭据、`runtime_only` 条目、
    无绝对路径的条目一律不改写；单个文件损坏只记调试日志，不中断整轮迁移。
- 回归：新增 `TestMigrateLegacyAuthProviderRewritesTypeOnly`、
  `TestMigrateLegacyAuthProviderIsIdempotent`、
  `TestMigrateLegacyAuthProviderLeavesForeignRecordsAlone`、
  `TestMigrateLegacyAuthProviderSkipsMalformedFile`，`go test ./...` 全绿。
- 边界：原生 `openai-compatibility` 的 `name: minimax` 条目（付费 Key）一字未改；本插件不实现
  付费 Key 能力，不声明 `minimax` 标识符，因此不会把付费 Key 通道抢进插件。

## 0.2.20 (2026-12-12)

### Fix - provider 名与原生 openai-compatibility 条目不撞车

- 现象：0.2.19 消除了 401 `missing provider baseURL`，但通道仍 404，请求落点是
  账号网关的 `/chat/completions`，而非插件自己的 `/mavis/api/v1/llm/v1/messages`。
- 根因：宿主 `sdk/cliproxy/service_executors.go` 的 `hasNativeOpenAICompatExecutorConfig`
  有两条判定，命中任一就为该 provider 保留原生 openai-compatibility executor 并跳过插件
  executor 注册：① 凭据属性 `base_url` 非空立即返回 true（先于 config 遍历）；② 由
  `Provider` 推导的候选名与 `config.yaml` 里某条 openai-compatibility 的 `name` 相等。
  生产 `config.yaml` 有一条 `name: "minimax"` 的原生条目，与本插件历史 provider 名撞车；
  而 0.2.18/0.2.19 为消除 401 写入属性层的 `base_url` 又持续命中第 ① 条。
- 修复：
  - `ProviderID` 由 `minimax` 改为 `minimax-oauth`，彻底避开同名条目。本插件**不实现
    付费 Key 能力**，付费 Key 继续由 CPA 原生 openai-compatibility 承担。
  - 属性层不再写入 `base_url`（`parseOAuthRecord`）；`RefreshAuth` 改为摘除遗留
    `base_url`，并回写 Provider 为当前 `ProviderID`（宿主只在插件返回空值时才回填旧值）。
  - `resolveCredential` / `resolveExecution` 移除同源的 oauth `base_url` 回填。
  - 新增 `LegacyProviderID` 与 `isOwnProvider`，`ParseAuth`、执行入口、额度、导入、
    面板过滤、清理路径与注册去重全部兼容存量 `type:"minimax"` 凭据。
  - 对外模型名前缀仍由 `model-prefix`（默认 `minimax`）决定，客户端可见模型名不变。
- 回归：`TestOAuthRecordOmitsBaseURL`、`TestRefreshAuthStripsLegacyOAuthBaseURL`、
  `TestRefreshAuthRewritesLegacyProvider`、`TestAuthParseAcceptsLegacyProviderRecord` 新增；
  旧断言 `base_url` 必存在的两个用例改写为断言其不存在。
- 已知未验证：生产行为需上线后由真实请求证实；存量凭据的重新材料化依赖宿主续期或重载。

## 0.2.19 (2026-12-12)

### Fix - 存量 OAuth 凭据续期时补齐 base_url（0.2.18 未能覆盖已安装凭据）

- 现象：0.2.18 热重载生效（`hot reloaded active_version=0.2.18`、落盘 `.so` sha256 与 release 一致）后，
  生产 4 个 oauth 账号的宿主凭据属性仍为空，真实请求继续 401 `missing provider baseURL`，整池依旧不可用。
- 根因：`base_url` 只写进了 `ParseAuth` 的返回值，而存量凭据是 0.2.17 及更早版本材料化的，宿主已持久化的属性里没有该键；
  插件的 `RefreshAuth` 此前把 `req.Attributes` 原样透传，续期不会重新材料化属性，旧凭据永远补不上。
- 修复：`RefreshAuth` 在 `base_url` 缺失时按 `region` 补 `oauthAgentOrigin(region)`（cn → `https://agent.minimaxi.com`，
  intl → `https://agent.minimax.io`），只补缺失键，已存在的 `base_url` 与其他属性一律不改写。
- 回归：新增 `TestRefreshAuthBackfillsDerivedBaseURL`，断言缺 `base_url` 的存量属性续期后带上账号网关、既有属性保留、
  已带 `base_url` 的 API Key 凭据不被改写；撤销该修复时用例失败（`base_url = ""`），构成有效反证。
- 运维：热重载后触发一次账号续期/刷新即可让存量凭据重新材料化。

## 0.2.18 (2026-12-12)
