package main

import (
	"bytes"
	"encoding/json"
	"strings"
)

// 本文件实现方案二工具桥：不承接客户端外层工具声明，把命令行程序内部工具过程降级为思考块。
//
// TASK-17 真实探针结论：原始提示词围栏规则下命令行模型未稳定输出调用围栏，
// 命令行内置工具可自行完成文件与命令操作并返回最终文本，会话通道宿主文件与终端请求未被触发。
// 因此首版不注入外层工具、不对客户端返回 tool_calls，只把内部工具过程作为思考内容展示。

// toolThinkingInputLimit 是思考块中工具入参摘要的最大字符数。
const toolThinkingInputLimit = 200

// toolCallSpec 是客户端声明的一个可用工具。
type toolCallSpec struct {
	// Name 是工具名。
	Name string
	// Description 是工具用途说明。
	Description string
	// Parameters 是参数的 JSON Schema 原文。
	Parameters json.RawMessage
}

// parseToolSpecs 在方案二下显式忽略客户端 tools 声明。
// [参数] raw: tools 字段原文。
// [返回] 恒为 nil。
// 最近修改时间：2027-01-01 23:45:00；改动原因：TASK-17 拍板方案二，不承接客户端外层工具声明。
func parseToolSpecs(raw json.RawMessage) []toolCallSpec {
	_ = raw
	return nil
}

// toolSpecsForRequest 在方案二下不向提示词注入任何客户端工具清单。
// [参数] chat: 客户端请求。
// [返回] 恒为 nil。
// 最近修改时间：2027-01-01 23:45:00；改动原因：TASK-17 拍板方案二，不向命令行注入外层工具。
func toolSpecsForRequest(chat *chatRequest) []toolCallSpec {
	_ = chat
	return nil
}

// rawString 取出 JSON 字符串原文。
// [参数] raw: 字段原文。
// [返回] 字符串值；非字符串返回空串。
// 最近修改时间：2027-01-01 23:45:00；改动原因：随工具桥模块精简保留转换公共辅助。
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// compactRaw 压缩 JSON 原文，去掉多余空白。
// [参数] raw: 字段原文。
// [返回] 压缩后的原文；无效时返回原样。
// 最近修改时间：2027-01-01 23:45:00；改动原因：随工具桥模块精简保留转换公共辅助。
func compactRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if string(raw) == "null" {
		return nil
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return raw
	}
	return json.RawMessage(buf.String())
}

// toolThinkingLines 把命令行内部工具调用与工具返回事件降级为思考文本行。
// [参数] outer: 单条命令行事件；toolNames: 工具调用标识到工具名的映射，用于匹配工具返回。
// [返回] 按内容顺序生成的思考文本行；非工具事件或被忽略内容块返回空列表。
// 最近修改时间：2027-01-01 23:45:00；改动原因：新增，按拍板方案二把内部工具过程降级为思考块。
func toolThinkingLines(outer streamJSONOuter, toolNames map[string]string) []string {
	if outer.Message == nil || len(outer.Message.Content) == 0 {
		return nil
	}
	lines := make([]string, 0, len(outer.Message.Content))
	for _, block := range outer.Message.Content {
		switch block.Type {
		case "tool_use":
			name := strings.TrimSpace(block.Name)
			if name == "" {
				continue
			}
			if toolNames != nil && strings.TrimSpace(block.ID) != "" {
				toolNames[strings.TrimSpace(block.ID)] = name
			}
			line := "开始执行命令工具 " + name
			if preview := toolInputPreview(block.Input); preview != "" {
				line += "，参数 " + preview
			}
			lines = append(lines, line)
		case "tool_result":
			name := strings.TrimSpace(block.ToolUseID)
			if toolNames != nil {
				if mapped := toolNames[name]; mapped != "" {
					name = mapped
				}
			}
			if name == "" {
				name = "未知工具"
			}
			status := "执行完成"
			if block.IsError {
				status = "执行失败"
			}
			lines = append(lines, "命令工具 "+name+" "+status)
		}
	}
	return lines
}

// toolInputPreview 把工具调用入参压缩并截断为一行摘要。
// [参数] raw: 入参原文。
// [返回] 摘要文本；空对象或空入参返回空串。
// 最近修改时间：2027-01-01 23:45:00；改动原因：新增，控制思考块里的工具入参长度。
func toolInputPreview(raw json.RawMessage) string {
	text := strings.Join(strings.Fields(string(raw)), " ")
	if text == "" || text == "null" || text == "{}" {
		return ""
	}
	runes := []rune(text)
	if len(runes) > toolThinkingInputLimit {
		return string(runes[:toolThinkingInputLimit]) + "…"
	}
	return text
}
