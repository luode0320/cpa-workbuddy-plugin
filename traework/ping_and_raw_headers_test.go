package main

import (
	"testing"
	"time"
)

func TestActivePingConfigKnobs(t *testing.T) {
	cfgMu.Lock()
	orig := *traeCfg
	cfgMu.Unlock()
	defer func() {
		cfgMu.Lock()
		*traeCfg = orig
		cfgMu.Unlock()
		resetActivePingTimes()
	}()

	resetActivePingTimes()
	if !loadedConfig().ActivePingEnabled {
		t.Fatalf("expected ActivePingEnabled default true")
	}
	if got := activePingInterval(); got != defaultActivePingInterval {
		t.Fatalf("default interval got %v want %v", got, defaultActivePingInterval)
	}

	cfgMu.Lock()
	traeCfg.ActivePingEnabled = false
	cfgMu.Unlock()
	if shouldActivePing("acct-disabled") {
		t.Fatalf("expected shouldActivePing false when ActivePingEnabled=false")
	}

	cfgMu.Lock()
	traeCfg.ActivePingEnabled = true
	traeCfg.ActivePingIntervalMinutes = 720
	cfgMu.Unlock()
	if got := activePingInterval(); got != 720*time.Minute {
		t.Fatalf("custom interval got %v want 720m", got)
	}
	if !shouldActivePing("acct-custom") {
		t.Fatalf("expected first ping allowed when enabled")
	}
}

func TestRawChatHeadersRespectConfigOverrides(t *testing.T) {
	cfgMu.Lock()
	orig := *traeCfg
	cfgMu.Unlock()
	defer func() {
		cfgMu.Lock()
		*traeCfg = orig
		cfgMu.Unlock()
	}()

	cfgMu.Lock()
	traeCfg.RawIDEVersion = "3.5.0"
	traeCfg.RawIDEVersionCode = "20261229"
	cfgMu.Unlock()

	h := buildTraeRawChatHeaders(&traeAuth{Token: "tok", UserID: "u1"}, "chat_v3")
	if got := h.Get("x-ide-version"); got != "3.5.0" {
		t.Fatalf("x-ide-version got %q want 3.5.0", got)
	}
	if got := h.Get("x-ide-version-code"); got != "20261229" {
		t.Fatalf("x-ide-version-code got %q want 20261229", got)
	}
	if got := h.Get("x-app-version-code"); got != "20261229" {
		t.Fatalf("x-app-version-code got %q want 20261229", got)
	}
}
