package main

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxResetFailoverForTest 重置并隔离冷却状态、会话粘性状态与时间源，测试结束后恢复原值。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 让冷却与调度测试互不污染。
func xhxResetFailoverForTest(t *testing.T) {
	t.Helper()
	failoverMu.Lock()
	beforeStates := failoverStates
	beforeNow := failoverNow
	failoverStates = make(map[string]*failoverState)
	failoverMu.Unlock()
	sessionAuthMu.Lock()
	beforeBindings := sessionBindings
	beforeRR := sessionRR
	beforeSessionNow := sessionNow
	beforeTTL := sessionStickinessTTL
	sessionBindings = make(map[string]sessionAuthBinding)
	sessionRR = 0
	sessionAuthMu.Unlock()
	t.Cleanup(func() {
		failoverMu.Lock()
		failoverStates = beforeStates
		failoverNow = beforeNow
		failoverMu.Unlock()
		sessionAuthMu.Lock()
		sessionBindings = beforeBindings
		sessionRR = beforeRR
		sessionNow = beforeSessionNow
		sessionStickinessTTL = beforeTTL
		sessionAuthMu.Unlock()
	})
}

// TestFailoverCooldownLadder 断言 DEC-03 冷却阶梯三值、内容策略豁免、冷却到点失效与成功清零。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 覆盖 AC-10-2 与 AC-10-3。
func TestFailoverCooldownLadder(t *testing.T) {
	xhxResetFailoverForTest(t)
	if got := failoverCooldownFor(1); got != 60*time.Second {
		t.Fatalf("failoverCooldownFor(1) 期望 60 秒，实际 %v", got)
	}
	if got := failoverCooldownFor(2); got != 120*time.Second {
		t.Fatalf("failoverCooldownFor(2) 期望 120 秒，实际 %v", got)
	}
	if got := failoverCooldownFor(100); got != 10*time.Minute {
		t.Fatalf("failoverCooldownFor(100) 期望 10 分钟，实际 %v", got)
	}
	if failoverCooldownBase != 60*time.Second || failoverCooldownLadderCap != 10 {
		t.Fatalf("冷却常量不符合 DEC-03: base=%v cap=%d", failoverCooldownBase, failoverCooldownLadderCap)
	}
	if classifyToFailover(errClassContentPolicy) != failoverScopeNone {
		t.Fatalf("内容策略错误不应计入冷却")
	}
	if classifyToFailover(errClassNone) != failoverScopeNone {
		t.Fatalf("无错误不应计入冷却")
	}
	for _, class := range []errClass{errClassInsufficientPoints, errClassAuth, errClassRateLimit, errClassUpstream} {
		if classifyToFailover(class) != failoverScopeAccount {
			t.Fatalf("分类 %s 应计入账号级冷却", class)
		}
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)
	failoverNow = func() time.Time { return now }
	// 1. 内容策略错误不计数不冷却。
	if recordAccountFailure("uid-policy", http.StatusBadRequest, `{"code":100041,"message":"blocked by security policy"}`) {
		t.Fatalf("内容策略错误不应计入冷却阶梯")
	}
	if isAccountCoolingDown("uid-policy") || failureCounts("uid-policy") != 0 {
		t.Fatalf("内容策略错误后不应冷却且计数应为 0，实际 count=%d cooling=%v", failureCounts("uid-policy"), isAccountCoolingDown("uid-policy"))
	}
	// 2. 429 记入阶梯并冷却，窗口内保持冷却，到点解除。
	if !recordAccountFailure("uid-429", http.StatusTooManyRequests, `{"code":6004,"message":"rate limit"}`) {
		t.Fatalf("429 应计入冷却阶梯")
	}
	if !isAccountCoolingDown("uid-429") || failureCounts("uid-429") != 1 {
		t.Fatalf("429 后应冷却且失败计数为 1，实际 count=%d cooling=%v", failureCounts("uid-429"), isAccountCoolingDown("uid-429"))
	}
	now = now.Add(59 * time.Second)
	if !isAccountCoolingDown("uid-429") {
		t.Fatalf("冷却窗口内应保持冷却")
	}
	now = now.Add(2 * time.Second)
	if isAccountCoolingDown("uid-429") {
		t.Fatalf("冷却到点后应解除冷却")
	}
	// 3. 连续第二次失败按两倍基数冷却。
	if !recordAccountFailure("uid-429", http.StatusServiceUnavailable, "") {
		t.Fatalf("5xx 应计入冷却阶梯")
	}
	if failureCounts("uid-429") != 2 {
		t.Fatalf("连续第二次失败计数期望 2，实际 %d", failureCounts("uid-429"))
	}
	now = now.Add(119 * time.Second)
	if !isAccountCoolingDown("uid-429") {
		t.Fatalf("第二次失败 119 秒时仍应冷却")
	}
	now = now.Add(2 * time.Second)
	if isAccountCoolingDown("uid-429") {
		t.Fatalf("第二次失败 121 秒时应解除冷却")
	}
	// 4. 成功清零计数与冷却。
	if !recordAccountFailure("uid-reset", http.StatusTooManyRequests, "") {
		t.Fatalf("uid-reset 应计入冷却阶梯")
	}
	resetAccountFailure("uid-reset")
	if isAccountCoolingDown("uid-reset") || failureCounts("uid-reset") != 0 {
		t.Fatalf("成功后应清零冷却状态，实际 count=%d cooling=%v", failureCounts("uid-reset"), isAccountCoolingDown("uid-reset"))
	}
}

