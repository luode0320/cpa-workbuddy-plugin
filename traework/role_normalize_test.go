package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestNormalizeDeveloperRoleInPlace_Basic 锁定核心行为：developer → system，
// 且只动 role 字段，content 逐字节保留。
func TestNormalizeDeveloperRoleInPlace_Basic(t *testing.T) {
	msgs := []map[string]any{
		{"role": "developer", "content": "You are Codex."},
		{"role": "user", "content": "hi"},
	}
	if !normalizeDeveloperRoleInPlace(msgs) {
		t.Fatal("expected changed=true")
	}
	if got := msgs[0]["role"]; got != "system" {
		t.Fatalf("role = %v, want system", got)
	}
	if got := msgs[0]["content"]; got != "You are Codex." {
		t.Fatalf("content must be untouched, got %v", got)
	}
	if got := msgs[1]["role"]; got != "user" {
		t.Fatalf("user role must stay, got %v", got)
	}
}

// TestNormalizeDeveloperRoleInPlace_Multiple 覆盖 Codex 真实请求体形态：
// 两条 developer（身份行 + Memory 段）必须全部归一化，漏一条上游仍然拒绝。
func TestNormalizeDeveloperRoleInPlace_Multiple(t *testing.T) {
	msgs := []map[string]any{
		{"role": "developer", "content": "identity"},
		{"role": "user", "content": "task"},
		{"role": "developer", "content": "memory"},
		{"role": "assistant", "content": "ok"},
	}
	if !normalizeDeveloperRoleInPlace(msgs) {
		t.Fatal("expected changed=true")
	}
	for i, m := range msgs {
		if role := m["role"]; role == "developer" {
			t.Fatalf("messages[%d] still developer", i)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_CaseInsensitive 覆盖客户端大小写漂移。
func TestNormalizeDeveloperRoleInPlace_CaseInsensitive(t *testing.T) {
	for _, role := range []string{"Developer", "DEVELOPER", " developer "} {
		msgs := []map[string]any{{"role": role, "content": "x"}}
		if !normalizeDeveloperRoleInPlace(msgs) {
			t.Fatalf("role %q: expected changed=true", role)
		}
		if got := msgs[0]["role"]; got != "system" {
			t.Fatalf("role %q -> %v, want system", role, got)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_NoDeveloper 验证非 developer 角色原样保留。
func TestNormalizeDeveloperRoleInPlace_NoDeveloper(t *testing.T) {
	roles := []string{"system", "user", "assistant", "tool"}
	msgs := make([]map[string]any, 0, len(roles))
	for _, r := range roles {
		msgs = append(msgs, map[string]any{"role": r, "content": "x"})
	}
	if normalizeDeveloperRoleInPlace(msgs) {
		t.Fatal("expected changed=false")
	}
	for i, want := range roles {
		if got := msgs[i]["role"]; got != want {
			t.Fatalf("messages[%d].role = %v, want %v", i, got, want)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_Empty 是空输入护栏：不得 panic，也不得声称改写成功。
func TestNormalizeDeveloperRoleInPlace_Empty(t *testing.T) {
	if normalizeDeveloperRoleInPlace(nil) {
		t.Fatal("nil: expected changed=false")
	}
	if normalizeDeveloperRoleInPlace([]map[string]any{}) {
		t.Fatal("empty: expected changed=false")
	}
}

// TestNormalizeDeveloperRoleInPlace_ArrayContent 覆盖 responses 转换后的多段 content 形态：
// 角色归一化不能依赖 content 是字符串。
func TestNormalizeDeveloperRoleInPlace_ArrayContent(t *testing.T) {
	msgs := []map[string]any{
		{
			"role": "developer",
			"content": []any{
				map[string]any{"type": "text", "text": "identity"},
			},
		},
	}
	if !normalizeDeveloperRoleInPlace(msgs) {
		t.Fatal("expected changed=true")
	}
	if got := msgs[0]["role"]; got != "system" {
		t.Fatalf("role = %v, want system", got)
	}
}

// TestTraeOutbound_NoDeveloperSurvives 是端到端护栏：走归一化 + toTraeMessages +
// buildTraePayload 的出站请求体里不允许再出现 developer 角色。
func TestTraeOutbound_NoDeveloperSurvives(t *testing.T) {
	msgs := []map[string]any{
		{"role": "developer", "content": "You are Codex, a coding agent."},
		{"role": "user", "content": "reply ok"},
	}
	normalizeDeveloperRoleInPlace(msgs)
	traeMsgs := toTraeMessages(msgs)
	payload := buildTraePayload(traeMsgs, "deepseek-v4.1-flash", true, 4096, nil, nil, nil, "")

	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	for _, m := range traeMsgs {
		if role := m["role"]; role == "developer" {
			t.Fatalf("developer survived toTraeMessages: %s", out)
		}
	}
	if strings.Contains(string(out), developerRole) {
		t.Fatalf("outbound body must not contain %q at all: %s", developerRole, out)
	}
}
