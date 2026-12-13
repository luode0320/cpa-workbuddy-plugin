package main

import (
	"testing"
	"time"
)

// 续期退避与到期贴齐（2026-12-13）。
//
// 判据：退避阶梯 5 分钟基数、30 分钟封顶；成功一次清零；
// 退避窗口内不打上游；上游给出到期时刻时按到期时刻减去安全余量推进。

// resetRenewBackoff 清空续期退避表，让每个用例独立起步。
func resetRenewBackoff() {
	renewBackoffMu.Lock()
	renewBackoffFailures = map[string]int{}
	renewBackoffAttempts = map[string]time.Time{}
	renewBackoffMu.Unlock()
}

// renewAuth 构造一份带 JWT 的最小凭据。
func renewAuth(uid string) *storedAuth {
	return &storedAuth{
		Auth:    storedTokens{JWTToken: "jwt-token"},
		Account: storedAccount{UID: uid},
	}
}

// TestRenewBackoffDurationEscalatesAndCaps 验证阶梯递增与封顶。
func TestRenewBackoffDurationEscalatesAndCaps(t *testing.T) {
	if got := renewBackoffDuration(1); got != renewBackoffBase {
		t.Errorf("duration(1) = %s, want %s", got, renewBackoffBase)
	}
	if got := renewBackoffDuration(3); got != 3*renewBackoffBase {
		t.Errorf("duration(3) = %s, want %s", got, 3*renewBackoffBase)
	}
	if got := renewBackoffDuration(100); got != renewBackoffMax {
		t.Errorf("duration(100) = %s, want the cap %s", got, renewBackoffMax)
	}
	if got := renewBackoffDuration(0); got != renewBackoffBase {
		t.Errorf("duration(0) = %s, want %s", got, renewBackoffBase)
	}
}

// TestRecordRenewFailureIncreasesStrikes 验证连续失败累加计数。
func TestRecordRenewFailureIncreasesStrikes(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	if got := renewBackoffStrikes("deveco-u-1.json"); got != 0 {
		t.Fatalf("strikes = %d, want 0 at start", got)
	}
	first := recordRenewFailure("deveco-u-1.json")
	second := recordRenewFailure("deveco-u-1.json")
	if second <= first {
		t.Errorf("second backoff %s must be longer than the first %s", second, first)
	}
	if got := renewBackoffStrikes("deveco-u-1.json"); got != 2 {
		t.Errorf("strikes = %d, want 2", got)
	}
}

// TestClearRenewFailureResetsStrikes 验证成功一次清零计数。
func TestClearRenewFailureResetsStrikes(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	recordRenewFailure("deveco-u-1.json")
	clearRenewFailure("deveco-u-1.json")
	if got := renewBackoffStrikes("deveco-u-1.json"); got != 0 {
		t.Errorf("strikes = %d, want 0 after a success", got)
	}
}

// TestRenewBackoffIsolatesAccounts 验证不同凭据互不影响。
func TestRenewBackoffIsolatesAccounts(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	recordRenewFailure("deveco-u-1.json")
	if got := renewBackoffStrikes("deveco-u-2.json"); got != 0 {
		t.Errorf("strikes = %d, want 0 for another credential", got)
	}
}

// TestRenewAttemptGateBlocksRightAfterFailure 验证退避窗口内不打上游。
func TestRenewAttemptGateBlocksRightAfterFailure(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	const authID = "deveco-u-1.json"
	recordRenewFailure(authID)
	markRenewAttempt(authID)
	allowed, remaining := renewAttemptGate(authID)
	if allowed {
		t.Fatal("the gate must block a retry inside the backoff window")
	}
	if remaining <= 0 {
		t.Errorf("remaining = %s, want a positive backoff remainder", remaining)
	}
}

// TestRenewAttemptGateAllowsAfterWindow 验证退避窗口过后放行。
func TestRenewAttemptGateAllowsAfterWindow(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	const authID = "deveco-u-1.json"
	recordRenewFailure(authID)
	renewBackoffMu.Lock()
	renewBackoffAttempts[authID] = time.Now().Add(-renewBackoffBase - time.Second)
	renewBackoffMu.Unlock()
	allowed, remaining := renewAttemptGate(authID)
	if !allowed {
		t.Error("the gate must allow a retry after the backoff window elapsed")
	}
	if remaining != 0 {
		t.Errorf("remaining = %s, want 0 outside the backoff window", remaining)
	}
}

// TestRenewAttemptGateAllowsOnFirstAttempt 验证首次续期不被闸门拦住。
func TestRenewAttemptGateAllowsOnFirstAttempt(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	allowed, remaining := renewAttemptGate("deveco-u-1.json")
	if !allowed {
		t.Error("the gate must allow the first attempt")
	}
	if remaining != 0 {
		t.Errorf("remaining = %s, want 0 before any failure", remaining)
	}
}

