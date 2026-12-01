// context_clamp_test.go 锁定「正文截断已移除、头尾超预算时放行全量透传」这条契约。
//
// 历史（2026-11-29）：曾为解决「头 2 条 + 尾 12 条合计超预算时删无可删」引入
// clampMessagesToBudget，把保留段正文按字节截短以压进预算。
//
// 移除（2026-11-30）：该保底在生产与 workbuddy 两侧日志里 clamped=true 累计 0 次
// （104 次裁剪全部 clamped=false）；且它服务的假设「压小输入能降首字」已在受控
// 实验中证伪（cache_ratio=1.000 时首字仍 19s）。正文截断还不追加任何标记，模型
// 拿到半句话却无从察觉，表现为「回答质量莫名下降」，放开只是慢、截断会错。
//
// 当前契约：删消息已压不进预算时**放弃本次裁剪**，请求原样全量透传，由上游
// 静默钳制兜底。clamped 字段恒为 false，仅保留以兼容日志格式。
package main

import (
	"strings"
	"testing"
)

// TestPlanContextTrim_TailAloneExceedsBudget 锁定「尾部单条巨型消息」仍能靠删条压进预算。
//
// 构造：尾部 12 条各 40K 字符 = 480K，已超 460K 预算。shrinkTailToBudget 会先把
// 尾部删到只剩能装下的条数，因此走正常删消息路径即可压进预算，不依赖已移除的
// 正文截断。本用例锁定的契约是「结果必须进预算 + 最后一条逐字保留」。
func TestPlanContextTrim_TailAloneExceedsBudget(t *testing.T) {
	const budget = 460000
	msgs := make([]map[string]any, 0, 182)
	for i := 0; i < 170; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("a", 100)})
	}
	for i := 0; i < 12; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("b", 40000)})
	}
	lastContent := msgs[len(msgs)-1]["content"].(string)

	plan, ok := planContextTrim(msgs, budget)
	if !ok {
		t.Fatal("超预算时必须返回裁剪方案")
	}
	got := messageChars(plan.kept)
	if got > budget {
		t.Fatalf("裁剪后仍超预算：%d > %d（裁剪形同虚设）", got, budget)
	}
	// 最后一条是当前轮次，必须逐字保留。
	last := plan.kept[len(plan.kept)-1]["content"].(string)
	if last != lastContent {
		t.Fatalf("最后一条（当前轮次）不得被截断，got len=%d want len=%d", len(last), len(lastContent))
	}
}

// TestPlanContextTrim_HeaderTailExceedsBudgetFallsBackToTail 锁定「头尾合计超预算时
// 降级到只保留尾部」——与 workbuddy / traework 逐行一致。
//
// 构造：头 2 条各 30K + 中部 27 条小消息 + 尾部单条 60K，共 30 条，头尾合计 120K
// 已超 100K 预算且尾部削无可削 ⇒ 触发退化分支。
//
// 2026-11-30：条数由 20 提到 30。head/tail 调至 4/20 后，`len <= head+tail+1=25`
// 会走「条数太少不裁剪」的早退分支，原构造（20 条）不再能到达退化分支。
//
// 契约（两条）：
//  1. **不得改写任何消息正文**——正文截断已移除，任何路径都不许动 content；
//  2. 结果是「只保留尾部」：头部两条不在结果里，最后一条（当前轮次）逐字保留。
func TestPlanContextTrim_HeaderTailExceedsBudgetFallsBackToTail(t *testing.T) {
	const budget = 100000
	msgs := make([]map[string]any, 0, 30)
	// 头部两条：system + 首轮 assistant，各 30K。退化分支下头部仍然保留——
	// 任务定义不能丢；被丢的是中间历史（是删条，不是正文截断）。
	msgs = append(msgs, map[string]any{"role": "system", "content": strings.Repeat("s", 30000)})
	msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("u", 30000)})
	for i := 0; i < 27; i++ {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": strings.Repeat("a", 100)})
	}
	// 尾部单条 60K：shrinkTailToBudget 至少保留最后一条，削无可削。
	msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("c", 60000)})

	// 先留一份原始正文快照，用于校验「一条都没被改写」。
	orig := make([]string, len(msgs))
	for i, m := range msgs {
		orig[i], _ = m["content"].(string)
	}

	plan, ok := planContextTrim(msgs, budget)
	if !ok {
		t.Fatal("头尾超预算时必须返回裁剪方案（退化到只保留尾部），而不是放弃裁剪")
	}
	// 契约 1：任何消息的正文都不得被改写。
	for i, m := range plan.kept {
		c, _ := m["content"].(string)
		// 结果里的每条消息都必须能在原文里逐字找到（说明只是删条，没有改内容）。
		found := false
		for _, o := range orig {
			if c == o {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("第 %d 条正文被改写：正文截断已移除，不得改动任何消息内容（len=%d）", i, len(c))
		}
	}
	// 契约 2：即使退化到只保留尾部，头部（system + 首轮）也必须保留——
	// 它们是任务定义，丢了模型会失去身份与原始目标。
	if len(plan.kept) >= len(msgs) {
		t.Fatalf("必须删掉大部分历史，实际 kept=%d/%d", len(plan.kept), len(msgs))
	}
	if role, _ := plan.kept[0]["role"].(string); role != "system" {
		t.Fatalf("退化分支必须保留 system，kept[0]=%q", role)
	}
	if c, _ := plan.kept[0]["content"].(string); c != orig[0] {
		t.Fatal("system 必须逐字保留")
	}
	if c, _ := plan.kept[1]["content"].(string); c != orig[1] {
		t.Fatal("首轮消息必须逐字保留")
	}
	// 契约 3：最后一条（当前轮次）必须逐字保留。
	if got, _ := plan.kept[len(plan.kept)-1]["content"].(string); got != orig[len(orig)-1] {
		t.Fatal("当前轮次必须逐字保留")
	}
}

