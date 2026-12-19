package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// TestKeepaliveDue covers the refresh decision under the "8h active + 24h
// lead" rule: refresh when the access token expires within the lead window,
// when it already expired, when it was never refreshed (no baseline), or when
// the last successful refresh is older than the active interval. Skip only
// when the token is healthy AND was refreshed recently.
func TestKeepaliveDue(t *testing.T) {
	now := time.Now()
	future := now.Add(28 * 24 * time.Hour).Unix()
	soon := now.Add(time.Hour).Unix()
	past := now.Add(-time.Hour).Unix()

	cases := []struct {
		name string
		sa   *storedAuth
		want bool
	}{
		{"unknown expiry → refresh (conservative)", &storedAuth{}, true},
		{"healthy but never refreshed → refresh (baseline)", &storedAuth{Auth: storedTokens{ExpiresAt: future}}, true},
		{"healthy and refreshed 1h ago → no refresh", &storedAuth{Auth: storedTokens{ExpiresAt: future}, RefreshedAt: now.Add(-time.Hour).Unix()}, false},
		{"healthy and refreshed 9h ago → refresh (active interval)", &storedAuth{Auth: storedTokens{ExpiresAt: future}, RefreshedAt: now.Add(-9 * time.Hour).Unix()}, true},
		{"within 24h → refresh", &storedAuth{Auth: storedTokens{ExpiresAt: soon}, RefreshedAt: now.Add(-time.Hour).Unix()}, true},
		{"already expired → refresh", &storedAuth{Auth: storedTokens{ExpiresAt: past}, RefreshedAt: now.Add(-time.Hour).Unix()}, true},
		{"nil auth → no refresh", nil, false},
	}
	for _, c := range cases {
		if got := keepaliveDue(c.sa, now); got != c.want {
			t.Errorf("%s: keepaliveDue = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestKeepaliveActiveIntervalBoundary locks the active-interval edge:
// the threshold is "promised interval minus check granularity" (8h − 1h = 7h),
// so exactly 7h since the last successful refresh must already be due, and
// just below it must not be.
func TestKeepaliveActiveIntervalBoundary(t *testing.T) {
	exp := time.Now().Add(28 * 24 * time.Hour).Unix()
	edge := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: time.Now().Add(-7 * time.Hour).Unix()}
	if !keepaliveDue(edge, time.Now()) {
		t.Fatal("7h since last refresh must be due for refresh")
	}
	just := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: time.Now().Add(-7*time.Hour + 30*time.Minute).Unix()}
	if keepaliveDue(just, time.Now()) {
		t.Fatal("6.5h since last refresh must not be due for refresh")
	}
}

// TestKeepaliveActiveIntervalConfig verifies the configurable active
// interval: default 8h, overridden by config, invalid values fall back.
func TestKeepaliveActiveIntervalConfig(t *testing.T) {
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

// TestKeepaliveActualGapBounded is the core invariant of this change: the
// REAL refresh gap must never exceed the promised 8h, whatever the offset of
// the check point and the refresh inside the window.
//
// The previous implementation used a 4h check grid with an 8h threshold, so
// the gap landed in (8h, 12h] — production measured 11.1h. This test
// enumerates check point offsets and refresh offsets inside the window and
// asserts the gap stays within 8h.
func TestKeepaliveActualGapBounded(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)

	for refreshMin := 0; refreshMin < 60; refreshMin++ {
		lastRefresh := base.Add(time.Duration(refreshMin) * time.Minute)
		sa := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: lastRefresh.Unix()}

		var next time.Time
		for _, p := range keepaliveCheckPoints(lastRefresh, 48) {
			if keepaliveDue(sa, p) {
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

// TestKeepaliveGapBoundedWhenCheckPointMissed covers the case where a check
// point is missed (the loop stalls, the plugin is hot-reloaded mid-window, or
// one pass is slow). The gap must still stay within the promised interval,
// because the threshold carries one full check granularity of slack.
//
// This is the assumption behind the strict ≤8h bound: a missed check point
// costs one granularity, not the whole interval.
func TestKeepaliveGapBoundedWhenCheckPointMissed(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)

	for refreshMin := 0; refreshMin < 60; refreshMin++ {
		lastRefresh := base.Add(time.Duration(refreshMin) * time.Minute)
		sa := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: lastRefresh.Unix()}

		// 跳过连续 1 个检查点（模拟一次漏跑），再找第一个判定为「需续期」的时刻。
		pts := keepaliveCheckPoints(lastRefresh, 48)
		var next time.Time
		for i, p := range pts {
			if i == 1 {
				continue // 漏掉第二个检查点
			}
			if keepaliveDue(sa, p) {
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
// manual "保号刷新" (force=true) refreshes it anyway — and it is not blocked
// by the token_keepalive toggle either.
//
// The previous implementation shared one code path, so clicking the manual
// refresh button returned "not due for refresh yet" for every account — the
// button silently did nothing.
func TestRunTokenKeepaliveForceBypassesDueCheck(t *testing.T) {
	origList, origGet := hostAuthListFn, hostAuthGetFn
	t.Cleanup(func() {
		hostAuthListFn, hostAuthGetFn = origList, origGet
	})

	// 一个刚续期过、远未到期的健康账号。
	sa := &storedAuth{
		Auth:        storedTokens{ExpiresAt: time.Now().Add(30 * 24 * time.Hour).Unix()},
		Account:     storedAccount{Nickname: "healthy"},
		RefreshedAt: time.Now().Unix(),
	}
	hostAuthListFn = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{{AuthIndex: "idx-a", ID: "id-a"}}, nil
	}
	hostAuthGetFn = func(string) (*storedAuth, error) { return sa, nil }

	// 定时轮：未到期 → 跳过。
	sum := runTokenKeepalive(false)
	if len(sum.Results) != 1 || sum.Results[0].Status != "skipped" {
		t.Fatalf("scheduled pass result = %+v, want one skipped row", sum.Results)
	}

	// 手动全量刷新：强制刷新，不看到期判定。
	sum = runTokenKeepalive(true)
	if len(sum.Results) != 1 || sum.Results[0].Status == "skipped" {
		t.Fatalf("manual pass result = %+v, want a refreshed row", sum.Results)
	}
}

// TestRunTokenKeepaliveManualIgnoresToggle verifies the manual full refresh
// is not blocked by the token_keepalive toggle: the toggle gates the
// scheduled pass only.
func TestRunTokenKeepaliveManualIgnoresToggle(t *testing.T) {
	origList, origGet := hostAuthListFn, hostAuthGetFn
	origToggle := keepaliveAuto
	t.Cleanup(func() {
		hostAuthListFn, hostAuthGetFn = origList, origGet
		setKeepaliveEnabled(origToggle)
	})

	sa := &storedAuth{
		Auth:        storedTokens{ExpiresAt: time.Now().Add(30 * 24 * time.Hour).Unix()},
		Account:     storedAccount{Nickname: "healthy"},
		RefreshedAt: time.Now().Unix(),
	}
	hostAuthListFn = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{{AuthIndex: "idx-a", ID: "id-a"}}, nil
	}
	hostAuthGetFn = func(string) (*storedAuth, error) { return sa, nil }

	setKeepaliveEnabled(false)
	// 定时轮：开关关闭 → 不产出任何结果。
	if sum := runTokenKeepalive(false); len(sum.Results) != 0 {
		t.Fatalf("scheduled pass with toggle off produced %d rows, want 0", len(sum.Results))
	}
	// 手动全量刷新：开关关闭也要刷。
	sum := runTokenKeepalive(true)
	if len(sum.Results) != 1 || sum.Results[0].Status == "skipped" {
		t.Fatalf("manual pass with toggle off = %+v, want a refreshed row", sum.Results)
	}
}

// TestMergeAuthDocKeepsRefreshedAt verifies the keepalive write keeps the
// refreshedAt baseline (and every other top-level key) intact: dropping it
// would make the next round treat the account as never refreshed.
func TestMergeAuthDocKeepsRefreshedAt(t *testing.T) {
	base := []byte(`{"type":"workbuddy","disabled":false,"note":"keep","manual_disable":true,"refreshedAt":1797000000,"auth":{"accessToken":"old","refreshToken":"rt","expiresAt":1799582543},"account":{"uid":"u1"}}`)
	sa := &storedAuth{
		Auth:        storedTokens{AccessToken: "new", RefreshToken: "rt2", ExpiresAt: 1799582543},
		Account:     storedAccount{UID: "u1"},
		RefreshedAt: 1797177536,
	}
	out, err := mergeAuthDoc(base, sa)
	if err != nil {
		t.Fatalf("mergeAuthDoc: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("result not JSON: %v", err)
	}
	if doc["refreshedAt"] != float64(1797177536) {
		t.Fatalf("refreshedAt = %v, want 1797177536", doc["refreshedAt"])
	}
	if doc["disabled"] != false || doc["note"] != "keep" || doc["manual_disable"] != true {
		t.Fatalf("preserved top-level keys lost: %v", doc)
	}
	auth, _ := doc["auth"].(map[string]any)
	if auth["accessToken"] != "new" {
		t.Fatalf("accessToken = %v, want new", auth["accessToken"])
	}
}
