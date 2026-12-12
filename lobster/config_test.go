package main

import (
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := defaultFeatureConfig()
	if cfg.upstreamBase() != defaultUpstreamBase {
		t.Fatalf("upstream = %q", cfg.upstreamBase())
	}
	if !cfg.forceStream() {
		t.Fatal("force_stream must default to true")
	}
	if !cfg.checkinAuto() {
		t.Fatal("checkin_auto must default to true")
	}
	if cfg.callbackBindHost() != "127.0.0.1" {
		t.Fatalf("callback bind host = %q", cfg.callbackBindHost())
	}
	if cfg.callbackPort() != 0 {
		t.Fatalf("callback port = %d, want 0 (random)", cfg.callbackPort())
	}
	if cfg.checkinIntervalMinutes() != 480 {
		t.Fatalf("checkin interval = %d", cfg.checkinIntervalMinutes())
	}
}

func TestLoadConfigCallbackAndAliases(t *testing.T) {
	// loadConfig mutates the package-level active config; restore it so test
	// order cannot leak settings into the other cases.
	prev := currentConfig()
	defer func() {
		cfgMu.Lock()
		activeCfg = prev
		cfgMu.Unlock()
	}()

	raw := []byte(`
upstream_base: https://example.test/
client_version: "2027.1.1"
force_stream: false
callback_port: 18093
callback_bind_host: 0.0.0.0
alias_models: [deepseek-v4-pro]
alias_prefix: lobster-
exclude_models: [glm-5.3-flash, "kimi-*"]
checkin_auto: false
checkin_interval_minutes: 1
quota_refresh_minutes: 0
`)
	loadConfig(raw)
	cfg := currentConfig()
	if cfg.upstreamBase() != "https://example.test" {
		t.Fatalf("trailing slash not trimmed: %q", cfg.upstreamBase())
	}
	if cfg.callbackPort() != 18093 || cfg.callbackBindHost() != "0.0.0.0" {
		t.Fatalf("callback = %s:%d", cfg.callbackBindHost(), cfg.callbackPort())
	}
	if cfg.checkinIntervalMinutes() != 5 {
		t.Fatalf("interval floor = %d, want 5", cfg.checkinIntervalMinutes())
	}
	if cfg.quotaRefreshMinutes() != 0 {
		t.Fatalf("quota refresh = %d, want 0 (disabled)", cfg.quotaRefreshMinutes())
	}
	if !modelExcluded("glm-5.3-flash") || !modelExcluded("kimi-k2.7-code") {
		t.Fatal("exclude_models rules not honoured")
	}
	if modelExcluded("deepseek-v4-pro") {
		t.Fatal("unrelated model wrongly excluded")
	}
	if aliasFor("deepseek-v4-pro") != "lobster-deepseek-v4-pro" {
		t.Fatalf("alias = %q", aliasFor("deepseek-v4-pro"))
	}
	if resolveUpstreamModel("lobster-deepseek-v4-pro") != "deepseek-v4-pro" {
		t.Fatal("alias did not resolve back")
	}
}

func TestInvalidCallbackPortFallsBackToRandom(t *testing.T) {
	cfg := featureConfig{CallbackPort: 70000}
	if cfg.callbackPort() != 0 {
		t.Fatalf("out-of-range port = %d, want 0", cfg.callbackPort())
	}
	cfg = featureConfig{CallbackPort: -1}
	if cfg.callbackPort() != 0 {
		t.Fatalf("negative port = %d, want 0", cfg.callbackPort())
	}
}
