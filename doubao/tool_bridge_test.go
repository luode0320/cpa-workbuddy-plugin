package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestParseToolSpecs 覆盖两种工具声明形态。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，工具清单解析回归。
func TestParseToolSpecs(t *testing.T) {
	chatForm := json.RawMessage(`[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`)
	specs := parseToolSpecs(chatForm)
	if len(specs) != 1 {
		t.Fatalf("chat 形态应解析出 1 个工具，实际 %d", len(specs))
	}
	if specs[0].Name != "get_weather" || specs[0].Description != "查天气" {
		t.Fatalf("chat 形态字段不正确：%+v", specs[0])
	}
	if !strings.Contains(string(specs[0].Parameters), "city") {
		t.Fatalf("参数 schema 丢失：%s", string(specs[0].Parameters))
	}

	flatForm := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object"}}]`)
	flat := parseToolSpecs(flatForm)
	if len(flat) != 1 || flat[0].Name != "read_file" {
		t.Fatalf("扁平形态解析失败：%+v", flat)
	}

	if got := parseToolSpecs(nil); got != nil {
		t.Fatalf("空清单应返回 nil，实际 %v", got)
	}
}

// TestToolPromptSection 确认提示词里带出工具名与调用格式。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，注入文本回归。
func TestToolPromptSection(t *testing.T) {
	specs := []toolCallSpec{{Name: "get_weather", Description: "查天气", Parameters: json.RawMessage(`{"type":"object"}`)}}
	section := toolPromptSection(specs)
	if !strings.Contains(section, "get_weather") {
		t.Fatalf("注入文本缺工具名：%s", section)
	}
	if !strings.Contains(section, toolCallFence) {
		t.Fatalf("注入文本缺围栏标记：%s", section)
	}
	if toolPromptSection(nil) != "" {
		t.Fatal("空清单不应注入任何文本")
	}
	// 第二轮必须有「已有结果就别再调」的约束，否则模型会一直重复调用同一工具，
	// 客户端永远收不到正文。这条规则是生产实测发现回合打转后补上的。
	if !strings.Contains(section, "禁止重复调用同一个工具") {
		t.Fatalf("注入文本缺重复调用约束：%s", section)
	}
}

// TestParseToolCalls 覆盖围栏块、多块与普通正文。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，调用解析回归。
func TestParseToolCalls(t *testing.T) {
	fence := "```"
	single := fence + "tool_call\n{\"name\":\"get_weather\",\"arguments\":{\"city\":\"杭州\"}}\n" + fence
	calls, rest := parseToolCalls(single)
	if len(calls) != 1 || calls[0].Name != "get_weather" {
		t.Fatalf("单块解析失败：%+v", calls)
	}
	if !strings.Contains(string(calls[0].Arguments), "杭州") {
		t.Fatalf("参数丢失：%s", string(calls[0].Arguments))
	}
	if rest != "" {
		t.Fatalf("纯调用块不应留下正文，实际 %q", rest)
	}

	double := single + "\n" + fence + "tool_call\n{\"name\":\"read_file\",\"arguments\":{\"path\":\"a.txt\"}}\n" + fence
	callsTwo, _ := parseToolCalls(double)
	if len(callsTwo) != 2 {
		t.Fatalf("多块应解析出 2 个调用，实际 %d", len(callsTwo))
	}

	// 普通回复里的 json 代码块不是调用，必须原样保留。
	plain := "这是说明：\n" + fence + "json\n{\"a\":1}\n" + fence + "\n完"
	callsPlain, restPlain := parseToolCalls(plain)
	if len(callsPlain) != 0 {
		t.Fatalf("普通 json 块被误判成调用：%+v", callsPlain)
	}
	if restPlain != plain {
		t.Fatalf("普通正文被改动：%q", restPlain)
	}

	// 无围栏但整段是一个调用对象时也要认。
	bare := `{"name":"get_weather","arguments":{"city":"北京"}}`
	bareCalls, _ := parseToolCalls(bare)
	if len(bareCalls) != 1 || bareCalls[0].Name != "get_weather" {
		t.Fatalf("裸调用对象解析失败：%+v", bareCalls)
	}
}

// TestToolStreamFilterPassthrough 确认普通正文首字不被扣住。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，直通回归。
func TestToolStreamFilterPassthrough(t *testing.T) {
	filter := newToolStreamFilter(true)
	out := filter.push("杭州是")
	if out != "杭州是" {
		t.Fatalf("普通正文应立即放行，实际 %q", out)
	}
	if next := filter.push("浙江省会。"); next != "浙江省会。" {
		t.Fatalf("后续增量应直通，实际 %q", next)
	}
	rest, calls := filter.finish()
	if rest != "" || len(calls) != 0 {
		t.Fatalf("直通模式收尾应无补发，实际 %q %+v", rest, calls)
	}
}

