package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"
)

// imagePlaceholder 是折叠提示词里代替图片的占位说明。
const imagePlaceholder = "[图片内容]"

// 本文件实现 OpenAI 请求与响应格式的互转。
//
// 上游是网页聊天客户端而非补全 API，所以转换不是一一对应的：
//   - 它不能接受 system prompt 的独立优先级，也不能重放调用方的多轮对话；
//   - 会话历史归上游所有，因此多轮 OpenAI 请求会被折叠成一段提示词；
//   - 它不返回真实 usage，只能估算。

// chatMessage 是 OpenAI 请求中的一条消息。
type chatMessage struct {
	// Role 是消息角色。
	Role string `json:"role"`
	// Content 是消息内容，可能是字符串或多模态数组。
	Content json.RawMessage `json:"content"`
	// ReasoningContent 是部分客户端回传的思考内容，仅用于拼接上下文。
	ReasoningContent string `json:"reasoning_content,omitempty"`
	// ToolCalls 是助手消息里发起的工具调用原文。
	//
	// 这类消息没有正文，内容是函数名与参数。折叠提示词时必须把它写进对话记录，
	// 否则模型不记得自己调用过工具，下一轮会重复调用同一个工具。
	ToolCalls json.RawMessage `json:"tool_calls,omitempty"`
}

// text 取出消息的纯文本部分。
//
// 多模态消息里的图片以占位说明代替，避免图片内容被悄悄丢掉让调用方以为图片没被看到。
// [参数] 无。
// [返回] 文本内容。
// 最近修改时间：2026-12-21 10:40:00；改动原因：图片输入已接入附件块，占位文案改为中性说明。
func (m *chatMessage) text() string {
	if len(m.Content) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(m.Content, &plain) == nil {
		return plain
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			if strings.TrimSpace(p.Text) != "" {
				out = append(out, p.Text)
			}
		case "image_url", "input_image", "image":
			out = append(out, imagePlaceholder)
		}
	}
	return strings.Join(out, "\n")
}

// toolCallsText 把助手发起的工具调用折成记录文本。
//
// 上游没有工具协议，调用记录只能以文本呈现。参数可能是 JSON 字符串（chat 形态）
// 或 JSON 对象（部分客户端），两种都还原成同一个可读形态。
// [参数] 无。
// [返回] 调用记录文本；没有调用或无法解析时返回空串。
// 最近修改时间：2026-12-15 00:20:00；改动原因：新增，工具调用记录折叠。
func (m *chatMessage) toolCallsText() string {
	if len(m.ToolCalls) == 0 {
		return ""
	}
	var items []struct {
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(m.ToolCalls, &items) != nil {
		return ""
	}
	var out []string
	for _, item := range items {
		name := strings.TrimSpace(item.Function.Name)
		if name == "" {
			continue
		}
		args := strings.TrimSpace(rawString(item.Function.Arguments))
		if args == "" {
			args = strings.TrimSpace(string(compactRaw(item.Function.Arguments)))
		}
		if args == "" || args == "null" {
			args = "{}"
		}
		out = append(out, "调用工具 "+name+"("+args+")")
	}
	return strings.Join(out, "\n")
}

// promptTurn 是折叠后对话记录里的一条发言。
type promptTurn struct {
	// role 是渲染前缀：assistant 写「助手：」，其余写「用户：」。
	role string
	// text 是发言正文（工具返回已带「工具返回：」前缀）。
	text string
	// tool 表示这条来自 role=tool 的工具返回，裁剪时优先瘦身。
	tool bool
}

// buildPrompt 把 OpenAI 消息列表折叠成一段上游提示词（不预留追加段预算）。
//
// 单条用户消息是最常见形态，直接原样返回，不做任何包装；存在 system 或多轮
// 历史时才加标注，让模型仍能分辨谁说了什么。长度超过上游上限时按消息边界裁剪。
// [参数] raw: OpenAI messages 数组。
// [返回] 提示词与错误。
// 最近修改时间：2026-12-15 23:05:00；改动原因：超长提示词改为按消息边界裁剪，避免固定头尾硬切删掉中段历史。
func buildPrompt(raw json.RawMessage) (string, error) {
	return buildPromptWithReserve(raw, 0)
}

// countUserTurns 统计 OpenAI 消息序列里的用户轮次。
//
// 「用户轮次」的定义：role=user 的消息，加上 role=tool 的工具返回。
// 工具返回计入的理由：工具返回是本轮请求的一部分，上游按用户发言接收它；
// 不计入会让锚点的已发送轮次少于上游实际收到的内容，下一轮的增量切片就会
// 漏掉工具返回，上游看到的上下文与客户端预期不一致。
//
// assistant 发言不计入：它是上一轮的模型输出，不是本轮要发的输入。
//
// [参数] raw: OpenAI messages 数组原文。
// [返回] 用户轮次数量。
// 最近修改时间：2026-12-17 04:30:00；改动原因：新增，折叠前用户轮次计数。
func countUserTurns(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var msgs []chatMessage
	if errUnmarshal := json.Unmarshal(raw, &msgs); errUnmarshal != nil {
		return 0
	}
	turns := 0
	for _, m := range msgs {
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "user", "tool":
			turns++
		}
	}
	return turns
}

