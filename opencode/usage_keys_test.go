// usage_keys_test.go locks the two joins that decide whether the panel shows
// real money or a row of zeros:
//
//  1. telemetry keys credentials by file name, the panel asks by auth_index;
//  2. caps are per model, never summed into one account ceiling.
//
// Both failed silently in production — the panel rendered "$0.00 / $1110.00"
// while the console showed the true per-model spend.
package main

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

func stubHostAuthList(t *testing.T, entriesJSON string) {
	t.Helper()
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	hostCallHook = func(method string, _ any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.RawMessage(entriesJSON), nil
		case pluginabi.MethodHostAuthGet:
			// authListSnapshot backfills the credential body; the panel only needs
			// a parseable payload.
			return json.RawMessage(`{"auth_index":"7ee9d09062d15b19","json":{"type":"` + providerID + `","access_token":"tok","email":"me@example.com"}}`), nil
		case pluginabi.MethodHostLog:
			return json.RawMessage(`{}`), nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	}
}

// TestUsageJoinsAuthIndexToFileName is the regression test for "accounts=1 but
// spent_5h=0": the host hands the executor the credential file name, while every
// management query addresses the same credential by its opaque auth_index.
func TestUsageJoinsAuthIndexToFileName(t *testing.T) {
	resetUsageForTest()
	stubHostAuthList(t, `{"files":[
		{"auth_index":"7ee9d09062d15b19","name":"me@example.com","type":"`+providerID+`","provider":"`+providerID+`"}
	]}`)

	// Exactly what the executor reports: the auth file name, not the index.
	commitUsage("opencode-provider-me@example.com.json", "deepseek-v4.1-flash", openCodeUsageSample{
		Recorded:      true,
		BillingSource: "go",
		Allowance:     0.26,
		InputTokens:   120,
		OutputTokens:  40,
	})

	for _, key := range []string{"7ee9d09062d15b19", "opencode-provider-me@example.com.json", "me@example.com"} {
		totals := computeModelWindowTotals(key, time.Now().UTC())
		usage, ok := totals["deepseek-v4.1-flash"]
		if !ok {
			t.Fatalf("query by %q found no model; the join is broken again", key)
		}
		if usage.Requests != 1 {
			t.Errorf("query by %q: requests = %d, want 1", key, usage.Requests)
		}
		if usage.Allowance[0] != 0.26 {
			t.Errorf("query by %q: 5h allowance = %v, want 0.26", key, usage.Allowance[0])
		}
	}
}

// TestQuotaGroupsUsePerModelCaps pins the console-compatible shape: one group
// per model, each window capped at its share of that model's published cap.
func TestQuotaGroupsUsePerModelCaps(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	perModel := map[string]modelWindowUsage{
		"deepseek-v4.1-flash": {
			Allowance: [3]float64{0.26, 0.9, 2.2},
			Oldest:    [3]time.Time{now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Hour)},
			Requests:  2,
		},
		"not-in-the-price-list": {
			Allowance: [3]float64{1, 1, 1},
			Requests:  1,
		},
	}

	groups := buildModelQuotaGroups(perModel, "go", now)
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1 (unpriced models must not invent a cap)", len(groups))
	}
	g := groups[0]
	if g["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("group model = %v", g["model"])
	}
	windows := g["windows"].([]map[string]any)
	if len(windows) != 3 {
		t.Fatalf("windows = %d, want 3", len(windows))
	}
	wantCaps := []float64{20, 50, 100} // 20% / 50% / 100% of the $100 model cap
	for i, want := range wantCaps {
		if got := windows[i]["cap"].(float64); got != want {
			t.Errorf("window %d cap = %v, want %v", i, got, want)
		}
	}
	// Account level: the allowance is shared, so the panel reports one
	// percentage per window and no dollar ceiling.
	accountWindows := buildAccountWindows(perModel, "go", now)
	if _, hasCap := accountWindows[0]["cap"]; hasCap {
		t.Errorf("account window still reports a dollar cap; the allowance is shared across models")
	}
	if got := accountWindows[0]["used_pct"].(float64); got != 1.3 {
		t.Errorf("account 5h used_pct = %v, want 1.3 ($0.26 / $20 share)", got)
	}
}

// TestUsageStateSurvivesReload covers the deploy path: a hot reload wipes the
// in-process accumulator, which used to reset every window to $0.
func TestUsageStateSurvivesReload(t *testing.T) {
	resetUsageForTest()
	path := filepath.Join(t.TempDir(), "usage.json")
	usageStatePathOverride = path
	usagePersistenceEnabled = true
	t.Cleanup(func() { usagePersistenceEnabled = false })

	commitUsage("opencode-provider-me@example.com.json", "deepseek-v4.1-flash", openCodeUsageSample{
		Recorded:  true,
		Allowance: 1.25,
	})
	persistUsage(true)

	// Simulate the reload: memory is gone, only the file remains.
	usageMu.Lock()
	usageEvents = nil
	planByAuthID = make(map[string]string)
	usageMu.Unlock()
	usageStateOnce = sync.Once{}

	totals := computeModelWindowTotals("opencode-provider-me@example.com.json", time.Now().UTC())
	if got := totals["deepseek-v4.1-flash"].Allowance[0]; got != 1.25 {
		t.Fatalf("restored 5h allowance = %v, want 1.25 (state file was not reloaded)", got)
	}
}
