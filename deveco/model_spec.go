package main

// model_spec.go 定义对外暴露的模型描述与兜底清单。
//
// 最近修改时间：2026-12-13 23:20:00；改动原因：新增，拆分模型描述定义。

// modelSpec 是对外暴露的一个模型。
type modelSpec struct {
	// modelID 是上游模型 id，推理时原样下发。
	modelID string
	// displayName 是面板展示名。
	displayName string
	// contextLength 是上下文长度。
	contextLength int64
	// outputLimit 是单次输出上限。
	outputLimit int64
	// modalities 是上游支持的输入模态。
	modalities []string
	// thinkingSupported 表示该模型是否支持思考推理。
	thinkingSupported bool
}

// staticModels 是最后的兜底清单，只在上游完全不可达时使用。
//
// 清单覆盖上游两份模型视图的全部模型 id，宿主模型表按精确字符串建主键，
// 大小写不同的 id 都要保留。
var staticModels = []modelSpec{
	{modelID: "DeepSeek-V4.1-Flash-1017", displayName: "DeepSeek-V4.1-Flash", contextLength: 1048576, outputLimit: 131072, thinkingSupported: true},
	{modelID: "GLM-5.3", displayName: "GLM-5.3", contextLength: 170000, outputLimit: 32000, thinkingSupported: true},
	{modelID: "Qwen3_5_397B_A17B_w8a8_single", displayName: "Qwen3.5-397B-A17B", contextLength: 32768, outputLimit: 8192, thinkingSupported: true},
	{modelID: "deepseek-v4.1-flash-1017", displayName: "DeepSeek-V4.1-Flash", contextLength: 0, outputLimit: 0, thinkingSupported: true},
	{modelID: "glm-5.2", displayName: "GLM-5.2", contextLength: 0, outputLimit: 0, thinkingSupported: true},
}
