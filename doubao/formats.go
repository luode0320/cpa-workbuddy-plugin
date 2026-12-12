package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"

	// 空白导入内置转换器注册表。
	_ "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator/builtin"
)

// 本文件实现客户端协议格式与插件内部 OpenAI 形态之间的双向转换。

// clientFormat 描述一次执行请求的格式上下文。
type clientFormat struct {
	// Format 是宿主要求插件输出的格式。
	Format sdktranslator.Format
	// Source 是客户端原始请求的格式。
	Source sdktranslator.Format
	// NeedsRequestTranslate 表示客户端请求需要译成 OpenAI 形态。
	NeedsRequestTranslate bool
	// NeedsResponseTranslate 表示 OpenAI 响应需要译回 Format。
	NeedsResponseTranslate bool
}

// translateParams 是一次格式翻译的请求侧输入。
type translateParams struct {
	// cf 是格式上下文。
	cf clientFormat
	// model 是模型名。
	model string
	// original 是客户端原始请求体。
	original []byte
	// translated 是 OpenAI 形态请求体。
	translated []byte
}

// reattachParams 是续接点回填的入参。
type reattachParams struct {
	// payload 是待回填的响应体。
	payload []byte
	// resume 是续接点。
	resume resumePoint
	// format 是客户端格式。
	format sdktranslator.Format
}

// formatOf 把宿主下发的格式名解析成翻译器格式。
// [参数] name: 宿主下发的格式名。
// [返回] 翻译器格式；无法识别的名字按原样返回。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，宿主格式名解析。
func formatOf(name string) sdktranslator.Format {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	switch trimmed {
	case "":
		return sdktranslator.FormatOpenAI
	case "claude", "anthropic", "anthropic-messages":
		return sdktranslator.FormatClaude
	case "openai-response", "responses", "response", "codex":
		return sdktranslator.FormatOpenAIResponse
	default:
		return sdktranslator.Format(trimmed)
	}
}

// resolveClientFormat 从宿主请求推导格式上下文。
// [参数] req: 宿主执行请求，可为 nil。
// [返回] 格式上下文。
// 最近修改时间：2026-12-13 05:20:00；改动原因：按宿主语义拆分请求与响应方向。
func resolveClientFormat(req *pluginapi.ExecutorRequest) clientFormat {
	if req == nil {
		return clientFormat{Format: sdktranslator.FormatOpenAI, Source: sdktranslator.FormatOpenAI}
	}
	source := formatOf(req.SourceFormat)
	output := formatOf(req.Format)
	return clientFormat{
		Format:                 output,
		Source:                 source,
		NeedsRequestTranslate:  source != sdktranslator.FormatOpenAI,
		NeedsResponseTranslate: output != sdktranslator.FormatOpenAI,
	}
}

// newTranslateParams 构造一次翻译的请求侧输入。
// [参数] req: 宿主执行请求；chat: 客户端请求。
// [返回] 翻译入参。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，翻译入参收敛。
func newTranslateParams(req *pluginapi.ExecutorRequest, chat *chatRequest) translateParams {
	return translateParams{
		cf:         resolveClientFormat(req),
		model:      chat.Model,
		original:   req.OriginalRequest,
		translated: chat.openaiBody,
	}
}

// translateRequestToOpenAI 把客户端请求翻译成 OpenAI 形态。
// [参数] req: 宿主执行请求；cf: 格式上下文。
// [返回] OpenAI 形态的请求体与错误。
// 最近修改时间：2026-12-13 05:20:00；改动原因：翻译失败不再静默降级。
func translateRequestToOpenAI(req *pluginapi.ExecutorRequest, cf clientFormat) ([]byte, error) {
	source := req.Payload
	if len(source) == 0 {
		source = req.OriginalRequest
	}
	if !cf.NeedsRequestTranslate {
		return source, nil
	}
	env := sdktranslator.TranslateRequestEnvelope(context.Background(), cf.Source, sdktranslator.FormatOpenAI, sdktranslator.RequestEnvelope{
		Format: cf.Source,
		Model:  req.Model,
		Stream: req.Stream,
		Body:   source,
	})
	if env.Err != nil {
		return nil, fmt.Errorf("把 %s 请求翻译成 OpenAI 失败：%w", cf.Source, env.Err)
	}
	if len(env.Body) == 0 {
		return source, nil
	}
	return env.Body, nil
}