// sliceMessagesAfter 返回 raw 中编号大于 after 的用户轮次部分。
//
// 切片按「用户轮次序号」推进，不按消息条数：assistant 发言属于上一轮输出，
// 它的位置由所属轮次决定。实现上从尾部倒着数用户轮次，保留 after 之后的全部消息
// （含夹在其中的 assistant 发言与工具调用记录），这样客户端发来的完整历史在
// 尾部仍然保留，模型能看到「上一轮我说了什么」。
//
// after 大于等于当前用户轮次时返回原始内容：没有新增轮次就不该切片。
//
// [参数] raw: OpenAI messages 数组原文；after: 已经发过的用户轮次数量。
// [返回] 切片后的 messages 数组原文；未发生切片时原样返回 raw。
// 最近修改时间：2026-12-17 04:30:00；改动原因：新增，增量切片。
func sliceMessagesAfter(raw json.RawMessage, after int) json.RawMessage {
	if len(raw) == 0 || after <= 0 {
		return raw
	}
	var msgs []chatMessage
	if errUnmarshal := json.Unmarshal(raw, &msgs); errUnmarshal != nil {
		return raw
	}

	// 1. 从头部数用户轮次，定位第 after+1 轮的位置。
	//
	// 定位的是「下一个未发送的轮次」而不是「最后一个已发送的轮次」：已发送轮次
	// 之后还夹着上一轮的助手发言与工具返回记录，那些内容上游已经看到过，
	// 再发一次只是浪费额度；但新轮次本身必须完整带上。
	seen := 0
	cut := -1
	for i := range msgs {
		switch strings.ToLower(strings.TrimSpace(msgs[i].Role)) {
		case "user", "tool":
			seen++
			if seen == after+1 {
				cut = i
				break
			}
		}
		if cut >= 0 {
			break
		}
	}

	// 2. 没有新增轮次：不切片，宁可重复历史也不能丢上下文。
	if cut < 0 {
		return raw
	}

	// 3. 切点正好落在工具返回上时，往前带上那条助手工具调用记录。
	//
	// 工具返回单独出现是残缺的：模型看到「工具返回：文件内容」却不知道这是哪个
	// 工具的返回。带上调用记录才能对上号，多发一条记录只是多几个字符，
	// 丢掉它则会让模型以为自己从没调用过工具。
	if cut > 0 && strings.EqualFold(strings.TrimSpace(msgs[cut].Role), "tool") &&
		strings.EqualFold(strings.TrimSpace(msgs[cut-1].Role), "assistant") {
		cut--
	}

	// 4. 从 cut 开始截取：这之前的用户轮次已经发给上游，不重复发。
	//
	// 保留其后的全部消息而不只是用户轮次：夹在中间的助手发言与工具调用记录是
	// 上一轮的真实轨迹，丢掉它们会让模型以为自己从没调用过工具。
	sliced := msgs[cut:]
	out, errMarshal := json.Marshal(sliced)
	if errMarshal != nil {
		return raw
	}
	return out
}

