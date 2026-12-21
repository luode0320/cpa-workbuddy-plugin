package main

import (
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 上游瞬时故障、错误状态码透传与超时配置（2026-12-14）。
//
// 判据：502/5xx 与连接层超时必须被判为瞬时故障并进入模型级冷却；
// 请求体错误（400）不得判成瞬时故障，否则好账号会被冻住；
// 上游失败必须带真实状态码回到宿主，否则宿主会按 500 轮换全部账号；
// 响应头超时必须可配置且默认高于上游网关的首字节容忍时间；
// thinking_mode 三态各自的注入行为必须稳定。

// TestClassifyFailureTreats5xxAsTransient 验证 5xx 归入瞬时故障。
//
// 生产实测：华为网关在慢请求上于 61 秒起返回 502（HTML 错误页）。
// 该正文不含任何业务关键词，按关键词匹配必然漏判，
// 于是这类失败不进冷却，同一个号被反复打满一轮超时。
func TestClassifyFailureTreats5xxAsTransient(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504} {
		err := &upstreamStatusError{Status: status, Body: "<html><head><title>502 Bad Gateway</title></head></html>"}
		if got := classifyFailure(err); got != failureClassTransient {
			t.Errorf("status %d class = %q, want %q", status, got, failureClassTransient)
		}
	}
}

// TestClassifyFailureKeepsAccountAndModelPriority 验证账号级与模型级仍优先。
//
// 5xx 不得吞掉更精确的判据：401/403 是凭据问题，404/405 是模型问题。
func TestClassifyFailureKeepsAccountAndModelPriority(t *testing.T) {
	if got := classifyFailure(&upstreamStatusError{Status: 401}); got != failureClassAccount {
		t.Errorf("401 class = %q, want %q", got, failureClassAccount)
	}
	if got := classifyFailure(&upstreamStatusError{Status: 404}); got != failureClassModel {
		t.Errorf("404 class = %q, want %q", got, failureClassModel)
	}
}

// TestClassifyFailureKeepsRequestFaultAsNone 验证请求体错误不判成瞬时故障。
//
// 400 是请求本身写错了，换号重试没有意义。
// 判成瞬时故障会把好账号冻掉：生产实测请求体错误出现过
// 流式端点报 operation [ChatCompletion]、非流式报 operation [TextCompletion]，
// 这类错误与账号质量无关。
func TestClassifyFailureKeepsRequestFaultAsNone(t *testing.T) {
	for _, status := range []int{400, 409, 413, 422} {
		err := &upstreamStatusError{Status: status, Body: "invalid request"}
		if got := classifyFailure(err); got != failureClassNone {
			t.Errorf("status %d class = %q, want %q", status, got, failureClassNone)
		}
	}
}

// TestClassifyFailureTreatsTimeoutAsTransient 验证超时类错误归入瞬时故障。
func TestClassifyFailureTreatsTimeoutAsTransient(t *testing.T) {
	cases := []error{
		errors.New("net/http: timeout awaiting response headers"),
		errors.New("net/http: TLS handshake timeout"),
		errors.New("write tcp 10.0.74.3:47582->49.4.36.54:443: use of closed network connection"),
	}
	for _, err := range cases {
		if got := classifyFailure(err); got != failureClassTransient {
			t.Errorf("error %q class = %q, want %q", err.Error(), got, failureClassTransient)
		}
	}
}

// TestClassifyFailureDetectsNetTimeoutError 验证 net.Error 超时被识别。
func TestClassifyFailureDetectsNetTimeoutError(t *testing.T) {
	err := &net.DNSError{IsTimeout: true, Err: "i/o timeout"}
	if got := classifyFailure(err); got != failureClassTransient {
		t.Errorf("net timeout class = %q, want %q", got, failureClassTransient)
	}
}

// TestRecordExecutorOutcomeCoolsDownOnTransientFailure 验证瞬时故障的歇脚归属。
//
// 2026-12-21 口径变更：502 是网关级瞬态，对整池账号同时成立，
// 因此只拉全局闸门，不再记到具体「账号 × 模型」上。
// 旧口径（记到单个组合）的后果是冷却一结束该账号就回到候选集、再被打一次 502，
// 用户侧看到「一个一个账号轮流冷却」。
func TestRecordExecutorOutcomeCoolsDownOnTransientFailure(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetGlobalTransient()
	defer resetGlobalTransient()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 502, Body: "<html>502 Bad Gateway</html>"})
	if isModelCoolingDown("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017") {
		t.Error("a 502 failure must not freeze a single account-model pair")
	}
	if !globalTransientActive() {
		t.Error("a 502 failure must arm the global gateway gate")
	}
}