// TestToolStreamFilterToolBlock 确认工具块被扣住并解析出调用。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，工具块过滤回归。
func TestToolStreamFilterToolBlock(t *testing.T) {
	fence := "```"
	filter := newToolStreamFilter(true)
	if out := filter.push(fence + "tool_call\n"); out != "" {
		t.Fatalf("开启中的围栏不应下发，实际 %q", out)
	}
	if out := filter.push("{\"name\":\"get_weather\",\"arguments\":{\"city\":\"杭州\"}}\n"); out != "" {
		t.Fatalf("调用体不应下发，实际 %q", out)
	}
	if out := filter.push(fence); out != "" {
		t.Fatalf("闭合围栏不应下发，实际 %q", out)
	}
	rest, calls := filter.finish()
	if len(calls) != 1 || calls[0].Name != "get_weather" {
		t.Fatalf("工具块未解析出调用：%+v", calls)
	}
	if rest != "" {
		t.Fatalf("不应留下正文，实际 %q", rest)
	}
}

// TestToolStreamFilterDisabled 确认不带工具时过滤器完全不介入。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，关闭态回归。
func TestToolStreamFilterDisabled(t *testing.T) {
	filter := newToolStreamFilter(false)
	fence := "```"
	if out := filter.push(fence + "tool_call\n"); out != fence+"tool_call\n" {
		t.Fatalf("关闭态应原样放行，实际 %q", out)
	}
	rest, calls := filter.finish()
	if rest != "" || len(calls) != 0 {
		t.Fatalf("关闭态收尾应为空，实际 %q %+v", rest, calls)
	}
}

// TestApplyToolCallsToResponse 确认非流式响应被改写成 tool_calls 形态。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，非流式改写回归。
func TestApplyToolCallsToResponse(t *testing.T) {
	resp := buildChatCompletion("doubao/deepseek-v4-flash", "正文", "", "conv-1", "prompt")
	specs := []toolCallSpec{{Name: "get_weather"}}
	text := "```tool_call\n{\"name\":\"get_weather\",\"arguments\":{\"city\":\"杭州\"}}\n```"
	applyToolCallsToResponse(resp, specs, text, "想一想")

	choices, ok := resp["choices"].([]map[string]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices 结构被破坏：%v", resp["choices"])
	}
	if choices[0]["finish_reason"] != "tool_calls" {
		t.Fatalf("finish_reason 应为 tool_calls，实际 %v", choices[0]["finish_reason"])
	}
	message, ok := choices[0]["message"].(map[string]any)
	if !ok {
		t.Fatalf("message 结构不正确：%v", choices[0]["message"])
	}
	calls, ok := message["tool_calls"].([]map[string]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("tool_calls 缺失：%v", message["tool_calls"])
	}
	function, ok := calls[0]["function"].(map[string]any)
	if !ok || function["name"] != "get_weather" {
		t.Fatalf("function 结构不正确：%v", calls[0]["function"])
	}
	if message["reasoning_content"] != "想一想" {
		t.Fatalf("思考内容应保留，实际 %v", message["reasoning_content"])
	}
	if message["content"] != nil {
		t.Fatalf("纯调用时 content 应为 nil，实际 %v", message["content"])
	}

	// 未命中工具时响应必须原样。
	unchanged := buildChatCompletion("m", "普通回复", "", "conv-2", "prompt")
	applyToolCallsToResponse(unchanged, specs, "普通回复", "")
	kept, _ := unchanged["choices"].([]map[string]any)
	if kept[0]["finish_reason"] != "stop" {
		t.Fatalf("未命中时不应改写 finish_reason，实际 %v", kept[0]["finish_reason"])
	}
}

