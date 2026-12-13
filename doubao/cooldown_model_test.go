package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestClassifyCooldownScope 校验失败到冷却维度的收敛。
//
// 维度判错会直接放大故障面：把模型级失败判成账号级，会连坐同账号的健康模型；
// 把账号级失败判成模型级，则失效账号会继续接流量。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，冷却维度分类回归。
func TestClassifyCooldownScope(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   int
		want   cooldownScope
	}{
		{"传输错误属账号级", 0, 0, cooldownScopeAccount},
		{"服务端 500 属账号级", 500, 0, cooldownScopeAccount},
		{"限流 429 属账号级", 429, 0, cooldownScopeAccount},
		{"额度耗尽 402 属账号级", 402, 0, cooldownScopeAccount},
		{"未授权 401 属账号级", 401, 0, cooldownScopeAccount},
		{"禁止 403 属账号级", 403, 0, cooldownScopeAccount},
		{"流内登录失效属账号级", 200, 710012001, cooldownScopeAccount},
		{"流内人机验证属账号级", 200, 710022004, cooldownScopeAccount},
		{"工作模式未投放属模型级", 200, -1, cooldownScopeModel},
		{"访问频繁不冷却", 200, rateLimitFrequentCode, cooldownScopeNone},
		{"业务 400 不冷却", 400, 0, cooldownScopeNone},
		{"业务 404 不冷却", 404, 0, cooldownScopeNone},
	}
	for _, c := range cases {
		if got := classifyCooldownScope(c.status, c.code); got != c.want {
			t.Errorf("%s：classifyCooldownScope(%d, %d) = %v，期望 %v", c.name, c.status, c.code, got, c.want)
		}
	}
}

// TestCooldownModelDuration 校验模型级冷却阶梯：2 分钟起、30 分钟封顶。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，模型级阶梯计算回归。
func TestCooldownModelDuration(t *testing.T) {
	cases := []struct {
		count int
		want  time.Duration
	}{
		{0, 0},
		{-1, 0},
		{1, 2 * time.Minute},
		{2, 4 * time.Minute},
		{15, 30 * time.Minute},
		{100, 30 * time.Minute},
	}
	for _, c := range cases {
		if got := cooldownModelDuration(c.count); got != c.want {
			t.Errorf("cooldownModelDuration(%d) = %v，期望 %v", c.count, got, c.want)
		}
	}
}

// TestCooldownModelScopeIsolation 校验模型级冷却不影响同账号的其它模型。
//
// 这是本次改造的核心语义：工作模式未投放只否掉工作模式通道，技能模式仍然可用。
// 若模型级冷却连坐整个账号，同账号的生视频能力会一起被误伤。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，模型级冷却隔离回归。
func TestCooldownModelScopeIsolation(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-model-scope"
	if scope := noteCooldownFailure(authID, "doubao/deepseek-v4-flash", http.StatusOK, -1); scope != cooldownScopeModel {
		t.Fatalf("-1 应记入模型级冷却，实际 %v", scope)
	}
	if !isAuthModelCoolingDown(authID, "doubao/deepseek-v4-flash") {
		t.Error("失败模型应处于冷却")
	}
	if isAuthModelCoolingDown(authID, "doubao/video") {
		t.Error("同账号的其它模型不应被模型级冷却连坐")
	}
	if isAccountCooldownActive(authID) {
		t.Error("模型级失败不应把账号整体标成冷却")
	}
	if accountFailureCount(authID) != 0 {
		t.Errorf("模型级失败不应计入账号级失败次数，实际 %d", accountFailureCount(authID))
	}
}

// TestCooldownAccountScopeBlocksAllModels 校验账号级冷却对该账号的所有模型生效。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，账号级冷却覆盖全部模型回归。
func TestCooldownAccountScopeBlocksAllModels(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-account-scope"
	if scope := noteCooldownFailure(authID, "doubao/video", http.StatusTooManyRequests, 0); scope != cooldownScopeAccount {
		t.Fatalf("429 应记入账号级冷却，实际 %v", scope)
	}
	if !isAccountCooldownActive(authID) {
		t.Error("账号级冷却应生效")
	}
	if !isAuthModelCoolingDown(authID, "doubao/video") {
		t.Error("账号级冷却下该模型也应被判定为冷却")
	}
	if !isAuthModelCoolingDown(authID, "doubao/deepseek-v4-flash") {
		t.Error("账号级冷却对该账号的全部模型生效")
	}
	if !isAuthModelCoolingForAnyModel(authID) {
		t.Error("任一维度冷却生效时应报告存在冷却")
	}
}

