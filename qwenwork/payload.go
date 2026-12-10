// payload.go 在透传路径上对客户端请求体做最小改写。
//
// QwenWork 走标准 OpenAI 兼容协议，客户端请求体可以原样转发；只有两处必须
// 由插件兜底：强制 stream=true（上游按 SSE 返回），以及按模型官方规格自适应
// 放宽 max_tokens，避免思考模型被客户端保守值提前截断。
package main

import (
	"encoding/json"
	"log"
	"strings"
)

// preparedUpstreamBody 是一次上游请求体改写的结果。
type preparedUpstreamBody struct {
	// Body 是改写后的请求体字节。
	Body []byte
	// Origin 是**原始**请求体对象（会话身份派生用，不受裁剪影响）。
	Origin map[string]any
	// SessionKey 是由 Origin 派生的 MaaS 会话键（逐对话隔离）。
	SessionKey string
	// Summary 是上下文压缩的结果（待摘要区段、是否注入摘要等）。
	Summary ctxSummaryOutcome
}

// prepareUpstreamBody 对客户端请求体做透传前的最小改写。
//
// 同时返回已反序列化的**原始**请求体对象，供 MaaS 会话键派生复用：生产请求体普遍在
// 1MB 以上（400K tokens 量级），再解析一次的成本与内存都不小。
//
// ⚠️ 返回的是**原始**对象（改写前的浅拷贝）：会话身份必须基于客户端原文派生。
// 上下文预算裁剪会改变 messages，若用裁剪后的对象派生会话键，同一对话的票据与
// 上游会话会随裁剪结果漂移（每轮重建票据、失去上游会话绑定）。
//
// [参数] bodyRaw: 客户端原始请求体；upstreamModel: 已反解出的上游模型 ID。
// [返回] 改写结果；解析失败时原样返回请求体、对象为 nil。
// 最近修改时间：2026-11-28；改动原因：新增「保留摘要」上下文压缩与会话键回传。
func prepareUpstreamBody(bodyRaw []byte, upstreamModel string) preparedUpstreamBody {
	prep := preparedUpstreamBody{Body: bodyRaw}
	if len(bodyRaw) == 0 {
		return prep
	}
	var obj map[string]any
	if err := json.Unmarshal(bodyRaw, &obj); err != nil {
		return prep
	}
	// 原始对象的浅拷贝：会话键只读 messages，后续裁剪会整体替换 obj["messages"]，
	// 浅拷贝保留原数组头指针 ⇒ 会话身份不受裁剪影响。
	origin := make(map[string]any, len(obj))
	for k, v := range obj {
		origin[k] = v
	}
	prep.Origin = origin
	// MaaS 会话键在裁剪之前派生（基于客户端原文）。
	prep.SessionKey = maasSessionKeyFromPayload(origin)
	// 1. 上游按 SSE 返回；同步路径同样依赖事件流聚合。
	obj["stream"] = true
	// 2. 透传体会原样带上客户端模型名。宿主虽然已把 ExecutorRequest.Model
	// 反解为真实 ID，但 Payload 是客户端原文、里面的 model 仍是别名；不重写
	// 就会把别名发给上游，被判 invalid_request（400，param=None）。
	if m := strings.TrimSpace(upstreamModel); m != "" {
		obj["model"] = m
	}
	// 3. max_tokens 归一化：别名翻译 + GPT 系下限，其余原样透传。
	// 2026-11-07 按社区共识改造：不再放宽或抬升客户端显式值（详见 model_specs.go）。
	normalizeMaxTokensInPlace(obj)
	// 4. 上下文预算：超预算时裁掉最旧的中间历史，把上游看到的输入压回可控规模。
	//    依据：上游首字随输入 token 线性增长（实测 ~43ms/K token，70 万 token ≈
	//    30s 首字），而官方客户端会在上下文快满时压缩历史；本插件此前全量透传，
	//    同一会话每轮重发完整历史 ⇒ 「越用越慢」。裁剪只影响 messages，不改其它字段。
	//
	//    预算默认 0 = 关闭裁剪（2026-12-10 决策，三插件统一），此时整段跳过、
	//    messages 全量透传；需要启用时在配置里显式写 context_char_budget。
	//
	//    「保留摘要」在此之上叠加官方同款语义：命中会话摘要缓存时，被裁掉的
	//    历史以 <conversation-checkpoint> 消息还回模型；未命中时登记待摘要区段，
	//    由后台异步补摘要（不阻塞本请求首字）。
	if budget := loadedContextCharBudget(); budget > 0 {
		if raw, ok := obj["messages"].([]any); ok {
			msgs, outcome := applyContextSummary(raw, budget, prep.SessionKey)
			// Deferred 是「摘要未就绪，本轮推迟裁剪」：请求体不改（仍用 raw），
			// 但必须照常登记待摘要区段，否则后台永远不会产出摘要，推迟就变成
			// 「永远不裁剪」。登记动作在 executor 侧依据 prep.Summary 完成，
			// 因此这里同样要把 outcome 挂到 prep 上。
			if outcome.Trimmed {
				obj["messages"] = msgs
				prep.Summary = outcome
				log.Printf("[qwenwork] context trimmed: dropped_messages=%d kept=%d budget_chars=%d input_chars=%d clamped=%t summary_injected=%t pending_summary=%t",
					outcome.Dropped, len(msgs), budget, messageCharsOfAny(raw), outcome.Clamped, outcome.SummaryInjected, outcome.PendingTo > outcome.PendingFrom)
			} else if outcome.Deferred {
				prep.Summary = outcome
				log.Printf("[qwenwork] context trim deferred: budget_chars=%d input_chars=%d pending_summary=true (摘要未就绪，本轮全量透传，下一轮起裁剪)",
					budget, messageCharsOfAny(raw))
			}
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return prep
	}
	prep.Body = out
	return prep
}

// normalizeMaxTokensInPlace 已迁移至 model_specs.go：
// 该函数只做别名翻译与 GPT 系下限，不再放宽/抬升客户端显式值。

// jsonStr 读取对象里的字符串字段。
//
// [参数] m: 请求体对象；key: 字段名。
// [返回] 字段值；缺失或类型不符时返回空串。
// 最近修改时间：2026-10-18 00:36:00；改动原因：透传改写需要读取模型名。
func jsonStr(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}
