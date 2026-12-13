package main

import (
	"encoding/json"
	"testing"
)

// 思考开关注入（2026-12-13）。
//
// 判据：上游只接受 thinking={"type":"enabled"}；客户端显式传入的 thinking
// 必须原样透传，不得覆盖；不支持思考的模型不得注入。

// TestInjectThinkingAddsEnabledSwitch 验证 thinking_mode=on 时支持思考的模型被注入开关。
//
// 默认策略是 auto（不注入）：上游自行决定是否思考，插件不强行加最重的推理开销。
func TestInjectThinkingAddsEnabledSwitch(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ThinkingMode: thinkingModeOn})
	obj := map[string]any{"model": "GLM-5.3"}
	if !injectThinking(obj, "GLM-5.3") {
		t.Fatal("injectThinking returned false for a thinking-capable model")
	}
	payload, ok := obj["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking is missing or wrong type: %v", obj["thinking"])
	}
	if payload["type"] != upstreamThinkingEnabled {
		t.Errorf("thinking.type = %v, want %v", payload["type"], upstreamThinkingEnabled)
	}
}

// TestInjectThinkingSkippedByDefault 验证默认不注入思考开关。
//
// 生产实测：上游在未声明 thinking 时自行决定，响应稳定且无思维链；
// 插件无条件注入 enabled 会让每个请求都背上最重的推理开销，
// 长上下文下首帧从十几秒拉到数十秒并大面积触发上游 502。
func TestInjectThinkingSkippedByDefault(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	obj := map[string]any{"model": "GLM-5.3"}
	if injectThinking(obj, "GLM-5.3") {
		t.Fatal("injectThinking must not inject under the default auto mode")
	}
	if _, exists := obj["thinking"]; exists {
		t.Errorf("thinking must not appear under the default auto mode: %v", obj)
	}
}

// TestThinkingPayloadHasOnlyTypeKey 验证思考开关对象只有 type 一个键。
//
// 上游对 thinking 对象是严格校验的：实测 disabled 返 403、auto 返 400，
// 多余字段同样可能触发拒绝。只断言 type 的值不够——
// 多塞一个键就能让请求体变形，而类型断言仍然通过。
func TestThinkingPayloadHasOnlyTypeKey(t *testing.T) {
	payload := thinkingPayload()
	if len(payload) != 1 {
		t.Errorf("thinking payload keys = %v, want exactly one key (type)", payload)
	}
	if _, ok := payload["type"]; !ok {
		t.Errorf("thinking payload = %v, want the type key", payload)
	}
}

// TestInjectThinkingKeepsClientProvidedValue 验证客户端显式值不被覆盖。
//
// 客户端可能显式关闭思考，插件不得改写它的意图。
func TestInjectThinkingKeepsClientProvidedValue(t *testing.T) {
	obj := map[string]any{"thinking": map[string]any{"type": "disabled"}}
	if injectThinking(obj, "GLM-5.3") {
		t.Fatal("injectThinking returned true, want false for an explicit client value")
	}
	payload, ok := obj["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking is not an object: %v", obj["thinking"])
	}
	if payload["type"] != "disabled" {
		t.Errorf("thinking.type = %v, want disabled (the client value must survive)", payload["type"])
	}
}

// TestInjectThinkingSkipsUnsupportedModel 验证不支持思考的模型不注入。
func TestInjectThinkingSkipsUnsupportedModel(t *testing.T) {
	obj := map[string]any{}
	if injectThinking(obj, "No-Such-Model") {
		t.Fatal("injectThinking returned true for an unknown model")
	}
	if _, exists := obj["thinking"]; exists {
		t.Errorf("thinking must not be injected for an unsupported model: %v", obj)
	}
}

// TestModelSupportsThinkingReadsStaticFallback 验证兜底清单可判定思考能力。
func TestModelSupportsThinkingReadsStaticFallback(t *testing.T) {
	for _, spec := range staticModels {
		if !modelSupportsThinking(spec.modelID) {
			t.Errorf("modelSupportsThinking(%s) = false, want true", spec.modelID)
		}
	}
	if modelSupportsThinking("") {
		t.Error("modelSupportsThinking(\"\") = true, want false")
	}
}

// TestPrepareModelPayloadInjectsThinking 验证共享准备层注入思考开关。
//
// 思考注入必须与角色归一化同层生效，流式与非流式才同时覆盖。
func TestPrepareModelPayloadInjectsThinking(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ThinkingMode: thinkingModeOn})
	raw := []byte(`{"model":"GLM-5.3","messages":[{"role":"user","content":"hi"}]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	payload, ok := obj["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking is missing: %v", obj)
	}
	if payload["type"] != upstreamThinkingEnabled {
		t.Errorf("thinking.type = %v, want %v", payload["type"], upstreamThinkingEnabled)
	}
}

// TestPrepareModelPayloadKeepsRoleNormalization 验证思考注入没有破坏角色归一化。
func TestPrepareModelPayloadKeepsRoleNormalization(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"developer","content":"sys"}]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	messages, ok := obj["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("messages missing: %v", obj)
	}
	first, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("messages[0] is not an object: %v", messages[0])
	}
	if first["role"] != "system" {
		t.Errorf("role = %v, want system (the 0.1.5 role fix must not regress)", first["role"])
	}
}

// TestPrepareModelPayloadKeepsClientThinking 验证准备层不改写客户端的思考取值。
func TestPrepareModelPayloadKeepsClientThinking(t *testing.T) {
	raw := []byte(`{"model":"GLM-5.3","thinking":{"type":"disabled"},"messages":[]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	payload, ok := obj["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking is not an object: %v", obj["thinking"])
	}
	if payload["type"] != "disabled" {
		t.Errorf("thinking.type = %v, want disabled", payload["type"])
	}
}
