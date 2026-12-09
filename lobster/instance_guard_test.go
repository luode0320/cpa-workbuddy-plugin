package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

func resetInstanceGuard(t *testing.T) {
	t.Helper()
	instanceGuardOnce = sync.Once{}
	instanceGuardID = ""
	instanceMarkerOverride = filepath.Join(t.TempDir(), "lobster-instance")
}

func TestClaimWritesMarker(t *testing.T) {
	resetInstanceGuard(t)
	claimPluginInstance()

	raw, err := os.ReadFile(pluginInstancePath())
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if string(raw) != instanceGuardID {
		t.Fatalf("marker = %q, want %q", raw, instanceGuardID)
	}
	if pluginInstanceSuperseded() {
		t.Fatal("the claiming instance must not consider itself superseded")
	}
}

func TestLiveOwnerSupersedes(t *testing.T) {
	resetInstanceGuard(t)
	claimPluginInstance()

	// A different id with the current pid: alive, therefore a newer instance.
	other := "zzz-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(pluginInstancePath(), []byte(other), 0o644); err != nil {
		t.Fatalf("overwrite marker: %v", err)
	}
	if !pluginInstanceSuperseded() {
		t.Fatal("a live foreign marker must supersede this instance")
	}
	if !retireIfSuperseded("checkin") {
		t.Fatal("retireIfSuperseded must report the loop should stop")
	}
}

func TestOrphanMarkerIsTakenOver(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows process probing cannot distinguish an exited pid, so the
		// orphan path is not observable on that platform.
		t.Skip("windows cannot detect an exited pid")
	}
	resetInstanceGuard(t)

	if err := os.WriteFile(pluginInstancePath(), []byte("abc-999999"), 0o644); err != nil {
		t.Fatalf("seed orphan marker: %v", err)
	}
	if pluginInstanceSuperseded() {
		t.Fatal("an orphan marker must not block the loop")
	}
	raw, err := os.ReadFile(pluginInstancePath())
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if string(raw) != instanceGuardID {
		t.Fatalf("orphan marker was not taken over: %q", raw)
	}
}
