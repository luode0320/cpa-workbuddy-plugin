package main

// thinking_bridge.go 把宿主下发的思考档位接进豆包上游的私有档位字段。
//
// 为什么需要这一层：宿主把思考档位写进请求体（顶层 reasoning_effort /
// output_config.effort / reasoning.effort），但插件的生成模式是从模型别名
// 展开出来的静态值，两者不是同一份数据。少了这次读取，
// 用户在客户端选的档位不会真正作用到上游，只模型别名的固定档。
//
// 桥接点唯一：生成模式的 ReasoningEffort 是 buildWorkOption 里三处
// 上游私有字段的唯一来源，档位在这里落一次就够。
//
// 最近修改时间：2026-12-14 02:00:00；改动原因：新增，宿主档位接进上游私有字段。

import (
	"encoding/json"
	"strconv"
	"strings"
)

// hostEffortFromPayload 从宿主下发的请求体里读出思考档位。
//
// 三种形态的档位位置不同：OpenAI 在顶层 reasoning_effort，
// Claude 在 output_config.effort，Responses 在 reasoning.effort。
// 读到的值是宿主档位名（minimal / low / medium / high / xhigh / max），
// 也可能是上游私有数字档位的字符串形态。
//
// 没有档位时返回空串：调用方据此保留模型别名的默认档，不做干预。
// [参数] body: 宿主下发的请求体原文。
// [返回] 宿主档位名；未携带档位时返回空串。
// 最近修改时间：2026-12-14 02:00:00；改动原因：新增，读取宿主档位。
func hostEffortFromPayload(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	doc := map[string]any{}
	if errUnmarshal := json.Unmarshal(body, &doc); errUnmarshal != nil {
		return ""
	}
	// 1. 按三种形态各读一次：谁先命中用谁。
	if effort := effortOfString(doc["reasoning_effort"]); effort != "" {
		return effort
	}
	if outputConfig, ok := doc["output_config"].(map[string]any); ok {
		if effort := effortOfString(outputConfig["effort"]); effort != "" {
			return effort
		}
	}
	if reasoning, ok := doc["reasoning"].(map[string]any); ok {
		if effort := effortOfString(reasoning["effort"]); effort != "" {
			return effort
		}
	}
	return ""
}

// effortOfString 从档位字段里取出可用的档位文本。
//
// 字段可能是字符串或数字：宿主写的是档位名，
// 但部分客户端会直接塞数字档位，两种都要认。
// [参数] raw: 档位字段原始值。
// [返回] 档位文本；无法识别时返回空串。
// 最近修改时间：2026-12-14 02:00:00；改动原因：新增，档位字段取值。
func effortOfString(raw any) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case float64:
		// JSON 数字统一解成 float64，档位是整数，转成整数文本。
		return strings.TrimSpace(strconv.Itoa(int(value)))
	case int:
		return strings.TrimSpace(strconv.Itoa(value))
	}
	return ""
}

// applyHostEffort 把宿主档位写进生成模式。
//
// 档位换算沿用插件既有的档位表（minimal 2 / low 3 / medium 4 /
// high 5 / xhigh 6 / max 7），与上游私有数字档位一一对应。
//
// 换算不出有效档位时保留原样：宿主给的是 none 或 auto 时，
// 上游没有对应的私有档位，强行折算会把「关闭思考」变成最低档思考。
// [参数] mode: 生成模式；body: 宿主下发的请求体原文。
// [返回] 写好档位的生成模式。
// 最近修改时间：2026-12-14 02:00:00；改动原因：新增，宿主档位写入生成模式。
func applyHostEffort(mode generationMode, body []byte) generationMode {
	effort := hostEffortFromPayload(body)
	if effort == "" {
		return mode
	}
	level := catalogEffortLevelFrom(effort)
	if level <= 0 {
		return mode
	}
	mode.ReasoningEffort = strconv.Itoa(level)
	return mode
}
