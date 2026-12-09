package main

import (
	"strings"
	"testing"
	"time"
)

// newTestAuth builds a credential with a realistic ~30 day upstream lifetime.
func newTestAuth(uid string, expiresIn time.Duration, refreshToken string) *storedAuth {
	return &storedAuth{
		Auth: storedTokens{
			AccessToken:  "access-" + uid,
			RefreshToken: refreshToken,
			ExpiresAt:    time.Now().Add(expiresIn).Unix(),
		},
		Account: storedAccount{UID: uid, Nickname: "龙虾"},
	}
}

// The host's auto-refresh loop only queues a credential when it can resolve a
// trigger: NextRefreshAfter -> Runtime evaluator -> refresh_interval_seconds ->
// ProviderRefreshLead. Lobster has no factory in refreshLeadFactories and no
// evaluator, so this key is the sole reason a renewal ever happens. Dropping it
// silently regresses to "renew only when a human clicks refresh".
func TestToAuthDataCarriesRefreshInterval(t *testing.T) {
	prev := currentConfig()
	defer func() {
		cfgMu.Lock()
		activeCfg = prev
		cfgMu.Unlock()
	}()

	sa := newTestAuth("r1", 30*24*time.Hour, "refresh-r1")
	data := toAuthData(sa)

	raw, ok := data.Metadata["refresh_interval_seconds"]
	if !ok {
		t.Fatal("metadata missing refresh_interval_seconds: host would never schedule a renewal")
	}
	seconds, okCast := raw.(int)
	if !okCast {
		t.Fatalf("refresh_interval_seconds must be int seconds, got %T", raw)
	}
	if seconds != defaultRefreshIntervalSecs {
		t.Fatalf("refresh_interval_seconds = %d, want %d", seconds, defaultRefreshIntervalSecs)
	}
	if seconds >= int((30*24*time.Hour)/time.Second) {
		t.Fatalf("interval %ds must stay well below the ~30 day token lifetime", seconds)
	}
}

// authHasRefreshCredential reads these two metadata keys. Without them the 401
// fallback refresh (tryRefreshAfterUnauthorized) short-circuits and a rejected
// access token can never recover without manual intervention.
func TestToAuthDataCarriesRefreshCredential(t *testing.T) {
	sa := newTestAuth("r2", 30*24*time.Hour, "refresh-r2")
	data := toAuthData(sa)

	if got := data.Metadata["access_token"]; got != "access-r2" {
		t.Fatalf("access_token = %v, want the live token", got)
	}
	if got := data.Metadata["refresh_token"]; got != "refresh-r2" {
		t.Fatalf("refresh_token = %v, want the live refresh token", got)
	}
	exp, ok := data.Metadata["expires_at"].(int64)
	if !ok {
		t.Fatalf("expires_at must be int64 unix seconds, got %T", data.Metadata["expires_at"])
	}
	if exp != sa.Auth.ExpiresAt {
		t.Fatalf("expires_at = %d, want %d", exp, sa.Auth.ExpiresAt)
	}
}

// A credential with no refresh token must stay parked: advertising an interval
// would make the host schedule a renewal whose RefreshAuth can only fail.
func TestToAuthDataOmitsIntervalWithoutRefreshToken(t *testing.T) {
	sa := newTestAuth("r3", 30*24*time.Hour, "")
	data := toAuthData(sa)

	if _, exists := data.Metadata["refresh_interval_seconds"]; exists {
		t.Fatal("refresh_interval_seconds must not be advertised for a non-renewable credential")
	}
	if _, exists := data.Metadata["refresh_token"]; exists {
		t.Fatal("refresh_token must be omitted when empty")
	}
	if data.NextRefreshAfter.Before(time.Now().Add(20 * 24 * time.Hour)) {
		t.Fatalf("non-renewable credential must be parked far out, got %v", data.NextRefreshAfter)
	}
}

// The first check must not wait for expiresAt-skew (~29.99 days out): that would
// leave exactly one renewal attempt at the very end of the token lifetime.
func TestNextRefreshAfterStartsCadenceImmediately(t *testing.T) {
	sa := newTestAuth("r4", 30*24*time.Hour, "refresh-r4")
	due := nextRefreshAfter(sa)

	want := time.Now().Add(time.Duration(defaultRefreshIntervalSecs) * time.Second)
	if diff := due.Sub(want); diff > time.Minute || diff < -time.Minute {
		t.Fatalf("nextRefreshAfter = %v, want ~%v (one interval ahead)", due, want)
	}
	if !due.Before(time.Unix(sa.Auth.ExpiresAt, 0)) {
		t.Fatal("first refresh check must land before the access token expires")
	}
}

// When the token is already inside the skew window the cadence must not push the
// first check past expiry, otherwise the credential dies before it is renewed.
func TestNextRefreshAfterNeverPassesExpiry(t *testing.T) {
	sa := newTestAuth("r5", 5*time.Minute, "refresh-r5")
	due := nextRefreshAfter(sa)

	if after := time.Unix(sa.Auth.ExpiresAt, 0).Add(-refreshSkew); due.After(after) {
		t.Fatalf("nextRefreshAfter = %v must not pass the last-chance point %v", due, after)
	}
}

func TestRefreshIntervalConfigClampsAndOverrides(t *testing.T) {
	prev := currentConfig()
	defer func() {
		cfgMu.Lock()
		activeCfg = prev
		cfgMu.Unlock()
	}()

	loadConfig([]byte("refresh_interval_seconds: 7200\n"))
	if got := currentConfig().refreshIntervalSeconds(); got != 7200 {
		t.Fatalf("configured interval = %d, want 7200", got)
	}

	loadConfig([]byte("refresh_interval_seconds: 1\n"))
	if got := currentConfig().refreshIntervalSeconds(); got != minRefreshIntervalSecs {
		t.Fatalf("interval below floor = %d, want clamped to %d", got, minRefreshIntervalSecs)
	}
}

// The host reads these keys by name; a rename here is a silent scheduling
// regression that no compiler would catch.
func TestRefreshMetadataKeysMatchHostContract(t *testing.T) {
	sa := newTestAuth("r6", 30*24*time.Hour, "refresh-r6")
	data := toAuthData(sa)

	for _, key := range []string{"refresh_interval_seconds", "access_token", "refresh_token", "expires_at"} {
		if _, ok := data.Metadata[key]; !ok {
			t.Fatalf("metadata missing host contract key %q", key)
		}
	}
	if !strings.EqualFold(data.Provider, providerName) {
		t.Fatalf("provider = %q", data.Provider)
	}
}
