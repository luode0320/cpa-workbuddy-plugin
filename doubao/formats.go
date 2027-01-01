package main

import (
	"context"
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
// 最近修改时间：2026-12-13 05:20:00；改动原因：修正输出格式方向。
func (t *streamTranslator) translate(payload []byte) [][]byte {
	if t == nil || !t.cf.NeedsResponseTranslate {
		return nil
	}
	// 1. 补齐 SSE 前缀后交给翻译器。
	frame := payload
	if !strings.HasPrefix(strings.TrimSpace(string(frame)), "data:") {
		frame = append([]byte("data: "), payload...)
	}
	return sdktranslator.TranslateStream(context.Background(), sdktranslator.FormatOpenAI, t.cf.Format, t.model, t.original, t.translated, frame, &t.param)
}

// finish 收口一条流，返回终止帧。
// [参数] 无。
// [返回] 终止帧列表。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，流收口。
func (t *streamTranslator) finish() [][]byte {
	if t == nil || !t.cf.NeedsResponseTranslate {
		return nil
	}
	return sdktranslator.TranslateStream(context.Background(), sdktranslator.FormatOpenAI, t.cf.Format, t.model, t.original, t.translated, []byte("data: [DONE]"), &t.param)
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
