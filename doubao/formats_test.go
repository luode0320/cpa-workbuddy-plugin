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

// TestResumePointFromOriginalReadsTopLevel 校验顶层续接点解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，续接点顶层解析覆盖。
func TestResumePointFromOriginalReadsTopLevel(t *testing.T) {
	original := []byte(`{"model":"doubao/video","messages":[],"conversation_id":"conv-1","section_id":"sec-1","last_message_index":7}`)
	resume, err := resumePointFromOriginal(original)
	if err != nil {
		t.Fatalf("不应失败：%v", err)
	}
	if resume.ConversationID != "conv-1" || resume.SectionID != "sec-1" || resume.MessageIndex != 7 {
		t.Errorf("续接点解析错误：%+v", resume)
	}
}

// TestResumePointFromOriginalReadsMetadata 校验 metadata 内嵌续接点解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，metadata 续接点解析覆盖。
func TestResumePointFromOriginalReadsMetadata(t *testing.T) {
	original := []byte(`{"model":"doubao/video","messages":[],"metadata":{"conversation_id":"conv-2","section_id":"sec-2","last_message_index":9}}`)
	resume, err := resumePointFromOriginal(original)
	if err != nil {
		t.Fatalf("不应失败：%v", err)
	}
	if resume.ConversationID != "conv-2" || resume.SectionID != "sec-2" || resume.MessageIndex != 9 {
		t.Errorf("metadata 续接点解析错误：%+v", resume)
	}
}

// TestMergeResumePointFillsOnlyMissing 校验逐字段合并不覆盖主续接点已有值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 03:55:00；改动原因：新增，补来源逐字段合并覆盖。
func TestMergeResumePointFillsOnlyMissing(t *testing.T) {
	primary := resumePoint{ConversationID: "conv-a", SectionID: "sec-a", MessageIndex: 5}
	fallback := resumePoint{ConversationID: "conv-b", SectionID: "sec-b", MessageIndex: 9}
	merged := mergeResumePoint(primary, fallback)
	if merged != primary {
		t.Errorf("主续接点已有全部字段，合并后不应变化：%+v", merged)
	}
	partial := resumePoint{ConversationID: "conv-a", MessageIndex: 5}
	merged = mergeResumePoint(partial, fallback)
	if merged.SectionID != "sec-b" || merged.ConversationID != "conv-a" || merged.MessageIndex != 5 {
		t.Errorf("只补缺失的 section_id：%+v", merged)
	}
	partial = resumePoint{SectionID: "sec-b"}
	merged = mergeResumePoint(partial, resumePoint{ConversationID: "conv-b", MessageIndex: 9})
	if merged.ConversationID != "conv-b" || merged.MessageIndex != 9 || merged.SectionID != "sec-b" {
		t.Errorf("补 conversation_id 与 message_index：%+v", merged)
	}
}

// TestReattachResumePointWritesClientShape 校验续接点按客户端格式回填。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，续接点回填覆盖。
func TestReattachResumePointWritesClientShape(t *testing.T) {
	resume := resumePoint{ConversationID: "conv-1", SectionID: "sec-1", MessageIndex: 4}

	topLevel := reattachResumePoint(reattachParams{payload: []byte(`{"id":"chatcmpl-1"}`), resume: resume, format: sdktranslator.FormatOpenAI})
	if !strings.Contains(string(topLevel), `"conversation_id":"conv-1"`) {
		t.Errorf("OpenAI 响应续接点应写在顶层，实际 %s", string(topLevel))
	}

	claude := reattachResumePoint(reattachParams{payload: []byte(`{"id":"chatcmpl-1"}`), resume: resume, format: sdktranslator.FormatClaude})
	if !strings.Contains(string(claude), "metadata") || !strings.Contains(string(claude), "conv-1") {
		t.Errorf("Claude 响应续接点应写进 metadata，实际 %s", string(claude))
	}

	resp := reattachResumePoint(reattachParams{payload: []byte(`{"id":"chatcmpl-1"}`), resume: resume, format: sdktranslator.FormatOpenAIResponse})
	if !strings.Contains(string(resp), "metadata") {
		t.Errorf("Responses 响应续接点应写进 metadata，实际 %s", string(resp))
	}
}

