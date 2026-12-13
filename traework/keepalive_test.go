package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// TestNeedsKeepalive covers the refresh decision under the "8h active +
// 24h lead" rule: refresh when the access token expires within the lead
// window, when it already expired, when it was never refreshed (no baseline),
// or when the last successful refresh is older than the active interval.
// Skip only when the token is healthy AND was refreshed recently.
func TestNeedsKeepalive(t *testing.T) {
	now := time.Now()
	future := now.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	soon := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	recent := now.Add(-time.Hour).Format(time.RFC3339)
	stale := now.Add(-9 * time.Hour).Format(time.RFC3339)

	cases := []struct {
		name string
		sa   *traeAuth
		want bool
	}{
		{"healthy but never refreshed → refresh (baseline)", &traeAuth{ExpiredAt: future}, true},
		{"healthy and refreshed 1h ago → no refresh", &traeAuth{ExpiredAt: future, RefreshedAt: recent}, false},
		{"healthy and refreshed 9h ago → refresh (active interval)", &traeAuth{ExpiredAt: future, RefreshedAt: stale}, true},
		{"within 24h → refresh", &traeAuth{ExpiredAt: soon, RefreshedAt: recent}, true},
		{"already expired → refresh", &traeAuth{ExpiredAt: past, RefreshedAt: recent}, true},
		{"empty expiry → refresh (conservative)", &traeAuth{}, true},
		{"malformed expiry → refresh", &traeAuth{ExpiredAt: "not-a-date"}, true},
		{"nil auth → no refresh", nil, false},
	}
	for _, c := range cases {
		if got := needsKeepalive(c.sa); got != c.want {
			t.Errorf("%s: needsKeepalive = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestNeedsKeepaliveActiveIntervalBoundary locks the active-interval edge:
// the threshold is "promised interval minus check granularity" (8h − 1h = 7h),
// so exactly 7h since the last successful refresh must already be due, and
// just below it must not be.
func TestNeedsKeepaliveActiveIntervalBoundary(t *testing.T) {
	exp := time.Now().Add(7 * 24 * time.Hour).Format(time.RFC3339)
	edge := &traeAuth{ExpiredAt: exp, RefreshedAt: time.Now().Add(-7 * time.Hour).Format(time.RFC3339)}
	if !needsKeepalive(edge) {
		t.Fatal("7h since last refresh must be due for refresh")
	}
	just := &traeAuth{ExpiredAt: exp, RefreshedAt: time.Now().Add(-7*time.Hour + 30*time.Minute).Format(time.RFC3339)}
	if needsKeepalive(just) {
		t.Fatal("6.5h since last refresh must not be due for refresh")
	}
}

// TestKeepaliveActiveInterval verifies the configurable active interval:
// default 8h, overridden by config, invalid values fall back to the default.
func TestKeepaliveActiveInterval(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	if got := keepaliveActiveInterval(); got != defaultKeepaliveActiveInterval {
		t.Fatalf("default interval = %v, want %v", got, defaultKeepaliveActiveInterval)
	}
	setKeepaliveIntervalHours(4)
	if got := keepaliveActiveInterval(); got != 4*time.Hour {
		t.Fatalf("configured interval = %v, want 4h", got)
	}
	setKeepaliveIntervalHours(-1)
	if got := keepaliveActiveInterval(); got != defaultKeepaliveActiveInterval {
		t.Fatalf("negative config must fall back to default, got %v", got)
	}
}

// TestKeepaliveSlotOf locks the slot identity used by the scheduler: the same
// hour is one slot (so a 60-minute window runs once), the next hour is a new
// slot (so the hourly check points all run instead of one round per day).
func TestKeepaliveSlotOf(t *testing.T) {
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)
	if keepaliveSlotOf(base) != keepaliveSlotOf(base.Add(30*time.Minute)) {
		t.Fatal("same hour must map to the same slot")
	}
	if keepaliveSlotOf(base) == keepaliveSlotOf(base.Add(time.Hour)) {
		t.Fatal("next hour must map to a new slot")
	}
}

// TestKeepaliveDueInSlot locks the scheduler trigger: the first tick of a
// check point runs, later ticks inside the same check point do not, and the
// next hourly check point runs again. It is the guard against the old "one
// round per day" behavior (slots collapsed by date) and against re-running
// every minute.
func TestKeepaliveDueInSlot(t *testing.T) {
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)
	slot, run := keepaliveDueInSlot(base, keepaliveSlot{})
	if !run {
		t.Fatal("first tick of the 00:00 check point must run")
	}
	if _, run := keepaliveDueInSlot(base.Add(30*time.Minute), slot); run {
		t.Fatal("same check point must not run twice")
	}
	next, run := keepaliveDueInSlot(base.Add(time.Hour), slot)
	if !run {
		t.Fatal("next hourly check point must run again")
	}
	if next == slot {
		t.Fatal("next slot must differ from the previous one")
	}
	// 同一个检查点内再 tick 不应重复跑（否则每分钟都会刷一轮）。
	if _, run := keepaliveDueInSlot(base.Add(time.Hour+30*time.Minute), next); run {
		t.Fatal("same check point must not run twice")
	}
	// 下一个检查点（2h 后）应再次触发。
	if _, run := keepaliveDueInSlot(base.Add(2*time.Hour), next); !run {
		t.Fatal("next hourly check point must run again")
	}
}

// TestKeepaliveCheckDue verifies every hour is a check point (the check
// granularity is 1h, not 4h). The 4h grid is what made the real refresh gap
// reach 12h: the threshold alone cannot bound the gap, the sampling interval
// has to be finer than the promised interval.
func TestKeepaliveCheckDue(t *testing.T) {
	for h := 0; h < 24; h++ {
		at := time.Date(2026, 12, 14, h, 30, 0, 0, time.Local)
		if !keepaliveCheckDue(at) {
			t.Fatalf("hour %d must be a check point", h)
		}
	}
	if len(keepaliveCheckHours()) != 24 {
		t.Fatalf("check points = %d, want 24", len(keepaliveCheckHours()))
	}
}

// TestKeepaliveActiveIntervalClamped locks the 8h red line: the promised
// interval never exceeds 8h no matter what the config asks for, and the
// requested value stays visible for operators.
func TestKeepaliveActiveIntervalClamped(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	setKeepaliveIntervalHours(24)
	if got := keepaliveActiveInterval(); got != maxKeepaliveActiveInterval {
		t.Fatalf("interval = %v, want clamped to %v", got, maxKeepaliveActiveInterval)
	}
	if got := keepaliveRequestedInterval(); got != 24*time.Hour {
		t.Fatalf("requested interval = %v, want 24h", got)
	}
	setKeepaliveIntervalHours(4)
	if got := keepaliveActiveInterval(); got != 4*time.Hour {
		t.Fatalf("interval = %v, want 4h", got)
	}
	if got := keepaliveRefreshThreshold(); got != 3*time.Hour {
		t.Fatalf("threshold = %v, want 3h (interval minus 1h check granularity)", got)
	}
}

// keepaliveCheckPoints 返回 from 之后落在实现判定网格上的判定点时刻，
// 并叠加最坏 tick 延迟（loop 每分钟 tick，整点后第一分钟即命中；这里按整点后
// 59 分钟保守建模）。
//
// 必须按「实现真实网格」建模而不是逐分钟探测：逐分钟探测等于假设判定点是每
// 分钟一次，会让「判定粒度退化」这类回归测不出来。
func keepaliveCheckPoints(from time.Time, count int) []time.Time {
	hours := keepaliveCheckHours()
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, from.Location())
	var pts []time.Time
	for d := 0; d < 3 && len(pts) < count; d++ {
		for _, h := range hours {
			t := day.Add(time.Duration(d*24+h) * time.Hour).Add(59 * time.Minute)
			if t.After(from) {
				pts = append(pts, t)
			}
			if len(pts) >= count {
				break
			}
		}
	}
	return pts
}

// TestKeepaliveActualGapBounded is the core invariant of this change: the
// REAL refresh gap must never exceed the promised 8h, whatever the offset of
// the check point and the refresh inside the window.
//
// The previous implementation used a 4h check grid with an 8h threshold, so
// the gap landed in (8h, 12h] — production measured 11.4h. This test drives
// the real check-point grid and asserts the gap stays within 8h.
func TestKeepaliveActualGapBounded(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	exp := time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339)
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)

	// 上一次成功续期落在整点后 0~59 分钟的任意位置。
	for refreshMin := 0; refreshMin < 60; refreshMin++ {
		lastRefresh := base.Add(time.Duration(refreshMin) * time.Minute)
		sa := &traeAuth{ExpiredAt: exp, RefreshedAt: lastRefresh.Format(time.RFC3339)}

		var next time.Time
		for _, p := range keepaliveCheckPoints(lastRefresh, 48) {
			if needsKeepaliveAt(sa, p) {
				next = p
				break
			}
		}
		if next.IsZero() {
			t.Fatalf("offset %dm: no refresh scheduled within 48h", refreshMin)
		}
		gap := next.Sub(lastRefresh)
		if gap > keepaliveActiveInterval() {
			t.Fatalf("offset %dm: refresh gap = %v, must not exceed %v",
				refreshMin, gap, keepaliveActiveInterval())
		}
	}
}

