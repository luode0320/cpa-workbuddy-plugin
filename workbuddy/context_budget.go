// context_budget.go 提供请求上下文的规模控制。
//
// 背景（2026-11-28 生产取证）：WorkBuddy 官方客户端有**上下文压缩**能力（官方社区确认
// 为 SOLO Agent 专属特性：上下文快满时自动分层摘要 + 关键 token 保留），而本插件此前
// **全量透传** messages、没有任何裁剪或压缩。生产实测该差异的后果：
//
//	session-d79dcc45：493 轮，input 从 166 token 单调涨到 486,400 token
//	session-c06c4d48：207 轮，input 583,489 -> 728,996
//	全量 input_tokens：p50=413,216  p90=611,102  p95=670,062  max=884,674
//	48% 的请求落在 300k-500k 区间
//
// 输入规模直接决定上游 prefill 成本（实测分桶 >20s 占比）：
//
//	0-100k:  9.6%    300-400k: 31.7%    500-600k: 24.8%    800k+: 100%
//
// 即「越用越慢」的机制是：同一会话每轮把完整历史重发，输入线性膨胀。官方客户端靠
// 压缩把输入压在可控范围，插件不做任何处理，于是同一账号同一模型下插件明显更慢。
//
// 本文件用**裁剪**（drop 最旧的中间轮次）而非**压缩**（调模型做摘要）来实现预算控制：
// 裁剪是纯本地操作，零额外 token 消耗、零额外延迟，也不会像压缩那样引入信息失真与
// 又一次上游调用。取舍是丢失被裁轮次的细节，因此策略必须保守——只裁最旧的部分，
// 永远保留 system、首轮 user（通常承载核心需求）与最近若干轮。
package main

import (
	"strings"
)