// TestDecodeExecutorRequestRestoresResumePoint 校验跨格式请求的续接点回填。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:00:00；改动原因：新增，跨格式续接点恢复覆盖。
func TestDecodeExecutorRequestRestoresResumePoint(t *testing.T) {
	resetSessionSticky()
	t.Cleanup(resetSessionSticky)

	storage, _ := json.Marshal(StoredAuth{AuthID: doubaoAuthFilePrefix + "fmt", CookieHeader: validCookieHeader, Label: "格式测试"})
	raw, _ := json.Marshal(pluginapi.ExecutorRequest{AuthID: doubaoAuthFilePrefix + "fmt", StorageJSON: storage, Model: "doubao/video", Format: "claude", SourceFormat: "claude", OriginalRequest: []byte(`{"model":"doubao/video","messages":[{"role":"user","content":"生成视频"}],"metadata":{"conversation_id":"conv-9","section_id":"sec-9","last_message_index":5}}`), Payload: []byte(`{"model":"doubao/video","messages":[{"role":"user","content":"生成视频"}]}`)})

	_, _, chat, err := decodeExecutorRequest(raw)
	if err != nil {
		t.Fatalf("不应失败：%v", err)
	}
	resume := chat.resumePointOf()
	if resume.ConversationID != "conv-9" || resume.SectionID != "sec-9" || resume.MessageIndex != 5 {
		t.Errorf("续接点应从原始请求恢复，实际 %+v", resume)
	}
}

// TestStreamTranslatorCarriesResumePointToTerminalFrame 校验跨格式流的续接点不丢。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，跨格式流续接点回写覆盖。
func TestStreamTranslatorCarriesResumePointToTerminalFrame(t *testing.T) {
	stopChunk := []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"doubao/video","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"conversation_id":"conv-new","section_id":"sec-new","message_index":11}`)
	deltaChunk := []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"doubao/video","choices":[{"index":0,"delta":{"role":"assistant","content":"好的"},"finish_reason":null}]}`)

	claudeOriginal := []byte(`{"model":"doubao/video","stream":true,"messages":[{"role":"user","content":"你好"}]}`)
	cf := clientFormat{Format: sdktranslator.FormatClaude, Source: sdktranslator.FormatClaude, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translator := newStreamTranslator(translateParams{cf: cf, model: "doubao/video", original: claudeOriginal})
	translator.translate(deltaChunk)
	translator.translate(stopChunk)
	frames := translator.finish()
	joined := ""
	for _, f := range frames {
		joined += string(f)
	}
	if !strings.Contains(joined, "conv-new") || !strings.Contains(joined, "sec-new") {
		t.Errorf("Claude 终止帧应带本次续接点，实际 %q", joined)
	}

	respOriginal := []byte(`{"model":"doubao/video","stream":true,"metadata":{"conversation_id":"conv-old","section_id":"sec-old","last_message_index":3,"message_index":3},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}]}`)
	cfResp := clientFormat{Format: sdktranslator.FormatOpenAIResponse, Source: sdktranslator.FormatOpenAIResponse, NeedsRequestTranslate: true, NeedsResponseTranslate: true}
	translatorResp := newStreamTranslator(translateParams{cf: cfResp, model: "doubao/video", original: respOriginal})
	translatorResp.translate(deltaChunk)
	translatorResp.translate(stopChunk)
	respFrames := translatorResp.finish()
	joinedResp := ""
	for _, f := range respFrames {
		joinedResp += string(f)
	}
	if !strings.Contains(joinedResp, "conv-new") {
		t.Errorf("Responses 终止帧应带本次续接点，实际 %q", joinedResp)
	}
	// 校验终止帧覆盖请求里的旧续接点。
	if strings.Contains(joinedResp, "conv-old") {
		t.Errorf("Responses 终止帧应覆盖请求里的旧续接点，实际 %q", joinedResp)
	}
	if strings.Contains(joinedResp, `"message_index":3`) {
		t.Errorf("Responses 终止帧不应残留请求里的旧 message_index，实际 %q", joinedResp)
	}
}
