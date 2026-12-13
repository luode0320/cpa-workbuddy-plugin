package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// prepareModelPayload 校正请求体里的 model 字段，并归一化上游不接受的角色。
//
// [参数] raw 客户端请求体；model 宿主选中的模型。
// [返回] []byte 校正后的请求体；error 解码失败原因。
// 最近修改时间：2026-12-13 15:45:00；改动原因：新增 developer 角色归一化，修复上游 400。
//
// 只改 model 与 messages 里的角色取值，其余参数原样透传：
// 显式 max_tokens 一律不抬地板、不预截断。
func prepareModelPayload(raw []byte, model string) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errEmptyRequestPayload
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		obj["model"] = trimmed
	}
	normalizeMessageRoles(obj)
	injectThinking(obj, strings.TrimSpace(model))
	return json.Marshal(obj)
}

// decodeChatContent 从非流式响应里取出正文。
//
// [参数] raw 上游响应。
// [返回] string：首条消息正文；error 解析失败原因。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增非流式响应解析。
func decodeChatContent(raw []byte) (string, error) {
	var payload struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if len(payload.Choices) == 0 {
		return "", errEmptyChoices
	}
	return payload.Choices[0].Message.Content, nil
}

// decodeStreamError 从 SSE 帧里提炼上游业务错误。
//
// [参数] frame 一帧 SSE 正文。
// [返回] error 业务错误；无错误时为 nil。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增流式错误识别。
func decodeStreamError(frame string) error {
	var obj map[string]any
	if json.Unmarshal([]byte(frame), &obj) != nil {
		return nil
	}
	if code, ok := obj["code"]; ok {
		if num, isNum := code.(float64); isNum && num != 0 && num != 200 {
			message, _ := obj["message"].(string)
			return fmt.Errorf("upstream code=%d message=%s", int(num), truncate(message, 120))
		}
	}
	if nested, ok := obj["error"].(map[string]any); ok {
		message, _ := nested["message"].(string)
		if message != "" {
			return fmt.Errorf("upstream error: %s", truncate(message, 120))
		}
	}
	return nil
}
