package plugin

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 本文件实现签到链路的共享限速器与上游错误分级。
//
// 为什么需要共享限速器（2026-12-13 生产取证）：
//
// 生产池有 50 个 MiniMax 授权账号。对全池并发调用签到领取接口时，
// 23 个账号返回 http 429；改为逐账号串行、间隔 4~5 秒后重测，
// 同一批账号只剩 4 个 429。结论是：429 是上游对「突发并发」的限流，
// 不是账号级失效。把批量领取塞进同一个后台任务会再次制造同样的突发。
//
// 因此签到请求必须串行且带最小间隔，而自动任务、手动签到入口、
// 面板额度兜底与凭据探活这几条链路都会打签到接口，必须共用同一个限速器：
// 各自实现一套节流等于没有节流。
//
// 另一个约束：上游签到接口本身不返回 Retry-After 时，退避只能自定；
// 但响应头里如果带了 Retry-After，必须优先采用上游给的等待时长。

const (
	// signinMinIntervalDefault 是两次签到请求之间的最小间隔默认值。
	//
	// 取 3 秒：生产实测 4~5 秒间隔下 429 极少（50 个账号只剩 4 个），
	// 3 秒是在「跑完 50 个账号」与「尽量不触发限流」之间的折中。
	signinMinIntervalDefault = 3 * time.Second

	// signinMaxRetries 是单次签到请求遇到 429 时的最大重试次数（不含首次）。
	//
	// 取 2：429 是突发限流，退避后通常能过；重试过多会把遍历拖长，
	// 且在限流未消退时只会继续叠加压力。
	signinMaxRetries = 2

	// signinRetryMaxDelay 是单次退避的等待上限。
	signinRetryMaxDelay = 60 * time.Second

	// signinRetryAfterCap 是采信上游 Retry-After 时的等待上限。
	//
	// 上游若给出极大值会拖垮整轮遍历，这里封顶到 60 秒。
	signinRetryAfterCap = 60 * time.Second
)

// signinRetryBaseDelay 是 429 退避的基础等待时长。
//
// 采用指数退避：第 1 次等 10 秒，第 2 次等 20 秒。
//
// 声明为变量而不是常量：单测要跑完整的 429 重试序列，
// 生产值 10 秒会让用例跑到分钟级；测试临时改写后立即恢复。
//
// 最近修改时间：2026-12-14 04:20:00；改动原因：改为变量，供单测缩短退避。
var signinRetryBaseDelay = 10 * time.Second

// signinLimiter 是签到链路的共享限速器。
//
// 全局单例：所有打签到接口的链路都经过它，串行化与最小间隔只在这里实现一次。
//
// 串行语义是「占用式」的：acquire 拿到的令牌必须由 release 归还，
// 在归还之前其它调用方拿不到令牌。若只在发请求前取锁、请求后立刻放锁，
// 一个耗时超过最小间隔的请求会与下一个请求重叠，仍会形成突发。
type signinLimiter struct {
	// mu 保护 next 与 gate。
	mu sync.Mutex
	// next 是下一个请求允许发生的最早时刻。
	next time.Time
	// gate 是串行闸门：同一时刻只允许一个请求在途。
	gate chan struct{}
}

// newSigninLimiter 构造一个带串行闸门的限速器。
//
// [参数] 无。
// [返回] 限速器实例。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，串行闸门。
func newSigninLimiter() *signinLimiter {
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	return &signinLimiter{gate: gate}
}

// signinMinInterval 是生效的最小间隔，测试可临时改写。
var signinMinInterval = signinMinIntervalDefault

// signinLimiterInstance 是进程内唯一的签到限速器。
var signinLimiterInstance = newSigninLimiter()

// signinLimiterFn 是限速器的注入点：测试可替换为不限速的实现。
//
// 签名与 acquire/release 配对：acquire 返回后必须调用 release 归还闸门。
var signinLimiterFn = signinLimiterInstance.acquire

// signinLimiterWaitFn 是「补齐最小间隔」的注入点，与 signinLimiterFn 配套。
//
// 语义：调用方必须已经持有闸门槽位，这里只等待，不取也不还闸门。
var signinLimiterWaitFn = signinLimiterInstance.waitReady