// TestCooldownModelKeyCaseInsensitive 校验模型名大小写不敏感。
//
// 客户端可能用不同大小写请求同一模型；若冷却键区分大小写，同一故障会被拆成
// 多条冷却记录，账号会在多个模型上重复踩同一个坑。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，模型冷却键归一化回归。
func TestCooldownModelKeyCaseInsensitive(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-case"
	noteCooldownFailure(authID, "doubao/DeepSeek-V4-Flash", http.StatusOK, -1)
	if !isAuthModelCoolingDown(authID, "doubao/deepseek-v4-flash") {
		t.Error("大小写不同的同一模型应命中同一条冷却记录")
	}
}

// TestCooldownClearedOnSuccess 校验成功一次清掉整份冷却账本。
//
// 残留的旧失败计数会让下一次偶发失败直接跳到长冷却，把一次抖动放大成
// 长时间不可用。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，成功清零回归。
func TestCooldownClearedOnSuccess(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-success"
	noteCooldownFailure(authID, "doubao/video", http.StatusTooManyRequests, 0)
	noteCooldownFailure(authID, "doubao/deepseek-v4-flash", http.StatusOK, -1)
	if !isAccountCooldownActive(authID) {
		t.Fatal("失败后应处于冷却")
	}

	clearCooldownOnSuccess(authID)
	if isAccountCooldownActive(authID) {
		t.Error("成功后账号级冷却应解除")
	}
	if isAuthModelCoolingDown(authID, "doubao/deepseek-v4-flash") {
		t.Error("成功后模型级冷却应一并解除")
	}
	if accountFailureCount(authID) != 0 {
		t.Errorf("成功后失败次数应清零，实际 %d", accountFailureCount(authID))
	}
}

// TestCooldownExpiresAutomatically 校验冷却到期后自动恢复。
//
// 这是「失败冷却」相对「写盘禁用」的核心差别：不再需要探活解禁，冷却窗口
// 一到账号就自动回到路由。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，到期自动恢复回归。
func TestCooldownExpiresAutomatically(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-expire"
	noteCooldownFailure(authID, "doubao/video", http.StatusTooManyRequests, 0)
	if !isAccountCooldownActive(authID) {
		t.Fatal("失败后应处于冷却")
	}

	// 直接把冷却截止时间拨到过去，模拟窗口到期。
	cooldownMu.Lock()
	cooldownStates[cooldownKeyOf(authID)].CooldownUntil = time.Now().Add(-time.Second)
	cooldownMu.Unlock()

	if isAccountCooldownActive(authID) {
		t.Error("冷却到期后应自动解除，不再需要探活解禁")
	}
	if cooldownRemainingFor(authID, "") != 0 {
		t.Error("冷却到期后剩余时长应为 0")
	}
}

// TestPickAccountSkipsModelCoolingOnly 校验选号按模型维度过滤。
//
// 同账号的其它模型仍可承载流量，因此账号本身不能被整体跳过。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，选号模型维度过滤回归。
func TestPickAccountSkipsModelCoolingOnly(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	writeFailoverAccount(t, dir, "doubao-model-cooling", false)
	writeFailoverAccount(t, dir, "doubao-healthy", false)
	noteCooldownFailure("doubao-model-cooling", "doubao/deepseek-v4-flash", http.StatusOK, -1)

	picked, errPick := pickAccount(pickAccountParams{Model: "doubao/deepseek-v4-flash"})
	if errPick != nil {
		t.Fatalf("应能选出健康账号：%v", errPick)
	}
	if picked.AuthID != "doubao-healthy" {
		t.Errorf("该模型冷却中的账号应被跳过，实际选中 %s", picked.AuthID)
	}

	// 换到未冷却的模型时，原账号仍可承载：模型级冷却不连坐整个账号。
	picked, errPick = pickAccount(pickAccountParams{Model: "doubao/video"})
	if errPick != nil {
		t.Fatalf("换模型后应能选出账号：%v", errPick)
	}
	if picked.AuthID != "doubao-model-cooling" && picked.AuthID != "doubao-healthy" {
		t.Errorf("换到未冷却模型时应能选到池内账号，实际选中 %s", picked.AuthID)
	}
}

// TestHandleSchedulerPickSkipsModelCooling 校验调度按模型维度剔除候选。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，调度模型维度过滤回归。
func TestHandleSchedulerPickSkipsModelCooling(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	noteCooldownFailure("doubao-cooling", "doubao/deepseek-v4-flash", http.StatusOK, -1)
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "doubao-cooling", Provider: providerName},
	}
	raw, _ := json.Marshal(pluginapi.SchedulerPickRequest{
		Model:      "doubao/deepseek-v4-flash",
		Candidates: candidates,
	})
	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	if resp := decodeSchedulerPick(t, out); resp.Handled {
		t.Errorf("唯一候选在冷却中时应 defer，实际 %+v", resp)
	}
}

