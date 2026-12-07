// models_test.go guards the two model-layer invariants that cause
// account-wide outages when violated:
//   - an empty model list makes the host unregister every model of the auth;
//   - a wrong protocol routes the request to an endpoint the upstream rejects.
package main

import (
	"testing"
)

func resetCatalogForTest() {
	catalogMu.Lock()
	catalogByID = nil
	catalogInitialized = false
	enabledModelsByAuthID = make(map[string][]string)
	catalogMu.Unlock()
}

func TestCatalogStartsWithBuiltinEntries(t *testing.T) {
	resetCatalogForTest()
	infos := currentCatalogModelInfos()
	if len(infos) == 0 {
		t.Fatal("cold-start catalog must not be empty")
	}
	if len(infos) < 40 {
		t.Fatalf("expected the full builtin catalog, got %d entries", len(infos))
	}
}

func TestLookupModelSpecResolvesSuffixAndPrefixes(t *testing.T) {
	resetCatalogForTest()
	cases := []string{
		"glm-5.3",
		"glm-5.3(high)",
		"models/glm-5.3",
		"opencode-provider/glm-5.3",
	}
	for _, id := range cases {
		spec := lookupModelSpec(id)
		if spec.ID != "glm-5.3" {
			t.Errorf("lookupModelSpec(%q) resolved to %q", id, spec.ID)
		}
		if spec.Protocol != wireProtocolChatCompletions {
			t.Errorf("lookupModelSpec(%q) protocol = %q", id, spec.Protocol)
		}
	}
}

func TestLookupModelSpecProtocols(t *testing.T) {
	resetCatalogForTest()
	want := map[string]wireProtocol{
		"gpt-6-luna":       wireProtocolResponses,
		"claude-haiku-5-5": wireProtocolAnthropic,
		"gemini-4-argon":   wireProtocolGemini,
		"kimi-k3":          wireProtocolChatCompletions,
	}
	for id, protocol := range want {
		if got := lookupModelSpec(id).Protocol; got != protocol {
			t.Errorf("model %q protocol = %q, want %q", id, got, protocol)
		}
	}
}

func TestInferModelSpecUnknownModel(t *testing.T) {
	spec := inferModelSpec("brand-new-model")
	if spec.Protocol != wireProtocolChatCompletions {
		t.Fatalf("unknown model should default to chat completions, got %q", spec.Protocol)
	}
	if spec.ContextLen <= 0 || spec.MaxOutput <= 0 {
		t.Fatalf("inferred spec must carry positive limits: %+v", spec)
	}
}

func TestEnabledModelsForAuthFallsBackToCatalog(t *testing.T) {
	resetCatalogForTest()
	models, err := enabledModelsForAuth("never-seen-auth")
	if err != nil {
		t.Fatalf("missing per-auth shard must not error, got %v", err)
	}
	if len(models) == 0 {
		t.Fatal("fallback must return the catalog, never an empty list")
	}
}

func TestEnabledModelsForAuthUsesShard(t *testing.T) {
	resetCatalogForTest()
	catalogMu.Lock()
	enabledModelsByAuthID["auth-1"] = []string{"glm-5.3", "gpt-6-luna"}
	catalogMu.Unlock()

	models, err := enabledModelsForAuth("auth-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("expected the sharded list, got %v", models)
	}
}

func TestModelExcludedWildcardSemantics(t *testing.T) {
	cases := []struct {
		model    string
		patterns []string
		want     bool
	}{
		{"glm-5.3", []string{"glm-5.3"}, true},
		{"GLM-5.3", []string{"glm-5.3"}, true},
		{"glm-5.3-flash", []string{"glm-5.3"}, false},
		{"glm-5.3-flash", []string{"glm-*"}, true},
		{"glm-5.3-flash", []string{"*-flash"}, true},
		{"glm-5.3-flash", []string{"g*-flash"}, true},
		{"glm-5.3-flash", []string{"g*-pro"}, false},
		{"glm-5.3", []string{""}, false},
	}
	for _, c := range cases {
		if got := modelExcluded(c.model, c.patterns); got != c.want {
			t.Errorf("modelExcluded(%q, %v) = %v, want %v", c.model, c.patterns, got, c.want)
		}
	}
}

func TestSplitModelThinkingSuffix(t *testing.T) {
	base, suffix, has := splitModelThinkingSuffix("glm-5.3(high)")
	if base != "glm-5.3" || suffix != "high" || !has {
		t.Fatalf("got base=%q suffix=%q has=%v", base, suffix, has)
	}
	if _, _, has := splitModelThinkingSuffix("glm-5.3"); has {
		t.Fatal("model without a suffix must report has=false")
	}
}

// TestModelsViewScopesToAuth is the guard for the model-test dialog: offering a
// model the credential does not serve produces "unknown provider for model ..."
// from upstream, which reads like a broken plugin. An unscoped request must
// still return the full catalog so the catalog tab keeps working.
func TestModelsViewScopesToAuth(t *testing.T) {
	resetCatalogForTest()
	full := buildModelsView("")
	if full["auth_scoped"] != false {
		t.Fatalf("unscoped view must not claim auth_scoped, got %v", full["auth_scoped"])
	}
	allRows := full["models"].([]map[string]any)
	if len(allRows) < 2 {
		t.Fatalf("catalog too small to test scoping: %d", len(allRows))
	}
	keepA, _ := allRows[0]["id"].(string)
	keepB, _ := allRows[1]["id"].(string)

	catalogMu.Lock()
	enabledModelsByAuthID["auth-scoped"] = []string{keepA, keepB}
	catalogMu.Unlock()

	scoped := buildModelsView("auth-scoped")
	if scoped["auth_scoped"] != true {
		t.Fatalf("scoped view must report auth_scoped=true, got %v", scoped["auth_scoped"])
	}
	rows := scoped["models"].([]map[string]any)
	if len(rows) != 2 {
		t.Fatalf("scoped view returned %d models, want 2", len(rows))
	}
	seen := map[string]bool{}
	for _, row := range rows {
		id, _ := row["id"].(string)
		seen[id] = true
	}
	if !seen[keepA] || !seen[keepB] {
		t.Fatalf("scoped view dropped an enabled model: %v", seen)
	}
}
