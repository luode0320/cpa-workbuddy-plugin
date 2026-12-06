// executor_test.go covers request preparation: protocol selection, URL shape,
// and the thinking-control rewrites. A wrong URL or a malformed thinking block
// is rejected by upstream with an opaque 4xx, so each rule is pinned here.
package main

import (
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func TestBuildUpstreamEndpointURL(t *testing.T) {
	base := "https://opencode.ai/inference/go"
	cases := []struct {
		proto  wireProtocol
		model  string
		stream bool
		want   string
	}{
		{wireProtocolChatCompletions, "glm-5.3", false, base + "/openai/v1/chat/completions"},
		{wireProtocolResponses, "gpt-6-luna", false, base + "/openai/v1/responses"},
		{wireProtocolAnthropic, "claude-haiku-5-5", false, base + "/anthropic/v1/messages"},
		{wireProtocolGemini, "gemini-4-argon", false, base + "/google/v1beta/models/gemini-4-argon:generateContent"},
		{wireProtocolGemini, "gemini-4-argon", true, base + "/google/v1beta/models/gemini-4-argon:streamGenerateContent?alt=sse"},
	}
	for _, c := range cases {
		if got := buildUpstreamEndpointURL(base, c.proto, c.model, c.stream); got != c.want {
			t.Errorf("buildUpstreamEndpointURL(%q,%q,stream=%v) = %q, want %q",
				c.proto, c.model, c.stream, got, c.want)
		}
	}
}

func TestFinalizeWirePayloadChat(t *testing.T) {
	spec := lookupModelSpec("glm-5.3")
	out := finalizeWirePayload([]byte(`{"model":"x","messages":[]}`), spec, "glm-5.3", "", false, false)
	if got := gjson.GetBytes(out, "model").String(); got != "glm-5.3" {
		t.Fatalf("model not pinned: %q", got)
	}
	if gjson.GetBytes(out, "stream").Bool() {
		t.Fatal("stream must be false for the non-stream path")
	}
	if gjson.GetBytes(out, "stream_options").Exists() {
		t.Fatal("stream_options must be stripped on the non-stream path")
	}
}

func TestFinalizeWirePayloadChatStreamSetsUsage(t *testing.T) {
	spec := lookupModelSpec("glm-5.3")
	out := finalizeWirePayload([]byte(`{"model":"x"}`), spec, "glm-5.3", "", false, true)
	if !gjson.GetBytes(out, "stream").Bool() {
		t.Fatal("stream must be true on the streaming path")
	}
	if !gjson.GetBytes(out, "stream_options.include_usage").Bool() {
		t.Fatal("include_usage must be set so usage is observable")
	}
}

func TestFinalizeWirePayloadResponsesStripsStatefulFields(t *testing.T) {
	spec := lookupModelSpec("gpt-6-luna")
	in := []byte(`{"model":"x","previous_response_id":"r1","prompt_cache_retention":"24h"}`)
	out := finalizeWirePayload(in, spec, "gpt-6-luna", "", false, false)
	if gjson.GetBytes(out, "previous_response_id").Exists() {
		t.Fatal("previous_response_id must be stripped")
	}
	if gjson.GetBytes(out, "prompt_cache_retention").Exists() {
		t.Fatal("prompt_cache_retention must be stripped")
	}
}

func TestFinalizeWirePayloadAnthropicInjectsMaxTokens(t *testing.T) {
	spec := lookupModelSpec("claude-haiku-5-5")
	out := finalizeWirePayload([]byte(`{"model":"x","messages":[]}`), spec, "claude-haiku-5-5", "", false, false)
	if got := gjson.GetBytes(out, "max_tokens").Int(); got <= 0 {
		t.Fatalf("max_tokens must be injected, got %d", got)
	}
}

func TestFinalizeWirePayloadGeminiDropsModel(t *testing.T) {
	spec := lookupModelSpec("gemini-4-argon")
	out := finalizeWirePayload([]byte(`{"model":"x","contents":[]}`), spec, "gemini-4-argon", "", false, false)
	if gjson.GetBytes(out, "model").Exists() {
		t.Fatal("gemini takes the model from the path; body model must be dropped")
	}
}

func TestApplyChatThinkingSuffix(t *testing.T) {
	spec := lookupModelSpec("glm-5.3") // levels: low, high, max
	out := applyChatThinkingSuffix([]byte(`{}`), spec, "high")
	if got := gjson.GetBytes(out, "reasoning_effort").String(); got != "high" {
		t.Fatalf("high must pass through, got %q", got)
	}
	// "medium" is unsupported for this model and must snap to a supported level.
	out = applyChatThinkingSuffix([]byte(`{}`), spec, "medium")
	got := gjson.GetBytes(out, "reasoning_effort").String()
	if got != "low" && got != "high" {
		t.Fatalf("unsupported level must snap to a supported one, got %q", got)
	}
}

func TestApplyChatThinkingSuffixDisable(t *testing.T) {
	spec := lookupModelSpec("glm-5.3")
	out := applyChatThinkingSuffix([]byte(`{"reasoning_effort":"high"}`), spec, "none")
	if gjson.GetBytes(out, "reasoning_effort").Exists() {
		t.Fatal("disable must delete reasoning_effort when 'none' is unsupported")
	}
}

func TestApplyAnthropicThinkingSuffixRaisesMaxTokens(t *testing.T) {
	spec := lookupModelSpec("claude-haiku-5-5")
	out := applyAnthropicThinkingSuffix([]byte(`{"max_tokens":1024}`), spec, "high")
	budget := gjson.GetBytes(out, "thinking.budget_tokens").Int()
	maxTok := gjson.GetBytes(out, "max_tokens").Int()
	if gjson.GetBytes(out, "thinking.type").String() != "enabled" {
		t.Fatal("thinking must be enabled")
	}
	if budget <= 0 {
		t.Fatalf("budget must be positive, got %d", budget)
	}
	if maxTok <= budget {
		t.Fatalf("max_tokens (%d) must exceed budget (%d)", maxTok, budget)
	}
}

func TestApplyAnthropicThinkingSuffixRespectsMaxBudget(t *testing.T) {
	spec := lookupModelSpec("qwen3.7-max") // MaxBudget 262144
	out := applyAnthropicThinkingSuffix([]byte(`{}`), spec, "max")
	budget := gjson.GetBytes(out, "thinking.budget_tokens").Int()
	if budget > int64(spec.MaxBudget) {
		t.Fatalf("budget %d exceeds model MaxBudget %d", budget, spec.MaxBudget)
	}
}

func TestApplyGeminiThinkingSuffix(t *testing.T) {
	spec := lookupModelSpec("gemini-4-argon")
	for in, want := range map[string]string{"low": "LOW", "high": "HIGH", "minimal": "LOW"} {
		out := applyGeminiThinkingSuffix([]byte(`{}`), spec, in)
		if got := gjson.GetBytes(out, "generationConfig.thinkingConfig.thinkingLevel").String(); got != want {
			t.Errorf("suffix %q mapped to %q, want %q", in, got, want)
		}
	}
	out := applyGeminiThinkingSuffix([]byte(`{}`), spec, "none")
	if got := gjson.GetBytes(out, "generationConfig.thinkingConfig.thinkingBudget").Int(); got != 0 {
		t.Fatalf("disable must set thinkingBudget 0, got %d", got)
	}
}

func TestClampSupportedLevelEmptyListPassesThrough(t *testing.T) {
	if got := clampSupportedLevel("medium", nil); got != "medium" {
		t.Fatalf("no constraint must pass the request through, got %q", got)
	}
}

func TestNormalizeTranslatorFormat(t *testing.T) {
	cases := map[string]string{
		"openai":          "openai",
		"claude":          "claude",
		"anthropic":       "claude",
		"codex":           "openai-response",
		"responses":       "openai-response",
		"gemini":          "gemini",
		"google":          "gemini",
		"something-weird": "openai",
	}
	for in, want := range cases {
		if got := string(normalizeTranslatorFormat(in)); got != want {
			t.Errorf("normalizeTranslatorFormat(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrepareUpstreamRequestRequiresToken(t *testing.T) {
	resetCatalogForTest()
	req := rpcExecutorRequest{}
	req.Model = "glm-5.3"
	req.Format = "openai"
	req.Payload = []byte(`{"model":"glm-5.3","messages":[]}`)
	req.StorageJSON = []byte(`{"type":"opencode-go-provider"}`)

	_, err := prepareUpstreamRequest(req, false)
	if err == nil {
		t.Fatal("a credential without a token must be rejected before the network call")
	}
	se, ok := err.(interface{ StatusCode() int })
	if !ok || se.StatusCode() != 401 {
		t.Fatalf("expected a 401 status error, got %#v", err)
	}
}

func TestExtractUpstreamErrorMessage(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": "boom"}})
	if got := extractUpstreamErrorMessage(500, body); got != "boom" {
		t.Fatalf("nested error message not extracted: %q", got)
	}
	if got := extractUpstreamErrorMessage(502, []byte("raw text")); got != "raw text" {
		t.Fatalf("raw body fallback lost: %q", got)
	}
	if got := extractUpstreamErrorMessage(503, nil); got == "" {
		t.Fatal("empty body must still produce a message")
	}
}