// signinLimiterBackoffFn 是「退避等待」的注入点，与 signinLimiterFn 配套。
//
// 语义：调用方必须已经持有闸门槽位，这里只等待，不取也不还闸门。
var signinLimiterBackoffFn = signinLimiterInstance.waitBackoff

// signinLimiterReleaseFn 是闸门归还的注入点，与 signinLimiterFn 成对使用。
var signinLimiterReleaseFn = signinLimiterInstance.release

// acquire 阻塞到允许发起下一次签到请求为止，并占用串行闸门。
//
// 调用方必须在请求结束后调用 release 归还闸门，否则整条签到链路会卡死。
//
// [参数] ctx：调用上下文，用于在等待期间响应取消。
// [返回] 上下文取消时的错误；正常取得闸门返回 nil。
// 最近修改时间：2026-12-14 05:50:00；改动原因：改为占用式串行，
// 避免耗时请求与下一个请求重叠而形成突发。
func (l *signinLimiter) acquire(ctx context.Context) error {
	// 1. 先取串行闸门：同一时刻只允许一个签到请求在途。
	select {
	case <-l.gate:
	case <-ctx.Done():
		return ctx.Err()
	}
	// 2. 再等最小间隔。
	if err := l.waitReady(ctx); err != nil {
		// 3. 等待被取消时必须把闸门还回去，否则后续调用方全部卡死。
		l.release()
		return err
	}
	return nil
}

// waitReady 等待到允许发起下一个签到请求的时刻，并把放行时刻推进一个最小间隔。
//
// 不取闸门也不还闸门：调用方必须已经持有闸门槽位。
//
// 为什么需要它：同一个逻辑请求内部的退避重试（429 重试、令牌续期后重试）
// 必须继续占用原闸门槽位——否则重试与其它账号的签到请求重叠，又会形成上游限流；
// 而直接再调 acquire 会因为闸门非重入而自死锁：第一次 acquire 已拿到闸门，
// 重试时再 acquire 会永久阻塞到 ctx 超时。
//
// 放行时刻按「实际发出时间」推进，保证相邻两次请求的间隔不小于最小间隔。
//
// [参数] ctx：调用上下文。
// [返回] 上下文取消时的错误；正常等待结束返回 nil。
// 最近修改时间：2026-12-14 03:30:00；改动原因：新增，重试路径在持有槽位期间复用槽位，
// 消除自死锁并保持串行语义。
func (l *signinLimiter) waitReady(ctx context.Context) error {
	// 1. 算出距离放行时刻还有多久。
	l.mu.Lock()
	earliest := l.next
	l.mu.Unlock()
	now := time.Now()
	if earliest.After(now) {
		if err := sleepContext(ctx, earliest.Sub(now)); err != nil {
			return err
		}
	}
	// 2. 按实际发出时间推进放行时刻。
	l.mu.Lock()
	l.next = time.Now().Add(signinMinInterval)
	l.mu.Unlock()
	return nil
}

// waitBackoff 在持有闸门槽位的前提下等待指定时长。
//
// 与 waitReady 的区别：waitReady 只补齐最小间隔，
// waitBackoff 额外叠加退避时长（上游 Retry-After 或指数退避）。
//
// [参数] ctx：调用上下文；d：退避时长。
// [返回] 上下文取消时的错误；正常等待结束返回 nil。
// 最近修改时间：2026-12-14 03:35:00；改动原因：新增，429 退避期间继续保持槽位。
func (l *signinLimiter) waitBackoff(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	return sleepContext(ctx, d)
}

// release 归还串行闸门。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增。
func (l *signinLimiter) release() {
	select {
	case l.gate <- struct{}{}:
	default:
	}
}

// signinErrorKind 是签到请求失败的原因分类。
type signinErrorKind int

const (
	// signinErrorUnknown 表示无法归类的失败。
	signinErrorUnknown signinErrorKind = 0
	// signinErrorRejected 表示上游明确拒绝凭据（401/403）：需要重新授权。
	signinErrorRejected signinErrorKind = 1
	// signinErrorRateLimited 表示上游限流（429）：凭据本身可能仍然有效。
	signinErrorRateLimited signinErrorKind = 2
	// signinErrorUpstream 表示上游其它错误（5xx 等）：暂不可判。
	signinErrorUpstream signinErrorKind = 3
)

