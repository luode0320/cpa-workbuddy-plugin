package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// TestToolFramesTranslateToResponses 验证工具调用帧经翻译器后变成 Responses 事件。
//
// 这条是桥接能否在 Codex 系客户端生效的关键：插件只产出标准 OpenAI 帧，
// function_call 事件由 SDK 翻译器生成，所以必须确认事件名与结构真的出来。
// 最近修改时间：2026-12-14 22:10:00；改动原因：新增，跨格式工具调用回归。
func TestToolFramesTranslateToResponses(t *testing.T) {
	requestBody := json.RawMessage(`{"model":"doubao/deepseek-v4-flash","input":"查天气","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}],"stream":true}`)
	translator := newStreamTranslator(translateParams{
		cf: clientFormat{
			Format:                 sdktranslator.FormatOpenAIResponse,
			Source:                 sdktranslator.FormatOpenAI,
			NeedsResponseTranslate: true,
		},
		model:      "doubao/deepseek-v4-flash",
		original:   requestBody,
		translated: requestBody,
	})

	frames := translator.translate(streamToolCallFrames("doubao/deepseek-v4-flash", []toolCall{
		{Name: "get_weather", Arguments: json.RawMessage(`{"city":"杭州"}`)},
	}))
	frames = append(frames, translator.translate(streamToolStopFrame("doubao/deepseek-v4-flash", resumePoint{ConversationID: "conv-1"}, "prompt", "正文"))...)
	frames = append(frames, translator.finish()...)

	if len(frames) == 0 {
		t.Fatal("翻译器没有产出任何 Responses 事件")
	}
	joined := string(joinFrames(frames))
	for _, want := range []string{
		"response.output_item.added",
		"function_call",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.completed",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("翻译结果缺少 %s，实际输出：\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "tool_call\"") && !strings.Contains(joined, "function_call") {
		t.Fatalf("输出仍是 OpenAI 形态，未翻译：\n%s", joined)
	}
}

// TestToolStreamChainToResponses 走完整链路：真实分片 → 过滤器 → 帧 → 翻译器。
//
// 前面的用例各自只验一段，这条把 collectStreamResponse 的组装顺序也覆盖进来：
// 只有顺序正确（正文字幕先出、function_call 后出、completed 恰好一次），
// Codex 系客户端才会把这一轮当成「要执行工具」而不是「回答完了」。
// 最近修改时间：2026-12-14 23:30:00；改动原因：新增，端到端链路回归。
func TestToolStreamChainToResponses(t *testing.T) {
	const model = "doubao/deepseek-v4-flash"
	requestBody := json.RawMessage(`{"model":"doubao/deepseek-v4-flash","input":"读取 /tmp/a.txt","tools":[{"type":"function","name":"read_file","parameters":{"type":"object"}}],"stream":true}`)
	translator := newStreamTranslator(translateParams{
		cf: clientFormat{
			Format:                 sdktranslator.FormatOpenAIResponse,
			Source:                 sdktranslator.FormatOpenAI,
			NeedsResponseTranslate: true,
		},
		model:      model,
		original:   requestBody,
		translated: requestBody,
	})

	// 1. 按上游实测的分片方式喂增量。
	filter := newToolStreamFilter(true)
	var chunks []pluginapi.ExecutorStreamChunk
	first := true
	appendDelta := func(delta string) {
		text := filter.push(delta)
		if text == "" {
			return
		}
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamDelta(model, text, first)})
		first = false
	}
	appendDelta("我先看一下文件。\n")
	for _, delta := range []string{"```", "tool", "_call\n", `{"name":"read_file","arguments":{"path":"/tmp/a.txt"}}`, "\n", "```"} {
		appendDelta(delta)
	}

	// 2. 收尾按命中工具调用组装，与 collectStreamResponse 一致。
	restText, calls := filter.finish()
	if len(calls) != 1 || calls[0].Name != "read_file" {
		t.Fatalf("链路中未解析出调用：%+v", calls)
	}
	if restText != "" {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamDelta(model, restText, first)})
	}
	chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamToolCallFrames(model, calls)})
	chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamToolStopFrame(model, resumePoint{ConversationID: "conv-1"}, "prompt", "全量正文")})

	// 3. 翻译成 Responses 事件。
	translated := translator.translateChunks(chunks)
	for _, frame := range translator.finish() {
		translated = append(translated, pluginapi.ExecutorStreamChunk{Payload: frame})
	}
	var joined strings.Builder
	for _, chunk := range translated {
		joined.Write(chunk.Payload)
	}
	events := joined.String()

	// 每帧既有 event 行也有 type 字段，只数 event 行。
	if got := strings.Count(events, "event: response.completed"); got != 1 {
		t.Fatalf("response.completed 应恰好 1 次，实际 %d 次：\n%s", got, events)
	}
	// SSE 帧里的 data 是二次编码的字符串，先去掉转义再断言字段。
	readable := strings.ReplaceAll(events, "\\\"", "\"")
	for _, want := range []string{
		"response.output_text.delta",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"\"type\":\"function_call\"",
		"\"name\":\"read_file\"",
		"\"call_id\":\"call_",
	} {
		if !strings.Contains(readable, want) {
			t.Fatalf("事件流缺少 %s：\n%s", want, readable)
		}
	}
	// 正文必须先于调用出现，调用块本身一个字都不能漏出去。
	textAt := strings.Index(readable, "我先看一下文件")
	callAt := strings.Index(readable, "function_call_arguments")
	if textAt < 0 || callAt < 0 || textAt > callAt {
		t.Fatalf("正文与调用的先后顺序不对（text=%d call=%d）：\n%s", textAt, callAt, readable)
	}
	if strings.Contains(readable, "tool_call") {
		t.Fatalf("调用块被当成正文下发：\n%s", readable)
	}
}