// TestFailoverModelScopeAndInsufficientPoints 断言模型维度冷却记录与积分不足冷却到次日零点。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 覆盖 recordAccountFailureForModel 与积分不足冷却端点。
func TestFailoverModelScopeAndInsufficientPoints(t *testing.T) {
	xhxResetFailoverForTest(t)
	now := time.Date(2026, 12, 21, 10, 30, 0, 0, time.Local)
	failoverNow = func() time.Time { return now }
	const modelA = "sn-deepseek-v4-1-flash-1214"
	if !recordAccountFailureForModel("uid-model", modelA, http.StatusTooManyRequests, "") {
		t.Fatalf("带模型记账应计入冷却阶梯")
	}
	if !isAuthModelCoolingDown("uid-model", modelA) {
		t.Fatalf("记录模型维度冷却后 isAuthModelCoolingDown 应为 true")
	}
	resetAccountFailure("uid-model")
	if isAuthModelCoolingDown("uid-model", modelA) || isAuthModelCoolingDown("uid-model", "sn-minimax-m4") {
		t.Fatalf("清零后模型级与账号级冷却都应解除")
	}
	// 积分不足冷却到次日零点。
	if !recordAccountFailure("uid-points", http.StatusBadRequest, `{"code":1000007,"message":"积分不足"}`) {
		t.Fatalf("积分不足应计入冷却阶梯")
	}
	expected := time.Date(2026, 12, 22, 0, 0, 0, 0, time.Local)
	if got := insufficientPointsCooldownUntilNextCheckin(now, time.Local); !got.Equal(expected) {
		t.Fatalf("积分不足冷却截止期望 %v，实际 %v", expected, got)
	}
	now = expected.Add(-time.Second)
	if !isAccountCoolingDown("uid-points") {
		t.Fatalf("次日零点前应保持冷却")
	}
	now = expected
	if isAccountCoolingDown("uid-points") {
		t.Fatalf("到次日零点应解除冷却")
	}
}

// TestFailoverSessionStickiness 断言会话键提取优先级、同会话键固定账号与过期清理。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 覆盖 AC-10-4 的会话粘性断言。
func TestFailoverSessionStickiness(t *testing.T) {
	xhxResetFailoverForTest(t)
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.Local)
	sessionNow = func() time.Time { return now }
	headers := map[string][]string{"Session-Id": {"sess-alpha"}}
	metadata := map[string]any{"execution_session_id": "exec-alpha"}
	if got := extractSessionKeyFromSources(headers, metadata); got != "execution:exec-alpha" {
		t.Fatalf("宿主执行会话标识应优先，实际 %q", got)
	}
	if got := extractSessionKeyFromSources(headers, nil); got != "codex:sess-alpha" {
		t.Fatalf("请求头会话标识期望 codex:sess-alpha，实际 %q", got)
	}
	if got := extractSessionKeyFromSources(nil, map[string]any{"derived_session_id": "drv-1"}); got != "derived:drv-1" {
		t.Fatalf("派生会话标识期望 derived:drv-1，实际 %q", got)
	}
	if got := extractSessionKeyFromSources(nil, nil); got != "" {
		t.Fatalf("无会话信号时应返回空串，实际 %q", got)
	}
	req := pluginapi.SchedulerPickRequest{Options: pluginapi.SchedulerOptions{Headers: headers}}
	if got := extractSessionKey(req); got != "codex:sess-alpha" {
		t.Fatalf("extractSessionKey 期望 codex:sess-alpha，实际 %q", got)
	}
	candidates := []string{"uid-a", "uid-b"}
	first := pickSessionAuth("codex:sess-alpha", candidates)
	second := pickSessionAuth("codex:sess-alpha", candidates)
	if first == "" || first != second {
		t.Fatalf("同一会话键两次 pick 应返回同一账号，实际 %q 与 %q", first, second)
	}
	other := pickSessionAuth("codex:sess-beta", candidates)
	if other == "" || other == first {
		t.Fatalf("不同会话键应优先分给未绑定账号，实际 %q", other)
	}
	// 绑定过期后清理并允许重新分配。
	now = now.Add(sessionStickinessTTL + time.Second)
	if removed := pruneSessionBindings(); removed < 2 {
		t.Fatalf("过期绑定应被清理，实际清理 %d 条", removed)
	}
	again := pickSessionAuth("codex:sess-gamma", candidates)
	if again == "" {
		t.Fatalf("清理后重新选择不应返回空账号")
	}
	if evicted := evictSessionBindingsForAuth(again); evicted < 1 {
		t.Fatalf("账号失败应驱逐其会话绑定，实际驱逐 %d 条", evicted)
	}
	if _, exists := sessionBindings["codex:sess-gamma"]; exists {
		t.Fatalf("被驱逐账号的会话绑定不应保留")
	}
}

