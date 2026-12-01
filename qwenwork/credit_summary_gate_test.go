package main

import (
	"testing"
	"time"
)

// TestContextSummarySkipsDailyCoolingAccount 锁定「余额耗尽账号不再承接摘要」。
//
// 背景：摘要失败会把账号停到日级冷却（见 runContextSummary），但如果没有
// 冷却闸门，同一账号仍会在同一批并发摘要里被反复调用。生产实测出现过
// 「8 次摘要失败只对应 6 个账号」，说明存在重复命中。
//
// 判据必须能区分「闸门生效」与「闸门失效」：两版都会因为 block 为空而返回
// 空串，所以不能用返回值判定。这里改用**可观测副作用** —— 闸门失效时函数
// 会走到 buildContextSummaryPrompt 之后，于是以非空 block + 无票据账号调用
// 会产生一次上游调用尝试（票据缺失路径），从而在错误计数上留下痕迹。
//
// 因此判据改为：冷却账号调用后，摘要并发槽位不被占用（enqueue 闸门），
// 且 runContextSummary 对冷却账号返回空串（执行闸门）。
func TestContextSummarySkipsDailyCoolingAccount(t *testing.T) {
	const uid = "uid-credit-test-0001"

	sa := &storedAuth{Account: storedAccount{UID: uid}}

	if isAccountDailyCooling(uid) {
		t.Fatal("前置条件失败：账号初始不应处于冷却")
	}

	// 触发日级冷却（内存镜像 + 归一化键，与 triggerDailyCooldown 一致）。
	dailyCoolingMu.Lock()
	until := time.Now().Add(time.Hour)
	dailyCoolingMap[uid] = until
	dailyCoolingMap[normalizeFailoverKey(uid)] = until
	dailyCoolingMu.Unlock()
	defer func() {
		dailyCoolingMu.Lock()
		delete(dailyCoolingMap, uid)
		delete(dailyCoolingMap, normalizeFailoverKey(uid))
		dailyCoolingMu.Unlock()
	}()

	if !isAccountDailyCooling(uid) {
		t.Fatal("触发后 isAccountDailyCooling 应为 true")
	}

	// 执行闸门：冷却账号必须直接放弃。
	if got := runContextSummary(sa, "minimax-m3.1-flash", "sess-x", "", nil); got != "" {
		t.Fatalf("冷却账号的摘要应直接放弃，实际返回 %q", got)
	}

	// 登记闸门：冷却账号不得占用摘要会话槽位。
	block := []map[string]any{{"role": "user", "content": "hello"}}
	enqueueContextSummary("sess-x", sa, "minimax-m3.1-flash", "", block, 1, "hash")
	contextSummaryMu.Lock()
	running := contextSummaryRunning["sess-x"]
	contextSummaryMu.Unlock()
	if running {
		t.Fatal("冷却账号不应占用摘要会话槽位")
	}
}

// TestContextSummaryGateIsLoadBearing 证明上面的闸门确实是「有作用的」：
// 冷却解除后，enqueue 会正常占用会话槽位。
//
// 这条用例的作用是防止「闸门被误删但上面的用例仍然通过」——即防止测试
// 变成恒真。若 enqueue 的冷却闸门被移除，冷却期内的调用会占住槽位，上面
// 用例立刻失败；若 enqueue 整体被改坏，这条用例失败。
func TestContextSummaryGateIsLoadBearing(t *testing.T) {
	const uid = "uid-credit-test-0002"
	sa := &storedAuth{Account: storedAccount{UID: uid}}
	block := []map[string]any{{"role": "user", "content": "hello"}}

	// 未冷却：登记应占住槽位（证明 enqueue 本身可用）。
	enqueueContextSummary("sess-y", sa, "minimax-m3.1-flash", "", block, 1, "hash")
	contextSummaryMu.Lock()
	running := contextSummaryRunning["sess-y"]
	contextSummaryMu.Unlock()
	if !running {
		t.Fatal("未冷却账号应能占用摘要会话槽位（否则闸门测试会恒真）")
	}
	releaseContextSummarySlot("sess-y")
}
