package main

// thinkingPayload 返回上游唯一接受的思考开关请求体片段。
//
// 取值是 {"type":"enabled"}，直接作为 thinking 字段的值：
// 再套一层 thinking 键会变成 {"thinking":{"thinking":...}}，上游不认。
//
// [参数] 无。
// [返回] map[string]any：thinking 字段取值。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增思考注入。
func thinkingPayload() map[string]any {
	return map[string]any{
		"type": upstreamThinkingEnabled,
	}
}

// injectThinking 给请求体注入思考开关。
//
// 客户端已经显式传入 thinking 字段时保持原样透传，不覆盖上游契约。
//
// [参数] obj 已解析的请求体；model 宿主选中的模型。
// [返回] bool：是否注入了思考开关。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增思考注入。
func injectThinking(obj map[string]any, model string) bool {
	if _, exists := obj[upstreamThinkingTypeKey]; exists {
		return false
	}
	if !modelSupportsThinking(model) {
		return false
	}
	obj[upstreamThinkingTypeKey] = thinkingPayload()
	return true
}

// modelSupportsThinking 判断模型是否声明支持思考推理。
//
// 只读已缓存的模型清单，不回源发现：执行路径上的每个请求都走这里，
// 回源会把上游延迟叠加到首字节时间上。
//
// [参数] model 模型 id。
// [返回] bool：是否支持思考推理。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增思考能力判定。
func modelSupportsThinking(model string) bool {
	if model == "" {
		return false
	}
	for _, spec := range cachedModelSpecs() {
		if spec.modelID == model {
			return spec.thinkingSupported
		}
	}
	for _, spec := range staticModels {
		if spec.modelID == model {
			return spec.thinkingSupported
		}
	}
	return false
}
