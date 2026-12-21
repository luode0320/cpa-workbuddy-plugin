// max_tokens.go 提供模型输出上限规格表、模型目录规格优先解析与 max_tokens 自适应裁决。
// 本文件只含规格常量与纯函数，不含网络调用与状态读写。
package main

import "strings"

const (
	// maxTokensReasoningLiftCeiling 是思考模式可被抬升的最大请求值（不超过 8192 才放宽）。
	maxTokensReasoningLiftCeiling int64 = 8192
	// countTokensCharsPerToken 是 count_tokens 估算时每个 token 对应的字符数。
	countTokensCharsPerToken = 4
	// defaultContextWindow 是模型元信息上下文窗口的兜底值。
	defaultContextWindow int64 = 262144
	// defaultMaxOutputTokens 是模型输出上限的兜底值。
	defaultMaxOutputTokens int64 = 65536
)

// modelSpec 描述单个模型的上下文窗口与输出上限规格。
type modelSpec struct {
	// contextWindow 是上下文窗口上限（tokens）。
	contextWindow int64
	// maxOutputTokens 是普通模式输出上限（tokens）。
	maxOutputTokens int64
	// reasoningMaxOutputTokens 是思考模式放宽后的输出上限（tokens）。
	reasoningMaxOutputTokens int64
}

// modelSpecRule 是一条模型前缀与规格的匹配规则。
type modelSpecRule struct {
	// prefix 是模型基础名前缀（小写，点已归一为连字符）。
	prefix string
	// spec 是命中该前缀时使用的规格。
	spec modelSpec
}

