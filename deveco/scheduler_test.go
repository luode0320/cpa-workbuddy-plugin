package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 调度器候选剔除（2026-12-13）。
//
// 判据：只在本 provider 候选内取号；剔除宿主已禁用与冷却中的候选；
// 剔除后没有可用候选时把请求交还宿主；返回的 AuthID 必须是候选 ID 原值。

// resetSchedulerIndex 清空轮转游标，让每个用例独立起步。
func resetSchedulerIndex() {
	schedulerMu.Lock()
	schedulerIndex = 0
	schedulerMu.Unlock()
}

// pickResult 解析调度回包。
func pickResult(t *testing.T, raw []byte) pluginapi.SchedulerPickResponse {
	t.Helper()
	var resp struct {
		OK     bool                            `json:"ok"`
		Result pluginapi.SchedulerPickResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !resp.OK {
		t.Fatal("the pick response must be an ok envelope")
	}
	return resp.Result
}

// devecoCandidate 构造一个属于本 provider 的候选。
func devecoCandidate(id, status string) pluginapi.SchedulerAuthCandidate {
	return pluginapi.SchedulerAuthCandidate{
		ID:       id,
		Provider: providerName,
		Status:   status,
	}
}

// TestSchedulerPickIgnoresOtherProviders 验证只在本 provider 内取号。
func TestSchedulerPickIgnoresOtherProviders(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "other-1.json", Provider: "other-provider", Status: "active"},
		},
	}
	candidates := schedulerCandidates(req)
	if len(candidates) != 0 {
		t.Fatalf("candidates = %d, want 0 for another provider", len(candidates))
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if result.Handled {
		t.Error("the plugin must not handle a request without its own candidates")
	}
	if result.AuthID != "" {
		t.Errorf("auth id = %q, want empty", result.AuthID)
	}
}

// TestSchedulerPickSkipsDisabledCandidate 验证宿主已禁用的候选被剔除。
func TestSchedulerPickSkipsDisabledCandidate(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-disabled.json", "disabled"),
			devecoCandidate("deveco-active.json", "active"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if !result.Handled {
		t.Fatal("the plugin must handle a request with a usable candidate")
	}
	if result.AuthID != "deveco-active.json" {
		t.Errorf("auth id = %q, want the active candidate", result.AuthID)
	}
}

// TestSchedulerPickSkipsCoolingDownCandidate 验证冷却中的候选被剔除。
func TestSchedulerPickSkipsCoolingDownCandidate(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	markModelCooldown("deveco-cold.json", "GLM-5.3")
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-cold.json", "active"),
			devecoCandidate("deveco-warm.json", "active"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if !result.Handled {
		t.Fatal("the plugin must handle a request with a usable candidate")
	}
	if result.AuthID != "deveco-warm.json" {
		t.Errorf("auth id = %q, want the candidate that is not cooling down", result.AuthID)
	}
}

// TestSchedulerPickKeepsOtherModelOfSameAccount 验证冷却只影响同一模型。
func TestSchedulerPickKeepsOtherModelOfSameAccount(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	req := pluginapi.SchedulerPickRequest{
		Model: "DeepSeek-V4.1-Flash-1017",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-u-1.json", "active"),
		},
	}
	candidates := schedulerCandidates(req)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1 for another model of the same account", len(candidates))
	}
}

// TestSchedulerPickReturnsCandidateIDVerbatim 验证返回的是候选 ID 原值。
func TestSchedulerPickReturnsCandidateIDVerbatim(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	const want = "deveco-30086000635529508.json"
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate(want, "active"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if result.AuthID != want {
		t.Errorf("auth id = %q, want %q", result.AuthID, want)
	}
}

// TestSchedulerPickRotatesBetweenCandidates 验证流量在候选间轮转。
func TestSchedulerPickRotatesBetweenCandidates(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-a.json", "active"),
			devecoCandidate("deveco-b.json", "active"),
		},
	}
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		raw, err := handleSchedulerPick(mustJSON(t, req))
		if err != nil {
			t.Fatalf("pick: %v", err)
		}
		seen[pickResult(t, raw).AuthID] = true
	}
	if !seen["deveco-a.json"] || !seen["deveco-b.json"] {
		t.Errorf("picked ids = %v, want both candidates to receive traffic", seen)
	}
}

// TestSchedulerPickRejectsWhileGatewayGateArmed 验证闸门期间调度层直接拒绝取号。
//
// 502 之后宿主会对被选中的账号记模型冷却；若闸门期仍放行取号，
// 宿主会逐个账号打一轮并把每个账号都标成「模型冷却中」。
func TestSchedulerPickRejectsWhileGatewayGateArmed(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	resetSchedulerIndex()
	markGlobalTransient(&upstreamStatusError{Status: 502})
	req := pluginapi.SchedulerPickRequest{
		Model: "DeepSeek-V4.1-Flash-1017",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-u-1.json", "active"),
			devecoCandidate("deveco-u-2.json", "active"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if !result.Handled || !result.Reject {
		t.Fatalf("pick = %+v, want Handled+Reject while the gateway gate is armed", result)
	}
	if result.RejectCode != gateRejectCode {
		t.Errorf("reject code = %q, want %q", result.RejectCode, gateRejectCode)
	}
	if result.AuthID != "" {
		t.Errorf("auth id = %q, want empty when rejected", result.AuthID)
	}
	if containsHTMLTag(result.RejectReason) {
		t.Errorf("reject reason must not carry raw HTML, got %q", result.RejectReason)
	}
	if result.RejectReason != gateMessage() {
		t.Errorf("reject reason = %q, want %q", result.RejectReason, gateMessage())
	}
}

// TestSchedulerPickAllowsProbeAfterGatewayGateExpiry 验证闸门到期后调度层放行试探且不消耗名额。
func TestSchedulerPickAllowsProbeAfterGatewayGateExpiry(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	resetSchedulerIndex()
	markGlobalTransient(&upstreamStatusError{Status: 502})
	globalTransientMu.Lock()
	globalTransient.Until = time.Now().Add(-time.Second)
	globalTransientMu.Unlock()
	req := pluginapi.SchedulerPickRequest{
		Model: "DeepSeek-V4.1-Flash-1017",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-u-1.json", "active"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if result.Reject || result.AuthID != "deveco-u-1.json" {
		t.Fatalf("pick = %+v, want the probe to be allowed after expiry", result)
	}
	if globalTransientActive() {
		t.Error("the scheduler must not consume the probe slot; the executor entry still owns it")
	}
}

// TestSchedulerPickDoesNotGateMixedProviders 验证混合候选不会被闸门整体拒绝。
func TestSchedulerPickDoesNotGateMixedProviders(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	resetSchedulerIndex()
	markGlobalTransient(&upstreamStatusError{Status: 502})
	req := pluginapi.SchedulerPickRequest{
		Model: "DeepSeek-V4.1-Flash-1017",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-u-1.json", "active"),
			{ID: "other-1.json", Provider: "other-provider", Status: "active"},
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if result.Reject {
		t.Fatalf("pick = %+v, mixed candidates must not be rejected by the gate", result)
	}
	if result.AuthID != "deveco-u-1.json" {
		t.Errorf("auth id = %q, want the deveco candidate", result.AuthID)
	}
}

// TestSchedulerPickRejectsInvalidPayload 验证非法请求体直接报错。
func TestSchedulerPickRejectsInvalidPayload(t *testing.T) {
	if _, err := handleSchedulerPick([]byte("{not json")); err == nil {
		t.Fatal("an invalid payload must be reported as an error")
	}
}
