// accountFailover.go 实现按账号的阶梯冷却路由排除。
//
// 纯内存冷却模型（2026-12-13 用户裁定）：一次失败只写本文件的内存阶梯冷却，
// 不写盘、不写 DB。冷却到期账号自动回路由，不依赖任何后台循环或探活。
//
// 此前这里是「双写」：一次失败同时写内存阶梯冷却与 failover_disable.go 的盘上
// 禁用。盘上禁用是把号从宿主路由里彻底摘掉，恢复只由 10 分钟禁用探活决定。
// 这条链路已整体退役，原因有二：
//   1. 结构性单点：账号能否回到路由唯一依赖「禁用探活循环跑一轮且探通」。该循环
//      在 2026-12-12 16:51 因热重载退出后未再恢复，5 个账号卡在禁用态 1~2 天。
//   2. 容量归零风险：写盘禁用摘除的是宿主选择器真正看得见的状态，一次上游抖动
//      叠加「连续失败门限」也可能把整池健康号逐个摘光。
//
// 冷却探活（原 cooldown_probe.go）已按用户裁定移除：到期前不再主动回放，
// 阶梯只按时间衰减，面板「失败N次/冷却」继续如实展示。
//
// 上游账号失败（HTTP 429 / 402 / 5xx 或传输层错误）后进入冷却窗口，窗口期内
// 调度器路由的新请求一律跳过该账号，让会话改落到健康账号，而不是继续往同一个
// 已耗尽的账号上堆失败。
//
// 冷却时长按连续失败次数阶梯递增：第 1 次 10 分钟、第 2 次 20 分钟、第 3 次
// 30 分钟……封顶 60 分钟。瞬时过载类失败（429 无额度标记 / 软限流文案 /
// 上游零字节断流）与硬失败走同一条阶梯路径，不再单独豁免计数。连续失败计数
// 同时用于面板「失败N次」展示；异常池隔离已于 2026-09-08 移除，计数不再触发
// 任何冻结或停用。
//
// 任意一次成功请求都会清零计数并立即解除冷却。冷却状态只存内存：不写 auth
// 文件、不写 DB，进程重启即清空。可通过插件配置 `account_failover: false`
// 整体关闭该机制。
//
// 唯一的例外是账号级永久封禁（上游 11140），它不是「冷却」而是「永不自动
// 恢复」的硬状态，由 permanent_ban.go 承担判据与持久化。
//
// 最近修改时间：2026-10-28；改动原因：阶梯基数由 60s 调整为 10 分钟、上限由 10 分钟调整为 60 分钟（封顶档 6）。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用与禁用探活，改为纯内存冷却模型。
package main