// translateResponseToClient 把 OpenAI 形态响应翻译成宿主要求的输出格式。
// [参数] params: 翻译入参；payload: OpenAI 形态响应体。
// [返回] 目标格式的响应体；翻译器无产出时返回原载荷。
// 最近修改时间：2026-12-13 05:20:00；改动原因：入参收敛为结构体。
func translateResponseToClient(params translateParams, payload []byte) []byte {
	if !params.cf.NeedsResponseTranslate {
		return payload
	}
	var param any
	out := sdktranslator.TranslateNonStream(context.Background(), sdktranslator.FormatOpenAI, params.cf.Format, params.model, params.original, params.translated, payload, &param)
	if len(out) == 0 {
		return payload
	}
	return out
}

// streamTranslator 持有一次流式翻译的状态。
type streamTranslator struct {
	// cf 是格式上下文。
	cf clientFormat
	// model 是模型名。
	model string
	// original 是客户端原始请求体。
	original []byte
	// translated 是 OpenAI 形态请求体。
	translated []byte
	// param 是翻译器的跨帧状态。
	param any
	// resume 是本条流收到的最新续接点。
	resume resumePoint
}

// newStreamTranslator 创建一条流的翻译器。
// [参数] params: 请求侧输入与格式上下文。
// [返回] 翻译器。
// 最近修改时间：2026-12-13 05:20:00；改动原因：入参收敛为结构体。
func newStreamTranslator(params translateParams) *streamTranslator {
	original := params.original
	if len(original) == 0 {
		original = params.translated
	}
	return &streamTranslator{
		cf:         params.cf,
		model:      params.model,
		original:   original,
		translated: params.translated,
	}
}

// translate 翻译一个流帧。
// [参数] payload: 帧内容。
// [返回] 目标格式的帧列表；需要翻译但翻译器没产出时返回 nil。
// 最近修改时间：2026-12-13 05:20:00；改动原因：修正输出格式方向；翻译前捕获续接点。
func (t *streamTranslator) translate(payload []byte) [][]byte {
	if t == nil {
		return nil
	}
	// 1. 先从帧里取走本次续接点。
	t.captureResumePoint(payload)
	if !t.cf.NeedsResponseTranslate {
		return nil
	}
	// 2. 补齐 SSE 前缀后交给翻译器。
	frame := payload
	if !bytes.HasPrefix(bytes.TrimSpace(frame), []byte("data:")) {
		frame = append([]byte("data: "), payload...)
	}
	return sdktranslator.TranslateStream(context.Background(), sdktranslator.FormatOpenAI, t.cf.Format, t.model, t.original, t.translated, frame, &t.param)
}

// captureResumePoint 从 OpenAI 形态帧里取走本次回复的续接点。
// [参数] payload: OpenAI 形态帧。
// [返回] 无。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，跨格式流按帧捕获续接点。
func (t *streamTranslator) captureResumePoint(payload []byte) {
	if t == nil || len(payload) == 0 {
		return
	}
	resume, errResume := resumePointFromOriginal(payload)
	if errResume != nil || resume.isZero() {
		return
	}
	// 逐字段合并本次续接点。
	if resume.ConversationID != "" {
		t.resume.ConversationID = resume.ConversationID
	}
	if resume.SectionID != "" {
		t.resume.SectionID = resume.SectionID
	}
	if resume.MessageIndex > 0 {
		t.resume.MessageIndex = resume.MessageIndex
	}
}

