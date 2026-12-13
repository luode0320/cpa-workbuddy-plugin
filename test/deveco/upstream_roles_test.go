package main

import (
	"encoding/json"
	"testing"
)

// 上游角色归一化的回归用例。
//
// 判据：上游角色枚举不接受 developer，宿主 Responses 翻译器会保留该角色。

// TestPrepareModelPayloadNormalizesDeveloperRole 验证 developer 角色被改成 system。
func TestPrepareModelPayloadNormalizesDeveloperRole(t *testing.T) {
	raw := []byte(`{"model":"stale","messages":[{"role":"developer","content":"sys"},{"role":"user","content":"hi"}]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	messages, ok := obj["messages"].([]any)
	if !ok {
		t.Fatalf("messages missing: %v", obj)
	}
	first, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("messages[0] is not an object: %v", messages[0])
	}
	if first["role"] != "system" {
		t.Errorf("role = %v, want system (developer is rejected by the upstream role enum)", first["role"])
	}
	if first["content"] != "sys" {
		t.Errorf("content = %v, want sys (content must not be touched)", first["content"])
	}
}

// TestPrepareModelPayloadKeepsOtherRoles 验证其余角色原样保留。
func TestPrepareModelPayloadKeepsOtherRoles(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"tool","content":"c"},{"role":"system","content":"d"}]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	messages, _ := obj["messages"].([]any)
	want := []string{"user", "assistant", "tool", "system"}
	if len(messages) != len(want) {
		t.Fatalf("messages count = %d, want %d", len(messages), len(want))
	}
	for i, role := range want {
		message, ok := messages[i].(map[string]any)
		if !ok {
			t.Fatalf("messages[%d] is not an object", i)
		}
		if message["role"] != role {
			t.Errorf("messages[%d].role = %v, want %v", i, message["role"], role)
		}
	}
}

// TestPrepareModelPayloadKeepsToolsUnchanged 验证 tools 原样透传。
func TestPrepareModelPayloadKeepsToolsUnchanged(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"developer","content":"s"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	tools, ok := obj["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools missing or wrong count: %v", obj["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	function, _ := tool["function"].(map[string]any)
	if function["name"] != "f" {
		t.Errorf("tools[0].function.name = %v, want f", function["name"])
	}
	parameters, ok := function["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("parameters is not an object: %v", function["parameters"])
	}
	if parameters["type"] != "object" {
		t.Errorf("parameters.type = %v, want object", parameters["type"])
	}
}

// TestNormalizeMessageRolesIgnoresNonArrayMessages 验证非数组 messages 不动。
func TestNormalizeMessageRolesIgnoresNonArrayMessages(t *testing.T) {
	obj := map[string]any{"messages": "not-an-array"}
	if changed := normalizeMessageRoles(obj); changed != 0 {
		t.Errorf("changed = %d, want 0", changed)
	}
	if obj["messages"] != "not-an-array" {
		t.Errorf("messages = %v, want unchanged", obj["messages"])
	}
}

// TestNormalizeMessageRolesCountsChanges 验证改写条数统计正确。
func TestNormalizeMessageRolesCountsChanges(t *testing.T) {
	obj := map[string]any{"messages": []any{
		map[string]any{"role": "developer"},
		map[string]any{"role": "developer"},
		map[string]any{"role": "user"},
		"not-an-object",
	}}
	if changed := normalizeMessageRoles(obj); changed != 2 {
		t.Errorf("changed = %d, want 2", changed)
	}
}

// TestPrepareModelPayloadRejectsEmptyStillFails 验证空请求体仍然被拒。
func TestPrepareModelPayloadRejectsEmptyStillFails(t *testing.T) {
	if _, err := prepareModelPayload(nil, "GLM-5.3"); err == nil {
		t.Fatal("want error for empty payload, got nil")
	}
}