// TestPlanContextTrim_TooFewMessagesPassesThrough 锁定「消息条数不足以删时放行」。
//
// 条数 <= head+tail+1 时，删任何一条都会破坏上下文完整性。旧实现走正文截断强行
// 压缩，现在直接放行。
func TestPlanContextTrim_TooFewMessagesPassesThrough(t *testing.T) {
	const budget = 1000
	msgs := []map[string]any{
		{"role": "system", "content": strings.Repeat("s", 500)},
		{"role": "user", "content": strings.Repeat("u", 500)},
		{"role": "user", "content": "current turn"},
	}
	plan, ok := planContextTrim(msgs, budget)
	if ok {
		t.Fatalf("条数不足以删时必须放弃裁剪，实际返回了方案（dropped=%d）", plan.dropped)
	}
	if got := msgs[2]["content"].(string); got != "current turn" {
		t.Fatal("当前轮次不得被改动")
	}
}

// TestPlanContextTrim_ClampedIsAlwaysFalse 锁定 clamped 恒为 false。
//
// clamped 曾表示触发了正文截断保底。正文截断已移除，该字段不得再被置 true；
// 若哪天它为 true，说明有人重新引入了正文截断，需要立即复核。
func TestPlanContextTrim_ClampedIsAlwaysFalse(t *testing.T) {
	cases := []struct {
		name   string
		budget int
		build  func() []map[string]any
	}{
		{
			name:   "尾部单条巨型",
			budget: 460000,
			build: func() []map[string]any {
				out := make([]map[string]any, 0, 182)
				for i := 0; i < 170; i++ {
					out = append(out, map[string]any{"role": "user", "content": strings.Repeat("a", 100)})
				}
				for i := 0; i < 12; i++ {
					out = append(out, map[string]any{"role": "user", "content": strings.Repeat("b", 40000)})
				}
				return out
			},
		},
		{
			name:   "头尾合计超预算",
			budget: 100000,
			build: func() []map[string]any {
				out := make([]map[string]any, 0, 20)
				out = append(out, map[string]any{"role": "system", "content": strings.Repeat("s", 30000)})
				out = append(out, map[string]any{"role": "user", "content": strings.Repeat("u", 30000)})
				for i := 0; i < 17; i++ {
					out = append(out, map[string]any{"role": "assistant", "content": strings.Repeat("a", 100)})
				}
				out = append(out, map[string]any{"role": "user", "content": strings.Repeat("c", 60000)})
				return out
			},
		},
		{
			name:   "条数不足以删",
			budget: 1000,
			build: func() []map[string]any {
				return []map[string]any{
					{"role": "system", "content": strings.Repeat("s", 500)},
					{"role": "user", "content": strings.Repeat("u", 500)},
					{"role": "user", "content": "current turn"},
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, _ := planContextTrim(tc.build(), tc.budget)
			if plan.clamped {
				t.Fatal("clamped 必须恒为 false：正文截断已移除，不得重新引入")
			}
		})
	}
}

// TestPlanContextTrim_UnderBudgetStillNoClamp 锁定未超预算时零裁剪、零改写。
func TestPlanContextTrim_UnderBudgetStillNoClamp(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "hi"},
	}
	plan, ok := planContextTrim(msgs, 460000)
	if ok {
		t.Fatalf("未超预算不得裁剪，实际 dropped=%d", plan.dropped)
	}
	if plan.clamped {
		t.Fatal("未超预算不得标记 clamped")
	}
}
