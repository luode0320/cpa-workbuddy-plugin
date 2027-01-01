// rawchat_test.go 覆盖 raw_chat 端点接入后的请求构造、身份派生与端到端接入路径。
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rawChatUUIDPattern 匹配 randomUUID 生成的 v4 UUID 形态。
var rawChatUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// resetRawChatTestState 清理 raw_chat 相关全局状态，避免用例间互相污染。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，隔离通道映射、raw 模型映射与目录刷新时间。
func resetRawChatTestState(t *testing.T) {
	t.Helper()
	resetTraeModelFunctions()
	resetTraeMaxModeConfigs()
	traeCanonicalModelNames.Range(func(key, _ any) bool {
		traeCanonicalModelNames.Delete(key)
		return true
	})
	traeRawCatalogRefreshMu.Lock()
	traeRawCatalogLastRefresh = time.Time{}
	traeRawCatalogRefreshMu.Unlock()
	t.Cleanup(func() {
		resetTraeModelFunctions()
		resetTraeMaxModeConfigs()
		traeCanonicalModelNames.Range(func(key, _ any) bool {
			traeCanonicalModelNames.Delete(key)
			return true
		})
		traeRawCatalogRefreshMu.Lock()
		traeRawCatalogLastRefresh = time.Time{}
		traeRawCatalogRefreshMu.Unlock()
	})
}

// TestDeriveTraeChatDeviceID15 验证 15 位设备号派生与上游参考实现一致。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，锁定 SHA-256 种子派生算法结果。
func TestDeriveTraeChatDeviceID15(t *testing.T) {
	tests := []struct {
		seed string
		want string
	}{
		{seed: "uid-123", want: "919596956835102"},
		{seed: "10000000000000001", want: "570850088700313"},
		{seed: "", want: "170789623621479"},
	}
	for _, tc := range tests {
		got := deriveTraeChatDeviceID15(tc.seed)
		if got != tc.want {
			t.Fatalf("deriveTraeChatDeviceID15(%q) = %q, want %q", tc.seed, got, tc.want)
		}
		if !isTraeChatDeviceID15(got) {
			t.Fatalf("derived device id %q is not 15 digits", got)
		}
	}
}

// TestTraeChatDeviceID 验证 15 位设备号原样保留、其余形态按账号身份稳定派生。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，覆盖已合规原值与 16 位/缺省值的派生分支。
func TestTraeChatDeviceID(t *testing.T) {
	// 1. 已是 15 位纯数字：原样保留。
	keep := "123456789012345"
	if got := traeChatDeviceID(&traeAuth{DeviceID: keep, UserID: "uid-123"}); got != keep {
		t.Fatalf("15-digit device id = %q, want %q", got, keep)
	}
	// 2. 16 位旧设备号：按 uid 派生。
	if got := traeChatDeviceID(&traeAuth{DeviceID: "1234567890123456", UserID: "uid-123"}); got != "919596956835102" {
		t.Fatalf("derived device id = %q, want 919596956835102", got)
	}
	// 3. 缺 uid：种子退化为 JSON 数组 [machineId, deviceId]。
	a := &traeAuth{MachineID: "m1", DeviceID: "d1"}
	if seed := traeChatIdentitySeed(a); seed != `["m1","d1"]` {
		t.Fatalf("identity seed = %q, want [m1,d1] json array", seed)
	}
	if got, want := traeChatDeviceID(a), deriveTraeChatDeviceID15(`["m1","d1"]`); got != want {
		t.Fatalf("machine seed device id = %q, want %q", got, want)
	}
	// 4. nil 账号：种子为空串，仍返回 15 位派生号。
	if got := traeChatDeviceID(nil); got != "170789623621479" {
		t.Fatalf("nil account device id = %q, want 170789623621479", got)
	}
}

// TestTraeChatMachineID 验证机器码：64 位小写原样、 大写转小写、非法值按身份生成 sha256。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，锁定 raw_chat 机器指纹形态。
func TestTraeChatMachineID(t *testing.T) {
	lower := strings.Repeat("ab", 32)
	upper := strings.Repeat("AB", 32)
	if got := traeChatMachineID(&traeAuth{MachineID: lower, UserID: "uid-123"}); got != lower {
		t.Fatalf("lower hex machine id = %q, want passthrough", got)
	}
	if got := traeChatMachineID(&traeAuth{MachineID: upper, UserID: "uid-123"}); got != lower {
		t.Fatalf("upper hex machine id = %q, want %q", got, lower)
	}
	if got := traeChatMachineID(&traeAuth{MachineID: "invalid", UserID: "uid-123"}); got != "d3821e465d3e1aca511edcaf6a2f2707a7f7665e041888f3b375eaf5f6b6652b" {
		t.Fatalf("derived machine id = %q", got)
	}
	if got := traeChatMachineID(nil); got != "3808f1319f3368a597f9113cf670f843add18d1a0030df9d3dd33c833bf2aee2" {
		t.Fatalf("nil account machine id = %q", got)
	}
}

