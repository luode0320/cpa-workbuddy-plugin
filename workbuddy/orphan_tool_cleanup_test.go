package main

import (
	"strings"
	"testing"
)

// TestDropOrphanToolMessagesBothShapes 锁定孤儿清理同时识别两种 tool_calls 形态。
//
// 缺陷背景（2026-11-29 生产 11148）：dropOrphanToolMessages 只断言
// []map[string]any，而 prepareUpstreamBody 走 json.Unmarshal，tool_calls 实际是
// []any。known 集合恒空 ⇒ 所有 tool 结果被当孤儿删光，留下只有调用没有结果的
// assistant，上游以「tool calls and tool results do not match」400 拒掉整个请求。
// 30 分钟内 workbuddy 136 次失败 / 27 次成功，同窗口 traework、qwenwork 各 0 次。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestDropOrphanToolMessagesBothShapes(t *testing.T) {
	cases := []struct {
		name  string
		calls any
	}{
		{"[]map[string]any（手工构造）", []map[string]any{{"id": "c1"}}},
		{"[]any（JSON 反序列化，生产形态）", []any{map[string]any{"id": "c1"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := []map[string]any{
				{"role": "assistant", "tool_calls": c.calls},
				{"role": "tool", "tool_call_id": "c1", "content": "ok"},
			}
			out := dropOrphanToolMessages(in)
			if len(out) != 2 {
				t.Fatalf("成对的调用与结果必须都保留：got %d want 2", len(out))
			}
		})
	}
}

// TestDropOrphanToolMessagesDropsBothDirections 锁定两个方向的清理都生效。
//
// 只删无主结果（旧行为）不够：裁剪边界若落在调用与结果之间，会留下只有调用
// 没有结果的 assistant，同样触发上游 400。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestDropOrphanToolMessagesDropsBothDirections(t *testing.T) {
	in := []map[string]any{
		{"role": "user", "content": "task"},
		// 方向一：无主 tool 结果（调用已被裁掉）。
		{"role": "tool", "tool_call_id": "gone", "content": "orphan result"},
		// 方向二：悬空 assistant 调用（结果已丢失）。
		{"role": "assistant", "tool_calls": []any{map[string]any{"id": "lost"}}},
		// 成对的一组，必须完整保留。
		{"role": "assistant", "tool_calls": []any{map[string]any{"id": "keep"}}},
		{"role": "tool", "tool_call_id": "keep", "content": "kept result"},
	}
	out := dropOrphanToolMessages(in)

	if len(out) != 3 {
		t.Fatalf("期望只保留 user + 成对的两个，got %d 条", len(out))
	}
	var roles []string
	for _, m := range out {
		role, _ := m["role"].(string)
		roles = append(roles, role)
	}
	if got := strings.Join(roles, ","); got != "user,assistant,tool" {
		t.Fatalf("保留顺序异常：%s", got)
	}
	for _, m := range out {
		if role, _ := m["role"].(string); role == "tool" {
			if id, _ := m["tool_call_id"].(string); id != "keep" {
				t.Fatalf("无主结果未被清理：%q", id)
			}
		}
		for _, tc := range toolCallList(m["tool_calls"]) {
			if id, _ := tc["id"].(string); id != "keep" {
				t.Fatalf("悬空调用未被清理：%q", id)
			}
		}
	}
}