// buildPromptWithReserve 折叠提示词，并为调用方后续追加的固定段预留字符预算。
//
// 上游 /chat/completion 对 text_block.text 的字符硬上限是 promptCharLimit；
// 调用方会在本函数返回值末尾继续拼接工具规则、视频参数要求与纠正重试指令，
// 因此预留给它们 reserve 个字符，保证拼接后的完整提示词仍不超过上限。
// [参数] raw: OpenAI messages 数组；reserve: 后续追加段的字符数预留。
// [返回] 不超过 promptCharLimit-reserve 个字符的提示词与错误。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，把工具规则等尾部固定段纳入超长裁剪预算。
func buildPromptWithReserve(raw json.RawMessage, reserve int) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var msgs []chatMessage
	if errUnmarshal := json.Unmarshal(raw, &msgs); errUnmarshal != nil {
		return "", fmt.Errorf("解析 messages 失败：%w", errUnmarshal)
	}

	var system []string
	var turns []promptTurn
	for _, m := range msgs {
		// 1. 正文与工具调用分别取：助手发起调用的那条消息本身没有正文。
		text := strings.TrimSpace(m.text())
		calls := strings.TrimSpace(m.toolCallsText())
		if text == "" && calls == "" {
			continue
		}
		// 2. 按角色归类，工具调用记录与正文合并在同一条助手发言里。
		switch strings.ToLower(m.Role) {
		case "system", "developer":
			if text != "" {
				system = append(system, text)
			}
		case "assistant":
			merged := text
			if calls != "" {
				if merged == "" {
					merged = calls
				} else {
					merged = merged + "\n" + calls
				}
			}
			turns = append(turns, promptTurn{role: "assistant", text: merged})
		case "tool":
			// 上游没有工具协议，工具输出只能作为上下文文本呈现。
			if text != "" {
				turns = append(turns, promptTurn{role: "user", text: "工具返回：\n" + text, tool: true})
			}
		default:
			if text != "" {
				turns = append(turns, promptTurn{role: "user", text: text})
			}
		}
	}

	// 3. 先按既有格式渲染完整提示词；未超预算时原样返回，行为与历史版本一致。
	full := renderPrompt(system, turns)
	budget := promptCharLimit - reserve
	if budget <= 0 {
		// 预留段本身已超上限属极端配置，仍以总上限裁剪，最终由 clampPrompt 兜底。
		budget = promptCharLimit
	}
	if utf8.RuneCountInString(full) <= budget {
		return full, nil
	}
	return trimPromptMessages(system, turns, full, budget), nil
}

// renderPrompt 按既有格式渲染系统指令与对话记录（无省略标记）。
// [参数] system: 系统指令段列表；turns: 对话发言列表。
// [返回] 折叠后的提示词。
// 最近修改时间：2026-12-15 23:05:00；改动原因：从 buildPrompt 抽出，供裁剪前后的渲染共用。
func renderPrompt(system []string, turns []promptTurn) string {
	return renderPromptWithOmit(system, turns, 0, 0)
}

// renderPromptWithOmit 渲染系统指令与对话记录，可在对话记录开头插入历史省略标记。
//
// 单条用户消息且无系统指令时直接返回原文（不包装），与原 buildPrompt 语义一致。
// [参数] system: 系统指令段列表；turns: 保留的对话发言；omittedTurns: 被省略的较早消息条数；
// omittedChars: 被省略消息的字符数。
// [返回] 折叠后的提示词。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，裁剪后需要显式标出被省略的较早消息。
func renderPromptWithOmit(system []string, turns []promptTurn, omittedTurns, omittedChars int) string {
	if omittedTurns == 0 && len(system) == 0 && len(turns) == 1 && turns[0].role == "user" {
		return turns[0].text
	}

	var b strings.Builder
	if len(system) > 0 {
		b.WriteString("【系统指令】\n")
		b.WriteString(strings.Join(system, "\n\n"))
		b.WriteString("\n\n")
	}
	if len(turns) > 1 || len(system) > 0 || omittedTurns > 0 {
		b.WriteString("【对话记录】\n")
		if omittedTurns > 0 {
			b.WriteString(fmt.Sprintf("…[上下文过长，已省略最早 %d 条对话消息（约 %d 字符）]…\n", omittedTurns, omittedChars))
			b.WriteString(promptOmitConstraint)
		}
	}
	for _, t := range turns {
		if t.role == "assistant" {
			b.WriteString("助手：")
		} else {
			b.WriteString("用户：")
		}
		b.WriteString(t.text)
		b.WriteString("\n")
	}

	out := strings.TrimSpace(b.String())
	if out == "" && len(turns) > 0 {
		return turns[len(turns)-1].text
	}
	return out
}