// TestRecordExecutorOutcomeCoolsDownOnTimeout 验证超时进冷却。
func TestRecordExecutorOutcomeCoolsDownOnTimeout(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, errors.New("net/http: timeout awaiting response headers"))
	if !isModelCoolingDown("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017") {
		t.Error("a timeout failure must enter the model cooldown table")
	}
}

// TestRecordExecutorOutcomeKeepsRequestFaultOutOfCooldown 验证 400 不进冷却。
func TestRecordExecutorOutcomeKeepsRequestFaultOutOfCooldown(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	req := executorRequestForTest("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 400, Body: "invalid request"})
	if isModelCoolingDown("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017") {
		t.Error("a request fault must not freeze the account")
	}
}

// TestResponseHeaderTimeoutDefaultsAboveGatewayTolerance 验证默认响应头超时。
//
// 上游网关在慢请求上于 61 秒起返回 502，响应头超时必须高于该门槛，
// 否则本可以成功的慢请求在拿到响应前就被掐断。
func TestResponseHeaderTimeoutDefaultsAboveGatewayTolerance(t *testing.T) {
	cfg := featureConfig{}
	if got := cfg.responseHeaderTimeout(); got != defaultResponseHeaderTimeoutSecs*time.Second {
		t.Errorf("responseHeaderTimeout = %v, want default %v", got, defaultResponseHeaderTimeoutSecs*time.Second)
	}
	if cfg.responseHeaderTimeout() <= 60*time.Second {
		t.Error("the default response header timeout must exceed 60s")
	}
}

// TestResponseHeaderTimeoutAcceptsOverride 验证响应头超时可配置。
func TestResponseHeaderTimeoutAcceptsOverride(t *testing.T) {
	value := 300
	cfg := featureConfig{ResponseHeaderTimeoutSecs: &value}
	if got := cfg.responseHeaderTimeout(); got != 300*time.Second {
		t.Errorf("responseHeaderTimeout = %v, want 300s", got)
	}
	zero := 0
	cfg2 := featureConfig{ResponseHeaderTimeoutSecs: &zero}
	if got := cfg2.responseHeaderTimeout(); got != defaultResponseHeaderTimeoutSecs*time.Second {
		t.Errorf("responseHeaderTimeout = %v, want default for zero", got)
	}
}

// TestThinkingModeAccessors 验证 thinking_mode 三态。
func TestThinkingModeAccessors(t *testing.T) {
	if got := (featureConfig{}).thinkingMode(); got != thinkingModeAuto {
		t.Errorf("thinkingMode = %q, want %q for the empty config", got, thinkingModeAuto)
	}
	if got := (featureConfig{ThinkingMode: "on"}).thinkingMode(); got != thinkingModeOn {
		t.Errorf("thinkingMode = %q, want %q", got, thinkingModeOn)
	}
	if got := (featureConfig{ThinkingMode: "OFF"}).thinkingMode(); got != thinkingModeAuto {
		t.Errorf("thinkingMode = %q, want %q", got, thinkingModeAuto)
	}
	if got := (featureConfig{ThinkingMode: "garbage"}).thinkingMode(); got != thinkingModeAuto {
		t.Errorf("thinkingMode = %q, want %q for garbage", got, thinkingModeAuto)
	}
}

// TestInjectThinkingRespectsOffMode 验证 thinking_mode=off 时不注入。
func TestInjectThinkingRespectsOffMode(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ThinkingMode: thinkingModeOff})
	obj := map[string]any{"model": "GLM-5.3"}
	if injectThinking(obj, "GLM-5.3") {
		t.Fatal("injectThinking must not inject in the off mode")
	}
}

// TestInjectThinkingSkipsUnsupportedModelInOnMode 验证 on 模式仍跳过不支持的模型。
func TestInjectThinkingSkipsUnsupportedModelInOnMode(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ThinkingMode: thinkingModeOn})
	obj := map[string]any{}
	if injectThinking(obj, "No-Such-Model") {
		t.Fatal("injectThinking returned true for an unknown model")
	}
	if _, exists := obj["thinking"]; exists {
		t.Errorf("thinking must not be injected for an unsupported model: %v", obj)
	}
}