// signinError 是带分类的签到错误。
type signinError struct {
	// Kind 是失败原因分类。
	Kind signinErrorKind
	// Status 是上游 HTTP 状态码，0 表示没有响应。
	Status int
	// Detail 是上游响应体的截断摘要，便于人工判别限流原因。
	Detail string
	// RetryAfter 是上游给出的建议等待时长。
	RetryAfter time.Duration
	// Err 是原始错误。
	Err error
}

// Error 实现 error 接口。
// [返回] 可读的错误文本。
func (e *signinError) Error() string {
	parts := []string{}
	switch e.Kind {
	case signinErrorRejected:
		parts = append(parts, "上游拒绝凭据")
	case signinErrorRateLimited:
		parts = append(parts, "上游限流")
	case signinErrorUpstream:
		parts = append(parts, "上游异常")
	default:
		parts = append(parts, "签到失败")
	}
	if e.Status > 0 {
		parts = append(parts, "http "+strconv.Itoa(e.Status))
	}
	if e.Detail != "" {
		parts = append(parts, e.Detail)
	}
	if e.Err != nil {
		parts = append(parts, e.Err.Error())
	}
	return strings.Join(parts, "：")
}

// Unwrap 暴露原始错误，支持 errors.Is。
// [返回] 原始错误。
func (e *signinError) Unwrap() error {
	return e.Err
}

// newSigninError 按状态码构造分类错误。
//
// 429 单独成类：它只说明「此刻被限流」，不说明账号凭据失效。
// 恢复判据据此把 429 当作「未知」而不是「失效」，避免恢复闸门被永久锁死。
// [参数] status：上游状态码；body：响应体；retryAfter：上游建议等待时长。
// [返回] 分类后的错误。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，按状态码分级。
func newSigninError(status int, body []byte, retryAfter time.Duration) *signinError {
	err := &signinError{Status: status, RetryAfter: retryAfter}
	switch {
	case status == 429:
		err.Kind = signinErrorRateLimited
	case isOAuthRejected(status):
		err.Kind = signinErrorRejected
	case status >= 500:
		err.Kind = signinErrorUpstream
	default:
		err.Kind = signinErrorUnknown
	}
	err.Detail = summarizeResponseBody(body)
	return err
}

// summarizeResponseBody 截取上游响应体摘要。
//
// 只保留前 200 字节并压平空白：上游响应体可能包含账号标识，
// 但不含凭据；控制长度是为了让错误信息可读且不刷屏。
// [参数] body：上游响应体。
// [返回] 摘要文本；空体返回空串。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，保留错误上下文。
func summarizeResponseBody(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	const limit = 200
	if len(trimmed) > limit {
		return trimmed[:limit] + "…"
	}
	return trimmed
}

// parseRetryAfter 解析上游 Retry-After 响应头。
//
// 支持两种形态：秒数与 HTTP 日期。日期按 UTC 解析。
// [参数] value：响应头原文。
// [返回] 建议等待时长；无法解析时返回 0。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增。
func parseRetryAfter(value string) time.Duration {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(trimmed); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := time.Parse(time.RFC1123, trimmed); err == nil {
		if wait := time.Until(when); wait > 0 {
			return wait
		}
		return 0
	}
	return 0
}

// sleepContext 等待指定时长，期间响应上下文取消。
//
// [参数] ctx：调用上下文；d：等待时长。
// [返回] 上下文取消时的错误；正常等待结束返回 nil。
// 最近修改时间：2026-12-14 04:20:00；改动原因：新增，退避等待可被取消。
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// signinRetryDelay 计算某次重试应等待的时长。
//
// 优先采信上游 Retry-After；没有时按指数退避。
// [参数] attempt：本次重试的序号，从 1 开始；retryAfter：上游建议等待时长。
// [返回] 实际等待时长。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增。
func signinRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	// 1. 上游给了建议等待时长就采用，但封顶避免拖垮整轮遍历。
	if retryAfter > 0 {
		if retryAfter > signinRetryMaxDelay {
			return signinRetryMaxDelay
		}
		return retryAfter
	}
	// 2. 没有建议时长时按指数退避：10 秒、20 秒、40 秒…
	delay := signinRetryBaseDelay
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= signinRetryMaxDelay {
			return signinRetryMaxDelay
		}
	}
	return delay
}