// promptUnit 是裁剪时可整体丢弃的一组消息：助手工具调用与其后的工具返回成组。
type promptUnit []promptTurn

// promptTurnPrefixLen 是「用户：」或「助手：」前缀的字符数。
const promptTurnPrefixLen = 3

// promptTurnChars 返回一条发言渲染后的字符数（前缀 + 正文 + 换行）。
// [参数] t: 对话发言。
// [返回] 渲染字符数。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，预算累计需要按渲染长度计算。
func promptTurnChars(t promptTurn) int {
	return promptTurnPrefixLen + utf8.RuneCountInString(t.text) + 1
}

// promptTotalChars 统计一组发言的正文总字符数。
// [参数] turns: 对话发言列表。
// [返回] 正文字符数之和。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，用于统计省略标记中的约数。
func promptTotalChars(turns []promptTurn) int {
	total := 0
	for _, t := range turns {
		total += utf8.RuneCountInString(t.text)
	}
	return total
}

// groupPromptUnits 把发言划分成可整组丢弃的单位。
//
// 助手调用与其后的连续工具返回视为一组：只丢调用记录或只丢返回都会让模型误解上下文。
// 其余发言（用户消息、无工具跟随的助手正文、孤立工具返回）各自成组。
// [参数] turns: 对话发言列表。
// [返回] 按时间顺序排列的分组。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，按消息边界从最旧整组开始丢弃。
func groupPromptUnits(turns []promptTurn) []promptUnit {
	var units []promptUnit
	for i := 0; i < len(turns); {
		unit := promptUnit{turns[i]}
		i++
		if unit[0].role == "assistant" {
			for i < len(turns) && turns[i].tool {
				unit = append(unit, turns[i])
				i++
			}
		}
		units = append(units, unit)
	}
	return units
}

// promptUnitChars 返回一个分组渲染后的字符数。
// [参数] unit: 消息分组。
// [返回] 渲染字符数。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，丢弃循环按渲染长度累计预算。
func promptUnitChars(unit promptUnit) int {
	total := 0
	for _, t := range unit {
		total += promptTurnChars(t)
	}
	return total
}

// flattenPromptUnits 把分组列表按顺序展开回发言列表。
// [参数] units: 消息分组列表。
// [返回] 发言列表。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，渲染前合并保留分组。
func flattenPromptUnits(units []promptUnit) []promptTurn {
	var turns []promptTurn
	for _, unit := range units {
		turns = append(turns, unit...)
	}
	return turns
}

// promptOverheadLen 返回系统指令段与对话记录标题的固定字符开销。
// [参数] hasSystem: 是否存在系统指令段；system: 系统指令段列表。
// [返回] 固定开销字符数。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，裁剪预算需要扣除对话记录之外的固定包装。
func promptOverheadLen(hasSystem bool, system []string) int {
	overhead := utf8.RuneCountInString("【对话记录】\n")
	if hasSystem {
		overhead += utf8.RuneCountInString("【系统指令】\n")
		overhead += utf8.RuneCountInString(strings.Join(system, "\n\n"))
		overhead += utf8.RuneCountInString("\n\n")
	}
	return overhead
}

// promptOmitReserveLen 返回省略标记与约束句的字符开销。
// [参数] turnCount: 省略消息条数；charCount: 省略字符数。
// [返回] 开销字符数。
// 最近修改时间：2026-12-15 23:00:00；改动原因：新增，裁剪时需要为显式省略文案预留空间。
func promptOmitReserveLen(turnCount, charCount int) int {
	line := fmt.Sprintf("…[上下文过长，已省略最早 %d 条对话消息（约 %d 字符）]…\n", turnCount, charCount)
	return utf8.RuneCountInString(line) + utf8.RuneCountInString(promptOmitConstraint)
}

// logPromptTrim 打印消息级裁剪日志，便于生产观测触发频率与省略量。
// [参数] before: 裁剪前字符数；out: 裁剪结果；omittedTurns: 丢弃的消息条数；omittedChars: 丢弃的字符数。
// [返回] 无。
// 最近修改时间：2026-12-15 23:00:00；改动原因：新增，对照真实流量确认裁剪行为。
func logPromptTrim(before int, out string, omittedTurns, omittedChars int) {
	log.Printf("[doubao] prompt trimmed to budget: %d chars -> %d chars (dropped %d turns, %d chars)",
		before, utf8.RuneCountInString(out), omittedTurns, omittedChars)
}

