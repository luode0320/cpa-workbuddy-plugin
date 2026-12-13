// upstream_busy_test.go 锁定「上游拥堵不罚号」的端到端语义：
// 渠道级容量满载（6021 / queue.full）与模型级限流（6004）都不得把账号写盘
// 禁用。这是高峰期可用性的核心防线——一罚号就会缩小可用池并放大拥堵。
//
// 生产依据（参考实现 linguo2625469/workbuddy2api-panel 记录的 2026-10-15
// 实案）：把渠道满载当普通限流逐号冷却，2 秒内即可绞杀整池 DeepSeek 号。
//
// 2026-12-13 退役写盘禁用后的语义变化：原「写盘禁用门限」三例
// （TestDisableThresholdRequiresConsecutiveFailures /
// TestDisableThresholdConfigurableToOne /
// TestModelRateLimitNeverDisablesEvenAtThreshold）与「探活兜底」一例
// （TestProbeTargetsFallbackModelWhenMarkerMissing）随那条链路整体退役。
// 本文件改为锁定退役后仍然成立的三条契约：
//   1. 拥堵零副作用（不写盘、不冷却）；
//   2. 模型级限流只冷该模型；
//   3. 连续失败只写内存冷却、永不写盘禁用（取代原门限用例）。
package main

import "testing"

// TestQueueFullDoesNotDisableAccount 验证渠道满载在记账落点上零副作用：
// 不写盘、不入冷却，账号保持原状。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-31；改动原因：新增，锁定拥堵免罚。
func TestQueueFullDoesNotDisableAccount(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("busy-1", "idx-busy-1", map[string]any{"note": "healthy"})

	body := `{"code":6021,"msg":"queue.full.title"}`
	if noteAccountFailureForModel("busy-1", "glm-4.6", 429, body) {
		t.Fatal("渠道满载不得计入冷却")
	}
	// 1. 绝不写盘：禁用会让健康号退出路由。
	if got := h.writeCount(); got != 0 {
		t.Fatalf("渠道满载写盘次数 = %d, want 0", got)
	}
	// 2. 盘上 disabled 保持原值（fake host 初始为 false）。
	if doc := h.docOf("idx-busy-1"); doc["disabled"] == true {
		t.Fatalf("渠道满载不得把账号置为 disabled: %v", doc)
	}
	// 3. 内存也不得留下冷却状态，否则路由层仍会跳过该号。
	if _, _, ok := failoverStateSnapshot("busy-1"); ok {
		t.Fatal("渠道满载不得留下冷却状态")
	}
	if isAccountCoolingDown("busy-1") {
		t.Fatal("渠道满载后账号不应处于冷却")
	}
}

// TestModelRateLimitCoolsModelButKeepsAccount 验证 6004 的「只隔离模型」语义：
// 该模型进入账号×模型冷却，但账号本身不被禁用、账号级冷却也不被污染。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-31；改动原因：新增，锁定模型级限流的禁用边界。
func TestModelRateLimitCoolsModelButKeepsAccount(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("mr-1", "idx-mr-1", map[string]any{"note": "healthy"})

	body := `{"code":6004,"message":"usage exceeds frequency limit, will reset at 2026-10-31 20:00:00"}`
	if !noteAccountFailureForModel("mr-1", "glm-4.6", 429, body) {
		t.Fatal("模型级限流应冷却该模型")
	}
	// 1. 账号健康，绝不写盘禁用。
	if got := h.writeCount(); got != 0 {
		t.Fatalf("模型级限流写盘次数 = %d, want 0", got)
	}
	if doc := h.docOf("idx-mr-1"); doc["disabled"] == true {
		t.Fatalf("模型级限流不得禁用账号: %v", doc)
	}
	// 2. 该模型必须被隔离，否则同一模型会被反复撞。
	if !isAuthModelCoolingDown("mr-1", "glm-4.6") {
		t.Fatal("模型级限流必须把该模型置入账号×模型冷却")
	}
	// 3. 同账号的其它模型必须不受影响——这正是「切模型即可用」的含义。
	if isAuthModelCoolingDown("mr-1", "deepseek-v4.1-flash") {
		t.Fatal("模型级限流不得牵连同账号的其它模型")
	}
	// 4. 账号级冷却不得被污染：否则该号会从所有模型上被摘掉。
	if count, _, ok := failoverStateSnapshot("mr-1"); ok && count > 0 {
		t.Fatalf("账号级冷却计数 = %d, want 0", count)
	}
}

