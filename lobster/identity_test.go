package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// resetIdentityForTest points the state document at dir and clears both the
// persisted-path cache and the in-process identity cache so each test starts from
// a cold plugin process.
func resetIdentityForTest(t *testing.T, dir string) {
	t.Helper()
	stateDirOverride = dir
	installIdentityMu.Lock()
	installIdentityUUID, installIdentityKeyfrom = "", ""
	installIdentityMu.Unlock()
	statePathMu.Lock()
	statePathCache = ""
	statePathMu.Unlock()

	t.Cleanup(func() {
		stateDirOverride = ""
		installIdentityMu.Lock()
		installIdentityUUID, installIdentityKeyfrom = "", ""
		installIdentityMu.Unlock()
		statePathMu.Lock()
		statePathCache = ""
		statePathMu.Unlock()
	})
}

// The capability bundle is an attestation of the client build, captured verbatim
// from dist-electron/main.js of the official 2026.11.30 package. A single stale
// token is exactly the deviation this change removes.
func TestClientCapabilitiesMatchOfficialClient(t *testing.T) {
	want := "virtual-models-v1,kimi-k3-agentic-v1,thinking-level-control-v1," +
		"upstream-error-details-v1,context-window-selection-v1"
	if clientCapabilitiesHdr != want {
		t.Fatalf("capability bundle drifted from the captured client value:\n got %q\nwant %q", clientCapabilitiesHdr, want)
	}
	if n := len(splitNonEmpty(clientCapabilitiesHdr, ",")); n != 5 {
		t.Fatalf("expected 5 capabilities, got %d", n)
	}
}

// splitNonEmpty splits s on sep and drops empty segments.
func splitNonEmpty(s, sep string) []string {
	out := make([]string, 0, 4)
	cur := ""
	for _, r := range s {
		if string(r) == sep {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// The official client never sets a User-Agent, so Electron's default applies.
// We reproduce that shape from verifiable values instead of the old bare
// "LobsterAI/<version>" token, which no browser or Electron build ever sends.
func TestUserAgentShape(t *testing.T) {
	ua := featureConfig{}.userAgent()
	for _, want := range []string{
		"Mozilla/5.0",
		"AppleWebKit/537.36",
		"KHTML, like Gecko",
		"lobsterai/" + defaultClientVersion,
		"Chrome/" + defaultChromeVersion,
		"Safari/537.36",
	} {
		if !contains(ua, want) {
			t.Fatalf("user agent %q missing %q", ua, want)
		}
	}
	if contains(ua, "LobsterAI/") {
		t.Fatalf("bare client token should be gone, got %q", ua)
	}
}

// contains is a tiny substring helper kept local to avoid importing strings just
// for the assertion messages.
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestUserAgentOverrideWins(t *testing.T) {
	cfg := featureConfig{UserAgent: "custom-agent/1.0"}
	if got := cfg.userAgent(); got != "custom-agent/1.0" {
		t.Fatalf("override ignored: %q", got)
	}
}

func TestClientCapabilitiesOverrideWins(t *testing.T) {
	cfg := featureConfig{ClientCapabilities: "only-v1"}
	if got := cfg.clientCapabilities(); got != "only-v1" {
		t.Fatalf("override ignored: %q", got)
	}
}

// The install fingerprint must be created once and reused, mirroring the official
// client's getOrCreateInstallationId(). Rotating it per login is what makes a
// re-authorised account look like it switched machines.
func TestInstallationIdentityIsStable(t *testing.T) {
	dir := t.TempDir()
	resetIdentityForTest(t, dir)

	uuid1, kf1 := installationIdentity()
	if uuid1 == "" || kf1 == "" {
		t.Fatalf("identity not created: uuid=%q keyfrom=%q", uuid1, kf1)
	}

	uuid2, kf2 := installationIdentity()
	if uuid1 != uuid2 || kf1 != kf2 {
		t.Fatalf("identity rotated within one process: (%q,%q) -> (%q,%q)", uuid1, kf1, uuid2, kf2)
	}

	if _, err := os.Stat(filepath.Join(dir, stateFileName)); err != nil {
		t.Fatalf("identity was not persisted: %v", err)
	}
}

func TestInstallationIdentitySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	resetIdentityForTest(t, dir)

	uuid1, kf1 := installationIdentity()

	// Simulate a plugin reload: process-local cache is gone, disk is not.
	installIdentityMu.Lock()
	installIdentityUUID, installIdentityKeyfrom = "", ""
	installIdentityMu.Unlock()
	stateMu.Lock()
	st := readStateAt(filepath.Join(dir, stateFileName))
	stateMu.Unlock()
	if st.InstallationUUID != uuid1 {
		t.Fatalf("state document lost the identity: got %q want %q", st.InstallationUUID, uuid1)
	}

	uuid2, kf2 := installationIdentity()
	if uuid2 != uuid1 || kf2 != kf1 {
		t.Fatalf("identity changed after restart: (%q,%q) -> (%q,%q)", uuid1, kf1, uuid2, kf2)
	}
}

// A login that happens before any credential exists cannot persist; the value
// must still stay stable for the rest of the process instead of being regenerated.
func TestInstallationIdentityCachesWithoutStatePath(t *testing.T) {
	resetIdentityForTest(t, "")
	// No override and no credentials: stateFilePath() returns "" so nothing can
	// be written. Note: the host RPC fails in unit tests, which is the same
	// "unresolvable directory" branch.
	statePathMu.Lock()
	statePathCache = ""
	statePathMu.Unlock()

	uuid1, _ := installationIdentity()
	uuid2, _ := installationIdentity()
	if uuid1 == "" || uuid1 != uuid2 {
		t.Fatalf("identity must stay stable without a state path: %q -> %q", uuid1, uuid2)
	}
}

func TestTraceparentFormat(t *testing.T) {
	re := regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		v := newTraceparent()
		if !re.MatchString(v) {
			t.Fatalf("malformed traceparent: %q", v)
		}
		if seen[v] {
			t.Fatalf("traceparent repeated: %q", v)
		}
		seen[v] = true
	}
}

// authHeaders is the single place the client identity is applied. Lock the header
// set so a future refactor cannot silently drop the attestation.
func TestAuthHeadersCarryClientIdentity(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://example.invalid/api/chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(featureConfig{})
	c.authHeaders(req, &storedAuth{Auth: storedTokens{AccessToken: "tok"}})

	if got := req.Header.Get("X-LobsterAI-Client-Capabilities"); got != clientCapabilitiesHdr {
		t.Fatalf("capabilities header = %q", got)
	}
	if got := req.Header.Get("X-LobsterAI-Client-Version"); got != defaultClientVersion {
		t.Fatalf("version header = %q, want %q", got, defaultClientVersion)
	}
	if got := req.Header.Get("User-Agent"); !contains(got, "lobsterai/"+defaultClientVersion) {
		t.Fatalf("user agent header = %q", got)
	}
	if got := req.Header.Get("traceparent"); got == "" {
		t.Fatal("traceparent header missing")
	}
}
