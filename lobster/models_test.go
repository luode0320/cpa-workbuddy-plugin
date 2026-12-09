package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The host builds its "excludable models" list and the global model registry from
// model.static, so a model missing here is unselectable in the management UI even
// though /v1/models serves it.
func TestStaticModelsCoverLiveCatalog(t *testing.T) {
	// Live catalog captured from GET /api/models/available on 2026-12-09.
	live := []string{
		"deepseek-flash", "deepseek-v4-pro", "deepseek-v4-flash",
		"deepseek-v4-flash-vision-exp",
		"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3",
		"qwen4-max", "qwen3.8-max", "qwen3.8-flash", "qwen3.8-omni-flash",
		"qwen3.7-max", "qwen3.7-plus",
		"kimi-k3.1-pro", "kimi-k3.1-pro-highspeed", "kimi-k3", "kimi-k2.8-preview",
		"glm-5.4", "glm-5.3", "glm-5.3-flash", "glm-5.3-flashx", "glm-5.2",
		"doubao-seed-2-1-pro-260915",
	}
	have := make(map[string]struct{}, len(staticModels))
	for _, m := range staticModels {
		have[strings.ToLower(m.modelID)] = struct{}{}
	}
	for _, id := range live {
		if _, ok := have[strings.ToLower(id)]; !ok {
			t.Errorf("static table missing live model %q — host will hide it from the excludable list", id)
		}
	}
}

// A retired model in the hardcoded table shows up as a phantom option in the
// panel, so the table must not drift ahead of the upstream.
func TestStaticModelsHasNoRetiredEntries(t *testing.T) {
	live := map[string]struct{}{}
	for _, id := range []string{
		"deepseek-flash", "deepseek-v4-pro", "deepseek-v4-flash",
		"deepseek-v4-flash-vision-exp",
		"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3",
		"qwen4-max", "qwen3.8-max", "qwen3.8-flash", "qwen3.8-omni-flash",
		"qwen3.7-max", "qwen3.7-plus",
		"kimi-k3.1-pro", "kimi-k3.1-pro-highspeed", "kimi-k3", "kimi-k2.8-preview",
		"glm-5.4", "glm-5.3", "glm-5.3-flash", "glm-5.3-flashx", "glm-5.2",
		"doubao-seed-2-1-pro-260915",
	} {
		live[strings.ToLower(id)] = struct{}{}
	}
	for _, m := range staticModels {
		if _, ok := live[strings.ToLower(m.modelID)]; !ok {
			t.Errorf("static table still lists retired model %q", m.modelID)
		}
	}
}

func TestStaticCatalogPrefersLiveCache(t *testing.T) {
	resetModelCacheForTest(t)
	// A live catalog must win over the hardcoded table.
	modelCacheMu.Lock()
	modelCache["uid-live"] = modelCacheEntry{
		models:    []modelSpec{{modelID: "live-only-model"}},
		fetchedAt: time.Now(),
	}
	modelCacheMu.Unlock()

	got := staticCatalog(context.Background())
	if len(got) != 1 || got[0].modelID != "live-only-model" {
		t.Fatalf("static catalog did not use the live cache: %+v", got)
	}
}

// An expired cache still beats the hardcoded table: a failed refresh must not
// shrink what the host advertises.
func TestStaticCatalogFallsBackToStaleCache(t *testing.T) {
	resetModelCacheForTest(t)
	modelCacheMu.Lock()
	modelCache["uid-stale"] = modelCacheEntry{
		models:    []modelSpec{{modelID: "stale-model"}},
		fetchedAt: time.Now().Add(-2 * modelCacheTTL),
	}
	modelCacheMu.Unlock()

	got := staticCatalog(context.Background())
	if len(got) != 1 || got[0].modelID != "stale-model" {
		t.Fatalf("static catalog ignored the stale cache: %+v", got)
	}
}

func TestStaticCatalogEmptyCacheFallsBackToTable(t *testing.T) {
	resetModelCacheForTest(t)
	got := staticCatalog(context.Background())
	if len(got) != len(staticModels) {
		t.Fatalf("want %d fallback models, got %d", len(staticModels), len(got))
	}
}

// resetModelCacheForTest isolates the package-global catalog cache between cases.
func resetModelCacheForTest(t *testing.T) {
	t.Helper()
	modelCacheMu.Lock()
	saved := modelCache
	modelCache = map[string]modelCacheEntry{}
	modelCacheMu.Unlock()
	t.Cleanup(func() {
		modelCacheMu.Lock()
		modelCache = saved
		modelCacheMu.Unlock()
	})
}
