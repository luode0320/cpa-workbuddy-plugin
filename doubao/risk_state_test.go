package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// TestClassifyRiskByDecision 验证风控类别判定：decision 优先于错误码。
func TestClassifyRiskByDecision(t *testing.T) {
	resetRiskStates()

	// 1. 带 verify decision 的 710022004 判为人机验证。
	kind := classifyRisk(710022004, &riskDecision{Type: "verify", Subtype: "semantic_reasoning", VerifyScene: "doubao_message_web"})
	if kind != riskKindVerification {
		t.Fatalf("带 verify decision 的 710022004 应判为验证，实际 %d", kind)
	}

	// 2. 没有 decision 的 710022004 同样按验证兜底。
	if got := classifyRisk(710022004, nil); got != riskKindVerification {
		t.Fatalf("无 decision 的 710022004 应判为验证，实际 %d", got)
	}

	// 3. 710022002 判为请求过频。
	if got := classifyRisk(710022002, nil); got != riskKindRateLimit {
		t.Fatalf("710022002 应判为请求过频，实际 %d", got)
	}

	// 4. 其它业务码不是风控。
	if got := classifyRisk(710012001, nil); got != riskKindNone {
		t.Fatalf("710012001 不应判为风控，实际 %d", got)
	}
}

// TestRiskDecisionOfNested 验证 decision 从 extra 与 data 下层都能取到。
func TestRiskDecisionOfNested(t *testing.T) {
	payload := `{"type":"verify","subtype":"semantic_reasoning","verify_scene":"doubao_message_web"}`

	// 1. 直接挂在对象上。
	source := map[string]any{"decision": payload}
	decision := riskDecisionOf(source)
	if decision == nil || decision.Type != "verify" {
		t.Fatalf("应从顶层 decision 解析出验证决策，实际 %+v", decision)
	}

	// 2. 挂在 extra 下层。
	source = map[string]any{"extra": map[string]any{"decision": payload}}
	decision = riskDecisionOf(source)
	if decision == nil || decision.VerifyScene != "doubao_message_web" {
		t.Fatalf("应从 extra.decision 解析出验证场景，实际 %+v", decision)
	}

	// 3. decision 已是展开的对象形态。
	source = map[string]any{"extra": map[string]any{"decision": map[string]any{"type": "verify", "subtype": "semantic_reasoning"}}}
	decision = riskDecisionOf(source)
	if decision == nil || decision.Subtype != "semantic_reasoning" {
		t.Fatalf("应从对象形态 decision 解析出子类型，实际 %+v", decision)
	}

	// 4. 没有 decision 时返回 nil。
	if got := riskDecisionOf(map[string]any{"error_code": 710022004}); got != nil {
		t.Fatalf("无 decision 时应返回 nil，实际 %+v", got)
	}
}

// TestRiskCooldownScopedToAccount 验证凭证级冷却只影响单个账号。
func TestRiskCooldownScopedToAccount(t *testing.T) {
	resetRiskStates()

	markRiskCooldown("account-a", riskKindVerification, riskVerificationCooldown, "doubao_message_web", "semantic_reasoning")

	// 1. 被冷却的账号处于冷却中。
	if !riskCooldownActive("account-a") {
		t.Fatal("account-a 应处于风控冷却中")
	}
	// 2. 池内其它账号不受影响。
	if riskCooldownActive("account-b") {
		t.Fatal("account-b 不应受 account-a 的风控冷却影响")
	}
	// 3. 剩余时长接近 10 分钟。
	remaining := riskCooldownRemaining("account-a")
	if remaining <= 9*time.Minute || remaining > riskVerificationCooldown {
		t.Fatalf("剩余冷却时长应在 10 分钟内，实际 %v", remaining)
	}

	// 4. 成功后清除冷却。
	clearRiskCooldown("account-a")
	if riskCooldownActive("account-a") {
		t.Fatal("清除后 account-a 不应处于冷却中")
	}
}

// TestRiskCooldownKeepsLonger 验证已有更长冷却不会被缩短。
func TestRiskCooldownKeepsLonger(t *testing.T) {
	resetRiskStates()

	markRiskCooldown("account-a", riskKindVerification, riskVerificationCooldown, "", "")
	longer := riskCooldownRemaining("account-a")

	// 用更短的冷却覆盖，不应缩短既有窗口。
	markRiskCooldown("account-a", riskKindRateLimit, riskRateLimitCooldown, "", "")
	if got := riskCooldownRemaining("account-a"); got < longer-time.Second {
		t.Fatalf("更长冷却不应被缩短，原 %v 现 %v", longer, got)
	}
}

