package main

import (
	"strings"
	"testing"
)

// buildParallelToolHistory 构造「首轮 assistant 并发多个 tool_calls」的生产形态历史。
//
// 与 buildToolPairHistory 的差别是每组调用只发 1 个 tool_call 且结果紧跟其后，
// 因此 head 边界永远落在「调用或结果」的同一侧，覆盖不到「边界切在一组并行
// 调用中间」的形态。生产（DSH 客户端）一次并行读多个文件是常态，必须单独覆盖。
//
// [参数] groups: 首轮并发调用数；tailPairs: 之后串行调用组数；chars: 每条 tool 结果字符数。
// [返回] []any 形态的 messages，tool_calls 内部同样是 []any（json.Unmarshal 真实形态）。
func buildParallelToolHistory(groups, tailPairs, chars int) []any {
	msgs := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "首轮需求"},
	}
	calls := make([]any, 0, groups)
	for i := 0; i < groups; i++ {
		calls = append(calls, map[string]any{
			"id":   "call_p" + string(rune('A'+i)),
			"type": "function",
			"function": map[string]any{
				"name":      "read_file",
				"arguments": `{"path":"/p"}`,
			},
		})
	}
	msgs = append(msgs, map[string]any{
		"role":       "assistant",
		"content":    []any{},
		"tool_calls": calls,
	})
	for i := 0; i < groups; i++ {
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": "call_p" + string(rune('A'+i)),
			"content":      strings.Repeat("y", chars),
		})
	}
	for i := 0; i < tailPairs; i++ {
		cid := "call_s" + string(rune('A'+i%26)) + string(rune('0'+i/26))
		msgs = append(msgs, map[string]any{
			"role":    "assistant",
			"content": []any{},
			"tool_calls": []any{
				map[string]any{
					"id":   cid,
					"type": "function",
					"function": map[string]any{
						"name":      "read_file",
						"arguments": `{"path":"/s"}`,
					},
				},
			},
		})
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": cid,
			"content":      strings.Repeat("z", chars),
		})
	}
	return append(msgs, map[string]any{"role": "user", "content": "当前问题"})
}

// TestTrimHeadBoundaryKeepsParallelToolPairing 锁定「头部保留边界不得切并行工具链」。
//
// 缺陷背景（2026-11-30 生产）：0.21.37 把头部保留条数由 2 调到 4 后，workbuddy
// 全渠道再次 400 code 11148，单个会话连续 17 次失败、错误体与 0.21.35 修复前
// 完全一致。机制与上次不同：
//
//	消息 0=system 1=user 2=assistant(tool_calls: A,B,C) 3=tool A 4=tool B 5=tool C
//	head=4 ⇒ 头部保留 [0..3]，即 assistant 与 tool A 进头部；
//	tool B / tool C 落在中间段，被预算裁掉；
//	dropOrphanToolMessages 只删「一条结果都不剩」的调用，A 还在 ⇒ 整条 assistant
//	保留 ⇒ 请求里 assistant 声明 3 个调用、只有 1 个结果 ⇒ 上游 11148。
//
// 0.21.35 的 head=2 不会中招：头部只有 system+user，assistant 与其结果同属
// 中间段，要么整组保留要么整组丢弃，配对天然一致。所以这是 head 4 直接引入的。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestTrimHeadBoundaryKeepsParallelToolPairing(t *testing.T) {
	msgs := buildParallelToolHistory(3, 40, 50)

	kept, dropped := trimMessagesAnyToBudget(msgs, 1500)
	if dropped == 0 {
		t.Fatalf("预算 1500 下应触发裁剪：kept=%d", len(kept))
	}
	pairs := assertToolPairing(t, kept)
	if pairs == 0 {
		t.Fatalf("裁剪后一条工具调用都没留下：%d 条消息里工具上下文被整段抹掉", len(kept))
	}
}

// TestHeadConfigNeverCutsParallelToolChain 锁定「头部配置值不得改变裁剪结果」。
//
// head 是「想多保几条开头」的意愿值，不是硬生效值：只要它落进并行工具链内部，
// 就会切出残缺 assistant，配额被严格配对清理白白烧掉。实测（首轮并发 3 个调用、
// 40 组串行后续、预算 1500 字符）head=2/3/4 分别保留 43/41/39 条——调大反而更少。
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
		msgs := buildParallelToolHistory(3, 40, 50)
		kept, _ := trimMessagesAnyToBudget(msgs, 1500)
		if pairs := assertToolPairing(t, kept); pairs == 0 {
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

// TestDropOrphanToolMessagesDropsPartialPairing 锁定「结果集不完整的调用必须整条清理」。
//
// 上游按「调用声明与结果数量严格对应」校验，部分缺失与完全缺失同样 400。
// 清理函数此前只处理「一个结果都没有」的极端形态，注释还明确写了「部分缺失
// 时不扩大改动面」——生产证明这条假设不成立。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestDropOrphanToolMessagesDropsPartialPairing(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "q"},
		{"role": "assistant", "content": []any{}, "tool_calls": []any{
			map[string]any{"id": "call_a", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
			map[string]any{"id": "call_b", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
		}},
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
		{"role": "system", "content": "sys"},
		{"role": "user", "content": strings.Repeat("u", 4000)},
	}
	// 其余巨量消息把 headChars + tailChars 顶到预算之上，逼出退化分支。
	for i := 0; i < 13; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": strings.Repeat("g", 4000)})
	}
	// 尾部小消息，保证消息数超过 head+tail+1、确实走裁剪路径。
	for i := 0; i < 15; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": strings.Repeat("s", 100)})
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
	if c, _ := kept[1]["content"].(string); c != msgs[1]["content"] {
		t.Fatal("退化丢弃头部时首轮需求一并丢失")
	}
}
