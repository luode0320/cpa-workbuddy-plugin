package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadHostCallbackFileConsumesOnce(t *testing.T) {
	dir := t.TempDir()
	state := "abc123"
	path := filepath.Join(dir, ".oauth-"+providerName+"-"+state+".oauth")
	payload, _ := json.Marshal(callbackFilePayload{Code: "the-code", State: state})
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	code, err, found := readHostCallbackFile(dir, state)
	if !found || err != nil || code != "the-code" {
		t.Fatalf("read = (%q,%v,%v)", code, err, found)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("callback file must be consumed (removed) after reading")
	}
	if _, _, foundAgain := readHostCallbackFile(dir, state); foundAgain {
		t.Fatal("consumed callback file must not be reported again")
	}
}

func TestReadHostCallbackFileSurfacesError(t *testing.T) {
	dir := t.TempDir()
	state := "err-state"
	payload, _ := json.Marshal(callbackFilePayload{Error: "access_denied"})
	path := filepath.Join(dir, ".oauth-"+providerName+"-"+state+".oauth")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err, found := readHostCallbackFile(dir, state)
	if !found || err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("error payload not surfaced: found=%v err=%v", found, err)
	}
}

func TestCallbackFileUsesProviderId(t *testing.T) {
	// The host writes .oauth-<provider>-<state>.oauth, so the filename must be
	// derived from the plugin id; a mismatch makes remote-browser login fail.
	if !strings.HasPrefix(".oauth-"+providerName+"-x.oauth", ".oauth-lobster-provider-") {
		t.Fatal("callback file must be namespaced by provider id")
	}
}

// A fixed callback port can only serve one login at a time. A second attempt has
// to take the port over: falling back to an ephemeral port yields a redirect_uri
// the operator's browser cannot reach, so login would silently break.
func TestClaimFixedCallbackPortSupersedesPendingSession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.NewServeMux()}
	go func() { _ = srv.Serve(ln) }()

	const state = "state-superseded"
	prev := &loginSession{state: state, port: port, listener: ln, server: srv}
	loginState.Store(state, prev)
	registerFixedCallbackPort(port, state)

	claimFixedCallbackPort(port)

	if _, found := loginState.Load(state); found {
		t.Fatal("superseded session still present in loginState")
	}
	if prev.listener != nil || prev.server != nil {
		t.Fatal("superseded session transport was not closed")
	}
	fixedCallbackPortMu.Lock()
	owner, stillOwner := fixedCallbackPortOwners[port]
	fixedCallbackPortMu.Unlock()
	if stillOwner {
		t.Fatalf("port still owned by %q after supersede", owner)
	}

	// The freed port must be immediately rebindable by the replacement login.
	ln2, errRebind := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if errRebind != nil {
		t.Fatalf("port not reusable after supersede: %v", errRebind)
	}
	_ = ln2.Close()
}

func TestReleaseFixedCallbackPortRespectsCurrentOwner(t *testing.T) {
	const port = 19093
	registerFixedCallbackPort(port, "new-state")

	// A superseded session torn down late must not evict its replacement.
	releaseFixedCallbackPort(port, "old-state")
	fixedCallbackPortMu.Lock()
	owner := fixedCallbackPortOwners[port]
	fixedCallbackPortMu.Unlock()
	if owner != "new-state" {
		t.Fatalf("stale release evicted current owner: got %q", owner)
	}

	releaseFixedCallbackPort(port, "new-state")
	fixedCallbackPortMu.Lock()
	_, found := fixedCallbackPortOwners[port]
	fixedCallbackPortMu.Unlock()
	if found {
		t.Fatal("matching release did not clear the port owner")
	}
}

func TestClaimFixedCallbackPortIgnoresZeroPort(t *testing.T) {
	// Random-port deployments must not touch the ownership table at all.
	registerFixedCallbackPort(0, "whatever")
	fixedCallbackPortMu.Lock()
	_, found := fixedCallbackPortOwners[0]
	fixedCallbackPortMu.Unlock()
	if found {
		t.Fatal("port 0 must never be tracked as a fixed port owner")
	}
	claimFixedCallbackPort(0) // must not panic or delete unrelated entries
}