const (
	// defaultContextCharBudget 是默认的输入字符预算。
	//
	// 取值依据（2026-11-29 直测上游校准，这是第二版）：
	//   1 token ≈ 2.30 字符；生产裁剪日志 input_chars p50=456,692 对应
	//   实测请求体 810KB（约 1.775 字节/字符 + 协议开销）。
	//
	// 关键新证据：请求体大小直接决定「响应头卡住」的暴露面。绕过插件与 CPA
	// 直测上游 CodeBuddy gateway（同账号、随机交错 n=36，4 档 body × 9 轮）：
	//
	//	  8KB  >10s 0/9      128KB >10s 0/9
	//	  512KB >10s 1/9(11%) 810KB >10s 4/9(44%)
	//
	// 而 20~110s 的长尾里上游自身处理只有 server_processing_time=901~1575ms，
	// 即长尾不是模型在算，是链路在压（详见 host_bridge.go 的
	// streamOpenHeaderTimeoutDefault 注释）。
	//
	// 首版 1,200,000 字符只压到 52 万 token，仍落在高暴露区；第二版 460,000 字符
	// ≈ 200k token ≈ 810KB body，正好踩在 44% 暴露档上。改为 290,000 字符
	// ≈ 126k token ≈ 512KB body，把暴露面从 44% 降到 ~11%，配合 open 重试环
	// （stream_open_max_attempts=3）后残余「首字 >10s」概率降到千分之一量级。
	// 需要更激进/更保守时用配置项 context_char_budget 覆盖，填 0 关闭裁剪。
	//
	// 2026-11-30 用户决策：输入天花板统一为 256K token，三插件（workbuddy /
	// traework / qwenwork）对齐同一口径。256,000 token × 2.30 ≈ 588,800 字符。
	// 风险提示：588,800 字符 ≈ 1021KB 请求体，已超出本仓实测的 810KB 档
	// （该档首字 >10s 占比 44%），暴露面比 290,000 时显著扩大。
	// 回退只需将本值改回 290000。
	//
	// 2026-12-01 用户决策：再翻一倍至 512K token。512,000 × 2.30 = 1,177,600
	// 字符 ≈ 2042KB 请求体。这个量级接近首版 1,200,000 字符——首版当年正因
	// 「仍落在高暴露区」被下调到 460,000、再降到 290,000，因此本值等于把那轮
	// 取舍反转回来。据此需一并接受两点：①首字长尾概率回到首版水平，远高于
	// 810KB 档的 44%；②若上游 maxInputTokens 小于 512K，超出部分由上游截断，
	// 插件侧的裁剪结构（system / 首轮 / 最近 20 条）未必保得住，因为截单位置
	// 不由我们决定。回退口径：改回 588800。
	//
	// 2026-12-10 用户决策：**默认关闭裁剪**。本值改为 0，缺省即全量透传，
	// 与「官方客户端自己会压缩历史」的默认形态一致，也不再让插件单方面截断
	// 长会话历史。需要启用时在插件配置里显式写 context_char_budget（建议
	// 290000 ≈ 512KB 请求体，首字 >10s 暴露面约 11%；512K token 档
	// 1177600 已是 2042KB 请求体）。裁剪机制与上面全部取值依据保持不变。
	defaultContextCharBudget = 0

	// defaultContextKeepTailMessages 是裁剪时始终保留的最近消息条数默认值。
	// 最近几轮承载当前任务上下文，裁掉会让模型失去即时语境。
	//
	// 2026-11-30 由 12 调至 20：一轮完整的工具调用链（assistant.tool_calls +
	// tool 结果）通常占 4~6 条消息，12 条只够覆盖 2~3 轮，超出窗口的工作细节
	// 会滑入中间段、在下一轮预算收紧时被删掉，表现为「模型忘了刚做过什么」。
	// 20 条可多覆盖近两轮完整调用链。代价极小：实测裁剪后中间段约 528 条，
	// 多占 8 条仅挤压 1.5%，几乎不影响可保留的历史量。
	defaultContextKeepTailMessages = 20

	// defaultContextKeepHeadMessages 是裁剪时始终保留的最前消息条数默认值。
	// 头部保留的目的只有一个：保住「任务定义」——system 提示与首轮用户需求。
	// 这两条之后就是执行历史，而执行历史的价值按「距当前轮次远近」排序，最旧的
	// 那几条恰恰是全场价值最低的内容，钉进「永不删除」区与裁剪目标直接冲突。
	//
	// 2026-11-30 由 4 回退至 2。当天实测（首轮并发 3~5 个 tool_calls、40 组串行
	// 后续调用、预算 1500 字符）：
	//
	//	head=2 → 保留 43 条，头部 = [system, user]
	//	head=3 → 保留 41 条，头部停在 assistant(调用) 上
	//	head=4 → 保留 39 条，头部停在 assistant(调用) + 第 1 个结果
	//	head=6 → 保留 41 条，头部完整跨过「3 调用 + 3 结果」
	//
	// head 落在工具链中间（3/4/5）是最差形态：既占住 3~5 条头部配额，这些位置上
	// 的残缺调用又会被严格配对清理整条删掉，等于配额被白白烧掉且不产出内容——
	// 所以保留条数反而从 43 降到 39。想「多保几条开头」的意图，用「跨过整条链」
	// 去实现并不可靠：链有多长取决于客户端的并发度，无法预设。
	//
	// 结论：head 停在工具链之前（=2）时保留量最大、结构最稳。clampHeadBeforeToolChain
	// 会把任何偏大的配置拉回链前，因此这里的值只是「意愿上限」，不是硬生效值。
	defaultContextKeepHeadMessages = 2
)

// contextKeepTailMessages 是当前生效的「始终保留的最近消息条数」。
// 可被配置项 context_keep_tail_messages 覆盖；<=0 时回落到默认值。
var contextKeepTailMessages = defaultContextKeepTailMessages

// contextKeepHeadMessages 是当前生效的「始终保留的最前消息条数」。
// 可被配置项 context_keep_head_messages 覆盖；<=0 时回落到默认值。
var contextKeepHeadMessages = defaultContextKeepHeadMessages

