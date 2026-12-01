package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPrepareUpstreamBodyAppliesContextBudget 锁定裁剪已接入 prepareUpstreamBody。
//
// 背景：移植 traework 的 context_budget.go 后，曾把接入点写成
// `if budget := 0; budget > 0 {` 这样的恒假分支，全量门禁仍 exit=0 ——
// 说明裁剪模块自身测试再完整，也覆盖不到「是否真的被主流程调用」。
// 本用例直接构造超预算 messages 走 prepareUpstreamBody，断言输出确实变短。
func TestPrepareUpstreamBodyAppliesContextBudget(t *testing.T) {
	old := contextCharBudget
	contextCharBudget = 12000
	defer func() { contextCharBudget = old }()

	sa := &storedAuth{}
	// 60 条各 500 字符的消息，总计约 30000 字符，远超 12000 预算。
	// workbuddy 的 messageChars 只统计 content 数组里的 text 字段，
	// 因此必须用同仓库 mkMsg 的 text-parts 形态构造。
	msgs := make([]any, 0, 60)
	for i := 0; i < 60; i++ {
		msgs = append(msgs, mkMsg("user", strings.Repeat("x", 500)))
	}
	body, _ := json.Marshal(map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": msgs,
	})

	out := prepareUpstreamBody(body, nil, sa, "deepseek-v4.1-flash")

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	got := parsed["messages"].([]any)
	if len(got) >= len(msgs) {
		t.Fatalf("超预算时 messages 未裁剪：len(out)=%d len(in)=%d", len(got), len(msgs))
	}
	if chars := messageCharsAny(got); chars > 12000 {
		t.Fatalf("裁剪后仍超预算：chars=%d budget=12000", chars)
	}
}

// TestPrepareUpstreamBodyContextBudgetZeroDisables 锁定预算为 0 时关闭裁剪。
func TestPrepareUpstreamBodyContextBudgetZeroDisables(t *testing.T) {
	old := contextCharBudget
	contextCharBudget = 0
	defer func() { contextCharBudget = old }()

	sa := &storedAuth{}
	msgs := []any{}
	for i := 0; i < 20; i++ {
		msgs = append(msgs, mkMsg("user", strings.Repeat("y", 1000)))
	}
	body, _ := json.Marshal(map[string]any{"model": "m", "messages": msgs})

	out := prepareUpstreamBody(body, nil, sa, "m")
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	if got := len(parsed["messages"].([]any)); got != len(msgs) {
		t.Fatalf("budget=0 应关闭裁剪，got %d want %d", got, len(msgs))
	}
}
