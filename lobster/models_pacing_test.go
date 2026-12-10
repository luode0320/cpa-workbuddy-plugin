package main

import (
	"testing"
	"time"
)

// resetModelDiscovery clears the per-account back-off bookkeeping.
func resetModelDiscovery(t *testing.T) {
	t.Helper()
	modelFailMu.Lock()
	modelFailUntil = map[string]time.Time{}
	modelFailCount = map[string]int{}
	modelFailMu.Unlock()
	modelCacheMu.Lock()
	modelCache = map[string]modelCacheEntry{}
	modelCacheMu.Unlock()
}

// A failing discovery must park the account instead of being retried by every
// caller: repeated credentialed catalog requests are what upstream flagged.
func TestModelDiscoveryBacksOffAfterFailure(t *testing.T) {
	resetModelDiscovery(t)
	key := "acct"

	if modelBackoffActive(key) {
		t.Fatal("a fresh account must not be parked")
	}
	first := noteModelFetchFailureWrap(key)
	if first <= 0 {
		t.Fatalf("first back-off = %v, want a positive wait", first)
	}
	if !modelBackoffActive(key) {
		t.Fatal("a failed discovery must park the account")
	}

	// A second failure doubles the wait, capped by the ceiling.
	second := noteModelFetchFailureWrap(key)
	if second < first {
		t.Fatalf("second back-off %v shorter than first %v", second, first)
	}
	if second > modelFailBackoffCeiling {
		t.Fatalf("back-off %v exceeds ceiling %v", second, modelFailBackoffCeiling)
	}

	clearModelFetchFailure(key)
	if modelBackoffActive(key) {
		t.Fatal("a successful discovery must clear the park")
	}
}

// The back-off must lapse on its own once the window passes.
func TestModelDiscoveryBackoffExpires(t *testing.T) {
	resetModelDiscovery(t)
	key := "acct"
	noteModelFetchFailureWrap(key)

	modelFailMu.Lock()
	modelFailUntil[key] = time.Now().Add(-time.Second)
	modelFailMu.Unlock()
	if modelBackoffActive(key) {
		t.Fatal("an elapsed back-off must not keep the account parked")
	}
}

// model_refresh_minutes: 0 pins the plugin to the static table, so no catalog
// request is ever made.
func TestModelRefreshWindowDisabledByZero(t *testing.T) {
	zero := 0
	setConfigForTest(t, featureConfig{ModelRefreshMin: &zero})
	if got := modelRefreshWindow(); got != 0 {
		t.Fatalf("model_refresh_minutes=0 must disable discovery, got %v", got)
	}
	// The historical default is kept when the key is absent.
	setConfigForTest(t, featureConfig{})
	if got := modelRefreshWindow(); got != modelCacheTTL {
		t.Fatalf("unset model_refresh_minutes = %v, want %v", got, modelCacheTTL)
	}
	// Sub-floor values are clamped rather than accepted.
	small := 1
	setConfigForTest(t, featureConfig{ModelRefreshMin: &small})
	if got := modelRefreshWindow(); got != modelRefreshFloor*time.Minute {
		t.Fatalf("sub-floor value = %v, want %v", got, modelRefreshFloor*time.Minute)
	}
}

// noteModelFetchFailureWrap keeps the test readable: it is noteModelFetchFailure
// with the counter bump, returning the scheduled wait.
func noteModelFetchFailureWrap(key string) time.Duration {
	return noteModelFetchFailure(key)
}
