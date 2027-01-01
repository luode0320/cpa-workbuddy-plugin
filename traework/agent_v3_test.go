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

// TestBuildTraeAgentV3BodyPreservesFullTranscript 验证请求体不再截断 transcript，
// 最早与最新消息都原样进入 query（即使序列化后超过旧的 460 KiB 上限）。
func TestBuildTraeAgentV3BodyPreservesFullTranscript(t *testing.T) {
	payload := map[string]any{
		"messages": []map[string]any{
			{"role": "user", "content": "最早消息标记\n" + strings.Repeat("x\\\"\t\n", 50000)},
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
	if len(raw) <= 460*1024 {
		t.Fatalf("serialized body size = %d, want > 460 KiB to prove no truncation", len(raw))
	}
	query, _ := body["query"].(string)
	var queryItems []struct {
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(query), &queryItems); err != nil || len(queryItems) != 1 {
		t.Fatalf("parse query: %v items=%d", err, len(queryItems))
	}
	content := queryItems[0].Data.Content
	if !strings.Contains(content, "最早消息标记") {
		t.Fatalf("full transcript lost earliest message")
	}
	if !strings.Contains(content, "最新消息末尾标记") {
		t.Fatalf("full transcript lost newest message")
	}
}

// TestBuildTraeRequestSpecSlimsOversizedBody 验证大 prompt 请求仅收紧 user_input 的重复正文副本，
// render_context.variables 与顶层 query 仍保留完整历史。
// [参数] t: 当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，锁定 user_input 256 KiB 准入红线去重与正常请求零变化。
func TestBuildTraeRequestSpecSlimsOversizedBody(t *testing.T) {
	a := &traeAuth{Token: "tok", UserID: "uid-123", DeviceID: "1234567890123456", MachineID: strings.Repeat("AB", 32)}
	makePayload := func(text string) map[string]any {
		return map[string]any{
			"messages":    []map[string]any{{"role": "user", "content": text}},
			"model":       "deepseek-v4.1-flash-1214",
			"config_name": "deepseek-v4.1-flash-1214",
		}
	}
	decodeBody := func(raw []byte) (map[string]any, map[string]any, map[string]any) {
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		ui, _ := body["user_input"].(map[string]any)
		rc, _ := body["render_context"].(map[string]any)
		varsStr, _ := rc["variables"].(string)
		var vars map[string]any
		if err := json.Unmarshal([]byte(varsStr), &vars); err != nil {
			t.Fatalf("unmarshal variables: %v", err)
		}
		return body, ui, vars
	}
	assertVarsFull := func(name string, vars map[string]any, want string) {
		t.Helper()
		for _, key := range []string{"raw_input", "input", "user_input"} {
			value, _ := vars[key].(string)
			if !strings.Contains(value, want) {
				t.Fatalf("%s variables[%s] = %q, want full prompt containing %q", name, key, value, want)
			}
		}
	}
	firstText := func(ui map[string]any) string {
		t.Helper()
		items, _ := ui["messages"].([]any)
		if len(items) == 0 {
			t.Fatalf("user_input.messages missing")
		}
		item, _ := items[0].(map[string]any)
		text, _ := item["text_content"].(string)
		return text
	}

	// 1. 正常小请求不触发瘦身：user_input 与 variables 保持完整。
	smallText := "hello small"
	smallSpec, err := buildTraeRequestSpec(a, makePayload(smallText), "https://unit.test")
	if err != nil {
		t.Fatalf("build small spec: %v", err)
	}
	_, smallUI, smallVars := decodeBody(smallSpec.Body)
	if got := firstText(smallUI); !strings.Contains(got, smallText) {
		t.Fatalf("small user_input.messages = %q, want full prompt", got)
	}
	assertVarsFull("small", smallVars, smallText)

	// 2. 135k 英文：user_input 收紧到 256 KiB 红线以内，variables 与顶层 query 仍保留完整历史。
	oldText := "最早暗号：紫色凤凰"
	bigText := oldText + strings.Repeat("x", 135000)
	bigSpec, err := buildTraeRequestSpec(a, makePayload(bigText), "https://unit.test")
	if err != nil {
		t.Fatalf("build big spec: %v", err)
	}
	bigBody, bigUI, bigVars := decodeBody(bigSpec.Body)
	if got := firstText(bigUI); got != traeAgentV3TextPlaceholder {
		t.Fatalf("big user_input.messages text_content = %q, want %q", got, traeAgentV3TextPlaceholder)
	}
	bigUIRaw, _ := json.Marshal(bigUI)
	if len(bigUIRaw) > 262144 {
		t.Fatalf("big user_input = %d bytes, want <= 262144", len(bigUIRaw))
	}
	if uiQuery, _ := bigUI["query"].(string); !strings.Contains(uiQuery, bigText) {
		t.Fatalf("big user_input.query lost full prompt")
	}
	assertVarsFull("big", bigVars, bigText)
	if bodyQuery, _ := bigBody["query"].(string); !strings.Contains(bodyQuery, bigText) {
		t.Fatalf("big body query lost full prompt")
	}

	// 3. 46k 中文：同样在 user_input 256 KiB 红线以内，variables 保留完整历史。
	zhText := strings.Repeat("中", 46000)
	zhSpec, err := buildTraeRequestSpec(a, makePayload(zhText), "https://unit.test")
	if err != nil {
		t.Fatalf("build zh spec: %v", err)
	}
	_, zhUI, zhVars := decodeBody(zhSpec.Body)
	if got := firstText(zhUI); got != traeAgentV3TextPlaceholder {
		t.Fatalf("zh user_input.messages text_content = %q, want %q", got, traeAgentV3TextPlaceholder)
	}
	zhUIRaw, _ := json.Marshal(zhUI)
	if len(zhUIRaw) > 262144 {
		t.Fatalf("zh user_input = %d bytes, want <= 262144", len(zhUIRaw))
	}
	assertVarsFull("zh", zhVars, zhText)

	// 4. 300k 英文：user_input.query 也缩为占位，完整历史仍保留在 variables 与顶层 query。
	hugeText := strings.Repeat("y", 300000)
	hugeSpec, err := buildTraeRequestSpec(a, makePayload(hugeText), "https://unit.test")
	if err != nil {
		t.Fatalf("build huge spec: %v", err)
	}
	hugeBody, hugeUI, hugeVars := decodeBody(hugeSpec.Body)
	if got := firstText(hugeUI); got != traeAgentV3TextPlaceholder {
		t.Fatalf("huge user_input.messages text_content = %q, want %q", got, traeAgentV3TextPlaceholder)
	}
	if got, _ := hugeUI["query"].(string); got != traeAgentV3PlaceholderQuery() {
		t.Fatalf("huge user_input.query = %q, want placeholder query", got)
	}
	hugeUIRaw, _ := json.Marshal(hugeUI)
	if len(hugeUIRaw) > traeAgentV3UserInputSlimThreshold {
		t.Fatalf("huge user_input = %d bytes, want <= %d", len(hugeUIRaw), traeAgentV3UserInputSlimThreshold)
	}
	assertVarsFull("huge", hugeVars, hugeText)
	if bodyQuery, _ := hugeBody["query"].(string); !strings.Contains(bodyQuery, hugeText) {
		t.Fatalf("huge body query lost full prompt")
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
