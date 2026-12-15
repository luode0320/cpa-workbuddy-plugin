package main

import (
	"fmt"
	"log"
)

// promptCharLimit 是上游 /chat/completion 对 text_block.text 的字符数硬上限。
//
// 2026-12-15 本地直连上游实测（同账号同模型 deepseek-v4-flash、reasoning_effort=max）：
// 262,144 个 Unicode 字符成功，262,145 个即回 710020202 common invalid param；
// 与字节数无关（262,144 个 emoji 共 1,051,945 字节仍成功），与 UTF-16 码元无关；
// 把文本拆成两个 content_block 也不改变总量上限（合计 262,144 成功、262,145 失败）。
const promptCharLimit = 262144

// promptHeadChars 是裁剪时保留的头部字符数。
//
// 取 65,536（64K）是为了覆盖常见会话的系统提示词（实测本机会话系统提示 64,057 字符），
// 让裁剪优先丢弃中段历史而不是系统指令。
const promptHeadChars = 65536

// promptOmitMarker 生成中段省略标记，带上被省略的字符数。
// [参数] omitted: 被省略的字符数。
// [返回] 省略标记文本。
// 最近修改时间：2026-12-15 02:40:00；改动原因：新增，超长提示词裁剪需要可见标记。
func promptOmitMarker(omitted int) string {
	return fmt.Sprintf("\n…[上下文过长，已省略中间 %d 字符]…\n", omitted)
}

// promptSystemMaxChars 是消息级裁剪时系统指令段保留的字符上限。
//
// 取 65,536（64K）覆盖常见会话的系统提示词（实测本机会话系统提示 64,057 字符）；
// 系统指令自身超过上限时只截断该段并留标记，不再让整段固定保留挤占对话历史预算。
const promptSystemMaxChars = 65536

// toolReturnCharLimit 是消息级裁剪时单条工具返回保留的字符上限。
//
// 多轮工具历史超限时先逐条保留首尾（各约一半）并带省略标记，使每一轮的调用与返回
// 骨架都还在，避免整条工具结果被丢掉导致模型看不到关键事实。
const toolReturnCharLimit = 4000

// promptOmitConstraint 是丢弃较早对话后追加的约束句，防止模型对不可见历史编造。
const promptOmitConstraint = "（注意：更早的对话已被省略，只能依据上面可见的内容作答；不要编造或假设未显示的历史。）\n"

// clipMiddle 按字符数上限保留文本首尾，中间替换为省略标记。
//
// 裁剪以 Unicode 字符（rune）为单位，保证结果合法 UTF-8 且不超过 limit；
// markerFormat 需含一个 %d 占位符，填入被省略的字符数；预算连标记都放不下时
// 退化为只保留首部，任何情况下返回值都不超过 limit 个字符。
// [参数] text: 原文；limit: 返回文本的最大字符数；markerFormat: 省略标记格式。
// [返回] 裁剪后的文本。
// 最近修改时间：2026-12-15 22:20:00；改动原因：新增，消息级裁剪与单条瘦身共用的中段截断辅助。
func clipMiddle(text string, limit int, markerFormat string) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	// 1. 迭代求不动点：avail = limit - len(marker)，省略数依赖 avail 的位数。
	avail := limit
	for i := 0; i < 4; i++ {
		omitted := len(runes) - avail
		if omitted < 0 {
			omitted = 0
		}
		next := limit - len([]rune(fmt.Sprintf(markerFormat, omitted)))
		if next < 0 {
			return string(runes[:limit])
		}
		if next == avail {
			break
		}
		avail = next
	}
	omitted := len(runes) - avail
	marker := fmt.Sprintf(markerFormat, omitted)
	// 2. 位数变化导致最后一次仍偏长时按差量回收，确保总长不超过上限。
	if over := len([]rune(marker)) + avail - limit; over > 0 {
		avail -= over
		if avail < 0 {
			return string(runes[:limit])
		}
		omitted = len(runes) - avail
		marker = fmt.Sprintf(markerFormat, omitted)
		if rest := limit - len([]rune(marker)); rest < avail {
			avail = rest
			if avail < 0 {
				return string(runes[:limit])
			}
		}
	}
	head := avail / 2
	tail := avail - head
	out := string(runes[:head]) + marker + string(runes[len(runes)-tail:])
	if rs := []rune(out); len(rs) > limit {
		return string(rs[:limit])
	}
	return out
}

// clampPrompt 把超过上游上限的提示词裁到 promptCharLimit 以内。
//
// 超限时保留头部（系统指令）与尾部（最近对话），中段替换为一行省略标记；
// 未超限时原样返回。调用方负责在发往上游前调用（见 buildCompletionRequest）。
// [参数] text: 完整提示词（system、历史与工具说明已拼接完成）。
// [返回] 不超过 promptCharLimit 个 Unicode 字符的提示词。
// 最近修改时间：2026-12-15 02:40:00；改动原因：新增，上游 text 超过 262,144 字符会回 710020202。
func clampPrompt(text string) string {
	runes := []rune(text)
	if len(runes) <= promptCharLimit {
		return text
	}
	// 1. 头部固定保留，尾部预算先扣掉省略标记本身的字符数。
	head := promptHeadChars
	if head > promptCharLimit {
		head = promptCharLimit
	}
	tail := promptCharLimit - head
	omitted := len(runes) - head - tail
	marker := promptOmitMarker(omitted)
	tail -= len([]rune(marker))
	if tail < 0 {
		tail = 0
	}
	// 2. 尾部预算变化让省略字符数变化，重算一次标记长度。
	omitted = len(runes) - head - tail
	marker = promptOmitMarker(omitted)
	out := string(runes[:head]) + marker + string(runes[len(runes)-tail:])
	// 3. 兜底：标记长度变化导致仍超限时直接截到上限。
	if rs := []rune(out); len(rs) > promptCharLimit {
		out = string(rs[:promptCharLimit])
	}
	log.Printf("[doubao] prompt over upstream limit: %d chars -> clamped to %d chars (omitted %d)",
		len(runes), len([]rune(out)), omitted)
	return out
}
