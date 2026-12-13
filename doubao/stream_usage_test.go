package main

// stream_usage_test.go 覆盖流式终止帧用量与宿主思考档位桥接。
//
// 为什么这两块要放同一个文件：它们是同一件事的两端——
// 宿主把思考档位交给插件，插件把档位写进上游私有字段，
// 同时把用量写进终止帧；两侧都靠「宿主可观测的原生字段」闭环。

import (
	"encoding/json"
	"testing"
)

// streamStopFrameWithUsage 必须在终止帧顶层带 usage。
//
// 宿主的流式用量统计有两道门：帧里没有 "usage" 键就整体跳过解析分支，
// 帧里有 usage 但没有 token 字段同样判为无用量。两条门都要过。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，终止帧用量断言。
func TestStreamStopFrameWithUsageCarriesTokenCounts(t *testing.T) {
	payload := streamStopFrameWithUsage("doubao-2.1-pro", resumePoint{}, "你好", "世界")
	if len(payload) == 0 {
		t.Fatal("终止帧不应为空")
	}

	doc := map[string]any{}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("终止帧不是合法 JSON：%v", err)
	}

	usage, ok := doc["usage"].(map[string]any)
	if !ok {
		t.Fatalf("终止帧顶层应带 usage 对象，实际为 %v", doc["usage"])
	}
	for _, field := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if _, exists := usage[field]; !exists {
			t.Fatalf("usage 缺少字段 %s，实际为 %v", field, usage)
		}
	}
	if estimated, _ := usage["estimated"].(bool); !estimated {
		t.Fatal("usage 应标记 estimated=true，与实测值区分")
	}

	// 1. 用量必须来自真实文本估算：空文本会估算成 0，这里两侧都有内容。
	if total, _ := usage["total_tokens"].(float64); total <= 0 {
		t.Fatalf("total_tokens 应大于 0，实际为 %v", usage["total_tokens"])
	}
	// 2. 总量必须等于两侧之和，不能只报其中一项。
	promptTokens, _ := usage["prompt_tokens"].(float64)
	completionTokens, _ := usage["completion_tokens"].(float64)
	if total, _ := usage["total_tokens"].(float64); total != promptTokens+completionTokens {
		t.Fatalf("total_tokens=%v 应等于 prompt_tokens=%v + completion_tokens=%v",
			total, promptTokens, completionTokens)
	}
}

// 终止帧必须保住续接点：视频两段式全靠这三个字段续接。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，续接点不被 usage 挤掉。
func TestStreamStopFrameWithUsageKeepsResumePoint(t *testing.T) {
	resume := resumePoint{ConversationID: "conv-1", SectionID: "sec-1", MessageIndex: 3}
	payload := streamStopFrameWithUsage("doubao-2.1-pro", resume, "prompt", "completion")
	if len(payload) == 0 {
		t.Fatal("终止帧不应为空")
	}

	doc := map[string]any{}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("终止帧不是合法 JSON：%v", err)
	}
	if doc["conversation_id"] != "conv-1" {
		t.Fatalf("conversation_id 应为 conv-1，实际为 %v", doc["conversation_id"])
	}
	if doc["section_id"] != "sec-1" {
		t.Fatalf("section_id 应为 sec-1，实际为 %v", doc["section_id"])
	}
	if index, _ := doc["message_index"].(float64); index != 3 {
		t.Fatalf("message_index 应为 3，实际为 %v", doc["message_index"])
	}
	if _, exists := doc["usage"]; !exists {
		t.Fatal("终止帧应同时带 usage")
	}

	// 1. 结束原因仍是 stop：客户端靠它判断流结束。
	choices, ok := doc["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("终止帧应带 choices，实际为 %v", doc["choices"])
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		t.Fatalf("choice 不是对象：%v", choices[0])
	}
	if choice["finish_reason"] != "stop" {
		t.Fatalf("finish_reason 应为 stop，实际为 %v", choice["finish_reason"])
	}
}

