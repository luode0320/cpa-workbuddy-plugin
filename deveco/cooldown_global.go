package main

import (
	"sync"
	"time"
)

// 上游全局瞬时限流的时长阶梯。
const (
	// globalTransientBase 是首次网关级瞬时限流的时长。
	//
	// 取 15 秒而非模型级冷却的 60 秒：生产实测同账号同模型在 45 秒后
	// 就能重新成功，15 秒足以跳过网关的瞬时窗口，又不会把整池账号一起冻住。
	globalTransientBase = 15 * time.Second
	// globalTransientMax 是全局瞬时限流的时长上限。
	globalTransientMax = 2 * time.Minute
	// globalTransientProbeWindow 是试探请求的等待上限。
	//
	// 试探请求若一直挂着不返回，超过这个窗口再放一个新试探，
	// 避免一个悬空请求把整池账号永久堵死。
	globalTransientProbeWindow = 3 * time.Minute
)

// globalTransientGate 是网关级瞬时故障的全局闸门状态。
type globalTransientGate struct {
	// Until 是闸门打开（允许放行）的时刻。
	Until time.Time
	// Strikes 是本轮连续命中次数，决定下一次闸门时长。
	Strikes int
	// Status 是触发闸门的上游状态码，用于日志定位。
	Status int
}

var (
	// globalTransientMu 保护全局瞬时限流状态。
	globalTransientMu sync.Mutex
	// globalTransient 保存当前闸门状态。
	globalTransient globalTransientGate
	// globalTransientProbeAt 记录本轮冷却结束后试探请求的发出时刻。
	//
	// 冷却结束只放行一个请求去试探上游：它成功就清零，它再失败就继续拉长窗口。
	// 没有这个时刻，冷却一结束整池账号会同时回到候选集，
	// 在上游仍然不可用时被集体打一轮。
	// 零值表示本轮尚未放出试探名额。
	globalTransientProbeAt time.Time
)

// isGlobalTransientFailure 判断失败是否属于「与账号和模型都无关」的网关级瞬态。
//
// 判据只有一条：上游回了 5xx（含 502 HTML 错误页）。
//
// 依据（生产实测，0.4.2 变更日志）：同账号同模型 5 次连续成功；
// 换账号立刻 502，但 45 秒后同一账号又成功 —— 502 是时间窗口性的网关级故障，
// 对哪个账号、哪个模型都一样。把它记到具体「账号 × 模型」上，
// 结果就是每打一次失败就多冻一个组合，还会把刚冷却完的账号重新拉回候选集，
// 形成「换号 → 502 → 再换号」的放大。
//
// 连接层超时（timeout awaiting response headers 等）刻意不算：
// 那些错误与单个请求的体量相关，没有证据表明整池账号同时受影响。
//
// [参数] err 上游返回的错误。
// [返回] bool：是否属于网关级瞬态。
// 最近修改时间：2026-12-21 21:10:00；改动原因：502 不再记具体账号模型，改为全局瞬时限流。
func isGlobalTransientFailure(err error) bool {
	status := upstreamStatusFromError(err)
	return status >= 500 && status <= 599
}

// globalTransientActive 判断全局瞬时限流是否仍在生效。
//
// 冷却结束之后只放行一个试探请求：先到者领走名额，其余继续等待；
// 试探成功即清零，再失败则按阶梯继续拉长。
// 名额按「发出时刻 + 等待窗口」判定，不靠长期置真的标记：
// 标记一旦置真，连试探窗口过期后的新请求也会被永久拦住。
//
// [参数] 无。
// [返回] bool：true 表示此刻应跳过上游、直接返回可读的重试提示。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func globalTransientActive() bool {
	if !currentConfig().modelCooldownEnabled() {
		return false
	}
	globalTransientMu.Lock()
	defer globalTransientMu.Unlock()
	if globalTransient.Until.IsZero() {
		return false
	}
	now := time.Now()
	if now.Before(globalTransient.Until) {
		return true
	}
	if !globalTransientProbeAt.IsZero() && now.Sub(globalTransientProbeAt) < globalTransientProbeWindow {
		// 本轮试探名额已经发出去且还在等待窗口内，其余请求继续等待试探结果。
		return true
	}
	globalTransientProbeAt = now
	return false
}