// trimPromptMessages 在总字符超预算时按消息边界裁剪提示词。
//
// 策略优先级：系统指令独立控长 → 工具返回逐条瘦身 → 从最旧整组消息丢弃 →
// 最新一组仍超时再缩其内部较早发言或截断最后一条自身；全程不把一条普通消息拦腰切断。
// [参数] system: 系统指令段列表；turns: 对话发言列表；full: 裁剪前的完整渲染结果；budget: 字符预算。
// [返回] 不超过 budget 个字符的提示词。
// 最近修改时间：2026-12-15 23:05:00；改动原因：新增，替代固定头尾硬切的中段裁剪。
func trimPromptMessages(system []string, turns []promptTurn, full string, budget int) string {
	origLen := utf8.RuneCountInString(full)

	// 1. 系统指令段独立控长：优先完整保留，自身超上限时才在段内截断并留标记。
	sysText := strings.Join(system, "\n\n")
	sysCap := promptSystemMaxChars
	if half := budget / 2; sysCap > half {
		sysCap = half
	}
	if sysCap > 0 && utf8.RuneCountInString(sysText) > sysCap {
		sysText = clipMiddle(sysText, sysCap, "\n…[系统指令过长，已省略中间 %d 字符]…\n")
	}
	var sysParts []string
	if sysText != "" {
		sysParts = []string{sysText}
	}

	// 2. 单条用户消息（含单条工具返回）无系统指令包装，只能截断这一条自身。
	if len(sysParts) == 0 && len(turns) == 1 && turns[0].role == "user" {
		out := clipMiddle(turns[0].text, budget, "\n…[上下文过长，已省略中间 %d 字符]…\n")
		logPromptTrim(origLen, out, 0, 0)
		return out
	}

	// 3. 工具返回逐条瘦身，保留全部轮次的调用与返回骨架。
	trimmed := make([]promptTurn, len(turns))
	copy(trimmed, turns)
	for i := range trimmed {
		if !trimmed[i].tool {
			continue
		}
		if utf8.RuneCountInString(trimmed[i].text) > toolReturnCharLimit {
			trimmed[i].text = clipMiddle(trimmed[i].text, toolReturnCharLimit, "\n…[工具返回过长，已省略中间 %d 字符]…\n")
		}
	}
	if fitted := renderPromptWithOmit(sysParts, trimmed, 0, 0); utf8.RuneCountInString(fitted) <= budget {
		logPromptTrim(origLen, fitted, 0, 0)
		return fitted
	}

	// 4. 仍超限：按组从最旧开始丢弃，始终保留最后一组。
	units := groupPromptUnits(trimmed)
	if len(units) == 0 {
		out := renderPromptWithOmit(sysParts, nil, 0, 0)
		if utf8.RuneCountInString(out) > budget {
			out = clipMiddle(out, budget, "\n…[上下文过长，已省略中间 %d 字符]…\n")
		}
		logPromptTrim(origLen, out, 0, 0)
		return out
	}
	overhead := promptOverheadLen(len(sysParts) > 0, sysParts)
	avail := budget - overhead - promptOmitReserveLen(len(trimmed), promptTotalChars(trimmed))
	kept := len(units)
	used := 0
	for i := len(units) - 1; i >= 0; i-- {
		size := promptUnitChars(units[i])
		if i < len(units)-1 && used+size > avail {
			break
		}
		used += size
		kept = i
	}
	omittedTurns, omittedChars := 0, 0
	for i := 0; i < kept; i++ {
		omittedTurns += len(units[i])
		omittedChars += promptTotalChars(units[i])
	}
	keptTurns := flattenPromptUnits(units[kept:])
	out := renderPromptWithOmit(sysParts, keptTurns, omittedTurns, omittedChars)

	// 5. 最新一组自身仍超预算：从该组最旧的发言开始继续丢弃。
	for utf8.RuneCountInString(out) > budget && len(keptTurns) > 1 {
		omittedTurns++
		omittedChars += utf8.RuneCountInString(keptTurns[0].text)
		keptTurns = keptTurns[1:]
		out = renderPromptWithOmit(sysParts, keptTurns, omittedTurns, omittedChars)
	}
	// 6. 只剩最后一条仍超预算时只截断该条正文。
	if utf8.RuneCountInString(out) > budget && len(keptTurns) == 1 {
		overheadNow := promptOverheadLen(len(sysParts) > 0, sysParts)
		if omittedTurns > 0 {
			overheadNow += promptOmitReserveLen(omittedTurns, omittedChars)
		}
		limit := budget - overheadNow - promptTurnPrefixLen - 1
		if limit < 0 {
			limit = 0
		}
		last := keptTurns[0]
		last.text = clipMiddle(last.text, limit, "\n…[内容过长，已省略中间 %d 字符]…\n")
		keptTurns = []promptTurn{last}
		out = renderPromptWithOmit(sysParts, keptTurns, omittedTurns, omittedChars)
	}
	// 7. 极端兜底：数字位数等导致仍越界时直接截到预算以内。
	if utf8.RuneCountInString(out) > budget {
		out = clipMiddle(out, budget, "\n…[上下文过长，已省略中间 %d 字符]…\n")
	}
	logPromptTrim(origLen, out, omittedTurns, omittedChars)
	return out
}

