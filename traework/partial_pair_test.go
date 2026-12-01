package main

import (
	"strings"
	"testing"
)

// TestDropOrphanToolMessagesClearsPartialPairing 锁定「结果集不完整的调用必须整条清理」。
//
// 背景（2026-11-30）：上游按「调用声明与结果数量严格对应」校验，并行调用
// （一次声明多个 tool_calls）被裁剪边界切开时，会留下声明 N 个、只有 M<N 个
// 结果的 assistant，上游仍回 11148「tool calls and tool results do not match」。
// 旧实现只清「一个结果都没有」的极端形态，部分缺失直接放行。
//
// 两种 tool_calls 形态都要覆盖：traework 走 toTraeMessages 重建为 []map，
// 但裁剪链路也可能收到 json.Unmarshal 透传的 []any，只认一种会让配对集合失效。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestDropOrphanToolMessagesClearsPartialPairing(t *testing.T) {
	shapes := map[string]any{
		"[]map": []map[string]any{
			{"id": "call_a", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
			{"id": "call_b", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
		},
		"[]any": []any{
			map[string]any{"id": "call_a", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
			map[string]any{"id": "call_b", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
		},
	}
	for name, calls := range shapes {
		t.Run(name, func(t *testing.T) {
			msgs := []map[string]any{
				{"role": "system", "content": "sys"},
				{"role": "user", "content": "q"},
				{"role": "assistant", "content": "", "tool_calls": calls},
				{"role": "tool", "tool_call_id": "call_a", "content": "ok"},
				{"role": "assistant", "content": "done"},
			}
			out := dropOrphanToolMessages(msgs)
			for _, m := range out {
				for _, tc := range toolCallList(m["tool_calls"]) {
					id, _ := tc["id"].(string)
					found := false
					for _, o := range out {
						if role, _ := o["role"].(string); role == "tool" {
							if tid, _ := o["tool_call_id"].(string); strings.TrimSpace(tid) == id {
								found = true
							}
						}
					}
					if !found {
						t.Fatalf("部分配对未被清理：call=%q 没有结果却仍留在请求里", id)
					}
				}
			}
		})
	}
}