// TestRawDevModelName 验证仅提取 __dev 档位并忽略其它档位。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，确保 raw_chat 模型名来自目录真实明细。
func TestRawDevModelName(t *testing.T) {
	details := []traeModelDetailItem{
		{ModelName: "doubao__max", MaxTokens: 128000},
		{ModelName: "doubao__dev", MaxTokens: 32000},
	}
	if got := rawDevModelName(details); got != "doubao__dev" {
		t.Fatalf("rawDevModelName = %q, want doubao__dev", got)
	}
	if got := rawDevModelName([]traeModelDetailItem{{ModelName: "doubao__max"}}); got != "" {
		t.Fatalf("rawDevModelName without dev = %q, want empty", got)
	}
}

// TestFetchTraeModelsStoresRawModelName 验证目录拉取会把 __dev 模型名登记到 raw 映射。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，覆盖 fetchTraeModels 的 raw 映射合并分支。
func TestFetchTraeModelsStoresRawModelName(t *testing.T) {
	resetRawChatTestState(t)
	withTraeModelServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req traeModelDetailRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Function == traeCatalogSolo {
			_, _ = w.Write([]byte(`{"config_info_list":[{"config_name":"solo-only-model","display_config":{"display_name":"Solo"},"model_detail_list":[{"model_name":"solo-only-model__dev","max_tokens":32000}]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"config_info_list":[{"config_name":"Doubao-Seed-2.1-Pro","display_config":{"display_name":"Seed 2.1 Pro"},"model_detail_list":[{"model_name":"Doubao-Seed-2.1-Pro__max","max_tokens":128000},{"model_name":"Doubao-Seed-2.1-Pro__dev","max_tokens":32000}]}]}`))
	})
	if _, err := fetchTraeModels(&traeAuth{Token: "test-token", UserID: "test-user"}); err != nil {
		t.Fatalf("fetchTraeModels: %v", err)
	}
	if got := traeRawModelForConfig("Doubao-Seed-2.1-Pro"); got != "Doubao-Seed-2.1-Pro__dev" {
		t.Fatalf("raw model for Doubao-Seed-2.1-Pro = %q", got)
	}
	if got := traeRawModelForConfig("solo-only-model"); got != "solo-only-model__dev" {
		t.Fatalf("raw model for solo-only-model = %q", got)
	}
}