// setContextKeepTailMessages 设置最近消息保留条数。
//
// [参数] n: 保留条数；<=0 忽略（保持当前值，避免误配成 0 把尾部保留关掉）。
// [返回] 无。
// 最近修改时间：2026-11-30；改动原因：由常量改为可配置，供运维按会话形态调整。
func setContextKeepTailMessages(n int) {
	if n <= 0 {
		return
	}
	contextKeepTailMessages = n
}

// setContextKeepHeadMessages 设置最前消息保留条数。
//
// [参数] n: 保留条数；<=0 忽略（保持当前值，避免误配成 0 把头部保留关掉）。
// [返回] 无。
// 最近修改时间：2026-11-30；改动原因：由常量改为可配置，供运维按会话形态调整。
func setContextKeepHeadMessages(n int) {
	if n <= 0 {
		return
	}
	contextKeepHeadMessages = n
}

// loadedContextKeepTailMessages 读取当前生效的尾部保留条数。
func loadedContextKeepTailMessages() int {
	return contextKeepTailMessages
}

// loadedContextKeepHeadMessages 读取当前生效的头部保留条数。
func loadedContextKeepHeadMessages() int {
	return contextKeepHeadMessages
}

// contextCharBudget 是当前生效的上下文字符预算（可被配置覆盖）。
// 0 表示关闭裁剪（全量透传，与历史行为一致）。
var contextCharBudget = defaultContextCharBudget

// setContextCharBudget 设置上下文字符预算；负数忽略，0 表示关闭裁剪。
//
// [参数] n: 字符预算，0 关闭裁剪。
// [返回] 无。
// 最近修改时间：2026-11-28 18:30:00；改动原因：新增，使预算可运行时调整。
func setContextCharBudget(n int) {
	if n < 0 {
		return
	}
	contextCharBudget = n
}

// loadedContextCharBudget 读取当前生效的上下文字符预算。
//
// [参数] 无。
// [返回] 字符预算；0 表示关闭裁剪。
// 最近修改时间：2026-11-28 18:30:00；改动原因：与 setContextCharBudget 配对。
func loadedContextCharBudget() int {
	return contextCharBudget
}