// TestKeepaliveGapBoundedWhenCheckPointMissed covers the case where a check
// point is missed (the loop stalls, the plugin is hot-reloaded mid-window, or
// one pass is slow). The gap must still stay within the promised interval,
// because the threshold carries one full check granularity of slack.
//
// This is the assumption behind the strict ≤8h bound: a missed check point
// costs one granularity, not the whole interval.
func TestKeepaliveGapBoundedWhenCheckPointMissed(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	exp := time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339)
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)

	for refreshMin := 0; refreshMin < 60; refreshMin++ {
		lastRefresh := base.Add(time.Duration(refreshMin) * time.Minute)
		sa := &traeAuth{ExpiredAt: exp, RefreshedAt: lastRefresh.Format(time.RFC3339)}

		// 跳过连续 1 个检查点（模拟一次漏跑），再找第一个判定为「需续期」的时刻。
		pts := keepaliveCheckPoints(lastRefresh, 48)
		var next time.Time
		for i, p := range pts {
			if i == 1 {
				continue // 漏掉第二个检查点
			}
			if needsKeepaliveAt(sa, p) {
				next = p
				break
			}
		}
		if next.IsZero() {
			t.Fatalf("offset %dm: no refresh scheduled within 48h", refreshMin)
		}
		gap := next.Sub(lastRefresh)
		if gap > keepaliveActiveInterval() {
			t.Fatalf("offset %dm: refresh gap with one missed check point = %v, must not exceed %v",
				refreshMin, gap, keepaliveActiveInterval())
		}
	}
}

