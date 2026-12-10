// context_budget_test.go 锁定请求上下文预算的裁剪语义与「会话身份不受裁剪影响」。
//
// 背景（2026-11-28 生产取证）：上游首字随输入 token 线性增长（约 43ms/K token），
// 而官方客户端会在上下文快满时压缩历史；本插件此前全量透传 ⇒ 同一会话越用越慢。
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// resetContextBudget 恢复默认预算，避免用例之间互相影响。
func resetContextBudget(t *testing.T) {
	t.Helper()
	old := loadedContextCharBudget()
	t.Cleanup(func() { setContextCharBudget(old) })
}

// withContextSummaryDisabled 在本用例内关闭「保留摘要」。
//
// 2026-11-30 起摘要启用时有个「推迟裁剪」语义：首次超预算且无缓存摘要时本轮
// 不裁剪、只登记待摘要区段。要测「裁剪本身改写 messages 且会话键不受影响」，
// 必须关掉摘要让裁剪无条件发生。
func withContextSummaryDisabled(t *testing.T) {
	t.Helper()
	old := loadedContextSummaryEnabled()
	setContextSummaryEnabled(false)
	t.Cleanup(func() { setContextSummaryEnabled(old) })
}

// withContextSummaryEnabled 在本用例内确保「保留摘要」处于启用状态。
//
// 推迟裁剪语义只在摘要启用时生效；用例显式声明依赖，避免被别的用例改动的
// 全局状态污染。
func withContextSummaryEnabled(t *testing.T) {
	t.Helper()
	old := loadedContextSummaryEnabled()
	setContextSummaryEnabled(true)
	t.Cleanup(func() { setContextSummaryEnabled(old) })
}

// makeMessages 造 n 条「每条 payload 字符」的消息。
func makeMessages(n, payload int) []any {
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, map[string]any{
			"role":    "user",
			"content": strings.Repeat("x", payload) + "-" + string(rune('a'+i%26)),
		})
	}
	return out
}

// TestTrimMessagesToBudget_UnderBudgetNoTrim 未超预算时零裁剪。
func TestTrimMessagesToBudget_UnderBudgetNoTrim(t *testing.T) {
	msgs := makeMessages(40, 10)
	out, dropped := trimMessagesToBudget(msgs, 100000)
	if dropped != 0 {
		t.Fatalf("未超预算时不得裁剪，dropped = %d", dropped)
	}
	if len(out) != len(msgs) {
		t.Fatalf("未超预算时消息条数不变，got %d want %d", len(out), len(msgs))
	}
}

// TestTrimMessagesToBudget_BudgetZeroDisables budget=0 时关闭裁剪。
func TestTrimMessagesToBudget_BudgetZeroDisables(t *testing.T) {
	msgs := makeMessages(40, 1000)
	out, dropped := trimMessagesToBudget(msgs, 0)
	if dropped != 0 || len(out) != len(msgs) {
		t.Fatalf("budget=0 必须关闭裁剪，dropped=%d len=%d", dropped, len(out))
	}
}

// TestTrimMessagesToBudget_KeepsHeadAndTail 只裁中间、头尾必须保住。
func TestTrimMessagesToBudget_KeepsHeadAndTail(t *testing.T) {
	// 消息大小刻意不均匀：中间段「最旧的大、最近的小」。
	// 裁剪方向反了（从旧往新累计）时，输出会严重超预算而不会被「条数」暴露。
	const budget = 20000
	msgs := make([]any, 0, 44)
	msgs = append(msgs, map[string]any{"role": "system", "content": strings.Repeat("h", 100)})
	msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("h", 100)})
	for i := 0; i < 20; i++ {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("L", 3000)})
	}
	for i := 0; i < 10; i++ {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("s", 100)})
	}
	for i := 0; i < contextKeepTailMessages; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("t", 100)})
	}

	out, dropped := trimMessagesToBudget(msgs, budget)
	if dropped == 0 {
		t.Fatal("超预算时必须裁剪")
	}
	if len(out) >= len(msgs) {
		t.Fatalf("裁剪后消息数应变小，got %d want < %d", len(out), len(msgs))
	}
	// 裁剪结果必须真的落在预算内（方向反了会超预算）。
	if got := messageCharsOfAny(out); got > budget {
		t.Fatalf("裁剪后仍超预算：%d > %d（裁剪方向可能反了）", got, budget)
	}
	// 头部 2 条必须原样保留（首轮 user 是会话身份与核心需求的载体）。
	if !sameMessage(out[0], msgs[0]) || !sameMessage(out[1], msgs[1]) {
		t.Fatal("头部消息必须保留")
	}
	// 尾部必须保留到最后一条（当前轮次）。
	if !sameMessage(out[len(out)-1], msgs[len(msgs)-1]) {
		t.Fatal("最后一条消息必须保留")
	}
	// 被裁的必须是「最旧」的那一段：紧邻尾部的最新一条中间消息必须还在。
	newestMiddle := msgs[len(msgs)-1-contextKeepTailMessages]
	found := false
	for _, m := range out {
		if sameMessage(m, newestMiddle) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("紧邻尾部的最新中间消息必须保留（裁剪方向不得反）")
	}
}