// TestProbeModelSupportsReasoning 校验恢复探测模型具备思考推理能力。
//
// 探测模型必须带 reasoning_effort：纯文本模式探不出工作模式链路的健康度，
// 而账号级故障多半先在工作模式上暴露。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增，探测模型推理能力回归。
func TestProbeModelSupportsReasoning(t *testing.T) {
	mode := probeModelForRecovery()
	if !mode.WorkMode {
		t.Error("恢复探测必须走工作模式管线")
	}
	if mode.ReasoningEffort == "" {
		t.Error("恢复探测模型必须带推理档位")
	}
	if mode.ModelItemKey == "" {
		t.Error("恢复探测模型必须带上游模型主键")
	}
}

// TestCooldownSuccessKeepsSiblingModelCooldown 校验一次成功不会连坐清掉兄弟模型的冷却。
//
// 这是「失败冷却模型」的核心边界：模型级失败只否掉那一个模型。成功后若把整份
// 账本清掉，同账号另一个模型刚建立的冷却会被抹掉，它下面的阶梯计数归零，
// 冷却时长永远从 2 分钟重新开始，永远升不到 30 分钟上限。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 22:05:00；改动原因：新增，兄弟模型冷却隔离回归。
func TestCooldownSuccessKeepsSiblingModelCooldown(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-sibling"
	noteCooldownFailure(authID, "doubao/deepseek-v4-flash", http.StatusOK, -1)
	noteCooldownFailure(authID, "doubao/video", http.StatusOK, -1)
	if !isAuthModelCoolingDown(authID, "doubao/video") {
		t.Fatal("前置条件不成立：video 应处于模型级冷却")
	}

	// deepseek 成功：只清 deepseek，video 的冷却必须保留。
	clearCooldownScope(cooldownClearScope{
		AuthID: authID,
		Scope:  cooldownScopeModel,
		Model:  "doubao/deepseek-v4-flash",
	})
	if isAuthModelCoolingDown(authID, "doubao/deepseek-v4-flash") {
		t.Error("已恢复模型的冷却应被清除")
	}
	if !isAuthModelCoolingDown(authID, "doubao/video") {
		t.Error("兄弟模型的冷却不应被连坐清除")
	}
	if got := cooldownFailureCount(authID, "doubao/video"); got != 1 {
		t.Errorf("兄弟模型的失败计数应保留，实际 %d", got)
	}
}

// TestCooldownSuccessKeepsAccountScope 校验模型级成功不会解除账号级冷却。
//
// 账号级失败说明账号整体不可用；某个模型成功不能证明账号整体恢复，把它一起
// 清掉会让失效账号立刻重新吃流量。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 22:05:00；改动原因：新增，账号级冷却保持回归。
func TestCooldownSuccessKeepsAccountScope(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-account-keep"
	noteCooldownFailure(authID, "doubao/video", http.StatusTooManyRequests, 0)
	noteCooldownFailure(authID, "doubao/deepseek-v4-flash", http.StatusOK, -1)
	if !isAccountCooldownActive(authID) {
		t.Fatal("前置条件不成立：账号应处于账号级冷却")
	}

	clearCooldownScope(cooldownClearScope{
		AuthID: authID,
		Scope:  cooldownScopeModel,
		Model:  "doubao/deepseek-v4-flash",
	})
	if !isAccountCooldownActive(authID) {
		t.Error("模型级成功不应解除账号级冷却")
	}
}

// TestCooldownModelFailureWithoutModelIsDropped 校验模型级失败在无模型名时被丢弃。
//
// 模型级冷却的作用就是「只否掉这一个模型」，没有模型名就无从定位要否掉哪一
// 个，退化成账号级会连坐同账号其它模型。此时必须丢弃该次记账。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 22:05:00；改动原因：新增，模型级失败无模型名丢弃回归。
func TestCooldownModelFailureWithoutModelIsDropped(t *testing.T) {
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)

	const authID = "doubao-no-model"
	if scope := noteCooldownFailure(authID, "", http.StatusOK, -1); scope != cooldownScopeNone {
		t.Fatalf("无模型名的模型级失败应被丢弃，实际 %v", scope)
	}
	if isAccountCooldownActive(authID) {
		t.Error("无模型名的模型级失败不应退化成账号级冷却")
	}
	if isAuthModelCoolingForAnyModel(authID) {
		t.Error("无模型名的模型级失败不应留下任何冷却记录")
	}
}

// TestCooldownModelScopeForModel 校验成功清理维度的判定。
// [参数] t: 测试上下文.
// [返回] 无。
// 最近修改时间：2026-12-13 22:05:00；改动原因：新增，成功清理维度判定回归。
func TestCooldownModelScopeForModel(t *testing.T) {
	if got := cooldownScopeForModel("doubao/video"); got != cooldownScopeModel {
		t.Errorf("带模型名时应按模型级清理，实际 %v", got)
	}
	if got := cooldownScopeForModel(""); got != cooldownScopeAccount {
		t.Errorf("无模型名时应按账号级清理，实际 %v", got)
	}
}
