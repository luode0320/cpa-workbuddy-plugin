package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// buildHistoryMessages 构造「system + 用户任务 + N 轮工具调用」的 messages 原文。
//
// 每轮由一条助手工具调用与一条工具返回组成；bigEvery 控制大返回的出现间隔
// （0 表示全部用小返回），facts 给指定轮次的工具返回加上可检索的事实标记。
// [参数] turnCount: 工具轮数；bigEvery: 每隔多少轮放一条 12,000 字符的大返回；
// systemText: 系统指令；smallSize: 小返回填充长度；facts: 轮次 → 事实标记；latestMark: 末轮追加标记。
// [返回] messages JSON 原文。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，测试 200 轮工具历史裁剪行为。
func buildHistoryMessages(turnCount, bigEvery int, systemText string, smallSize int, facts map[int]string, latestMark string) json.RawMessage {
	var msgs []map[string]any
	if systemText != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": systemText})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "请在 /srv/app 里持续调用工具排查问题，直到得出结论。"})
	for i := 0; i < turnCount; i++ {
		callID := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
				"id": callID, "type": "function",
				"function": map[string]any{"name": "read_file", "arguments": fmt.Sprintf("{\"path\":\"/srv/app/item-%d.go\"}", i)},
			}}},
		)
		var body string
		switch {
		case i == 0 && bigEvery == 0:
			body = "HEAD-EARLIEST-0 " + strings.Repeat("早期日志;", 300) + " END-EARLIEST-0"
		case bigEvery > 0 && i%bigEvery == 0:
			body = fmt.Sprintf("HEAD-BIG-%d ", i) + strings.Repeat("0123456789", 1200) + fmt.Sprintf(" TAIL-BIG-%d", i)
		default:
			body = fmt.Sprintf("HEAD-SMALL-%d ", i) + strings.Repeat("x", smallSize) + fmt.Sprintf(" TAIL-SMALL-%d", i)
		}
		if f, ok := facts[i]; ok {
			body = f + " || " + body
		}
		if i == turnCount-1 && latestMark != "" {
			body = body + " " + latestMark
		}
		msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": callID, "content": body})
	}
	raw, _ := json.Marshal(msgs)
	return raw
}

// TestClipMiddleBoundaries 校验中段截断的边界：不超限原样、超限不撕裂字符、任何 limit 都不越界。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，消息级裁剪与工具返回瘦身的公共辅助边界。
func TestClipMiddleBoundaries(t *testing.T) {
	const marker = "\n…[测试省略 %d 字符]…\n"
	if got := clipMiddle("短文本", 10, marker); got != "短文本" {
		t.Fatalf("未超限应原样返回，实际 %q", got)
	}
	for _, limit := range []int{0, 1, 5, 10, 20, 40} {
		got := clipMiddle(strings.Repeat("测😀", 500), limit, marker)
		if n := utf8.RuneCountInString(got); n > limit {
			t.Fatalf("limit=%d 时返回 %d 字符", limit, n)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("limit=%d 时返回非法 UTF-8", limit)
		}
	}
	long := "HEAD-" + strings.Repeat("中", 10000) + "-TAIL"
	got := clipMiddle(long, 200, marker)
	if !strings.HasPrefix(got, "HEAD-") || !strings.HasSuffix(got, "-TAIL") {
		t.Fatalf("应保留首尾，实际前缀 %q 后缀 %q", got[:10], got[len(got)-10:])
	}
	if !strings.Contains(got, "测试省略") {
		t.Fatal("应包含省略标记")
	}
	if n := utf8.RuneCountInString(got); n > 200 {
		t.Fatalf("返回 %d 字符，超过 limit 200", n)
	}
}