// TestKeepaliveCheckGridMatchesGranularity keeps the declared check
// granularity and the actual grid in sync: the grid is built from
// keepaliveCheckHours, and the threshold math assumes the grid spacing is
// keepaliveCheckInterval. If someone coarsens one without the other, the
// real gap can exceed the promised interval again.
func TestKeepaliveCheckGridMatchesGranularity(t *testing.T) {
	hours := keepaliveCheckHours()
	if len(hours) != 24 {
		t.Fatalf("check points = %d, want 24 hourly points", len(hours))
	}
	for h, got := range hours {
		if got != h {
			t.Fatalf("check point %d = %d, want %d (must cover every hour)", h, got, h)
		}
	}
	// 网格间距（1h）必须等于声明的判定粒度。
	gridSpacing := 24 * time.Hour / time.Duration(len(hours))
	if gridSpacing != keepaliveCheckInterval {
		t.Fatalf("grid spacing = %v, declared granularity = %v", gridSpacing, keepaliveCheckInterval)
	}
	// 承诺间隔必须容得下「阈值 + 网格间距」，否则实际间隔会突破承诺。
	if keepaliveRefreshThreshold()+gridSpacing > keepaliveActiveInterval() {
		t.Fatalf("threshold %v + grid spacing %v exceeds promised interval %v",
			keepaliveRefreshThreshold(), gridSpacing, keepaliveActiveInterval())
	}
}