// finish 收口一条流，返回终止帧。
// [参数] 无。
// [返回] 终止帧列表。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，流收口；终止帧补写本次续接点。
func (t *streamTranslator) finish() [][]byte {
	if t == nil || !t.cf.NeedsResponseTranslate {
		return nil
	}
	// 用 [DONE] 触发翻译器收口。
	frames := sdktranslator.TranslateStream(context.Background(), sdktranslator.FormatOpenAI, t.cf.Format, t.model, t.original, t.translated, []byte("data: [DONE]"), &t.param)
	if len(frames) == 0 {
		return nil
	}
	return t.reattachResumeToFrames(frames)
}

// reattachResumeToFrames 把本次续接点补写进跨格式流的终止帧。
// [参数] frames: 终止帧列表。
// [返回] 补写后的终止帧列表；没有有效续接点时原样返回。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，跨格式流终止帧补写本次续接点。
func (t *streamTranslator) reattachResumeToFrames(frames [][]byte) [][]byte {
	if t == nil || t.resume.isZero() {
		return frames
	}
	out := make([][]byte, 0, len(frames))
	for _, frame := range frames {
		out = append(out, t.reattachResumeToFrame(frame))
	}
	return out
}

// reattachResumeToFrame 把续接点补写进单个终止帧。
// [参数] frame: 单个 SSE 帧。
// [返回] 补写后的帧；解析失败时原样返回。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，单帧续接点补写。
func (t *streamTranslator) reattachResumeToFrame(frame []byte) []byte {
	parsed, ok := splitSSEFrame(frame)
	if !ok {
		return frame
	}
	var doc map[string]any
	if errUnmarshal := json.Unmarshal(parsed.data, &doc); errUnmarshal != nil {
		return frame
	}
	// 1. 按客户端格式定位承载续接点的终止事件。
	var container map[string]any
	switch t.cf.Format {
	case sdktranslator.FormatClaude:
		if parsed.event != "message_stop" {
			return frame
		}
		container = doc
	case sdktranslator.FormatOpenAIResponse:
		if parsed.event != "response.completed" {
			return frame
		}
		response, ok := doc["response"].(map[string]any)
		if !ok {
			return frame
		}
		container = response
	default:
		return frame
	}
	// 2. 把续接点写进该事件的 metadata。
	meta, _ := container["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	writeResumeFields(meta, t.resume)
	container["metadata"] = meta
	out, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		return frame
	}
	return buildSSEFrame(parsed.event, out)
}

// writeResumeFields 把续接点写进 metadata 字段集合。
// [参数] meta: metadata 字段集合；resume: 续接点。
// [返回] 无。
// 最近修改时间：2026-12-13 05:20:00；改动原因：先清旧值再写新值，两个序号键名都清。
func writeResumeFields(meta map[string]any, resume resumePoint) {
	if meta == nil {
		return
	}
	delete(meta, "conversation_id")
	delete(meta, "section_id")
	delete(meta, "last_message_index")
	delete(meta, "message_index")
	if resume.ConversationID != "" {
		meta["conversation_id"] = resume.ConversationID
	}
	if resume.SectionID != "" {
		meta["section_id"] = resume.SectionID
	}
	if resume.MessageIndex > 0 {
		meta["last_message_index"] = resume.MessageIndex
	}
}

// sseFrame 是一个拆解后的 SSE 帧。
type sseFrame struct {
	// event 是事件名。
	event string
	// data 是 data 负载。
	data []byte
}