// trimMessagesToBudget 在输入超预算时裁掉最旧的历史消息，返回裁剪后的消息与被裁条数。
//
// 裁剪策略（保守，永不破坏协议结构）：
//  1. 未超预算直接原样返回，零拷贝开销之外的副作用；
//  2. 永远保留头部 contextKeepHeadMessages 条与尾部 contextKeepTailMessages 条；
//  3. 只从「头部之后、尾部之前」的中间段**从旧到新删除**，即保留紧邻尾部的
//     最近中间历史，丢掉最旧的中间历史；
//  4. 被删消息若是 assistant 的 tool_calls 而对应 tool 结果仍在，一并删除该 tool 结果，
//     避免留下无主的 tool 消息（上游会因 tool_call_id 对不上而 400）。
//
// [参数] messages: 已归一化的 Trae 消息；budget: 字符预算，<=0 表示不裁剪。
// [返回] 裁剪后的消息；被裁掉的条数。
// 最近修改时间：2026-11-28 18:30:00；改动原因：新增，对齐官方客户端的上下文规模控制。
func trimMessagesToBudget(messages []map[string]any, budget int) ([]map[string]any, int) {
	if budget <= 0 || len(messages) == 0 {
		return messages, 0
	}
	if messageChars(messages) <= budget {
		return messages, 0
	}
	head := contextKeepHeadMessages
	tail := contextKeepTailMessages
	// head 只是「想多保几条开头」的意愿值，工具链完整性是硬约束：落点必须停在
	// 首个工具调用之前，否则会切出「声明多、结果少」的残缺 assistant。
	head = clampHeadBeforeToolChain(messages, head)
	if head < 0 {
		head = 0
	}
	// 消息太少时不做裁剪：删到只剩头尾反而破坏上下文完整性。
	if len(messages) <= head+tail+1 {
		return messages, 0
	}

	// 1. 逐条累计尾部字符量，先确定「必须保留的尾部」起点。
	keepTail := len(messages) - tail
	tailChars := messageChars(messages[keepTail:])
	headChars := messageChars(messages[:head])

	// 2. 头尾本身就超预算时（长会话末尾常见：最近几轮可能各自带大文件内容），
	//    必须先把尾部也削短，否则「只删中间」根本压不进预算。此时从尾部里
	//    由旧到新删，保住最后一条（当前轮次）不动。
	if headChars+tailChars > budget {
		keepTail = shrinkTailToBudget(messages, head, keepTail, budget-headChars)
		tailChars = messageChars(messages[keepTail:])
	}

	// 3. 中间段**从最新往回**累计，只保留最近的那一段。
	//
	//    方向必须是从尾部向前：被裁的应是「最旧的中间历史」，保留的应是
	//    「紧邻尾部的最近中间历史」。反向（从旧往前累计）会把刚做完的工作
	//    整段丢掉、只留会话开头的老上下文，表现为模型「失忆」——生产实测
	//    dropped_messages=1160/kept=73 即为此形态（1233 条里只留最早 59 条
	//    中间消息 + 最近 12 条，中间 1160 条刚完成的工作全部消失）。
	remaining := budget - headChars - tailChars
	if remaining < 0 {
		// 头尾削完仍超预算：退化到只保留尾部（尾部才是当前任务）。
		//
		// 但头部不能整体丢：system 与首轮需求是任务定义，丢了模型就失去身份、
		// 规则与原始目标，表现为「AI 突然跑偏」，极难归因。它们通常只有几百
		// 字符，留着不会让超预算更糟。典型触发形态：用户单条贴了超过整个预算
		// 的日志。head 已 clamp 到首个工具调用之前，补回来不会引入残缺配对。
		out := dropOrphanToolMessages(messages[keepTail:])
		if len(out) == 0 {
			return messages, 0
		}
		if keepTail > 0 {
			headKeep := head
			if headKeep > keepTail {
				headKeep = keepTail
			}
			if headKeep > 0 {
				out = append(append([]map[string]any{}, messages[:headKeep]...), out...)
			}
		}
		return out, len(messages) - len(out)
	}
	cut := keepTail
	used := 0
	for i := keepTail - 1; i >= head; i-- {
		c := messageChars(messages[i : i+1])
		if used+c > remaining {
			break
		}
		used += c
		cut = i
	}
	// 不允许越过头部区间。
	if cut < head {
		cut = head
	}

	// 4. 组装结果：头部 + 中间保留段(cut..keepTail) + 尾部(keepTail..)。
	//    头部之后到 cut 之前是被丢弃的最旧中间历史。
	out := make([]map[string]any, 0, head+(keepTail-cut)+(len(messages)-keepTail))
	out = append(out, messages[:head]...)
	if keepTail > cut {
		out = append(out, messages[cut:keepTail]...)
	}
	out = append(out, messages[keepTail:]...)
	dropped := len(messages) - len(out)

	// 5. 清理工具调用配对：两个方向都要处理——结果失去调用的删结果，调用失去
	//    结果的删调用。上游按「声明数与结果数严格相等」校验，任一方向残缺都是
	//    整请求 400（code 11148），详见 dropOrphanToolMessages 的说明。
	out = dropOrphanToolMessages(out)
	if len(out) == 0 {
		return messages, 0
	}
	return out, dropped
}

// clampHeadBeforeToolChain 把头部保留条数压到「首个工具调用之前」，保证头部区间
// 不会切进一条 assistant 的多个 tool_calls 与它们的结果之间。
//
// 裁剪对头尾的处理是不对称的：尾部从后往前连续保留，起点必然落在某个结果的后面，
// 结构上不会切断调用与结果；头部从前往后连续保留，落点却可能正好停在
// assistant（声明 N 个调用）与第 1..N-1 个结果之间，留下「声明多、结果少」的残缺
// 结构。这个不对称是 2026-11-30 生产 11148 复发的直接机制。
//
// [参数] messages: 待裁剪的完整消息序列；head: 期望的头部保留条数。
// [返回] 不超过首个工具链起点的头部条数；无工具调用时原样返回 head。
// 最近修改时间：2026-11-30；改动原因：head 由 2 调至 4 后切进并行工具链，11148 复发。
func clampHeadBeforeToolChain(messages []map[string]any, head int) int {
	limit := head
	if limit > len(messages) {
		limit = len(messages)
	}
	for i := 0; i < limit; i++ {
		if len(toolCallList(messages[i]["tool_calls"])) > 0 {
			return i
		}
	}
	return head
}