// TestRunTokenKeepaliveForceBypassesDueCheck locks the manual-refresh
// semantics: a scheduled pass skips an account that is not due, while the
// manual "保号刷新" (force=true) refreshes it anyway.
//
// The previous implementation shared one code path, so clicking the manual
// refresh button returned "not due for refresh yet" for every account — the
// button silently did nothing.
func TestRunTokenKeepaliveForceBypassesDueCheck(t *testing.T) {
	origList, origGet := hostAuthListFn, hostAuthGetFn
	origRefresh := refreshOneAuthFn
	t.Cleanup(func() {
		hostAuthListFn, hostAuthGetFn = origList, origGet
		refreshOneAuthFn = origRefresh
	})

	// 一个刚续期过、远未到期的健康账号。
	sa := &traeAuth{
		Nickname:    "healthy",
		ExpiredAt:   time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339),
		RefreshedAt: time.Now().Format(time.RFC3339),
	}
	hostAuthListFn = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{{AuthIndex: "idx-a", ID: "id-a"}}, nil
	}
	hostAuthGetFn = func(string) (*traeAuth, error) { return sa, nil }

	var refreshed int
	refreshOneAuthFn = func(authIndex, authID string) (string, error) {
		refreshed++
		return "refreshed", nil
	}

	// 定时轮：未到期 → 跳过，不发生刷新。
	sum := runTokenKeepalive(false)
	if refreshed != 0 {
		t.Fatalf("scheduled pass refreshed %d accounts, want 0", refreshed)
	}
	if len(sum.Results) != 1 || sum.Results[0].Status != "skipped" {
		t.Fatalf("scheduled pass result = %+v, want one skipped row", sum.Results)
	}

	// 手动全量刷新：强制刷新，不看到期判定。
	sum = runTokenKeepalive(true)
	if refreshed != 1 {
		t.Fatalf("manual pass refreshed %d accounts, want 1", refreshed)
	}
	if len(sum.Results) != 1 || sum.Results[0].Status != "refreshed" {
		t.Fatalf("manual pass result = %+v, want one refreshed row", sum.Results)
	}
}

// TestResetRetryBudgetsIfNewDay verifies the per-account retry budget is reset
// once per calendar day, not once per scheduler round: the daily cap must stay
// 50 attempts even though the scheduler now runs every 4 hours.
func TestResetRetryBudgetsIfNewDay(t *testing.T) {
	defer resetRetryBudgets()
	day := time.Date(2026, 12, 14, 3, 0, 0, 0, time.Local)
	resetRetryBudgetsIfNewDay(day) // first round of the day establishes the baseline
	refreshRetryMu.Lock()
	refreshRetry["a"] = &refreshRetryEntry{attempts: 3, retryable: true}
	refreshRetryMu.Unlock()
	resetRetryBudgetsIfNewDay(day.Add(time.Hour))
	refreshRetryMu.Lock()
	kept := refreshRetry["a"] != nil
	refreshRetryMu.Unlock()
	if !kept {
		t.Fatal("same day must keep the retry budget")
	}
	resetRetryBudgetsIfNewDay(day.Add(24 * time.Hour))
	refreshRetryMu.Lock()
	dropped := refreshRetry["a"] == nil
	refreshRetryMu.Unlock()
	if !dropped {
		t.Fatal("new day must reset the retry budget")
	}
}