// TestSchedulerPickExcludesCooling 断言 handleSchedulerPick 排除冷却与停用账号、高积分优先及无可用账号错误码。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 覆盖 AC-10-4 的调度排除与选号断言。
func TestSchedulerPickExcludesCooling(t *testing.T) {
	xhxResetFailoverForTest(t)
	xhxUseTestCredits(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	failoverNow = func() time.Time { return now }
	sessionNow = func() time.Time { return now }
	creditsMu.Lock()
	creditsLoaded = true
	creditsData[normalizeCreditAuthID("uid-hot")] = creditSnapshot{Total: 9000, Available: 9000, Used: 0, UpdatedAt: now.UTC()}
	creditsData[normalizeCreditAuthID("uid-low")] = creditSnapshot{Total: 5, Available: 5, Used: 0, UpdatedAt: now.UTC()}
	creditsMu.Unlock()
	if !recordAccountFailure("uid-cool", http.StatusTooManyRequests, "") {
		t.Fatalf("uid-cool 应进入冷却")
	}
	const model = "sn-deepseek-v4-1-flash-1214"
	reqRaw := xhxMustJSON(t, pluginapi.SchedulerPickRequest{
		Model: model,
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "uid-cool", Provider: providerName},
			{ID: "uid-low", Provider: providerName},
			{ID: "uid-hot", Provider: providerName},
			{ID: "uid-unknown", Provider: providerName},
			{ID: "uid-disabled", Provider: providerName, Status: "disabled"},
			{ID: "uid-foreign", Provider: "workbuddy"},
		},
		Options: pluginapi.SchedulerOptions{Headers: map[string][]string{"Session-Id": {"sess-pick-1"}}},
	})
	env := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, reqRaw)
	var res pluginapi.SchedulerPickResponse
	xhxDecodeResult(t, env, &res)
	if !res.Handled || res.AuthID == "" {
		t.Fatalf("调度选择应返回已处理与选中账号，实际 %+v", res)
	}
	if res.AuthID == "uid-cool" || res.AuthID == "uid-disabled" || res.AuthID == "uid-foreign" {
		t.Fatalf("冷却、停用或非本插件账号不应被选中，实际 %s", res.AuthID)
	}
	if res.AuthID != "uid-hot" {
		t.Fatalf("高积分账号应优先被选中，实际 %s", res.AuthID)
	}
	// 同一会话键再次选择结果不变。
	envSecond := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, reqRaw)
	var resSecond pluginapi.SchedulerPickResponse
	xhxDecodeResult(t, envSecond, &resSecond)
	if !resSecond.Handled || resSecond.AuthID != res.AuthID {
		t.Fatalf("同一会话键两次 pick 账号应相同，实际 %s 与 %s", res.AuthID, resSecond.AuthID)
	}
	// 选中账号冷却后请求转到剩余可用账号。
	if !recordAccountFailure("uid-hot", http.StatusTooManyRequests, "") {
		t.Fatalf("uid-hot 应进入冷却")
	}
	envThird := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, reqRaw)
	var resThird pluginapi.SchedulerPickResponse
	xhxDecodeResult(t, envThird, &resThird)
	if !resThird.Handled || resThird.AuthID == "" || resThird.AuthID == "uid-hot" || resThird.AuthID == "uid-cool" {
		t.Fatalf("冷却账号不应被选中，实际 %+v", resThird)
	}
	// 混合候选里本插件账号全不可用时应交还内建调度器，不能阻断其它 provider。
	mixedCoolRaw := xhxMustJSON(t, pluginapi.SchedulerPickRequest{
		Model: model,
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "uid-cool", Provider: providerName},
			{ID: "uid-foreign", Provider: "workbuddy"},
		},
	})
	mixedEnv := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, mixedCoolRaw)
	if !mixedEnv.OK {
		t.Fatalf("混合候选不应返回错误封包，实际 %+v", mixedEnv.Error)
	}
	var mixedRes pluginapi.SchedulerPickResponse
	xhxDecodeResult(t, mixedEnv, &mixedRes)
	if mixedRes.Handled {
		t.Fatalf("混合候选且本插件无可用账号时应交还内建调度器，实际 %+v", mixedRes)
	}
	// 仅本插件候选且全部不可用时返回 no_available_account。
	allCoolRaw := xhxMustJSON(t, pluginapi.SchedulerPickRequest{
		Model: model,
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "uid-cool", Provider: providerName},
		},
	})
	errEnv := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, allCoolRaw)
	if errEnv.OK || errEnv.Error == nil || errEnv.Error.Code != schedulerNoAccountCode {
		t.Fatalf("全部候选不可用时应返回 %s，实际 ok=%v err=%+v", schedulerNoAccountCode, errEnv.OK, errEnv.Error)
	}
	// 候选集里只有其它 provider 账号时必须返回 Handled:false，交还宿主内建调度器。
	foreignRaw := xhxMustJSON(t, pluginapi.SchedulerPickRequest{
		Model: model,
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "uid-foreign", Provider: "workbuddy"},
		},
	})
	foreignEnv := xhxCallEnvelope(t, pluginabi.MethodSchedulerPick, foreignRaw)
	if !foreignEnv.OK {
		t.Fatalf("纯其它 provider 候选不应返回错误封包，实际 %+v", foreignEnv.Error)
	}
	var foreignRes pluginapi.SchedulerPickResponse
	xhxDecodeResult(t, foreignEnv, &foreignRes)
	if foreignRes.Handled {
		t.Fatalf("纯其它 provider 候选应交还内建调度器，实际 %+v", foreignRes)
	}
}

