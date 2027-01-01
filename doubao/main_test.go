package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestDoubaoRegistrationIdentity 校验插件注册标识与版本。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用注册标识断言。
func TestDoubaoRegistrationIdentity(t *testing.T) {
	reg := doubaoRegistration()
	if reg.Metadata.Name != providerName || reg.Metadata.Version != version {
		t.Fatalf("注册标识或版本不符：%+v", reg.Metadata)
	}
	if !reg.Capabilities.ModelProvider || !reg.Capabilities.Executor || !reg.Capabilities.ManagementAPI {
		t.Fatalf("能力声明缺少必要项：%+v", reg.Capabilities)
	}
}

// TestDoubaoRegistrationDeclaresConfigFields 校验配置字段声明与直连配置一致。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为断言直连配置字段，移除命令行字段。
func TestDoubaoRegistrationDeclaresConfigFields(t *testing.T) {
	reg := doubaoRegistration()
	names := make(map[string]pluginapi.ConfigField)
	for _, field := range reg.Metadata.ConfigFields {
		names[field.Name] = field
	}
	for _, name := range []string{"default_effort", "timeout_seconds", "stream_timeout_seconds", "model_cache_seconds", "max_output_bytes"} {
		if _, ok := names[name]; !ok {
			t.Errorf("配置字段应声明 %q", name)
		}
	}
	for _, legacy := range []string{"cli_path", "cli_workdir", "permission_mode", "max_processes", "warm_processes", "idle_timeout_minutes", "max_queue", "cli_transport"} {
		if _, ok := names[legacy]; ok {
			t.Errorf("不应再声明命令行字段 %q", legacy)
		}
	}
}

// TestDefaultConfigDirectFields 校验直连默认配置。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，锁定默认超时与输出上限。
func TestDefaultConfigDirectFields(t *testing.T) {
	cfg := defaultConfig()
	if cfg.TimeoutSeconds != 120 || cfg.StreamTimeoutSeconds != 600 || cfg.ModelCacheSecs != 300 || cfg.MaxOutputBytes != defaultMaxOutputBytes {
		t.Fatalf("默认配置不符：%+v", cfg)
	}
	if cfg.DefaultEffort != "" {
		t.Fatalf("默认推理强度应为空：%+v", cfg)
	}
}

// TestConfigurePluginDirectFields 校验配置解析、非法档位回落与旧字段忽略。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为直连配置项断言。
func TestConfigurePluginDirectFields(t *testing.T) {
	prevCfg := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prevCfg) })

	yamlBody := "default_effort: HIGH\ntimeout_seconds: 45\nstream_timeout_seconds: 300\nmodel_cache_seconds: 60\nmax_output_bytes: 1024\ncli_path: /ignored"
	if errCfg := configurePlugin(mustJSON(t, map[string]any{"config_yaml": []byte(yamlBody)})); errCfg != nil {
		t.Fatalf("配置解析失败：%v", errCfg)
	}
	cfg := currentConfig()
	if cfg.DefaultEffort != "high" || cfg.TimeoutSeconds != 45 || cfg.StreamTimeoutSeconds != 300 || cfg.ModelCacheSecs != 60 || cfg.MaxOutputBytes != 1024 {
		t.Fatalf("配置解析结果不符：%+v", cfg)
	}

	invalid := "default_effort: super-max\ntimeout_seconds: 0"
	if errCfg := configurePlugin(mustJSON(t, map[string]any{"config_yaml": []byte(invalid)})); errCfg != nil {
		t.Fatalf("非法配置不应报解析错误：%v", errCfg)
	}
	if cfg := currentConfig(); cfg.DefaultEffort != "" || cfg.TimeoutSeconds != defaultConfig().TimeoutSeconds {
		t.Fatalf("非法值应回落到默认：%+v", cfg)
	}

	if errCfg := configurePlugin(nil); errCfg != nil {
		t.Fatalf("空载荷应使用默认配置：%v", errCfg)
	}
	if cfg := currentConfig(); cfg.TimeoutSeconds != defaultConfig().TimeoutSeconds {
		t.Fatalf("空载荷应恢复默认配置：%+v", cfg)
	}
}