// TestIsRefreshRateLimited verifies 429 is classified as rate limiting (retry
// later) instead of a dead refresh token (needs re-login).
func TestIsRefreshRateLimited(t *testing.T) {
	if !isRefreshRateLimited("ExchangeToken: HTTP 429 too many requests") {
		t.Fatal("HTTP 429 must be rate-limited")
	}
	if isRefreshRateLimited("ExchangeToken: HTTP 401 unauthorized") {
		t.Fatal("HTTP 401 must not be rate-limited")
	}
}

// TestFoldKeepaliveIntoDoc verifies the runtime token fold: token / refreshToken
// / expiredAt / refreshExpiredAt are updated at the top level while every other
// key (disabled, preserve, counters, credential blob) is preserved.
func TestFoldKeepaliveIntoDoc(t *testing.T) {
	base := []byte(`{"type":"traework-provider","disabled":false,"preserve":true,"success_count":3,"credential":"blob","token":"old-token","refreshToken":"old-refresh"}`)
	sa := &traeAuth{
		Token:            "new-token",
		RefreshToken:     "new-refresh",
		ExpiredAt:        "2030-01-01T00:00:00Z",
		RefreshExpiredAt: "2031-01-01T00:00:00Z",
		RefreshedAt:      "2026-12-14T00:00:00Z",
	}
	out := foldKeepaliveIntoDoc(base, sa)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("result not JSON: %v", err)
	}
	if m["token"] != "new-token" {
		t.Fatalf("token = %v, want new-token", m["token"])
	}
	if m["refreshToken"] != "new-refresh" {
		t.Fatalf("refreshToken = %v, want new-refresh", m["refreshToken"])
	}
	if m["expiredAt"] != "2030-01-01T00:00:00Z" {
		t.Fatalf("expiredAt = %v", m["expiredAt"])
	}
	if m["refreshExpiredAt"] != "2031-01-01T00:00:00Z" {
		t.Fatalf("refreshExpiredAt = %v", m["refreshExpiredAt"])
	}
	if m["refreshedAt"] != "2026-12-14T00:00:00Z" {
		t.Fatalf("refreshedAt = %v", m["refreshedAt"])
	}
	// Preserved keys.
	if m["disabled"] != false || m["preserve"] != true || m["success_count"] != float64(3) || m["credential"] != "blob" {
		t.Fatalf("preserved keys lost: %v", m)
	}
}

// TestKeepaliveCheckWindow verifies every hour is a check point, including
// the minutes inside each hour — the hourly grid is what bounds the real
// refresh gap to the promised interval.
func TestKeepaliveCheckWindow(t *testing.T) {
	loc := time.Local
	at := func(h, m int) time.Time { return time.Date(2026, 8, 30, h, m, 0, 0, loc) }
	for h := 0; h < 24; h++ {
		if !keepaliveCheckDue(at(h, 0)) {
			t.Fatalf("%02d:00 must be a check point", h)
		}
		if !keepaliveCheckDue(at(h, 59)) {
			t.Fatalf("%02d:59 must be a check point", h)
		}
	}
}

// TestTokenExpiry verifies the RFC3339 parser.
func TestTokenExpiry(t *testing.T) {
	if _, ok := tokenExpiry(""); ok {
		t.Fatal("empty expiry should be not-ok")
	}
	if _, ok := tokenExpiry("garbage"); ok {
		t.Fatal("malformed expiry should be not-ok")
	}
	tt, ok := tokenExpiry("2030-01-01T00:00:00Z")
	if !ok || tt.Year() != 2030 {
		t.Fatalf("valid expiry = %v ok=%v", tt, ok)
	}
}

