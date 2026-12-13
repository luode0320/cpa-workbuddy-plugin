package main

import (
	"encoding/json"
	"testing"
	"time"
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

// TestKeepaliveActiveIntervalBoundary locks the active-interval edge: exactly
// 8h since the last successful refresh must already be due.
func TestKeepaliveActiveIntervalBoundary(t *testing.T) {
	exp := time.Now().Add(28 * 24 * time.Hour).Unix()
	edge := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: time.Now().Add(-8 * time.Hour).Unix()}
	if !keepaliveDue(edge, time.Now()) {
		t.Fatal("8h since last refresh must be due for refresh")
	}
	just := &storedAuth{Auth: storedTokens{ExpiresAt: exp}, RefreshedAt: time.Now().Add(-7*time.Hour - 30*time.Minute).Unix()}
	if keepaliveDue(just, time.Now()) {
		t.Fatal("7.5h since last refresh must not be due for refresh")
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