// buildChatCompletion 构造非流式的 OpenAI 响应对象。
// [参数] model: 客户端请求的模型名；text: 回复正文；reasoning: 思考内容；
// conversationID: 上游会话 id；prompt: 原始提示词（用于估算用量）。
// [返回] 响应对象。
// 最近修改时间：2026-10-17；改动原因：新增，非流式响应构造。
func buildChatCompletion(model, text, reasoning, conversationID, prompt string) map[string]any {
	message := map[string]any{
		"role":    "assistant",
		"content": text,
	}
	// 思考内容用客户端已认识的字段名；为空时省略，让普通回复与非思考模型一致。
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	return map[string]any{
		"id":      "chatcmpl-" + randomUUID(),
		"object":  "chat.completion",
		"created": nowMillis() / 1000,
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": "stop",
		}},
		// 会话 id 作为扩展字段暴露，客户端可用它续接同一会话；不认识的客户端会忽略。
		"conversation_id": conversationID,
		"usage":           estimateUsage(prompt, text),
	}
}

// streamChunk 构造一个流式 OpenAI chunk。
// [参数] model: 模型名；conversationID: 上游会话 id；delta: 增量内容；
// finishReason: 结束原因，空表示未结束。
// [返回] chunk 对象。
// 最近修改时间：2026-10-17；改动原因：新增，流式帧构造。
func streamChunk(model, conversationID string, delta map[string]any, finishReason string) map[string]any {
	choice := map[string]any{
		"index": 0,
		"delta": delta,
	}
	if finishReason == "" {
		choice["finish_reason"] = nil
	} else {
		choice["finish_reason"] = finishReason
	}
	return map[string]any{
		"id":              "chatcmpl-" + randomUUID(),
		"object":          "chat.completion.chunk",
		"created":         nowMillis() / 1000,
		"model":           model,
		"choices":         []map[string]any{choice},
		"conversation_id": conversationID,
	}
}

// attachResumePoint 把会话续接点挂到响应上。
//
// 视频生成本身是两段式：首轮只给参数确认，客户端必须带上这三个字段再发一次才会
// 真正开跑。字段名与请求侧的入参同名，客户端原样回传即可续接；非视频请求用不上，
// 多出的字段会被不认识的客户端忽略。
// [参数] resp: 响应对象；resume: 续接点。
// 三个字段逐个判空写：上游只给会话 id 时，写出空串的 section_id 反而让人
// 以为拿到了完整续接点。
// [返回] 无。
// 最近修改时间：2026-11-17 22:48:00；改动原因：改为逐字段写，半残续接点只回有值的字段。
func attachResumePoint(resp map[string]any, resume resumePoint) {
	if len(resp) == 0 || resume.isZero() {
		return
	}
	// 逐字段写：上游某些路径只给会话 id 不给分节 id，硬写空串会让客户端以为
	// 「续接点齐了但值不对」，缺哪个字段一眼就能看出来。
	if strings.TrimSpace(resume.ConversationID) != "" {
		resp["conversation_id"] = resume.ConversationID
	}
	if strings.TrimSpace(resume.SectionID) != "" {
		resp["section_id"] = resume.SectionID
	}
	if resume.MessageIndex > 0 {
		resp["message_index"] = resume.MessageIndex
	}
}