// TestQueueFullStreamFramePartOfPath 验证拥堵帧在流式错误帧提取后仍能被
// 归类为拥堵：这是「识别 → 分类」链路的接缝，任何一侧改动导致形态不匹配，
// 都会让拥堵重新落回账号级失败。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-31；改动原因：新增，锁定帧提取与分类的衔接。
func TestQueueFullStreamFramePartOfPath(t *testing.T) {
	frame := `{"code":6021,"msg":"queue.full.title"}`
	text := sseErrorFrame(frame)
	if text == "" {
		t.Fatal("顶层拥堵帧必须被识别为错误帧，否则会被当正文透传")
	}
	if scope := classifyUpstreamFailure(200, text); scope != failureScopeUpstreamBusy {
		t.Fatalf("识别后的拥堵帧分类 = %v, want upstream_busy", scope)
	}
}

// TestRepeatedFailuresNeverDisableAccount 取代退役前的「写盘禁用门限」用例。
//
// 原用例锁定的是「连续失败达门限才写盘禁用」；退役写盘禁用后这条契约不复存在，
// 但它背后的真实诉求仍然成立：连续失败不得把账号从宿主路由里摘掉。
// 现在这条诉求由「永不写盘」来保证——失败只进内存冷却阶梯，到期自动回路由。
//
// 这条用例同时承担变异验证职责：把 recordFailureScoped 的落盘副作用加回来
// （或让任一失败路径调用 disableAccountForFailover 类写盘逻辑）时，它必须 FAIL。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代退役的门限用例。
func TestRepeatedFailuresNeverDisableAccount(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("th-1", "idx-th-1", nil)

	// 连续 5 次账号级失败（5xx），远超退役前的门限 3。
	for i := 0; i < 5; i++ {
		if !noteAccountFailureForModel("th-1", "glm-4.6", 500, "upstream 500: internal error") {
			t.Fatal("5xx 应计入冷却")
		}
	}
	// 1. 写盘次数必须恒为 0：失败永不落到盘上。
	if got := h.writeCount(); got != 0 {
		t.Fatalf("连续失败写盘次数 = %d, want 0（退役后不得再写盘禁用）", got)
	}
	// 2. 盘上 disabled 必须保持原值。
	if doc := h.docOf("idx-th-1"); doc["disabled"] == true {
		t.Fatalf("连续失败不得写盘禁用账号: %v", doc)
	}
	// 3. 盘上不得出现退役前的归属标记。
	doc := h.docOf("idx-th-1")
	for _, key := range []string{"failover_disable", "failover_disable_model", "failover_disable_at"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("退役后的盘上不得出现 %s: %v", key, doc)
		}
	}
	// 4. 冷却阶梯必须照常累加：退役的是写盘，不是冷却。
	count, _, ok := failoverStateSnapshot("th-1")
	if !ok || count < 5 {
		t.Fatalf("账号级冷却计数 = %d (ok=%v), want >= 5", count, ok)
	}
}

// TestModelRateLimitNeverDisablesEvenAfterRepeatedHits 取代退役前的
// 「模型级限流豁免优先于门限」用例。
//
// 退役后不再有门限，因此该契约改由更强的形式表达：模型级限流无论命中多少次，
// 都不得污染账号级冷却、不得写盘、不得禁用账号。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代退役的门限豁免用例。
func TestModelRateLimitNeverDisablesEvenAfterRepeatedHits(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("mr-2", "idx-mr-2", nil)

	body := `{"code":6004,"message":"usage exceeds frequency limit"}`
	for i := 0; i < 5; i++ {
		noteAccountFailureForModel("mr-2", "glm-4.6", 429, body)
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("模型级限流写盘次数 = %d, want 0", got)
	}
	if doc := h.docOf("idx-mr-2"); doc["disabled"] == true {
		t.Fatalf("模型级限流不得禁用账号: %v", doc)
	}
	// 账号级冷却必须干净：模型级限流与账号健康无关。
	if count, _, ok := failoverStateSnapshot("mr-2"); ok && count > 0 {
		t.Fatalf("模型级限流污染了账号级冷却, count=%d", count)
	}
	// 该模型仍然必须被隔离。
	if !isAuthModelCoolingDown("mr-2", "glm-4.6") {
		t.Fatal("模型级限流必须把该模型置入账号×模型冷却")
	}
}