// TestExecutorFailoverRecordAndReset 断言 executor 失败分支记录冷却、成功分支清零冷却。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 覆盖 executor 接入的 429 冷却与 200 清零断言。
func TestExecutorFailoverRecordAndReset(t *testing.T) {
	xhxResetFailoverForTest(t)
	const (
		uid          = "uid-failover-exec"
		streamUID    = "uid-failover-stream"
		model        = "sn-deepseek-v4-1-flash-1214"
		roleFrame    = `{"id":"chatcmpl-failover","object":"chat.completion.chunk","created":1700000002,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`
		textFrame    = `{"id":"chatcmpl-failover","object":"chat.completion.chunk","created":1700000002,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`
		usageFrame   = `{"id":"chatcmpl-failover","object":"chat.completion.chunk","created":1700000002,"model":"sn-deepseek-v4-1-flash-1214","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
		rateLimitRaw = `{"code":6004,"message":"rate limit"}`
	)
	var calls int32
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set(headerContentType, jsonContentType)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, rateLimitRaw)
			return
		}
		w.Header().Set(headerContentType, sseContentType)
		_, _ = io.WriteString(w, "data: "+roleFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+textFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+usageFrame+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	payload := xhxMustJSON(t, map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	reqRaw := xhxMustJSON(t, pluginapi.ExecutorRequest{
		Model:       model,
		Payload:     payload,
		StorageJSON: xhxExecutorStorage(t, uid),
	})
	if _, err := handleExecExecute(reqRaw); err == nil {
		t.Fatalf("上游 429 时 handleExecExecute 应返回错误")
	}
	if !isAccountCoolingDown(uid) || failureCounts(uid) != 1 {
		t.Fatalf("429 后应记录冷却且失败计数为 1，实际 count=%d cooling=%v", failureCounts(uid), isAccountCoolingDown(uid))
	}
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorExecute, reqRaw)
	var res struct {
		Payload []byte `json:"Payload"`
	}
	xhxDecodeResult(t, env, &res)
	if len(res.Payload) == 0 {
		t.Fatalf("成功响应应包含聚合后的 completion")
	}
	if isAccountCoolingDown(uid) || failureCounts(uid) != 0 {
		t.Fatalf("成功后应清零冷却状态，实际 count=%d cooling=%v", failureCounts(uid), isAccountCoolingDown(uid))
	}
	// 同步流式分支失败同样记录冷却。
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, jsonContentType)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, rateLimitRaw)
	}))
	streamReq := xhxMustJSON(t, executorStreamRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model:       model,
		Payload:     payload,
		StorageJSON: xhxExecutorStorage(t, streamUID),
		Metadata:    map[string]any{metadataRequestPath: streamChatCompletionsPath},
	}})
	if _, err := handleExecStream(streamReq); err == nil {
		t.Fatalf("上游 429 时 handleExecStream 同步分支应返回错误")
	}
	if !isAccountCoolingDown(streamUID) || failureCounts(streamUID) != 1 {
		t.Fatalf("同步流式 429 后应记录冷却，实际 count=%d cooling=%v", failureCounts(streamUID), isAccountCoolingDown(streamUID))
	}
}
