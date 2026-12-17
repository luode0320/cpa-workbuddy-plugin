package main

import (
	"os"
	"testing"
	"time"
)

// 本文件覆盖降职观测的行为：样本集准入、连续两次阈值判定、窗口口径、
// 短请求排除、技能管线排除、低档位排除、开关关闭与只观测哨兵。
//
// 文件放在 test/doubao/ 下由 scripts/cgo-shim-build.py 镜像进 doubao 目录执行：
// 根目录 test/ 之外的 *_test.go 会被 pre_commit_gate.sh 第 4 步阻断。
//
// 复位逻辑放在测试侧，不占用生产代码里的入口。

// resetDegradeTable 清空降职观测状态表。
//
// 表是包级状态，用例之间必须互不污染，否则上一条用例留下的连续计数
// 会让本次的断言莫名其妙地通过或失败。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，用例隔离。
func resetDegradeTable() {
	degradeProbeMu.Lock()
	defer degradeProbeMu.Unlock()
	degradeProbeTable = map[string]degradeProbeState{}
}

// withDegradeProbeEnabled 临时打开降职观测开关，返回恢复函数。
//
// 开关默认关闭：判定口径未经真实流量校准，默认开启会让生产日志
// 出现未经确认的降级结论。
// [参数] t: 测试句柄；enabled: 是否打开。
// [返回] 恢复函数。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，用例可控开关。
func withDegradeProbeEnabled(t *testing.T, enabled bool) func() {
	t.Helper()
	prev, had := os.LookupEnv(degradeProbeEnv)
	if enabled {
		if err := os.Setenv(degradeProbeEnv, "1"); err != nil {
			t.Fatalf("设置环境变量失败：%v", err)
		}
	} else {
		if err := os.Unsetenv(degradeProbeEnv); err != nil {
			t.Fatalf("清除环境变量失败：%v", err)
		}
	}
	return func() {
		if had {
			_ = os.Setenv(degradeProbeEnv, prev)
			return
		}
		_ = os.Unsetenv(degradeProbeEnv)
	}
}

// degradeWorkMode 构造一份高推理档的工作模式样本。
//
// [参数] effort: 推理档位。
// [返回] 生成模式。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，测试夹具。
func degradeWorkMode(effort string) generationMode {
	return generationMode{
		Kind:            "text",
		ModelItemKey:    "9",
		MemoryProfile:   "256k",
		TotalWindow:     "256000",
		ReasoningEffort: effort,
		WorkMode:        true,
	}
}

// degradeLongPrompt 返回一段超过最小长度门槛的提示词。
//
// [参数] 无。
// [返回] 提示词正文。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，测试夹具。
func degradeLongPrompt() string {
	return "请分析下面这段代码的并发缺陷，并给出可验证的修复方案与回归用例。"
}

// degradeNoReasoningSample 构造一份无推理块的高推理档非平凡样本。
//
// [参数] 无。
// [返回] 观测样本。
// 最近修改时间：2026-12-17 13:50:00；改动原因：新增，测试夹具。
func degradeNoReasoningSample() degradeSample {
	return degradeSample{
		Mode:         degradeWorkMode("5"),
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
	}
}

// TestDegradeProbeConsecutive 覆盖连续两次无推理块才判降级。
//
// 高推理档的非平凡请求连续两次没有推理块，才是推理能力被静默剥夺的可观测证据。
// 单次缺席只算嫌疑：它可能是上游偶发。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，TEST-13 连续计数。
func TestDegradeProbeConsecutive(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	sample := degradeNoReasoningSample()

	first := judgeDegrade("auth-1", sample)
	if !first.Applicable {
		t.Fatalf("高推理档的非平凡请求应进入判定样本集，跳过原因 %q", first.Reason)
	}
	if first.Degraded {
		t.Fatal("单次无推理块不得判降级，只算嫌疑")
	}
	if first.Reason != degradeSuspectReason {
		t.Fatalf("未达阈值的原因应为 %q，实际 %q", degradeSuspectReason, first.Reason)
	}

	second := judgeDegrade("auth-1", sample)
	if !second.Degraded {
		t.Fatal("连续第二次无推理块应判降级")
	}

	state, ok := lookupDegradeState("auth-1")
	if !ok {
		t.Fatal("判定后必须留下可读的观测状态")
	}
	if state.consecutive != 2 {
		t.Fatalf("连续无推理块次数应为 2，实际 %d", state.consecutive)
	}
	if state.samples != 2 {
		t.Fatalf("累计样本数应为 2，实际 %d", state.samples)
	}
	if state.degraded != 1 {
		t.Fatalf("累计降级次数应为 1，实际 %d", state.degraded)
	}
	// 判降级后账号进入三十分钟观测窗口。
	if state.degradedUntil.IsZero() {
		t.Fatal("判降级后必须进入降级观测窗口")
	}
	if window := time.Until(state.degradedUntil); window <= 0 || window > degradeCooldownWindow {
		t.Fatalf("观测窗口时长应在 0 与 %v 之间，实际 %v", degradeCooldownWindow, window)
	}
}

