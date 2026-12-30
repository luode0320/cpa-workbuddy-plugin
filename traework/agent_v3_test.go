// agent_v3_test.go 覆盖官方 agent-v3 任务通道的请求构造、SSE 回译与错误形态。
package main

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// TestBuildTraeAgentV3Body 验证 create_agent_task 请求体的准入头之外的请求体字段。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，锁定 agent-v3 请求体契约。
func TestBuildTraeAgentV3Body(t *testing.T) {
	payload := map[string]any{
		"messages": []map[string]any{
			{"role": "system", "content": "你是助手"},
			{"role": "user", "content": "查询天气"},
		},
		"config_name": "Doubao-Seed-Code",
		"model":       "Doubao-Seed-Code",
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "get_weather",
				"description": "weather",
				"parameters":  `{"type":"object","properties":{"city":{"type":"string"}}}`,
			},
		}},
	}
	a := &traeAuth{Token: "tok", UserID: "uid-123", DeviceID: "1234567890123456", MachineID: strings.Repeat("AB", 32)}
	body := buildTraeAgentV3Body(payload, a)
	if body["config_name"] != "Doubao-Seed-Code" || body["model_name"] != "Doubao-Seed-Code" {
		t.Fatalf("config_name/model_name = %v/%v", body["config_name"], body["model_name"])
	}
	if body["user_id"] != "uid-123" || body["device_id"] != "919596956835102" {
		t.Fatalf("identity = %v/%v", body["user_id"], body["device_id"])
	}
	tools, _ := body["available_tool_list"].([]string)
	if len(tools) != traeAgentV3MinAvailableTools {
		t.Fatalf("available_tool_list = %v, want %d items", tools, traeAgentV3MinAvailableTools)
	}
	if tools[0] != "client_get_weather" {
		t.Errorf("tools[0] = %q, want client_get_weather", tools[0])
	}
	if !strings.HasPrefix(tools[1], "__trae_client_tool_slot_") {
		t.Errorf("tools[1] = %q, want placeholder slot", tools[1])
	}
	mcpList, _ := body["mcp_tool_list"].([]any)
	if len(mcpList) != 1 {
		t.Fatalf("mcp_tool_list len = %d, want 1", len(mcpList))
	}
	rawRules, _ := body["raw_rules"].([]any)
	if len(rawRules) != 1 {
		t.Fatalf("raw_rules = %v, want system prompt rule", rawRules)
	}
}

// TestBuildTraeAgentV3BodyBudgetUsesSerializedBody 验证完整请求体预算同时约束
// query/user_input/render_context 重复副本与 JSON 转义膨胀，并保留最新消息尾部。
func TestBuildTraeAgentV3BodyBudgetUsesSerializedBody(t *testing.T) {
	payload := map[string]any{
		"messages": []map[string]any{
			{"role": "user", "content": "旧问题\n" + strings.Repeat("x\\\"\t\n", 50000)},
			{"role": "user", "content": "最新消息末尾标记"},
		},
		"model": "Doubao-Seed-Code",
	}
	a := &traeAuth{Token: "tok", UserID: "uid-123", DeviceID: "1234567890123456", MachineID: strings.Repeat("AB", 32)}
	body := buildTraeAgentV3Body(payload, a)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	if len(raw) > traeAgentV3BodyMaxBytes {
		t.Fatalf("serialized body size = %d, want <= %d", len(raw), traeAgentV3BodyMaxBytes)
	}
	if len(raw) < traeAgentV3BodyMaxBytes-8*1024 {
		t.Fatalf("bounded body size = %d, unexpectedly far below budget %d", len(raw), traeAgentV3BodyMaxBytes)
	}
	query := body["query"].(string)
	var queryItems []struct {
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(query), &queryItems); err != nil || len(queryItems) != 1 {
		t.Fatalf("parse query: %v items=%d", err, len(queryItems))
	}
	if !strings.Contains(queryItems[0].Data.Content, "最新消息末尾标记") {
		t.Fatalf("bounded prompt lost latest message tail: %q", queryItems[0].Data.Content[len(queryItems[0].Data.Content)-80:])
	}
}

