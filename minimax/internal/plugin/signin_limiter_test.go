package plugin

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestMain 在整个插件测试包内关闭签到限速。
//
// 为什么必须关：限速器是生产行为的一部分（串行 + 最小间隔），
// 但测试里会连续调用签到接口很多次，按生产间隔会让套件跑到分钟级。
// 这里把间隔压到 0，其余语义（串行、退避、错误分级）仍由用例逐条锁定。
//
// [参数] m：测试主函数。
// [返回] 退出码。
func TestMain(m *testing.M) {
	// 关掉最小间隔与退避基数：生产值是 3 秒与 10 秒，
	// 用例持续调用签到接口会把套件拉到分钟级。
	signinMinInterval = 0
	signinRetryBaseDelay = 0
	os.Exit(m.Run())
}

// TestSigninLimiterSerializesRequests 校验限速器把请求串行化并保持最小间隔。
//
// 判据：两次等待之间至少间隔一个最小间隔时长，且总耗时体现串行。
// 无外部副作用。
func TestSigninLimiterSerializesRequests(t *testing.T) {
	original := signinMinInterval
	signinMinInterval = 40 * time.Millisecond
	t.Cleanup(func() { signinMinInterval = original })

	limiter := newSigninLimiter()
	ctx := context.Background()

	// 1. 第一次放行不应等待。
	start := time.Now()
	if err := limiter.acquire(ctx); err != nil {
		t.Fatalf("first acquire returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Millisecond {
		t.Fatalf("first acquire blocked %v, want immediate pass", elapsed)
	}
	limiter.release()

	// 2. 第二次必须等满最小间隔。
	start = time.Now()
	if err := limiter.acquire(ctx); err != nil {
		t.Fatalf("second acquire returned error: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 30*time.Millisecond {
		t.Fatalf("second acquire blocked %v, want at least the minimum interval", elapsed)
	}
	limiter.release()
}

// TestSigninLimiterRespectsContextCancel 校验等待期间可被上下文取消打断。
//
// 判据：已取消的上下文不会等到间隔耗尽。
// 无外部副作用。
func TestSigninLimiterRespectsContextCancel(t *testing.T) {
	original := signinMinInterval
	signinMinInterval = 5 * time.Second
	t.Cleanup(func() { signinMinInterval = original })

	limiter := newSigninLimiter()
	if err := limiter.acquire(context.Background()); err != nil {
		t.Fatalf("prime acquire returned error: %v", err)
	}
	limiter.release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := limiter.acquire(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("acquire error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancelled acquire blocked %v, want prompt return", elapsed)
	}
}

// TestNewSigninErrorClassifiesStatus 校验上游状态码到错误分类的映射。
//
// 判据：429 单独成「限流」类，401/403 成「拒绝」类，5xx 成「上游异常」类。
// 这是恢复判据能够区分「账号失效」与「暂不可判」的前提。
// 无外部副作用。
func TestNewSigninErrorClassifiesStatus(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   signinErrorKind
	}{
		{name: "rate limited", status: http.StatusTooManyRequests, want: signinErrorRateLimited},
		{name: "unauthorized", status: http.StatusUnauthorized, want: signinErrorRejected},
		{name: "forbidden", status: http.StatusForbidden, want: signinErrorRejected},
		{name: "server error", status: http.StatusBadGateway, want: signinErrorUpstream},
		{name: "other", status: http.StatusNotFound, want: signinErrorUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := newSigninError(tc.status, []byte("body text"), 0)
			if err.Kind != tc.want {
				t.Fatalf("status %d classified as %v, want %v", tc.status, err.Kind, tc.want)
			}
		})
	}
}

// TestSigninErrorKeepsBodyAndRetryAfter 校验错误保留响应体摘要与上游建议等待时长。
//
// 判据：响应体不丢失（此前只回一句「http 429」，无法区分限流原因）。
// 无外部副作用。
func TestSigninErrorKeepsBodyAndRetryAfter(t *testing.T) {
	err := newSigninError(http.StatusTooManyRequests, []byte("{\"code\":1008,\"msg\":\"too many requests\"}"), 7*time.Second)
	if err.Detail == "" {
		t.Fatalf("error detail dropped the upstream body")
	}
	if err.RetryAfter != 7*time.Second {
		t.Fatalf("retry after = %v, want 7s", err.RetryAfter)
	}
}