// TestToolCallsNonStreamTranslateToResponses 确认非流式工具调用也能翻成 Responses 形态。
//
// 少数客户端（含 stream:false 的直连调用）走的是非流式路径，这条补上那半边：
// 只要改写后的 chat 响应里带 tool_calls，翻译器就必须产出一个 function_call 项。
// 最近修改时间：2026-12-14 23:40:00；改动原因：新增，非流式工具调用跨格式回归。
func TestToolCallsNonStreamTranslateToResponses(t *testing.T) {
	const model = "doubao/deepseek-v4-flash"
	resp := buildChatCompletion(model, "", "", "conv-1", "prompt")
	applyToolCallsToResponse(resp, []toolCallSpec{{Name: "read_file"}},
		"```tool_call\n{\"name\":\"read_file\",\"arguments\":{\"path\":\"/tmp/a.txt\"}}\n```", "")
	payload, errMarshal := json.Marshal(resp)
	if errMarshal != nil {
		t.Fatalf("序列化改写后的响应失败：%v", errMarshal)
	}

	cf := clientFormat{
		Format:                 sdktranslator.FormatOpenAIResponse,
		Source:                 sdktranslator.FormatOpenAI,
		NeedsRequestTranslate:  true,
		NeedsResponseTranslate: true,
	}
	out := string(translateResponseToClient(translateParams{cf: cf, model: model}, payload))
	readable := strings.ReplaceAll(out, "\\\"", "\"")
	if !strings.Contains(readable, "\"type\":\"function_call\"") {
		t.Fatalf("非流式响应未翻成 function_call：\n%s", readable)
	}
	if !strings.Contains(readable, "\"name\":\"read_file\"") {
		t.Fatalf("非流式响应丢了工具名：\n%s", readable)
	}
}

// joinFrames 把帧列表拼成一段文本供断言。
// [参数] frames: 帧列表。
// [返回] 拼接结果。
// 最近修改时间：2026-12-14 22:10:00；改动原因：新增，测试断言辅助。
func joinFrames(frames [][]byte) []byte {
	var builder strings.Builder
	for _, frame := range frames {
		builder.Write(frame)
	}
	return []byte(builder.String())
}