// TestRenewAttemptGateIsolatesAccounts 验证闸门不误伤其它凭据。
func TestRenewAttemptGateIsolatesAccounts(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	recordRenewFailure("deveco-u-1.json")
	markRenewAttempt("deveco-u-1.json")
	allowed, _ := renewAttemptGate("deveco-u-2.json")
	if !allowed {
		t.Error("the gate must not block another credential")
	}
}

// TestClearRenewFailureReleasesGate 验证成功后闸门放行。
func TestClearRenewFailureReleasesGate(t *testing.T) {
	resetRenewBackoff()
	defer resetRenewBackoff()
	const authID = "deveco-u-1.json"
	recordRenewFailure(authID)
	markRenewAttempt(authID)
	clearRenewFailure(authID)
	allowed, _ := renewAttemptGate(authID)
	if !allowed {
		t.Error("a success must release the backoff gate")
	}
}

// TestNextRefreshAfterKeepsFixedRhythmWithoutExpiry 验证上游给不出到期时刻时保留固定节奏。
//
// 用时长比较而不是逐字比较时刻：实现内部各自取一次当前时间，
// 两次取值必然差几纳秒，逐字比较会让断言永远不成立。
func TestNextRefreshAfterKeepsFixedRhythmWithoutExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	sa := renewAuth("30086000635529508")
	base := nextRefreshAfter(sa)
	got := nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: "deveco-30086000635529508.json"})
	if delta := got.Sub(base); delta > time.Second || delta < -time.Second {
		t.Errorf("next refresh = %s, want the fixed rhythm %s (delta %s)", got, base, delta)
	}
}

// TestNextRefreshAfterFollowsUpstreamExpiry 验证上游给出到期时刻时落在余量窗口内。
func TestNextRefreshAfterFollowsUpstreamExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	sa := renewAuth("30086000635529508")
	expiry := time.Now().Add(2 * time.Hour)
	got := nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: "deveco-30086000635529508.json", ExpiresAt: expiry})
	want := expiry.Add(-renewBackoffSafetyMargin)
	if got.Before(want.Add(-time.Second)) {
		t.Errorf("next refresh = %s, want it no earlier than the margin window %s", got, want)
	}
	if !got.Before(expiry) {
		t.Errorf("next refresh = %s, want it before the expiry %s", got, expiry)
	}
}

// TestNextRefreshAfterNeverLandsAfterExpiry 验证贴齐结果不会晚于到期时刻。
func TestNextRefreshAfterNeverLandsAfterExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	sa := renewAuth("30086000635529508")
	expiry := time.Now().Add(2 * time.Hour)
	got := nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: "deveco-30086000635529508.json", ExpiresAt: expiry})
	if !got.Before(expiry) {
		t.Errorf("next refresh = %s, want it before the expiry %s", got, expiry)
	}
}

// TestNextRefreshAfterClampsNearExpiry 验证临近到期的凭据不会被排到到期之后。
func TestNextRefreshAfterClampsNearExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	sa := renewAuth("30086000635529508")
	expiry := time.Now().Add(time.Minute)
	got := nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: "deveco-30086000635529508.json", ExpiresAt: expiry})
	if got.After(expiry) {
		t.Errorf("next refresh = %s, want it no later than the expiry %s", got, expiry)
	}
	if !got.After(time.Now()) {
		t.Errorf("next refresh = %s, want it in the future", got)
	}
}

// TestNextRefreshAfterAppliesGateWindow 验证退避窗口把下次续期推后。
func TestNextRefreshAfterAppliesGateWindow(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	const authID = "deveco-30086000635529508.json"
	sa := renewAuth("30086000635529508")
	recordRenewFailure(authID)
	markRenewAttempt(authID)
	got := nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: authID})
	want := time.Now().Add(renewBackoffBase)
	if got.Before(want.Add(-2 * time.Second)) {
		t.Errorf("next refresh = %s, want at least the gate end %s", got, want)
	}
}

// TestNextRefreshAfterDelaysCredentialWithoutJWTToken 验证无法续期的凭据被排到远期。
func TestNextRefreshAfterDelaysCredentialWithoutJWTToken(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()
	sa := &storedAuth{Account: storedAccount{UID: "30086000635529508"}}
	got := nextRefreshAfter(sa)
	if !got.After(time.Now().Add(29 * 24 * time.Hour)) {
		t.Errorf("next refresh = %s, want it far in the future", got)
	}
}

// TestRefreshAuthIDUsesCredentialFileName 验证退避键与宿主 AuthID 同口径。
func TestRefreshAuthIDUsesCredentialFileName(t *testing.T) {
	sa := renewAuth("30086000635529508")
	if got := refreshAuthID(sa); got != "deveco-30086000635529508.json" {
		t.Errorf("auth id = %q, want the credential file name", got)
	}
	if got := refreshAuthID(nil); got != "" {
		t.Errorf("auth id = %q, want empty for a nil credential", got)
	}
}