// applyHostEffort 必须把三种形态的宿主档位换算成豆包私有档位。
//
// 三种形态的档位位置不同：OpenAI 在顶层 reasoning_effort，
// Claude 在 output_config.effort，Responses 在 reasoning.effort。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，三形态档位换算断言。
func TestApplyHostEffortMapsLevelToUpstreamEffort(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "OpenAI 顶层 reasoning_effort",
			body: `{"reasoning_effort":"high"}`,
			want: "5",
		},
		{
			name: "Claude output_config.effort",
			body: `{"output_config":{"effort":"medium"}}`,
			want: "4",
		},
		{
			name: "Responses reasoning.effort",
			body: `{"reasoning":{"effort":"xhigh"}}`,
			want: "6",
		},
		{
			name: "数字档位",
			body: `{"reasoning_effort":5}`,
			want: "5",
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			mode := applyHostEffort(textMode(), []byte(item.body))
			if mode.ReasoningEffort != item.want {
				t.Fatalf("档位应为 %s，实际为 %s", item.want, mode.ReasoningEffort)
			}
		})
	}
}

// 宿主没给档位时保留模型别名的默认档，不能被空值覆盖。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，缺档位不干预。
func TestApplyHostEffortKeepsDefaultWhenAbsent(t *testing.T) {
	base := generationMode{Skill: 0, Kind: "text", ReasoningEffort: "4"}

	mode := applyHostEffort(base, []byte(`{"model":"doubao-2.1-pro","messages":[]}`))
	if mode.ReasoningEffort != "4" {
		t.Fatalf("无档位时应保留默认 4，实际为 %s", mode.ReasoningEffort)
	}

	// 1. 空请求体同样按「无档位」处理。
	mode = applyHostEffort(base, nil)
	if mode.ReasoningEffort != "4" {
		t.Fatalf("空请求体时应保留默认 4，实际为 %s", mode.ReasoningEffort)
	}

	// 2. 非法 JSON 也不能把默认档冲掉。
	mode = applyHostEffort(base, []byte(`{not json`))
	if mode.ReasoningEffort != "4" {
		t.Fatalf("非法 JSON 时应保留默认 4，实际为 %s", mode.ReasoningEffort)
	}
}

// none / auto / 未知档位不能映射成数字档位。
//
// 豆包上游没有「关闭思考」的档位，把 none 折算成 2 会让用户以为关掉了思考，
// 实际得到最低档思考，比不改更糟。auto 同理：上游默认档由工作模式菜单决定。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，不可映射档位不干预。
func TestApplyHostEffortIgnoresUnmappableLevels(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "none", body: `{"reasoning_effort":"none"}`},
		{name: "auto", body: `{"reasoning_effort":"auto"}`},
		{name: "未知档位", body: `{"reasoning_effort":"turbo"}`},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			base := generationMode{Skill: 0, Kind: "text", ReasoningEffort: "4"}
			mode := applyHostEffort(base, []byte(item.body))
			if mode.ReasoningEffort != "4" {
				t.Fatalf("%s 不应改写档位，实际为 %s", item.name, mode.ReasoningEffort)
			}
		})
	}
}

// 宿主档位必须落到上游三处私有字段，且三处取值一致。
//
// 三处字段类型不同：两个字符串一个整数。任一处不一致，上游会按其中一处的
// 值回落默认档，用户以为设了档位却没生效。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，上游三处字段一致性断言。
func TestBuildWorkOptionUsesHostEffort(t *testing.T) {
	mode := applyHostEffort(textMode(), []byte(`{"reasoning_effort":"high"}`))
	if mode.ReasoningEffort != "5" {
		t.Fatalf("宿主档位应换算为 5，实际为 %s", mode.ReasoningEffort)
	}

	option := buildWorkOption(Config{}, &StoredAuth{}, mode, "msg-1", true)

	if option.ConversationInitExt == nil {
		t.Fatal("工作模式应带 conversation_init_ext")
	}
	if option.ConversationInitExt.ReasoningEffort != "5" {
		t.Fatalf("conversation_init_ext.reasoning_effort 应为 5，实际为 %s",
			option.ConversationInitExt.ReasoningEffort)
	}
	if option.ModelConfig.ReasoningEffort != 5 {
		t.Fatalf("model_config.reasoning_effort 应为 5，实际为 %d",
			option.ModelConfig.ReasoningEffort)
	}
	if option.AggregateParams.ReasoningEffort != "5" {
		t.Fatalf("aggregate_params.reasoning_effort 应为 5，实际为 %s",
			option.AggregateParams.ReasoningEffort)
	}
}
