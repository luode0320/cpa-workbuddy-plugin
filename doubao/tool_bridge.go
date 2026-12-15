package main

import (
	"bytes"
	"encoding/json"
	"strings"
)

// 本文件实现工具调用桥接。
//
// 背景：豆包网页端协议没有原生 Function Calling，客户端（Codex 系的
// /v1/responses、OpenAI 的 /v1/chat/completions）带来的 tools 过去被整体忽略。
// 在 agent 客户端里，模型不返回 tool_call 等于「本轮任务已经答完」，于是每次
// 问到需要动手的请求，回复一次就被判定收尾，整段对话无法继续。
//
// 桥接做法：把工具清单与调用格式写进提示词，让模型用固定围栏块表达调用意图，
// 插件再把围栏块翻成标准 OpenAI tool_calls / Responses function_call 帧。

// toolCallFence 是工具调用块的语言标记。
const toolCallFence = "tool_call"

// toolStreamHoldLimit 是流式判定期的最大持有字节数。
//
// 超过这个量还没出现闭合围栏，说明模型只是在正常写字（比如正文开头恰好用了
// 行内代码），必须立刻放行，不能为了等工具块把首字延迟无限拖下去。
const toolStreamHoldLimit = 4096

// toolCallSpec 是客户端声明的一个可用工具。
type toolCallSpec struct {
	// Name 是工具名，模型必须原样回填。
	Name string
	// Description 是工具用途说明。
	Description string
	// Parameters 是参数的 JSON Schema 原文。
	Parameters json.RawMessage
}

// toolCall 是模型请求执行的一次工具调用。
type toolCall struct {
	// Name 是工具名。
	Name string
	// Arguments 是调用参数（JSON 对象原文）。
	Arguments json.RawMessage
}

// toolCallEnvelope 是围栏块里的调用对象。
//
// OpenAI 与部分模型会把参数写成 arguments，也有写成 parameters 的，两种都收。
type toolCallEnvelope struct {
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Parameters json.RawMessage `json:"parameters"`
}

// parseToolSpecs 从 OpenAI 形态请求的 tools 字段解析工具清单。
//
// 兼容两种形态：chat.completions 的 {"type":"function","function":{...}} 与
// Responses 的扁平 {"type":"function","name":...}。翻译器把 Responses 请求
// 归一成 chat 形态，但两种写法都保留，避免翻译差异导致丢工具。
// [参数] raw: tools 字段原文。
// [返回] 工具清单；无法解析时返回 nil。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，工具调用桥接的请求侧解析。
func parseToolSpecs(raw json.RawMessage) []toolCallSpec {
	if len(raw) == 0 {
		return nil
	}
	var items []map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(raw, &items); errUnmarshal != nil {
		return nil
	}
	specs := make([]toolCallSpec, 0, len(items))
	for _, item := range items {
		if len(item) == 0 {
			continue
		}
		// 1. 内嵌 function 对象优先。
		inner := item
		if nested, ok := item["function"]; ok && len(nested) > 0 {
			var decoded map[string]json.RawMessage
			if json.Unmarshal(nested, &decoded) == nil && len(decoded) > 0 {
				inner = decoded
			}
		}
		spec := toolCallSpec{
			Name:        strings.TrimSpace(rawString(inner["name"])),
			Description: strings.TrimSpace(rawString(inner["description"])),
			Parameters:  compactRaw(inner["parameters"]),
		}
		if spec.Name == "" {
			continue
		}
		specs = append(specs, spec)
	}
	if len(specs) == 0 {
		return nil
	}
	return specs
}

// toolSpecsForRequest 解析本次请求应当启用的工具清单。
//
// 两个不启用的场景：视频形态（上游视频管线不吃工具）与 tool_choice=none
// （客户端明确要求本轮不调用）。其余情况一律按声明注入。
// [参数] chat: 客户端请求；mode: 本次生成模式。
// [返回] 工具清单；不启用时返回 nil。
// 最近修改时间：2026-12-14 21:40:00；改动原因：新增，按请求形态决定是否注入工具。
func toolSpecsForRequest(chat *chatRequest, mode generationMode) []toolCallSpec {
	if chat == nil || mode.Kind == "video" {
		return nil
	}
	if strings.TrimSpace(rawString(chat.ToolChoice)) == "none" {
		return nil
	}
	return parseToolSpecs(chat.Tools)
}

