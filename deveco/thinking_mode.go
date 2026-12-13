package main

import "strings"

// 上游 thinking_mode 的取值形态。
const (
	// thinkingModeOn 表示上游固定开启思考推理。
	thinkingModeOn = "on"
	// thinkingModeConfigurable 表示上游允许客户端决定是否开启思考推理。
	thinkingModeConfigurable = "configurable"
	// thinkingModeOff 表示上游不支持思考推理。
	thinkingModeOff = "off"
	// thinkingModeAuto 表示插件不干预思考开关，由上游自行决定。
	//
	// 这是插件侧的默认策略：上游在未声明 thinking 时会自行选择，
	// 实测该形态响应稳定、无思维链、耗时与显式开启相当；
	// 插件无条件注入 enabled 反而让每个请求都背上最重的推理开销。
	thinkingModeAuto = "auto"
)

// upstreamThinkingEnabled 是上游唯一接受的思考开关取值。
const upstreamThinkingEnabled = "enabled"

// upstreamThinkingTypeKey 是请求体里的思考开关字段名。
const upstreamThinkingTypeKey = "thinking"

// thinkingSupportedByMode 判断上游声明的 thinking_mode 是否允许开启思考推理。
//
// [参数] mode 上游 thinking_mode 原始取值。
// [返回] bool：是否支持思考推理。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增思考能力判定。
func thinkingSupportedByMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case thinkingModeOn, thinkingModeConfigurable:
		return true
	default:
		return false
	}
}

// normalizeThinkingMode 把上游 thinking_mode 归一化成内部形态。
//
// [参数] mode 上游 thinking_mode 原始取值。
// [返回] string：归一化后的取值；无法识别时为空串。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增思考能力判定。
func normalizeThinkingMode(mode string) string {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	switch trimmed {
	case thinkingModeOn, thinkingModeConfigurable, thinkingModeOff:
		return trimmed
	default:
		return ""
	}
}
