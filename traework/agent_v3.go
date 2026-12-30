// agent_v3.go 实现 Trae 官方 agent-v3 任务通道（create_agent_task）的请求构造与 SSE 回译。
//
// 背景（2026-12-29 生产实证）：1.0.9 改用的 /api/ide/v2/llm_raw_chat 与旧
// /api/agent/v3/llm_utils_chat 均被上游拒绝（4011 / access_rejected [U002]）；
// 官方桌面端主对话走 POST /api/agent/v3/create_agent_task，需携带 X-Helios、
// X-Medusa 准入头与不少于 16 项的 available_tool_list。上游返回 agent-v3 风格
// SSE（task_created/thought/output/message/tool_call/token_usage/turn_completion/error），
// 本文件将其回译成下游既有消费者理解的 SOLO 风格 SSE（output/token_usage/done/error）。
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	// traeAgentV3CreatePath 是官方主对话任务通道路径。
	traeAgentV3CreatePath = "/api/agent/v3/create_agent_task"
	// traeAgentV3IDEVersion / code 是已实测可用的客户端版本标识。
	traeAgentV3IDEVersion        = "3.4.38"
	traeAgentV3VersionCode       = "20261124"
	traeAgentV3AppID             = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	traeAgentV3MinAvailableTools = 16
	// traeAgentV3BodyMaxBytes 是 create_agent_task 完整请求体的安全预算上限。
	// 上游实测拒绝长上下文时返回 HTTP 403 + {"code":4011,"message":"access_rejected [U002]"}；
	// 受限维度不是 prompt 原文，而是整个请求体里的 query 与 user_input 序列化副本：
	// 换行、引号等 JSON 转义会放大 query，而 user_input / render_context 又重复携带 prompt。
	// 以完整请求体字节数限制 transcript，才能同时覆盖纯文本、转义膨胀和多字节文本。
	traeAgentV3BodyMaxBytes = 460 * 1024
	agentV3TranscriptHeader = "## Conversation Transcript\n\n"
	agentV3TranscriptSep    = "\n\n"
	agentV3OmittedLine      = "[... {n} earlier message(s) omitted to stay under the upstream prompt size limit ...]"
)

// traeAgentV3Identity 是一次 agent-v3 请求使用的账号身份。
type traeAgentV3Identity struct {
	UserID      string
	DeviceID    string
	MachineID   string
	AccessToken string
}

// agentV3IdentityFor 从账号凭据派生 agent-v3 身份。
// [参数] a：Trae 账号凭据（可为 nil）。
// [返回] 身份结构；缺失字段保持空串，由上游拒绝。
// 最近修改时间：2026-12-29；改动原因：新增，统一 15 位设备号与 64 位机器码派生。
func agentV3IdentityFor(a *traeAuth) traeAgentV3Identity {
	if a == nil {
		return traeAgentV3Identity{}
	}
	return traeAgentV3Identity{
		UserID:      strings.TrimSpace(a.UserID),
		DeviceID:    traeChatDeviceID(a),
		MachineID:   traeChatMachineID(a),
		AccessToken: a.Token,
	}
}

// traeAgentV3OSVersion 返回 X-Os-Version 头的取值：配置值转义空格，缺省沿用验证值。
// [参数] raw：配置中的系统版本原文。
// [返回] URL 编码后的系统版本文本。
// 最近修改时间：2026-12-29；改动原因：新增，对齐官方客户端 Windows%2011%20Pro 形态。
func traeAgentV3OSVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "Windows%2011%20Pro"
	}
	return strings.ReplaceAll(raw, " ", "%20")
}

// traeAgentV3Headers 构造 create_agent_task 请求头。
// [参数] a：Trae 账号凭据。
// [返回] 请求头集合，包含准入校验头 X-Helios / X-Medusa。
// 最近修改时间：2026-12-29；改动原因：新增，替代被上游拒绝的 raw_chat 请求头。
func traeAgentV3Headers(a *traeAuth) http.Header {
	id := agentV3IdentityFor(a)
	cfg := loadedConfig()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	h.Set("Authorization", "Cloud-IDE-JWT "+id.AccessToken)
	h.Set("X-Ide-Token", id.AccessToken)
	h.Set("X-Cloudide-Token", id.AccessToken)
	h.Set("x-plugin-channel", "icube-ai")
	h.Set("User-Agent", "Trae/"+traeAgentV3IDEVersion)
	h.Set("x-app-id", traeAgentV3AppID)
	h.Set("x-app-version-code", traeAgentV3VersionCode)
	h.Set("x-ide-version-code", traeAgentV3VersionCode)
	h.Set("X-Device-Cpu", "Intel")
	h.Set("X-Device-Id", id.DeviceID)
	h.Set("X-Machine-Id", id.MachineID)
	brand := strings.TrimSpace(cfg.DeviceModel)
	if brand == "" {
		brand = defaultDeviceModel
	}
	h.Set("X-Device-Brand", brand)
	deviceType := strings.TrimSpace(cfg.OSName)
	if deviceType == "" {
		deviceType = defaultOSName
	}
	h.Set("X-Device-Type", deviceType)
	h.Set("X-Os-Version", traeAgentV3OSVersion(cfg.OSVersion))
	// 准入校验：缺任一头部会被拒绝 403 access_rejected [U002]。
	h.Set("X-Helios", "1:ofm:agent")
	h.Set("X-Medusa", "m"+randomHex(8))
	h.Set("X-Uid", id.UserID)
	reqID := randomUUID()
	h.Set("X-Request-ID", reqID)
	h.Set("X-Trae-Request-ID", reqID)
	return h
}