// TestManagementRegistrationRoutes 校验管理路由与资源声明。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增二次验证路由与直连描述断言。
func TestManagementRegistrationRoutes(t *testing.T) {
	reg := managementRegistration()
	routes := make(map[string]bool)
	for _, route := range reg.Routes {
		routes[route.Method+" "+route.Path] = true
	}
	base := "/plugins/" + providerName
	for _, want := range []string{
		"GET " + base + "/overview",
		"GET " + base + "/accounts",
		"GET " + base + "/status",
		"POST " + base + "/login/start",
		"GET " + base + "/login/poll",
		"POST " + base + "/login/send-code",
		"POST " + base + "/login/verify-code",
		"POST " + base + "/logout",
		"POST " + base + "/delete",
		"POST " + base + "/enable",
		"POST " + base + "/disable",
		"GET " + base + "/models",
		"POST " + base + "/models/refresh",
		"POST " + base + "/test-active",
	} {
		if !routes[want] {
			t.Errorf("缺少管理路由 %q", want)
		}
	}
	resources := make(map[string]bool)
	for _, res := range reg.Resources {
		resources[res.Path] = true
	}
	for _, want := range []string{"/panel", "/login", "/login/status", "/login/send-code", "/login/verify-code"} {
		if !resources[want] {
			t.Errorf("缺少资源路径 %q", want)
		}
	}
}

// TestNormalizeMgmtSubPath 校验管理子路径归一化兼容三种前缀。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用前缀兼容断言。
func TestNormalizeMgmtSubPath(t *testing.T) {
	cases := map[string]string{
		"/v0/resource/plugins/" + providerName:                   "/panel",
		"/v0/resource/plugins/" + providerName + "/login/status": "/login/status",
		"/v0/management/plugins/" + providerName + "/overview":   "/overview",
		"/v0/management/plugins/" + providerName + "/login/poll": "/login/poll",
		"/plugins/" + providerName + "/accounts":                 "/accounts",
	}
	for input, want := range cases {
		got, _ := normalizeMgmtSubPath(input)
		if got != want {
			t.Errorf("normalizeMgmtSubPath(%q)=%q，期望 %q", input, got, want)
		}
	}
	_, query := normalizeMgmtSubPath("/v0/management/plugins/" + providerName + "/login/poll?state=abc")
	if query.Get("state") != "abc" {
		t.Errorf("应解析查询参数 state：%v", query)
	}
}

// TestHandleManagementPanelRoute 校验面板页面路由返回 HTML。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用面板路由断言。
func TestHandleManagementPanelRoute(t *testing.T) {
	raw, errHandle := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/" + providerName + "/panel",
	}))
	if errHandle != nil {
		t.Fatalf("面板路由失败：%v", errHandle)
	}
	if body := decodeMgmtBody(t, raw); !strings.Contains(body, "<!DOCTYPE html>") {
		t.Fatalf("面板响应应为 HTML：%s", truncateText(body, 100))
	}
}

// TestHandleManagementAccountsRoute 校验账号列表路由。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连账号状态显示。
func TestHandleManagementAccountsRoute(t *testing.T) {
	isolateAccounts(t)
	writeTestDirectAccount(t, "doubao-accountlist01", "列表测试账号")
	raw, errList := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/accounts",
	}))
	if errList != nil {
		t.Fatalf("账号路由失败：%v", errList)
	}
	resp, body := decodeManagementBody(t, raw)
	if resp.StatusCode != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("账号列表结果不符：%d %+v", resp.StatusCode, body)
	}
	list := directAsSlice(body["accounts"])
	first := directAsMap(list[0])
	if first["auth_id"] != "doubao-accountlist01" || first["auth_state"] != "ok" {
		t.Fatalf("账号摘要不符：%+v", first)
	}
	if first["authorized_at"] != "2027-01-01T00:00:00Z" || first["expires_at"] != "" {
		t.Fatalf("旧账号摘要应回退创建时间且过期时间为空：authorized=%v expires=%v", first["authorized_at"], first["expires_at"])
	}
}

// TestHandleManagementAccountsLegacyExpiry 校验旧账号从 cookies 快照读取授权过期时间。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，覆盖旧 Cookie 快照过期时间展示。
func TestHandleManagementAccountsLegacyExpiry(t *testing.T) {
	isolateAccounts(t)
	path := writeTestDirectAccount(t, "doubao-legacyexpiry01", "旧账号过期")
	acc, errRead := readAuthFile(path)
	if errRead != nil {
		t.Fatalf("读取测试账号失败：%v", errRead)
	}
	acc.Cookies = json.RawMessage(`[{"source":"https://www.doubao.com/","cookie":{"Name":"sessionid","Value":"v1","Expires":"2027-01-26T07:35:49.123456789+08:00"}},{"source":"https://www.doubao.com/","cookie":{"Name":"sessionid","Value":"v2","Expires":"0001-01-01T00:00:00Z"}}]`)
	if errWrite := writeAuthFileDirect(path, acc); errWrite != nil {
		t.Fatalf("写入旧 Cookie 快照失败：%v", errWrite)
	}
	raw, errList := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/accounts",
	}))
	if errList != nil {
		t.Fatalf("账号路由失败：%v", errList)
	}
	_, body := decodeManagementBody(t, raw)
	first := directAsMap(directAsSlice(body["accounts"])[0])
	if first["expires_at"] != "2027-01-26T07:35:49+08:00" {
		t.Fatalf("应读取旧 Cookie 快照中的会话过期时间：%+v", first)
	}
}