// TestIsRefreshDeadError classifies refresh failures: only business-level
// 401/403 on the correct auth host are dead-token. 404 is a gateway page for
// a route that does not exist on that host (the 2026-09-05 mass-disable
// incident), 400 is parameter validation, 5xx/transport are transient.
// Exception: the 400 body "refresh token is not matched to the client" IS a
// definitive business rejection (observed 2026-09-08 on production — three
// accounts retrying 50×/day against a permanently rejected token).
func TestIsRefreshDeadError(t *testing.T) {
	if !isRefreshDeadError("ExchangeToken: HTTP 401 unauthorized") {
		t.Fatal("401 must be dead-token")
	}
	if !isRefreshDeadError("ExchangeToken: HTTP 403 forbidden") {
		t.Fatal("403 must be dead-token")
	}
	if isRefreshDeadError("ExchangeToken: HTTP 404 <html>TLB 404 Not Found</html>") {
		t.Fatal("404 (missing route / gateway page) must NOT be dead-token — it killed healthy accounts on 2026-09-05")
	}
	if isRefreshDeadError("ExchangeToken: HTTP 400 {\"code\":10101,\"message\":\"无效参数\"}") {
		t.Fatal("400 (parameter validation) must NOT be dead-token")
	}
	if !isRefreshDeadError(`ExchangeToken: HTTP 400 {"ResponseMetadata":{"Error":{"Code":"10101","Data":{"__Message.error":"refresh token is not matched to the client"}}}}`) {
		t.Fatal("400 with 'refresh token is not matched to the client' must be dead-token (definitive business rejection)")
	}
	if isRefreshDeadError("ExchangeToken: HTTP 500 internal") {
		t.Fatal("500 must NOT be dead-token")
	}
	if isRefreshDeadError("dial tcp: connection refused") {
		t.Fatal("transport error must NOT be dead-token")
	}
}

// TestKeepaliveExchangeHostFixed pins the ExchangeToken auth host to
// defaultAPIHost (api.trae.cn) regardless of the account's stored sa.Host —
// reusing the chat/account host caused the 2026-09-05 mass-disable incident
// (TLB 404 on trae-api-cn.mchost.guru was misread as a dead refresh token).
func TestKeepaliveExchangeHostFixed(t *testing.T) {
	orig := hostHTTPDoFn
	var capturedURL string
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		capturedURL = req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
		return nil, fmt.Errorf("stub: no network in tests")
	}
	t.Cleanup(func() { hostHTTPDoFn = orig })

	sa := &traeAuth{
		Host:         "https://some-chat-host.example.com",
		RefreshToken: "tok",
		UserID:       "u1",
	}
	if _, err := keepaliveExchange(sa); err == nil {
		t.Fatal("expected stub error from keepaliveExchange")
	}
	want := defaultAPIHost + "/cloudide/api/v3/trae/oauth/ExchangeToken"
	if capturedURL != want {
		t.Fatalf("ExchangeToken host must be fixed to %s, got %s", want, capturedURL)
	}
}

// retryTargetsLen mirrors retryFailedRefreshes' target filter: how many
// accounts would the 10-minute retry tick pick up right now.
func retryTargetsLen() int {
	refreshRetryMu.Lock()
	defer refreshRetryMu.Unlock()
	n := 0
	for _, e := range refreshRetry {
		if e.retryable && !e.maxed && !e.inFlight && e.attempts < refreshRetryMax {
			n++
		}
	}
	return n
}

