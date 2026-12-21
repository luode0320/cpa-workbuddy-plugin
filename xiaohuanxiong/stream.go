// stream.go 提供上游 SSE 流式解析、错误帧识别、用量帧透传与宿主流式回调封装。
// 扫描采用流式读取，不做事前全量预缓冲，遇终止标记立即返回。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

const (
	// sseContentType 是流式响应声明的 Content-Type 取值。
	sseContentType = "text/event-stream"
	// headerCacheControl 是流式响应禁用缓存的响应头名。
	headerCacheControl = "Cache-Control"
	// headerXAccelBuffering 是关闭反向代理缓冲的响应头名。
	headerXAccelBuffering = "X-Accel-Buffering"
	// headerValueNoCache 是禁用缓存的响应头取值。
	headerValueNoCache = "no-cache"
	// headerValueNoBuffering 是关闭反向代理缓冲的响应头取值。
	headerValueNoBuffering = "no"
	// sseDataPrefix 是 SSE 数据行前缀。
	sseDataPrefix = "data:"
	// sseEventPrefix 是 SSE 事件名行前缀。
	sseEventPrefix = "event:"
	// sseDoneEvent 是流正常结束的事件名。
	sseDoneEvent = "done"
	// sseErrorEvent 是流内错误事件的事件名。
	sseErrorEvent = "error"
	// sseDoneMarker 是流正常结束的数据载荷标记。
	sseDoneMarker = "[DONE]"
	// metadataRequestPath 是宿主注入请求路径的元数据键。
	metadataRequestPath = "request_path"
	// streamErrorMaxRunes 是流式错误文案的最大字符数。
	streamErrorMaxRunes = 200
	// streamChatCompletionsPath 是原生 OpenAI 对话补全入口路径。
	streamChatCompletionsPath = "/v1/chat/completions"
	// streamCompletionsPath 是原生 OpenAI 补全入口路径。
	streamCompletionsPath = "/v1/completions"
	// streamFrameDataPrefix 是跨格式流式载荷需要补写的 SSE 数据前缀。
	streamFrameDataPrefix = "data: "
)

// bearerTokenPattern 匹配错误文案中的 Bearer 令牌片段，用于脱敏后再回传宿主。
var bearerTokenPattern = regexp.MustCompile("(?i)bearer\\s+[A-Za-z0-9._~+/=-]+")

// streamHeaders 返回流式响应的基础响应头，声明 SSE 类型并禁用缓存与代理缓冲。
// [参数] 无。
// [返回] http.Header：流式响应头副本。
// 最近修改时间：2026-12-21；改动原因：TASK-04 建立流式响应头声明。
func streamHeaders() http.Header {
	headers := http.Header{}
	headers.Set(headerContentType, sseContentType)
	headers.Set(headerCacheControl, headerValueNoCache)
	headers.Set(headerXAccelBuffering, headerValueNoBuffering)
	return headers
}

// streamEmit 通过宿主 host.stream.emit 发送一个流式载荷分片。
// [参数] streamID：宿主流标识；payload：已按客户端格式处理好的分片字节。
// [返回] error：宿主调用失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 封装宿主流式分片回调。
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return fmt.Errorf("no stream id")
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	if err != nil {
		return err
	}
	_, err = hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

// streamEmitError 通过宿主 host.stream.emit 的 error 字段发送终态错误，宿主据此判定执行失败。
// [参数] streamID：宿主流标识；message：错误文案，发送前统一脱敏与截断。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 封装流式终态错误回调。
func streamEmitError(streamID, message string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "error": redactErrorMessage(message)})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamEmit, body)
}

// streamClose 通过宿主 host.stream.close 结束本次流式回调。
// [参数] streamID：宿主流标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 封装流式关闭回调。
func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}