// TestRiskPluginErrorCredentialScoped 验证风控错误带宿主契约字段。
func TestRiskPluginErrorCredentialScoped(t *testing.T) {
	// 1. 人机验证：凭证级 + 重试秒数。
	err := riskPluginError(riskKindVerification, 600, "doubao_message_web", "semantic_reasoning")
	var abiErr *pluginabi.Error
	if !errors.As(err, &abiErr) {
		t.Fatalf("应返回 pluginabi.Error，实际 %T", err)
	}
	if !abiErr.CredentialScoped {
		t.Fatal("人机验证错误必须是凭证级")
	}
	if abiErr.RetryAfterSeconds != 600 {
		t.Fatalf("重试秒数应为 600，实际 %d", abiErr.RetryAfterSeconds)
	}
	if abiErr.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("HTTP 状态码应为 429，实际 %d", abiErr.HTTPStatus)
	}

	// 2. 请求过频：同样是凭证级 —— 上游按「同一账号 + 同一设备」判定，
	//    换号绕不过，冷却必须落在这个账号上而不是只冷当前模型。
	err = riskPluginError(riskKindRateLimit, 30, "", "")
	if !errors.As(err, &abiErr) {
		t.Fatalf("应返回 pluginabi.Error，实际 %T", err)
	}
	if !abiErr.CredentialScoped {
		t.Fatal("请求过频必须标记为凭证级")
	}
	if abiErr.Code != pluginabi.ErrorCodeTransientRateLimit {
		t.Fatalf("错误码应为 %s，实际 %s", pluginabi.ErrorCodeTransientRateLimit, abiErr.Code)
	}
	if abiErr.RetryAfterSeconds != 30 {
		t.Fatalf("重试秒数应为 30，实际 %d", abiErr.RetryAfterSeconds)
	}

	// 3. 非风控类别返回 nil。
	if got := riskPluginError(riskKindNone, 10, "", ""); got != nil {
		t.Fatalf("非风控类别应返回 nil，实际 %v", got)
	}
}

// TestApplyRiskControlTranslates 验证失败错误被翻译成凭证级错误。
func TestApplyRiskControlTranslates(t *testing.T) {
	resetRiskStates()

	// 1. 带 verify decision 的流内失败。
	err := applyRiskControl("account-a", &upstreamError{
		Code:     710022004,
		Message:  "上游要求人机验证",
		Decision: &riskDecision{Type: "verify", Subtype: "semantic_reasoning", VerifyScene: "doubao_message_web"},
	})
	var abiErr *pluginabi.Error
	if !errors.As(err, &abiErr) || !abiErr.CredentialScoped {
		t.Fatalf("应翻译成凭证级错误，实际 %v", err)
	}
	if !riskCooldownActive("account-a") {
		t.Fatal("失败账号应被记入凭证级冷却")
	}
	if riskCooldownActive("account-b") {
		t.Fatal("其它账号不应被冷却")
	}

	// 2. 非风控失败返回 nil，不记冷却。
	resetRiskStates()
	if got := applyRiskControl("account-a", &upstreamError{Code: 710012001, Message: "登录失效"}); got != nil {
		t.Fatalf("非风控失败应返回 nil，实际 %v", got)
	}
	if riskCooldownActive("account-a") {
		t.Fatal("非风控失败不应记入凭证级冷却")
	}

	// 3. 非 upstreamError 返回 nil。
	if got := applyRiskControl("account-a", errors.New("普通错误")); got != nil {
		t.Fatalf("普通错误应返回 nil，实际 %v", got)
	}
}

// TestErrorEnvelopeCarriesCredentialScoped 验证错误信封能把凭证级字段带给宿主。
//
// 宿主按 pluginabi.Envelope 解析插件响应：自定义信封结构会在序列化时丢掉
// CredentialScoped 与 RetryAfterSeconds，宿主收到的是普通失败，凭证级语义全丢。
func TestErrorEnvelopeCarriesCredentialScoped(t *testing.T) {
	resetRiskStates()

	err := applyRiskControl("account-a", &upstreamError{
		Code:     710022004,
		Decision: &riskDecision{Type: "verify"},
	})
	var abiErr *pluginabi.Error
	if !errors.As(err, &abiErr) {
		t.Fatalf("应返回 pluginabi.Error，实际 %T", err)
	}

	// 1. 用 pluginabi.Envelope 序列化后，字段必须还在。
	raw, errMarshal := json.Marshal(pluginabi.Envelope{OK: false, Error: abiErr})
	if errMarshal != nil {
		t.Fatalf("序列化失败：%v", errMarshal)
	}

	// 2. 宿主视角解码。
	var envelope pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &envelope); errUnmarshal != nil {
		t.Fatalf("解码失败：%v", errUnmarshal)
	}
	if envelope.OK || envelope.Error == nil {
		t.Fatal("应是错误信封")
	}
	if !envelope.Error.CredentialScoped {
		t.Fatal("宿主解码后必须仍能看到凭证级标记")
	}
	if envelope.Error.RetryAfterSeconds != int(riskVerificationCooldown.Seconds()) {
		t.Fatalf("重试秒数应为 %d，实际 %d", int(riskVerificationCooldown.Seconds()), envelope.Error.RetryAfterSeconds)
	}
}