// TestBuildPromptReserveTrimsToolOutputsKeepsMiddleFact 校验 200 轮工具历史超限时
// 先做单条工具返回瘦身：全部轮次骨架与中段事实保留、system 完整、总长在预留后的预算内。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，复现真实流量形态并验证不丢中段事实。
func TestBuildPromptReserveTrimsToolOutputsKeepsMiddleFact(t *testing.T) {
	const reserve = 5000
	sysHead := "SYS-HEAD-规则起始"
	sysTail := "SYS-TAIL-规则结尾"
	sys := sysHead + "\n" + strings.Repeat("系统指令填充。", 8000) + "\n" + sysTail
	facts := map[int]string{100: "key-fact: 青松绿 #3C8C4A"}
	raw := buildHistoryMessages(200, 8, sys, 240, facts, "LATEST-MARK-199")

	origLen := utf8.RuneCountInString(string(raw))
	if origLen <= promptCharLimit {
		t.Fatalf("用例前提不成立：原始请求只有 %d 字符", origLen)
	}
	got, err := buildPromptWithReserve(raw, reserve)
	if err != nil {
		t.Fatalf("折叠失败：%v", err)
	}
	if n := utf8.RuneCountInString(got); n > promptCharLimit-reserve {
		t.Fatalf("裁剪后 %d 字符，超过预算 %d", n, promptCharLimit-reserve)
	}
	if !strings.Contains(got, sysHead) || !strings.Contains(got, sysTail) {
		t.Fatal("系统指令首尾必须完整保留")
	}
	if !strings.Contains(got, "青松绿 #3C8C4A") {
		t.Fatal("第 100 轮的中段事实必须保留，不能被裁剪删除")
	}
	if !strings.Contains(got, "LATEST-MARK-199") {
		t.Fatal("最新一轮工具返回必须保留")
	}
	if !strings.Contains(got, "工具返回过长，已省略中间") {
		t.Fatal("超大工具返回应留下瘦身省略标记")
	}
	if strings.Contains(got, "已省略最早") {
		t.Fatal("瘦身后能装下时不应丢弃任何轮次")
	}
	if c := strings.Count(got, "助手：调用工具 read_file"); c != 200 {
		t.Fatalf("200 轮工具调用记录都应保留，实际 %d", c)
	}
	if c := strings.Count(got, "工具返回："); c != 200 {
		t.Fatalf("200 轮工具返回都应保留，实际 %d", c)
	}
}

// TestBuildPromptReserveDropsOldestTurnsKeepsLatest 校验瘦身后仍超限时从最旧整组丢弃：
// 保留连续尾部轮次、system 与最新消息完整，并带显式省略标记与约束。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，验证超限丢弃只发生在最旧轮次。
func TestBuildPromptReserveDropsOldestTurnsKeepsLatest(t *testing.T) {
	const reserve = 300
	facts := map[int]string{100: "MID-FACT-100"}
	raw := buildHistoryMessages(200, 0, "SYS-ONLY-MARK", 1480, facts, "LATEST-END-MARK")
	if utf8.RuneCountInString(string(raw)) <= promptCharLimit {
		t.Fatalf("用例前提不成立：原始请求只有 %d 字符", utf8.RuneCountInString(string(raw)))
	}
	got, err := buildPromptWithReserve(raw, reserve)
	if err != nil {
		t.Fatalf("折叠失败：%v", err)
	}
	if n := utf8.RuneCountInString(got); n > promptCharLimit-reserve {
		t.Fatalf("裁剪后 %d 字符，超过预算 %d", n, promptCharLimit-reserve)
	}
	for _, want := range []string{"SYS-ONLY-MARK", "LATEST-END-MARK", "MID-FACT-100", "已省略最早", "只能依据上面可见的内容作答"} {
		if !strings.Contains(got, want) {
			t.Fatalf("裁剪结果缺少 %q", want)
		}
	}
	if strings.Contains(got, "HEAD-EARLIEST-0") {
		t.Fatal("最旧轮次应被整体丢弃")
	}
	if strings.Index(got, "已省略最早") > strings.Index(got, "工具返回：") {
		t.Fatal("省略标记应位于对话记录开头")
	}
	// 保留轮次必须是连续尾部：找到第一个保留轮次 k 后，k..199 轮标记都应存在，k-1 不存在。
	firstKept := -1
	for i := 0; i < 200; i++ {
		if strings.Contains(got, fmt.Sprintf("HEAD-SMALL-%d ", i)) {
			firstKept = i
			break
		}
	}
	if firstKept <= 0 {
		t.Fatalf("应丢弃部分最旧轮次并保留尾部，firstKept=%d", firstKept)
	}
	if strings.Contains(got, fmt.Sprintf("HEAD-SMALL-%d ", firstKept-1)) {
		t.Fatalf("第 %d 轮不应被保留", firstKept-1)
	}
	for i := firstKept; i < 200; i++ {
		mark := fmt.Sprintf("TAIL-SMALL-%d", i)
		if i == 199 {
			mark = "LATEST-END-MARK"
		}
		if !strings.Contains(got, mark) {
			t.Fatalf("保留尾部第 %d 轮不完整：缺少 %q", i, mark)
		}
	}
	// 每条保留工具返回都不应被拦腰切断（1500 字符未达瘦身上限）。
	if strings.Contains(got, "工具返回过长，已省略中间") {
		t.Fatal("未达单条瘦身上限的工具返回不应被截断")
	}
}