// redactErrorMessage 脱敏错误文案中的 Bearer 令牌片段并按字符数截断。
// [参数] message：原始错误文案。
// [返回] string：脱敏截断后的文案。
// 最近修改时间：2026-12-21；改动原因：TASK-04 避免错误回传泄露令牌。
func redactErrorMessage(message string) string {
	redacted := bearerTokenPattern.ReplaceAllString(strings.TrimSpace(message), "Bearer [REDACTED]")
	return truncateAuthText(redacted, streamErrorMaxRunes)
}

// isEmptyJSONValue 判断 JSON 值是否为空（nil、空白字符串、空对象或空数组）。
// [参数] v：JSON 反序列化得到的任意值。
// [返回] bool：是否为空值。
// 最近修改时间：2026-12-21；改动原因：TASK-04 识别流内空 error 字段。
func isEmptyJSONValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(val) == ""
	case map[string]any:
		return len(val) == 0
	case []any:
		return len(val) == 0
	default:
		return false
	}
}

// jsonIntValue 把 JSON 数值字段归一为整数。
// [参数] v：JSON 反序列化得到的任意值。
// [返回] int：整数值；bool：是否为整数语义的数值。
// 最近修改时间：2026-12-21；改动原因：TASK-04 解析流内错误业务码。
func jsonIntValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// jsonStringValue 把 JSON 文本字段归一为去空白字符串。
// [参数] v：JSON 反序列化得到的任意值。
// [返回] string：文本取值，非字符串时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 读取错误字段文本。
func jsonStringValue(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	default:
		return ""
	}
}

// codeFieldText 把业务码字段归一为可读文本，支持数值与字符串两种形态。
// [参数] v：业务码字段值。
// [返回] string：业务码文本，无法识别时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一错误帧业务码展示。
func codeFieldText(v any) string {
	if text := jsonStringValue(v); text != "" {
		return text
	}
	if code, ok := jsonIntValue(v); ok {
		return fmt.Sprintf("%d", code)
	}
	return ""
}

// errorFieldText 从 error 字段提取错误描述，兼容字符串与对象两种形态。
// [参数] v：error 字段值。
// [返回] string：抽取出的错误文案，无法抽取时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一错误帧文案抽取。
func errorFieldText(v any) string {
	if text := jsonStringValue(v); text != "" {
		return text
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	code := codeFieldText(obj["code"])
	message := firstNonEmptyString(jsonStringValue(obj["message"]), jsonStringValue(obj["msg"]), jsonStringValue(obj["error"]))
	if code != "" && message != "" {
		return "code=" + code + " " + message
	}
	if message != "" {
		return message
	}
	if code != "" {
		return "code=" + code
	}
	return ""
}

// spotErrorEvent 判断事件名或数据帧是否属于 HTTP 200 承载的业务错误。
// [参数] eventName：SSE 事件名；data：数据帧载荷字节。
// [返回] bool：判定为错误帧时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-04 识别 HTTP 200 下的错误事件。
func spotErrorEvent(eventName string, data []byte) bool {
	if strings.EqualFold(strings.TrimSpace(eventName), sseErrorEvent) {
		return true
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return false
	}
	if value, exists := obj["error"]; exists && !isEmptyJSONValue(value) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(jsonStringValue(obj["type"])), sseErrorEvent) {
		return true
	}
	if _, hasChoices := obj["choices"]; hasChoices {
		return false
	}
	if code, ok := jsonIntValue(obj["code"]); ok && code != 0 && code != http.StatusOK {
		return true
	}
	return false
}

