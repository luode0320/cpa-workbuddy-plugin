package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dop251/goja"
)

// panelScriptRe 提取面板里的内联脚本块。
var panelScriptRe = regexp.MustCompile("(?s)<script>(.*?)</script>")

// TestPanelInlineScriptsParse 校验面板内联脚本能被 JavaScript 引擎解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用 goja 语法守卫。
func TestPanelInlineScriptsParse(t *testing.T) {
	matches := panelScriptRe.FindAllStringSubmatch(string(panelHTML), -1)
	if len(matches) == 0 {
		t.Fatal("面板里应至少有一个内联脚本块")
	}
	for i, m := range matches {
		if _, err := goja.Compile("panel-inline-"+strconv.Itoa(i+1), m[1], false); err != nil {
			t.Errorf("第 %d 个内联脚本块解析失败：%v", i+1, err)
		}
	}
}

// TestPanelInlineScriptsUseDirectFlows 校验面板脚本定义直连扫码与二次验证函数并移除旧能力函数。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为直连交互函数断言，补充二次验证入口。
func TestPanelInlineScriptsUseDirectFlows(t *testing.T) {
	html := string(panelHTML)
	required := []string{
		"function startScanLogin",
		"function startLoginPolling",
		"function stopLoginPolling",
		"function sendLoginCode",
		"function verifyLoginCode",
		"function confirmLogoutAuth",
		"function refreshModelCatalog",
		"function runTestModel",
		"function loadOverview",
		"function renderOverview",
	}
	for _, fn := range required {
		if !strings.Contains(html, fn) {
			t.Errorf("面板脚本应定义 %q", fn)
		}
	}
	forbidden := []string{
		"function loadQuota",
		"function exportAuth",
		"function exportAuthZip",
		"function importAuth",
		"function openLoginBridge",
		"function renewRow",
		"function riskRow",
		"function cooldownRow",
		"function quotaRow",
		"function quotaTotalItem",
	}
	for _, fn := range forbidden {
		if strings.Contains(html, fn) {
			t.Errorf("面板脚本不应再定义旧函数 %q", fn)
		}
	}
}

// TestPanelDirectAndMFAElements 校验面板移除命令行提示并带二次验证控件。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，面板直连文案与 MFA 结构断言。
func TestPanelDirectAndMFAElements(t *testing.T) {
	html := string(panelHTML)
	for _, marker := range []string{
		`id="loginMfaBox"`,
		`id="loginSendCodeBtn"`,
		`id="loginCodeInput"`,
		`id="loginVerifyCodeBtn"`,
		`api("/login/send-code"`,
		`api("/login/verify-code"`,
		"直连 Passport 登录",
		"授权时间",
		"授权过期时间",
		"未记录",
		"响应时间",
		"duration_ms",
	} {
		if !strings.Contains(html, marker) {
			t.Errorf("面板应包含 %q", marker)
		}
	}
	for _, legacy := range []string{
		"本机官方豆包命令行程序",
		"二进制路径",
		"未找到命令行程序",
		"已安装",
		"cli_path",
		"overviewInstalled",
		"overviewPath",
	} {
		if strings.Contains(html, legacy) {
			t.Errorf("面板不应再包含命令行文案 %q", legacy)
		}
	}
}

// TestPanelCallsManagementRoutes 校验面板调用直连管理接口。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：增加二次验证接口并保留账号与测试接口断言。
func TestPanelCallsManagementRoutes(t *testing.T) {
	html := string(panelHTML)
	for _, marker := range []string{
		`api("/overview"`,
		`api("/accounts")`,
		`api("/login/start"`,
		`api("/login/poll?state="`,
		`api("/login/send-code"`,
		`api("/login/verify-code"`,
		`api("/logout"`,
		`api("/delete"`,
		`"/enable"`,
		`"/disable"`,
		`api("/models?auth_index="`,
		`api("/models/refresh"`,
		`api("/test-active"`,
	} {
		if !strings.Contains(html, marker) {
			t.Errorf("面板应调用 %q", marker)
		}
	}
}