// estimateUsage 估算 token 用量。
//
// 上游不返回真实用量，这里按字符特征估算：CJK 约 1 字 1 token，
// 拉丁文约 4 字符 1 token。结果标记 estimated，便于消费方与实测值区分。
// [参数] prompt: 提示词；completion: 回复正文。
// [返回] usage 对象。
// 最近修改时间：2026-10-17；改动原因：新增，用量估算。
func estimateUsage(prompt, completion string) map[string]any {
	p := estimateTokens(prompt)
	c := estimateTokens(completion)
	return map[string]any{
		"prompt_tokens":     p,
		"completion_tokens": c,
		"total_tokens":      p + c,
		"estimated":         true,
	}
}

// estimateTokens 估算一段文本的 token 数。
// [参数] s: 文本。
// [返回] 估算 token 数。
// 最近修改时间：2026-10-17；改动原因：新增，单段估算。
func estimateTokens(s string) int {
	var cjk, other int
	for _, r := range s {
		if r >= 0x2E80 {
			cjk++
		} else {
			other++
		}
	}
	// 至少给 1，避免空串返回 0 让消费方误以为字段缺失。
	if cjk+other == 0 {
		return 0
	}
	return cjk + (other+3)/4
}

// splitReasoning 把内联在正文里的思考块拆出来。
//
// 上游有时把思考内容以 <think>…</think> 内联在回答前；OpenAI 客户端期望
// content 只有答案，因此这里分离。未闭合标签说明流被截断，其后内容全算思考。
// [参数] text: 上游回复原文。
// [返回] 可见答案与思考内容。
// 最近修改时间：2026-10-17；改动原因：新增，思考内容分流。
func splitReasoning(text string) (answer string, reasoning string) {
	if !strings.Contains(text, "<think") {
		return text, ""
	}

	var collected []string
	rest := text
	for {
		start := strings.Index(rest, "<think")
		if start < 0 {
			break
		}
		end := strings.Index(rest[start:], "</think")
		if end < 0 {
			break
		}
		end += start
		inner := rest[start:end]
		if open := strings.Index(inner, ">"); open >= 0 {
			inner = inner[open+1:]
		}
		if inner = strings.TrimSpace(inner); inner != "" {
			collected = append(collected, inner)
		}
		rest = rest[:start] + rest[end+len("</think"):]
		if idx := strings.Index(rest, ">"); idx >= 0 && strings.HasPrefix(strings.TrimSpace(rest), ">") {
			rest = rest[idx+1:]
		}
	}

	answer = strings.TrimSpace(rest)
	// 未闭合标签：其后全部算思考，没有可见答案。
	if idx := strings.Index(answer, "<think"); idx >= 0 {
		tail := answer[idx:]
		if open := strings.Index(tail, ">"); open >= 0 {
			tail = tail[open+1:]
		}
		if tail = strings.TrimSpace(tail); tail != "" {
			collected = append(collected, tail)
		}
		answer = strings.TrimSpace(answer[:idx])
	}
	return answer, strings.Join(collected, "\n\n")
}

// randomUUID 生成 UUID v4 字符串。
// [参数] 无。
// [返回] 标准 UUID v4 文本；随机源失败时返回全零 UUID。
// 最近修改时间：2027-01-01 20:15:00；改动原因：从已删除的旧协议文件迁入响应标识生成函数。
func randomUUID() string {
	var b [16]byte
	if _, errRead := rand.Read(b[:]); errRead != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// nowMillis 返回当前 Unix 毫秒时间戳。
// [参数] 无。
// [返回] 毫秒时间戳。
// 最近修改时间：2027-01-01 20:15:00；改动原因：从已删除的旧完成模块迁入响应时间戳函数。
func nowMillis() int64 {
	return time.Now().UnixMilli()
}

// rawString 取出 JSON 字符串原文。
// [参数] raw: 字段原文。
// [返回] 字符串值；非字符串返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：从已删除命令行工具桥模块迁入公共辅助。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：从已删除命令行工具桥模块迁入公共辅助。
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