// TestEnsureTraeRawModelNameThrottled 验证映射缺失时回源一次并在节流窗口内不重复请求。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，覆盖热重载后首次请求补目录的节流逻辑。
func TestEnsureTraeRawModelNameThrottled(t *testing.T) {
	resetRawChatTestState(t)
	hits := 0
	withTraeModelServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"config_info_list":[{"config_name":"Doubao-Seed-Code","display_config":{},"model_detail_list":[{"model_name":"Doubao-Seed-Code__dev","max_tokens":32000}]}]}`))
	})
	payload := map[string]any{"config_name": "Doubao-Seed-Code", "function": "chat_v3"}
	a := &traeAuth{Token: "test-token", UserID: "uid-123"}
	ensureTraeRawModelName(a, payload)
	if hits == 0 {
		t.Fatalf("expected directory refresh request")
	}
	if got := traeRawModelForConfig("Doubao-Seed-Code"); got != "Doubao-Seed-Code__dev" {
		t.Fatalf("raw model after ensure = %q", got)
	}
	before := hits
	resetTraeRawModelNames()
	ensureTraeRawModelName(a, payload)
	if hits != before {
		t.Fatalf("expected throttled refresh, hits %d -> %d", before, hits)
	}
}

// TestBuildTraeRequestSpecAgentV3 验证精确 config_name 走官方 agent-v3 主通道且不修改原 payload。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：raw_chat 被 4011 拒绝，改锁 create_agent_task 请求形态。
func TestBuildTraeRequestSpecAgentV3(t *testing.T) {
	resetRawChatTestState(t)
	payload := map[string]any{
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
		"function":    soloWorkLite,
		"stream":      false,
		"config_name": "Doubao-Seed-Code",
		"model":       "Doubao-Seed-Code",
		"max_tokens":  32,
	}
	upperMachine := strings.Repeat("AB", 32)
	a := &traeAuth{Token: "tok", UserID: "uid-123", DeviceID: "1234567890123456", MachineID: upperMachine}

	// 1. agent-v3 命中：URL / 准入头 / 请求体字段齐全。
	spec, err := buildTraeRequestSpec(a, payload, "https://example.test/")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec: %v", err)
	}
	if spec.URL != "https://example.test"+traeAgentV3CreatePath {
		t.Fatalf("URL = %q, want agent-v3 endpoint", spec.URL)
	}
	if !spec.AgentV3 {
		t.Fatalf("spec.AgentV3 = false, want true")
	}
	headerChecks := map[string]string{
		"X-Ide-Token":        "tok",
		"x-plugin-channel":   "icube-ai",
		"x-app-id":           traeAgentV3AppID,
		"x-ide-version-code": traeAgentV3VersionCode,
		"X-Helios":           "1:ofm:agent",
		"x-device-id":        "919596956835102",
		"x-machine-id":       strings.Repeat("ab", 32),
		"x-uid":              "uid-123",
		"Authorization":      "Cloud-IDE-JWT tok",
	}
	for k, want := range headerChecks {
		if got := spec.Headers.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	if medusa := spec.Headers.Get("X-Medusa"); !regexp.MustCompile(`^m[0-9a-f]{16}$`).MatchString(medusa) {
		t.Errorf("X-Medusa = %q, want ^m[0-9a-f]{16}$", medusa)
	}

	var body map[string]any
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("decode spec body: %v", err)
	}
	if body["config_name"] != "Doubao-Seed-Code" || body["model_name"] != "Doubao-Seed-Code" {
		t.Errorf("config_name/model_name = %v/%v", body["config_name"], body["model_name"])
	}
	if body["agent_type"] != "solo_agent" || body["function"] != "solo_agent" {
		t.Errorf("agent_type/function = %v/%v", body["agent_type"], body["function"])
	}
	if body["config_source"] != float64(1) {
		t.Errorf("config_source = %v, want 1", body["config_source"])
	}
	tools, _ := body["available_tool_list"].([]any)
	if len(tools) != traeAgentV3MinAvailableTools {
		t.Errorf("available_tool_list len = %d, want %d", len(tools), traeAgentV3MinAvailableTools)
	}
	for i, item := range tools {
		name, _ := item.(string)
		if !strings.HasPrefix(name, "__trae_client_tool_slot_") {
			t.Errorf("tool[%d] = %q, want slot placeholder", i, name)
		}
	}
	query, _ := body["query"].(string)
	if !strings.Contains(query, "## Conversation Transcript") {
		t.Errorf("query = %q, want transcript prompt", query)
	}

	// 2. 原始 payload 必须未被改写。
	if payload["function"] != soloWorkLite || payload["stream"] != false {
		t.Fatalf("original payload mutated: function=%v stream=%v", payload["function"], payload["stream"])
	}
	for _, key := range []string{"model_name", "config_source", "session_id", "agent_type"} {
		if _, exists := payload[key]; exists {
			t.Fatalf("original payload gained key %s", key)
		}
	}
}

// TestBuildTraeRequestSpecFallbackOldEndpoint 验证无精确 config_name 时保持旧端点兜底形态。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：无 config_name 的请求没有精确模型名，仍走旧端点。
func TestBuildTraeRequestSpecFallbackOldEndpoint(t *testing.T) {
	resetRawChatTestState(t)
	payload := map[string]any{
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
		"function":   soloWorkLite,
		"stream":     false,
		"max_tokens": 16,
	}
	a := &traeAuth{Token: "tok", UserID: "uid-123", DeviceID: "1234567890123456"}
	spec, err := buildTraeRequestSpec(a, payload, "https://example.test")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec: %v", err)
	}
	if spec.URL != "https://example.test"+llmUtilsChatPath {
		t.Fatalf("URL = %q, want legacy endpoint", spec.URL)
	}
	if spec.AgentV3 {
		t.Fatalf("spec.AgentV3 = true, want false for legacy endpoint")
	}
	if got := spec.Headers.Get("X-Ide-Token"); got != "" {
		t.Fatalf("legacy request must not carry X-Ide-Token, got %q", got)
	}
	if got := spec.Headers.Get("X-Plugin-Channel"); got != "" {
		t.Fatalf("legacy request must not carry X-Plugin-Channel, got %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("decode legacy body: %v", err)
	}
	if body["model_name"] != nil {
		t.Fatalf("legacy body must not carry model_name, got %v", body["model_name"])
	}
	if body["stream"] != false {
		t.Fatalf("legacy stream = %v, want false", body["stream"])
	}
}

// TestStreamErrDataNumericAndStringCode 验证 SSE 错误码兼容数字与字符串两种形态。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，锁定 4011/4008 业务码提取结果。
func TestStreamErrDataNumericAndStringCode(t *testing.T) {
	if got := streamErrData(`{"code":4011,"message":"exceeded the rate limit"}`); got != "4011: exceeded the rate limit" {
		t.Fatalf("numeric code = %q", got)
	}
	if got := streamErrData(`{"code":"4008","message":"quota"}`); got != "4008: quota" {
		t.Fatalf("string code = %q", got)
	}
	if got := streamErrData(`{"message":"plain"}`); got != "plain" {
		t.Fatalf("message only = %q", got)
	}
	if got := streamErrData("not-json"); got != "" {
		t.Fatalf("invalid payload = %q, want empty", got)
	}
}

// TestCallLLMAndStreamUseAgentV3Endpoint 验证同步与流式入口发出 create_agent_task 并回译 agent-v3 SSE。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：覆盖 callLLM / callLLMStream 的 agent-v3 端到端接入。
func TestCallLLMAndStreamUseAgentV3Endpoint(t *testing.T) {
	resetRawChatTestState(t)

	var paths []string
	var bodies []map[string]any
	withTraeModelServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
		if r.URL.Path != traeAgentV3CreatePath {
			t.Errorf("request path = %q, want %q", r.URL.Path, traeAgentV3CreatePath)
		}
		if got := r.Header.Get("X-Helios"); got != "1:ofm:agent" {
			t.Errorf("X-Helios = %q, want 1:ofm:agent", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: task_created\ndata: {\"task_id\":\"t1\"}\n\nevent: thought\ndata: {\"thought\":\"hi\"}\n\nevent: turn_completion\ndata: {\"finish_reason\":\"stop\"}\n\n"))
	})

	payload := map[string]any{
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
		"function":    soloWorkLite,
		"stream":      true,
		"config_name": "Doubao-Seed-Code",
		"model":       "Doubao-Seed-Code",
		"max_tokens":  16,
	}
	a := &traeAuth{Token: "tok", UserID: "uid-123"}

	// 1. 非流式入口：callLLM 应走 agent-v3 并把回译后的 SOLO SSE 交给调用方。
	resp, err := callLLM(a, payload, "auth-non-stream")
	if err != nil {
		t.Fatalf("callLLM: %v", err)
	}
	if !strings.Contains(string(resp.Body), "event: done") || !strings.Contains(string(resp.Body), "event: output") {
		t.Fatalf("callLLM body missing translated SSE: %s", string(resp.Body))
	}

	// 2. 流式入口：callLLMStream 同样走 agent-v3 并可实时读出回译后的 SSE。
	stream, statusCode, err := callLLMStream(a, payload, "auth-stream", "")
	if err != nil {
		t.Fatalf("callLLMStream: %v", err)
	}
	if statusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", statusCode)
	}
	streamBody, readErr := io.ReadAll(newHostStreamReader(stream))
	stream.Close()
	if readErr != nil {
		t.Fatalf("read stream: %v", readErr)
	}
	if !strings.Contains(string(streamBody), "event: done") || !strings.Contains(string(streamBody), "event: output") {
		t.Fatalf("stream body missing translated SSE: %s", string(streamBody))
	}

	// 3. 两次请求都必须到达 create_agent_task，并携带精确模型名。
	if len(paths) != 2 || len(bodies) != 2 {
		t.Fatalf("captured requests = %d/%d, want 2/2", len(paths), len(bodies))
	}
	for i, body := range bodies {
		if body["config_name"] != "Doubao-Seed-Code" || body["model_name"] != "Doubao-Seed-Code" {
			t.Errorf("request %d config_name/model_name = %v/%v", i, body["config_name"], body["model_name"])
		}
	}
}