// TestTrimMessagesToBudget_DropsOrphanToolMessages 被裁的 tool_calls 其结果必须一起走。
func TestTrimMessagesToBudget_DropsOrphanToolMessages(t *testing.T) {
	resetContextBudget(t)
	// 构造：头 2 条 + 中间一对 assistant/tool_calls + 尾部若干条。
	msgs := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "req"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "f", "arguments": strings.Repeat("a", 2000)}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "call_1", "content": strings.Repeat("r", 2000)},
	}
	for i := 0; i < 30; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("b", 1000)})
	}
	out, dropped := trimMessagesToBudget(msgs, 5000)
	if dropped == 0 {
		t.Fatal("超预算时必须裁剪")
	}
	// 裁剪后不得留下找不到对应 assistant.tool_calls 的 tool 消息。
	known := map[string]struct{}{}
	for _, m := range out {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		tcs, ok := mm["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, tc := range tcs {
			tm, _ := tc.(map[string]any)
			if id, ok := tm["id"].(string); ok {
				known[id] = struct{}{}
			}
		}
	}
	for _, m := range out {
		mm, _ := m.(map[string]any)
		if role, _ := mm["role"].(string); role == "tool" {
			id, _ := mm["tool_call_id"].(string)
			if _, ok := known[id]; !ok {
				t.Fatalf("残留了无主的 tool 消息（tool_call_id=%q）", id)
			}
		}
	}
}

// TestSetContextCharBudget 锁定预算可配置、负数忽略。
func TestSetContextCharBudget(t *testing.T) {
	resetContextBudget(t)
	setContextCharBudget(12345)
	if got := loadedContextCharBudget(); got != 12345 {
		t.Fatalf("预算 = %d, want 12345", got)
	}
	setContextCharBudget(-1)
	if got := loadedContextCharBudget(); got != 12345 {
		t.Fatalf("负数必须被忽略，预算变成 %d", got)
	}
	setContextCharBudget(0)
	if got := loadedContextCharBudget(); got != 0 {
		t.Fatalf("0 必须被接受（关闭裁剪），预算 = %d", got)
	}
}

// TestDefaultContextCharBudget 锁定默认预算取值（三插件统一为 0 = 关闭裁剪）。
//
// 2026-12-10 用户决策：默认从 1177600（≈512k token）改为 0，缺省全量透传。
// 这条断言是「默认不裁剪」契约的唯一守卫：一旦有人为了压请求体把默认值调回
// 正数，未配置 context_char_budget 的部署就会静默开始裁历史，用户只能从日志
// 里的 context trimmed 才察觉。启用裁剪必须走显式配置，不能靠改默认值。
func TestDefaultContextCharBudget(t *testing.T) {
	if defaultContextCharBudget != 0 {
		t.Fatalf("默认预算必须是 0（关闭裁剪、全量透传），当前 %d", defaultContextCharBudget)
	}
	if contextKeepHeadMessages != 2 || contextKeepTailMessages != 20 {
		t.Fatalf("头尾保留条数变更：head=%d tail=%d", contextKeepHeadMessages, contextKeepTailMessages)
	}
}

// TestPrepareUpstreamBody_SessionKeyUnaffectedByTrim 锁定「裁剪不改变会话身份」。
//
// 这是最关键的一条：裁剪会改写 messages，若会话键基于裁剪后的消息派生，同一对话
// 的票据与上游会话会随裁剪结果漂移 ⇒ 每轮重建票据、失去上游会话绑定。
func TestPrepareUpstreamBody_SessionKeyUnaffectedByTrim(t *testing.T) {
	resetContextBudget(t)
	withContextSummaryDisabled(t)
	setContextCharBudget(20000)

	msgs := makeMessages(60, 1000)
	body, _ := json.Marshal(map[string]any{"model": "minimax-m3.1-flash", "messages": msgs})
	prep := prepareUpstreamBody(body, "minimax-m3.1-flash")
	out, origin := prep.Body, prep.Origin
	if origin == nil {
		t.Fatal("必须返回原始请求体对象")
	}
	origMsgs, _ := origin["messages"].([]any)
	if len(origMsgs) != len(msgs) {
		t.Fatalf("返回的原始对象必须保留全部消息，got %d want %d", len(origMsgs), len(msgs))
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("改写后不是合法 JSON：%v", err)
	}
	newMsgs, _ := got["messages"].([]any)
	if len(newMsgs) >= len(msgs) {
		t.Fatalf("请求体应被裁剪，got %d want < %d", len(newMsgs), len(msgs))
	}
	// 会话键基于原始对象 ⇒ 与裁剪前一致。
	want := maasSessionKeyFromPayload(map[string]any{"messages": msgs})
	gotKey := maasSessionKeyFromPayload(origin)
	if want == "" || gotKey != want {
		t.Fatalf("会话键受裁剪影响：want %q got %q", want, gotKey)
	}
	// 改写结果里的会话键也必须来自原始对象。
	if prep.SessionKey != want {
		t.Fatalf("改写结果的会话键必须基于原始对象：want %q got %q", want, prep.SessionKey)
	}
}

