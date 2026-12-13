package main

import (
	"testing"
	"time"
)

// TestRenewIntervalFallsBackToDefault 校验续期周期缺省时回落到默认值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，周期默认值回归。
func TestRenewIntervalFallsBackToDefault(t *testing.T) {
	withRenewInterval(t, 0)
	if got := renewInterval(); got != defaultRenewInterval {
		t.Fatalf("周期非法时应回落默认值，实际 %v", got)
	}
	withRenewInterval(t, 28800)
	if got := renewInterval(); got != 8*time.Hour {
		t.Fatalf("周期应为 8 小时，实际 %v", got)
	}
}

// TestRenewDueAtDerivesFromPersistedLastRenew 校验到期点由已落盘时间派生。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，到期点派生回归。
func TestRenewDueAtDerivesFromPersistedLastRenew(t *testing.T) {
	if got := renewDueAt("", time.Hour); !got.IsZero() {
		t.Fatalf("从未续期时到期点应为零值，实际 %v", got)
	}
	if got := renewDueAt("不是时间", time.Hour); !got.IsZero() {
		t.Fatalf("时间不可解析时到期点应为零值，实际 %v", got)
	}
	last := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	got := renewDueAt(last, time.Hour)
	want := mustParseTime(t, last).Add(time.Hour)
	if !got.Equal(want) {
		t.Fatalf("到期点应为上次续期加周期，实际 %v 期望 %v", got, want)
	}
}

// TestRenewNextAtSkipsAccountBeforeDue 校验未到期的账号不被续期。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，到期判定回归。
func TestRenewNextAtSkipsAccountBeforeDue(t *testing.T) {
	resetRenewBackoff(t)
	withRenewInterval(t, 28800)

	// 1. 刚续期过的账号在 8 小时内不该再续。
	account := &StoredAuth{AuthID: "fresh", LastRenewAt: time.Now().UTC().Format(time.RFC3339)}
	if renewNextAt(account).IsZero() {
		t.Fatalf("刚续期的账号应给出到期点")
	}
	if time.Now().Before(renewNextAt(account)) == false {
		t.Fatalf("刚续期的账号应处于未到期状态")
	}

	// 2. 从未续期的账号可以立即续。
	if got := renewNextAt(&StoredAuth{AuthID: "never"}); !got.IsZero() {
		t.Fatalf("从未续期的账号应可立即续期，实际 %v", got)
	}

	// 3. 已过到期点的账号应可续期。
	stale := &StoredAuth{AuthID: "stale", LastRenewAt: time.Now().Add(-9 * time.Hour).UTC().Format(time.RFC3339)}
	if got := renewNextAt(stale); got.After(time.Now()) {
		t.Fatalf("已过到期点的账号应可续期，实际 %v", got)
	}
}

// TestRenewNextAtTakesLaterOfBackoffAndDue 校验退避与到期点取较晚者。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，双判据回归。
func TestRenewNextAtTakesLaterOfBackoffAndDue(t *testing.T) {
	resetRenewBackoff(t)
	withRenewInterval(t, 28800)

	// 1. 退避到点晚于到期点时取退避时刻。
	account := &StoredAuth{AuthID: "both", LastRenewAt: time.Now().Add(-9 * time.Hour).UTC().Format(time.RFC3339)}
	renewBackoffHit("both", "失败")
	backoffAt := renewBackoffNextAt("both")
	got := renewNextAt(account)
	if !got.Equal(backoffAt) {
		t.Fatalf("应取退避时刻 %v，实际 %v", backoffAt, got)
	}

	// 2. 到期点晚于退避时刻时取到期点。
	renewBackoffClear("both")
	later := &StoredAuth{AuthID: "later", LastRenewAt: time.Now().UTC().Format(time.RFC3339)}
	got = renewNextAt(later)
	if !got.After(time.Now()) {
		t.Fatalf("未到期的账号应返回未来的到期点，实际 %v", got)
	}
}

// TestDefaultConfigRenewIntervalIsEightHours 校验默认续期周期为 8 小时。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，默认周期回归。
func TestDefaultConfigRenewIntervalIsEightHours(t *testing.T) {
	if got := defaultConfig().RenewIntervalSeconds; got != 28800 {
		t.Fatalf("默认续期周期应为 28800 秒，实际 %d", got)
	}
}

// withRenewInterval 临时改写续期周期配置。
// [参数] t: 测试上下文；seconds: 周期秒数。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，测试注入点。
func withRenewInterval(t *testing.T, seconds int) {
	t.Helper()
	previous := currentConfig()
	cfg := previous
	cfg.RenewIntervalSeconds = seconds
	activeConfig.Store(cfg)
	t.Cleanup(func() {
		activeConfig.Store(previous)
	})
}

// resetRenewBackoff 清空续期退避状态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，测试隔离。
func resetRenewBackoff(t *testing.T) {
	t.Helper()
	renewBackoffMu.Lock()
	renewBackoff = map[string]*renewBackoffState{}
	renewBackoffMu.Unlock()
}

// mustParseTime 解析 RFC3339 时间并在失败时终止测试。
// [参数] t: 测试上下文；value: 时间字符串。
// [返回] 解析结果。
// 最近修改时间：2026-12-13 18:12:00；改动原因：新增，测试辅助。
func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, errParse := time.Parse(time.RFC3339, value)
	if errParse != nil {
		t.Fatalf("时间应可解析：%v", errParse)
	}
	return parsed
}
