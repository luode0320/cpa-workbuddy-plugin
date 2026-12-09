package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// resetRuntimeState clears every in-memory structure that applyPersistedState
// hydrates, so a test observes exactly what the file can restore.
func resetRuntimeState(t *testing.T) {
	t.Helper()
	stateMu.Lock()
	stateDirOverride = t.TempDir()
	statePathCache = ""
	stateMu.Unlock()

	checkinGuardMu.Lock()
	checkinGuard = map[string]checkinGuardEntry{}
	guardHydrated = false
	checkinGuardMu.Unlock()

	autoCheckinMu.Lock()
	autoCheckinStatus = autoCheckinState{Enabled: true}
	autoCheckinMu.Unlock()

	cfgMu.Lock()
	activeCfg = defaultFeatureConfig()
	cfgMu.Unlock()

	quotaHoldMu.Lock()
	quotaHold = map[string]time.Time{}
	quotaHoldMu.Unlock()
}

func TestStateRoundTripRestoresCheckinGuard(t *testing.T) {
	resetRuntimeState(t)
	today := time.Now().Format("2006-01-02")

	recordCheckinOutcome("auth-1", time.Now(), "ok", "")
	persistRuntimeState()

	// Simulate a plugin reload: memory is empty, disk is not.
	checkinGuardMu.Lock()
	checkinGuard = map[string]checkinGuardEntry{}
	guardHydrated = false
	checkinGuardMu.Unlock()

	applyPersistedState()

	status := checkinStatusFor("auth-1")
	if status["today_checked_in"] != true {
		t.Fatalf("today_checked_in = %v, want true (day %s)", status["today_checked_in"], today)
	}
	if status["last_status"] != "ok" {
		t.Fatalf("last_status = %v, want ok", status["last_status"])
	}
}

func TestStatePersistsManualCheckinToggle(t *testing.T) {
	resetRuntimeState(t)

	setCheckinAuto(false)
	if currentConfig().checkinAuto() {
		t.Fatal("in-memory switch must be off")
	}

	// Simulate reconfigure: config.yaml says true, the panel said false.
	cfgMu.Lock()
	activeCfg = featureConfig{CheckinAuto: boolPtr(true)}
	cfgMu.Unlock()
	applyPersistedState()

	if currentConfig().checkinAuto() {
		t.Fatal("persisted toggle must win over config.yaml after reconfigure")
	}
}

func TestBackgroundSaveKeepsExplicitToggle(t *testing.T) {
	resetRuntimeState(t)

	setCheckinAuto(false)
	persistRuntimeState()

	st, _ := loadState()
	if st.CheckinAuto == nil || *st.CheckinAuto {
		t.Fatalf("background save must keep checkin_auto=false, got %v", st.CheckinAuto)
	}
}

func TestCorruptStateDegradesToEmpty(t *testing.T) {
	resetRuntimeState(t)
	path := stateFilePath()
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}

	if st, _ := loadState(); len(st.Checkin) != 0 || st.CheckinAuto != nil {
		t.Fatalf("corrupt state must degrade to empty, got %+v", st)
	}
	applyPersistedState()
	if !currentConfig().checkinAuto() {
		t.Fatal("missing state must leave the config default in place")
	}
}

func TestStateFileIsNotAJSONCredential(t *testing.T) {
	if filepath.Ext(stateFileName) == ".json" {
		t.Fatalf("state file %q would be picked up by the host auth watcher", stateFileName)
	}
}
