package main

// upstreamDeveloperRole 是宿主会保留、但上游枚举不接受的角色。
const upstreamDeveloperRole = "developer"

// upstreamSystemRole 是上游枚举接受的等价角色。
const upstreamSystemRole = "system"

// normalizeMessageRoles 把请求体 messages 里的 developer 角色改成 system。
//
// [参数] obj 已解析的请求体。
// [返回] int 被改写的消息条数。
// 最近修改时间：2026-12-13 15:45:00；改动原因：新增 developer 角色归一化，修复上游 400。
func normalizeMessageRoles(obj map[string]any) int {
	messages, ok := obj["messages"].([]any)
	if !ok {
		return 0
	}
	changed := 0
	// 1. 逐条消息改写角色取值。
	for _, item := range messages {
		// 1.1 取出单条消息对象。
		message, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		// 1.2 取出角色字段。
		role, isString := message["role"].(string)
		if !isString || role != upstreamDeveloperRole {
			continue
		}
		message["role"] = upstreamSystemRole
		changed++
	}
	return changed
}
