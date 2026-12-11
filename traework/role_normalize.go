// role_normalize.go 负责把上游不接受的消息角色在出站前归一化。
//
// Codex 用 wire_api=responses，system prompt 以 developer 角色发出；Trae 上游在
// 角色层拒绝 developer，返回 HTTP 200 + 0 token 空响应并触发客户端重试风暴。
// 归一化只在构造出站请求体前改写 role 一个字段，语义与 workbuddy 同名函数一致。
package main

import "strings"

// developerRole / systemRole 收敛成常量，让归一化与测试共用同一字面串。
const (
	developerRole = "developer"
	systemRole    = "system"
)

// normalizeDeveloperRoleInPlace 把 messages[].role 的 developer 改写为 system。
//
// 只动 role 一个字段：content、tool_calls、name 等其余字段原样保留。
// 角色比较用 EqualFold，客户端大小写漂移（Developer / DEVELOPER）同样归一化。
//
// [参数] msgs：客户端消息列表（openAIRequest.Messages）。
// [返回] true 表示至少改写了一条消息。
func normalizeDeveloperRoleInPlace(msgs []map[string]any) bool {
	changed := false
	for _, msg := range msgs {
		role, _ := msg["role"].(string)
		if !strings.EqualFold(strings.TrimSpace(role), developerRole) {
			continue
		}
		msg["role"] = systemRole
		changed = true
	}
	return changed
}
