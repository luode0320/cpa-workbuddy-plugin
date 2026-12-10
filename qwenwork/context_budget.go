// context_budget.go 提供请求上下文的规模控制（OpenAI 兼容形态）。
//
// 背景（2026-11-28 生产取证，QwenWork MaaS）：
//  1. **上游首字随输入 token 线性增长**：实测 TTFT ≈ 3090 + 10.20 × input(K)；
//     上游模型服务自身耗时（响应头 `X-Envoy-Upstream-Service-Time`）4.7~14.7s，
//     换算约 43ms/K token ⇒ 70 万 token 的首字约 30s。这与插件无关，是模型的
//     prefill 成本。
//  2. **官方客户端有 `context_config`**（1M/200K/400K），接近上限即**压缩历史**；
//     本插件此前**全量透传**，同一会话每轮重发完整历史，输入随轮次线性膨胀。
//     ⇒ 「直接用 QwenWork 客户端时没有这个问题」的差就在这里：官方发给上游的是
//     **压缩后**的上下文，我们发的是全量。
//
// 本文件用**裁剪**（drop 最旧的中间轮次）而非**压缩**（调模型做摘要）实现预算控制：
// 裁剪是纯本地操作，零额外 token 消耗、零额外延迟，也不会像压缩那样引入信息失真
// 与又一次上游调用。取舍是丢失被裁轮次的细节，因此策略必须保守——只裁最旧的部分，
// 永远保留 system、首轮 user（通常承载核心需求）与最近若干轮。
//
// 同步自 traework-provider 0.5.65 的同名机制（那边是 Trae 专有消息形态，这里改成
// OpenAI 兼容形态：content 为字符串或多模态分片数组、tool_calls 为 OpenAI 结构、
// tool 结果用 role=tool + tool_call_id 配对）。
package main

import (
	"strings"
)

