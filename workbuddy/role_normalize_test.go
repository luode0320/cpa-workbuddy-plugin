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
		if got := obj["messages"].([]any)[0].(map[string]any)["role"]; got != "system" {
			t.Fatalf("role %q -> %v, want system", role, got)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_NoMessages 是空输入护栏：缺 messages 或
// 非数组时不得 panic，也不得声称改写成功。
func TestNormalizeDeveloperRoleInPlace_NoMessages(t *testing.T) {
	cases := []map[string]any{
		{},
		{"messages": nil},
		{"messages": []any{}},
		{"messages": "not-an-array"},
		{"messages": []any{"string-item", 42}},
	}
	for i, obj := range cases {
		if normalizeDeveloperRoleInPlace(obj) {
			t.Fatalf("case %d: expected changed=false", i)
		}
	}
}

// TestNormalizeDeveloperRoleInPlace_ArrayContent 覆盖 responses 转换后的
// 多段 content 形态：角色归一化不能依赖 content 是字符串。
func TestNormalizeDeveloperRoleInPlace_ArrayContent(t *testing.T) {
	obj := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "developer",
				"content": []any{
					map[string]any{"type": "text", "text": "identity"},
				},
			},
		},
	}
	if !normalizeDeveloperRoleInPlace(obj) {
		t.Fatal("expected changed=true")
	}
	if got := obj["messages"].([]any)[0].(map[string]any)["role"]; got != "system" {
		t.Fatalf("role = %v, want system", got)
	}
}

// TestPrepareUpstreamBody_NoDeveloperSurvives 是端到端护栏：所有真实执行路径
// 都走 prepareUpstreamBody，出站请求体里不允许再出现 developer 角色。
func TestPrepareUpstreamBody_NoDeveloperSurvives(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","stream":false,"messages":[
		{"role":"developer","content":"You are Codex, a coding agent."},
		{"role":"user","content":"reply ok"}]}`
	out := prepareUpstreamBody([]byte(body), nil, nil, "deepseek-v4.1-flash")

	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	for _, m := range obj["messages"].([]any) {
		if role := m.(map[string]any)["role"]; role == "developer" {
			t.Fatalf("developer survived prepareUpstreamBody: %s", out)
		}
	}
	if strings.Contains(string(out), developerRole) {
		t.Fatalf("outbound body must not contain %q at all: %s", developerRole, out)
	}
}