// shrinkTailToBudget 在「头 + 尾」已超预算时，把尾部从旧到新削短到给定额度内。
//
// 保留最后一条（当前轮次）是硬要求：它是本次请求真正要回答的内容，削掉它等于
// 请求失去意义。若连最后一条都超额度，则原样返回它（宁可超预算也不能丢当前轮）。
//
// [参数] messages: 全部消息；head: 头部条数；keepTail: 当前尾部起点；allowance: 尾部可用的字符额度。
// [返回] 新的尾部起点下标。
// 最近修改时间：2026-11-28 18:35:00；改动原因：长会话末尾单轮即超预算时需能削短尾部。
func shrinkTailToBudget(messages []map[string]any, head, keepTail, allowance int) int {
	if allowance < 0 {
		allowance = 0
	}
	// 从后往前累计，至少保留最后一条。
	last := len(messages) - 1
	used := messageChars(messages[last : last+1])
	cut := last
	for i := last - 1; i >= keepTail; i-- {
		c := messageChars(messages[i : i+1])
		if used+c > allowance {
			break
		}
		used += c
		cut = i
	}
	// 不允许越过头部区间。
	if cut < head {
		cut = head
	}
	return cut
}

// messageChars 统计一组消息的正文与 tool 调用负载字符数。
// 计入 tool_calls 参数是因为它们同样占用上游 token，漏算会让预算判断偏乐观。
// [参数] messages: 待统计消息。
// [返回] 估算字符数。
// 最近修改时间：2026-11-28 18:30:00；改动原因：新增，供预算判断使用。
func messageChars(messages []map[string]any) int {
	var total int
	for _, m := range messages {
		// content 有两种形态：直接构造时是 []map[string]any，JSON 反序列化后
		// 是 []any。生产走 prepareUpstreamBody 的 json.Unmarshal，必然是后者；
		// 只处理前者会让 messageChars 恒为 0 ⇒ 裁剪永不触发（移植自 traework
		// 时实测发现，本插件的接入测试因此失败）。
		switch parts := m["content"].(type) {
		case []map[string]any:
			for _, p := range parts {
				if txt, ok := p["text"].(string); ok {
					total += len(txt)
				}
			}
		case []any:
			for _, item := range parts {
				if p, ok := item.(map[string]any); ok {
					if txt, ok := p["text"].(string); ok {
						total += len(txt)
					}
				}
			}
		case string:
			// OpenAI 形态允许 content 直接是字符串。
			total += len(parts)
		}
		// tool_calls 同理：JSON 反序列化后是 []any。
		switch tcs := m["tool_calls"].(type) {
		case []map[string]any:
			for _, tc := range tcs {
				if fn, ok := tc["function"].(map[string]any); ok {
					if args, ok := fn["arguments"].(string); ok {
						total += len(args)
					}
					if name, ok := fn["name"].(string); ok {
						total += len(name)
					}
				}
			}
		case []any:
			for _, item := range tcs {
				if tc, ok := item.(map[string]any); ok {
					if fn, ok := tc["function"].(map[string]any); ok {
						if args, ok := fn["arguments"].(string); ok {
							total += len(args)
						}
						if name, ok := fn["name"].(string); ok {
							total += len(name)
						}
					}
				}
			}
		}
	}
	return total
}

