package main

import (
	"encoding/json"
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