// TestStreamToolCallFrames 确认流式工具调用帧结构。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，流式帧回归。
func TestStreamToolCallFrames(t *testing.T) {
	payload := streamToolCallFrames("doubao/deepseek-v4-flash", []toolCall{
		{Name: "get_weather", Arguments: json.RawMessage(`{"city":"杭州"}`)},
	})
	if payload == nil {
		t.Fatal("工具调用帧不应为空")
	}
	var chunk map[string]any
	if errUnmarshal := json.Unmarshal(payload, &chunk); errUnmarshal != nil {
		t.Fatalf("帧不是合法 JSON：%v", errUnmarshal)
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices 结构不正确：%v", chunk["choices"])
	}
	choice, _ := choices[0].(map[string]any)
	delta, _ := choice["delta"].(map[string]any)
	calls, ok := delta["tool_calls"].([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("delta.tool_calls 缺失：%v", delta)
	}
	if choice["finish_reason"] != nil {
		t.Fatalf("增量帧 finish_reason 应为 null，实际 %v", choice["finish_reason"])
	}

	stop := streamToolStopFrame("doubao/deepseek-v4-flash", resumePoint{ConversationID: "conv-1"}, "prompt", "正文")
	var stopChunk map[string]any
	if errUnmarshal := json.Unmarshal(stop, &stopChunk); errUnmarshal != nil {
		t.Fatalf("终止帧不是合法 JSON：%v", errUnmarshal)
	}
	stopChoices, _ := stopChunk["choices"].([]any)
	stopChoice, _ := stopChoices[0].(map[string]any)
	if stopChoice["finish_reason"] != "tool_calls" {
		t.Fatalf("终止帧 finish_reason 应为 tool_calls，实际 %v", stopChoice["finish_reason"])
	}
	if stopChunk["usage"] == nil {
		t.Fatal("终止帧应带 usage")
	}
}

// TestToolSpecsForRequest 确认视频形态与 tool_choice=none 不注入工具。
// 最近修改时间：2026-12-14 21:55:00；改动原因：新增，启用条件回归。
func TestToolSpecsForRequest(t *testing.T) {
	chat := &chatRequest{Tools: json.RawMessage(`[{"type":"function","function":{"name":"t"}}]`)}
	if got := toolSpecsForRequest(chat, generationMode{Kind: "text"}); len(got) != 1 {
		t.Fatalf("文本形态应启用工具，实际 %+v", got)
	}
	if got := toolSpecsForRequest(chat, generationMode{Kind: "video"}); len(got) != 0 {
		t.Fatalf("视频形态不应启用工具，实际 %+v", got)
	}
	chat.ToolChoice = json.RawMessage(`"none"`)
	if got := toolSpecsForRequest(chat, generationMode{Kind: "text"}); len(got) != 0 {
		t.Fatalf("tool_choice=none 不应启用工具，实际 %+v", got)
	}
}

// TestToolStreamFilterFenceAfterText 覆盖「先写正文、再输出调用块」的真实分片。
//
// 上游实测的分片方式是 fence 与标记都会被切开，旧实现在这里会整块漏成正文，
// 客户端拿不到工具调用，会话直接断掉。这条用例锁的就是这个行为。
// 最近修改时间：2026-12-14 23:15:00；改动原因：新增，正文之后出现调用块的回归。
func TestToolStreamFilterFenceAfterText(t *testing.T) {
	fence := "```"
	filter := newToolStreamFilter(true)
	var got strings.Builder
	got.WriteString(filter.push("我先看一下文件。\n"))
	for _, delta := range []string{fence, "tool", "_call\n", `{"name":"read_file","arguments":{"path":"/tmp/a.txt"}}`, "\n", fence} {
		got.WriteString(filter.push(delta))
	}
	rest, calls := filter.finish()
	if len(calls) != 1 || calls[0].Name != "read_file" {
		t.Fatalf("正文之后的调用块未解析出来：%+v（已下发 %q）", calls, got.String())
	}
	if strings.Contains(got.String(), "tool_call") {
		t.Fatalf("调用块被当成正文下发：%q", got.String())
	}
	if !strings.Contains(got.String(), "我先看一下文件") {
		t.Fatalf("调用块之前的正文被吞掉：%q", got.String())
	}
	if rest != "" {
		t.Fatalf("不应留下正文，实际 %q", rest)
	}
}

// TestToolStreamFilterPlainCodeBlock 确认普通代码块不会被误判成调用。
// 最近修改时间：2026-12-14 23:15:00；改动原因：新增，误判防护回归。
func TestToolStreamFilterPlainCodeBlock(t *testing.T) {
	fence := "```"
	filter := newToolStreamFilter(true)
	var got strings.Builder
	for _, delta := range []string{"示例代码：\n", fence, "go\n", "x := 1\n", fence, "\n完"} {
		got.WriteString(filter.push(delta))
	}
	rest, calls := filter.finish()
	if len(calls) != 0 {
		t.Fatalf("普通代码块被误判成调用：%+v", calls)
	}
	want := "示例代码：\n" + fence + "go\nx := 1\n" + fence + "\n完"
	if all := got.String() + rest; all != want {
		t.Fatalf("普通代码块正文被改动：\n got=%q\nwant=%q", all, want)
	}
}

// TestToolStreamFilterFenceSplitPrefix 覆盖围栏前缀被切在两个增量之间。
// 最近修改时间：2026-12-14 23:15:00；改动原因：新增，前缀跨增量识别回归。
func TestToolStreamFilterFenceSplitPrefix(t *testing.T) {
	fence := "```"
	filter := newToolStreamFilter(true)
	if head := filter.push("正文`"); head != "正文" {
		t.Fatalf("应扣住围栏前缀，实际 %q", head)
	}
	if mid := filter.push("``tool_call\n{\"name\":\"read_file\",\"arguments\":{}}"); mid != "" {
		t.Fatalf("调用块被下发：%q", mid)
	}
	if tail := filter.push(fence); tail != "" {
		t.Fatalf("闭合围栏被下发：%q", tail)
	}
	_, calls := filter.finish()
	if len(calls) != 1 || calls[0].Name != "read_file" {
		t.Fatalf("跨增量围栏未识别：%+v", calls)
	}
}

// TestParseToolCallsFenceInsideArguments 确认参数里含三反引号时仍能解析出调用。
//
// 旧实现用正则惰性匹配花括号，参数里出现围栏就会在错的右花括号处收口，整块解不出
// 来、最后当正文漏给客户端；客户端看到一段调用文本却没有 tool_calls，回合直接结束。
// 最近修改时间：2026-12-15 23:20:00；改动原因：新增，围栏出现在参数内的解析回归。
func TestParseToolCallsFenceInsideArguments(t *testing.T) {
	fence := "```"
	body := `{"name": "run_code", "arguments": {"code": "示例：\n` + fence + `python\nprint(1)\n` + fence + `"}}`
	text := "先跑一下。\n" + fence + "tool_call\n" + body + "\n" + fence + "\n"
	calls, rest := parseToolCalls(text)
	if len(calls) != 1 {
		t.Fatalf("参数内含围栏时应解析出 1 个调用，实际 %d，残留正文 %q", len(calls), rest)
	}
	if calls[0].Name != "run_code" {
		t.Fatalf("工具名错误：%s", calls[0].Name)
	}
	var args map[string]any
	if errUnmarshal := json.Unmarshal(calls[0].Arguments, &args); errUnmarshal != nil {
		t.Fatalf("参数不是合法 JSON：%v", errUnmarshal)
	}
	if !strings.Contains(rest, "先跑一下。") {
		t.Fatalf("块外正文被吞：%q", rest)
	}
}

// TestParseToolCallsSkipsPlainFenceBeforeCall 确认普通代码块不会让后面的调用块一起失效。
// 最近修改时间：2026-12-15 23:20:00；改动原因：新增，多围栏扫描回归。
func TestParseToolCallsSkipsPlainFenceBeforeCall(t *testing.T) {
	fence := "```"
	text := "示例：\n" + fence + "go\nx := 1\n" + fence + "\n" + fence + "tool_call\n" +
		`{"name":"read_file","arguments":{"path":"/etc/hostname"}}` + "\n" + fence + "\n"
	calls, rest := parseToolCalls(text)
	if len(calls) != 1 {
		t.Fatalf("普通代码块之后应仍能解析出调用，实际 %d", len(calls))
	}
	if calls[0].Name != "read_file" {
		t.Fatalf("工具名错误：%s", calls[0].Name)
	}
	if !strings.Contains(rest, "示例：") {
		t.Fatalf("块外正文被吞：%q", rest)
	}
}

// TestParseToolCallsKeepsJSLiteralAsText 记录已知限制：参数写成 JS 对象字面量时不解析。
//
// 这种块不是合法 JSON，宁可原样保留也不猜参数——猜错参数会真的执行错动作。
// 最近修改时间：2026-12-15 23:20:00；改动原因：新增，限制说明型回归。
func TestParseToolCallsKeepsJSLiteralAsText(t *testing.T) {
	fence := "```"
	text := fence + "tool_call\n" + `{"name":"run_code","arguments":{todos:[{content:"x"}]}}` + "\n" + fence
	calls, rest := parseToolCalls(text)
	if len(calls) != 0 {
		t.Fatalf("非 JSON 参数不应被猜成调用，实际 %+v", calls)
	}
	if rest != text {
		t.Fatalf("非法块应原样保留，实际 %q", rest)
	}
}

// TestToolPromptSectionBansNativeTools 确认提示词补上了原生工具禁令与严格 JSON 要求。
// 最近修改时间：2026-12-15 23:20:00；改动原因：新增，针对模型自带沙箱能力抢答的规则回归。
func TestToolPromptSectionBansNativeTools(t *testing.T) {
	section := toolPromptSection([]toolCallSpec{{Name: "read_file", Description: "读文件"}})
	for _, want := range []string{"不得代替上面的工具", "禁止出现任何具体文件内容", "块内必须是严格 JSON"} {
		if !strings.Contains(section, want) {
			t.Fatalf("提示词缺少规则 %q", want)
		}
	}
}

// TestParseToolCallsMissingClosingFence 覆盖生产实测形态：模型漏写结尾围栏。
// 整块只有开围栏与完整 JSON，JSON 之后直接到文本末尾，也必须翻成工具调用。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，未闭合调用块容错回归。
func TestParseToolCallsMissingClosingFence(t *testing.T) {
	text := "```tool_call\n" + `{"name": "run_code", "arguments": {"code": "return 1;", "timeout_ms": 360000}}`
	calls, rest := parseToolCalls(text)
	if len(calls) != 1 || calls[0].Name != "run_code" {
		t.Fatalf("未闭合调用块应解析出 1 个调用，实际 %+v", calls)
	}
	if !strings.Contains(string(calls[0].Arguments), "timeout_ms") {
		t.Fatalf("参数丢失：%s", string(calls[0].Arguments))
	}
	if rest != "" {
		t.Fatalf("纯调用块不应留下正文，实际 %q", rest)
	}
}

// TestToolStreamFilterMissingClosingFence 确认流式分片遇到未闭合调用块同样收编成调用。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，流式路径未闭合块回归。
func TestToolStreamFilterMissingClosingFence(t *testing.T) {
	filter := newToolStreamFilter(true)
	if out := filter.push("```tool_call\n{\"name\":\"run_code\""); out != "" {
		t.Fatalf("调用块内容不应下发，实际 %q", out)
	}
	if out := filter.push(`,"arguments":{"code":"x"}}`); out != "" {
		t.Fatalf("调用块内容不应下发，实际 %q", out)
	}
	rest, calls := filter.finish()
	if len(calls) != 1 || calls[0].Name != "run_code" {
		t.Fatalf("未闭合调用块未解析出调用：%+v", calls)
	}
	if rest != "" {
		t.Fatalf("不应留下正文，实际 %q", rest)
	}
}

// TestParseToolCallsRepairsInvalidEscape 覆盖生产实测：JSON 字符串里的正则反斜杠被写成单反斜杠。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，非法转义容错回归。
func TestParseToolCallsRepairsInvalidEscape(t *testing.T) {
	text := "```tool_call\n" + `{"name": "run_code", "arguments": {"code": "grep -E \"active_version=1\.5\.5\""}}` + "\n```"
	calls, rest := parseToolCalls(text)
	if len(calls) != 1 || calls[0].Name != "run_code" {
		t.Fatalf("非法转义应被修复后解析出调用，实际 %+v", calls)
	}
	var args map[string]any
	if errUnmarshal := json.Unmarshal(calls[0].Arguments, &args); errUnmarshal != nil {
		t.Fatalf("修复后参数仍不是合法 JSON：%v", errUnmarshal)
	}
	if code, _ := args["code"].(string); !strings.Contains(code, `1\.5\.5`) {
		t.Fatalf("修复后参数内容丢失：%q", code)
	}
	if rest != "" {
		t.Fatalf("不应留下正文，实际 %q", rest)
	}
}

// TestParseToolCallsUnclosedNonCallFenceIgnored 确认未闭合的普通代码块不会被误判成调用。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，防止容错把普通代码块吞成调用。
func TestParseToolCallsUnclosedNonCallFenceIgnored(t *testing.T) {
	text := "```go\nx := 1\n"
	calls, rest := parseToolCalls(text)
	if len(calls) != 0 || rest != text {
		t.Fatalf("普通未闭合代码块应原样保留，实际 calls=%+v rest=%q", calls, rest)
	}
}

// TestParseToolCallsUnclosedBlockWithTrailingTextKept 确认 JSON 后还有正文时不猜调用。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，保守边界回归。
func TestParseToolCallsUnclosedBlockWithTrailingTextKept(t *testing.T) {
	text := "```tool_call\n" + `{"name": "run_code", "arguments": {"code": "x"}}` + "\n后面还有一段正文"
	calls, rest := parseToolCalls(text)
	if len(calls) != 0 || rest != text {
		t.Fatalf("JSON 后紧跟正文的未闭合块应原样保留，实际 calls=%+v rest=%q", calls, rest)
	}
}
