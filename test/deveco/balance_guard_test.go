package main

import (
	"encoding/json"
	"testing"
	"time"
)

// 余额耗尽判据与归属键（2026-12-13）。
//
// 判据：账号级额度池「有额度且已用尽」才判耗尽；快照缺失或没有有效池时
// 判未知，未知不得动账号；只有带插件归属指纹的账号才允许自动解禁。

// TestEvaluateBalanceStateDetectsExhausted 验证额度归零判为耗尽。
func TestEvaluateBalanceStateDetectsExhausted(t *testing.T) {
	snapshot := &quotaSnapshot{
		Enabled: true,
		Models: []quotaPool{
			{Name: "a", Total: 100, Used: 100, Remaining: 0},
		},
	}
	if got := evaluateBalanceState(snapshot); got != balanceStateExhausted {
		t.Errorf("state = %q, want %q", got, balanceStateExhausted)
	}
	if !balanceExhausted(snapshot) {
		t.Error("balanceExhausted = false, want true")
	}
}

// TestEvaluateBalanceStateDetectsAvailable 验证有余额判为可用。
func TestEvaluateBalanceStateDetectsAvailable(t *testing.T) {
	snapshot := &quotaSnapshot{
		Enabled: true,
		Models: []quotaPool{
			{Name: "a", Total: 100, Used: 30, Remaining: 70},
		},
	}
	if got := evaluateBalanceState(snapshot); got != balanceStateAvailable {
		t.Errorf("state = %q, want %q", got, balanceStateAvailable)
	}
}

// TestEvaluateBalanceStateReturnsUnknownForMissingSnapshot 验证快照缺失判未知。
func TestEvaluateBalanceStateReturnsUnknownForMissingSnapshot(t *testing.T) {
	if got := evaluateBalanceState(nil); got != balanceStateUnknown {
		t.Errorf("state = %q, want %q", got, balanceStateUnknown)
	}
}

// TestEvaluateBalanceStateReturnsUnknownWhenDisabled 验证池不可用判未知。
func TestEvaluateBalanceStateReturnsUnknownWhenDisabled(t *testing.T) {
	snapshot := &quotaSnapshot{
		Enabled: false,
		Models: []quotaPool{
			{Name: "a", Total: 100, Used: 100, Remaining: 0},
		},
	}
	if got := evaluateBalanceState(snapshot); got != balanceStateUnknown {
		t.Errorf("state = %q, want %q", got, balanceStateUnknown)
	}
}

// TestEvaluateBalanceStateReturnsUnknownWithoutPool 验证没有有效池判未知。
//
// 总额为零的池不代表额度用尽，把它当耗尽会把刚授权的账号误禁。
func TestEvaluateBalanceStateReturnsUnknownWithoutPool(t *testing.T) {
	snapshot := &quotaSnapshot{
		Enabled: true,
		Models: []quotaPool{
			{Name: "a", Total: 0, Used: 0, Remaining: 0},
		},
	}
	if got := evaluateBalanceState(snapshot); got != balanceStateUnknown {
		t.Errorf("state = %q, want %q", got, balanceStateUnknown)
	}
}

// TestMarkerStateFromRawReadsOwnershipFingerprint 验证归属指纹被读出。
func TestMarkerStateFromRawReadsOwnershipFingerprint(t *testing.T) {
	raw := []byte(`{"deveco_balance_guard":{"state":"exhausted","disabled":true,"exhausted_at":"2026-12-13T10:00:00Z"}}`)
	marker := markerStateFromRaw(raw)
	if marker.State != balanceStateExhausted {
		t.Errorf("state = %q, want %q", marker.State, balanceStateExhausted)
	}
	if !marker.DisabledByBalanceGuard {
		t.Error("DisabledByBalanceGuard = false, want true")
	}
	if marker.ExhaustedAt.IsZero() {
		t.Error("ExhaustedAt is zero, want the parsed timestamp")
	}
}

// TestMarkerStateFromRawReturnsZeroValueWithoutFingerprint 验证无指纹返回零值。
func TestMarkerStateFromRawReturnsZeroValueWithoutFingerprint(t *testing.T) {
	marker := markerStateFromRaw([]byte(`{"uid":"u1"}`))
	if marker.State != "" || marker.DisabledByBalanceGuard {
		t.Errorf("marker = %+v, want the zero value", marker)
	}
}

// TestMarkerStateFromRawIgnoresBrokenJSON 验证坏 JSON 不影响其它账号。
func TestMarkerStateFromRawIgnoresBrokenJSON(t *testing.T) {
	marker := markerStateFromRaw([]byte(`not-json`))
	if marker.DisabledByBalanceGuard {
		t.Error("DisabledByBalanceGuard = true, want false for broken JSON")
	}
}

// TestBalanceGuardMarkerValueCarriesState 验证指纹落盘形态。
func TestBalanceGuardMarkerValueCarriesState(t *testing.T) {
	marker := balanceGuardMarker{
		State:                  balanceStateExhausted,
		ExhaustedAt:            time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
		DisabledByBalanceGuard: true,
	}
	value := balanceGuardMarkerValue(marker)
	if value["state"] != balanceStateExhausted {
		t.Errorf("state = %v, want %q", value["state"], balanceStateExhausted)
	}
	if value["disabled"] != true {
		t.Errorf("disabled = %v, want true", value["disabled"])
	}
	if _, ok := value["exhausted_at"]; !ok {
		t.Error("exhausted_at is missing")
	}
}

// TestBalanceGuardMarkerValueOmitsZeroTimestamp 验证恢复态不带耗尽时刻。
func TestBalanceGuardMarkerValueOmitsZeroTimestamp(t *testing.T) {
	value := balanceGuardMarkerValue(balanceGuardMarker{State: balanceStateAvailable})
	if _, ok := value["exhausted_at"]; ok {
		t.Errorf("exhausted_at must be omitted for the available state: %v", value)
	}
}

// TestBalanceNoteCarriesFingerprint 验证备注文案带归属指纹。
//
// 宿主可能裁剪自有顶层键，note 在白名单内，归属判定不能只靠自有键。
func TestBalanceNoteCarriesFingerprint(t *testing.T) {
	if balanceNote(true) == balanceNote(false) {
		t.Error("the disable and restore notes must differ")
	}
	if balanceNote(true) == "" {
		t.Error("the disable note must not be empty")
	}
}

// TestBalanceGuardMarkerValueIsJSONSerializable 验证指纹可序列化。
func TestBalanceGuardMarkerValueIsJSONSerializable(t *testing.T) {
	if _, err := json.Marshal(balanceGuardMarkerValue(balanceGuardMarker{})); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}
