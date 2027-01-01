// max_mode_test.go 覆盖 Trae Max 上下文开关的默认值、目录映射与 agent-v3 档位切换。
package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// preserveTraeConfig 保存并恢复全局配置，避免 Max 开关用例污染其它测试。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，隔离全局 traeConfig 的默认值与开关改动。
func preserveTraeConfig(t *testing.T) {
	t.Helper()
	cfgMu.Lock()
	previous := *traeCfg
	cfgMu.Unlock()
	t.Cleanup(func() {
		cfgMu.Lock()
		*traeCfg = previous
		cfgMu.Unlock()
	})
}

// setTraeMaxModeTest 直接设置全局 Max 开关，供请求构造测试切换开／关。
// [参数] enabled：true 开启，false 关闭。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，避免每个场景重复锁配置。
func setTraeMaxModeTest(enabled bool) {
	cfgMu.Lock()
	traeCfg.MaxModeEnabled = enabled
	cfgMu.Unlock()
}

// configureTraeTestYAML 把 YAML 文本包装成宿主 configure 请求并应用。
// [参数] t：当前测试；yaml：config_yaml 原始文本。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，统一配置解析测试的宿主请求形态。
func configureTraeTestYAML(t *testing.T, yaml string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"config_yaml": []byte(yaml)})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	configure(raw)
}

// TestTraeMaxModeConfigDefaultAndSwitch 验证 Max 开关默认开启、可显式关闭且缺少该键不重置。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，锁定默认开启语义与面板配置字段。
func TestTraeMaxModeConfigDefaultAndSwitch(t *testing.T) {
	preserveTraeConfig(t)
	cfgMu.Lock()
	traeCfg = defaultTraeConfig()
	cfgMu.Unlock()

	if !defaultTraeConfig().MaxModeEnabled || !loadedConfig().MaxModeEnabled {
		t.Fatal("默认配置必须开启 Max 模式")
	}
	configureTraeTestYAML(t, "checkin_auto: true\n")
	if !loadedConfig().MaxModeEnabled {
		t.Fatal("缺少 max_mode_enabled 的首次配置应保持默认开启")
	}
	configureTraeTestYAML(t, "max_mode_enabled: false\n")
	if loadedConfig().MaxModeEnabled {
		t.Fatal("max_mode_enabled: false 应关闭 Max 模式")
	}
	configureTraeTestYAML(t, "checkin_auto: true\n")
	if loadedConfig().MaxModeEnabled {
		t.Fatal("无关 reconfigure 不得把显式关闭冲回默认开启")
	}
	configureTraeTestYAML(t, "max_mode_enabled: true\n")
	if !loadedConfig().MaxModeEnabled {
		t.Fatal("max_mode_enabled: true 应开启 Max 模式")
	}

	found := false
	for _, field := range wbRegistration().Metadata.ConfigFields {
		if field.Name == "max_mode_enabled" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("max_mode_enabled 必须登记进 ConfigFields")
	}
}

// TestRawTraeMaxModeConfig 验证目录条目到 Max 会话参数的解析与缺省回退。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，覆盖 __max 明细、context_window_tokens.max 与默认常量回退。
func TestRawTraeMaxModeConfig(t *testing.T) {
	item := traeModelConfigInfo{
		ConfigName: "doubao",
		ModelDetailList: []traeModelDetailItem{
			{ModelName: "doubao__dev", MaxTokens: 32000},
			{ModelName: "doubao__max", MaxTokens: 128000},
		},
		ContextWindowTokens: traeModelContextWindowTokens{Dev: 200000, Max: 1000000},
	}
	cfg := rawTraeMaxModeConfig(item)
	if cfg.ModelName != "doubao__max" || cfg.ContextWindow != 1000000 || cfg.MaxOutputTokens != 128000 {
		t.Fatalf("rawTraeMaxModeConfig = %+v, want name=doubao__max ctx=1000000 max_tokens=128000", cfg)
	}
	fallback := rawTraeMaxModeConfig(traeModelConfigInfo{ConfigName: "fallback"})
	if fallback.ModelName != "fallback__max" {
		t.Fatalf("无 __max 明细时 ModelName = %q, want fallback__max", fallback.ModelName)
	}
	if fallback.ContextWindow != defaultTraeMaxContextTokens {
		t.Fatalf("无 context_window_tokens.max 时 ContextWindow = %d, want %d", fallback.ContextWindow, defaultTraeMaxContextTokens)
	}
	if fallback.MaxOutputTokens != defaultTraeMaxOutputTokens {
		t.Fatalf("无 __max 明细 max_tokens 时 MaxOutputTokens = %d, want %d", fallback.MaxOutputTokens, defaultTraeMaxOutputTokens)
	}
}