// globalTransientBlocking 纯读判断闸门此刻是否应拦下新请求。
//
// 与 globalTransientActive 的区别：它绝不领取试探名额。
// 调度层先调用它拦下整池请求，真正的试探名额仍由执行器入口的
// globalTransientActive 统一领取，避免「调度层领了名额、执行器又把
// 同一个试探拦下」的自锁。
//
// [参数] 无。
// [返回] bool：true 表示此刻应拒绝取号。
// 最近修改时间：2026-12-21 22:40:00；改动原因：闸门前移到调度层，避免宿主对逐个账号记冷却。
func globalTransientBlocking() bool {
	if !currentConfig().modelCooldownEnabled() {
		return false
	}
	globalTransientMu.Lock()
	defer globalTransientMu.Unlock()
	if globalTransient.Until.IsZero() {
		return false
	}
	now := time.Now()
	if now.Before(globalTransient.Until) {
		return true
	}
	return !globalTransientProbeAt.IsZero() && now.Sub(globalTransientProbeAt) < globalTransientProbeWindow
}

// globalTransientStatus 返回触发本次闸门的上游状态码。
//
// [参数] 无。
// [返回] int：状态码；未记录时为 502。
// 最近修改时间：2026-12-21 22:40:00；改动原因：对外文案使用真实状态码。
func globalTransientStatus() int {
	globalTransientMu.Lock()
	defer globalTransientMu.Unlock()
	if globalTransient.Status <= 0 {
		return 502
	}
	return globalTransient.Status
}

// markGlobalTransient 记录一次网关级瞬态并返回本次闸门时长。
//
// [参数] err 触发闸门的错误。
// [返回] time.Duration：本次闸门时长；开关关闭时为 0。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func markGlobalTransient(err error) time.Duration {
	if !currentConfig().modelCooldownEnabled() {
		return 0
	}
	globalTransientMu.Lock()
	defer globalTransientMu.Unlock()
	globalTransient.Strikes++
	duration := globalTransientDuration(globalTransient.Strikes)
	globalTransient.Until = time.Now().Add(duration)
	globalTransient.Status = upstreamStatusFromError(err)
	// 新的冷却窗口重新开放试探名额：窗口到期时允许放行一个试探请求。
	globalTransientProbeAt = time.Time{}
	return duration
}

// clearGlobalTransient 在任一请求成功时清零闸门。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func clearGlobalTransient() {
	resetGlobalTransient()
}

// globalTransientDuration 按连续命中次数计算闸门时长。
//
// [参数] strikes 连续命中次数。
// [返回] time.Duration：闸门时长。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func globalTransientDuration(strikes int) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	duration := globalTransientBase * time.Duration(strikes)
	if duration > globalTransientMax {
		return globalTransientMax
	}
	return duration
}

// resetGlobalTransient 清空闸门，供成功清零与单测隔离使用。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func resetGlobalTransient() {
	globalTransientMu.Lock()
	globalTransient = globalTransientGate{}
	globalTransientProbeAt = time.Time{}
	globalTransientMu.Unlock()
}

// globalTransientRemaining 返回闸门剩余时间，供日志与面板判读。
//
// [参数] 无。
// [返回] time.Duration：剩余时长；无闸门时为 0。
// 最近修改时间：2026-12-21 21:10:00；改动原因：新增网关级瞬态全局闸门。
func globalTransientRemaining() time.Duration {
	globalTransientMu.Lock()
	defer globalTransientMu.Unlock()
	remaining := time.Until(globalTransient.Until)
	if remaining < 0 {
		return 0
	}
	return remaining
}