import (
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// failoverCooldownBase 是阶梯基数：每次连续失败使冷却窗口增加一个基数，
// 首次失败即冷却一个基数（10 分钟），第 n 次失败冷却 n × 10 分钟。
const failoverCooldownBase = 10 * time.Minute

// failoverCooldownMax 是阶梯上限：连续失败再多也不超过 60 分钟。
const failoverCooldownMax = 60 * time.Minute

// failoverCooldownLadderCap 是达到上限所需的连续失败次数（60min / 10min = 6）。
// 先比较次数再相乘，避免 count 极大时的乘法溢出。
const failoverCooldownLadderCap = int(failoverCooldownMax / failoverCooldownBase)

// failoverPruneInterval bounds how often stale (zero-count) failover states
// are swept from memory. Aligned with the session-binding pruner.
const failoverPruneInterval = 5 * time.Minute

var (
	// failoverEnabled gates the whole mechanism. Default true; set false via
	// plugin config account_failover: false to restore pre-failover behavior.
	failoverEnabled   = true
	failoverEnabledMu sync.RWMutex

	// failoverMu guards failoverStates.
	failoverMu     sync.Mutex
	failoverStates = make(map[string]*authFailoverState)
)

// authFailoverState tracks consecutive failures for one account.
//
// 双层冷却：账号级字段保持原语义（面板展示、全池让位），模型维度由
// modelStates 承担。一次失败按 classifyUpstreamFailure 的判定落到其中一层，
// 不再所有失败都写账号级——否则限流这类「只对某个模型成立」的失败会把整个
// 账号从所有模型上摘掉，反而缩小可用池。
type authFailoverState struct {
	count         int       // consecutive failures; reset to 0 on success
	cooldownUntil time.Time // zero means not cooling down
	// lastModel 记录最近一次触发冷却的上游模型（已归一化），供禁用探活回放。
	lastModel string
	// modelStates 保存账号×模型级冷却，键为归一化后的上游模型名。
	modelStates map[string]*modelFailoverState
}

// modelFailoverState tracks consecutive failures for one account × model pair.
type modelFailoverState struct {
	count         int
	cooldownUntil time.Time
}

func init() {
	go func() {
		ticker := time.NewTicker(failoverPruneInterval)
		defer ticker.Stop()
		for range ticker.C {
			pruneFailoverStates()
		}
	}()
}

// failoverActive reports whether the failover mechanism is enabled.
func failoverActive() bool {
	failoverEnabledMu.RLock()
	defer failoverEnabledMu.RUnlock()
	return failoverEnabled
}

// setFailoverEnabled toggles the whole mechanism (config / tests).
func setFailoverEnabled(on bool) {
	failoverEnabledMu.Lock()
	failoverEnabled = on
	failoverEnabledMu.Unlock()
}

// failoverCooldownFor 返回第 count 次连续失败对应的阶梯冷却时长。
// 时长按 failoverCooldownBase 线性递增并在 failoverCooldownMax 封顶，
// count <= 0 返回零值表示不冷却。
// [参数] count: 当前连续失败次数，由 recordAccountFailure 递增、成功后清零。
// [返回] 本次失败应施加的冷却时长。
// 最近修改时间：2026-10-19；改动原因：阶梯基数由 30s 调整为 60s（仍为 base × count、上限 10 分钟）。
func failoverCooldownFor(count int) time.Duration {
	if count <= 0 {
		return 0
	}
	if count >= failoverCooldownLadderCap {
		return failoverCooldownMax
	}
	return failoverCooldownBase * time.Duration(count)
}

// isAccountFailure reports whether an upstream response counts as an account
// failure for failover purposes. Transport-level failures (status 0), 5xx,
// rate limiting (429 / body markers), hard credit errors and account-level
// 4xx (401/403/404/405 — wrong token, missing permission, endpoint or
// method not available for THIS account) all count. Business 4xx (400) is
// excluded: it reflects the request, not the account.
func isAccountFailure(status int, body string) bool {
	if status == 0 || status >= 500 {
		return true
	}
	if isSoftRateLimit(status, body) || isHardCreditError(status, body) {
		return true
	}
	return isAccountLevel4xx(status)
}

// shouldRotateOnUpstreamErr 判定一次上游失败是否值得在同请求内换号。
// 账号级 4xx（401/403/404/405）、429 与 5xx 都值得换号；HTTP 200 内的 SSE
// 业务错误帧（上游以 200 承载配额/限流等失败，见 traework 生产实证）走
// body-marker 分类，命中账号级同样换号。
//
// 渠道级容量满载（6021 / queue.full）是唯一不换号的失败：换任何账号都会
// 撞同一堵墙，换号只会放大请求量（参考实现记录 2026-10-15 实案）。
// 402 硬额度也不换号——由生命周期写盘禁用接管。
//
// 最近修改时间：2026-09-06 17:00:00；改动原因：同步 traework 的 200 SSE 业务错误换号修复。
// 最近修改时间：2026-10-31；改动原因：5xx 纳入换号、渠道满载显式排除。
func shouldRotateOnUpstreamErr(status int, errBody string) bool {
	// 渠道满载优先于其它判据：它常以 429/5xx 承载，必须先排掉。
	if isQueueFullBody(errBody) {
		return false
	}
	if status == http.StatusOK {
		return isAccountFailure(status, errBody)
	}
	return shouldRotateOnStatus(status)
}

// isAccountLevel4xx reports whether a 4xx status reflects an account-level
// problem (the credential/endpoint on this account is wrong) rather than a
// request-level problem. 401/403/404/405 mean the upstream rejected access
// for THIS account: token expired, no permission, route missing, or method
// not allowed. Retrying with a different account has a real chance of
// succeeding. 400 is intentionally excluded — it almost always means the
// request body was malformed by us and would fail identically on every
// other account.
//
// 429 (Too Many Requests / soft rate limit) is INCLUDED here as of v0.14.2:
// the upstream soft rate limit is usually per-account or per-tenant, so
// rotating to the next candidate (filtered by cooldown) is the
// cheapest way to recover inside a single request. The cross-request
// cooldown still applies in parallel via isAccountFailure /
// recordAccountFailure — i.e. a 429-triggered same-request rotation also
// lifts the failed account's laddered cooldown so subsequent requests route
// away from it. When the upstream limit is genuinely global (shared
// IP/region quota across every workbuddy account), same-request rotation
// burns the budget without progress; pickNextAuth still has to surface an
// ok=false signal once the pool is exhausted.
func isAccountLevel4xx(status int) bool {
	switch status {
	case http.StatusUnauthorized, // 401
		http.StatusForbidden,        // 403
		http.StatusNotFound,         // 404
		http.StatusMethodNotAllowed, // 405
		http.StatusTooManyRequests:  // 429 — v0.14.2: same-request rotation
		return true
	}
	return false
}

// shouldRotateOnStatus 判定一个非 2xx 上游状态是否值得在同一请求内换号续试。
//
// 与 isAccountLevel4xx 的分工：本函数覆盖同请求换号的全集，即在账号级 4xx
// 之外额外纳入 5xx。5xx 在高峰期几乎必然发生（上游过载通常只影响部分后端），
// 过去只在跨请求冷却层级处理，等于让用户直接承受第一次失败。
//
// 仍然排除的形态：
//   - 402 硬额度：换号也可能撞额度墙，且明确由生命周期写盘禁用接管；
//   - 400/422 请求形状：换任何账号都同样失败，白烧预算。
//
// [参数] status：上游 HTTP 状态码。
// [返回] true 表示应在同请求内换下一个账号。
// 最近修改时间：2026-10-31；改动原因：新增，把 5xx 纳入同请求换号。
func shouldRotateOnStatus(status int) bool {
	if isAccountLevel4xx(status) {
		return true
	}
	return status >= 500 && status <= 599
}

// normalizeFailoverKey canonicalizes an auth identifier across various representations:
// trims spaces, strips .json suffix, and removes provider prefixes.
func normalizeFailoverKey(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimSuffix(s, ".json")
	for _, p := range []string{"workbuddy-", "qoderwork-", "traework-"} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

func setCooldownRecordLocked(authID string, until time.Time, count int, bumpCount bool) {
	keys := []string{authID}
	if norm := normalizeFailoverKey(authID); norm != "" && norm != authID {
		keys = append(keys, norm)
	}
	for _, k := range keys {
		st := failoverStates[k]
		if st == nil {
			st = &authFailoverState{}
			failoverStates[k] = st
		}
		if bumpCount {
			st.count++
		} else if count > 0 {
			st.count = count
		}
		st.cooldownUntil = until
	}
}

// recordAccountFailure 递增账号连续失败计数并按阶梯延长冷却窗口。
// 返回 true 表示该失败已计入。调用方须使用与调度器相同的 auth.ID 作为键。
//
// 瞬时过载类失败（429 无额度标记、软限流文案、上游零字节断流，见
// isTransientThrottle）与硬失败（额度耗尽 / 401/403/404/405 / 5xx / 传输错误）
// 共用同一条计数与阶梯路径：软失败不再豁免计数，网关抖动会让账号沿阶梯
// 逐次冷却更久，直到出现一次成功请求才清零回落到 60s。
//
// 异常池隔离已于 2026-09-08 移除：失败只延长冷却窗口，账号到期后自动重新
// 进入路由，不冻结、不做每日刷新、不需要人工解冻。
// [参数] authID: 账号唯一标识；status: 上游 HTTP 状态码；body: 上游响应正文。
// [返回] true 表示失败已计入冷却阶梯，false 表示按判定不予记账。
// 最近修改时间：2026-10-16 23:29:50；改动原因：软失败并入阶梯计数，移除 coolDownAccount 旁路。
func recordAccountFailure(authID string, status int, body string) bool {
	return recordAccountFailureForModel(authID, "", status, body)
}

// recordAccountFailureForModel 按分类维度记账：账号级失败写账号层，
// 账号×模型级失败写模型层并同时记录 lastModel。
//
// 模型维度必须由调用方传入已归一化的上游模型名（resolveUpstreamModel 的结果）；
// 传空串时退化为纯账号级记账，与历史行为一致，供尚未改造的调用点继续工作。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名，可为空；
// status：上游 HTTP 状态码；body：上游响应正文。
// [返回] true 表示失败已计入冷却阶梯，false 表示按判定不予记账。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增账号×模型双层冷却。
func recordAccountFailureForModel(authID, model string, status int, body string) bool {
	if !failoverActive() {
		return false
	}
	return recordFailureScopedWithCause(authID, model, classifyUpstreamFailure(status, body), status, body)
}

// recordSSEErrorFailureForModel 记录 HTTP 200 承载的业务错误帧。
//
// 这类失败不经过状态码判据（响应本身是 200），调用方已确认它值得记账，
// 因此不允许被分类成「不冷却」。额度类错误帧仍归账号级（额度耗尽与模型无关），
// 其余（限流、并发、模型不可用）归账号×模型级。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名；body：错误帧文本。
// [返回] true 表示已计入冷却。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增，SSE 业务错误帧按模型维度记账。
func recordSSEErrorFailureForModel(authID, model, body string) bool {
	if !failoverActive() {
		return false
	}
	// 分类必须走统一判据，不能写死 failureScopeAuthModel：
	// 内容审核拦截（content_filter）落 model_rate_limit，一旦被当成 AuthModel
	// 就会写盘禁用账号，把与审核无关的健康号逐个摘掉（整池清零事故同形）。
	// 2026-11-12 新增：finish_reason=content_filter 终止分片经此记账。
	//
	// [参数] body 在 SSE 路径上是分片/错误帧原文，status 固定 200（响应本身是 200）。
	scope := classifyUpstreamFailure(http.StatusOK, body)
	// 渠道满载明确不记账：换任何账号都撞同一堵墙，罚号只会缩小可用池
	// 并放大拥堵。该语义由 failureScopeUpstreamBusy 承载，不得回退成 AuthModel。
	if scope == failureScopeUpstreamBusy {
		return false
	}
	// 统一判据未命中（None）但调用方已确认「这是一次值得记账的业务失败」：
	// 保持历史 AuthModel 语义，避免改变既有 SSE 记账覆盖面。
	if scope == failureScopeNone {
		scope = failureScopeAuthModel
	}
	if isHardCreditError(http.StatusOK, body) {
		scope = failureScopeAccount
	}
	return recordFailureScoped(authID, model, scope)
}

// recordFailureScoped 是失败记账的唯一落点：只写内存阶梯冷却。
// 调用方必须已完成分类与开关判定。
//
// 2026-12-13 退役写盘禁用后，这里不再有任何落盘副作用：失败只进入内存冷却阶梯，
// 冷却到期自动回路由。写盘禁用（disabled:true）与配套的禁用探活已整体退役——
// 那条链路的恢复唯一依赖「10 分钟一轮的禁用探活循环」，该循环一旦随热重载退出，
// 账号就会永久失联（2026-12-12 生产实证：5 个账号卡在禁用态 1~2 天）。
//
// 保留 scope 维度不变：分类仍然决定「冷却账号整体」还是「只冷却该模型」，
// 这正是冷却语义的核心，分类逻辑与阶梯参数一字未改。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名，可为空；
// scope：记账维度。
// [返回] true 表示已写入；不记账的维度返回 false。
// 最近修改时间：2026-10-21；改动原因：失败双写——冷却阶梯 + 盘上禁用。
// 最近修改时间：2026-10-31；改动原因：按分类决定是否写盘禁用，并加连续失败门限。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，只保留内存冷却阶梯。
func recordFailureScoped(authID, model string, scope failureScope) bool {
	return recordCooldownScoped(authID, model, scope)
}

// recordFailureScopedWithCause 在 recordFailureScoped 基础上带上本次失败的原始
// status/body。
//
// 保留 status/body 参数是为了不改动调用方签名：它过去供写盘禁用门限区分
// 「瞬时抖动」与「确定性故障」，该门限已随写盘禁用退役，参数现仅作透传。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名；scope：记账维度；
// status/body：本次失败原始信息，未知时传 0/""。
// [返回] true 表示已写入；不记账的维度返回 false。
// 最近修改时间：2026-10-31；改动原因：新增，把失败原因透传给门限判定。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用门限，参数降级为透传。
func recordFailureScopedWithCause(authID, model string, scope failureScope, status int, body string) bool {
	_ = status
	_ = body
	return recordCooldownScoped(authID, model, scope)
}

// recordCooldownScoped 按给定维度写入内存阶梯冷却，是冷却侧的唯一写入落点。
//
// 从 recordFailureScoped 拆出，只为让 RPC 留在锁外；冷却语义与拆分前完全一致。
//
// 上游拥堵（failureScopeUpstreamBusy）在此直接返回 false：它既不写冷却也不写
// 禁用。把它当普通限流逐号冷却，高峰期可在数秒内把整池健康号摘光。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名，可为空；
// scope：记账维度。
// [返回] true 表示已写入冷却；不记账的维度返回 false。
// 最近修改时间：2026-10-21；改动原因：拆出锁内部分，供双写在锁外追加禁用。
// 最近修改时间：2026-10-31；改动原因：拥堵维度不记账，改用 recordsCooldown 判据。
func recordCooldownScoped(authID, model string, scope failureScope) bool {
	if !scope.recordsCooldown() {
		return false
	}
	model = strings.TrimSpace(model)
	now := time.Now()
	failoverMu.Lock()
	defer failoverMu.Unlock()

	// 账号×模型级失败：只冷却该模型，不摘掉整个账号。
	// 模型级限流（6004）走同一落点——它同样只对该模型成立。
	// 模型名为空时无维度可写，退化为账号级，避免失败被静默丢弃。
	if (scope == failureScopeAuthModel || scope == failureScopeModelRateLimit) && model != "" {
		for _, k := range failoverKeysLocked(authID) {
			st := ensureFailoverStateLocked(k)
			st.lastModel = model
			ms := st.modelStates[model]
			if ms == nil {
				ms = &modelFailoverState{}
				st.modelStates[model] = ms
			}
			ms.count++
			ms.cooldownUntil = now.Add(failoverCooldownFor(ms.count))
		}
		return true
	}

	// 账号级失败：沿用既有阶梯与键别名逻辑，行为不变。
	curCount := 0
	if st := failoverStates[authID]; st != nil {
		curCount = st.count
	} else if norm := normalizeFailoverKey(authID); norm != "" {
		if stNorm := failoverStates[norm]; stNorm != nil {
			curCount = stNorm.count
		}
	}
	newCount := curCount + 1
	until := now.Add(failoverCooldownFor(newCount))
	setCooldownRecordLocked(authID, until, newCount, false)
	if model != "" {
		for _, k := range failoverKeysLocked(authID) {
			if st := failoverStates[k]; st != nil {
				st.lastModel = model
			}
		}
	}
	return true
}

// failoverKeysLocked 返回账号键及其归一化别名，供同一状态的多个键同步写入。
// 调用方必须已持有 failoverMu。
// [参数] authID：账号唯一标识。
// [返回] 去重后的键切片，至少包含 authID 本身。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增，消除重复的键别名构造。
func failoverKeysLocked(authID string) []string {
	keys := []string{authID}
	if norm := normalizeFailoverKey(authID); norm != "" && norm != authID {
		keys = append(keys, norm)
	}
	return keys
}

// ensureFailoverStateLocked 返回账号状态，不存在时创建并注册。
// 调用方必须已持有 failoverMu。
// [参数] key：failoverStates 的键。
// [返回] 该键对应的状态指针。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增，供模型维度惰性初始化。
func ensureFailoverStateLocked(key string) *authFailoverState {
	st := failoverStates[key]
	if st == nil {
		st = &authFailoverState{modelStates: make(map[string]*modelFailoverState)}
		failoverStates[key] = st
	} else if st.modelStates == nil {
		st.modelStates = make(map[string]*modelFailoverState)
	}
	return st
}

// isAccountCoolingDown reports whether the account is currently inside its
// cooldown window and should be skipped by routing.
// It supports both exact key match and normalized-key alias resolution
// (e.g. matching UID to workbuddy-<UID>.json).
//
// 2026-12-13 退役写盘禁用后判据只剩一层：内存阶梯冷却。原先的「本进程已写盘
// 禁用」与「sidecar 记禁用」两层已随那条链路整体退役——账号不再被宿主摘除，
// 冷却到期即自动回路由，不依赖任何后台循环。
//
// 永久封禁（11140）是独立于冷却的硬状态，由 isPermanentBanned 承担，
// 不在本函数内判断：它的语义是「永不自动恢复」，与「到期即恢复」相反。
func isAccountCoolingDown(authID string) bool {
	if !failoverActive() {
		return false
	}
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	// 永久封禁（11140）是独立的一层：凭据已被上游封死，永不自动恢复，
	// 与「到期自动恢复」的冷却语义正好相反。它必须在这里单独判一次——
	// active_auth.go 的 accountRoutable 走的是本函数而不是
	// isAuthModelCoolingDown，漏掉这层会让被封账号继续承流。
	//
	// 判据放在取 failoverMu 之前：isPermanentBanned 会取 sidecar 锁，
	// 而 failoverMu → failoverStateMu 的嵌套顺序尚未约定，不要凭空引入。
	if isPermanentBanned(authID) {
		return true
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	return accountCooldownLocked(authID, time.Now())
}

// coolingDownLocked 判定账号在指定模型上是否处于冷却，调用方必须已持有 failoverMu。
//
// 为什么拆出锁内版本：isAuthModelCoolingDown 需要「先判账号级、再判模型级」，
// 而账号级判据 isAccountCoolingDown 自己会取 failoverMu。若在持锁状态下调用它
// 就会自锁死；若像历史实现那样先持锁再调用，只要账号级判据为真就会在返回前
// 再次取锁——单测与生产都会挂住。因此只保留一个真正读状态的函数，两把锁的
// 先后由外层显式安排。
//
// [参数] authID：已去空白的账号标识；model：已去空白的上游模型名，非空；
// now：判定时刻。
// [返回] true 表示该账号不应承载该模型的请求。
// 最近修改时间：2026-12-11；改动原因：新增，修掉 isAuthModelCoolingDown 的重复取锁死锁。
func coolingDownLocked(authID, model string, now time.Time) bool {
	for _, k := range failoverKeysLocked(authID) {
		st := failoverStates[k]
		if st == nil {
			continue
		}
		if ms := st.modelStates[model]; ms != nil && now.Before(ms.cooldownUntil) {
			return true
		}
	}
	return false
}
// isAuthModelCoolingDown 判定账号在指定模型上是否处于冷却中。
//
// 路由与换号必须使用本函数而非 isAccountCoolingDown：账号级冷却会让该账号
// 在所有模型上让位，而账号×模型级冷却只应让位给同一个模型。模型名为空时
// 退化为账号级判定，保证调用方尚未传模型时行为与历史一致。
//
// 判据的顺序是刻意的：永久封禁 / 账号级冷却 让位在任何模型上都成立；
// 而模型维度只认 modelStates 里真正记下来的那个模型，不能用账号级判据去
// 牵连同账号其它模型。
//
// 早期实现直接复用 isAccountCoolingDown 作为第一层，这会让「任一模型被 11128
// 命中」把所有模型都判成不可用；本函数因此改为展开账号级判据来源，
// 模型维度只看 modelStates。
//
// 2026-12-13 退役写盘禁用后，账号级来源只剩「内存阶梯冷却」与「永久封禁」两项：
// 前者到期自动恢复，后者永不自动恢复（人工启用不解除，见 permanent_ban.go）。
//
// [参数] authID：账号唯一标识；model：已归一化的上游模型名，可为空。
// [返回] true 表示该账号不应承载该模型的请求。
// 最近修改时间：2026-12-11；改动原因：账号级禁用不再牵连同账号其它模型。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，账号级来源收窄为冷却与永久封禁。
func isAuthModelCoolingDown(authID, model string) bool {
	// 永久封禁优先：11140 表示凭据已被上游封死，该号在所有模型上都不该承流。
	// 判据不放在 isAccountCooldownLevel 内，是为了让它与「到期自动恢复」的冷却
	// 语义在代码上就分得开——两者生命周期完全不同。
	if isPermanentBanned(authID) {
		return true
	}
	if isAccountCooldownLevel(authID) {
		return true
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	if !failoverActive() {
		return false
	}
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	return coolingDownLocked(authID, model, time.Now())
}

// isAccountCooldownLevel 报告账号是否处于「账号级」冷却，供 isAuthModelCoolingDown
// 与 isAccountCoolingDown 共用。
//
// 与 isAccountCoolingDown 的差别只有一条：它不看本机制写的禁用（本地集合与
// 侧车），因为调用方要的是「这个号在所有模型上都坏了」的结论。
//
// 调用方必须已释放 failoverMu：内部会自行取锁。
//
// [参数] authID：账号唯一标识。
// [返回] true 表示该账号在所有模型上都应让位。
// 最近修改时间：2026-12-11；改动原因：新增，拆出纯冷却阶梯判定以避免重复取锁死锁。
func isAccountCooldownLevel(authID string) bool {
	if !failoverActive() {
		return false
	}
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	return accountCooldownLocked(authID, time.Now())
}

// accountCooldownLocked 是 isAccountCooldownLevel 的锁内版本，调用方必须已持有
// failoverMu。
//
// [参数] authID：已去空白的账号标识；now：判定时刻。
// [返回] true 表示该账号的账号级冷却尚未到期。
// 最近修改时间：2026-12-11；改动原因：新增，供 isAccountCoolingDown 复用同一段阶梯判据。
func accountCooldownLocked(authID string, now time.Time) bool {
	if st := failoverStates[authID]; st != nil && now.Before(st.cooldownUntil) {
		return true
	}
	target := normalizeFailoverKey(authID)
	if target == "" {
		return false
	}
	if st := failoverStates[target]; st != nil && now.Before(st.cooldownUntil) {
		return true
	}
	for k, st := range failoverStates {
		if st == nil || !now.Before(st.cooldownUntil) {
			continue
		}
		normK := normalizeFailoverKey(k)
		if normK == target || strings.Contains(normK, target) || strings.Contains(target, normK) {
			return true
		}
	}
	return false
}

// resetCooldownState 清掉账号在内存里的全部冷却痕迹（计数、窗口、失败模型、
// 模型维度）。成功请求与探活成功都用它，避免两处各写一遍清零字段清单。
//
// [参数] authID：账号唯一标识。
// 最近修改时间：2026-10-21；改动原因：新增，供成功路径与探活路径复用。
func resetCooldownState(authID string) {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, k := range failoverKeysLocked(authID) {
		if st := failoverStates[k]; st != nil {
			st.count = 0
			st.cooldownUntil = time.Time{}
			st.lastModel = ""
			// 一次成功只证明该账号整体可用；模型维度的残留冷却若不清，
			// 已恢复的账号仍会被单个历史模型挡住。
			st.modelStates = nil
		}
	}
}

// resetAccountFailover clears the failure counter and cooldown after a
// successful request. Call it on every upstream success.
//
// 2026-12-13 退役写盘禁用后，本函数只清内存冷却阶梯：不再有盘上禁用需要解除，
// 也不再需要发宿主 RPC。永久封禁不会被成功请求清除——11140 表示凭据被上游
// 封死，一次成功不构成它已恢复的证据（取 A 语义，见 permanent_ban.go）。
func resetAccountFailover(authID string) {
	if !failoverActive() {
		return
	}
	resetCooldownState(authID)
}

// resetAuthModelFailover 只清除指定账号×模型的冷却，保留账号级状态。
// 供模型维度清理使用，避免把其它模型的冷却一起抹掉。
// [参数] authID：账号唯一标识；model：已归一化的上游模型名。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增，供探活精确清除模型维度。
func resetAuthModelFailover(authID, model string) {
	if !failoverActive() {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, k := range failoverKeysLocked(strings.TrimSpace(authID)) {
		if st := failoverStates[k]; st != nil {
			delete(st.modelStates, model)
		}
	}
}

// clearAuthModelCooldowns 清除某个模型上的冷却记录。
//
// 传空 authID 时清空该模型在所有账号上的记录，用于「一次成功证明模型已恢复」
// 的场景；传了 authID 时只清该账号。账号级冷却不受影响——它代表账号整体不可用，
// 与单个模型的恢复无关。
//
// [参数] authID：账号标识，空表示全部账号；model：已归一化的上游模型名。
// 最近修改时间：2026-10-20；改动原因：新增，统一模型维度清理的唯一落点。
func clearAuthModelCooldowns(authID, model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	authID = strings.TrimSpace(authID)
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for k, st := range failoverStates {
		if st == nil || st.modelStates == nil {
			continue
		}
		if authID != "" && !failoverKeyMatches(k, authID) {
			continue
		}
		delete(st.modelStates, model)
	}
}

// failoverKeyMatches 判定一个 failoverStates 键是否指向给定账号。
// 键可能是 UID、auth.ID 或 auth_index，因此同时比对归一化别名。
// [参数] key：failoverStates 的键；authID：目标账号标识。
// [返回] true 表示该键属于目标账号。
// 最近修改时间：2026-10-20；改动原因：新增，供按账号清理模型冷却。
func failoverKeyMatches(key, authID string) bool {
	if key == authID {
		return true
	}
	return normalizeFailoverKey(key) == normalizeFailoverKey(authID)
}

// pruneFailoverStates removes zero-count states (successfully reset, no
// longer cooling down). Failed-but-not-cooling-down states are kept: their
// counter persists until a success resets it.
func pruneFailoverStates() {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for k, st := range failoverStates {
		if st == nil {
			delete(failoverStates, k)
			continue
		}
		// 账号层已成功清零且没有模型维度残留时整体删除。模型维度与账号层同语义：
		// 计数保留到一次成功为止，不按冷却到期清理——否则阶梯会反复回落到 60s。
		if st.count == 0 && len(st.modelStates) == 0 {
			delete(failoverStates, k)
		}
	}
}

// failoverStateSnapshot returns a copy of the account's failover state.
// Used by tests and by the dashboard (panel.go) to surface the consecutive
// failure count + cooldown window in the account cards.
func failoverStateSnapshot(authID string) (count int, cooldownUntil time.Time, ok bool) {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st, ok := failoverStates[authID]
	if !ok {
		return 0, time.Time{}, false
	}
	return st.count, st.cooldownUntil, true
}

// authModelFailoverSnapshot 返回账号×模型维度的冷却状态，供单测与诊断使用。
// [参数] authID：账号唯一标识；model：已归一化的上游模型名。
// [返回] 该模型的连续失败次数、冷却截止时间、是否存在记录。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增账号×模型双层诊断入口。
func authModelFailoverSnapshot(authID, model string) (count int, cooldownUntil time.Time, ok bool) {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return 0, time.Time{}, false
	}
	ms := st.modelStates[strings.TrimSpace(model)]
	if ms == nil {
		return 0, time.Time{}, false
	}
	return ms.count, ms.cooldownUntil, true
}

// lastFailoverModel 返回账号最近一次触发冷却的模型名，供诊断与禁用探活回放。
// [参数] authID：账号唯一标识。
// [返回] 归一化后的上游模型名；无记录时为空串。
// 最近修改时间：2026-10-22；改动原因：注释对齐禁用探活口径（冷却探活已移除）。
func lastFailoverModel(authID string) string {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	if st := failoverStates[strings.TrimSpace(authID)]; st != nil {
		return st.lastModel
	}
	return ""
}

// clearFailoverStates wipes all failover state. Test helper; never called in
// production paths.
func clearFailoverStates() {
	failoverMu.Lock()
	failoverStates = make(map[string]*authFailoverState)
	failoverMu.Unlock()
}

// clearFailoverStateForAuth removes failover state for a single account key.
// Called when an account is deleted so its cooldown/counter don't leak into a
// future auth that reuses the same auth.ID (or keep a dead entry in memory).
//
// 账号删除后永久封禁记录必须一起清：它跨重启持久化在 sidecar 里，
// 留着会在 UID 复用时把新号挡在路由外。sidecar 落盘失败只记日志——
// 账号已删除，这条残留最坏结果是下次启动时多一个无效条目，不该阻断删除流程。
// [参数] authID：账号标识。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，永久封禁清理失败记日志。
func clearFailoverStateForAuth(authID string) {
	if authID == "" {
		return
	}
	failoverMu.Lock()
	delete(failoverStates, authID)
	failoverMu.Unlock()
	if err := clearPermanentBanned(authID); err != nil {
		log.Printf("[workbuddy] clear permanent ban persist failed: auth=%s err=%v",
			authID, err)
	}
}

// setFailoverCooldownUntil overrides the cooldown deadline for an account.
// Test helper (lets tests simulate cooldown expiry); never called in
// production paths.
func setFailoverCooldownUntil(authID string, until time.Time) {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		st = &authFailoverState{}
		failoverStates[authID] = st
	}
	st.cooldownUntil = until
}

// coolingModelsFor 汇总账号当前处于「账号×模型级」冷却的模型清单。
//
// 2026-12-13 退役写盘禁用后新增：面板原先只能显示账号级冷却（连败次数 +
// 倒计时），模型级冷却是隐形的——用户看到「连败 1」但看不到是哪个模型在挡，
// 无法判断该等还是该换号。
//
// 语义边界：
//   - 只收模型级冷却。账号级冷却由 Cooling / CoolUntil 表达，不重复列出。
//   - 只列尚未到期的模型。到期的条目留着会让面板显示早已恢复的故障。
//   - 同一模型在多个键（authID / 归一化别名）下各有一条记录时按最长剩余时间
//     去重，避免面板把同一个模型列成两行。
//
// [参数] authID：账号唯一标识；now：判定时刻。
// [返回] 模型冷却清单，按剩余秒数从长到短排序；无模型级冷却时返回 nil。
// 最近修改时间：2026-12-13；改动原因：新增，面板展示模型级冷却。
func coolingModelsFor(authID string, now time.Time) []cooldownModelEntry {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return nil
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	// 同一模型可能落在多个键上，取最长剩余时间作为该模型的剩余时间。
	longest := make(map[string]time.Time)
	for _, k := range failoverKeysLocked(authID) {
		st := failoverStates[k]
		if st == nil || len(st.modelStates) == 0 {
			continue
		}
		for model, ms := range st.modelStates {
			if ms == nil || !now.Before(ms.cooldownUntil) {
				continue
			}
			if cur, ok := longest[model]; !ok || ms.cooldownUntil.After(cur) {
				longest[model] = ms.cooldownUntil
			}
		}
	}
	if len(longest) == 0 {
		return nil
	}
	out := make([]cooldownModelEntry, 0, len(longest))
	for model, until := range longest {
		remaining := until.Sub(now)
		if remaining < 0 {
			remaining = 0
		}
		out = append(out, cooldownModelEntry{Model: model, Seconds: int64(remaining.Seconds())})
	}
	// 按剩余时间降序：用户最需要知道的是「还要等最久的那条」。
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seconds != out[j].Seconds {
			return out[i].Seconds > out[j].Seconds
		}
		return out[i].Model < out[j].Model
	})
	return out
}
