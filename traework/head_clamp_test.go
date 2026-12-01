package main

import (
	"strings"
	"testing"
)

// traeText 构造 traework 归一化后的 content 形态。
//
// 本插件的 messageChars 只统计 []map 里 part 的 text，不认字符串 content——
// 直接写 "content": "..." 会让字符量恒为 0、裁剪永不触发，测试就成了空转。
//
// [参数] s: 正文。
// [返回] content 字段值。
func traeText(s string) []map[string]any {
	return []map[string]any{{"text": s}}
}

// buildHeadClampHistory 构造「首轮 assistant 并发多个 tool_calls」的裁剪历史。
//
// [参数] groups: 首轮并发调用数；tailPairs: 之后串行调用组数；chars: 每条结果字符数。
// [返回] 可直接喂给 trimMessagesToBudget 的消息序列。
func buildHeadClampHistory(groups, tailPairs, chars int) []map[string]any {
	msgs := []map[string]any{
		{"role": "system", "content": traeText("sys")},
		{"role": "user", "content": traeText("首轮需求")},
	}
	calls := make([]map[string]any, 0, groups)
	for i := 0; i < groups; i++ {
		calls = append(calls, map[string]any{
			"id":       "call_p" + string(rune('A'+i)),
			"type":     "function",
			"function": map[string]any{"name": "read_file", "arguments": `{"path":"/p"}`},
		})
	}
	msgs = append(msgs, map[string]any{"role": "assistant", "content": []map[string]any{}, "tool_calls": calls})
	for i := 0; i < groups; i++ {
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": "call_p" + string(rune('A'+i)),
			"content":      traeText(strings.Repeat("y", chars)),
		})
	}
	for i := 0; i < tailPairs; i++ {
		cid := "call_s" + string(rune('A'+i%26)) + string(rune('0'+i/26))
		msgs = append(msgs, map[string]any{
			"role":    "assistant",
			"content": []map[string]any{},
			"tool_calls": []map[string]any{
				{"id": cid, "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"/s"}`}},
			},
		})
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": cid,
			"content":      traeText(strings.Repeat("z", chars)),
		})
	}
	return append(msgs, map[string]any{"role": "user", "content": traeText("当前问题")})
}

// assertCompletePairing 断言每条 assistant 声明的调用都恰好有对应数量的结果。
//
// [参数] t: 当前测试；msgs: 待校验的消息序列。
// [返回] 校验通过的调用总数。
func assertCompletePairing(t *testing.T, msgs []map[string]any) int {
	t.Helper()
	answered := map[string]int{}
	for _, m := range msgs {
		if r, _ := m["role"].(string); r == "tool" {
			id, _ := m["tool_call_id"].(string)
			answered[strings.TrimSpace(id)]++
		}
	}
	total := 0
	for _, m := range msgs {
		calls := toolCallList(m["tool_calls"])
		if len(calls) == 0 {
			continue
		}
		got := 0
		for _, tc := range calls {
			id, _ := tc["id"].(string)
			got += answered[strings.TrimSpace(id)]
		}
		if got != len(calls) {
			t.Fatalf("工具调用配对残缺：声明 %d 个、结果 %d 个", len(calls), got)
		}
		total += len(calls)
	}
	return total
}

// TestHeadConfigNeverCutsParallelToolChain 锁定「头部配置值不得改变裁剪结果」。
//
// head 是「想多保几条开头」的意愿值，不是硬生效值：只要它落进并行工具链内部，
// 就会切出残缺 assistant，配额被严格配对清理白白烧掉。实测（首轮并发 3 个调用、
// 40 组串行后续、预算 1500 字符）head 调大后保留条数不增反减。
//
// 因此无论配置成多少，实际生效值都必须压到链前，结果应当与 head=2 完全一致。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestHeadConfigNeverCutsParallelToolChain(t *testing.T) {
	orig := contextKeepHeadMessages
	defer func() { contextKeepHeadMessages = orig }()

	var baseline int
	for _, head := range []int{2, 3, 4, 8, 16} {
		contextKeepHeadMessages = head
		kept, dropped := trimMessagesToBudget(buildHeadClampHistory(3, 40, 50), 1500)
		if dropped == 0 {
			t.Fatalf("head=%d 预算 1500 下应触发裁剪：kept=%d", head, len(kept))
		}
		if pairs := assertCompletePairing(t, kept); pairs == 0 {
			t.Fatalf("head=%d 裁剪后工具上下文被整段抹掉", head)
		}
		if head == 2 {
			baseline = len(kept)
			continue
		}
		if len(kept) != baseline {
			t.Fatalf("head=%d 保留 %d 条，与 head=2 的 %d 条不一致：头部未贴合工具链边界",
				head, len(kept), baseline)
		}
	}
}

// TestTrimKeepsHeadWhenHeadOverBudget 锁定「退化到只保留尾部时仍必须保住 system 与首轮」。
//
// 头尾合计超预算会走退化分支（只保留尾部），头部被整体丢弃。但 system 与首轮需求
// 是任务定义：丢了模型就失去身份、规则与原始目标，表现为「AI 突然跑偏」，极难归因。
// 典型触发形态：用户单条贴了超过整个预算的日志。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestTrimKeepsHeadWhenHeadOverBudget(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": traeText("sys")},
		{"role": "user", "content": traeText(strings.Repeat("u", 4000))},
	}
	// 其余巨量消息把 headChars + tailChars 顶到预算之上，逼出退化分支。
	for i := 0; i < 13; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": traeText(strings.Repeat("g", 4000))})
	}
	// 尾部小消息，保证消息数超过 head+tail+1、确实走裁剪路径。
	for i := 0; i < 15; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": traeText(strings.Repeat("s", 100))})
	}

	kept, dropped := trimMessagesToBudget(msgs, 1000)
	if dropped == 0 {
		t.Fatalf("预算 1000 下应触发裁剪：kept=%d", len(kept))
	}
	if len(kept) < 2 {
		t.Fatalf("退化后必须至少保留 system 与首轮：kept=%d", len(kept))
	}
	if role, _ := kept[0]["role"].(string); role != "system" {
		t.Fatalf("退化丢弃头部时 system 一并丢失：kept[0]=%q", role)
	}
	got, _ := kept[1]["content"].([]map[string]any)
	if len(got) == 0 || got[0]["text"] != msgs[1]["content"].([]map[string]any)[0]["text"] {
		t.Fatal("退化丢弃头部时首轮需求一并丢失")
	}
}
