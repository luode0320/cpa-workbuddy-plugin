package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// applyDoubaoEffortFields 只写宿主可提取的原生字段。
//
// 上游三处私有字段不在这里写：宿主下发的请求体是客户端形态，没有 option 段，
// 写不进去；上游私有档位由 buildWorkOption 从生成模式统一写入。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，applier 写入行为断言。
func TestApplyDoubaoEffortFieldsWritesNativeFieldsOnly(t *testing.T) {
	cases := []struct {
		name  string
		shape thinkingShape
		level int
		check func(t *testing.T, doc map[string]any)
	}{
		{
			name:  "OpenAI 形态写顶层 reasoning_effort",
			shape: thinkingShapeOpenAI,
			level: 5,
			check: func(t *testing.T, doc map[string]any) {
				if doc["reasoning_effort"] != "high" {
					t.Fatalf("顶层 reasoning_effort 应为 high，实际为 %v", doc["reasoning_effort"])
				}
			},
		},
		{
			name:  "Claude 形态写 output_config.effort",
			shape: thinkingShapeClaude,
			level: 4,
			check: func(t *testing.T, doc map[string]any) {
				outputConfig, ok := doc["output_config"].(map[string]any)
				if !ok {
					t.Fatalf("应新建 output_config，实际为 %v", doc["output_config"])
				}
				if outputConfig["effort"] != "medium" {
					t.Fatalf("output_config.effort 应为 medium，实际为 %v", outputConfig["effort"])
				}
			},
		},
		{
			name:  "Responses 形态写 reasoning.effort",
			shape: thinkingShapeResponses,
			level: 6,
			check: func(t *testing.T, doc map[string]any) {
				reasoning, ok := doc["reasoning"].(map[string]any)
				if !ok {
					t.Fatalf("应新建 reasoning，实际为 %v", doc["reasoning"])
				}
				if reasoning["effort"] != "xhigh" {
					t.Fatalf("reasoning.effort 应为 xhigh，实际为 %v", reasoning["effort"])
				}
			},
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			doc := map[string]any{}
			applyDoubaoEffortFields(doc, item.shape, item.level)
			item.check(t, doc)

			// 1. 不得凭空造出 option 段：宿主请求体没有它。
			if _, exists := doc["option"]; exists {
				t.Fatalf("不应写入 option 段，实际为 %v", doc["option"])
			}
		})
	}
}

// ApplyThinking 必须按宿主给的档位改写请求体，并把宿主原生字段写回去。
//
// 这是插件对宿主思考能力的唯一接口：宿主在这里把归一后的档位交给插件，
// 插件把它写回宿主可提取的字段，token-usage-tracker 才能显示档位。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，applier 主流程断言。
func TestApplyThinkingWritesHostExtractableEffort(t *testing.T) {
	applier := &thinkingApplier{}
	if applier.Identifier() != providerName {
		t.Fatalf("Identifier 应为 %s，实际为 %s", providerName, applier.Identifier())
	}

	body := []byte(`{"model":"doubao-2.1-pro","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low"}`)
	resp, err := applier.ApplyThinking(context.Background(), pluginapi.ThinkingApplyRequest{
		Provider: providerName,
		Config:   pluginapi.ThinkingConfig{Mode: "level", Level: "high"},
		Body:     body,
	})
	if err != nil {
		t.Fatalf("ApplyThinking 返回错误：%v", err)
	}

	doc := map[string]any{}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("返回体不是合法 JSON：%v", err)
	}
	if doc["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort 应被改写为 high，实际为 %v", doc["reasoning_effort"])
	}
	if doc["model"] != "doubao-2.1-pro" {
		t.Fatalf("原有字段 model 不应丢失，实际为 %v", doc["model"])
	}
}

// 宿主给 none 或 auto 时插件不干预：豆包上游没有对应的私有档位。
//
// 强行折算会把「关闭思考」变成最低档思考，比不改更糟。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，不可映射档位保持原样。
func TestApplyThinkingKeepsBodyWhenEffortUnmappable(t *testing.T) {
	applier := &thinkingApplier{}
	body := []byte(`{"model":"doubao-2.1-pro","reasoning_effort":"low"}`)

	for _, mode := range []string{"none", "auto"} {
		resp, err := applier.ApplyThinking(context.Background(), pluginapi.ThinkingApplyRequest{
			Provider: providerName,
			Config:   pluginapi.ThinkingConfig{Mode: mode},
			Body:     body,
		})
		if err != nil {
			t.Fatalf("mode=%s 时返回错误：%v", mode, err)
		}
		if string(resp.Body) != string(body) {
			t.Fatalf("mode=%s 时不应改写请求体，实际为 %s", mode, string(resp.Body))
		}
	}
}
