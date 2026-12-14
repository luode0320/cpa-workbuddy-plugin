package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// retrySpecs 构造一份最小工具清单。
// [参数] 无。
// [返回] 只含 read_file 的清单。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，零调用兜底测试基线。
func retrySpecs() []toolCallSpec {
	return []toolCallSpec{{Name: "read_file", Description: "读取文件"}}
}

// TestNeedsToolRetryActionable 校验带路径的动手诉求会触发兜底。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，锁定触发条件。
func TestNeedsToolRetryActionable(t *testing.T) {
	chat := &chatRequest{Messages: json.RawMessage(`[{"role":"user","content":"/etc/hostname 里是什么？"}]`)}
	if !needsToolRetry(retrySpecs(), chat) {
		t.Fatal("带路径的动手诉求应触发零调用兜底")
	}
}

// TestNeedsToolRetryAfterToolResult 校验回灌工具结果后不再触发兜底。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，排除正式收尾路径被误重发。
func TestNeedsToolRetryAfterToolResult(t *testing.T) {
	chat := &chatRequest{Messages: json.RawMessage(`[
		{"role":"user","content":"/etc/hostname 里是什么？"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"/etc/hostname\"}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"host-a"}
	]`)}
	if needsToolRetry(retrySpecs(), chat) {
		t.Fatal("已经出现工具返回时不能重发，否则每轮正式收尾都会被重发一次")
	}
}

// TestNeedsToolRetryNewTurnAfterResult 校验工具返回之后又提新诉求时仍会触发兜底。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，多轮新任务同样要兜底。
func TestNeedsToolRetryNewTurnAfterResult(t *testing.T) {
	chat := &chatRequest{Messages: json.RawMessage(`[
		{"role":"user","content":"/etc/hostname 里是什么？"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"/etc/hostname\"}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"host-a"},
		{"role":"user","content":"再读一下 /etc/os-release 的第一行"}
	]`)}
	if !needsToolRetry(retrySpecs(), chat) {
		t.Fatal("工具返回之后的新动手诉求应重新触发兜底")
	}
}

// TestNeedsToolRetryInfoQuestion 校验纯信息性问题不做兜底重发。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，避免正常回答被拖慢一倍。
func TestNeedsToolRetryInfoQuestion(t *testing.T) {
	chat := &chatRequest{Messages: json.RawMessage(`[{"role":"user","content":"goroutine 和线程有什么区别"}]`)}
	if needsToolRetry(retrySpecs(), chat) {
		t.Fatal("纯信息性问题不应重发，否则正常回答会被拖慢一倍")
	}
}

// TestNeedsToolRetryNoSpec 校验缺少工具或请求时不触发兜底。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，前置条件为空时必须零介入。
func TestNeedsToolRetryNoSpec(t *testing.T) {
	chat := &chatRequest{Messages: json.RawMessage(`[{"role":"user","content":"读一下 /etc/hostname"}]`)}
	if needsToolRetry(nil, chat) {
		t.Fatal("没带工具的请求不应该做零调用兜底")
	}
	if needsToolRetry(retrySpecs(), nil) {
		t.Fatal("空请求不应该做零调用兜底")
	}
}

// TestToolRetryHintMentionsFence 校验纠正指令明确要求只输出调用块。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，锁定纠正指令的关键约束。
func TestToolRetryHintMentionsFence(t *testing.T) {
	for _, want := range []string{"tool_call", "只能输出一个", "严格 JSON"} {
		if !strings.Contains(toolRetryHint, want) {
			t.Fatalf("纠正指令缺少 %q：%s", want, toolRetryHint)
		}
	}
}
