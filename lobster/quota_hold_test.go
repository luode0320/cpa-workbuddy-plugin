package main

import (
	"testing"
	"time"
)

func resetQuotaHold(t *testing.T) {
	t.Helper()
	quotaHoldMu.Lock()
	quotaHold = map[string]time.Time{}
	quotaHoldMu.Unlock()
}

func TestQuotaHoldLifecycle(t *testing.T) {
	resetQuotaHold(t)

	if quotaHeld("uid-1") {
		t.Fatal("account must not be held before any failure")
	}
	holdQuota(" UID-1 ")
	if !quotaHeld("uid-1") {
		t.Fatal("hold must be keyed case-insensitively")
	}
	clearQuotaHold("uid-1")
	if quotaHeld("uid-1") {
		t.Fatal("clearQuotaHold must lift the hold")
	}
}

func TestQuotaHoldExpires(t *testing.T) {
	resetQuotaHold(t)
	quotaHoldMu.Lock()
	quotaHold["uid-2"] = time.Now().Add(-time.Second)
	quotaHoldMu.Unlock()

	if quotaHeld("uid-2") {
		t.Fatal("expired hold must not block the account")
	}
	if _, ok := quotaHoldSnapshot()["uid-2"]; ok {
		t.Fatal("expired hold must be pruned from the snapshot")
	}
}

func TestObserveUpstreamErrorHoldsOnQuota(t *testing.T) {
	resetQuotaHold(t)

	observeUpstreamError("uid-3", "deepseek-v4-pro", &apiError{Code: 40201, Message: "免费额度已用完"})
	if !quotaHeld("uid-3") {
		t.Fatal("40201 must hold the account")
	}

	resetQuotaHold(t)
	observeUpstreamError("uid-4", "deepseek-v4-pro", &apiError{Code: 40301, Message: "模型不可见"})
	if quotaHeld("uid-4") {
		t.Fatal("model-denied must not be treated as quota")
	}
	if !isModelDenied("uid-4", "deepseek-v4-pro") {
		t.Fatal("model-denied must still be recorded")
	}
}