// TestRefreshRetryBudget verifies the per-account 50-attempt daily budget:
// failures consume it, exhaustion removes the account from the retry
// scheduler, and a successful refresh resets everything.
func TestRefreshRetryBudget(t *testing.T) {
	orig := refreshOneAuthFn
	calls := 0
	refreshOneAuthFn = func(authIndex, authID string) (string, error) {
		calls++
		return "failed", fmt.Errorf("ExchangeToken: HTTP 400 bad param")
	}
	t.Cleanup(func() { refreshOneAuthFn = orig })
	resetRetryBudgets()
	t.Cleanup(resetRetryBudgets)

	for i := 0; i < refreshRetryMax; i++ {
		if st, _ := refreshAuthGuarded("idx-a", "id-a"); st != "failed" {
			t.Fatalf("attempt %d: want failed, got %s", i+1, st)
		}
	}
	if calls != refreshRetryMax {
		t.Fatalf("expected exactly %d underlying refresh calls, got %d", refreshRetryMax, calls)
	}
	if n := retryTargetsLen(); n != 0 {
		t.Fatalf("exhausted account must not be retried, targets=%d", n)
	}

	// A successful refresh resets the budget (retryable cleared).
	refreshOneAuthFn = func(authIndex, authID string) (string, error) {
		return "refreshed", nil
	}
	if st, _ := refreshAuthGuarded("idx-a", "id-a"); st != "refreshed" {
		t.Fatalf("want refreshed, got %s", st)
	}
	if n := retryTargetsLen(); n != 0 {
		t.Fatalf("successful account must not be retryable, targets=%d", n)
	}
}

// TestPerAuthRefreshMutex verifies the user-mandated rule that the same
// account is never refreshed concurrently: 10 parallel guarded calls for one
// authID must serialize to a peak in-flight count of exactly 1.
func TestPerAuthRefreshMutex(t *testing.T) {
	orig := refreshOneAuthFn
	var cur, peak int32
	refreshOneAuthFn = func(authIndex, authID string) (string, error) {
		c := atomic.AddInt32(&cur, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if c <= p || atomic.CompareAndSwapInt32(&peak, p, c) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond) // widen the race window
		atomic.AddInt32(&cur, -1)
		return "failed", fmt.Errorf("ExchangeToken: HTTP 400 bad param")
	}
	t.Cleanup(func() { refreshOneAuthFn = orig })
	resetRetryBudgets()
	t.Cleanup(resetRetryBudgets)

	const n = 10
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = refreshAuthGuarded("idx-m", "id-m")
		}()
	}
	wg.Wait()

	if atomic.LoadInt32(&peak) != 1 {
		t.Fatalf("same-account refresh must never run concurrently, peak=%d", peak)
	}
	// Only 1 of the 10 calls actually executed: the other 9 hit the in-flight
	// mutex and were rejected as skipped (NOT queued), so exactly 1 attempt
	// is recorded.
	refreshRetryMu.Lock()
	e := refreshRetry["id-m"]
	refreshRetryMu.Unlock()
	if e == nil || e.attempts != 1 {
		t.Fatalf("expected exactly 1 recorded attempt (9 concurrent calls must be rejected, not queued), got %+v", e)
	}
}

