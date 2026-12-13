package main

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestStreamErrorPayloadCarriesCredentialScoped 验证流式错误载荷带凭证级字段。
//
// 宿主从 host.stream.emit 的 error_detail 里读 HTTPStatus、RetryAfterSeconds 与
// CredentialScoped，决定这次流式失败该不该只冷却被风控的那个账号。载荷里少了
// 这个字段，流式路径的凭证级风控就完全失效。
func TestStreamErrorPayloadCarriesCredentialScoped(t *testing.T) {
	// 1. 有明细时带上 error_detail。
	detail := pluginabi.NewError("verification_required", "上游要求人机验证", 429)
	detail.CredentialScoped = true
	detail.RetryAfterSeconds = 600

	payload := streamErrorPayload("stream-1", "上游要求人机验证", detail)
	if payload["stream_id"] != "stream-1" {
		t.Fatalf("流标识应为 stream-1，实际 %v", payload["stream_id"])
	}
	if payload["error"] != "上游要求人机验证" {
		t.Fatalf("错误文本应保留，实际 %v", payload["error"])
	}
	if payload["error_detail"] == nil {
		t.Fatal("有明细时载荷必须带 error_detail")
	}

	// 2. 序列化后宿主视角仍能看到凭证级标记。
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		t.Fatalf("序列化失败：%v", errMarshal)
	}
	var decoded struct {
		StreamID    string           `json:"stream_id"`
		Error       string           `json:"error"`
		ErrorDetail *pluginabi.Error `json:"error_detail"`
	}
	if errUnmarshal := json.Unmarshal(raw, &decoded); errUnmarshal != nil {
		t.Fatalf("解码失败：%v", errUnmarshal)
	}
	if decoded.ErrorDetail == nil || !decoded.ErrorDetail.CredentialScoped {
		t.Fatalf("宿主解码后必须仍能看到凭证级标记，实际 %+v", decoded.ErrorDetail)
	}
	if decoded.ErrorDetail.RetryAfterSeconds != 600 {
		t.Fatalf("重试秒数应为 600，实际 %d", decoded.ErrorDetail.RetryAfterSeconds)
	}
	if decoded.ErrorDetail.HTTPStatus != 429 {
		t.Fatalf("HTTP 状态码应为 429，实际 %d", decoded.ErrorDetail.HTTPStatus)
	}

	// 3. 没有明细时不带 error_detail，退回纯文本上报。
	payload = streamErrorPayload("stream-2", "普通失败", nil)
	if _, ok := payload["error_detail"]; ok {
		t.Fatal("无明细时不应带 error_detail")
	}
}

// TestPluginabiErrorOfExtractsContractError 验证错误对象能从包装错误里取回。
func TestPluginabiErrorOfExtractsContractError(t *testing.T) {
	// 1. 契约错误原样取出。
	detail := pluginabi.NewError("verification_required", "上游要求人机验证", 429)
	detail.CredentialScoped = true
	got := pluginabiErrorOf(errors.New("外层包装: " + detail.Error()))
	if got != nil {
		t.Fatal("普通错误不应取出契约错误对象")
	}

	got = pluginabiErrorOf(detail)
	if got == nil || !got.CredentialScoped {
		t.Fatalf("应取出凭证级错误对象，实际 %+v", got)
	}

	// 2. 非契约错误返回 nil。
	if got := pluginabiErrorOf(errors.New("普通错误")); got != nil {
		t.Fatalf("非契约错误应返回 nil，实际 %+v", got)
	}
}

// TestPickAccountSkipsRiskCoolingAccount 校验选号跳过风控冷却中的账号。
//
// 凭证级风控只冷一个账号，池内其它账号照常可用：这条用例守住「冷却不扩散」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 23:25:00；改动原因：新增，凭证级风控选号回归。
func TestPickAccountSkipsRiskCoolingAccount(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetFailoverStates()
	t.Cleanup(resetFailoverStates)
	resetRiskStates()
	t.Cleanup(resetRiskStates)

	writeFailoverAccount(t, dir, "doubao-risk", false)
	writeFailoverAccount(t, dir, "doubao-healthy", false)
	markRiskCooldown("doubao-risk", riskKindVerification, riskVerificationCooldown, "doubao_message_web", "semantic_reasoning")

	picked, errPick := pickAccount(pickAccountParams{})
	if errPick != nil {
		t.Fatalf("应能选出健康账号：%v", errPick)
	}
	if picked.AuthID != "doubao-healthy" {
		t.Errorf("应跳过风控冷却账号，实际选中 %s", picked.AuthID)
	}
}

// TestHandleSchedulerPickSkipsRiskCoolingCandidate 校验调度跳过风控冷却中的候选。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 23:25:00；改动原因：新增，凭证级风控调度回归。
func TestHandleSchedulerPickSkipsRiskCoolingCandidate(t *testing.T) {
	resetRiskStates()
	t.Cleanup(resetRiskStates)

	markRiskCooldown("doubao-risk", riskKindRateLimit, riskRateLimitCooldown, "", "")
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "doubao-risk", Provider: providerName},
	}
	raw, _ := json.Marshal(pluginapi.SchedulerPickRequest{Candidates: candidates})
	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	if resp := decodeSchedulerPick(t, out); resp.Handled {
		t.Errorf("唯一候选处于风控冷却中时应 defer，实际 %+v", resp)
	}
}
