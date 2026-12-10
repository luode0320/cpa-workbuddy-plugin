package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// resetSuspensionClock pins the suspension clock for one test.
func resetSuspensionClock(t *testing.T, now time.Time) {
	t.Helper()
	prev := suspendClock
	suspendClock = func() time.Time { return now }
	t.Cleanup(func() { suspendClock = prev })
}

// The real notice, copied from the failure that started this work. It names a
// recovery moment and the policy that was violated.
const upstreamSuspendNotice = "lobsterai: 模型 deepseek-flash 所有账号均不可用" +
	"(账号暂时无法使用相关服务，预计于 2026-11-18 11:08:21 (UTC+08:00) 恢复。" +
	"请通过有道龙虾官方客户端或官网使用服务，勿通过第三方反向代理或插件转接、" +
	"共享本账号的服务额度。再次出现异常使用可能导致永久停用。)"

func TestIsAccountSuspendedParsesRecoveryMoment(t *testing.T) {
	resetSuspensionClock(t, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))

	until, ok := isAccountSuspended(fmt.Errorf("%s", upstreamSuspendNotice))
	if !ok {
		t.Fatal("upstream suspension notice was not recognised")
	}
	want := time.Date(2026, 11, 18, 11, 8, 21, 0, chinaTime)
	if !until.Equal(want) {
		t.Fatalf("recovery = %v, want %v", until.UTC(), want.UTC())
	}
}

// A reworded notice without the hard phrase still parks the account when it
// keeps the policy sentence and the explicit window.
func TestIsAccountSuspendedAcceptsRewordedNotice(t *testing.T) {
	resetSuspensionClock(t, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))

	msg := "账号存在异常使用，预计于 2026-11-19 08:00:00 (UTC+08:00) 恢复。" +
		"再次出现异常使用可能导致永久停用。"
	if _, ok := isAccountSuspended(fmt.Errorf("%s", msg)); ok {
		t.Fatal("a notice without the policy sentence must not park the account")
	}
	msgWithPolicy := "账号存在异常使用，请勿通过第三方反向代理，预计于 2026-11-19 08:00:00 (UTC+08:00) 恢复。再次出现异常使用可能导致永久停用。"
	until, ok := isAccountSuspended(fmt.Errorf("%s", msgWithPolicy))
	if !ok {
		t.Fatal("reworded notice with window and policy sentence must park")
	}
	if want := time.Date(2026, 11, 19, 8, 0, 0, 0, chinaTime); !until.Equal(want) {
		t.Fatalf("recovery = %v, want %v", until.UTC(), want.UTC())
	}
}

// Counter-example: ordinary failures must never park a healthy account. This is
// the guard against a keyword match quietly idling the whole fleet.
func TestIsAccountSuspendedIgnoresOrdinaryFailures(t *testing.T) {
	resetSuspensionClock(t, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	cases := []string{
		"upstream http 429: rate limited",
		"upstream http 400: invalid request",
		"upstream code=40201 msg=免费额度已用完",
		"upstream http 500: internal error",
		"",
	}
	for _, msg := range cases {
		if until, ok := isAccountSuspended(fmt.Errorf("%s", msg)); ok {
			t.Fatalf("%q must not be treated as a suspension (until=%v)", msg, until)
		}
	}
	if _, ok := isAccountSuspended(nil); ok {
		t.Fatal("nil error must not be a suspension")
	}
}

func TestSuspendStoreParksUntilRecovery(t *testing.T) {
	resetIdentityForTest(t, t.TempDir())
	resetSuspensionsForTest()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	resetSuspensionClock(t, now)

	until, ok := isAccountSuspended(fmt.Errorf("%s", upstreamSuspendNotice))
	if !ok {
		t.Fatal("notice not recognised")
	}
	accountSuspensions.suspend("User-1", until, "test")

	got, parked := accountSuspensions.suspended("user-1")
	if !parked {
		t.Fatal("suspended account must be parked (uid comparison is case-insensitive)")
	}
	if !got.Equal(until.UTC()) {
		t.Fatalf("parked until %v, want %v", got, until.UTC())
	}
	if _, parked := accountSuspensions.suspended("other-uid"); parked {
		t.Fatal("parking one account must not park another")
	}
}

func TestSuspendStoreNeverShortensWindow(t *testing.T) {
	resetIdentityForTest(t, t.TempDir())
	resetSuspensionsForTest()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	resetSuspensionClock(t, now)

	long := now.Add(48 * time.Hour)
	accountSuspensions.suspend("uid", long, "first")
	accountSuspensions.suspend("uid", now.Add(time.Hour), "short")
	got, parked := accountSuspensions.suspended("uid")
	if !parked || !got.Equal(long.UTC()) {
		t.Fatalf("a shorter window must not shorten the park: got %v want %v", got, long.UTC())
	}
}

func TestSuspendStoreExpiresAndPersists(t *testing.T) {
	dir := t.TempDir()
	resetIdentityForTest(t, dir)
	resetSuspensionsForTest()
	statePathMu.Lock()
	statePathCache = ""
	statePathMu.Unlock()

	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	resetSuspensionClock(t, now)
	until := now.Add(4 * time.Hour)
	accountSuspensions.suspend("uid", until, "test")

	// A reload drops the in-memory map but keeps the state document.
	resetSuspensionsForTest()
	if got, parked := accountSuspensions.suspended("uid"); !parked || !got.Equal(until.UTC()) {
		t.Fatalf("park must survive a reload: got %v parked=%v", got, parked)
	}

	// Once the recovery moment passes the park lapses on its own.
	suspendClock = func() time.Time { return until.Add(time.Second) }
	if _, parked := accountSuspensions.suspended("uid"); parked {
		t.Fatal("park must lapse after the recovery moment")
	}
	if len(accountSuspensions.snapshot()) != 0 {
		t.Fatal("expired park must not linger in the dashboard snapshot")
	}
}

// A parked account answers locally: the executor must not build an upstream
// request at all. The non-cgo host seam cannot reach upstream anyway, so the
// assertion is on the error classification, which is what stops the host from
// rotating to another account.
func TestSuspendedAccountFailsWithoutUpstreamCall(t *testing.T) {
	resetIdentityForTest(t, t.TempDir())
	resetSuspensionsForTest()
	now := time.Now()
	resetSuspensionClock(t, now)
	until := now.Add(6 * time.Hour)
	accountSuspensions.suspend("uid-1", until, "test")

	err := suspendFault(until)
	if !strings.Contains(err.Error(), "credential_suspended") {
		t.Fatalf("fault message = %q, want credential_suspended", err.Error())
	}
	if _, ok := suspendCause(err); ok {
		t.Fatal("an already classified fault must not re-trigger suspension detection")
	}
	if _, ok := isAccountSuspended(err); ok {
		t.Fatal("the fault text itself must not look like an upstream notice")
	}
}
