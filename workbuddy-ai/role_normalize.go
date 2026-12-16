// role_normalize.go 负责把上游不接受的消息角色在出站前归一化。
//
// # 背景（2026-12-17 生产实测）
//
// workbuddy-ai-provider（国际版 www.workbuddy.ai）接入 Codex 后请求 100% 失败，
// 生产日志只有一行
//
//	[workbuddy-ai] channel-level block (11128 unapproved channel)
//
// 上游文案把原因说成「渠道未获批准」，实测与账号、域名、请求头、并发都无关。
// 一手二分证据（同一 token、同一 endpoint、同一模型，唯一变量是消息角色）：
//
//	role=developer + Codex 身份行   → 400 / 11128
//	role=developer + 空内容          → 400 / 11128
//	role=developer 出现在任意位置     → 400 / 11128
//	role=system    + 同一 Codex 身份行 → 200
//	role=user      + 同一 Codex 身份行 → 200
//	role=tool（带 tool_calls 配对）   → 200
//	多模态 content 数组 / 超长上下文   → 200
//
// 结论：上游在**角色层**就拒绝 developer，与内容无关——内容风控根本没有机会
// 介入，这也解释了为什么按内容做的全部消融都失败。
//
// OpenAI 的 developer 角色本就是 system 的别名（2024-12 规范），因此出站前
// 归一化为 system 语义等价。Codex 真实 142KB 请求体仅做这一处替换后上游 200，
// 其余字节未动。
//
// 与国内版 workbuddy 的差异：CN 版已有同名同实现的 role_normalize.go，
// 国际版此前缺失，导致 Codex 流量在两个插件间行为不一致。本文件是该能力的
// 对齐实现，行为与 CN 版保持一致。
package main

import "strings"

// developerRole / systemRole 收敛成常量，让归一化与测试共用同一字面串，
// 避免后续重构时散落的字符串字面量失配。
const (
	developerRole = "developer"
	systemRole    = "system"
)

// normalizeDeveloperRoleInPlace 把 messages[].role 的 developer 改写为 system。
//
// 只动 role 一个字段：content、tool_calls、name 等其余字段原样保留，避免在
// 上游拒绝的字段之外引入任何行为变化。角色比较用 EqualFold，客户端大小写
// 漂移（Developer / DEVELOPER）同样归一化。
//
// [参数] obj：已解析的请求体（chat completions 形态）。
// [返回] true 表示至少改写了一条消息。
func normalizeDeveloperRoleInPlace(obj map[string]any) bool {
	messages, ok := obj["messages"].([]any)
	if !ok || len(messages) == 0 {
		return false
	}
	changed := false
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if !strings.EqualFold(strings.TrimSpace(role), developerRole) {
			continue
		}
		msg["role"] = systemRole
		changed = true
	}
	return changed
}
