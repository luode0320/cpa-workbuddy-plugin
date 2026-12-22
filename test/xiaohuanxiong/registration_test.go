package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// xhxCallEnvelope 调用指定宿主方法并解析统一响应封包。
// [参数] t：测试上下文；method：宿主方法名；request：请求字节。
// [返回] envelope：解析后的响应封包。
// 最近修改时间：2026-12-21；改动原因：TASK-01 新增注册测试辅助函数。
func xhxCallEnvelope(t *testing.T, method string, request []byte) envelope {
	t.Helper()
	raw, err := handleMethod(method, request)
	if err != nil {
		t.Fatalf("handleMethod(%s) 返回错误: %v", method, err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("解析 %s 响应失败: %v，原文: %s", method, err, string(raw))
	}
	return env
}

// TestRegistrationCapabilities 断言注册返回 8 个能力键与 6 个配置字段。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 覆盖 AC-01-2 注册声明断言。
func TestRegistrationCapabilities(t *testing.T) {
	if providerName != "shangtang-provider" {
		t.Fatalf("providerName 期望 shangtang-provider，实际 %s", providerName)
	}
	if pluginVersion != "0.1.6" {
		t.Fatalf("pluginVersion 期望 0.1.6，实际 %s", pluginVersion)
	}
	env := xhxCallEnvelope(t, pluginabi.MethodPluginRegister, nil)
	if !env.OK {
		t.Fatalf("plugin.register 期望 ok=true，实际错误: %+v", env.Error)
	}
	var result struct {
		SchemaVersion uint32 `json:"schema_version"`
		Capabilities  map[string]json.RawMessage `json:"capabilities"`
		Metadata      struct {
			Name         string `json:"Name"`
			Version      string `json:"Version"`
			ConfigFields []struct {
				Name string `json:"Name"`
				Type string `json:"Type"`
			} `json:"ConfigFields"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("解析注册结果失败: %v", err)
	}
	if result.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("schema_version 期望 %d，实际 %d", pluginabi.SchemaVersion, result.SchemaVersion)
	}
	capabilityKeys := []string{
		"model_provider", "auth_provider", "frontend_auth_provider", "executor",
		"executor_input_formats", "executor_output_formats", "scheduler", "management_api",
	}
	for _, key := range capabilityKeys {
		if _, ok := result.Capabilities[key]; !ok {
			t.Fatalf("注册能力缺少键 %s，实际: %v", key, result.Capabilities)
		}
	}
	wantFields := []string{"client_name", "client_version", "os_version", "desktop_platform", "channel", "device_id_prefix", "keepalive_interval_hours", "keepalive_auto"}
	gotFields := make(map[string]bool, len(result.Metadata.ConfigFields))
	for _, field := range result.Metadata.ConfigFields {
		gotFields[field.Name] = true
	}
	if len(result.Metadata.ConfigFields) < len(wantFields) {
		t.Fatalf("配置字段数量期望至少 %d，实际 %d", len(wantFields), len(result.Metadata.ConfigFields))
	}
	for _, name := range wantFields {
		if !gotFields[name] {
			t.Fatalf("配置字段缺少 %s，实际: %v", name, gotFields)
		}
	}
}

// TestReconfigureSavesFingerprint 断言重载保存自定义指纹配置后可回读一致。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 覆盖 TEST-01 配置回读断言。
func TestReconfigureSavesFingerprint(t *testing.T) {
	yamlText := strings.Join([]string{
		"client_name: custom-client",
		"client_version: 9.9.9",
		"os_version: 10.0.19045",
		"desktop_platform: windows",
		"channel: stable",
		"device_id_prefix: prefix-abc",
	}, "\n")
	request, err := json.Marshal(map[string]any{"config_yaml": []byte(yamlText)})
	if err != nil {
		t.Fatalf("构造重载请求失败: %v", err)
	}
	env := xhxCallEnvelope(t, pluginabi.MethodPluginReconfigure, request)
	if !env.OK {
		t.Fatalf("plugin.reconfigure 期望 ok=true，实际错误: %+v", env.Error)
	}
	got := loadedPluginConfig()
	if got.ClientName != "custom-client" || got.ClientVersion != "9.9.9" || got.OSVersion != "10.0.19045" ||
		got.DesktopPlatform != "windows" || got.Channel != "stable" || got.DeviceIDPrefix != "prefix-abc" {
		t.Fatalf("重载后配置回读不一致: %+v", got)
	}
}

// TestUnknownMethod 断言未实现方法返回 unknown_method 错误码。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 覆盖 default 分支断言。
func TestUnknownMethod(t *testing.T) {
	env := xhxCallEnvelope(t, "demo.unimplemented", nil)
	if env.OK {
		t.Fatalf("未实现方法期望 ok=false")
	}
	if env.Error == nil || env.Error.Code != "unknown_method" {
		t.Fatalf("未实现方法期望 error.code=unknown_method，实际: %+v", env.Error)
	}
}

// TestManagementSkeleton 断言管理路由前缀、路由表非空且含 /credits 条目，以及空请求保留 management_not_ready 占位。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 路由表新增 /credits 后更新管理路由断言，避免与 TASK-07 符号操作冲突。
func TestManagementSkeleton(t *testing.T) {
	if managementBase != "/plugins/shangtang-provider" {
		t.Fatalf("managementBase 期望 /plugins/shangtang-provider，实际 %s", managementBase)
	}
	reg := managementRegistration()
	if len(reg.Routes) == 0 {
		t.Fatalf("管理路由表期望非空，实际: %+v", reg)
	}
	foundCredits := false
	for _, route := range reg.Routes {
		if route.Path == managementBase+"/credits" && route.Method == "GET" {
			foundCredits = true
		}
	}
	if !foundCredits {
		t.Fatalf("管理路由表缺少 GET /credits 条目，实际: %+v", reg.Routes)
	}
	raw, err := handleManagement(nil)
	if err != nil {
		t.Fatalf("handleManagement 返回错误: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("解析管理占位响应失败: %v", err)
	}
	if env.OK || env.Error == nil || env.Error.Code != "management_not_ready" {
		t.Fatalf("管理占位期望 management_not_ready，实际: %s", string(raw))
	}
}