// TestDegradeProbeWindowNoRepeatCount 覆盖窗口期内不重复累计降级次数。
//
// 一次降级事件只记一次：窗口内的重复样本不把统计口径放大。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 13:50:00；改动原因：新增，AC-08 窗口不重复计数。
func TestDegradeProbeWindowNoRepeatCount(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	sample := degradeNoReasoningSample()
	judgeDegrade("auth-1", sample)
	judgeDegrade("auth-1", sample)

	state, _ := lookupDegradeState("auth-1")
	if state.degraded != 1 {
		t.Fatalf("窗口期内累计降级次数应仍为 1，实际 %d", state.degraded)
	}

	// 窗口期内再采一次样本：判定标记保持为真，但累计次数不再增加。
	third := judgeDegrade("auth-1", sample)
	if !third.Degraded {
		t.Fatal("窗口期内仍应保持降级标记")
	}
	if !third.InWindow {
		t.Fatal("窗口期内的判定必须标记为窗口内")
	}
	if third.Reason != degradeWindowReason {
		t.Fatalf("窗口内原因应为 %q，实际 %q", degradeWindowReason, third.Reason)
	}

	state, _ = lookupDegradeState("auth-1")
	if state.degraded != 1 {
		t.Fatalf("窗口期内累计降级次数不得增加，实际 %d", state.degraded)
	}
	if state.samples != 3 {
		t.Fatalf("累计样本数应为 3，实际 %d", state.samples)
	}
}

// TestDegradeProbeWindowExpiryResets 覆盖窗口过期后重新开始观察。
//
// 窗口过期后连续计数归零：新一轮的第一次无推理块只算嫌疑。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 13:50:00；改动原因：新增，窗口过期口径。
func TestDegradeProbeWindowExpiryResets(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	rememberDegradeState("auth-3", degradeProbeState{
		consecutive:   2,
		degradedUntil: time.Now().Add(-time.Minute),
		samples:       2,
		degraded:      1,
	})

	state, ok := lookupDegradeState("auth-3")
	if !ok {
		t.Fatal("过期条目仍应可读，由查询动作负责清理")
	}
	if state.consecutive != 0 {
		t.Fatalf("窗口过期后连续计数应归零，实际 %d", state.consecutive)
	}
	if !state.degradedUntil.IsZero() {
		t.Fatal("窗口过期后不应再处于窗口内")
	}

	judgment := judgeDegrade("auth-3", degradeNoReasoningSample())
	if judgment.Degraded {
		t.Fatal("窗口过期后的第一次无推理块不得判降级")
	}
}

// TestDegradeProbeHasReasoningResets 覆盖出现推理块后连续计数归零。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，有推理块不累计。
func TestDegradeProbeHasReasoningResets(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	mode := degradeWorkMode("5")
	judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: false, PromptText: degradeLongPrompt()})

	ok1 := judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: true, PromptText: degradeLongPrompt()})
	if ok1.Degraded {
		t.Fatal("带回推理块的请求不得判降级")
	}

	state, _ := lookupDegradeState("auth-1")
	if state.consecutive != 0 {
		t.Fatalf("出现推理块后连续计数应归零，实际 %d", state.consecutive)
	}
	if state.samples != 2 {
		t.Fatalf("累计样本数应为 2，实际 %d", state.samples)
	}
	if state.degraded != 0 {
		t.Fatalf("累计降级次数应仍为 0，实际 %d", state.degraded)
	}
}

// TestDegradeProbeSimpleRequest 覆盖短请求不参与判定。
//
// 太短的请求常常直接一句话答完，没有推理块是正常的，
// 把它算进降级样本会把统计口径污染。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，TEST-14 短请求排除。
func TestDegradeProbeSimpleRequest(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	judgment := judgeDegrade("auth-1", degradeSample{
		Mode:         degradeWorkMode("5"),
		HasReasoning: false,
		PromptText:   "你好",
	})
	if judgment.Applicable {
		t.Fatal("短请求不得进入判定样本集")
	}
	if judgment.Degraded {
		t.Fatal("短请求不得判降级")
	}
	if judgment.Reason != degradeShortRequestReason {
		t.Fatalf("跳过原因应为 %q，实际 %q", degradeShortRequestReason, judgment.Reason)
	}
}

