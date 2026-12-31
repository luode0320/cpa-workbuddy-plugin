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

// TestRawMaxModelName 验证仅提取 __max 档位并忽略 __dev 档位。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，确保 Max 档位来自目录真实明细。
func TestRawMaxModelName(t *testing.T) {
	details := []traeModelDetailItem{
		{ModelName: "doubao__dev", MaxTokens: 32000},
		{ModelName: "doubao__max", MaxTokens: 128000},
	}
	if got := rawMaxModelName(details); got != "doubao__max" {
		t.Fatalf("rawMaxModelName = %q, want doubao__max", got)
	}
	if got := rawMaxModelName([]traeModelDetailItem{{ModelName: "doubao__dev"}}); got != "" {
		t.Fatalf("rawMaxModelName without max = %q, want empty", got)
	}
}

// TestFetchTraeModelsStoresMaxModeMapping 验证目录拉取只在 max_mode 标记时登记 __max 档位。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，覆盖 fetchTraeModels 的 Max 档位映射与标记门控。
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
		_, _ = w.Write([]byte(`{"config_info_list":[{"config_name":"Doubao-Seed-2.1-Pro","display_config":{"display_name":"Seed 2.1 Pro","max_mode":true},"model_detail_list":[{"model_name":"Doubao-Seed-2.1-Pro__max","max_tokens":128000},{"model_name":"Doubao-Seed-2.1-Pro__dev","max_tokens":32000}]}]}`))
	})
	if _, err := fetchTraeModels(&traeAuth{Token: "test-token", UserID: "test-user"}); err != nil {
		t.Fatalf("fetchTraeModels: %v", err)
	}
	if got := traeMaxModelForConfig("Doubao-Seed-2.1-Pro"); got != "Doubao-Seed-2.1-Pro__max" {
		t.Fatalf("Max 模型映射 = %q, want Doubao-Seed-2.1-Pro__max", got)
	}
	if got := traeMaxModelForConfig("solo-fallback-model"); got != "solo-fallback-model__max" {
		t.Fatalf("max_mode 无明细回退 = %q, want solo-fallback-model__max", got)
	}
	if got := traeMaxModelForConfig("solo-only-model"); got != "" {
		t.Fatalf("未标记 max_mode 的模型 = %q, want empty", got)
	}
	if got := traeMaxModelForConfig("no-max-detail-model"); got != "" {
		t.Fatalf("未标记 max_mode 但明细含 __max 的模型 = %q, want empty", got)
	}
}

// TestBuildTraeRequestSpecSwitchesMaxModel 验证 create_agent_task 按开关切换 __max 档位且不改 config_name。
// [参数] t：当前测试。
// [返回] 无。
// 最近修改时间：2027-01-01；改动原因：新增，锁定 Max 开关、__max 模型名与未支持模型回落行为。
func TestBuildTraeRequestSpecSwitchesMaxModel(t *testing.T) {
	resetRawChatTestState(t)
	preserveTraeConfig(t)
	setTraeMaxModeTest(true)
	storeTraeMaxModelName("Doubao-Seed-Code", "Doubao-Seed-Code__max")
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
	if body["config_name"] != "Doubao-Seed-Code" {
		t.Fatalf("config_name = %v, want Doubao-Seed-Code", body["config_name"])
	}
	if body["model_name"] != "Doubao-Seed-Code__max" {
		t.Fatalf("model_name = %v, want Doubao-Seed-Code__max", body["model_name"])
	}

	// 显式关闭 Max 开关时保持基础档位。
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

	// 开启开关但模型不支持 Max 时仍保持基础档位。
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
}