// TestParseRetryAfter 校验 Retry-After 解析支持秒数与 HTTP 日期两种形态。
//
// 判据：秒数按秒解析；日期按剩余时间解析；非法值返回 0。
// 无外部副作用。
func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter("12"); got != 12*time.Second {
		t.Fatalf("seconds parsed as %v, want 12s", got)
	}
	if got := parseRetryAfter("  "); got != 0 {
		t.Fatalf("blank parsed as %v, want 0", got)
	}
	if got := parseRetryAfter("not-a-duration"); got != 0 {
		t.Fatalf("invalid parsed as %v, want 0", got)
	}
	future := time.Now().UTC().Add(30 * time.Second).Format(http.TimeFormat)
	got := parseRetryAfter(future)
	if got <= 0 || got > 30*time.Second {
		t.Fatalf("http date parsed as %v, want a positive delay under 30s", got)
	}
}

// TestSigninRetryDelay 校验退避时长计算。
//
// 判据：优先采信上游建议等待；没有时按指数退避并封顶。
// 无外部副作用。
func TestSigninRetryDelay(t *testing.T) {
	// TestMain 为了全局提速把退避基数清零，这里临时恢复非零值才能测出指数增长。
	original := signinRetryBaseDelay
	signinRetryBaseDelay = 10 * time.Second
	t.Cleanup(func() { signinRetryBaseDelay = original })
	if got := signinRetryDelay(1, 5*time.Second); got != 5*time.Second {
		t.Fatalf("upstream delay ignored, got %v", got)
	}
	if got := signinRetryDelay(1, 10*time.Minute); got != signinRetryMaxDelay {
		t.Fatalf("oversized upstream delay not capped, got %v", got)
	}
	first := signinRetryDelay(1, 0)
	second := signinRetryDelay(2, 0)
	if second <= first {
		t.Fatalf("backoff not growing: first=%v second=%v", first, second)
	}
}

// TestSigninLimiterSerializesConcurrentRequests 校验并发请求被闸门串行化。
//
// 判据：两个并发 acquire 中，第二个必须等第一个 release 之后才返回。
// 这是修复「耗时请求与下一个请求重叠形成突发」的核心断言。
// 无外部副作用。
func TestSigninLimiterSerializesConcurrentRequests(t *testing.T) {
	original := signinMinInterval
	signinMinInterval = 0
	t.Cleanup(func() { signinMinInterval = original })

	limiter := newSigninLimiter()
	ctx := context.Background()
	// 1. 第一个请求先占用闸门。
	if err := limiter.acquire(ctx); err != nil {
		t.Fatalf("first acquire returned error: %v", err)
	}
	acquired := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = limiter.acquire(ctx)
		close(acquired)
		limiter.release()
	}()

	// 2. 第一个请求还占着闸门时，第二个 acquire 不能返回。
	select {
	case <-acquired:
		t.Fatal("second request passed the gate while the first was still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	// 3. 释放第一个请求后，第二个才能拿到闸门并返回。
	limiter.release()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second request did not acquire after the first was released")
	}
	<-done
}

// TestNextDailySigninTimeUsesUpstreamTimezone 校验零点对齐用的是上游 UTC+8。
//
// 判据：UTC 时区的 16:30（= UTC+8 的次日 00:30）应落在 UTC+8 的次日 00:05 之后，
// 即下一次触发是再下一个 UTC+8 的零点。若按本机时区计算会提前 8 小时触发。
// 无外部副作用。
func TestNextDailySigninTimeUsesUpstreamTimezone(t *testing.T) {
	// 1. UTC 的 2026-12-14 16:30 = UTC+8 的 2026-12-15 00:30。
	now := time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC)
	got := nextDailySigninTime(now)
	want := time.Date(2026, 12, 16, 0, 5, 0, 0, oauthSigninLocation)
	if !got.Equal(want) {
		t.Fatalf("next signin time = %v, want %v", got, want)
	}
}

// TestShouldCatchUpSignin 校验启动补签的判定。
//
// 判据：上游日历日零点之后需要补签；零点之前不需要。
// 无外部副作用。
func TestShouldCatchUpSignin(t *testing.T) {
	// 1. UTC 的 12-14 16:30 = UTC+8 的 12-15 00:30，已过当天 00:05 触发点，需要补签。
	if !shouldCatchUpSignin(time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC)) {
		t.Fatal("catch-up required after the upstream daily trigger has passed")
	}
	// 2. UTC 的 12-14 16:02 = UTC+8 的 12-15 00:02，还没到 00:05 触发点，
	//    每日 ticker 稍后会正常触发，无需补签。
	if shouldCatchUpSignin(time.Date(2026, 12, 14, 16, 2, 0, 0, time.UTC)) {
		t.Fatal("catch-up must not run before the upstream daily trigger")
	}
}