// TestDegradeProbeSkillPipeline 覆盖技能管线恒不参与判定。
//
// 技能管线恒置 AgentMode 为 2 且 NeedDeepThink 为 0，本来就不产出思考块。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，TEST-15 技能管线排除。
func TestDegradeProbeSkillPipeline(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	judgment := judgeDegrade("auth-1", degradeSample{
		// 技能管线样本刻意带上高档位：这样「技能管线排除」就是唯一防线，
		// 不会被档位门槛顺带拦住，变异验证才抓得住这条判据。
		Mode: generationMode{
			Skill:           skillVideoGen,
			Kind:            "video",
			ReasoningEffort: "5",
		},
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
	})
	if judgment.Applicable {
		t.Fatal("技能管线不得进入判定样本集")
	}
	if judgment.Degraded {
		t.Fatal("技能管线不得判降级")
	}
	if judgment.Reason != degradeSkillPipelineReason {
		t.Fatalf("跳过原因应为 %q，实际 %q", degradeSkillPipelineReason, judgment.Reason)
	}
}

// TestDegradeProbeSkillGuard 覆盖技能管线的恒定低配取值恒不进样本集。
//
// 计划 TEST-18 要求的独立用例：构造技能管线的恒定低配取值，
// 断言技能管线样本始终不进判定样本集。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 13:50:00；改动原因：新增，TEST-18 技能管线守卫。
func TestDegradeProbeSkillGuard(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	// 技能管线的恒定低配取值：AgentMode 为 2 且 NeedDeepThink 为 0。
	skillSample := degradeSample{
		Mode: generationMode{
			Skill:           skillVideoGen,
			Kind:            "video",
			ReasoningEffort: defaultWorkReasoningEffort,
		},
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
	}

	judgment := judgeDegrade("auth-1", skillSample)
	if judgment.Applicable {
		t.Fatal("技能管线样本不得进入判定样本集")
	}
	if judgment.Degraded {
		t.Fatal("技能管线样本不得判降级")
	}

	// 连续多次也不得进入：它不是「第一次漏判」。
	for i := 0; i < 3; i++ {
		judgeDegrade("auth-1", skillSample)
	}
	state, ok := lookupDegradeState("auth-1")
	if ok && state.samples != 0 {
		t.Fatalf("技能管线样本不得计入观测样本数，实际 %d", state.samples)
	}
	if ok && state.degraded != 0 {
		t.Fatalf("技能管线样本不得计入降级次数，实际 %d", state.degraded)
	}
}

// TestDegradeProbeLowEffort 覆盖低推理档不参与判定。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，低档位排除。
func TestDegradeProbeLowEffort(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	judgment := judgeDegrade("auth-1", degradeSample{
		Mode:         degradeWorkMode("4"),
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
	})
	if judgment.Applicable {
		t.Fatal("低推理档不得进入判定样本集")
	}
	if judgment.Reason != degradeEffortLowReason {
		t.Fatalf("跳过原因应为 %q，实际 %q", degradeEffortLowReason, judgment.Reason)
	}
}

// TestDegradeProbeSwitchOff 覆盖开关关闭时完全不判定。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，默认关闭。
func TestDegradeProbeSwitchOff(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, false)
	defer restore()

	judgment := judgeDegrade("auth-1", degradeSample{
		Mode:         degradeWorkMode("5"),
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
	})
	if judgment.Applicable {
		t.Fatal("开关关闭时不得进入判定样本集")
	}
	if judgment.Degraded {
		t.Fatal("开关关闭时不得判降级")
	}
}

// TestDegradeProbeObserveOnlySentinel 覆盖观测版本不改变请求行为的哨兵。
//
// 本轮只观测不降档：判定不得影响请求形态，也不得触发宿主冷却表。
// 把观测版本改回旧的降档行为时，这条断言必须失败。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，TEST-17 只观测哨兵。
func TestDegradeProbeObserveOnlySentinel(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	// 冷却表是包级全局状态：用例开头清一次，避免被他用例污染。
	resetCooldownStates()
	defer resetCooldownStates()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	mode := degradeWorkMode("5")
	judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: false, PromptText: degradeLongPrompt()})
	judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: false, PromptText: degradeLongPrompt()})

	state, ok := lookupDegradeState("auth-1")
	if !ok {
		t.Fatal("观测状态必须可读")
	}
	// 哨兵：观测版本记录了降级事实，但账号仍在宿主候选池里。
	//
	// 降档行为一旦上线，下面两条断言会失败：降档必然要让账号退出候选集。
	if state.degradedUntil.IsZero() {
		t.Fatal("观测版本应记录降级窗口，供后续阶段判定")
	}
	if isAccountCooldownActive("auth-1") {
		t.Fatal("观测版本不得写入宿主账号冷却表，本轮只观测不降档")
	}
	if isAuthModelCoolingDown("auth-1", "doubao/deepseek-v4-flash") {
		t.Fatal("观测版本不得写入宿主模型冷却表，本轮只观测不降档")
	}
}