// splitSSEFrame 拆开一个 SSE 帧的事件名与 data 负载。
// [参数] frame: SSE 帧。
// [返回] 拆解结果与是否成功。
// 最近修改时间：2026-12-13 05:20:00；改动原因：返回值收敛为结构体。
func splitSSEFrame(frame []byte) (sseFrame, bool) {
	if len(frame) == 0 {
		return sseFrame{}, false
	}
	var parsed sseFrame
	var dataLines [][]byte
	for _, line := range bytes.Split(frame, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		switch {
		case bytes.HasPrefix(trimmed, []byte("event:")):
			parsed.event = strings.TrimSpace(string(bytes.TrimPrefix(trimmed, []byte("event:"))))
		case bytes.HasPrefix(trimmed, []byte("data:")):
			dataLines = append(dataLines, bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:"))))
		}
	}
	if len(dataLines) == 0 {
		return sseFrame{}, false
	}
	parsed.data = bytes.Join(dataLines, []byte("\n"))
	return parsed, true
}

// buildSSEFrame 用事件名与 data 负载拼回一个 SSE 帧。
// [参数] event: 事件名；data: data 负载。
// [返回] SSE 帧。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，SSE 帧拼装。
func buildSSEFrame(event string, data []byte) []byte {
	var buf bytes.Buffer
	if event != "" {
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteString("\n")
	}
	buf.WriteString("data: ")
	buf.Write(data)
	buf.WriteString("\n\n")
	return buf.Bytes()
}

// reattachResumePoint 把续接点回填到翻译后的响应。
// [参数] params: 回填入参。
// [返回] 回填后的响应体；解析失败时返回原体。
// 最近修改时间：2026-12-13 05:20:00；改动原因：入参收敛为结构体。
func reattachResumePoint(params reattachParams) []byte {
	if len(params.payload) == 0 || params.resume.isZero() {
		return params.payload
	}
	var doc map[string]any
	if errUnmarshal := json.Unmarshal(params.payload, &doc); errUnmarshal != nil {
		return params.payload
	}
	if params.format == sdktranslator.FormatClaude || params.format == sdktranslator.FormatOpenAIResponse {
		meta, ok := doc["metadata"].(map[string]any)
		if !ok {
			meta = map[string]any{}
		}
		writeResumeFields(meta, params.resume)
		doc["metadata"] = meta
	} else {
		attachResumePoint(doc, params.resume)
	}
	out, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		return params.payload
	}
	return out
}

// emit 推送一个 OpenAI 帧，按客户端格式翻译后发往宿主。
// [参数] streamID: 宿主流标识；payload: OpenAI 形态帧。
// [返回] 无。
// 最近修改时间：2026-12-13 05:20:00；改动原因：改为翻译器方法，参数收敛。
func (t *streamTranslator) emit(streamID string, payload []byte) {
	if len(payload) == 0 {
		return
	}
	if t == nil || !t.cf.NeedsResponseTranslate {
		_ = streamEmit(streamID, payload)
		return
	}
	for _, frame := range t.translate(payload) {
		_ = streamEmit(streamID, frame)
	}
}

// translateChunks 把整条帧列表翻译成客户端格式。
// [参数] chunks: OpenAI 形态帧列表。
// [返回] 客户端格式的帧列表。
// 最近修改时间：2026-12-13 05:20:00；改动原因：改为翻译器方法，参数收敛。
func (t *streamTranslator) translateChunks(chunks []pluginapi.ExecutorStreamChunk) []pluginapi.ExecutorStreamChunk {
	if t == nil || !t.cf.NeedsResponseTranslate {
		return chunks
	}
	out := make([]pluginapi.ExecutorStreamChunk, 0, len(chunks))
	for _, chunk := range chunks {
		if chunk.Err != nil || len(chunk.Payload) == 0 {
			out = append(out, chunk)
			continue
		}
		for _, frame := range t.translate(chunk.Payload) {
			out = append(out, pluginapi.ExecutorStreamChunk{Payload: frame})
		}
	}
	return out
}

