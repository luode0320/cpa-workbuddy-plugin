// reasoning.go 实现不同模型家族的思考档位归一规则。
package main

import "strings"

const (
	// reasoningModeNone 表示模型不属于任何已知思考家族。
	reasoningModeNone = ""
	// reasoningModeThinking 表示模型使用 thinking 开关字段。
	reasoningModeThinking = "thinking"
	// reasoningModeLowHigh 表示模型只接受 low 或 high 两档。
	reasoningModeLowHigh = "low_high"
	// reasoningModeEffort 表示模型接受 low、medium、high 三档。
	reasoningModeEffort = "effort"
	// thinkingTypeEnabled 是开启思考的取值。
	thinkingTypeEnabled = "enabled"
	// thinkingTypeDisabled 是关闭思考的取值。
	thinkingTypeDisabled = "disabled"
	// effortLevelLow 是最低档位。
	effortLevelLow = "low"
	// effortLevelMedium 是中档位。
	effortLevelMedium = "medium"
	// effortLevelHigh 是最高档位。
	effortLevelHigh = "high"
)

// effortLevels 是上游支持的思考强度档位，按由弱到强排序，下标即等级。
var effortLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// offLevels 是关闭思考的档位字样。
var offLevels = []string{"off", "none", "disabled"}

// thinkingParam 是对上上游的 thinking 开关参数。
type thinkingParam struct {
	// Type 是开关类型：enabled 或 disabled。
	Type string `json:"type"`
}

// reasoningEffort 是思考档位归一结果，作为请求体扁平字段写入。
type reasoningEffort struct {
	// Thinking 是 deepseek 与 doubao 家族的开关字段。
	Thinking *thinkingParam `json:"thinking,omitempty"`
	// ReasoningEffort 是其余家族的档位字段。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// reasoningModelBase 取模型标识的基础名：去掉命名空间、转小写并把点替换为连字符。
// [参数] model：客户端请求的模型标识。
// [返回] string：归一后的模型基础名。
// 最近修改时间：2026-12-21；改动原因：TASK-02 对齐 EXT-01 的模型家族判定。
func reasoningModelBase(model string) string {
	base := strings.TrimSpace(model)
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	base = strings.ToLower(base)
	return strings.ReplaceAll(base, ".", "-")
}

// hasAnyPrefix 判断字符串是否以任一前缀开头。
// [参数] s：待判定字符串；prefixes：前缀列表。
// [返回] bool：命中任一前缀时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供模型前缀匹配辅助。
func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// reasoningModeFor 按模型基础名判定所属思考家族。
// [参数] model：客户端请求的模型标识。
// [返回] string：家族模式常量。
// 最近修改时间：2026-12-21；改动原因：TASK-02 对齐 EXT-01 的三类家族映射。
func reasoningModeFor(model string) string {
	base := reasoningModelBase(model)
	switch {
	case hasAnyPrefix(base, "sn-deepseek-", "deepseek-", "sn-doubao-", "doubao-"):
		return reasoningModeThinking
	case hasAnyPrefix(base, "sn-glm-5-3", "glm-5-3", "sn-kimi-k3", "kimi-k3"):
		return reasoningModeLowHigh
	case hasAnyPrefix(base, "sn-sensenova-", "raccoon-"):
		return reasoningModeEffort
	default:
		return reasoningModeNone
	}
}

// isOffLevel 判断档位字样是否表示关闭思考。
// [参数] level：已转小写的档位字样。
// [返回] bool：属于关闭档位时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供关闭档位判定。
func isOffLevel(level string) bool {
	for _, item := range offLevels {
		if level == item {
			return true
		}
	}
	return false
}

// effortRank 返回档位在思考强度序列中的等级，未知档位返回 -1。
// [参数] level：已转小写的档位字样。
// [返回] int：等级下标或 -1。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供档位等级换算。
func effortRank(level string) int {
	for idx, item := range effortLevels {
		if level == item {
			return idx
		}
	}
	return -1
}

// normalizeReasoning 按模型家族把客户端请求的思考档位归一为上游可接受的形式。
// [参数] model：客户端请求的模型标识；effort：客户端请求的思考档位（可为空）。
// [返回] reasoningEffort：归一后的 thinking 或 reasoning_effort 字段，未命中时为零值。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现三类模型家族的思考档位映射。
func normalizeReasoning(model, effort string) reasoningEffort {
	mode := reasoningModeFor(model)
	if mode == reasoningModeNone {
		return reasoningEffort{}
	}
	level := strings.ToLower(strings.TrimSpace(effort))
	if level == "" {
		return reasoningEffort{}
	}
	if isOffLevel(level) {
		switch mode {
		case reasoningModeThinking:
			return reasoningEffort{Thinking: &thinkingParam{Type: thinkingTypeDisabled}}
		case reasoningModeLowHigh:
			return reasoningEffort{ReasoningEffort: effortLevelLow}
		default:
			return reasoningEffort{}
		}
	}
	rank := effortRank(level)
	if rank < 0 {
		return reasoningEffort{}
	}
	switch mode {
	case reasoningModeThinking:
		return reasoningEffort{Thinking: &thinkingParam{Type: thinkingTypeEnabled}}
	case reasoningModeLowHigh:
		if rank <= 1 {
			return reasoningEffort{ReasoningEffort: effortLevelLow}
		}
		return reasoningEffort{ReasoningEffort: effortLevelHigh}
	default:
		switch {
		case rank <= 1:
			return reasoningEffort{ReasoningEffort: effortLevelLow}
		case rank == 2:
			return reasoningEffort{ReasoningEffort: effortLevelMedium}
		default:
			return reasoningEffort{ReasoningEffort: effortLevelHigh}
		}
	}
}