// defaultModelSpecs 是上游模型目录缓存缺失时的前缀规格兜底表，按由具体到通用的顺序匹配。
// 取值来自 2026-12-21 L2 实测的模型目录 params（context_window 与 max_tokens），
// 目录未覆盖的模型按家族前缀归并到安全上限，避免超限 400 与思维链被截断两个方向的问题。
var defaultModelSpecs = []modelSpecRule{
	{prefix: "sn-deepseek-", spec: modelSpec{contextWindow: 1000000, maxOutputTokens: 100000, reasoningMaxOutputTokens: 100000}},
	{prefix: "sn-sensenova-6-9-flash", spec: modelSpec{contextWindow: 1000000, maxOutputTokens: 100000, reasoningMaxOutputTokens: 100000}},
	{prefix: "sn-sensenova-6-8-flash-lite", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
	{prefix: "sn-minimax-m4", spec: modelSpec{contextWindow: 1000000, maxOutputTokens: 262144, reasoningMaxOutputTokens: 262144}},
	{prefix: "sn-sensenova-", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
	{prefix: "sn-minimax-", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
	{prefix: "sn-glm-", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
	{prefix: "sn-kimi-", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
	{prefix: "sn-doubao-", spec: modelSpec{contextWindow: 262144, maxOutputTokens: 65536, reasoningMaxOutputTokens: 65536}},
}

// modelCatalogAvailable 与 modelCatalogModelSpec 是由 TASK-05 模型目录缓存在 init() 中注入的可选钩子。
// 保持函数变量形式可避免本任务反向依赖模型目录文件，未注入时一律回退前缀规格表。
var (
	// modelCatalogAvailable 报告模型目录缓存是否可用。
	modelCatalogAvailable func() bool
	// modelCatalogModelSpec 按账号与模型从目录缓存读取规格。
	modelCatalogModelSpec func(sa *storedAuth, model string) (modelSpec, bool)
)

// normalizeModelSpec 补全规格中的零值字段，保证后续裁决始终拿到正数上限。
// [参数] spec：需要补全零值字段的规格。
// [返回] modelSpec：补全后的规格。
// 最近修改时间：2026-12-21；改动原因：TASK-04 建立规格兜底口径。
func normalizeModelSpec(spec modelSpec) modelSpec {
	if spec.contextWindow <= 0 {
		spec.contextWindow = defaultContextWindow
	}
	if spec.maxOutputTokens <= 0 {
		spec.maxOutputTokens = defaultMaxOutputTokens
	}
	if spec.reasoningMaxOutputTokens <= 0 {
		spec.reasoningMaxOutputTokens = spec.maxOutputTokens
	}
	return spec
}

// defaultModelSpecFor 按模型基础名在兜底规格表中匹配前缀规则。
// [参数] model：客户端请求的模型标识。
// [返回] modelSpec：命中的规格；bool：是否命中。
// 最近修改时间：2026-12-21；改动原因：TASK-04 提供目录缓存缺失时的规格兜底。
func defaultModelSpecFor(model string) (modelSpec, bool) {
	base := reasoningModelBase(model)
	for _, rule := range defaultModelSpecs {
		if strings.HasPrefix(base, rule.prefix) {
			return normalizeModelSpec(rule.spec), true
		}
	}
	return modelSpec{}, false
}

// catalogSpecFor 尝试从 TASK-05 注入的模型目录缓存读取账号维度的模型规格。
// [参数] sa：账号凭据；model：客户端请求的模型标识。
// [返回] modelSpec：目录规格；bool：目录是否可用且命中。
// 最近修改时间：2026-12-21；改动原因：TASK-04 预留目录规格优先读取入口。
func catalogSpecFor(sa *storedAuth, model string) (modelSpec, bool) {
	if modelCatalogAvailable == nil || modelCatalogModelSpec == nil || !modelCatalogAvailable() {
		return modelSpec{}, false
	}
	return modelCatalogModelSpec(sa, model)
}

// lookupModelSpec 按模型目录缓存优先、前缀兜底表在后的顺序查找模型规格。
// [参数] sa：账号凭据；model：客户端请求的模型标识。
// [返回] modelSpec：命中的规格；bool：是否命中已知模型。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一模型存在性与规格判定。
func lookupModelSpec(sa *storedAuth, model string) (modelSpec, bool) {
	if spec, ok := catalogSpecFor(sa, model); ok {
		return normalizeModelSpec(spec), true
	}
	return defaultModelSpecFor(model)
}

// positiveIntValue 把 JSON 解出的数值严格转为正整数。
// 只接受整数语义的数值：float64 必须是整数值，int 与 int64 必须为正；
// 字符串、bool、nil、小数与非正数一律返回 ok=false，避免把畸形输入洗成合法值。
// [参数] v：来自 JSON 反序列化或手工构造 map 的任意值。
// [返回] int64：正整数值；bool：是否可用。
// 最近修改时间：2026-12-21；改动原因：TASK-04 提供 max_tokens 正数解析。
func positiveIntValue(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n > 0
	case int64:
		return n, n > 0
	case float64:
		if n <= 0 || n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

// clampMaxTokens 按 DEC-04 裁决最终 max_tokens：未传值取规格上限；
// 请求值不超过 8192 且处于思考模式时抬升到推理上限；请求值超出上限时截断到上限。
// [参数] requested：客户端请求值，不大于 0 视为未传值；spec：模型规格；reasoning：是否处于思考模式。
// [返回] int64：裁决后的最终值。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现 max_tokens 自适应裁决。
func clampMaxTokens(requested int64, spec modelSpec, reasoning bool) int64 {
	normalized := normalizeModelSpec(spec)
	limit := normalized.maxOutputTokens
	if requested <= 0 {
		return limit
	}
	if reasoning && requested <= maxTokensReasoningLiftCeiling {
		lift := normalized.reasoningMaxOutputTokens
		if lift <= 0 {
			lift = limit
		}
		if lift >= requested {
			return lift
		}
		return requested
	}
	if requested > limit {
		return limit
	}
	return requested
}

// normalizeMaxTokensInPlace 把请求体中的 max_tokens 归一为裁决后的最终值并原地写回。
// 同时把别名 max_completion_tokens 翻译为 max_tokens 并删除别名，显式 max_tokens 优先。
// [参数] req：反序列化后的请求体 map；spec：模型规格；reasoning：是否处于思考模式。
// [返回] int64：写入请求体的最终 max_tokens 值。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现请求体 max_tokens 自适应归一。
func normalizeMaxTokensInPlace(req map[string]any, spec modelSpec, reasoning bool) int64 {
	normalized := normalizeModelSpec(spec)
	if req == nil {
		return normalized.maxOutputTokens
	}
	requested, hasRequested := positiveIntValue(req["max_tokens"])
	if alias, exists := req["max_completion_tokens"]; exists {
		delete(req, "max_completion_tokens")
		if !hasRequested {
			if v, ok := positiveIntValue(alias); ok {
				requested = v
				hasRequested = true
			}
		}
	}
	if !hasRequested {
		requested = 0
	}
	final := clampMaxTokens(requested, normalized, reasoning)
	req["max_tokens"] = final
	return final
}
