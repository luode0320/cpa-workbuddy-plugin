// quota_guard_test.go 覆盖自动停用 / 自动恢复的判定口径：
// 任意账号级窗口到 100% 即停用，官方表计优先于本地估算，恢复只认自己写入的原因。
package main

import (
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestEvaluateQuotaGuardTriggersOnAnyWindow(t *testing.T) {
	windows := []map[string]any{
		{"id": "5h", "label": "5 小时窗口", "used_pct": 12.0, "source": "official", "reset_at": "2026-12-11T05:00:00Z"},
		{"id": "weekly", "label": "每周窗口", "used_pct": 100.0, "source": "official", "reset_at": "2026-12-14T00:00:00Z"},
		{"id": "monthly", "label": "每月窗口", "used_pct": 50.0, "source": "official", "reset_at": "2027-01-06T00:00:00Z"},
	}
	official := officialUsage{
		Rolling: officialMeter{Status: "ok", Percent: 12},
		Weekly:  officialMeter{Status: "rate-limited", Percent: 100},
		Monthly: officialMeter{Status: "ok", Percent: 50},
	}
	state := evaluateQuotaGuard(windows, official)
	if !state.blocked() || state.Window != "weekly" {
		t.Fatalf("weekly 100%% must disable the account, got %+v", state)
	}
	if state.ReleaseAt.IsZero() {
		t.Fatal("release instant must be carried over from the exhausted window")
	}
	if got := state.reason(); !isGuardDisabledReason(got) {
		t.Fatalf("reason must carry the guard prefix, got %q", got)
	}
}

func TestEvaluateQuotaGuardPicksLatestRelease(t *testing.T) {
	windows := []map[string]any{
		{"id": "5h", "label": "5 小时窗口", "used_pct": 100.0, "source": "official", "reset_at": "2026-12-11T05:00:00Z"},
		{"id": "monthly", "label": "每月窗口", "used_pct": 100.0, "source": "official", "reset_at": "2027-01-06T00:00:00Z"},
	}
	state := evaluateQuotaGuard(windows, officialUsage{Monthly: officialMeter{Status: "rate-limited", Percent: 100}})
	if state.Window != "monthly" {
		t.Fatalf("the window releasing last must decide recovery, got %+v", state)
	}
}

func TestEvaluateQuotaGuardIgnoresLocalWhenOfficialAvailable(t *testing.T) {
	// 官方表计说 30%，本地估算说 100%：官方优先，不能把账号停掉。
	windows := []map[string]any{
		{"id": "5h", "label": "5 小时窗口", "used_pct": 30.0, "source": "official"},
		{"id": "weekly", "label": "每周窗口", "used_pct": 100.0, "source": "local"},
	}
	official := officialUsage{Rolling: officialMeter{Status: "ok", Percent: 30}}
	state := evaluateQuotaGuard(windows, official)
	if state.blocked() {
		t.Fatalf("local estimate must not override official meters, got %+v", state)
	}
	if !state.Observed {
		t.Fatal("observed flag must report that official meters were readable")
	}
}

func TestEvaluateQuotaGuardFallsBackToLocal(t *testing.T) {
	windows := []map[string]any{
		{"id": "5h", "label": "5 小时窗口", "used_pct": 99.0, "source": "local", "reset_at": "2026-12-11T05:00:00Z"},
		{"id": "monthly", "label": "每月窗口", "used_pct": 100.0, "source": "local", "reset_at": "2027-01-06T00:00:00Z"},
	}
	state := evaluateQuotaGuard(windows, officialUsage{Err: "upstream http 401"})
	if !state.blocked() || state.Window != "monthly" {
		t.Fatalf("without official meters the local estimate must decide, got %+v", state)
	}
	if state.Observed {
		t.Fatal("observed must be false when official meters are unavailable")
	}
}

func TestApplyDisabledToAuthJSONPreservesCredential(t *testing.T) {
	original := []byte(`{"type":"opencode-provider","access_token":"at","refresh_token":"rt","email":"me@example.com"}`)
	disabled, err := applyDisabledToAuthJSON(original, true, quotaGuardReasonPrefix+"每周窗口已用 100.0%")
	if err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	if !disabledFlagInAuthJSON(disabled) {
		t.Fatal("disabled flag was not written")
	}
	if got := gjson.GetBytes(disabled, "refresh_token").String(); got != "rt" {
		t.Fatalf("refresh_token must survive the rewrite, got %q", got)
	}
	if got := gjson.GetBytes(disabled, "status").String(); got != "disabled" {
		t.Fatalf("status = %q, want disabled", got)
	}
	if !isGuardDisabledReason(gjson.GetBytes(disabled, "status_message").String()) {
		t.Fatalf("status_message lost the guard prefix: %q", gjson.GetBytes(disabled, "status_message").String())
	}

	enabled, err := applyDisabledToAuthJSON(disabled, false, "")
	if err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	if disabledFlagInAuthJSON(enabled) {
		t.Fatal("disabled flag was not cleared")
	}
	if got := gjson.GetBytes(enabled, "status").String(); got != "active" {
		t.Fatalf("status = %q, want active", got)
	}
	if got := gjson.GetBytes(enabled, "status_message").String(); got != "" {
		t.Fatalf("status_message must be dropped on enable, got %q", got)
	}
	// 恢复后凭据本身必须逐字保留，否则换 token 会失败。
	if got := gjson.GetBytes(enabled, "access_token").String(); got != "at" {
		t.Fatalf("access_token must survive the round trip, got %q", got)
	}
}

func TestApplyDisabledToAuthJSONRejectsGarbage(t *testing.T) {
	if _, err := applyDisabledToAuthJSON(nil, true, ""); err == nil {
		t.Fatal("an empty payload must be rejected instead of saved as an empty credential")
	}
	if _, err := applyDisabledToAuthJSON([]byte("not json"), true, ""); err == nil {
		t.Fatal("an unparsable payload must be rejected")
	}
}

func TestIsGuardDisabledReasonIgnoresManualDisable(t *testing.T) {
	if isGuardDisabledReason("") {
		t.Fatal("an empty reason is a manual disable and must be respected")
	}
	if isGuardDisabledReason("manual: testing another account") {
		t.Fatal("a manual reason must not be treated as ours")
	}
	if !isGuardDisabledReason(quotaGuardReasonPrefix + "5 小时窗口已用 100.0%") {
		t.Fatal("a reason written by the guard must be recognised")
	}
}

func TestNextGuardCheckIn(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	if got := nextGuardCheckIn(quotaGuardState{}, now); got != quotaGuardRecheckInterval {
		t.Fatalf("unknown release must fall back to %v, got %v", quotaGuardRecheckInterval, got)
	}
	// 释放时刻远在 5 分钟之外时，上限生效：先按 5 分钟复查一次，而不是
	// 一口气等到释放那一刻（官方表计可能比本地预估更早释放）。
	far := quotaGuardState{Window: "5h", ReleaseAt: now.Add(time.Hour)}
	if got := nextGuardCheckIn(far, now); got != quotaGuardRecheckInterval {
		t.Fatalf("a far-away release must be capped at %v, got %v", quotaGuardRecheckInterval, got)
	}
	// 释放就在眼前时按释放时刻 + 缓冲排。
	soon := quotaGuardState{Window: "5h", ReleaseAt: now.Add(2 * time.Minute)}
	if got := nextGuardCheckIn(soon, now); got != 3*time.Minute {
		t.Fatalf("release in 2m should be rechecked at 3m, got %v", got)
	}
	expired := quotaGuardState{Window: "5h", ReleaseAt: now.Add(-time.Hour)}
	if got := nextGuardCheckIn(expired, now); got != quotaGuardMinRecheck {
		t.Fatalf("an already released window must retry soon, got %v", got)
	}
}

func TestGuardBlocksAuthHonoursRecheckDeadline(t *testing.T) {
	resetGuardForTest()
	// 键必须和 applyQuotaGuard 写入时同源：canonicalUsageKey(usageAuthKey(entry))。
	// usageAuthKey 对已带前缀的名字原样返回 <name>.json，canonicalUsageKey 再去掉
	// 前缀与后缀，最终是裸账号名。
	key := "guard-test@example.com"
	setGuardBlocked(key, true)
	setGuardDisabled(key, true)
	guardMu.Lock()
	guardNextCheck[key] = timeNow().Add(time.Minute)
	guardMu.Unlock()
	if !guardBlocksAuth(key + ".json") {
		t.Fatal("a disabled account inside its recheck window must be short-circuited")
	}

	// 到了复查时刻就放行：守卫必须有机会看到窗口释放，不能把账号永久卡死。
	guardMu.Lock()
	guardNextCheck[key] = timeNow().Add(-time.Second)
	guardMu.Unlock()
	if guardBlocksAuth(key) {
		t.Fatal("an expired recheck deadline must let the request through")
	}

	setGuardBlocked(key, false)
	setGuardDisabled(key, false)
	if guardBlocksAuth(key) {
		t.Fatal("a cleared account must never be short-circuited")
	}
}