// applyToolCallsToResponse 把非流式响应改写成工具调用形态。
//
// 命中工具块时整条 choices 要被替换：message 里放 tool_calls，finish_reason 改
// tool_calls，content 只留调用块之外的正文。没命中时原样不动。
// [参数] resp: 待改写的响应对象；specs: 本次启用的工具清单；
// text: 模型回复正文；reasoning: 思考内容。
// [返回] 无。
// 最近修改时间：2026-12-14 21:40:00；改动原因：新增，非流式工具调用改写。
func applyToolCallsToResponse(resp map[string]any, specs []toolCallSpec, text, reasoning string) {
	if resp == nil || len(specs) == 0 {
		return
	}
	calls, rest := parseToolCalls(text)
	if len(calls) == 0 {
		return
	}
	message, finishReason := buildToolCallMessage(calls, rest)
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	resp["choices"] = []map[string]any{{
		"index":         0,
		"message":       message,
		"finish_reason": finishReason,
	}}
}

// rawString 取出 JSON 字符串原文。
// [参数] raw: 字段原文。
// [返回] 字符串值；非字符串返回空串。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，字段取值。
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
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，注入提示词前压缩。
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

// toolPromptSection 生成注入提示词的工具协议说明。
// [参数] specs: 工具清单。
// [返回] 追加到提示词末尾的说明文本；清单为空时返回空串。
// 最近修改时间：2026-12-15 00:20:00；改动原因：补「已有工具结果必须作答」规则，避免多轮重复调用。
func toolPromptSection(specs []toolCallSpec) string {
	if len(specs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【工具调用规则】\n")
	b.WriteString("你不能直接访问文件、网络或运行环境，下列工具是你唯一的执行手段。\n")
	for _, spec := range specs {
		b.WriteString("- ")
		b.WriteString(spec.Name)
		if spec.Description != "" {
			b.WriteString("：")
			b.WriteString(spec.Description)
		}
		if len(spec.Parameters) > 0 {
			b.WriteString("\n  参数 JSON Schema：")
			b.WriteString(string(spec.Parameters))
		}
		b.WriteString("\n")
	}
	b.WriteString("判断规则：\n")
	b.WriteString("1. 只要任务涉及读取文件、执行命令、检索代码或修改文件，就必须调用工具。\n")
	b.WriteString("2. 禁止猜测、编造或声称已经执行过工具，也不要描述并不存在的执行结果。\n")
	b.WriteString("3. 调用工具时只输出一个代码块，块外不要写任何文字，格式严格如下（块内必须是严格 JSON：键与字符串一律用双引号，不要注释、不要尾随逗号）：\n")
	b.WriteString("```" + toolCallFence + "\n")
	b.WriteString("{\"name\": \"工具名\", \"arguments\": {参数对象}}\n")
	b.WriteString("```\n")
	b.WriteString("4. 需要同时调用多个工具时，连续输出多个这样的代码块。\n")
	b.WriteString("5. 只有完全不需要工具的信息性问题，才直接用正文回答。\n")
	b.WriteString("6. 若【对话记录】里已经出现「工具返回：」内容，说明该工具已经执行完毕，必须直接基于它的结果作答，禁止重复调用同一个工具。\n")
	b.WriteString("7. 你自带的联网、搜索、代码执行或沙箱能力一律不得代替上面的工具：凡是需要真实文件内容、真实命令输出，只能通过上面的工具获取。\n")
	b.WriteString("8. 在还没有出现「工具返回：」之前，正文里禁止出现任何具体文件内容、主机名、命令输出或执行结论，这些结果只能来自工具返回。\n")
	return b.String()
}

// parseToolCalls 从模型回复里解析工具调用。
//
// 不能再用正则去框 JSON：模型经常把含 "{@code ```}" 或大段代码的参数塞进
// arguments，惰性匹配会在错的右花括号处收口，导致整块解不出来、最后当正文漏给
// 客户端（客户端看到一段调用文本、没有 tool_calls，回合就此结束）。改为先定位
// 围栏，再用 json.Decoder 精确量出这一个 JSON 值的边界，字符串里的花括号与反引号
// 都不再影响判定。
// [参数] text: 模型回复正文。
// [返回] 解析出的调用列表与去掉调用块后的剩余正文。
// 最近修改时间：2026-12-15 22:55:00；改动原因：改为结构化边界扫描，修复参数内含围栏时整块漏成正文。
func parseToolCalls(text string) ([]toolCall, string) {
	if strings.TrimSpace(text) == "" {
		return nil, text
	}
	calls, rest, matched := scanToolBlocks(text)
	if matched {
		return calls, strings.TrimSpace(rest)
	}
	// 没有围栏时接受「整段就是一个调用对象」的写法。
	if call, ok := decodeToolCall(strings.TrimSpace(text)); ok {
		return []toolCall{call}, ""
	}
	return nil, text
}

// scanToolBlocks 逐个扫出围栏形式的调用块。
//
// 扫到围栏但结构不是调用块时只跳过这一个围栏，后面的正文与块继续参与判定，
// 避免一个普通代码块把整段后续调用一起废掉。
// [参数] text: 模型回复正文。
// [返回] 调用列表、块外正文、是否至少命中一个块。
// 最近修改时间：2026-12-15 22:55:00；改动原因：新增，替代正则匹配。
func scanToolBlocks(text string) ([]toolCall, string, bool) {
	var calls []toolCall
	var rest strings.Builder
	lastEnd := 0
	search := 0
	matched := false
	for search < len(text) {
		rel := strings.Index(text[search:], toolFenceMarker)
		if rel < 0 {
			break
		}
		open := search + rel
		bodyStart, okStart := toolBlockBodyStart(text, open)
		if !okStart {
			search = open + len(toolFenceMarker)
			continue
		}
		jsonEnd, blockEnd, okEnd := toolBlockBodyEnd(text, bodyStart)
		if !okEnd {
			search = open + len(toolFenceMarker)
			continue
		}
		call, okCall := decodeToolCall(text[bodyStart:jsonEnd])
		if !okCall {
			search = open + len(toolFenceMarker)
			continue
		}
		rest.WriteString(text[lastEnd:open])
		calls = append(calls, call)
		matched = true
		lastEnd = blockEnd
		search = blockEnd
	}
	if !matched {
		return nil, text, false
	}
	rest.WriteString(text[lastEnd:])
	return calls, rest.String(), true
}

// toolBlockBodyStart 定位调用块里 JSON 的起始下标。
//
// 围栏之后允许出现空白与 tool_call 标记；标记对不上说明这是普通代码块。
// [参数] text: 全文；open: 开围栏下标。
// [返回] JSON 起始下标与是否为调用块。
// 最近修改时间：2026-12-15 22:55:00；改动原因：新增，围栏标记判定与定位合一。
func toolBlockBodyStart(text string, open int) (int, bool) {
	cursor := open + len(toolFenceMarker)
	cursor += leadingSpaceLen(text[cursor:])
	if !strings.HasPrefix(text[cursor:], toolCallFence) {
		return 0, false
	}
	cursor += len(toolCallFence)
	cursor += leadingSpaceLen(text[cursor:])
	return cursor, true
}

// toolBlockBodyEnd 量出调用块的 JSON 结束位置与整块结束位置。
//
// 先用 json.Decoder 精确吃掉一个 JSON 值，再要求紧随其后（允许空白）就是闭合围栏；
// 这样参数里出现的反引号、花括号都不会被误当成块边界。两个下标必须分开返回：
// 前者用于切出 JSON 原文，后者用于跳过整块。
// [参数] text: 全文；bodyStart: JSON 起始下标。
// [返回] JSON 结束下标、整块结束下标与是否合法。
// 最近修改时间：2026-12-15 23:10:00；改动原因：修正把围栏之后的下标当成 JSON 结束导致的整体解析失败。
func toolBlockBodyEnd(text string, bodyStart int) (int, int, bool) {
	valueLen := jsonValueLen(text[bodyStart:])
	if valueLen <= 0 {
		return 0, 0, false
	}
	jsonEnd := bodyStart + valueLen
	cursor := jsonEnd
	cursor += leadingSpaceLen(text[cursor:])
	if strings.HasPrefix(text[cursor:], toolFenceMarker) {
		return jsonEnd, cursor + len(toolFenceMarker), true
	}
	// 模型偶发漏写结尾围栏（生产实测：整块只有开围栏与完整 JSON，JSON 之后直接到末尾）。
	// 只要 JSON 之后只剩空白就按未闭合调用块接受，否则整段漏成正文、客户端收不到工具调用。
	if cursor >= len(text) {
		return jsonEnd, len(text), true
	}
	return 0, 0, false
}

// jsonValueLen 返回开头那个 JSON 值占用的字节数。
// [参数] raw: 待量文本。
// [返回] 字节数；不是合法 JSON 值时返回 0。
// 最近修改时间：2026-12-15 22:55:00；改动原因：新增，按解码器偏移量取边界。
func jsonValueLen(raw string) int {
	decoder := json.NewDecoder(strings.NewReader(raw))
	var value json.RawMessage
	if errDecode := decoder.Decode(&value); errDecode != nil {
		// 模型偶发在 JSON 字符串里写非法转义（生产实测：grep 正则里的 \.），
		// 严格解码失败时改用括号平衡做宽松边界扫描，参数转义修复交给 decodeToolCall。
		return looseJSONValueLen(raw)
	}
	return int(decoder.InputOffset())
}

// looseJSONValueLen 按结构边界宽松量出开头一个 JSON 值占用的字节数。
//
// 只接受对象与数组：工具调用参数是对象，避免把普通散文里的引号或括号当成 JSON。
// 字符串内的反斜杠一律连同后一字节跳过，因此非法转义（如 \.）不影响括号匹配。
// [参数] raw: 待量文本。
// [返回] 字节数；不是对象/数组或括号不闭合时返回 0。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，模型非法转义时兜底量 JSON 边界。
func looseJSONValueLen(raw string) int {
	start := leadingSpaceLen(raw)
	if start >= len(raw) || (raw[start] != '{' && raw[start] != '[') {
		return 0
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return 0
}

// repairJSONStringEscapes 修复 JSON 字符串里的非法反斜杠转义。
//
// 把不在 JSON 合法转义集合内的「反斜杠+字符」补成双反斜杠，其余内容原样保留；
// 只在严格 json.Unmarshal 失败时走这条兜底，不影响合法 JSON。
// [参数] body: 待修复的 JSON 原文。
// [返回] 修复后的文本；无法改动时原样返回。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，模型把正则反斜杠写成单反斜杠时仍能解析调用。
func repairJSONStringEscapes(body string) string {
	var b strings.Builder
	b.Grow(len(body) + 16)
	inString := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			b.WriteByte(c)
			continue
		}
		if c == '"' {
			inString = false
			b.WriteByte(c)
			continue
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(body) {
			b.WriteByte(c)
			continue
		}
		next := body[i+1]
		if strings.IndexByte(`"\/bfnrt`, next) >= 0 {
			b.WriteByte(c)
			b.WriteByte(next)
			i++
			continue
		}
		if next == 'u' && i+5 < len(body) && isHex4(body[i+2:i+6]) {
			b.WriteString(body[i : i+6])
			i += 5
			continue
		}
		b.WriteString(`\\`)
		b.WriteByte(next)
		i++
	}
	return b.String()
}

// isHex4 判断 4 个字符是否都是十六进制数字。
// [参数] s: 待判定文本。
// [返回] 是否合法的 \u 转义载荷。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，修复转义时校验 \u 载荷。
func isHex4(s string) bool {
	if len(s) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

// leadingSpaceLen 返回开头连续空白与换行的字节数。
// [参数] raw: 待测文本。
// [返回] 空白字节数。
// 最近修改时间：2026-12-15 22:55:00；改动原因：新增，跳过围栏与 JSON 之间的空白。
func leadingSpaceLen(raw string) int {
	trimmed := strings.TrimLeft(raw, " \t\r\n")
	return len(raw) - len(trimmed)
}

// decodeToolCall 解一个工具调用对象。
// [参数] body: JSON 对象原文。
// [返回] 调用与是否有效。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，单块解析。
func decodeToolCall(body string) (toolCall, bool) {
	var envelope toolCallEnvelope
	if errUnmarshal := json.Unmarshal([]byte(body), &envelope); errUnmarshal != nil {
		// 严格解码失败时尝试修复字符串内非法转义（如 \.），修不动仍判无效。
		repaired := repairJSONStringEscapes(body)
		if repaired == body || json.Unmarshal([]byte(repaired), &envelope) != nil {
			return toolCall{}, false
		}
	}
	name := strings.TrimSpace(envelope.Name)
	if name == "" {
		return toolCall{}, false
	}
	arguments := compactRaw(envelope.Arguments)
	if len(arguments) == 0 {
		arguments = compactRaw(envelope.Parameters)
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	return toolCall{Name: name, Arguments: arguments}, true
}

// toolStreamFilter 把流式路径上的工具调用块从正文里摘出来。
//
// 关键点是「不能只看开头」：模型经常先写一句「我先看一下文件」再输出调用块。
// 早期实现一旦判定为普通正文就彻底放行，后面的调用块整段漏成正文，客户端收不到
// 工具调用，会话照样断。现在始终保留「可能是围栏前缀」的尾部，看到围栏再比对标记
// 是否为 tool_call，比对不上立刻放行，普通代码块只多等一个增量。
// 最近修改时间：2026-12-14 23:10:00；改动原因：修复正文之后出现调用块时整块漏成正文。
type toolStreamFilter struct {
	// enabled 表示本条请求带工具：只有带工具时才需要过滤，普通聊天零介入。
	enabled bool
	// held 是尚未下发的文本：正常正文最多被扣住两个字节的围栏前缀。
	held string
	// toolMode 表示已确认是工具调用块，后续增量全部扣住，收尾统一解析。
	toolMode bool
}

// toolFenceMarker 是围栏标记，单独命名避免魔法串散落。
const toolFenceMarker = "```"

// newToolStreamFilter 创建一条流的过滤器。
// [参数] enabled: 本条请求是否带工具。
// [返回] 过滤器。
// 最近修改时间：2026-12-14 23:10:00；改动原因：持有形态改为字符串。
func newToolStreamFilter(enabled bool) *toolStreamFilter {
	return &toolStreamFilter{enabled: enabled}
}

// push 处理一个正文增量。
// [参数] delta: 上游正文增量。
// [返回] 本次可以直接下发的正文；空串表示先扣住。
// 最近修改时间：2026-12-14 23:10:00；改动原因：改为逐段扫描围栏，覆盖正文之后的调用块。
func (f *toolStreamFilter) push(delta string) string {
	if f == nil || !f.enabled || delta == "" {
		return delta
	}
	f.held += delta
	if f.toolMode {
		return ""
	}
	var out strings.Builder
	for !f.toolMode {
		index := strings.Index(f.held, toolFenceMarker)
		if index < 0 {
			// 1. 没有围栏起点：放行正文，只留下可能是围栏前缀的尾部。
			keep := fencePrefixLen(f.held)
			if cut := len(f.held) - keep; cut > 0 {
				out.WriteString(f.held[:cut])
				f.held = f.held[cut:]
			}
			break
		}
		// 2. 围栏之后的内容决定它是不是调用块。
		trimmed := strings.TrimLeft(f.held[index+len(toolFenceMarker):], " \t\r\n")
		switch {
		case strings.HasPrefix(trimmed, toolCallFence):
			out.WriteString(f.held[:index])
			f.held = f.held[index:]
			f.toolMode = true
		case trimmed == "" || strings.HasPrefix(toolCallFence, trimmed):
			// 3. 标记还没收全（分片到达）或压根没到：正文先放出去，块本身扣住。
			out.WriteString(f.held[:index])
			f.held = f.held[index:]
			if len(f.held) <= toolStreamHoldLimit {
				return out.String()
			}
			// 4. 迟迟等不到标记，说明不是调用块，放行围栏继续往后找。
			out.WriteString(toolFenceMarker)
			f.held = f.held[len(toolFenceMarker):]
		default:
			// 5. 标记对不上（如 ```go）：放行围栏起点，继续往后找。
			out.WriteString(f.held[:index+len(toolFenceMarker)])
			f.held = f.held[index+len(toolFenceMarker):]
		}
	}
	return out.String()
}

// fencePrefixLen 返回尾部最长的围栏前缀长度。
// [参数] text: 待判定文本。
// [返回] 需要继续扣住的字节数，取值 0 到 2。
// 最近修改时间：2026-12-14 23:10:00；改动原因：新增，识别跨增量到达的围栏。
func fencePrefixLen(text string) int {
	for size := len(toolFenceMarker) - 1; size > 0; size-- {
		if len(text) >= size && strings.HasSuffix(text, toolFenceMarker[:size]) {
			return size
		}
	}
	return 0
}

// finish 收尾一条流。
// [参数] 无。
// [返回] 需要补发的正文与解析出的工具调用。
// 最近修改时间：2026-12-14 23:10:00；改动原因：改按字符串持有后收尾。
func (f *toolStreamFilter) finish() (string, []toolCall) {
	if f == nil || !f.enabled {
		return "", nil
	}
	held := f.held
	f.held = ""
	if !f.toolMode {
		return held, nil
	}
	calls, rest := parseToolCalls(held)
	return rest, calls
}

// toolCallIDPrefix 是生成的调用 id 前缀。
const toolCallIDPrefix = "call_"

// buildToolCallMessage 构造带工具调用的 assistant 消息内容。
// [参数] calls: 调用列表；rest: 调用块之外的正文。
// [返回] message 字段与 finish_reason。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，非流式工具响应。
func buildToolCallMessage(calls []toolCall, rest string) (map[string]any, string) {
	items := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		items = append(items, map[string]any{
			"id":   toolCallIDPrefix + randomUUID(),
			"type": "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": string(call.Arguments),
			},
		})
	}
	message := map[string]any{"role": "assistant"}
	if strings.TrimSpace(rest) != "" {
		message["content"] = rest
	} else {
		message["content"] = nil
	}
	message["tool_calls"] = items
	return message, "tool_calls"
}

// streamToolCallFrames 构造流式路径的工具调用帧。
// [参数] model: 模型名；calls: 调用列表。
// [返回] 一帧包含全部调用的增量帧；序列化失败时返回 nil。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，流式工具调用帧。
func streamToolCallFrames(model string, calls []toolCall) []byte {
	if len(calls) == 0 {
		return nil
	}
	items := make([]map[string]any, 0, len(calls))
	for index, call := range calls {
		items = append(items, map[string]any{
			"index": index,
			"id":    toolCallIDPrefix + randomUUID(),
			"type":  "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": string(call.Arguments),
			},
		})
	}
	payload, errMarshal := json.Marshal(streamChunk(model, "", map[string]any{"tool_calls": items}, ""))
	if errMarshal != nil {
		return nil
	}
	return payload
}

// streamToolStopFrame 构造工具调用的终止帧。
// [参数] model: 模型名；resume: 续接点；prompt: 本轮提示词；completion: 本轮正文。
// [返回] finish_reason=tool_calls 的终止帧。
// 最近修改时间：2026-12-14 21:20:00；改动原因：新增，工具调用收尾。
func streamToolStopFrame(model string, resume resumePoint, prompt, completion string) []byte {
	chunk := streamChunk(model, resume.ConversationID, map[string]any{}, "tool_calls")
	attachResumePoint(chunk, resume)
	chunk["usage"] = estimateUsage(prompt, completion)
	payload, errMarshal := json.Marshal(chunk)
	if errMarshal != nil {
		return nil
	}
	return payload
}
