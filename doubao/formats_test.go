package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// TestFormatOfNormalizesNames 校验宿主格式名到翻译器格式的映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，格式名归一覆盖。
func TestFormatOfNormalizesNames(t *testing.T) {
	cases := []struct {
		name string
		want sdktranslator.Format
	}{
		{"", sdktranslator.FormatOpenAI},
		{"openai", sdktranslator.FormatOpenAI},
		{"claude", sdktranslator.FormatClaude},
		{"anthropic", sdktranslator.FormatClaude},
		{"anthropic-messages", sdktranslator.FormatClaude},
		{"openai-response", sdktranslator.FormatOpenAIResponse},
		{"responses", sdktranslator.FormatOpenAIResponse},
		{"response", sdktranslator.FormatOpenAIResponse},
		{"codex", sdktranslator.FormatOpenAIResponse},
		{"  CLAUDE  ", sdktranslator.FormatClaude},
	}
	for _, c := range cases {
		if got := formatOf(c.name); got != c.want {
			t.Errorf("formatOf(%q) = %q，期望 %q", c.name, got, c.want)
		}
	}
}

// TestResolveClientFormatPrefersSource 校验格式上下文的推导规则。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 03:20:00；改动原因：新增，格式上下文推导覆盖；按宿主语义拆分双向标志。
func TestResolveClientFormatPrefersSource(t *testing.T) {
	cases := []struct {
		name    string
		format  string
		source  string
		wantSrc sdktranslator.Format
		wantReq bool
		wantRes bool
	}{
		{"空格式默认 openai", "", "", sdktranslator.FormatOpenAI, false, false},
		{"openai 不翻译", "openai", "openai", sdktranslator.FormatOpenAI, false, false},
		{"claude 源需翻译", "claude", "claude", sdktranslator.FormatClaude, true, true},
		{"responses 源需翻译", "openai-response", "openai-response", sdktranslator.FormatOpenAIResponse, true, true},
		{"请求要译响应不译", "openai", "claude", sdktranslator.FormatClaude, true, false},
		{"请求不译响应要译", "claude", "openai", sdktranslator.FormatOpenAI, false, true},
	}
	for _, c := range cases {
		req := &pluginapi.ExecutorRequest{Format: c.format, SourceFormat: c.source}
		cf := resolveClientFormat(req)
		if cf.Source != c.wantSrc {
			t.Errorf("%s：Source = %q，期望 %q", c.name, cf.Source, c.wantSrc)
		}
		if cf.NeedsRequestTranslate != c.wantReq {
			t.Errorf("%s：NeedsRequestTranslate = %v，期望 %v", c.name, cf.NeedsRequestTranslate, c.wantReq)
		}
		if cf.NeedsResponseTranslate != c.wantRes {
			t.Errorf("%s：NeedsResponseTranslate = %v，期望 %v", c.name, cf.NeedsResponseTranslate, c.wantRes)
		}
	}
}

// TestTranslateRequestToOpenAIConverts 校验客户端请求被翻译成 OpenAI 形态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，请求侧翻译覆盖。
func TestTranslateRequestToOpenAIConverts(t *testing.T) {
	claudeReq := &pluginapi.ExecutorRequest{
		Model:           "doubao/video",
		Format:          "claude",
		SourceFormat:    "claude",
		Stream:          true,
		OriginalRequest: []byte(`{"model":"doubao/video","stream":true,"max_tokens":1024,"messages":[{"role":"user","content":"生成一段海浪短视频"}]}`),
	}
	out, err := translateRequestToOpenAI(claudeReq, resolveClientFormat(claudeReq))
	if err != nil {
		t.Fatalf("翻译不应失败：%v", err)
	}
	var parsed map[string]any
	if errUnmarshal := json.Unmarshal(out, &parsed); errUnmarshal != nil {
		t.Fatalf("翻译结果不是合法 JSON：%v", errUnmarshal)
	}
	messages, ok := parsed["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("翻译后应带 messages，实际 %s", string(out))
	}
}

// TestTranslateRequestToOpenAIKeepsOpenAI 校验 OpenAI 格式请求原样透传。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，OpenAI 路径不改写。
func TestTranslateRequestToOpenAIKeepsOpenAI(t *testing.T) {
	body := []byte(`{"model":"doubao/video","messages":[{"role":"user","content":"你好"}]}`)
	req := &pluginapi.ExecutorRequest{Model: "doubao/video", Format: "openai", SourceFormat: "openai", Payload: body}
	out, err := translateRequestToOpenAI(req, resolveClientFormat(req))
	if err != nil {
		t.Fatalf("不应失败：%v", err)
	}
	if string(out) != string(body) {
		t.Errorf("OpenAI 格式应原样透传，实际 %s", string(out))
	}
}

