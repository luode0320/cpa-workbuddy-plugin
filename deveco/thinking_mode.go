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
