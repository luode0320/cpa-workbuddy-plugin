package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// buildToolPairHistory 构造「客户端 JSON 透传」形态的历史：
// system + 首轮 user + N 组 assistant(tool_calls)+tool 结果 + 当前 user。
//
// 关键点：这里返回 []any 形态的 messages，且 tool_calls 内部是 []any——
// 与 prepareUpstreamBody 里 json.Unmarshal 出来的形态完全一致。历史用例
// 都用 []map[string]any 直接构造，因此从未覆盖到生产真实形态。
//
// [参数] pairs: 工具调用配对数；toolChars: 每条 tool 结果的字符数。
// [返回] 生产形态的 messages。
func buildToolPairHistory(pairs, toolChars int) []any {
	msgs := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "首轮需求"},
	}
	for i := 0; i < pairs; i++ {
		cid := "call_" + strings.Repeat("a", 1) + string(rune('A'+i%26)) + string(rune('0'+i/26))
		msgs = append(msgs, map[string]any{
			"role":    "assistant",
			"content": []any{},
			"tool_calls": []any{
				map[string]any{
					"id":   cid,
					"type": "function",
					"function": map[string]any{
						"name":      "read_file",
						"arguments": `{"path":"/a"}`,
					},
				},
			},
		})
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": cid,
			"content":      strings.Repeat("x", toolChars),
		})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "当前问题"})
	return msgs
}

// assertToolPairing 校验裁剪结果里的工具调用与结果仍然成对。
//
// 两个方向都必须成立，任一违反上游都会以
// 「tool calls and tool results do not match」400 拒掉整个请求：
//  1. 每条 tool 消息都能找到前面带同一 id 的 assistant.tool_calls（无主结果）；
//  2. 每个 assistant.tool_calls 的 id 都能找到对应的 tool 结果（悬空调用）。
//
// [参数] t: 当前测试；msgs: 待校验消息（生产形态 []any）。
// [返回] 成对的调用数。
func assertToolPairing(t *testing.T, msgs []any) int {
	t.Helper()
	callIDs := map[string]bool{}
	toolIDs := map[string]bool{}
	for _, m := range msgs {
		obj, ok := m.(map[string]any)
		if !ok {
			t.Fatalf("消息不是对象形态：%T", m)
		}
		for _, tc := range toolCallList(obj["tool_calls"]) {
			if id, ok := tc["id"].(string); ok && strings.TrimSpace(id) != "" {
				callIDs[id] = true
			}
		}
		if role, _ := obj["role"].(string); role == "tool" {
			if id, ok := obj["tool_call_id"].(string); ok && strings.TrimSpace(id) != "" {
				toolIDs[id] = true
			}
		}
	}
	for id := range toolIDs {
		if !callIDs[id] {
			t.Fatalf("无主 tool 消息：tool_call_id=%q 找不到对应的 assistant.tool_calls", id)
		}
	}
	for id := range callIDs {
		if !toolIDs[id] {
			t.Fatalf("悬空 tool_calls：id=%q 没有对应的 tool 结果", id)
		}
	}
	return len(callIDs)
}

// TestPrepareUpstreamBodyKeepsToolPairing 锁定「裁剪触发后工具调用仍成对」。
//
// 缺陷背景（2026-11-29 生产）：0.21.34 接入上下文裁剪后，workbuddy 全渠道
// 出现 upstream 400 `code:11148 tool calls and tool results do not match`，
// 30 分钟内 136 次失败 / 27 次成功，7 个账号全部命中。同窗口 traework、
// qwenwork 各 0 次——三者共用同一份 context_budget.go，差异只在消息形态：
// traework 的 tool_calls 由 toTraeMessages 构造成 []map[string]any，qwenwork
// 按 []any 收集，而 workbuddy 直接把客户端 JSON 反序列化结果透传，tool_calls
// 是 []any。dropOrphanToolMessages 只断言 []map[string]any，known 集合恒空，
// 于是把**所有** tool 结果当成孤儿删光，留下 32 条只有调用没有结果的 assistant。
//
// 本用例走完整 prepareUpstreamBody，输入就是 json.Unmarshal 后的 []any 形态，
// 因此能直接命中该缺陷；旧代码下必 FAIL。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestPrepareUpstreamBodyKeepsToolPairing(t *testing.T) {
	old := contextCharBudget
	contextCharBudget = 20000
	defer func() { contextCharBudget = old }()

	msgs := buildToolPairHistory(20, 2000)
	body, err := json.Marshal(map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": msgs,
	})
	if err != nil {
		t.Fatalf("构造请求体失败: %v", err)
	}

	out := prepareUpstreamBody(body, nil, &storedAuth{}, "deepseek-v4.1-flash")

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	got, ok := parsed["messages"].([]any)
	if !ok {
		t.Fatalf("messages 形态异常：%T", parsed["messages"])
	}
	if len(got) >= len(msgs) {
		t.Fatalf("预算 20000 下应触发裁剪：len(out)=%d len(in)=%d", len(got), len(msgs))
	}
	pairs := assertToolPairing(t, got)
	// 裁剪后必须仍有成对的工具调用存活：若把悬空调用全删光（或把结果全当孤儿
	// 删光），配对虽然一致，但工具上下文被整段抹掉——那是另一种失真。
	if pairs == 0 {
		t.Fatalf("裁剪后一条工具调用都没留下：%d 条消息里工具上下文被整段抹掉", len(got))
	}
}