// TestFetchTraeModelsStoresMaxModeMapping 验证目录拉取只在 max_mode 标记时登记 Max 会话参数。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：更新，覆盖 fetchTraeModels 的 Max 参数登记与 max_mode 标记门控。
func TestFetchTraeModelsStoresMaxModeMapping(t *testing.T) {
	resetRawChatTestState(t)
	preserveTraeConfig(t)
	setTraeMaxModeTest(true)
	withTraeModelServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req traeModelDetailRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Function == traeCatalogSolo {
			_, _ = w.Write([]byte(`{"config_info_list":[
				{"config_name":"solo-only-model","display_config":{"display_name":"Solo"},"model_detail_list":[{"model_name":"solo-only-model__dev","max_tokens":32000}]},
				{"config_name":"solo-fallback-model","display_config":{"display_name":"Solo Fallback","max_mode":true},"model_detail_list":[{"model_name":"solo-fallback-model__dev","max_tokens":32000}]},
				{"config_name":"no-max-detail-model","display_config":{"display_name":"No Max"},"model_detail_list":[{"model_name":"no-max-detail-model__max","max_tokens":128000},{"model_name":"no-max-detail-model__dev","max_tokens":32000}]}
			]}`))
			return
		}
		_, _ = w.Write([]byte(`{"config_info_list":[{"config_name":"Doubao-Seed-2.1-Pro","display_config":{"display_name":"Seed 2.1 Pro","max_mode":true},"context_window_tokens":{"dev":200000,"max":1000000},"model_detail_list":[{"model_name":"Doubao-Seed-2.1-Pro__max","max_tokens":128000},{"model_name":"Doubao-Seed-2.1-Pro__dev","max_tokens":32000}]}]}`))
	})
	if _, err := fetchTraeModels(&traeAuth{Token: "test-token", UserID: "test-user"}); err != nil {
		t.Fatalf("fetchTraeModels: %v", err)
	}
	cfg, ok := traeMaxModeForConfig("Doubao-Seed-2.1-Pro")
	if !ok || cfg.ModelName != "Doubao-Seed-2.1-Pro__max" || cfg.ContextWindow != 1000000 || cfg.MaxOutputTokens != 128000 {
		t.Fatalf("Max 会话参数 = %+v ok=%v, want name=Doubao-Seed-2.1-Pro__max ctx=1000000 max_tokens=128000", cfg, ok)
	}
	fallback, ok := traeMaxModeForConfig("solo-fallback-model")
	if !ok || fallback.ModelName != "solo-fallback-model__max" || fallback.ContextWindow != defaultTraeMaxContextTokens || fallback.MaxOutputTokens != defaultTraeMaxOutputTokens {
		t.Fatalf("max_mode 回退参数 = %+v ok=%v, want 名称回退+默认窗口与输出上限", fallback, ok)
	}
	if _, ok := traeMaxModeForConfig("solo-only-model"); ok {
		t.Fatal("未标记 max_mode 的模型不应登记 Max 参数")
	}
	if _, ok := traeMaxModeForConfig("no-max-detail-model"); ok {
		t.Fatal("未标记 max_mode 但明细含 __max 的模型不应登记 Max 参数")
	}
}