// TestDegradeProbeSamanthaExcluded 覆盖 samantha 免签名通道不进判定样本集。
//
// 该通道的思考开关是配置项 DialogDeepThink，与推理档位无关：
// 高推理档的请求走这条通道也可能不出思考块，拿它判降级是拿通道特性当降级证据。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 14:35:00；改动原因：新增，samantha 通道口径守卫。
func TestDegradeProbeSamanthaExcluded(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	judgment := judgeDegrade("auth-1", degradeSample{
		Mode:         degradeWorkMode("5"),
		HasReasoning: false,
		PromptText:   degradeLongPrompt(),
		Samantha:     true,
	})
	if judgment.Applicable {
		t.Fatal("samantha 通道不得进入判定样本集")
	}
	if judgment.Degraded {
		t.Fatal("samantha 通道不得判降级")
	}
	if judgment.Reason != degradeSamanthaReason {
		t.Fatalf("跳过原因应为 %q，实际 %q", degradeSamanthaReason, judgment.Reason)
	}
}

// TestDegradeProbeResponseExtension 覆盖观测结论落到响应扩展。
//
// 观测开关打开时响应带三个观测事实；关闭时响应逐字节不变。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 14:35:00；改动原因：新增，响应扩展口径守卫。
func TestDegradeProbeResponseExtension(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	mode := degradeWorkMode("5")
	judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: false, PromptText: degradeLongPrompt()})
	judgeDegrade("auth-1", degradeSample{Mode: mode, HasReasoning: false, PromptText: degradeLongPrompt()})

	resp := buildChatCompletion("doubao/deepseek-v4-flash", "正文", "", "conv-1", "提示词")
	attachDegradeObservation(resp, &completionResult{HasReasoning: false, Degraded: true})

	if present, ok := resp["reasoning_present"]; !ok || present != false {
		t.Fatalf("响应应带 reasoning_present=false，实际 %v", resp["reasoning_present"])
	}
	if degraded, ok := resp["degraded"]; !ok || degraded != true {
		t.Fatalf("响应应带 degraded=true，实际 %v", resp["degraded"])
	}
	if reason, ok := resp["degrade_reason"]; !ok || reason != degradeSuspectReason {
		t.Fatalf("响应应带 degrade_reason=%q，实际 %v", degradeSuspectReason, resp["degrade_reason"])
	}

	// 开关关闭时不得挂任何观测字段：响应体逐字节不变。
	restore()
	plain := buildChatCompletion("doubao/deepseek-v4-flash", "正文", "", "conv-1", "提示词")
	attachDegradeObservation(plain, &completionResult{HasReasoning: false, Degraded: true})
	for _, key := range []string{"reasoning_present", "degraded", "degrade_reason"} {
		if _, exists := plain[key]; exists {
			t.Fatalf("观测开关关闭时响应不得带 %q 字段", key)
		}
	}
}

// TestDegradeProbeCooldownWindow 覆盖冷却窗口状态可读可清。
//
// 冷却窗口是观测载体，本轮只保证状态结构就位且可复位。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 12:30:00；改动原因：新增，TEST-16 冷却窗口状态。
func TestDegradeProbeCooldownWindow(t *testing.T) {
	resetDegradeTable()
	defer resetDegradeTable()
	restore := withDegradeProbeEnabled(t, true)
	defer restore()

	rememberDegradeState("auth-2", degradeProbeState{
		consecutive:   3,
		degradedUntil: time.Now().Add(degradeCooldownWindow),
		samples:       5,
		degraded:      4,
	})

	state, ok := lookupDegradeState("auth-2")
	if !ok {
		t.Fatal("冷却窗口状态必须可读")
	}
	if state.degradedUntil.IsZero() {
		t.Fatal("冷却窗口结束时刻必须保留")
	}
	if state.consecutive != 3 {
		t.Fatalf("连续计数应为 3，实际 %d", state.consecutive)
	}

	clearDegradeState("auth-2")
	if _, ok := lookupDegradeState("auth-2"); ok {
		t.Fatal("复位后状态必须清空")
	}
}
