package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 网关级瞬态全局闸门（2026-12-21）。
//
// 判据：502 不冻结任何具体「账号 × 模型」，只拉全局闸门；
// 闸门打开期间请求被拦下、返回可读文案（不含 HTML 标签）；
// 任一请求成功即清零；开关关闭时闸门不生效。

// TestGlobalTransientFailureClassification 验证 5xx 归入网关级瞬态。
func TestGlobalTransientFailureClassification(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504} {
		err := &upstreamStatusError{Status: status, Body: "<html><head><title>502 Bad Gateway</title></head></html>"}
		if !isGlobalTransientFailure(err) {
			t.Errorf("status %d must be a global transient failure", status)
		}
	}
	if isGlobalTransientFailure(&upstreamStatusError{Status: 400, Body: "invalid request"}) {
		t.Error("a 400 must not be a global transient failure")
	}
}

// TestGatewayGateBlocksWhileArmed 验证闸门期间请求被拦下且文案可读。
func TestGatewayGateBlocksWhileArmed(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 502, Body: "<html><head><title>502 Bad Gateway</title></head></html>"})
	gated := gateReply(req, "")
	if gated == nil {
		t.Fatal("the request must be short-circuited while the gateway gate is armed")
	}
	var payload struct {
		OK    bool `json:"ok"`
		Error struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			HTTPStatus int    `json:"http_status"`
			Retryable  bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(gated.Raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.OK {
		t.Error("the gated reply must be an error envelope")
	}
	if payload.Error.HTTPStatus != 502 {
		t.Errorf("http_status = %d, want 502", payload.Error.HTTPStatus)
	}
	if !payload.Error.Retryable {
		t.Error("a 5xx failure must be marked retryable")
	}
	if containsHTMLTag(payload.Error.Message) {
		t.Errorf("message must not carry raw HTML, got %q", payload.Error.Message)
	}
}

// TestGatewayGateClearsOnSuccess 验证成功一次即清零闸门与阶梯。
func TestGatewayGateClearsOnSuccess(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 502})
	recordExecutorOutcome(req, nil)
	if globalTransientActive() {
		t.Error("a success must clear the gateway gate")
	}
	if duration := markGlobalTransient(nil); duration != globalTransientBase {
		t.Errorf("duration after a success = %s, want the base %s", duration, globalTransientBase)
	}
}

// TestGatewayGateEscalatesAndCaps 验证阶梯拉长与封顶。
func TestGatewayGateEscalatesAndCaps(t *testing.T) {
	if got := globalTransientDuration(1); got != globalTransientBase {
		t.Errorf("duration(1) = %s, want %s", got, globalTransientBase)
	}
	if got := globalTransientDuration(100); got != globalTransientMax {
		t.Errorf("duration(100) = %s, want the cap %s", got, globalTransientMax)
	}
}

// TestGatewayGateDisabledByConfig 验证开关关闭时闸门不生效。
func TestGatewayGateDisabledByConfig(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ModelCooldownEnabled: boolPtr(false)})
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	if markGlobalTransient(nil) != 0 {
		t.Error("the gate duration must be zero when the switch is off")
	}
	if globalTransientActive() {
		t.Error("nothing must be gated when the switch is off")
	}
}

// TestGatewayGateReleasesOneProbeAfterExpiry 验证冷却结束只放行一个试探请求。
func TestGatewayGateReleasesOneProbeAfterExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	globalTransientMu.Lock()
	globalTransient = globalTransientGate{Until: time.Now().Add(-time.Second), Strikes: 1, Status: 502}
	globalTransientMu.Unlock()
	if globalTransientActive() {
		t.Error("the first request after expiry must be allowed as the probe")
	}
	if !globalTransientActive() {
		t.Error("the second request after expiry must wait for the probe result")
	}
}

// TestGatewayGateReopensProbeAfterRearm 验证再次失败后新一轮冷却仍会放出试探名额。
//
// 这是状态机死锁的回归：试探名额若只用一个长期置真的标记记录，
// 二次失败之后冷却到期就再也不会放行任何试探，整池账号被永久拦下。
func TestGatewayGateReopensProbeAfterRearm(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	// 第一次闸门到期：放行一个试探。
	markGlobalTransient(&upstreamStatusError{Status: 502})
	globalTransientMu.Lock()
	globalTransient.Until = time.Now().Add(-time.Second)
	globalTransientMu.Unlock()
	if globalTransientActive() {
		t.Fatal("the first probe after expiry must be allowed")
	}
	// 试探失败：重新拉起闸门，到期后应再次放行一个试探。
	markGlobalTransient(&upstreamStatusError{Status: 502})
	globalTransientMu.Lock()
	globalTransient.Until = time.Now().Add(-time.Second)
	globalTransientMu.Unlock()
	if globalTransientActive() {
		t.Fatal("a re-armed gate must release a new probe after expiry")
	}
}

// TestStreamFailureMessageHidesHTML 验证流内错误文案不含 HTML 标签。
func TestStreamFailureMessageHidesHTML(t *testing.T) {
	err := &upstreamStatusError{Status: 502, Body: "<html><head><title>502 Bad Gateway</title></head><body><center><h1>502 Bad Gateway</h1></center></body></html>"}
	message := streamFailureMessage(err)
	if containsHTMLTag(message) {
		t.Errorf("stream message must not carry raw HTML, got %q", message)
	}
	if message == "" {
		t.Error("stream message must not be empty")
	}
}

// TestExecutorErrorEnvelopeHidesHTML 验证宿主错误正文不含 HTML 标签。
func TestExecutorErrorEnvelopeHidesHTML(t *testing.T) {
	err := executorErrorEnvelope(&upstreamStatusError{Status: 502, Body: "<html><head><title>502 Bad Gateway</title></head></html>"})
	if err == nil {
		t.Fatal("envelope must not be nil")
	}
	if containsHTMLTag(err.Error()) {
		t.Errorf("envelope message must not carry raw HTML, got %q", err.Error())
	}
	if executorStatusCode(err) != 502 {
		t.Errorf("status = %d, want 502", executorStatusCode(err))
	}
}

// TestSchedulerKeepsAccountsWhileGatewayGateArmed 验证网关级故障不冻任何具体账号。
//
// 这是「一个号一个号轮流冷却」的直接回归：502 之后候选集必须原样保留，
// 由全局闸门在入口处统一拦下，而不是把账号逐个从候选集里剔掉。
func TestSchedulerKeepsAccountsWhileGatewayGateArmed(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	resetSchedulerIndex()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 502, Body: "<html>502 Bad Gateway</html>"})
	pick := pluginapi.SchedulerPickRequest{
		Model: "DeepSeek-V4.1-Flash-1017",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-u-1.json", "active"),
			devecoCandidate("deveco-u-2.json", "active"),
		},
	}
	if got := len(schedulerCandidates(pick)); got != 2 {
		t.Errorf("candidates = %d, want 2 while the gateway gate is armed", got)
	}
}

// containsHTMLTag 判断文本里是否夹带 HTML 标签。
//
// [参数] s 文本。
// [返回] bool：是否含标签。
// 最近修改时间：2026-12-21 21:20:00；改动原因：新增回归用例。
func containsHTMLTag(s string) bool {
	return containsAny(s, []string{"<html", "</html", "<head", "<body", "<title", "<h1"})
}
