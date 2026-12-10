package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

// The default outbound User-Agent is empty: no synthesised Electron string.
//
// An earlier build assembled "Mozilla/5.0 ... lobsterai/<ver> Chrome/<chromium>
// Safari/537.36" and left the Electron token out because it could not be
// verified. That string is something neither a browser nor Electron ever emits,
// so it identified the caller more loudly than sending nothing. The header is
// only sent when a captured value is pinned through user_agent.
func TestUserAgentDefaultsToNothing(t *testing.T) {
	if ua := (featureConfig{}).userAgent(); ua != "" {
		t.Fatalf("default user agent must be empty, got %q", ua)
	}
	pinned := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) captured"
	if ua := (featureConfig{UserAgent: pinned}).userAgent(); ua != pinned {
		t.Fatalf("user_agent override ignored: got %q want %q", ua, pinned)
	}
	// The legacy synthesised shape must stay absent from production paths: the
	// constant only survives so this guard can name it.
	if strings.Contains((featureConfig{}).userAgent(), legacyDefaultChromeVersion) {
		t.Fatal("legacy Chromium build still reaches the wire")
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
	// No synthesised User-Agent is sent by default (see
	// TestUserAgentDefaultsToNothing); the header only appears when user_agent
	// pins a captured value.
	if _, present := req.Header["User-Agent"]; present {
		t.Fatalf("user agent must not be set by default, got %q", req.Header.Get("User-Agent"))
	}
	if got := req.Header.Get("traceparent"); got == "" {
		t.Fatal("traceparent header missing")
	}
}
