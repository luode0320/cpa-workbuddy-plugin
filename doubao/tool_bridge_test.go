package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestToolBridge 校验方案二拍板结论：忽略外层工具并把命令行内部工具过程降级为思考块。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 23:45:00；改动原因：新增，按 TASK-17 拍板方案二验证工具桥行为。
func TestToolBridge(t *testing.T) {
	chatForm := json.RawMessage(`[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`)
	if got := parseToolSpecs(chatForm); got != nil {
		t.Fatalf("方案二不应承接外层工具声明，实际 %+v", got)
	}
	flatForm := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object"}}]`)
	if got := parseToolSpecs(flatForm); got != nil {
		t.Fatalf("方案二不应解析扁平外层工具声明，实际 %+v", got)
	}
	if got := parseToolSpecs(nil); got != nil {
		t.Fatalf("空工具声明应返回 nil，实际 %+v", got)
	}
	if got := toolSpecsForRequest(&chatRequest{Tools: chatForm}); got != nil {
		t.Fatalf("带 tools 的请求不应启用外层工具，实际 %+v", got)
	}
	if got := toolSpecsForRequest(&chatRequest{Tools: chatForm, ToolChoice: json.RawMessage(`"auto"`)}); got != nil {
		t.Fatalf("tool_choice=auto 也不应启用外层工具，实际 %+v", got)
	}
	if got := toolSpecsForRequest(nil); got != nil {
		t.Fatalf("空请求不应启用外层工具，实际 %+v", got)
	}

	sample := strings.Join([]string{
		`{"type":"assistant","session_id":"s-scheme2","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"tu-1","name":"Read","input":{"file_path":"note.txt"}}]}}`,
		`{"type":"user","session_id":"s-scheme2","message":{"id":"m2","role":"user","content":[{"type":"tool_result","tool_use_id":"tu-1","is_error":false,"content":[{"type":"text","text":"WORKDIR-FACT-7391"}]}]}}`,
		`{"type":"assistant","session_id":"s-scheme2","message":{"id":"m3","role":"assistant","content":[{"type":"tool_use","id":"tu-2","name":"Bash","input":{"command":"echo host"}}]}}`,
		`{"type":"user","session_id":"s-scheme2","message":{"id":"m4","role":"user","content":[{"type":"tool_result","tool_use_id":"tu-2","is_error":true,"content":[{"type":"text","text":"denied"}]}]}}`,
		`{"type":"stream_event","session_id":"s-scheme2","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"note.txt 内容为 WORKDIR-FACT-7391"}}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s-scheme2","result":{"type":"text","content":"note.txt 内容为 WORKDIR-FACT-7391"}}`,
	}, "\n")
	events := make([]parsedStreamEvent, 0, 8)
	result, errParse := parseStreamJSON(strings.NewReader(sample), 8192, func(ev parsedStreamEvent) {
		events = append(events, ev)
	})
	if errParse != nil {
		t.Fatalf("解析命令行内部工具事件失败：%v", errParse)
	}
	for _, want := range []string{
		"开始执行命令工具 Read",
		"命令工具 Read 执行完成",
		"开始执行命令工具 Bash",
		"命令工具 Bash 执行失败",
	} {
		if !strings.Contains(result.Thinking, want) {
			t.Fatalf("内部工具过程应降级为思考块，缺少 %q：%q", want, result.Thinking)
		}
	}
	thinkingCount := 0
	for _, ev := range events {
		if ev.Kind == "thinking" {
			thinkingCount++
		}
	}
	if thinkingCount != 4 {
		t.Fatalf("应按工具过程产生 4 条思考块，实际 %d：%+v", thinkingCount, events)
	}
	if len(events) == 0 || events[0].Kind != "thinking" {
		t.Fatalf("思考块应先于正文增量下发：%+v", events)
	}
	if !strings.Contains(result.Text, "WORKDIR-FACT-7391") {
		t.Fatalf("最终正文应保留命令行回答：%+v", result)
	}
	if strings.Contains(result.Thinking, "WORKDIR-FACT-7391") || strings.Contains(result.Thinking, "denied") {
		t.Fatalf("工具返回内容不应复制到思考块，只保留过程与状态：%q", result.Thinking)
	}
}
