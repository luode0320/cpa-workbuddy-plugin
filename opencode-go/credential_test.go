// credential_test.go covers the credential projection rules. These are the
// invariants that break silently in production: a lost bearer token surfaces as
// a generic 401 long after import, and a missed refresh_token means the account
// dies at token expiry with no visible cause.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseStoredCredentialAcceptsCanonicalShape(t *testing.T) {
	raw := []byte(`{
		"type": "opencode-go-provider",
		"access_token": "at-123",
		"refresh_token": "rt-456",
		"email": "user@example.com",
		"org_id": "org-1",
		"org_name": "Acme",
		"expires_at_ms": 1800000000000
	}`)
	cred, ok := parseStoredCredential(raw)
	if !ok {
		t.Fatal("canonical credential rejected")
	}
	if cred.AccessToken != "at-123" || cred.RefreshToken != "rt-456" {
		t.Fatalf("token fields lost: %+v", cred)
	}
	if cred.OrgID != "org-1" || cred.OrgName != "Acme" {
		t.Fatalf("org fields lost: %+v", cred)
	}
	if cred.Type != providerID {
		t.Fatalf("type not normalised: %q", cred.Type)
	}
}

func TestParseStoredCredentialAcceptsOpenCodeCLIShape(t *testing.T) {
	// OpenCode CLI stores access/refresh under a metadata.server marker; without
	// this branch an operator's native credential is silently ignored.
	raw := []byte(`{
		"metadata": {"server": "https://opencode.ai/console"},
		"access": "at-cli",
		"refresh": "rt-cli"
	}`)
	cred, ok := parseStoredCredential(raw)
	if !ok {
		t.Fatal("OpenCode CLI credential rejected")
	}
	if cred.AccessToken != "at-cli" || cred.RefreshToken != "rt-cli" {
		t.Fatalf("CLI token fields lost: %+v", cred)
	}
}

func TestParseStoredCredentialRejectsForeignProvider(t *testing.T) {
	raw := []byte(`{"type": "workbuddy-provider", "access_token": "x"}`)
	if _, ok := parseStoredCredential(raw); ok {
		t.Fatal("foreign provider credential must not be claimed")
	}
}

func TestParseStoredCredentialRejectsTokenless(t *testing.T) {
	raw := []byte(`{"type": "opencode-go-provider", "email": "a@b.c"}`)
	if _, ok := parseStoredCredential(raw); ok {
		t.Fatal("credential without token or api_key must be rejected")
	}
}

func TestBuildAuthDataCarriesTokenAndSession(t *testing.T) {
	cred := storedCredential{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		ExpiresAtMs:  1800000000000,
		Email:        "u@example.com",
		OrgID:        "org-9",
	}
	auth := buildAuthDataFromCredential(cred, "", "")

	if auth.Attributes["api_key"] != "at-1" {
		t.Fatalf("api_key attribute must carry the bearer token, got %q", auth.Attributes["api_key"])
	}
	if auth.Attributes["header:x-opencode-org-id"] != "org-9" {
		t.Fatalf("org header attribute missing: %+v", auth.Attributes)
	}
	if auth.Attributes["header:x-opencode-session"] != currentConfig().SessionID {
		t.Fatalf("session header attribute missing: %+v", auth.Attributes)
	}
	if auth.Metadata["refresh_token"] != "rt-1" {
		t.Fatalf("metadata.refresh_token missing: %+v", auth.Metadata)
	}
	if auth.Provider != providerID {
		t.Fatalf("provider mismatch: %q", auth.Provider)
	}
	if !strings.HasPrefix(auth.FileName, opencodeGoAuthPrefix) {
		t.Fatalf("file name %q must use the %q prefix", auth.FileName, opencodeGoAuthPrefix)
	}
}

func TestBuildAuthDataOmitsRefreshTokenWhenAbsent(t *testing.T) {
	auth := buildAuthDataFromCredential(storedCredential{APIKey: "k-1"}, "", "")
	if _, exists := auth.Metadata["refresh_token"]; exists {
		t.Fatal("metadata.refresh_token must be absent for API-key credentials")
	}
	if auth.Attributes["api_key"] != "k-1" {
		t.Fatalf("api_key must fall back to the API key, got %q", auth.Attributes["api_key"])
	}
}

func TestBuildAuthDataStorageRoundTrips(t *testing.T) {
	cred := storedCredential{AccessToken: "at-2", Email: "r@example.com", OrgID: "o-2"}
	auth := buildAuthDataFromCredential(cred, "", "")

	var stored map[string]any
	if err := json.Unmarshal(auth.StorageJSON, &stored); err != nil {
		t.Fatalf("storage JSON is not valid JSON: %v", err)
	}
	reparsed, ok := parseStoredCredential(auth.StorageJSON)
	if !ok {
		t.Fatal("storage JSON written by buildAuthData must be re-parseable")
	}
	if reparsed.AccessToken != "at-2" || reparsed.Email != "r@example.com" {
		t.Fatalf("round trip lost fields: %+v", reparsed)
	}
}

func TestSanitizeFileNamePart(t *testing.T) {
	cases := map[string]string{
		"User@Example.COM": "user@example.com",
		"/../etc/passwd":   "etcpasswd",
		"":                 "account",
		"---":              "account",
	}
	for in, want := range cases {
		if got := sanitizeFileNamePart(in); got != want {
			t.Errorf("sanitizeFileNamePart(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtractAuthCredentialsPrefersStorage(t *testing.T) {
	storage := []byte(`{"type":"opencode-go-provider","access_token":"from-storage","org_id":"org-a"}`)
	token, org := extractAuthCredentials(storage, map[string]string{
		"api_key": "from-attrs",
		"org_id":  "org-b",
	})
	if token != "from-storage" || org != "org-a" {
		t.Fatalf("storage must win over attributes, got token=%q org=%q", token, org)
	}
}

func TestResolveSessionHeaderFallsBackToConfig(t *testing.T) {
	if got := resolveSessionHeader(nil, nil); got != currentConfig().SessionID {
		t.Fatalf("expected configured session id, got %q", got)
	}
}