// toolCallList 把 tool_calls 的两种形态统一成 []map[string]any。
//
// 为什么必须两种都认：messages 有两条来源路径，落成的形态不同——
//   - prepareUpstreamBody 走 json.Unmarshal，tool_calls 是 []any（生产真实形态）；
//   - 单测里手工构造的消息，tool_calls 是 []map[string]any。
//
// 只认一种形态，另一种就恒为空集：known 集合为空 ⇒ 所有 tool 结果被当孤儿删光，
// 上游随即以「tool calls and tool results do not match」400 拒掉整个请求
// （2026-11-29 生产事故的直接原因）。
//
// [参数] v: 消息里的 tool_calls 字段。
// [返回] 归一化后的调用列表；形态不符时返回 nil。
func toolCallList(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, item := range t {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// dropOrphanToolMessages 删除找不到对应 assistant.tool_calls 的 tool 消息。
//
// 裁剪后可能出现「assistant 调用消息被删、它的 tool 结果还在」的残缺结构，
// 上游按 tool_call_id 匹配会直接 400，因此必须成对清理。
//
// 两个方向都必须处理，任一违反上游都会以
// 「tool calls and tool results do not match」(code 11148) 拒掉整个请求：
//  1. tool 结果失去 assistant 调用（无主结果）——删掉该 tool 消息；
//  2. assistant 调用失去 tool 结果（悬空调用）——裁掉那条 assistant 消息。
//
// 第 2 条的判定标准是「结果集不完整」，不是「一个结果都没有」：
// 上游按调用声明与结果数量严格对应校验，3 个调用只回 1 个结果同样是 11148。
// 2026-11-29 首版只删「全无结果」的调用，把部分缺失当成「裁剪前就存在的形态」
// 放行；2026-11-30 head 调到 4 后边界切进并行调用链，该假设立即被生产证伪
// （同一错误体、单会话连续 17 次失败）。
//
// [参数] messages: 已裁剪消息。
// [返回] 清理后的消息（顺序不变）。
// 最近修改时间：2026-11-29 22:00:00；改动原因：补悬空调用清理，并同时识别
// []map[string]any / []any 两种 tool_calls 形态（后者是 JSON 透传的真实形态）。
func dropOrphanToolMessages(messages []map[string]any) []map[string]any {
	// 1. 先收集全部 tool 结果的 id。配对判定要按「调用声明的全集」比对，
	//    而不是「至少有一条结果」——上游校验的是数量与 id 严格对应。
	answered := make(map[string]struct{}, 16)
	for _, m := range messages {
		if role, _ := m["role"].(string); role != "tool" {
			continue
		}
		if id, ok := m["tool_call_id"].(string); ok {
			if s := strings.TrimSpace(id); s != "" {
				answered[s] = struct{}{}
			}
		}
	}

	// 2. 判定每条 assistant 的调用链是否完整：任一调用没有结果，整条丢弃。
	//
	//    不能只处理「一个结果都没有」的形态。裁剪边界落在并行调用中间时，
	//    会留下「声明 3 个调用、只有 1 个结果」的 assistant；上游同样按
	//    11148 拒掉整个请求，生产已实证（2026-11-30 head=4 事故）。
	keep := make([]bool, len(messages))
	live := make(map[string]struct{}, 16)
	for i, m := range messages {
		role, _ := m["role"].(string)
		calls := toolCallList(m["tool_calls"])
		if role != "assistant" || len(calls) == 0 {
			keep[i] = true
			continue
		}
		complete := true
		for _, tc := range calls {
			id, _ := tc["id"].(string)
			if _, ok := answered[strings.TrimSpace(id)]; !ok {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		keep[i] = true
		for _, tc := range calls {
			if id, ok := tc["id"].(string); ok {
				if s := strings.TrimSpace(id); s != "" {
					live[s] = struct{}{}
				}
			}
		}
	}

	// 3. 按最终存活的调用集合输出：已丢弃的 assistant 留下的结果一并删除，
	//    避免它们变成无主 tool 消息（同样 11148）。
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		if role, _ := m["role"].(string); role == "tool" {
			id, _ := m["tool_call_id"].(string)
			if _, ok := live[strings.TrimSpace(id)]; !ok {
				continue
			}
			out = append(out, m)
			continue
		}
		if !keep[i] {
			continue
		}
		out = append(out, m)
	}
	return out
}
