// chat.go 定义shangtang上游对话协议相关的端点常量、请求体结构与流式解析。
// 本文件只含数据结构与纯函数，不含流程控制与网络调用。
package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

const (
	// chatCompletionsPath 是上游对话补全端点路径。
	chatCompletionsPath = "/api/web/llm/v2/chat/completions"
	// modelCatalogPath 是上游模型目录查询端点路径。
	modelCatalogPath = "/api/web/llm/v2/model_catalog"
	// sseMaxLineBytes 是 SSE 单行扫描缓冲上限，防止异常超长行占用过多内存。
	sseMaxLineBytes = 4 << 20
)

// errStreamDone 是 SSE 流正常结束的哨兵错误，解析到终止标记即立即返回。
var errStreamDone = errors.New("stream done")

// chatMessage 是一条对话消息，Content 允许字符串或多段结构。
type chatMessage struct {
	// Role 是消息角色（system、user、assistant）。
	Role string `json:"role"`
	// Content 是消息正文，字符串或多段结构均可直接透传。
	Content any `json:"content"`
	// Name 是可选的发言者名称。
	Name string `json:"name,omitempty"`
}

// streamOptions 是请求体中的流式选项。
type streamOptions struct {
	// IncludeUsage 要求上游在流尾返回用量信息。
	IncludeUsage bool `json:"include_usage"`
}

// chatRequest 是上游对话补全的请求体。
type chatRequest struct {
	// Model 是上游模型标识。
	Model string `json:"model"`
	// Messages 是对话消息列表。
	Messages []chatMessage `json:"messages"`
	// Stream 表示是否使用流式响应。
	Stream bool `json:"stream"`
	// MaxTokens 是调用方裁决后的最大输出 token 数，不大于 0 时不写该键。
	MaxTokens int `json:"max_tokens,omitempty"`
	// StreamOptions 始终开启用量回传。
	StreamOptions streamOptions `json:"stream_options"`
	// reasoningEffort 是思考档位归一结果，按字段扁平展开。
	reasoningEffort
}

// buildChatRequest 构造上游对话补全请求体，由调用方传入已裁决的 maxTokens。
// [参数] model：上游模型标识；messages：对话消息列表；stream：是否流式；maxTokens：已裁决的最大输出 token 数。
// [返回] *chatRequest：构造完成的请求体。
// 最近修改时间：2026-12-21；改动原因：TASK-02 新增上游请求体构造与流式解析。
func buildChatRequest(model string, messages []chatMessage, stream bool, maxTokens int) *chatRequest {
	req := &chatRequest{
		Model:         model,
		Messages:      messages,
		Stream:        stream,
		StreamOptions: streamOptions{IncludeUsage: true},
	}
	if maxTokens > 0 {
		req.MaxTokens = maxTokens
	}
	return req
}

// parseSSEStream 逐行解析 SSE 流；遇到 data: [DONE] 或 event: done 立即返回 errStreamDone 并停止读取。
// [参数] r：响应体读取器；onEvent：事件回调，事件名为空时也会回调。
// [返回] error：正常 EOF 返回 nil；命中终止标记返回 errStreamDone；读取或回调失败返回原错误。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现流式解析并保证终止标记即刻返回。
func parseSSEStream(r io.Reader, onEvent func(eventName string, data []byte) error) error {
	if r == nil {
		return nil
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), sseMaxLineBytes)
	var eventName string
	var dataLines []string
	dispatch := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		name := eventName
		eventName = ""
		dataLines = dataLines[:0]
		if onEvent != nil {
			return onEvent(name, []byte(payload))
		}
		return nil
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			value := strings.TrimSpace(line[len("event:"):])
			if strings.EqualFold(value, "done") {
				return errStreamDone
			}
			eventName = value
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimSpace(line[len("data:"):])
			if value == "[DONE]" {
				return errStreamDone
			}
			dataLines = append(dataLines, value)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return dispatch()
}