// TestTraeAgentV3Translator 验证 agent-v3 事件回译为 SOLO 风格 SSE。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，覆盖 thought/output/usage/error/completion。
func TestTraeAgentV3Translator(t *testing.T) {
	known := map[string]bool{"get_weather": true}
	tr := newAgentV3Translator(known)
	tr.handle(sseEvent{Event: "task_created", Data: `{"task_id":"t1","agent_run_id":"r1"}`})
	tr.handle(sseEvent{Event: "thought", Data: `{"thought":"想想","reasoning_content":"思路"}`})
	tr.handle(sseEvent{Event: "output", Data: `{"content":"正文"}`})
	tr.handle(sseEvent{Event: "message", Data: `{"message":"补充"}`})
	tr.handle(sseEvent{Event: "token_usage", Data: `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`})
	tr.handle(sseEvent{Event: "turn_completion", Data: `{"finish_reason":"stop"}`})
	out := string(tr.take())
	for _, want := range []string{
		"event: output",
		`"reasoning_content":"思路"`,
		`"response":"想想"`,
		`"response":"正文"`,
		`"response":"补充"`,
		"event: token_usage",
		"event: done",
		`"finish_reason":"stop"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("translated SSE missing %s in %s", want, out)
		}
	}
}

// TestTraeAgentV3ToolCallTranslation 验证工具调用分片合并、client_ 前缀剥离与 run_mcp 解包。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，锁定工具调用回译。
func TestTraeAgentV3ToolCallTranslation(t *testing.T) {
	known := map[string]bool{"get_weather": true}
	tr := newAgentV3Translator(known)
	tr.handle(sseEvent{Event: "tool_call", Data: `{"toolcall_id":"c1","tool_name":"client_get_weather","arguments":"{\"city\":\"上海\"}"}`})
	tr.handle(sseEvent{Event: "tool_call", Data: `{"toolcall_id":"c2","tool_name":"run_mcp","arguments":"{\"tool_name\":\"client_get_weather\",\"args\":\"{\\\"city\\\":\\\"北京\\\"}\"}"}`})
	tr.handle(sseEvent{Event: "turn_completion", Data: `{}`})
	out := string(tr.take())
	if !strings.Contains(out, `"tool_calls"`) {
		t.Fatalf("missing tool_calls output: %s", out)
	}
	if !strings.Contains(out, `"name":"get_weather"`) {
		t.Errorf("tool name not unwrapped: %s", out)
	}
	if !strings.Contains(out, `"finish_reason":"tool_calls"`) {
		t.Errorf("finish_reason = tool_calls missing: %s", out)
	}
}

// TestTraeAgentV3ErrorEvent 验证上游 error 事件原样透传。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增。
func TestTraeAgentV3ErrorEvent(t *testing.T) {
	tr := newAgentV3Translator(map[string]bool{})
	tr.handle(sseEvent{Event: "error", Data: `{"code":4011,"message":"access_rejected [U002]"}`})
	out := string(tr.take())
	if !strings.Contains(out, "event: error") || !strings.Contains(out, "4011") {
		t.Fatalf("error event not forwarded: %s", out)
	}
}

// TestTraeAgentV3ReaderStreams 验证流式回译按事件输出并可读到 done。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增。
func TestTraeAgentV3ReaderStreams(t *testing.T) {
	src := "event: thought\ndata: {\"thought\":\"你\"}\n\nevent: output\ndata: {\"content\":\"好\"}\n\nevent: turn_completion\ndata: {}\n\n"
	data, err := io.ReadAll(newTraeAgentV3SSEReader(strings.NewReader(src), map[string]bool{}))
	if err != nil {
		t.Fatalf("read translated: %v", err)
	}
	out := string(data)
	if !strings.Contains(out, `"response":"你"`) || !strings.Contains(out, `"response":"好"`) || !strings.Contains(out, "event: done") {
		t.Fatalf("stream translation missing expected events: %s", out)
	}
}

// TestFitAgentV3Transcript 验证超长历史按字节预算保留最新消息并折叠旧消息。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，上游 prompt 有 460KB 硬上限。
func TestFitAgentV3Transcript(t *testing.T) {
	parts := []string{"User: " + strings.Repeat("旧", 1000), "User: 最后一条必须保留"}
	out := fitAgentV3Transcript(parts, 600)
	if len(out) > 600 {
		t.Fatalf("len = %d, want <= 600", len(out))
	}
	if !strings.Contains(out, "最后一条必须保留") {
		t.Errorf("newest message lost: %s", out)
	}
	if !strings.Contains(out, "earlier message(s) omitted") {
		t.Errorf("missing omission marker: %s", out)
	}
}

// TestTraeAgentV3OSVersion 验证 X-Os-Version 空格转义形态。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增。
func TestTraeAgentV3OSVersion(t *testing.T) {
	if got := traeAgentV3OSVersion("Windows 11 Pro"); got != "Windows%2011%20Pro" {
		t.Fatalf("os version = %q", got)
	}
}

// TestBuildTraeRequestSpecAgentV3Tools 验证 buildTraeRequestSpec 会透传已知工具集合。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增。
func TestBuildTraeRequestSpecAgentV3Tools(t *testing.T) {
	payload := map[string]any{
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
		"config_name": "Doubao-Seed-Code",
		"tools":       []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather", "parameters": "{}"}}},
	}
	spec, err := buildTraeRequestSpec(&traeAuth{Token: "tok", UserID: "uid-123"}, payload, "https://example.test")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec: %v", err)
	}
	if !spec.KnownTools["get_weather"] {
		t.Fatalf("KnownTools = %v, want get_weather", spec.KnownTools)
	}
	raw, _ := json.Marshal(payload)
	if string(raw) == "" {
		t.Fatal("unexpected empty marshal")
	}
}

// TestAgentV3TranslatedStreamEndToEnd 验证回译后的 SSE 能被既有 collect/aggregate 消费（含工具调用）。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，锁定 agent-v3 与下游 SOLO 消费者的协议衔接。
func TestAgentV3TranslatedStreamEndToEnd(t *testing.T) {
	src := "event: task_created\ndata: {\"task_id\":\"t1\",\"agent_run_id\":\"r1\"}\n\n" +
		"event: thought\ndata: {\"thought\":\"思考中\"}\n\n" +
		"event: output\ndata: {\"content\":\"好的\"}\n\n" +
		"event: token_usage\ndata: {\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"call_1\",\"tool_name\":\"client_get_weather\",\"arguments\":\"{\\\"city\\\":\\\"上海\\\"}\"}\n\n" +
		"event: turn_completion\ndata: {\"finish_reason\":\"stop\"}\n\n"
	chunks, hasTools, _, detail, err := collectTraeStream(
		newTraeAgentV3SSEReader(strings.NewReader(src), map[string]bool{"get_weather": true}),
		"qwen3.8-max", 200,
	)
	if err != nil {
		t.Fatalf("collectTraeStream: %v", err)
	}
	if !hasTools {
		t.Fatalf("hasToolCalls = false, want true")
	}
	if detail.TotalTokens != 15 {
		t.Errorf("usage total = %d, want 15", detail.TotalTokens)
	}
	var joined strings.Builder
	for _, chunk := range chunks {
		joined.Write(chunk.Payload)
		joined.WriteByte('\n')
	}
	if !strings.Contains(joined.String(), `"name":"get_weather"`) {
		t.Fatalf("collected chunks missing tool call name: %s", joined.String())
	}
	if !strings.Contains(joined.String(), "思考中") || !strings.Contains(joined.String(), "好的") {
		t.Fatalf("collected chunks missing text/reasoning: %s", joined.String())
	}

	completion, _, err := aggregateTraeCompletion(
		newTraeAgentV3SSEReader(strings.NewReader(src), map[string]bool{"get_weather": true}),
		"qwen3.8-max", 200,
	)
	if err != nil {
		t.Fatalf("aggregateTraeCompletion: %v", err)
	}
	if !strings.Contains(string(completion), `"tool_calls"`) || !strings.Contains(string(completion), `"name":"get_weather"`) {
		t.Fatalf("aggregate missing tool_calls: %s", string(completion))
	}
}

// TestAgentV3MergeToolArgumentsPartial 验证流式分片 JSON 字符串的参数拼接。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，覆盖上游分片参数形态。
func TestAgentV3MergeToolArgumentsPartial(t *testing.T) {
	got := agentV3MergeToolArguments([]any{`{"city":"Pa`, `ris"}`})
	if got["city"] != "Paris" {
		t.Fatalf("merged args = %v, want city=Paris", got)
	}
}

// TestTraeAccessRejectedClassification 验证 U002 明确访问拒绝不进入冷却与换号。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，避免准入拒绝被误判成 4011 限流惩罚账号。
func TestTraeAccessRejectedClassification(t *testing.T) {
	body := `{"code":4011,"message":"access_rejected [U002]"}`
	if !isTraeAccessRejected(403, body) {
		t.Fatal("isTraeAccessRejected = false, want true")
	}
	if isAccountFailure(403, body) {
		t.Fatal("isAccountFailure = true for U002 access rejection, want false")
	}
	if got := classifyUpstreamFailure(403, body); got != failureScopeNone {
		t.Fatalf("classifyUpstreamFailure = %v, want none", got)
	}
	if !isSoftRateLimit(200, "upstream 200: 4011: exceeded the rate limit") {
		t.Fatal("ordinary 4011 must remain soft rate limit")
	}
}
