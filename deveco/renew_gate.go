package main

import (
	"strings"
	"time"
)

// 续期退避的闸门（2026-12-13）。
//
// 宿主的刷新失败路径固定按 refreshFailureBackoff（5 分钟）重试，
// 会覆盖插件给出的 NextRefreshAfter：插件报的退避阶梯到不了调度器。
// 因此退避必须由插件自己把闸——
// 窗口内直接拒绝续期，不向上游发请求，
// 把「两次真正打上游之间的间隔」控制在阶梯值上。

// renewAttemptGate 判断此刻是否允许真正打上游。
//
// [参数] authID 凭据标识。
// [返回] bool：是否允许打上游；time.Duration：剩余退避时长，不在退避期为 0。
// 最近修改时间：2026-12-13 23:20:00；改动原因：新增续期退避闸门。
func renewAttemptGate(authID string) (bool, time.Duration) {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	defer renewBackoffMu.Unlock()
	strikes := renewBackoffFailures[key]
	if strikes <= 0 {
		return true, 0
	}
	last, ok := renewBackoffAttempts[key]
	if !ok || last.IsZero() {
		return true, 0
	}
	backoff := renewBackoffDuration(strikes)
	elapsed := time.Since(last)
	if elapsed >= backoff {
		return true, 0
	}
	return false, backoff - elapsed
}

// markRenewAttempt 记录一次真正打上游的时刻。
//
// 记录点在请求发出前：退避约束的是「两次打上游之间的间隔」，
// 不是「两次失败之间的间隔」。
//
// [参数] authID 凭据标识。
// [返回] 无。
// 最近修改时间：2026-12-13 23:20:00；改动原因：新增续期退避闸门。
func markRenewAttempt(authID string) {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	renewBackoffAttempts[key] = time.Now()
	renewBackoffMu.Unlock()
}

// nextRenewGateEnd 返回退避窗口结束的时刻。
//
// [参数] authID 凭据标识。
// [返回] time.Time：窗口结束时刻；不在退避期时为零值。
// 最近修改时间：2026-12-13 23:20:00；改动原因：新增续期退避闸门。
func nextRenewGateEnd(authID string) time.Time {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	defer renewBackoffMu.Unlock()
	strikes := renewBackoffFailures[key]
	if strikes <= 0 {
		return time.Time{}
	}
	last, ok := renewBackoffAttempts[key]
	if !ok || last.IsZero() {
		return time.Time{}
	}
	return last.Add(renewBackoffDuration(strikes))
}

// renewScheduleParams 是计算下次续期时刻所需的全部输入。
type renewScheduleParams struct {
	// Auth 是解析后的凭据。
	Auth *storedAuth
	// AuthID 是凭据标识，与宿主下发的 AuthID 同口径。
	AuthID string
	// ExpiresAt 是上游给出的到期时刻，零值表示未知。
	ExpiresAt time.Time
}

// nextRefreshAfterWithBackoff 计算带退避的下次续期时刻。
//
// 上游换票响应不含有效期字段，因此「贴齐上游实际到期时间」当前无法落地：
// 只有拿到真实到期时刻才按它减去安全余量推进，否则保留固定节奏。
// 连续续期失败时按失败次数拉长间隔，避免宿主高频空打上游。
//
// [参数] params 下次续期的全部输入。
// [返回] time.Time：下次续期的时刻。
// 最近修改时间：2026-12-13 23:50:00；改动原因：新增续期退避闸门。
func nextRefreshAfterWithBackoff(params renewScheduleParams) time.Time {
	sa := params.Auth
	authID := params.AuthID
	expiresAt := params.ExpiresAt
	now := time.Now()
	base := nextRefreshAfter(sa)
	if !expiresAt.IsZero() && sa != nil && strings.TrimSpace(sa.Auth.JWTToken) != "" {
		target := expiresAt.Add(-renewBackoffSafetyMargin)
		floor := now.Add(time.Duration(minRefreshIntervalSecs) * time.Second)
		if target.Before(floor) {
			target = floor
		}
		if target.After(expiresAt) {
			target = expiresAt
		}
		base = target
	}
	if gateEnd := nextRenewGateEnd(authID); gateEnd.After(base) {
		base = gateEnd
	}
	return base
}