// TestKeepaliveExchangeParsesEnvelope reproduces the 2026-11-25 mass-401 root
// cause: a real ExchangeToken HTTP 200 response is a two-layer envelope with
// PascalCase Result keys and millisecond expiry timestamps. The old flat
// lowercase decoder saw an empty token every time, so no fresh access token
// was ever persisted and expired accounts failed chat calls with 401.
func TestKeepaliveExchangeParsesEnvelope(t *testing.T) {
	orig := hostHTTPDoFn
	const tokenExpireMS = 1893456000000
	const refreshExpireMS = 1924992000000
	envJSON := fmt.Sprintf(`{
		"ResponseMetadata":{"RequestId":"req-1"},
		"Result":{
			"Token":"new-access-token",
			"RefreshToken":"new-refresh-token",
			"ExpiredAt":"",
			"TokenExpireAt":%d,
			"RefreshExpireAt":%d,
			"TokenReleaseAt":"2026-11-25T00:00:00Z",
			"UserJwt":"x"
		}
	}`, tokenExpireMS, refreshExpireMS)
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		return &hostHTTPResponse{StatusCode: http.StatusOK, Body: []byte(envJSON)}, nil
	}
	t.Cleanup(func() { hostHTTPDoFn = orig })

	cred, err := keepaliveExchange(&traeAuth{RefreshToken: "rt", UserID: "u1"})
	if err != nil {
		t.Fatalf("keepaliveExchange returned error: %v", err)
	}
	if cred.Token != "new-access-token" {
		t.Fatalf("Token = %q, want new-access-token", cred.Token)
	}
	if cred.RefreshToken != "new-refresh-token" {
		t.Fatalf("RefreshToken = %q, want new-refresh-token", cred.RefreshToken)
	}
	if want := time.UnixMilli(tokenExpireMS).UTC().Format(time.RFC3339); cred.ExpiredAt != want {
		t.Fatalf("ExpiredAt = %q, want %q", cred.ExpiredAt, want)
	}
	if want := time.UnixMilli(refreshExpireMS).UTC().Format(time.RFC3339); cred.RefreshExpiredAt != want {
		t.Fatalf("RefreshExpiredAt = %q, want %q", cred.RefreshExpiredAt, want)
	}
	if cred.TokenReleaseAt != "2026-11-25T00:00:00Z" {
		t.Fatalf("TokenReleaseAt = %q", cred.TokenReleaseAt)
	}
}

// TestKeepaliveExchangeCamelCaseResult covers the lowercase result envelope
// variant so parsing stays symmetric with browserLoginExchange.
func TestKeepaliveExchangeCamelCaseResult(t *testing.T) {
	orig := hostHTTPDoFn
	envJSON := `{"result":{"token":"lower-token","refreshToken":"lower-rt"}}`
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		return &hostHTTPResponse{StatusCode: http.StatusOK, Body: []byte(envJSON)}, nil
	}
	t.Cleanup(func() { hostHTTPDoFn = orig })
	cred, err := keepaliveExchange(&traeAuth{RefreshToken: "rt"})
	if err != nil {
		t.Fatalf("keepaliveExchange: %v", err)
	}
	if cred.Token != "lower-token" {
		t.Fatalf("Token = %q, want lower-token", cred.Token)
	}
}

// TestKeepaliveExchangeUpstreamError ensures a business error inside
// ResponseMetadata is surfaced instead of being misread as "no token".
func TestKeepaliveExchangeUpstreamError(t *testing.T) {
	orig := hostHTTPDoFn
	envJSON := `{"ResponseMetadata":{"Error":{"Code":"10101","Message":"invalid refresh token"}},"Result":null}`
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		return &hostHTTPResponse{StatusCode: http.StatusOK, Body: []byte(envJSON)}, nil
	}
	t.Cleanup(func() { hostHTTPDoFn = orig })
	_, err := keepaliveExchange(&traeAuth{RefreshToken: "rt"})
	if err == nil || !strings.Contains(err.Error(), "10101") {
		t.Fatalf("want upstream error carrying code 10101, got %v", err)
	}
}

// TestUnixMillisRFC3339 verifies the JSON number → RFC3339 conversion used for
// the millisecond expiry fields, including the "absent/invalid" empty result.
func TestUnixMillisRFC3339(t *testing.T) {
	const ms = 1893456000000
	want := time.UnixMilli(ms).UTC().Format(time.RFC3339)
	if got := unixMillisRFC3339(float64(ms)); got != want {
		t.Fatalf("float64: got %q want %q", got, want)
	}
	if got := unixMillisRFC3339(json.Number(fmt.Sprint(ms))); got != want {
		t.Fatalf("json.Number: got %q want %q", got, want)
	}
	if got := unixMillisRFC3339(int64(ms)); got != want {
		t.Fatalf("int64: got %q want %q", got, want)
	}
	for _, bad := range []any{nil, "", "x", float64(0), float64(-1)} {
		if got := unixMillisRFC3339(bad); got != "" {
			t.Fatalf("bad input %v: got %q want empty", bad, got)
		}
	}
}
