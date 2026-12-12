package main

import (
	"encoding/json"
	"testing"
)

// 本文件锁定上游菜单里「同一字段既有字符串又有数字」的兼容行为。
//
// 2026-12-12 生产实测：item_id 以数字形态返回，字段声明成 string 时整份菜单
// json.Unmarshal 直接失败，工作模式目录刷新全挂（日志「菜单解析失败：json:
// cannot unmarshal number into Go struct field ... item_id of type string」）。
// 因此这里用真实上游形态的夹具把 catalogFlexString 钉住。

// TestCatalogFlexStringAcceptsBothShapes 校验 flexString 同时接受字符串与数字。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:45:00；改动原因：新增，锁定 item_id 数字形态兼容。
func TestCatalogFlexStringAcceptsBothShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "字符串形态", raw: `"31"`, want: "31"},
		{name: "数字形态", raw: "31", want: "31"},
		{name: "零值数字", raw: "0", want: "0"},
		{name: "空字符串", raw: `""`, want: ""},
		{name: "null", raw: "null", want: ""},
		{name: "带空格字符串", raw: `"  deepseek  "`, want: "deepseek"},
	}
	for _, tc := range cases {
		var got catalogFlexString
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
			t.Errorf("%s: 应能解码 %s，实际报错 %v", tc.name, tc.raw, err)
			continue
		}
		if got.String() != tc.want {
			t.Errorf("%s: 期望 %q，实际 %q", tc.name, tc.want, got.String())
		}
	}

	// 布尔与对象都不属于该字段的合法形态，必须报错而不是静默吞掉。
	for _, bad := range []string{"true", `{"a":1}`} {
		var got catalogFlexString
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("非法形态 %s 应报错，实际得到 %q", bad, got.String())
		}
	}
}

// TestWorkAliasesFromMenuAcceptsNumericItemID 校验数字 item_id 的真实菜单仍能解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:45:00；改动原因：新增，复现并锁定生产解析失败缺陷。
func TestWorkAliasesFromMenuAcceptsNumericItemID(t *testing.T) {
	// 夹具刻意贴近生产返回：item_id 是数字，model_extra_params 的窗口值也是数字。
	menu := map[string]any{"mode_list": map[string]any{"item_list": []any{
		map[string]any{"agent_mode": 1, "mode_id": 3, "model_list": map[string]any{"item_list": []any{
			map[string]any{
				"model_item_key":         "person-deepseek-v4-1-flash-261017",
				"item_id":                31,
				"name":                   "DeepSeek V4.1 Flash",
				"sub_title_name":         "速度快、额度低",
				"model_extra_params":     map[string]any{"memory_profile": "300k_230", "total_window_size": 300000},
				"reasoning_effort_config": map[string]any{"default_level": 5, "option_list": []any{
					map[string]any{"level": 3, "name": "低"},
					map[string]any{"level": 5, "name": "高"},
				}},
			},
			// 数字键 + 无展示名：必须回退到 doubao-<item_id>。
			map[string]any{"model_item_key": 987654, "item_id": 77},
		}}},
	}}}
	raw, errMarshal := json.Marshal(map[string]any{
		"code": 0,
		"data": map[string]any{"entry_list": []any{
			map[string]any{"active_switch_conf": map[string]any{"use_menu_conf_v2": true, "menu_conf_v2": menu}},
		}},
	})
	if errMarshal != nil {
		t.Fatalf("夹具构造失败：%v", errMarshal)
	}

	var resp workBriefResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("数字形态的真实菜单必须能解析，实际报错：%v", err)
	}
	aliases := workAliasesFromMenu(resp)
	if len(aliases) != 2 {
		t.Fatalf("应有 2 条别名，实际 %d 条：%+v", len(aliases), aliases)
	}

	byID := make(map[string]modelAlias, len(aliases))
	for _, a := range aliases {
		byID[a.ID] = a
	}
	flash, ok := byID["deepseek-v4-flash"]
	if !ok {
		t.Fatalf("契约 ID deepseek-v4-flash 缺失，实际 %v", byID)
	}
	// 数字形态的窗口值必须按字面量带出，不能变成空串。
	if flash.TotalWindow != "300000" {
		t.Errorf("上下文窗口应为 300000，实际 %q", flash.TotalWindow)
	}
	if flash.MemoryProfile != "300k_230" {
		t.Errorf("记忆档位应为 300k_230，实际 %q", flash.MemoryProfile)
	}
	if flash.ReasoningEffort != "5" {
		t.Errorf("默认推理档位应为 5，实际 %q", flash.ReasoningEffort)
	}

	// 数字键没有可用展示名时回退 doubao-<item_id>，不能整个消失。
	if _, ok := byID["doubao-77"]; !ok {
		t.Errorf("数字键应回退 doubao-77，实际 %v", byID)
	}
}