// TestBuildPromptReserveSingleToolOversize 校验单条超长工具返回只截断自身并保留首尾。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，验证单条瘦身路径。
func TestBuildPromptReserveSingleToolOversize(t *testing.T) {
	body := "HEAD-TOOL " + strings.Repeat("日志", 150000) + " TAIL-TOOL"
	raw, _ := json.Marshal([]map[string]any{
		{"role": "system", "content": "系统规则"},
		{"role": "user", "content": "读一下日志"},
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
			"id": "call_1", "type": "function",
			"function": map[string]any{"name": "read_file", "arguments": "{\"path\":\"/var/log/app.log\"}"},
		}}},
		{"role": "tool", "tool_call_id": "call_1", "content": body},
	})
	got, err := buildPromptWithReserve(raw, 0)
	if err != nil {
		t.Fatalf("折叠失败：%v", err)
	}
	if n := utf8.RuneCountInString(got); n > promptCharLimit {
		t.Fatalf("结果 %d 字符超过上限", n)
	}
	if n := utf8.RuneCountInString(got); n > 8000 {
		t.Fatalf("单条工具返回瘦身后总长应很小，实际 %d", n)
	}
	for _, want := range []string{"HEAD-TOOL", "TAIL-TOOL", "工具返回过长，已省略中间"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q", want)
		}
	}
}

// TestBuildPromptReserveOversizeSystemClipsSystemOnly 校验 system 自身超长时只截断 system 段并留标记。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，系统指令不再写死占用固定头部。
func TestBuildPromptReserveOversizeSystemClipsSystemOnly(t *testing.T) {
	// system 自身约 28 万字符，连同用户消息超过「上限 - 预留」才会触发裁剪。
	sys := "SYS-HEAD " + strings.Repeat("规则", 140000) + " SYS-TAIL"
	raw, _ := json.Marshal([]map[string]any{
		{"role": "system", "content": sys},
		{"role": "user", "content": "USER-QUESTION-MARK"},
	})
	got, err := buildPromptWithReserve(raw, 1000)
	if err != nil {
		t.Fatalf("折叠失败：%v", err)
	}
	if n := utf8.RuneCountInString(got); n > promptCharLimit-1000 {
		t.Fatalf("结果 %d 字符超过预算", n)
	}
	for _, want := range []string{"SYS-HEAD", "SYS-TAIL", "系统指令过长，已省略中间", "USER-QUESTION-MARK"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q", want)
		}
	}
}

// TestBuildPromptReserveIncludesTailSections 校验预留预算让尾部工具规则与纠正指令完整保留。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 23:10:00；改动原因：新增，验证工具规则不会被兜底裁剪从末尾截断。
func TestBuildPromptReserveIncludesTailSections(t *testing.T) {
	raw := buildHistoryMessages(200, 0, "SYS-MARK", 1480, map[int]string{100: "MID-FACT-100"}, "LATEST-END-MARK")
	toolSection := toolPromptSection([]toolCallSpec{{
		Name:        "read_file",
		Description: "读取文件",
		Parameters:  json.RawMessage("{\"type\":\"object\",\"properties\":{\"path\":{\"type\":\"string\"}}}"),
	}})
	reserve := utf8.RuneCountInString(toolSection) + utf8.RuneCountInString(toolRetryHint)
	prompt, err := buildPromptWithReserve(raw, reserve)
	if err != nil {
		t.Fatalf("折叠失败：%v", err)
	}
	final := prompt + toolSection + toolRetryHint
	if n := utf8.RuneCountInString(final); n > promptCharLimit {
		t.Fatalf("追加尾部固定段后总长 %d 超过上游上限 %d", n, promptCharLimit)
	}
	for _, want := range []string{"【工具调用规则】", "禁止重复调用同一个工具", "【纠正要求】", "LATEST-END-MARK"} {
		if !strings.Contains(final, want) {
			t.Fatalf("最终提示词缺少 %q", want)
		}
	}
}