// resumePointFromOriginal 从客户端原始请求体解析续接点。
// [参数] original: 客户端原始请求体。
// [返回] 续接点与错误。
// 最近修改时间：2026-12-13 05:20:00；改动原因：顶层与 metadata 逐字段合并，兼容两个序号键名。
func resumePointFromOriginal(original []byte) (resumePoint, error) {
	if len(original) == 0 {
		return resumePoint{}, nil
	}
	var probe struct {
		ConversationID   string          `json:"conversation_id"`
		SectionID        string          `json:"section_id"`
		LastMessageIndex int64           `json:"last_message_index"`
		MessageIndex     int64           `json:"message_index"`
		Metadata         json.RawMessage `json:"metadata"`
	}
	if errUnmarshal := json.Unmarshal(original, &probe); errUnmarshal != nil {
		return resumePoint{}, fmt.Errorf("解析原始请求失败：%w", errUnmarshal)
	}
	resume := resumePoint{
		ConversationID: strings.TrimSpace(probe.ConversationID),
		SectionID:      strings.TrimSpace(probe.SectionID),
		MessageIndex:   probe.LastMessageIndex,
	}
	if resume.MessageIndex == 0 {
		resume.MessageIndex = probe.MessageIndex
	}
	// 顶层缺的字段从 metadata 补齐。
	fallback := resumePointFromMetadata(probe.Metadata)
	if resume.ConversationID == "" {
		resume.ConversationID = fallback.ConversationID
	}
	if resume.SectionID == "" {
		resume.SectionID = fallback.SectionID
	}
	if resume.MessageIndex == 0 {
		resume.MessageIndex = fallback.MessageIndex
	}
	return resume, nil
}

// mergeResumePoint 把补来源的续接点逐字段并入主续接点。
// [参数] primary: 主续接点；fallback: 补来源。
// [返回] 合并后的续接点；主续接点已有的字段不被覆盖。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，续接点逐字段合并。
func mergeResumePoint(primary, fallback resumePoint) resumePoint {
	merged := primary
	if merged.ConversationID == "" {
		merged.ConversationID = fallback.ConversationID
	}
	if merged.SectionID == "" {
		merged.SectionID = fallback.SectionID
	}
	if merged.MessageIndex == 0 {
		merged.MessageIndex = fallback.MessageIndex
	}
	return merged
}

// resumePointFromMetadata 从 metadata 内嵌字段解析续接点。
// [参数] raw: metadata 的原始 JSON。
// [返回] 续接点；无有效字段时返回零值。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，metadata 续接点解析。
func resumePointFromMetadata(raw json.RawMessage) resumePoint {
	if len(raw) == 0 {
		return resumePoint{}
	}
	var meta map[string]any
	if errUnmarshal := json.Unmarshal(raw, &meta); errUnmarshal != nil {
		return resumePoint{}
	}
	resume := resumePoint{
		ConversationID: strings.TrimSpace(stringField(meta, "conversation_id")),
		SectionID:      strings.TrimSpace(stringField(meta, "section_id")),
		MessageIndex:   intField(meta, "last_message_index"),
	}
	if resume.MessageIndex == 0 {
		resume.MessageIndex = intField(meta, "message_index")
	}
	return resume
}

// stringField 从任意值里取字符串字段。
// [参数] meta: metadata 映射；key: 字段名。
// [返回] 字符串值；不存在或不是标量时返回空串。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，metadata 标量取值。
func stringField(meta map[string]any, key string) string {
	value, ok := meta[key]
	if !ok {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return fmt.Sprintf("%d", int64(typed))
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

// intField 从任意值里取整数字段。
// [参数] meta: metadata 映射；key: 字段名。
// [返回] 整数值；不存在或不是数值时返回 0。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，metadata 数值取值。
func intField(meta map[string]any, key string) int64 {
	value, ok := meta[key]
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int64:
		return typed
	case json.Number:
		parsed, errParse := typed.Int64()
		if errParse != nil {
			return 0
		}
		return parsed
	case string:
		var parsed int64
		if _, errScan := fmt.Sscanf(strings.TrimSpace(typed), "%d", &parsed); errScan != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}