// sseErrorFrame 从错误数据帧中抽取可读错误描述，无法解析时回退原文。
// [参数] data：数据帧载荷字节。
// [返回] string：错误描述文本。
// 最近修改时间：2026-12-21；改动原因：TASK-04 生成可诊断的流内错误信息。
func sseErrorFrame(data []byte) string {
	trimmed := strings.TrimSpace(string(data))
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return trimmed
	}
	if message := errorFieldText(obj["error"]); message != "" {
		return message
	}
	code := codeFieldText(obj["code"])
	if code == "" {
		code = codeFieldText(obj["error_code"])
	}
	message := firstNonEmptyString(jsonStringValue(obj["message"]), jsonStringValue(obj["msg"]), jsonStringValue(obj["error_msg"]))
	switch {
	case code != "" && message != "":
		return "code=" + code + " " + message
	case message != "":
		return message
	case code != "":
		return "code=" + code
	default:
		return trimmed
	}
}

// copyUpstreamSSE 逐行扫描上游 SSE 流，遇终止标记立即返回 errStreamDone；
// 识别 HTTP 200 下的错误事件并返回错误，其余数据帧写入 w 并回调 onChunk。
// [参数] ctx：请求上下文；w：原始报文写出目标，可为 nil；body：上游响应体；onChunk：数据载荷回调，可为 nil。
// [返回] error：命中终止标记返回 errStreamDone；上下文取消返回 ctx.Err()；错误帧或读取失败返回对应错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现 [DONE] 即断的流式转发。
func copyUpstreamSSE(ctx context.Context, w io.Writer, body io.Reader, onChunk func(payload []byte) error) error {
	if body == nil {
		return nil
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), sseMaxLineBytes)
	eventName := ""
	for scanner.Scan() {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimRight(scanner.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ":") {
			continue
		}
		if strings.HasPrefix(line, sseEventPrefix) {
			value := strings.TrimSpace(line[len(sseEventPrefix):])
			if strings.EqualFold(value, sseDoneEvent) {
				return errStreamDone
			}
			eventName = value
			continue
		}
		if !strings.HasPrefix(line, sseDataPrefix) {
			continue
		}
		payload := strings.TrimSpace(line[len(sseDataPrefix):])
		if payload == "" {
			continue
		}
		if payload == sseDoneMarker {
			// 终止标记必须立即返回，禁止继续扫描等待空闲长连接。
			return errStreamDone
		}
		if strings.EqualFold(strings.TrimSpace(eventName), sseErrorEvent) || spotErrorEvent(eventName, []byte(payload)) {
			return fmt.Errorf("upstream stream error: %s", redactErrorMessage(sseErrorFrame([]byte(payload))))
		}
		eventName = ""
		if w != nil {
			if _, err := io.WriteString(w, sseDataPrefix+" "+payload+"\n\n"); err != nil {
				return err
			}
		}
		if onChunk != nil {
			if err := onChunk([]byte(payload)); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if strings.EqualFold(strings.TrimSpace(eventName), sseErrorEvent) {
		return fmt.Errorf("upstream stream error: event %s without payload", sseErrorEvent)
	}
	return nil
}

// contentText 把消息或增量中的 content 字段归一为文本，兼容字符串与多段 parts 数组。
// [参数] v：content 字段值。
// [返回] string：拼接后的文本。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一内容文本抽取。
func contentText(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		var b strings.Builder
		for _, part := range val {
			item, ok := part.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := item["text"].(string); ok {
				b.WriteString(text)
			}
		}
		return b.String()
	case map[string]any:
		if text, ok := val["text"].(string); ok {
			return text
		}
		return ""
	default:
		return ""
	}
}