// TestTranslateResponseToClientConverts 校验 OpenAI 响应被翻译成客户端格式。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，响应侧翻译覆盖。
func TestTranslateResponseToClientConverts(t *testing.T) {
	openaiResp := []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"doubao/video","choices":[{"index":0,"message":{"role":"assistant","content":"好的"},"finish_reason":"stop"}]}`)

	cf := clientFormat{Format: sdktranslator.FormatClaude, Source: sdktranslator.FormatClaude, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	out := translateResponseToClient(translateParams{cf: cf, model: "doubao/video"}, openaiResp)
	if !strings.Contains(string(out), "type") {
		t.Errorf("Claude 响应应含 type=message，实际 %s", string(out))
	}

	cfResp := clientFormat{Format: sdktranslator.FormatOpenAIResponse, Source: sdktranslator.FormatOpenAIResponse, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	outResp := translateResponseToClient(translateParams{cf: cfResp, model: "doubao/video"}, openaiResp)
	if !strings.Contains(string(outResp), "object") {
		t.Errorf("Responses 响应应含 object=response，实际 %s", string(outResp))
	}
}

// TestStreamTranslatorProducesClientFrames 校验流帧被翻译成客户端格式。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，流帧翻译覆盖。
func TestStreamTranslatorProducesClientFrames(t *testing.T) {
	chunk := []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"doubao/video","choices":[{"index":0,"delta":{"role":"assistant","content":"好的"},"finish_reason":null}]}`)

	claudeOriginal := []byte(`{"model":"doubao/video","stream":true,"messages":[{"role":"user","content":"你好"}]}`)
	cf := clientFormat{Format: sdktranslator.FormatClaude, Source: sdktranslator.FormatClaude, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translator := newStreamTranslator(translateParams{cf: cf, model: "doubao/video", original: claudeOriginal})
	frames := translator.translate(chunk)
	if len(frames) == 0 {
		t.Fatal("跨格式流应产出至少一帧")
	}
	if !strings.Contains(string(frames[0]), "event: message_start") {
		t.Errorf("Claude 流首帧应为 message_start，实际 %q", string(frames[0]))
	}

	respOriginal := []byte(`{"model":"doubao/video","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}]}`)
	cfResp := clientFormat{Format: sdktranslator.FormatOpenAIResponse, Source: sdktranslator.FormatOpenAIResponse, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translatorResp := newStreamTranslator(translateParams{cf: cfResp, model: "doubao/video", original: respOriginal})
	respFrames := translatorResp.translate(chunk)
	if len(respFrames) == 0 {
		t.Fatal("Responses 流应产出至少一帧")
	}
	if !strings.Contains(string(respFrames[0]), "event: response.created") {
		t.Errorf("Responses 流首帧应为 response.created，实际 %q", string(respFrames[0]))
	}
}

// TestStreamTranslatorFinishEmitsTerminal 校验跨格式流有终止帧。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，流终止帧覆盖。
func TestStreamTranslatorFinishEmitsTerminal(t *testing.T) {
	claudeOriginal := []byte(`{"model":"doubao/video","stream":true,"messages":[{"role":"user","content":"你好"}]}`)
	cf := clientFormat{Format: sdktranslator.FormatClaude, Source: sdktranslator.FormatClaude, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translator := newStreamTranslator(translateParams{cf: cf, model: "doubao/video", original: claudeOriginal})
	translator.translate([]byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"doubao/video","choices":[{"index":0,"delta":{"role":"assistant","content":"好的"},"finish_reason":null}]}`))
	frames := translator.finish()
	if len(frames) == 0 {
		t.Fatal("跨格式流应有终止帧")
	}
	joined := ""
	for _, f := range frames {
		joined += string(f)
	}
	if !strings.Contains(joined, "message_stop") {
		t.Errorf("Claude 终止帧应含 message_stop，实际 %q", joined)
	}

	respOriginal := []byte(`{"model":"doubao/video","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}]}`)
	cfResp := clientFormat{Format: sdktranslator.FormatOpenAIResponse, Source: sdktranslator.FormatOpenAIResponse, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translatorResp := newStreamTranslator(translateParams{cf: cfResp, model: "doubao/video", original: respOriginal})
	translatorResp.translate([]byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"doubao/video","choices":[{"index":0,"delta":{"role":"assistant","content":"好的"},"finish_reason":null}]}`))
	respFrames := translatorResp.finish()
	joinedResp := ""
	for _, f := range respFrames {
		joinedResp += string(f)
	}
	if !strings.Contains(joinedResp, "response.completed") {
		t.Errorf("Responses 终止帧应含 response.completed，实际 %q", joinedResp)
	}
}

// TestStreamTranslatorSkipsOpenAI 校验 OpenAI 格式不做翻译。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，OpenAI 流路径不改写。
func TestStreamTranslatorSkipsOpenAI(t *testing.T) {
	cf := clientFormat{Format: sdktranslator.FormatOpenAI, Source: sdktranslator.FormatOpenAI}
	translator := newStreamTranslator(translateParams{cf: cf, model: "doubao/video"})
	if frames := translator.translate([]byte(`{"a":1}`)); frames != nil {
		t.Errorf("OpenAI 格式不应产出翻译帧，实际 %d 帧", len(frames))
	}
	if frames := translator.finish(); frames != nil {
		t.Errorf("OpenAI 格式不应产出终止帧，实际 %d 帧", len(frames))
	}
}