// TestHandleManagementUnknownRoute 校验未知路由返回 404。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用未知路由断言。
func TestHandleManagementUnknownRoute(t *testing.T) {
	raw, errHandle := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/nope",
	}))
	if errHandle != nil {
		t.Fatalf("路由调用失败：%v", errHandle)
	}
	resp, _ := decodeManagementBody(t, raw)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("未知路由应返回 404，实际 %d", resp.StatusCode)
	}
}

// TestHandleMethodUnknown 校验未知宿主方法返回错误信封。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用方法分发表断言。
func TestHandleMethodUnknown(t *testing.T) {
	raw, errHandle := handleMethod("wat.unknown", nil)
	if errHandle != nil {
		t.Fatalf("未知方法不应返回调用错误：%v", errHandle)
	}
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || env.OK {
		t.Fatalf("未知方法应返回 ok=false 信封：%s", string(raw))
	}
}

// TestPanelOverviewRoute 校验总览路由返回直连运行态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连总览字段。
func TestPanelOverviewRoute(t *testing.T) {
	isolateAccounts(t)
	writeTestDirectAccount(t, "doubao-overview01", "总览测试账号")
	raw, errOverview := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/overview",
	}))
	if errOverview != nil {
		t.Fatalf("总览路由失败：%v", errOverview)
	}
	_, body := decodeManagementBody(t, raw)
	if body["mode"] != "direct" || body["version"] != version {
		t.Fatalf("总览应返回直连模式与版本：%+v", body)
	}
	acc := directAsMap(body["accounts"])
	if acc["total"] != float64(1) || acc["ok"] != float64(1) {
		t.Fatalf("总览账号统计不符：%+v", acc)
	}
	if _, legacy := body["cli_path"]; legacy {
		t.Fatal("总览不应再返回 cli_path")
	}
}

// TestPanelRefreshModelsRoute 校验刷新模型目录路由逐账号刷新并按账号汇总。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连模型目录刷新路由。
func TestPanelRefreshModelsRoute(t *testing.T) {
	isolateAccounts(t)
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alice/slot/action_bar_v3/brief_list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testBriefModelsBody))
	})
	writeTestDirectAccount(t, "doubao-panelrefresh01", "刷新模型账号")
	raw, errRefresh := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/models/refresh",
	}))
	if errRefresh != nil {
		t.Fatalf("刷新模型目录路由失败：%v", errRefresh)
	}
	_, body := decodeManagementBody(t, raw)
	if body["ok"] != true || body["refreshed"] != float64(1) || body["models"] != float64(2) {
		t.Fatalf("刷新结果不符：%+v", body)
	}
	errs := directAsSlice(body["errors"])
	if len(errs) != 0 {
		t.Fatalf("刷新不应报错：%+v", errs)
	}
}

// TestPanelRefreshModelsWithoutAccounts 校验无账号刷新返回失败说明。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖无账号刷新提示。
func TestPanelRefreshModelsWithoutAccounts(t *testing.T) {
	isolateAccounts(t)
	raw, errRefresh := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/models/refresh",
	}))
	if errRefresh != nil {
		t.Fatalf("刷新路由失败：%v", errRefresh)
	}
	_, body := decodeManagementBody(t, raw)
	if body["ok"] != false || !strings.Contains(directString(body["error"]), "暂无可刷新") {
		t.Fatalf("无账号时应返回失败说明：%+v", body)
	}
}

// TestPanelModelsQueryRoute 校验模型查询路由返回目录条目。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 /models 路由。
func TestPanelModelsQueryRoute(t *testing.T) {
	isolateAccounts(t)
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alice/slot/action_bar_v3/brief_list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testBriefModelsBody))
	})
	writeTestDirectAccount(t, "doubao-modelsquery01", "模型查询账号")
	raw, errQuery := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/models?auth_index=doubao-modelsquery01",
		Query:  url.Values{"auth_index": {"doubao-modelsquery01"}},
	}))
	if errQuery != nil {
		t.Fatalf("模型查询路由失败：%v", errQuery)
	}
	_, body := decodeManagementBody(t, raw)
	if len(directAsSlice(body["models"])) != 2 {
		t.Fatalf("模型查询应返回 2 个模型：%+v", body)
	}
}
