package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// panelTestCLIScript 写入一份同时响应版本探测与模型目录查询的测试命令行脚本。
// [参数] t: 测试上下文；version: --version 输出的版本文本。
// [返回] 脚本路径与模型命令调用计数文件路径。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，面板总览与刷新模型目录测试共用命令行夹具。
func panelTestCLIScript(t *testing.T, version string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	fixture := filepath.Join(dir, "models.json")
	if errWrite := os.WriteFile(fixture, []byte(testCLIModelListJSON), 0o600); errWrite != nil {
		t.Fatalf("写入模型目录夹具失败：%v", errWrite)
	}
	counter := filepath.Join(dir, "model-calls")
	t.Setenv("PANEL_CLI_FIXTURE", fixture)
	t.Setenv("PANEL_CLI_COUNTER", counter)
	body := `if [ "$1" = "--version" ]; then
printf 'doubao ` + version + `\n'
exit 0
fi
if [ "$1" = "model" ] && [ "$2" = "list" ]; then
printf 'x' >> "$PANEL_CLI_COUNTER"
cat "$PANEL_CLI_FIXTURE"
exit 0
fi
exit 2`
	return writeLoginCLIScript(t, body), counter
}

// seedPanelTestAccount 在隔离账号目录写入一个命令行账号供面板测试使用。
// [参数] t: 测试上下文；authID: 账号标识；label: 账号标签；userID: 用户标识。
// [返回] 该账号独立数据目录路径。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，面板总览与刷新测试构造账号夹具。
func seedPanelTestAccount(t *testing.T, authID, label string, userID int64) string {
	t.Helper()
	profileDir := filepath.Join(t.TempDir(), "profile")
	sa := &StoredAuth{
		Type:       providerName,
		Provider:   providerName,
		AuthID:     authID,
		ProfileDir: profileDir,
		UserID:     userID,
		Label:      label,
		CreatedAt:  "2027-01-01T00:00:00Z",
		UpdatedAt:  "2027-01-01T00:00:00Z",
	}
	if errWrite := writeAuthFileDirect(resolveAuthFilePath(authID, ""), sa); errWrite != nil {
		t.Fatalf("写入面板测试账号失败：%v", errWrite)
	}
	return profileDir
}

// TestPanelCallsManagementRoutes 校验面板调用命令行管理接口而非旧能力接口。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：旧额度断言改写为命令行总览、登录、模型与账号管理路由断言。
func TestPanelCallsManagementRoutes(t *testing.T) {
	html := string(panelHTML)
	required := []string{
		`api("/overview"`,
		`api("/accounts")`,
		`api("/login/start"`,
		`api("/login/poll?state="`,
		`api("/logout"`,
		`api("/delete"`,
		`"/enable"`,
		`"/disable"`,
		`api("/models?auth_index="`,
		`api("/models/refresh"`,
		`api("/test-active"`,
	}
	for _, marker := range required {
		if !strings.Contains(html, marker) {
			t.Errorf("面板应调用管理接口 %q", marker)
		}
	}
}

// TestPanelRemovesLegacyBlocks 校验旧网页协议区块与脚本入口已从面板移除。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，锁定旧额度、旧凭据导入导出、视频图片与旧登录入口删除。
func TestPanelRemovesLegacyBlocks(t *testing.T) {
	html := string(panelHTML)
	forbidden := []string{
		`api("/credits")`,
		`api("/quota")`,
		`api("/import")`,
		`api("/export")`,
		"导出 ZIP",
		"导入凭证",
		"导出凭证",
		"一键授权",
		"可用总积分",
		"订阅额度",
		"quotaTotalItem",
		"q.stale",
		"d.total",
		"视频",
		"图片",
		"配额",
		"签到",
		"Cookie",
		"书签",
	}
	for _, marker := range forbidden {
		if strings.Contains(html, marker) {
			t.Errorf("面板不应再包含旧能力标记 %q", marker)
		}
	}
}

// TestPanelShowsRequiredBlocks 校验面板保留总览、账号卡与操作所需区块。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，锁定精简面板的必需展示与交互入口。
func TestPanelShowsRequiredBlocks(t *testing.T) {
	html := string(panelHTML)
	required := []string{
		"overviewBox",
		"overviewInstalled",
		"overviewVersion",
		"overviewPath",
		"overviewModels",
		"overviewAccounts",
		"安装状态",
		"二进制路径",
		"模型数量",
		"账号登录状态",
		"用户标识",
		"登录状态",
		"启用",
		"禁用",
		"退出登录",
		"扫码登录",
		"刷新模型目录",
		"loginModal",
		"loginPollTimer",
		"setInterval",
		"runTestModel",
	}
	for _, marker := range required {
		if !strings.Contains(html, marker) {
			t.Errorf("面板缺少必需区块或入口标记 %q", marker)
		}
	}
}