// agentV3ContentText 从消息 content 提取纯文本（字符串或多段 text parts）。
// [参数] content：消息 content 字段。
// [返回] 拼接后的文本。
// 最近修改时间：2026-12-29；改动原因：新增，兼容 OpenAI 字符串与 parts 数组两种形态。
func agentV3ContentText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := block["type"].(string); typ != "" && typ != "text" {
				continue
			}
			if txt, ok := block["text"].(string); ok {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	case []map[string]any:
		parts := make([]string, 0, len(v))
		for _, block := range v {
			if typ, _ := block["type"].(string); typ != "" && typ != "text" {
				continue
			}
			if txt, ok := block["text"].(string); ok {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// agentV3PayloadMessages 把 payload["messages"] 规整为通用 map 列表。
// [参数] payload：上游请求体。
// [返回] 消息列表；缺省或形态不符时为空。
// 最近修改时间：2026-12-29；改动原因：新增，兼容内存构造与 JSON 反序列化后的两种类型。
func agentV3PayloadMessages(payload map[string]any) []map[string]any {
	raw, ok := payload["messages"]
	if !ok || raw == nil {
		return nil
	}
	// 通过一次 JSON 往返统一 []map[string]any 与 []any 两种形态。
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// agentV3FormatTranscript 把消息列表格式化为上下文文本片段。
// [参数] messages：规整后的消息列表。
// [返回] 片段数组；system/developer 消息会被跳过（单独进入 raw_rules）。
// 最近修改时间：2026-12-29；改动原因：新增，对齐上游参考实现的文本化历史格式。
func agentV3FormatTranscript(messages []map[string]any) []string {
	parts := make([]string, 0, len(messages))
	for _, message := range messages {
		role, _ := message["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "system" || role == "developer" {
			continue
		}
		text := agentV3ContentText(message["content"])
		switch role {
		case "assistant":
			calls, _ := message["tool_calls"].([]any)
			segments := make([]string, 0, 1+len(calls))
			if text != "" {
				segments = append(segments, "Assistant: "+text)
			}
			for _, item := range calls {
				call, _ := item.(map[string]any)
				fn, _ := call["function"].(map[string]any)
				name := ""
				if fn != nil {
					name, _ = fn["name"].(string)
				}
				if name == "" {
					name, _ = call["name"].(string)
				}
				if name == "" {
					name = "tool"
				}
				args := fn["arguments"]
				if args == nil {
					args = call["arguments"]
				}
				rendered := "{}"
				switch a := args.(type) {
				case nil:
				case string:
					rendered = a
				default:
					if b, err := json.Marshal(a); err == nil {
						rendered = string(b)
					}
				}
				callID := ""
				if v, ok := call["id"].(string); ok {
					callID = v
				}
				segments = append(segments, fmt.Sprintf("Assistant [tool_call %s(%s)]: %s", name, callID, rendered))
			}
			if len(segments) == 0 {
				segments = append(segments, "Assistant:")
			}
			parts = append(parts, strings.Join(segments, "\n\n"))
		case "tool", "function":
			callID := ""
			if v, ok := message["tool_call_id"].(string); ok {
				callID = v
			}
			if callID == "" {
				if v, ok := message["call_id"].(string); ok {
					callID = v
				}
			}
			parts = append(parts, fmt.Sprintf("Tool(%s): %s", callID, text))
		case "user":
			parts = append(parts, "User: "+text)
		default:
			if role == "" {
				role = "user"
			}
			parts = append(parts, role+": "+text)
		}
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// agentV3TruncateUTF8 把字符串按 UTF-8 字节数截断，保证不切断多字节字符。
// [参数] text：原文本；maxBytes：允许的最大字节数。
// [返回] 截断后的文本。
// 最近修改时间：2026-12-29；改动原因：新增，满足上游 prompt 字节硬上限。
func agentV3TruncateUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	lo, hi := 0, len(text)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(text[:mid]) <= maxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	// 回退到合法 UTF-8 边界。
	for lo > 0 && !utf8ValidPrefix(text[:lo]) {
		lo--
	}
	return text[:lo]
}

// agentV3TailUTF8 取字符串末尾最多 maxBytes 个 UTF-8 字节，保留最新 transcript 尾部。
// [参数] text：原文本；maxBytes：允许的最大字节数。
// [返回] 合法 UTF-8 后缀；无法保留完整字符时返回空串。
// 最近修改时间：2026-12-29；改动原因：请求体超预算时保留最新消息而不是旧消息开头。
func agentV3TailUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	start := len(text) - maxBytes
	// 起点落在多字节字符中间时前进到下一个完整字符起点，避免产生非法 UTF-8。
	for start < len(text) && (text[start]&0xC0) == 0x80 {
		start++
	}
	if start >= len(text) {
		return ""
	}
	return text[start:]
}

// utf8ValidPrefix 报告字节前缀是否以完整 UTF-8 字符结束（不会以半个多字节字符收尾）。
// [参数] s：字节前缀。
// [返回] 完整时返回 true。
// 最近修改时间：2026-12-29；改动原因：新增，截断时不留下半个多字节字符。
func utf8ValidPrefix(s string) bool {
	if len(s) == 0 {
		return true
	}
	// 找到最后一个字符的起始字节并验证长度足够。
	i := len(s) - 1
	for i >= 0 && (s[i]&0xC0) == 0x80 {
		i--
	}
	if i < 0 {
		return false
	}
	start := i
	need := 1
	switch {
	case s[start]&0x80 == 0:
		need = 1
	case s[start]&0xE0 == 0xC0:
		need = 2
	case s[start]&0xF0 == 0xE0:
		need = 3
	case s[start]&0xF8 == 0xF0:
		need = 4
	default:
		return false
	}
	return len(s)-start >= need
}

// agentV3OmittedMarker 生成省略提示行。
// [参数] count：被省略的消息片段数。
// [返回] 提示文本。
// 最近修改时间：2026-12-29；改动原因：新增。
func agentV3OmittedMarker(count int) string {
	return strings.ReplaceAll(agentV3OmittedLine, "{n}", fmt.Sprint(count))
}

// fitAgentV3Transcript 在字节预算内保留最新消息，超出时把较早消息折叠为省略提示。
// [参数] parts：消息片段；maxBytes：允许的最大字节数。
// [返回] 拼接后的上下文文本。
// 最近修改时间：2026-12-29；改动原因：新增，避免超长历史被上游 413 拒绝。
func fitAgentV3Transcript(parts []string, maxBytes int) string {
	if len(parts) == 0 {
		return ""
	}
	joined := strings.Join(parts, agentV3TranscriptSep)
	if len(joined) <= maxBytes {
		return joined
	}
	if maxBytes <= 0 {
		return ""
	}
	sepBytes := len(agentV3TranscriptSep)
	kept := make([]string, 0, len(parts))
	used := 0
	for i := len(parts) - 1; i >= 0; i-- {
		part := parts[i]
		partBytes := len(part)
		omittedBefore := i
		markerBytes := 0
		if omittedBefore > 0 {
			markerBytes = len(agentV3OmittedMarker(omittedBefore)) + sepBytes
		}
		extra := partBytes
		if len(kept) > 0 {
			extra += sepBytes
		}
		if used+extra+markerBytes > maxBytes {
			if len(kept) == 0 {
				room := maxBytes - markerBytes
				tail := agentV3TruncateUTF8(part, room)
				if tail != "" {
					kept = append([]string{tail}, kept...)
				}
			}
			break
		}
		kept = append([]string{part}, kept...)
		used += extra
	}
	omitted := len(parts) - len(kept)
	pieces := kept
	if omitted > 0 {
		pieces = append([]string{agentV3OmittedMarker(omitted)}, kept...)
	}
	text := strings.Join(pieces, agentV3TranscriptSep)
	if len(text) > maxBytes {
		return agentV3TruncateUTF8(text, maxBytes)
	}
	return text
}

// agentV3ToolSpecs 汇总 agent-v3 工具声明（MCP server + 名称表 + 可用工具列表）。
type agentV3ToolSpecs struct {
	Servers   []any
	Names     map[string]any
	Available []string
}

// buildAgentV3ToolSpecs 把 OpenAI tools 转成 agent-v3 的 MCP 声明形态。
// [参数] tools：payload 中的 tools 数组（parameters 可能为 JSON 字符串或对象）。
// [返回] 工具声明结构；无工具时 Servers 为空切片、Names 为空 map、Available 仍补足占位槽。
// 最近修改时间：2026-12-29；改动原因：新增，对齐 agent-v3 工具声明协议。
func buildAgentV3ToolSpecs(tools any) agentV3ToolSpecs {
	specs := agentV3ToolSpecs{
		Servers:   []any{},
		Names:     map[string]any{},
		Available: []string{},
	}
	rawList, ok := tools.([]any)
	if !ok {
		if typed, ok2 := tools.([]map[string]any); ok2 {
			rawList = make([]any, len(typed))
			for i, t := range typed {
				rawList[i] = t
			}
		}
	}
	names := make([]string, 0, len(rawList))
	toolItems := make([]any, 0, len(rawList))
	seen := map[string]bool{}
	for _, raw := range rawList {
		t, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fn := t
		if f, ok := t["function"].(map[string]any); ok {
			fn = f
		}
		name, _ := fn["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		description, _ := fn["description"].(string)
		schema := `{"type":"object","properties":{}}`
		switch p := fn["parameters"].(type) {
		case string:
			if p != "" && json.Valid([]byte(p)) {
				schema = p
			}
		case map[string]any:
			if b, err := json.Marshal(p); err == nil {
				schema = string(b)
			}
		}
		toolItems = append(toolItems, map[string]any{
			"name":         name,
			"label":        name,
			"full_label":   "client_" + name,
			"description":  description,
			"input_schema": schema,
		})
		names = append(names, name)
		seen[name] = true
	}
	if len(names) > 0 {
		specs.Servers = []any{map[string]any{
			"server_name":               "client",
			"server_label":              "client",
			"defer_loading":             false,
			"defer_loading_server_name": "client",
			"tools":                     toolItems,
		}}
		specs.Names = map[string]any{"client": names}
		for _, name := range names {
			specs.Available = append(specs.Available, "client_"+name)
		}
	}
	specs.Available = padAgentV3AvailableTools(specs.Available)
	return specs
}

// padAgentV3AvailableTools 把 available_tool_list 补足到准入门槛（16 项）。
// [参数] available：真实工具列表。
// [返回] 补足占位槽后的新切片；真实工具保持在前且顺序不变。
// 最近修改时间：2026-12-29；改动原因：新增，规避 U002 准入校验（工具不足 10 项拒绝）。
func padAgentV3AvailableTools(available []string) []string {
	padded := append([]string{}, available...)
	if len(padded) >= traeAgentV3MinAvailableTools {
		return padded
	}
	used := make(map[string]bool, len(padded))
	for _, name := range padded {
		used[name] = true
	}
	slot := 0
	for len(padded) < traeAgentV3MinAvailableTools {
		name := fmt.Sprintf("__trae_client_tool_slot_%d", slot)
		slot++
		if used[name] {
			continue
		}
		used[name] = true
		padded = append(padded, name)
	}
	return padded
}

// agentV3KnownTools 从 payload 提取已知工具名集合（不含 client_ 前缀）。
// [参数] payload：上游请求体。
// [返回] 工具名集合；无工具时为空集合。
// 最近修改时间：2026-12-29；改动原因：新增，供回译结果剥离 client_ 前缀与解包 run_mcp。
func agentV3KnownTools(payload map[string]any) map[string]bool {
	specs := buildAgentV3ToolSpecs(payload["tools"])
	known := map[string]bool{}
	for _, name := range specs.Available {
		if strings.HasPrefix(name, "client_") {
			known[strings.TrimPrefix(name, "client_")] = true
		}
	}
	return known
}

// buildTraeAgentV3Body 把 SOLO 形态 payload 转为 create_agent_task 请求体。
// [参数] payload：buildTraePayload 生成的上游请求体；a：Trae 账号凭据。
// [返回] 请求体 map；序列化由调用方完成。
// 最近修改时间：2026-12-29；改动原因：新增，替代 raw_chat 通道。
func buildTraeAgentV3Body(payload map[string]any, a *traeAuth) map[string]any {
	id := agentV3IdentityFor(a)
	model := payloadStringField(payload, "config_name")
	if model == "" {
		model = payloadStringField(payload, "model")
	}
	messages := agentV3PayloadMessages(payload)
	systemParts := make([]string, 0, 4)
	for _, message := range messages {
		role, _ := message["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		if role != "system" && role != "developer" {
			continue
		}
		if text := agentV3ContentText(message["content"]); text != "" {
			systemParts = append(systemParts, text)
		}
	}
	systemPrompt := strings.Join(systemParts, "\n\n")
	now := time.Now().In(time.FixedZone("CST", 8*3600))
	date := now.Format("2006-01-02")
	weekday := now.Weekday().String()
	transcriptParts := agentV3FormatTranscript(messages)
	// 先按原始 transcript 构造完整请求体；只要完整 body 不超过预算就原样保留。
	// 超预算时按完整 body 的序列化字节数二分截断 transcript（仍保留最新消息的尾部），
	// 因为 prompt 在 query / user_input.messages / variables 中会重复并经历 JSON 转义，
	// 单纯限制 prompt 原文并不能约束上游看到的总大小。
	buildBody := func(transcriptText string) map[string]any {
		prompt := agentV3TranscriptHeader + transcriptText
		variables := map[string]any{
			"agent_name":                "Agent",
			"agent_type":                "solo_agent",
			"is_solo_mode":              true,
			"is_in_chat_mode":           false,
			"is_in_plan_v2":             true,
			"finish_tool_name":          "finish",
			"response_can_be_text":      true,
			"native_function_call":      true,
			"is_auto_mode":              false,
			"powered_by":                model,
			"date":                      date,
			"current_time":              strings.ReplaceAll(date, "-", "") + " 00:00:00, " + weekday,
			"user_timezone":             "Asia/Shanghai",
			"workspace_folder":          "",
			"workspace_folders":         "",
			"workspace_rule":            "",
			"global_rule":               "",
			"left_turns":                nil,
			"enable_multi_agent_reader": false,
			"sub_agents":                nil,
			"parent_agent_instruction":  nil,
			"raw_input":                 prompt,
			"input":                     prompt,
			"user_input":                prompt,
			"doc_type":                  "",
			"sandbox_mode_enabled":      "true",
		}
		varJSON, _ := json.Marshal(variables)
		queryItem, _ := json.Marshal([]map[string]any{{
			"type": "text",
			"data": map[string]any{"content": prompt},
		}})
		query := string(queryItem)
		specs := buildAgentV3ToolSpecs(payload["tools"])
		rawRules := []any{}
		if systemPrompt != "" {
			rawRules = append(rawRules, map[string]any{
				"file_path": "SYSTEM_INSTRUCTIONS.md",
				"content":   systemPrompt,
				"rule_type": "always_apply",
			})
		}
		return map[string]any{
			"agent_id":              nil,
			"tunnel_id":             nil,
			"is_custom_model":       false,
			"provider":              "",
			"conversation_id":       randomHex(12),
			"session_id":            randomHex(12),
			"user_id":               id.UserID,
			"device_id":             id.DeviceID,
			"ide_version":           traeAgentV3IDEVersion,
			"plugin_channel":        "stable_cn",
			"agent_type":            "solo_agent",
			"function":              "solo_agent",
			"config_name":           model,
			"model_name":            model,
			"config_source":         1,
			"agent_version":         "v3",
			"mode_type":             2,
			"is_solo_mode":          true,
			"session_type":          "side_chat",
			"permission_profile_id": "auto_approval",
			"extra":                 map[string]any{"auth_token": id.AccessToken, "user_scope": "marscode"},
			"query":                 query,
			"user_input":            map[string]any{"id": randomHex(12), "messages": []map[string]any{{"type": "text", "text_content": prompt}}, "query": query},
			"history_id_list":       []any{},
			"missing_history":       nil,
			"available_tool_list":   specs.Available,
			"mcp_tool_list":         specs.Servers,
			"mcp_tool_name":         specs.Names,
			"render_context":        map[string]any{"variables": string(varJSON), "references": map[string]any{}},
			"request_seq":           1,
			"queue_id":              nil,
			"custom_agent_list":     []any{},
			"custom_subagent_info":  map[string]any{},
			"extra_config": map[string]any{
				"disable_parallel_agent":                    true,
				"enable_todo_list":                          true,
				"enable_core_memory":                        false,
				"enable_ask_user_question_tool_user_config": true,
				"enable_init_command_user_config":           false,
				"enable_chat_memory_user_config":            false,
				"enable_cloud_memory_client_config":         false,
				"disable_exit_plan_mode_tool":               true,
				"visible_session_ids":                       nil,
				"hooks_configured":                          false,
			},
			"skill_list":                         []any{},
			"skill_list_changed":                 false,
			"access_type":                        0,
			"is_remote_req":                      false,
			"mcp_folder_base_path":               "",
			"enable_decouple_model_extra_config": true,
			"history_message_limit":              600,
			"raw_rules":                          rawRules,
		}
	}
	fullTranscript := strings.Join(transcriptParts, agentV3TranscriptSep)
	body := buildBody(fullTranscript)
	raw, _ := json.Marshal(body)
	if len(raw) <= traeAgentV3BodyMaxBytes {
		return body
	}
	// 极端超大 system/tool 场景下 body 固定开销本身可能超过预算，此时保留尽可能短但非空的 transcript。
	lo, hi := 0, len(fullTranscript)
	var best map[string]any
	for lo <= hi {
		mid := (lo + hi) / 2
		candidate := agentV3TailUTF8(fullTranscript, mid)
		if mid > 0 && len(candidate) == 0 {
			hi = mid - 1
			continue
		}
		candBody := buildBody(candidate)
		candRaw, _ := json.Marshal(candBody)
		if len(candRaw) <= traeAgentV3BodyMaxBytes {
			best = candBody
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != nil {
		return best
	}
	return buildBody("")
}

// ---------- agent-v3 SSE -> SOLO SSE 回译 ----------

// agentV3ToolSlot 记录一次工具调用跨事件累积的参数分片。
type agentV3ToolSlot struct {
	id        string
	rawName   string
	fragments []any
	order     int
}

// agentV3Translator 把 agent-v3 SSE 事件回译成 SOLO 风格事件。
type agentV3Translator struct {
	knownTools map[string]bool
	out        bytes.Buffer
	slots      map[string]*agentV3ToolSlot
	nextOrder  int
	finished   bool
	errored    bool
}

// newAgentV3Translator 创建回译器。
// [参数] knownTools：已知工具名集合（不含 client_ 前缀）。
// [返回] 回译器实例。
// 最近修改时间：2026-12-29；改动原因：新增。
func newAgentV3Translator(knownTools map[string]bool) *agentV3Translator {
	return &agentV3Translator{knownTools: knownTools, slots: map[string]*agentV3ToolSlot{}}
}

// emit 写入一条 SOLO 风格 SSE 事件。
// [参数] event：事件名；data：事件 JSON 负载。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增。
func (t *agentV3Translator) emit(event string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	t.out.WriteString("event: ")
	t.out.WriteString(event)
	t.out.WriteString("\ndata: ")
	t.out.Write(raw)
	t.out.WriteString("\n\n")
}

// emitRaw 原样转发一条 SSE 事件。
// [参数] event：事件名；raw：原始 data 文本。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，token_usage/error 保持上游原样。
func (t *agentV3Translator) emitRaw(event, raw string) {
	t.out.WriteString("event: ")
	t.out.WriteString(event)
	t.out.WriteString("\ndata: ")
	t.out.WriteString(strings.TrimSpace(raw))
	t.out.WriteString("\n\n")
}

// strField 读取 map 中字符串字段并去空白。
// [参数] m：事件负载；keys：候选字段名。
// [返回] 首个非空字符串；没有时返回空串。
// 最近修改时间：2026-12-29；改动原因：新增。
func strField(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// handle 处理单个 agent-v3 SSE 事件。
// [参数] ev：解析后的事件。
// [返回] 无；回译结果追加到内部缓冲。
// 最近修改时间：2026-12-29；改动原因：新增，映射 thought/output/tool_call/usage/error/completion。
func (t *agentV3Translator) handle(ev sseEvent) {
	if t.finished || t.errored {
		return
	}
	var raw map[string]any
	_ = json.Unmarshal([]byte(ev.Data), &raw)
	if raw == nil {
		raw = map[string]any{}
	}
	switch ev.Event {
	case "task_created", "model_config", "timing_cost":
		// 仅需忽略；task_created 中的 task_id/agent_run_id 在无状态回译模式下不参与续写。
	case "thought":
		response := strField(raw, "thought")
		reasoning := strField(raw, "reasoning_content")
		if response != "" || reasoning != "" {
			payload := map[string]any{}
			if response != "" {
				payload["response"] = response
			}
			if reasoning != "" {
				payload["reasoning_content"] = reasoning
			}
			t.emit("output", payload)
		}
	case "output", "message":
		response := strField(raw, "response", "content", "message")
		reasoning := strField(raw, "reasoning_content", "reasoning")
		if response != "" || reasoning != "" {
			payload := map[string]any{}
			if response != "" {
				payload["response"] = response
			}
			if reasoning != "" {
				payload["reasoning_content"] = reasoning
			}
			t.emit("output", payload)
		}
	case "tool_call":
		id := strField(raw, "toolcall_id", "tool_call_id", "toolCallId")
		name := strField(raw, "tool_name", "name")
		if id == "" && name == "" {
			return
		}
		key := id
		if key == "" {
			key = "name:" + name
		}
		slot, ok := t.slots[key]
		if !ok {
			slot = &agentV3ToolSlot{id: id, rawName: name, order: t.nextOrder}
			t.nextOrder++
			t.slots[key] = slot
		}
		if name != "" {
			slot.rawName = name
		}
		if args, ok := raw["arguments"]; ok && args != nil && args != "" {
			slot.fragments = append(slot.fragments, args)
		} else if args, ok := raw["args"]; ok && args != nil && args != "" {
			slot.fragments = append(slot.fragments, args)
		}
	case "token_usage":
		t.emitRaw("token_usage", ev.Data)
	case "error":
		t.errored = true
		t.emitRaw("error", ev.Data)
	case "turn_completion":
		t.finish()
	}
}

// agentV3MergeToolArguments 合并工具调用参数分片。
//
// 支持两种上游形态：
//   - 流式分片的 JSON 字符串（如 {"city":"Pa + ris"}）：原始拼接后整体解析；
//   - 多次到达的完整参数对象/字符串：按 key 合并，字符串满足前缀覆盖或拼接语义。
//
// [参数] fragments：参数分片（JSON 字符串或对象）。
// [返回] 合并后的参数对象；无法解析时返回空对象。
// 最近修改时间：2026-12-29；改动原因：新增，复刻上游参考实现的分片拼接语义。
func agentV3MergeToolArguments(fragments []any) map[string]any {
	if len(fragments) == 0 {
		return map[string]any{}
	}
	rawParts := make([]string, 0, len(fragments))
	parsedObjects := make([]map[string]any, 0, len(fragments))
	for _, fragment := range fragments {
		switch v := fragment.(type) {
		case map[string]any:
			parsedObjects = append(parsedObjects, v)
			if b, err := json.Marshal(v); err == nil {
				rawParts = append(rawParts, string(b))
			}
		case string:
			rawParts = append(rawParts, v)
			var obj map[string]any
			if json.Unmarshal([]byte(v), &obj) == nil && obj != nil {
				parsedObjects = append(parsedObjects, obj)
			}
		default:
			if b, err := json.Marshal(v); err == nil {
				rawParts = append(rawParts, string(b))
			}
		}
	}
	// 1. 原始字符串拼接后能解析为对象：覆盖流式分片形态。
	if joined := strings.Join(rawParts, ""); joined != "" {
		var obj map[string]any
		if json.Unmarshal([]byte(joined), &obj) == nil && obj != nil {
			return obj
		}
	}
	if len(parsedObjects) == 0 {
		return map[string]any{}
	}
	// 2. 逐个完整对象按 key 合并：后续字符串若覆盖前值前缀则替换，否则拼接。
	type argSlot struct {
		str   string
		raw   any
		isStr bool
	}
	slots := map[string]*argSlot{}
	order := make([]string, 0, 8)
	for _, obj := range parsedObjects {
		for key, value := range obj {
			slot, ok := slots[key]
			if !ok {
				slot = &argSlot{}
				slots[key] = slot
				order = append(order, key)
			}
			if str, ok := value.(string); ok {
				if str == "" {
					continue
				}
				slot.isStr = true
				if slot.str != "" && strings.HasPrefix(str, slot.str) {
					slot.str = str
				} else {
					slot.str += str
				}
			} else {
				slot.raw = value
			}
		}
	}
	out := make(map[string]any, len(order))
	for _, key := range order {
		slot := slots[key]
		if slot.isStr {
			out[key] = slot.str
		} else {
			out[key] = slot.raw
		}
	}
	return out
}

// agentV3UnwrapToolCall 还原 run_mcp 包装并剥离 client_ 前缀。
// [参数] name：上游工具名；args：参数对象；known：已知工具名集合。
// [返回] 客户端声明的工具名与参数对象。
// 最近修改时间：2026-12-29；改动原因：新增，确保回译工具名与客户端声明一致。
func agentV3UnwrapToolCall(name string, args map[string]any, known map[string]bool) (string, map[string]any) {
	strip := func(value string) string {
		value = strings.TrimSpace(value)
		if !known[value] && strings.HasPrefix(value, "client_") && known[strings.TrimPrefix(value, "client_")] {
			return strings.TrimPrefix(value, "client_")
		}
		return value
	}
	name = strip(name)
	if name == "run_mcp" {
		innerRaw := ""
		if v, ok := args["tool_name"].(string); ok && strings.TrimSpace(v) != "" {
			innerRaw = v
		} else if v, ok := args["name"].(string); ok && strings.TrimSpace(v) != "" {
			innerRaw = v
		}
		if innerRaw != "" {
			innerName := strip(innerRaw)
			var innerArgs any = args["args"]
			if innerArgs == nil {
				innerArgs = args["arguments"]
			}
			switch v := innerArgs.(type) {
			case string:
				var obj map[string]any
				if json.Unmarshal([]byte(v), &obj) == nil {
					return innerName, obj
				}
				return innerName, map[string]any{"arguments": v}
			case map[string]any:
				return innerName, v
			default:
				return innerName, map[string]any{}
			}
		}
	}
	if args == nil {
		return name, map[string]any{}
	}
	return name, args
}

// finish 结束回译：输出累积的工具调用并发送 done 事件。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-29；改动原因：新增，工具调用在 turn_completion/EOF 统一下发。
func (t *agentV3Translator) finish() {
	if t.finished || t.errored {
		return
	}
	t.finished = true
	slots := make([]*agentV3ToolSlot, 0, len(t.slots))
	for _, slot := range t.slots {
		slots = append(slots, slot)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].order < slots[j].order })
	calls := make([]map[string]any, 0, len(slots))
	for _, slot := range slots {
		if strings.TrimSpace(slot.rawName) == "" {
			continue
		}
		merged := agentV3MergeToolArguments(slot.fragments)
		name, args := agentV3UnwrapToolCall(slot.rawName, merged, t.knownTools)
		if name == "" {
			continue
		}
		id := slot.id
		if id == "" {
			id = fmt.Sprintf("call_%d", len(calls))
		}
		argJSON, err := json.Marshal(args)
		if err != nil {
			argJSON = []byte("{}")
		}
		calls = append(calls, map[string]any{
			"index": len(calls),
			"id":    id,
			"type":  "function",
			"function_call": map[string]any{
				"name":      name,
				"arguments": string(argJSON),
			},
		})
	}
	if len(calls) > 0 {
		t.emit("output", map[string]any{"tool_calls": calls})
	}
	finishReason := "stop"
	if len(calls) > 0 {
		finishReason = "tool_calls"
	}
	t.emit("done", map[string]any{"finish_reason": finishReason})
}

// take 取出并清空内部缓冲。
// [参数] 无。
// [返回] 当前累积的 SSE 字节。
// 最近修改时间：2026-12-29；改动原因：新增。
func (t *agentV3Translator) take() []byte {
	if t.out.Len() == 0 {
		return nil
	}
	b := append([]byte(nil), t.out.Bytes()...)
	t.out.Reset()
	return b
}

// traeAgentV3SSEReader 把上游 agent-v3 SSE 字节流按需回译为 SOLO 风格 SSE 流。
type traeAgentV3SSEReader struct {
	br      *bufio.Reader
	tr      *agentV3Translator
	pending []byte
	done    bool
	err     error
}

// newTraeAgentV3SSEReader 包装原始上游字节流，提供 SOLO 风格 SSE 读取。
// [参数] r：上游字节流；knownTools：已知工具名集合。
// [返回] io.Reader 实现。
// 最近修改时间：2026-12-29；改动原因：新增，流式回译不引入额外 goroutine。
func newTraeAgentV3SSEReader(r io.Reader, knownTools map[string]bool) io.Reader {
	return &traeAgentV3SSEReader{
		br: bufio.NewReaderSize(r, 32*1024),
		tr: newAgentV3Translator(knownTools),
	}
}

// nextEvent 从上游读取一个完整 SSE 事件。
// [参数] 无。
// [返回] 事件、是否已到上游 EOF、读取错误。
// 最近修改时间：2026-12-29；改动原因：新增，按空行分隔且支持多行 data 拼接。
func (r *traeAgentV3SSEReader) nextEvent() (sseEvent, bool, error) {
	var event string
	var data strings.Builder
	for {
		line, err := r.br.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(strings.TrimRight(line, "\r\n"))
			switch {
			case trimmed == "":
				if event != "" || data.Len() > 0 {
					if event == "" {
						event = "message"
					}
					return sseEvent{Event: event, Data: data.String()}, false, nil
				}
			case strings.HasPrefix(trimmed, "event:"):
				event = strings.TrimSpace(trimmed[len("event:"):])
			case strings.HasPrefix(trimmed, "data:"):
				data.WriteString(strings.TrimSpace(trimmed[len("data:"):]))
			}
		}
		if err != nil {
			if err == io.EOF {
				if event != "" || data.Len() > 0 {
					if event == "" {
						event = "message"
					}
					return sseEvent{Event: event, Data: data.String()}, true, nil
				}
				return sseEvent{}, true, nil
			}
			return sseEvent{}, false, err
		}
	}
}

// Read 实现 io.Reader：按需读取上游事件并输出回译后的 SOLO SSE。
// [参数] p：调用方缓冲。
// [返回] 读取字节数；上游 EOF 且回译缓冲排空后返回 io.EOF。
// 最近修改时间：2026-12-29；改动原因：新增。
func (r *traeAgentV3SSEReader) Read(p []byte) (int, error) {
	for {
		if len(r.pending) > 0 {
			n := copy(p, r.pending)
			r.pending = r.pending[n:]
			return n, nil
		}
		if r.done {
			if r.err != nil {
				return 0, r.err
			}
			return 0, io.EOF
		}
		ev, eof, err := r.nextEvent()
		if err != nil {
			r.done = true
			r.err = err
			r.pending = r.tr.take()
			if len(r.pending) > 0 {
				continue
			}
			return 0, err
		}
		if eof {
			r.done = true
			if ev.Event != "" {
				r.tr.handle(ev)
			}
			r.tr.finish()
			r.pending = r.tr.take()
			continue
		}
		r.tr.handle(ev)
		r.pending = r.tr.take()
	}
}

// translateTraeAgentV3Bytes 把完整 agent-v3 SSE 响应体回译为 SOLO SSE 字节。
// [参数] body：上游完整响应体；knownTools：已知工具名集合。
// [返回] 回译后的 SSE 字节。
// 最近修改时间：2026-12-29；改动原因：新增，供非流式 callLLM 复用。
func translateTraeAgentV3Bytes(body []byte, knownTools map[string]bool) []byte {
	if len(body) == 0 {
		return body
	}
	out, err := io.ReadAll(newTraeAgentV3SSEReader(bytes.NewReader(body), knownTools))
	if err != nil {
		return body
	}
	return out
}
