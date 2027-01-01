package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dop251/goja"
)

// panelScriptRe 提取面板里的内联脚本块。
//
// 面板有两个内联 <script>（头部主题同步与主体逻辑），按块提取比整页塞进
// 解释器稳：整页解析会连带 HTML 文本，goja 会在无关的引号上先报错。
var panelScriptRe = regexp.MustCompile("(?s)<script>(.*?)</script>")

// TestPanelInlineScriptsParse 校验面板内联脚本能被 JavaScript 引擎解析。
//
// 面板 HTML 走 go:embed 打进二进制，脚本里一处多余的右括号就会让浏览器
// 整个面板白屏。纯字符串断言查不出这类错误，只有真解析一遍才能拦住。
//
// goja 是仓库已有的依赖（doubao/go.mod），不为这一个测试引入新库。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：面板脚本轻量化后保留语法解析守卫。
func TestPanelInlineScriptsParse(t *testing.T) {
	matches := panelScriptRe.FindAllStringSubmatch(string(panelHTML), -1)
	if len(matches) == 0 {
		t.Fatal("面板里应至少有一个内联脚本块")
	}
	for i, m := range matches {
		// 只编译不执行：脚本引用了 document / fetch 等浏览器对象，
		// 执行会撞上 ReferenceError，而这里要验的只是语法。
		if _, err := goja.Compile("panel-inline-"+strconv.Itoa(i+1), m[1], false); err != nil {
			t.Errorf("第 %d 个内联脚本块解析失败：%v", i+1, err)
		}
	}
}

// TestPanelInlineScriptsUseCLIFlows 校验面板脚本定义命令行交互函数并移除旧能力函数。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:15:00；改动原因：替换旧陈旧快照断言，锁定扫码轮询、退出登录、刷新模型与测试入口。
func TestPanelInlineScriptsUseCLIFlows(t *testing.T) {
	html := string(panelHTML)
	required := []string{
		"function startScanLogin",
		"function startLoginPolling",
		"function stopLoginPolling",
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
