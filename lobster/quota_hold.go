package main

import (
	"strings"
	"sync"
	"time"
)

// quotaHoldDuration parks a credential locally after the upstream reports an
// exhausted balance. The host cannot classify streamed errors (the v7 stream
// callbacks carry only a message, no HTTP status), so the first exhaustion on
// the async path would otherwise cool the credential for a single minute and
// invite one doomed upstream call every minute afterwards. Holding the balance
// locally lets the next request fail fast with a 402 envelope the host does
// honour.
const quotaHoldDuration = 30 * time.Minute

var (
	quotaHoldMu sync.Mutex
	quotaHold   = map[string]time.Time{}
)

// normalizeAccountKey lowercases and trims an account identifier so the same
// uid always addresses the same hold entry.
func normalizeAccountKey(uid string) string {
	return strings.ToLower(strings.TrimSpace(uid))
}

// holdQuota marks one account as credit-exhausted until the cooldown expires.
func holdQuota(uid string) {
	uid = normalizeAccountKey(uid)
	if uid == "" {
		return
	}
	quotaHoldMu.Lock()
	quotaHold[uid] = time.Now().Add(quotaHoldDuration)
	quotaHoldMu.Unlock()
}

// quotaHeld reports whether the account is still inside a local quota hold.
func quotaHeld(uid string) bool {
	uid = normalizeAccountKey(uid)
	if uid == "" {
		return false
	}
	quotaHoldMu.Lock()
	defer quotaHoldMu.Unlock()
	until, ok := quotaHold[uid]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(quotaHold, uid)
		return false
	}
	return true
}

// clearQuotaHold lifts the hold after a successful check-in refills credits.
func clearQuotaHold(uid string) {
	uid = normalizeAccountKey(uid)
	if uid == "" {
		return
	}
	quotaHoldMu.Lock()
	delete(quotaHold, uid)
	quotaHoldMu.Unlock()
}

// quotaHoldSnapshot reports the remaining hold per account for the dashboard.
func quotaHoldSnapshot() map[string]time.Time {
	now := time.Now()
	quotaHoldMu.Lock()
	defer quotaHoldMu.Unlock()
	out := make(map[string]time.Time, len(quotaHold))
	for uid, until := range quotaHold {
		if until.After(now) {
			out[uid] = until
			continue
		}
		delete(quotaHold, uid)
	}
	return out
}

// observeUpstreamError records per-account consequences of an upstream failure.
// Keeping the two diagnoses together prevents a future caller from handling the
// model-denied case and forgetting the quota hold.
func observeUpstreamError(uid, model string, err error) {
	if err == nil {
		return
	}
	if isModelDeniedError(err) {
		noteModelDenied(uid, model)
	}
	if isQuotaError(err) {
		holdQuota(uid)
	}
	// A suspension is recorded here so every caller that already reports
	// upstream failures (executor, stream pump, probe) parks the account
	// without each site having to repeat the detection.
	if until, ok := isAccountSuspended(err); ok {
		accountSuspensions.suspend(uid, until, err.Error())
	}
}