// TestBuildTraeRequestSpecSwitchesMaxModel 验证开启 Max 时 create_agent_task 下发完整 Max 会话字段。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：更新，锁定 Max 协议字段组合、基础 model_name 与未支持模型回落行为。
func TestBuildTraeRequestSpecSwitchesMaxModel(t *testing.T) {
	resetRawChatTestState(t)
	preserveTraeConfig(t)
	setTraeMaxModeTest(true)
	storeTraeMaxModeConfig("Doubao-Seed-Code", traeMaxModeConfig{
		ModelName:       "Doubao-Seed-Code__max",
		ContextWindow:   1000000,
		MaxOutputTokens: 128000,
	})
	auth := &traeAuth{Token: "tok", UserID: "uid-123"}
	payload := map[string]any{
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
		"config_name": "Doubao-Seed-Code",
		"model":       "Doubao-Seed-Code",
	}

	spec, err := buildTraeRequestSpec(auth, payload, "https://example.test")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec: %v", err)
	}
	if spec.URL != "https://example.test"+traeAgentV3CreatePath {
		t.Fatalf("URL = %q, want create_agent_task", spec.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["config_name"] != "Doubao-Seed-Code" || body["model_name"] != "Doubao-Seed-Code" {
		t.Fatalf("config_name/model_name = %v/%v, want Doubao-Seed-Code/Doubao-Seed-Code", body["config_name"], body["model_name"])
	}
	if got, _ := body["mode_type"].(float64); got != traeMaxModeType {
		t.Fatalf("mode_type = %v, want %d", body["mode_type"], traeMaxModeType)
	}
	if body["model_selection_strategy"] != "max" {
		t.Fatalf("model_selection_strategy = %v, want max", body["model_selection_strategy"])
	}
	selection, _ := body["model_auto_selection"].(map[string]any)
	if selection == nil || selection["strategy"] != "max" {
		t.Fatalf("model_auto_selection = %v, want strategy=max", body["model_auto_selection"])
	}
	if got, _ := body["context_window_size"].(float64); got != 1000000 {
		t.Fatalf("context_window_size = %v, want 1000000", body["context_window_size"])
	}
	if got, _ := body["prompt_max_tokens"].(float64); got != defaultTraeMaxPromptTokens {
		t.Fatalf("prompt_max_tokens = %v, want %d", body["prompt_max_tokens"], defaultTraeMaxPromptTokens)
	}
	if got, _ := body["max_tokens"].(float64); got != 128000 {
		t.Fatalf("max_tokens = %v, want 128000", body["max_tokens"])
	}

	// 显式关闭 Max 开关时保持基础档位与既有字段。
	setTraeMaxModeTest(false)
	spec, err = buildTraeRequestSpec(auth, payload, "https://example.test")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec disabled: %v", err)
	}
	body = map[string]any{}
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("decode disabled body: %v", err)
	}
	if body["model_name"] != "Doubao-Seed-Code" {
		t.Fatalf("关闭开关后 model_name = %v, want Doubao-Seed-Code", body["model_name"])
	}
	if got, _ := body["mode_type"].(float64); got != 2 {
		t.Fatalf("关闭开关后 mode_type = %v, want 2", body["mode_type"])
	}
	for _, key := range []string{"model_selection_strategy", "model_auto_selection", "context_window_size", "prompt_max_tokens", "max_tokens"} {
		if _, exists := body[key]; exists {
			t.Fatalf("关闭开关后不应携带 %s", key)
		}
	}

	// 开启开关但模型不支持 Max 时仍保持基础档位与既有字段。
	setTraeMaxModeTest(true)
	noMaxPayload := map[string]any{
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
		"config_name": "No-Max-Model",
		"model":       "No-Max-Model",
	}
	spec, err = buildTraeRequestSpec(auth, noMaxPayload, "https://example.test")
	if err != nil {
		t.Fatalf("buildTraeRequestSpec no max: %v", err)
	}
	body = map[string]any{}
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("decode no max body: %v", err)
	}
	if body["model_name"] != "No-Max-Model" {
		t.Fatalf("不支持 Max 的模型 model_name = %v, want No-Max-Model", body["model_name"])
	}
	if got, _ := body["mode_type"].(float64); got != 2 {
		t.Fatalf("不支持 Max 的模型 mode_type = %v, want 2", body["mode_type"])
	}
}