// TestExecutorErrorEnvelopeCarriesUpstreamStatus 验证上游失败带真实状态码。
//
// 缺省状态码时宿主只能按 500 处理，会把请求体错误（400）也轮换一遍账号。
func TestExecutorErrorEnvelopeCarriesUpstreamStatus(t *testing.T) {
	err := executorErrorEnvelope(&upstreamStatusError{Status: 400, Body: "invalid request"})
	if got := executorStatusCode(err); got != 400 {
		t.Errorf("status = %d, want 400", got)
	}
	err = executorErrorEnvelope(&upstreamStatusError{Status: 502, Body: "<html>502 Bad Gateway</html>"})
	if got := executorStatusCode(err); got != 502 {
		t.Errorf("status = %d, want 502", got)
	}
}

// TestExecutorErrorEnvelopeFallsBackToServerError 验证未知错误按 500 报。
func TestExecutorErrorEnvelopeFallsBackToServerError(t *testing.T) {
	err := executorErrorEnvelope(errors.New("something went wrong"))
	if got := executorStatusCode(err); got != 500 {
		t.Errorf("status = %d, want 500", got)
	}
}

// TestExecutorErrorEnvelopeKeepsCause 验证错误链被保留。
func TestExecutorErrorEnvelopeKeepsCause(t *testing.T) {
	cause := &upstreamStatusError{Status: 502, Body: "<html>502 Bad Gateway</html>"}
	err := executorErrorEnvelope(cause)
	if !errors.Is(err, cause) {
		t.Error("the original error must stay reachable through the wrapper")
	}
}

// TestErrorEnvelopeIncludesHTTPStatus 验证错误回包带 http_status。
//
// 宿主据此区分「值得换号重试」与「重试无用」。
func TestErrorEnvelopeIncludesHTTPStatus(t *testing.T) {
	raw := errorEnvelope("upstream_error", "upstream http 502", 502)
	var payload struct {
		OK    bool `json:"ok"`
		Error struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			HTTPStatus int    `json:"http_status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.OK {
		t.Fatal("the envelope must not be ok")
	}
	if payload.Error.HTTPStatus != 502 {
		t.Errorf("http_status = %d, want 502", payload.Error.HTTPStatus)
	}
}

// TestErrorEnvelopeOmitsHTTPStatusByDefault 验证不带状态码时不写该字段。
func TestErrorEnvelopeOmitsHTTPStatusByDefault(t *testing.T) {
	raw := errorEnvelope("unknown_method", "unknown method")
	if containsPayloadKey(raw, "http_status") {
		t.Error("http_status must be omitted when the status is unknown")
	}
}

// TestSchedulerRejectsWhenAllCandidatesCoolingDown 验证全冷却时显式拒绝。
//
// 返回 Handled:false 会让宿主回退到内建调度器，而内建调度器不认插件冷却表，
// 于是刚冷却掉的账号会被立刻重新选中，冷却形同虚设。
func TestSchedulerRejectsWhenAllCandidatesCoolingDown(t *testing.T) {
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
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if !result.Handled {
		t.Fatal("the plugin must handle the request to reject it")
	}
	if !result.Reject {
		t.Error("the plugin must reject the request when every candidate is cooling down")
	}
	if result.AuthID != "" {
		t.Errorf("auth id = %q, want empty on rejection", result.AuthID)
	}
}

// TestSchedulerRejectsWhenAllCandidatesDisabled 验证全禁用时同样拒绝。
func TestSchedulerRejectsWhenAllCandidatesDisabled(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	resetSchedulerIndex()
	req := pluginapi.SchedulerPickRequest{
		Model: "GLM-5.3",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			devecoCandidate("deveco-disabled.json", "disabled"),
		},
	}
	raw, err := handleSchedulerPick(mustJSON(t, req))
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	result := pickResult(t, raw)
	if !result.Reject {
		t.Error("the plugin must reject the request when every candidate is disabled")
	}
}

// containsPayloadKey 判断回包 JSON 里是否出现某个键。
//
// [参数] raw 回包字节；key 键名。
// [返回] bool：是否出现该键。
// 最近修改时间：2026-12-14 03:30:00；改动原因：新增错误信封断言辅助。
func containsPayloadKey(raw []byte, key string) bool {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	inner, ok := payload["error"].(map[string]any)
	if !ok {
		return false
	}
	_, exists := inner[key]
	return exists
}