// TestPanelOverviewRoute 校验总览路由返回安装状态、版本、路径、模型数量与账号登录概览。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，验证面板总览管理接口契约。
func TestPanelOverviewRoute(t *testing.T) {
	isolateAccounts(t)
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)
	seedCLIModelCatalogue(t)
	script, _ := panelTestCLIScript(t, "9.9.9")
	cfg := defaultConfig()
	cfg.CLIPath = script
	setLoginTestConfig(t, cfg)
	seedPanelTestAccount(t, "doubao-panel0001", "面板测试号", 424242)

	var hasRoute bool
	for _, r := range managementRegistration().Routes {
		if r.Method == http.MethodGet && r.Path == "/plugins/"+providerName+"/overview" {
			hasRoute = true
		}
	}
	if !hasRoute {
		t.Fatal("缺少 GET /plugins/doubao-provider/overview 路由注册")
	}

	req, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/overview",
	})
	raw, errOverview := handleManagement(req)
	if errOverview != nil {
		t.Fatalf("总览路由不应报错：%v", errOverview)
	}
	resp, body := decodeManagementBody(t, raw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("总览响应状态码应为 200，实际 %d", resp.StatusCode)
	}
	if body["installed"] != true {
		t.Fatalf("总览应报告命令行已安装：%+v", body)
	}
	if body["cli_path"] != script {
		t.Errorf("二进制路径应为 %q，实际 %v", script, body["cli_path"])
	}
	if body["version"] != "doubao 9.9.9" {
		t.Errorf("版本应为 doubao 9.9.9，实际 %v", body["version"])
	}
	if got, _ := body["models_count"].(float64); got != 3 {
		t.Errorf("模型数量应为 3，实际 %v", body["models_count"])
	}
	accounts, _ := body["accounts"].(map[string]any)
	if accounts == nil {
		t.Fatalf("总览应返回账号登录状态汇总：%+v", body)
	}
	if accounts["total"] != float64(1) || accounts["ok"] != float64(1) {
		t.Errorf("账号登录状态汇总不符：%+v", accounts)
	}
}

// TestPanelRefreshModelsRoute 校验刷新模型目录路由绕过缓存 TTL 并返回刷新数量。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，验证强制刷新模型目录接口契约与缓存绕过。
func TestPanelRefreshModelsRoute(t *testing.T) {
	isolateAccounts(t)
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)
	script, counterPath := panelTestCLIScript(t, "9.9.9")
	cfg := defaultConfig()
	cfg.CLIPath = script
	setLoginTestConfig(t, cfg)
	seedPanelTestAccount(t, "doubao-panel0002", "刷新测试号", 424243)

	var hasRoute bool
	for _, r := range managementRegistration().Routes {
		if r.Method == http.MethodPost && r.Path == "/plugins/"+providerName+"/models/refresh" {
			hasRoute = true
		}
	}
	if !hasRoute {
		t.Fatal("缺少 POST /plugins/doubao-provider/models/refresh 路由注册")
	}

	payload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/models/refresh",
	})
	for i := 0; i < 2; i++ {
		raw, errRefresh := handleManagement(payload)
		if errRefresh != nil {
			t.Fatalf("第 %d 次刷新模型目录不应报错：%v", i+1, errRefresh)
		}
		resp, body := decodeManagementBody(t, raw)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("刷新响应状态码应为 200，实际 %d", resp.StatusCode)
		}
		if body["ok"] != true {
			t.Fatalf("第 %d 次刷新应成功：%+v", i+1, body)
		}
		if got, _ := body["refreshed"].(float64); got != 1 {
			t.Errorf("第 %d 次刷新成功账号数应为 1，实际 %v", i+1, body["refreshed"])
		}
		if got, _ := body["models"].(float64); got != 3 {
			t.Errorf("第 %d 次刷新后模型数量应为 3，实际 %v", i+1, body["models"])
		}
	}
	calls, errRead := os.ReadFile(counterPath)
	if errRead != nil {
		t.Fatalf("读取模型命令调用计数失败：%v", errRead)
	}
	if got := len(strings.TrimSpace(string(calls))); got != 2 {
		t.Fatalf("连续两次刷新应分别绕过缓存执行模型命令，实际执行 %d 次", got)
	}
}

// TestPanelOverviewReportsMissingCLI 校验缺少命令行程序时总览报告未安装与明确错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:25:00；改动原因：新增，覆盖总览安装状态失败分支。
func TestPanelOverviewReportsMissingCLI(t *testing.T) {
	isolateAccounts(t)
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)
	missing := filepath.Join(t.TempDir(), "missing-doubao")
	cfg := defaultConfig()
	cfg.CLIPath = missing
	setLoginTestConfig(t, cfg)

	req, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/overview",
	})
	raw, errOverview := handleManagement(req)
	if errOverview != nil {
		t.Fatalf("总览路由不应报错：%v", errOverview)
	}
	_, body := decodeManagementBody(t, raw)
	if body["installed"] != false {
		t.Fatalf("缺少命令行程序时总览应报告未安装：%+v", body)
	}
	errText, _ := body["error"].(string)
	if !strings.Contains(errText, missing) {
		t.Fatalf("总览错误应包含配置路径 %q，实际 %q", missing, errText)
	}
}

// TestPanelRefreshModelsWithoutAccounts 校验无账号时刷新模型目录返回明确失败结果。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:25:00；改动原因：新增，覆盖刷新模型目录缺少账号分支。
func TestPanelRefreshModelsWithoutAccounts(t *testing.T) {
	isolateAccounts(t)
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)
	script, _ := panelTestCLIScript(t, "9.9.9")
	cfg := defaultConfig()
	cfg.CLIPath = script
	setLoginTestConfig(t, cfg)

	payload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/models/refresh",
	})
	raw, errRefresh := handleManagement(payload)
	if errRefresh != nil {
		t.Fatalf("刷新模型目录路由不应报错：%v", errRefresh)
	}
	_, body := decodeManagementBody(t, raw)
	if body["ok"] == true {
		t.Fatalf("无账号时刷新模型目录不应成功：%+v", body)
	}
	errText, _ := body["error"].(string)
	if !strings.Contains(errText, "暂无") {
		t.Fatalf("无账号刷新错误应说明暂无账号，实际 %q", errText)
	}
}
