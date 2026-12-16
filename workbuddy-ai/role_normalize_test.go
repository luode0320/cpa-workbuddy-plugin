package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestNormalizeDeveloperRoleInPlace_Basic 锁定核心行为：developer → system，
// 且只动 role 字段，content 逐字节保留。
func TestNormalizeDeveloperRoleInPlace_Basic(t *testing.T) {
	obj := map[string]any{
		"messages": []any{
			map[string]any{"role": "developer", "content": "You are Codex."},
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	if !normalizeDeveloperRoleInPlace(obj) {
		t.Fatal("expected changed=true")
	}
	msgs := obj["messages"].([]any)
	if got := msgs[0].(map[string]any)["role"]; got != "system" {
		t.Fatalf("role = %v, want system", got)
	}
	if got := msgs[0].(map[string]any)["content"]; got != "You are Codex." {
		t.Fatalf("content must be untouched, got %v", got)
	}
	if got := msgs[1].(map[string]any)["role"]; got != "user" {
		t.Fatalf("user role must stay, got %v", got)
	}
}

// TestNormalizeDeveloperRoleInPlace_Multiple 覆盖 Codex 真实请求体的形态：
// 两条 developer（身份行 + Memory 段）必须全部归一化，漏一条上游仍然 400。
func TestNormalizeDeveloperRoleInPlace_Multiple(t *testing.T) {
	obj := map[string]any{
		"messages": []any{
			map[string]any{"role": "developer", "content": "identity"},
			map[string]any{"role": "user", "content": "task"},
			map[string]any{"role": "developer", "content": "memory"},
			map[string]any{"role": "assistant", "content": "ok"},
		},
	}
	if !normalizeDeveloperRoleInPlace(obj) {
		t.Fatal("expected changed=true")
	}
	msgs := obj["messages"].([]any)
	for i, m := range msgs {
		if role := m.(map[string]any)["role"]; role == "developer" {
			t.Fatalf("messages[%d] still developer", i)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_CaseInsensitive 覆盖客户端大小写漂移。
func TestNormalizeDeveloperRoleInPlace_CaseInsensitive(t *testing.T) {
	for _, role := range []string{"Developer", "DEVELOPER", " developer "} {
		obj := map[string]any{
			"messages": []any{map[string]any{"role": role, "content": "x"}},
		}
		if !normalizeDeveloperRoleInPlace(obj) {
			t.Fatalf("role %q: expected changed=true", role)
		}
		msgs := obj["messages"].([]any)
		if got := msgs[0].(map[string]any)["role"]; got != "system" {
			t.Fatalf("role %q: got %v, want system", role, got)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_PreservesToolCalls 锁定「只动 role」：
// 带 tool_calls 的 developer 消息其余字段必须原样保留，归一化不能破坏
// 上游的工具调用配对。
func TestNormalizeDeveloperRoleInPlace_PreservesToolCalls(t *testing.T) {
	toolCalls := []any{
		map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
	}
	obj := map[string]any{
		"messages": []any{
			map[string]any{"role": "developer", "content": "dev", "tool_calls": toolCalls},
		},
	}
	if !normalizeDeveloperRoleInPlace(obj) {
		t.Fatal("expected changed=true")
	}
	msg := obj["messages"].([]any)[0].(map[string]any)
	if got := msg["role"]; got != "system" {
		t.Fatalf("role = %v, want system", got)
	}
	if got := msg["content"]; got != "dev" {
		t.Fatalf("content = %v, want dev", got)
	}
	tc, ok := msg["tool_calls"].([]any)
	if !ok || len(tc) != 1 {
		t.Fatalf("tool_calls must be preserved, got %v", msg["tool_calls"])
	}
	if got := tc[0].(map[string]any)["id"]; got != "call_1" {
		t.Fatalf("tool_call id = %v, want call_1", got)
	}
}

// TestNormalizeDeveloperRoleInPlace_NoDeveloper 覆盖无 developer 的常见请求：
// 必须原样返回且 changed=false，不产生无谓改写。
func TestNormalizeDeveloperRoleInPlace_NoDeveloper(t *testing.T) {
	obj := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a helpful assistant."},
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	if normalizeDeveloperRoleInPlace(obj) {
		t.Fatal("expected changed=false")
	}
}

// TestPrepareUpstreamBody_NormalizesDeveloperRole 是端到端回归：走真实出站
// 入口 prepareUpstreamBody，锁定「带 developer 的 Codex 请求出站后已无
// developer」。这是 2026-12-17 生产 100% 失败（11128 unapproved channel）
// 的直接回归防线。
func TestPrepareUpstreamBody_NormalizesDeveloperRole(t *testing.T) {
	in := []byte("{\"model\":\"deepseek-v4.1-flash\",\"messages\":[{\"role\":\"developer\",\"content\":\"You are Codex.\"},{\"role\":\"user\",\"content\":\"hi\"}],\"stream\":false}")
	out := prepareUpstreamBody(in, nil, nil, "deepseek-v4.1-flash")
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal out: %v", err)
	}
	msgs, ok := obj["messages"].([]any)
	if !ok {
		t.Fatalf("messages missing, out=%s", out)
	}
	for i, m := range msgs {
		role, _ := m.(map[string]any)["role"].(string)
		if strings.EqualFold(role, developerRole) {
			t.Fatalf("messages[%d] still developer after prepareUpstreamBody", i)
		}
	}
	if got := msgs[0].(map[string]any)["role"]; got != systemRole {
		t.Fatalf("messages[0].role = %v, want system", got)
	}
	if got := msgs[0].(map[string]any)["content"]; got != "You are Codex." {
		t.Fatalf("messages[0].content = %v, want preserved", got)
	}
}