const (
	// defaultContextCharBudget 是默认的输入字符预算。
	//
	// 取值依据（2026-11-28 同仓生产实测校准）：
	//   裁剪日志 input_chars=1199741 与 feed input_tokens=521369 对齐，
	//   得 **1 token ≈ 2.30 字符**（中文为主的长上下文）。
	//   生产原始输入 p50=440,013 token、p90=667,280、max=884,674，
	//   上游 >20s 占比：0-100k 15% / 300-400k 33% / 800k+ 100%。
	//
	// 460,000 字符 ≈ 200k token：把绝大多数会话压到「慢请求占比明显更低」的规模
	// （按上游 43ms/K token 估算，200k token 的首字约 4~6s，落在 10s 以内），
	// 同时仍保留约 200k token 历史供模型理解任务。
	// 需要更激进/更保守时用配置项 context_char_budget 覆盖，填 0 关闭裁剪。
	//
	// 2026-11-29 复核：原注释的 2.30 字符/token 只适用于纯中文短文本，长会话里
	// 工具调用与代码块占大头，实测换算比约 0.66 字符/token（生产反证：裁剪日志
	// input_chars=470357 的同一请求，feed 记录 input_tokens=709013）。但同日
	// 分桶统计显示**输入规模不是首字慢的主因**——把输入压到 50K token 以内，
	// 首字 >8s 仍占 12.4%，压到 200K 以内仍有 23.3%。因此默认值维持 460000，
	// 不再按 token 反推下调：真正的成因是上游实例亲和（见 maasAffinityHeaders）。
	//
	// 2026-11-30 用户决策：输入天花板明确为 256K token。
	// 换算口径取 2.30 字符/token（生产反证：旧值 460000 字符时 feed 实测
	// input max=176,255 token，紧贴 460000/2.30≈200K 天花板，说明 2.30 才是
	// 起作用的口径；上面 0.66 那条是单次异常采样，不作整体换算依据）。
	// 256,000 token × 2.30 ≈ 588,800 字符。
	//
	// 风险提示：588,800 字符 ≈ 1021KB 请求体，已超出本仓实测的 810KB 档
	// （该档首字 >10s 占比 44%）。调高天花板会扩大首字卡顿暴露面，
	// 回退只需将本值改回 460000。
	//
	// 2026-12-01 用户决策：再翻一倍至 512K token。512,000 × 2.30 = 1,177,600
	// 字符 ≈ 2042KB 请求体。这个量级接近首版 1,200,000 字符——首版当年正因
	// 「仍落在高暴露区」被下调到 460,000、再降到 290,000，因此本值等于把那轮
	// 取舍反转回来。据此需一并接受两点：①首字长尾概率回到首版水平，远高于
	// 810KB 档的 44%；②若上游 maxInputTokens 小于 512K，超出部分由上游截断，
	// 插件侧的裁剪结构（system / 首轮 / 最近 20 条）未必保得住，因为截单位置
	// 不由我们决定。回退口径：改回 588800。
	//
	// 2026-12-10 用户决策：**默认关闭裁剪**，本值改为 0（缺省全量透传），与
	// workbuddy / traework 三插件统一口径。需要启用时在配置里显式写
	// context_char_budget（建议 290000 ≈ 512KB 请求体，首字 >10s 约 11%）。
	defaultContextCharBudget = 0

	// contextKeepTailMessages 是裁剪时始终保留的最近消息条数。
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
	// 会话身份派生用的是裁剪前的 Origin 原始请求体，不受头部条数影响。
	//
	// 2026-11-30 由 4 回退至 2（与 workbuddy / traework 同口径）。实测：head 落在
	// 并行工具链内部时，这些配额上的残缺调用会被严格配对清理整条删掉，等于配额
	// 白烧且不产出内容——保留条数反而比 head=2 更少。clampHeadBeforeToolChain 会
	// 把任何偏大的配置拉回链前，因此这里的值只是「意愿上限」，不是硬生效值。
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
// 最近修改时间：2026-11-28；改动原因：新增，使预算可运行时调整。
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
// 最近修改时间：2026-11-28；改动原因：与 setContextCharBudget 配对。
func loadedContextCharBudget() int {
	return contextCharBudget
}

// contextTrimPlan 是一次裁剪的规划结果（纯计算，不改入参）。
//
// cut 是关键字段：它是被裁掉的最旧历史与保留段之间的分界下标。
// 「保留摘要」机制需要它来定位「哪一段历史还没被摘要覆盖」。
type contextTrimPlan struct {
	// kept 是裁剪后保留的全部消息（头部 + 中间保留段 + 尾部）。
	kept []map[string]any
	// keptTail 是保留段的起点之后的部分（norm[cut:]），摘要注入时用它拼尾部。
	keptTail []map[string]any
	// cut 是被裁掉的最旧历史与保留段的分界下标。
	cut int
	// dropped 是被裁掉的条数。
	dropped int
	// clamped 曾表示本次裁剪触发了「正文截断」保底。2026-11-30 起正文截断
	// 已被移除，该字段恒为 false。
	//
	// 保留字段而非删除：payload.go 的裁剪日志仍以 clamped=%t 输出，删字段会
	// 改变日志格式，让既有的「clamped=true 为异常」监控规则失去锚点。同时它
	// 仍可作为「不应出现」的哨兵——若哪天日志里出现 clamped=true，说明有人
	// 重新引入了正文截断，需要立即复核。
	clamped bool
}

// planContextTrim 计算输入超预算时的裁剪方案。
//
// 裁剪策略（保守，永不破坏协议结构）：
//  1. 未超预算直接原样返回；
//  2. 永远保留头部 contextKeepHeadMessages 条与尾部 contextKeepTailMessages 条；
//  3. 只从「头部之后、尾部之前」的中间段**从旧到新删除**，即保留紧邻尾部的
//     最近中间历史，丢掉最旧的中间历史；
//  4. 被删消息若是 assistant 的 tool_calls 而对应 tool 结果仍在，一并删除该 tool
//     结果，避免留下无主的 tool 消息（上游按 tool_call_id 校验会 400）。
//
// [参数] norm: 消息对象数组；budget: 字符预算，<=0 表示不裁剪。
// [返回] 裁剪方案；不需要裁剪时 ok=false。
// 最近修改时间：2026-11-28；改动原因：新增，摘要机制需要裁剪点下标。
func planContextTrim(norm []map[string]any, budget int) (contextTrimPlan, bool) {
	var plan contextTrimPlan
	if budget <= 0 || len(norm) == 0 {
		return plan, false
	}
	if messageChars(norm) <= budget {
		return plan, false
	}
	head := contextKeepHeadMessages
	tail := contextKeepTailMessages
	// head 只是「想多保几条开头」的意愿值，工具链完整性是硬约束：落点必须停在
	// 首个工具调用之前，否则会切出「声明多、结果少」的残缺 assistant。
	head = clampHeadBeforeToolChain(norm, head)
	if head < 0 {
		head = 0
	}
	// 消息太少时「删条」会破坏上下文完整性（删到只剩头尾，模型失去中间过程）。
	//
	// 2026-11-30 决策：条数不足以删时**直接放行整条请求**（不再截断正文）。
	// 原实现在此改走 clampMessagesToBudget，把历史正文截短以压进预算。该分支已
	// 移除，理由：
	//  1. 生产与 workbuddy 两侧日志里 clamped=true 累计 0 次（104 次裁剪全部
	//     clamped=false），真实流量从未走到这里；
	//  2. 它服务的假设「压小输入能降首字」已在 2026-11-29 受控实验中证伪——
	//     缓存 100% 命中（cache_ratio=1.000）时首字仍达 19s，压输入不换来首字；
	//  3. 正文截断不追加任何标记，模型拿到半句话却无从察觉，会基于残句正常
	//     推理，表现为「回答质量莫名下降」，极难归因。放开只是慢，截断会错。
	//
	// 放开后由上游兜底：上游对超长输入是静默钳制（不报 400），不会把请求改坏。
	if len(norm) <= head+tail+1 {
		return plan, false
	}

	// 1. 逐条累计尾部字符量，先确定「必须保留的尾部」起点。
	keepTail := len(norm) - tail
	tailChars := messageChars(norm[keepTail:])
	headChars := messageChars(norm[:head])

	// 2. 头尾本身就超预算时（长会话末尾常见：最近几轮可能各自带大文件内容），
	//    必须先把尾部也削短，否则「只删中间」根本压不进预算。此时从尾部里
	//    由旧到新删，保住最后一条（当前轮次）不动。
	if headChars+tailChars > budget {
		keepTail = shrinkTailToBudget(norm, head, keepTail, budget-headChars)
		tailChars = messageChars(norm[keepTail:])
	}

	// 2b. 头 + 尾仍超预算时（典型是单条当前轮就大于整个预算，或尾部 12 条各自
	//     都是巨型消息），删中间段已无济于事。此处**不再截断正文**（2026-11-30
	//     移除，理由见上方 len(norm) <= head+tail+1 分支的注释），而是交给下方
	//     step 3 的「只保留尾部」降级分支处理——与 workbuddy / traework 一致。
	//
	//     注意：不要在这里提前 return。保留尾部比放行全量透传更安全：它只删整条
	//     消息、不改内容，模型能感知上下文缺失；同时给出确定上限，避免请求规模
	//     无边界。三插件在同一场景下必须同行为，否则排查会反复踩坑。

	// 3. 中间段**从最新往回**累计，只保留最近的那一段。
	//
	//    方向必须是从尾部向前：被裁的应是「最旧的中间历史」，保留的应是
	//    「紧邻尾部的最近中间历史」。反向（从旧往前累计）会把刚做完的工作
	//    整段丢掉、只留会话开头的老上下文，表现为模型「失忆」。
	remaining := budget - headChars - tailChars
	if remaining < 0 {
		// 头尾削完仍超预算：退化到只保留尾部（尾部才是当前任务）。
		// 与 workbuddy / traework 的退化分支逐行对齐。
		//
		// 但头部不能整体丢：system 与首轮需求是任务定义，丢了模型就失去身份、
		// 规则与原始目标，表现为「AI 突然跑偏」，极难归因。它们通常只有几百
		// 字符，留着不会让超预算更糟。head 已 clamp 到首个工具调用之前，补回来
		// 不会引入残缺配对。
		//
		// kept 补回头部，keptTail 仍是不含头部的 norm[cut:]：摘要注入按 keptTail
		// 拼尾部，把头部混进去会重复注入。
		out := dropOrphanToolMessages(norm[keepTail:])
		if len(out) == 0 {
			return plan, false
		}
		kept := out
		if keepTail > 0 {
			headKeep := head
			if headKeep > keepTail {
				headKeep = keepTail
			}
			if headKeep > 0 {
				kept = append(append([]map[string]any{}, norm[:headKeep]...), out...)
			}
		}
		plan.kept = kept
		plan.keptTail = out
		plan.cut = keepTail
		plan.dropped = len(norm) - len(kept)
		return plan, true
	}
	cut := keepTail
	used := 0
	for i := keepTail - 1; i >= head; i-- {
		c := messageChars(norm[i : i+1])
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
	out := make([]map[string]any, 0, head+(keepTail-cut)+(len(norm)-keepTail))
	out = append(out, norm[:head]...)
	if keepTail > cut {
		out = append(out, norm[cut:keepTail]...)
	}
	out = append(out, norm[keepTail:]...)
	dropped := len(norm) - len(out)

	// 5. 清理工具调用配对：两个方向都要处理——结果失去调用的删结果，调用失去
	//    结果的删调用。上游按「声明数与结果数严格相等」校验，任一方向残缺都是
	//    整请求 400（code 11148），详见 dropOrphanToolMessages 的说明。
	out = dropOrphanToolMessages(out)
	if len(out) == 0 {
		return plan, false
	}
	plan.kept = out
	plan.keptTail = norm[cut:]
	plan.cut = cut
	plan.dropped = dropped
	return plan, true
}

// trimMessagesToBudget 在输入超预算时裁掉最旧的历史消息，返回裁剪后的消息与被裁条数。
//
// [参数] messages: OpenAI 形态的 messages 数组；budget: 字符预算，<=0 表示不裁剪。
// [返回] 裁剪后的消息（未裁剪时是入参本身）；被裁掉的条数。
// 最近修改时间：2026-11-28；改动原因：新增，对齐官方客户端的上下文规模控制。
func trimMessagesToBudget(messages []any, budget int) ([]any, int) {
	if budget <= 0 || len(messages) == 0 {
		return messages, 0
	}
	norm, ok := toMessageObjects(messages)
	if !ok {
		// 形态不是对象数组：不裁剪（宁可不裁，也不要把请求改坏）。
		return messages, 0
	}
	plan, ok := planContextTrim(norm, budget)
	if !ok {
		return messages, 0
	}
	return messagesToAny(plan.kept), plan.dropped
}

// clampHeadBeforeToolChain 把头部保留条数压到「首个工具调用之前」，保证头部区间
// 不会切进一条 assistant 的多个 tool_calls 与它们的结果之间。
//
// 裁剪对头尾的处理是不对称的：尾部从后往前连续保留，起点必然落在某个结果的后面，
// 结构上不会切断调用与结果；头部从前往后连续保留，落点却可能正好停在
// assistant（声明 N 个调用）与第 1..N-1 个结果之间，留下「声明多、结果少」的残缺
// 结构。这个不对称是 2026-11-30 生产 11148 复发的直接机制。
//
// [参数] messages: 待裁剪的完整消息序列（已归一化为对象数组）；head: 期望的头部保留条数。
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

// shrinkTailToBudget 在头尾合计超预算时削短尾部，返回新的尾部起点。
//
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
//
// 计入 tool_calls 参数是因为它们同样占用上游 token，漏算会让预算判断偏乐观；
// reasoning_content 同样计入（客户端回传的思考内容也是上下文的一部分）。
//
// [参数] messages: 待统计消息。
// [返回] 估算字符数。
// 最近修改时间：2026-11-28；改动原因：新增，供预算判断使用。
func messageChars(messages []map[string]any) int {
	var total int
	for _, m := range messages {
		switch c := m["content"].(type) {
		case string:
			total += len(c)
		case []any:
			for _, p := range c {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if t, ok := pm["text"].(string); ok {
					total += len(t)
				}
			}
		}
		if r, ok := m["reasoning_content"].(string); ok {
			total += len(r)
		}
		tcs, ok := m["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, tc := range tcs {
			tm, ok := tc.(map[string]any)
			if !ok {
				continue
			}
			fn, ok := tm["function"].(map[string]any)
			if !ok {
				continue
			}
			if args, ok := fn["arguments"].(string); ok {
				total += len(args)
			}
			if name, ok := fn["name"].(string); ok {
				total += len(name)
			}
		}
	}
	return total
}

// messageCharsOfAny 统计任意形态 messages 数组的字符数（供日志与预算判断复用）。
//
// [参数] messages: messages 数组（元素应为对象）。
// [返回] 估算字符数。
// 最近修改时间：2026-11-28；改动原因：新增，供裁剪日志给出裁剪前规模。
func messageCharsOfAny(messages []any) int {
	norm := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		norm = append(norm, mm)
	}
	return messageChars(norm)
}

// dropOrphanToolMessages 删除找不到对应 assistant.tool_calls 的 tool 消息。
//
// 裁剪后可能出现「assistant 调用消息被删、它的 tool 结果还在」的残缺结构，
// 上游按 tool_call_id 匹配会直接 400，因此必须成对清理。
//
// [参数] messages: 已裁剪消息。
// [返回] 清理后的消息（顺序不变）。
// 最近修改时间：2026-11-28；改动原因：新增，防止裁剪破坏工具调用配对。
// toolCallList 把 tool_calls 的两种形态统一成 []map[string]any。
//
// 本插件的 messages 通常直接透传 json.Unmarshal 结果（工具调用是 []any），
// 但手工构造与部分归一化路径会给 []map[string]any。只认一种形态会让配对
// 集合恒空，把工具结果全当孤儿删光（workbuddy 0.21.34 即此形态）。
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

// dropOrphanToolMessages 清理裁剪后残缺的工具调用结构。
//
// 上游按「调用声明与结果数量严格对应」校验，任一方向残缺都回
// 11148「tool calls and tool results do not match」：
//  1. tool 结果失去 assistant 调用（无主结果）——删掉该 tool 消息；
//  2. assistant 的调用结果集不完整（含部分缺失）——整条删除该 assistant，
//     其残留结果一并删除。
//
// 第 2 条的判定必须是「结果集完整」而不是「至少有一条结果」：并行调用
// 被裁剪边界切开时，会留下声明 N 个、只有 M<N 个结果的 assistant，同样 400。
//
// [参数] messages: 已裁剪消息。
// [返回] 清理后的消息（顺序不变）。
// 最近修改时间：2026-11-30；改动原因：补部分配对清理，与 workbuddy 0.21.39 对齐。
func dropOrphanToolMessages(messages []map[string]any) []map[string]any {
	// 1. 收集全部 tool 结果的 id。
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

	// 2. 判定每条 assistant 的调用链是否完整；不完整整条丢弃。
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

	// 3. 输出：tool 消息仅在引用仍存活的调用时保留。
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

// messagesToAny 把消息对象数组还原成可写回请求体的通用数组。
//
// [参数] messages: 消息对象数组。
// [返回] 等价的 any 数组。
// 最近修改时间：2026-11-28；改动原因：新增，裁剪结果写回请求体用。
func messagesToAny(messages []map[string]any) []any {
	out := make([]any, 0, len(messages))
	for _, m := range messages {
		out = append(out, m)
	}
	return out
}
