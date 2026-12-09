package main

import "testing"

// The upstream catalog can repeat an id. Twin rows in the picker and a doubly
// registered model in the host catalog are the observable symptoms, so the
// collapse must keep the first occurrence and preserve the rest of the order.
func TestDedupeSpecsKeepsFirstSeenOrder(t *testing.T) {
	in := []modelSpec{
		{modelID: "glm-4.3-flash", displayName: "GLM-4.3-Flash", contextLength: 1},
		{modelID: "deepseek-flash", displayName: "DeepSeek-V4.1-Flash", contextLength: 2},
		{modelID: "glm-4.3-flash", displayName: "GLM-4.3-Flash", contextLength: 9},
		{modelID: "qwen4-max", displayName: "Qwen4-Max", contextLength: 3},
		{modelID: "deepseek-flash", displayName: "DeepSeek-V4.1-Flash", contextLength: 8},
	}
	out := dedupeSpecs(in)
	if len(out) != 3 {
		t.Fatalf("want 3 unique specs, got %d: %+v", len(out), out)
	}
	wantOrder := []string{"glm-4.3-flash", "deepseek-flash", "qwen4-max"}
	for i, want := range wantOrder {
		if out[i].modelID != want {
			t.Fatalf("position %d: want %q, got %q", i, want, out[i].modelID)
		}
	}
	if out[0].contextLength != 1 {
		t.Fatalf("first occurrence must win, got contextLength=%d", out[0].contextLength)
	}
	if out[1].contextLength != 2 {
		t.Fatalf("first occurrence must win, got contextLength=%d", out[1].contextLength)
	}
}

func TestDedupeSpecsPassesThroughShortInput(t *testing.T) {
	if got := dedupeSpecs(nil); got != nil {
		t.Fatalf("nil input must stay nil, got %+v", got)
	}
	one := []modelSpec{{modelID: "deepseek-flash"}}
	if got := dedupeSpecs(one); len(got) != 1 || got[0].modelID != "deepseek-flash" {
		t.Fatalf("single spec must pass through unchanged, got %+v", got)
	}
}

func TestStaticModelsHaveNoDuplicates(t *testing.T) {
	// The static table feeds the host's excludable-model list, so a duplicate
	// entry there is just as visible as one from the live catalog.
	seen := make(map[string]int, len(staticModels))
	for _, m := range staticModels {
		seen[m.modelID]++
	}
	for id, n := range seen {
		if n > 1 {
			t.Fatalf("static model %q appears %d times", id, n)
		}
	}
	if len(staticModels) != len(seen) {
		t.Fatalf("static table dedupe mismatch: %d entries, %d unique", len(staticModels), len(seen))
	}
}