// TestPrepareUpstreamBody_SessionKeyUnaffectedByHardTrim 极端预算下会话键仍必须
// 基于客户端原文，而不是裁剪后的对象。
//
// 普通预算下裁剪保留头部，头条 user 消息仍在 ⇒ 用裁剪后的对象派生也会得到同一个
// 键，测不出回归。因此构造必须让首条 user 消息真的离开保留段。
//
// 2026-11-30 注意：正文截断移除后，「头尾合计超预算」会直接放行（不再裁剪），
// 所以本用例改走「只保留尾部」退化分支——头尾合计能压进预算，但中间段全被裁掉，
// 首条 user 消息（属于中间段）随之丢失，两种派生的差别因此暴露。
//
// 2026-11-30 注意：本用例在裁剪语义变化后仍要求「确实发生裁剪」，因此必须
// 关闭摘要——摘要启用时首次超预算且无缓存摘要会推迟裁剪（本轮不裁）。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-30；改动原因：正文截断移除 + 推迟裁剪后重建构造。
func TestPrepareUpstreamBody_SessionKeyUnaffectedByHardTrim(t *testing.T) {
	resetContextBudget(t)
	withContextSummaryDisabled(t)
	// 预算 10000：头 2 条（system 100 + 首条 assistant 100）与尾部 12 条
	// （各 100）合计远小于预算 ⇒ 不触发放行；中间 60 条各 3000 = 180000 远超
	// 剩余额度 ⇒ 中间段被整体裁掉。首条 user 放在中间段最前部（紧贴头部之后），
	// 会被裁掉 ⇒ 裁剪前后的会话键必然不同。
	setContextCharBudget(10000)

	msgs := make([]any, 0, 80)
	msgs = append(msgs, map[string]any{"role": "system", "content": strings.Repeat("s", 100)})
	msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("h", 100)})
	// 2026-11-30：head 由 2 调至 4，头部保留区覆盖前 4 条。首条 user 若紧跟
	// system 会落进 head 区而永不被裁，本用例就测不出「会话键基于原文」。
	// 因此先补 2 条小消息把 head 区填满，再放 FIRST-REQUEST。
	msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("p", 100)})
	msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("q", 100)})
	// 首条 user 位于 head 区之后、被裁掉的中间段最前部。
	msgs = append(msgs, map[string]any{"role": "user", "content": "FIRST-REQUEST"})
	for i := 0; i < 60; i++ {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("m", 3000)})
	}
	// 尾部条数必须 >= contextKeepTailMessages（当前 20），否则被裁的会是尾部本身。
	for i := 0; i < 24; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("t", 100)})
	}
	body, _ := json.Marshal(map[string]any{"model": "minimax-m3.1-flash", "messages": msgs})
	prep := prepareUpstreamBody(body, "minimax-m3.1-flash")

	want := maasSessionKeyFromPayload(map[string]any{"messages": msgs})
	if want == "" {
		t.Fatal("原始请求体必须能派生会话键")
	}
	if prep.SessionKey != want {
		t.Fatalf("会话键必须基于裁剪前的客户端原文：want %q got %q", want, prep.SessionKey)
	}
	// 反证：裁剪后的对象确实派生出不同的键（否则本用例测不出回归）。
	var trimmed map[string]any
	if err := json.Unmarshal(prep.Body, &trimmed); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	tm, _ := trimmed["messages"].([]any)
	if len(tm) >= len(msgs) {
		t.Fatalf("本用例要求确实发生了裁剪，实际 kept=%d/%d", len(tm), len(msgs))
	}
	if got := maasSessionKeyFromPayload(trimmed); got == want {
		t.Fatalf("裁剪后的对象必须派生出不同的会话键（否则测不出回归），got %q", got)
	}
}

// sameMessage 比较两条消息是否完全相同。
func sameMessage(a, b any) bool {
	am, ok1 := a.(map[string]any)
	bm, ok2 := b.(map[string]any)
	if !ok1 || !ok2 {
		return false
	}
	ac, _ := am["content"].(string)
	bc, _ := bm["content"].(string)
	return ac == bc
}