// aggregateSSEToCompletion 把上游流式 SSE 报文聚合为一条 chat.completion 响应。
// usage 帧的原始 JSON（含 completion_tokens_details 与 prompt_tokens_details）原样保留。
// [参数] model：上游模型标识，帧内缺 model 时作为回退；stream：copyUpstreamSSE 收集的 SSE 字节。
// [返回] []byte：chat.completion 响应 JSON；error：扫描或序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 支持非流式聚合与 usage 子对象透传。
func aggregateSSEToCompletion(model string, stream []byte) ([]byte, error) {
	var (
		content      strings.Builder
		reasoning    strings.Builder
		role               = "assistant"
		finishReason       = ""
		responseID         = ""
		created      int64 = 0
		frameModel         = ""
		usage        json.RawMessage
	)
	scanner := bufio.NewScanner(bytes.NewReader(stream))
	scanner.Buffer(make([]byte, 0, 64*1024), sseMaxLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, sseDataPrefix) {
			continue
		}
		payload := strings.TrimSpace(line[len(sseDataPrefix):])
		if payload == "" {
			continue
		}
		if payload == sseDoneMarker {
			break
		}
		var rawFrame map[string]json.RawMessage
		if err := json.Unmarshal([]byte(payload), &rawFrame); err != nil || rawFrame == nil {
			continue
		}
		if raw, ok := rawFrame["id"]; ok {
			_ = json.Unmarshal(raw, &responseID)
		}
		if raw, ok := rawFrame["created"]; ok {
			_ = json.Unmarshal(raw, &created)
		}
		if raw, ok := rawFrame["model"]; ok {
			var frameName string
			if json.Unmarshal(raw, &frameName) == nil && strings.TrimSpace(frameName) != "" {
				frameModel = strings.TrimSpace(frameName)
			}
		}
		if raw, ok := rawFrame["usage"]; ok {
			trimmedUsage := bytes.TrimSpace(raw)
			if len(trimmedUsage) > 0 && string(trimmedUsage) != "null" {
				usage = append(json.RawMessage(nil), trimmedUsage...)
			}
		}
		var frame struct {
			Choices []struct {
				FinishReason string         `json:"finish_reason"`
				Delta        map[string]any `json:"delta"`
				Message      map[string]any `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			continue
		}
		for _, choice := range frame.Choices {
			part := choice.Delta
			if part == nil {
				part = choice.Message
			}
			if part == nil {
				continue
			}
			if value, ok := part["role"].(string); ok && strings.TrimSpace(value) != "" {
				role = strings.TrimSpace(value)
			}
			if text := contentText(part["content"]); text != "" {
				content.WriteString(text)
			}
			reasoningText := contentText(part["reasoning_content"])
			if reasoningText == "" {
				reasoningText = contentText(part["reasoning"])
			}
			if reasoningText != "" {
				reasoning.WriteString(reasoningText)
			}
			if strings.TrimSpace(choice.FinishReason) != "" {
				finishReason = strings.TrimSpace(choice.FinishReason)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if finishReason == "" {
		finishReason = "stop"
	}
	if created <= 0 {
		created = time.Now().Unix()
	}
	idValue := strings.TrimSpace(responseID)
	if idValue == "" {
		idValue = fmt.Sprintf("chatcmpl-%d", created)
	}
	resolvedModel := strings.TrimSpace(frameModel)
	if resolvedModel == "" {
		resolvedModel = strings.TrimSpace(model)
	}
	message := map[string]any{"role": role, "content": content.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	choice := map[string]any{
		"index":         0,
		"message":       message,
		"finish_reason": finishReason,
	}
	result := map[string]any{
		"id":      idValue,
		"object":  "chat.completion",
		"created": created,
		"model":   resolvedModel,
		"choices": []any{choice},
	}
	if len(usage) > 0 {
		result["usage"] = usage
	}
	return json.Marshal(result)
}

// clientNeedsSSEFrame 判断流式分片是否需要插件自行补写 "data: " 前缀。
// 宿主原生 Chat Completions 与 Completions 入口会自行加前缀，其余跨格式翻译入口只消费已带前缀的分片。
// [参数] metadata：宿主注入的请求元数据。
// [返回] bool：需要补写前缀时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-04 对齐宿主跨格式流式分片协议。
func clientNeedsSSEFrame(metadata map[string]any) bool {
	path, _ := metadata[metadataRequestPath].(string)
	switch strings.ToLower(strings.TrimSpace(path)) {
	case streamChatCompletionsPath, streamCompletionsPath:
		return false
	default:
		return true
	}
}
