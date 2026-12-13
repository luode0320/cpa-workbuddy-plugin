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
// 面板只有一个内联 <script>，但按块提取比整页塞进解释器稳：
// 整页解析会连带 HTML 文本，goja 会在无关的引号上先报错。
var panelScriptRe = regexp.MustCompile("(?s)<script>(.*?)</script>")

// TestPanelInlineScriptsParse 校验面板内联脚本能被 JavaScript 引擎解析。
//
// 面板 HTML 走 go:embed 打进二进制，脚本里一处多余的右括号就会让浏览器
// 整个面板白屏：所有账号、额度、总积分都加载不出来（2026-12-13 生产实测
// panel.html 的 quotaRow 陈旧分支多一个 ")"，页面只剩"加载中…"）。
// 纯字符串断言查不出这类错误，只有真解析一遍才能拦住。
//
// goja 是仓库已有的依赖（doubao/go.mod），签名 SDK 本就在里面跑，
// 不为这一个测试引入新库。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增，拦截面板 JS 语法错误导致的白屏。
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

// TestPanelStaleQuotaRowTitleKeepsReason 校验陈旧快照行的提示语保留失败原因。
//
// 陈旧分支的 title 由两段拼成（刷新失败说明 + 上次抓取时间 + 失败原因），
// 拼接表达式多一个右括号时脚本直接解析失败；这里再钉一次拼接后的实际文本，
// 防止只修语法却把原因段落漏掉。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增，陈旧行提示语完整性。
func TestPanelStaleQuotaRowTitleKeepsReason(t *testing.T) {
	html := string(panelHTML)
	if !strings.Contains(html, "本次刷新失败，显示上次成功抓取的额度") {
		t.Error("陈旧快照行应说明本次刷新失败")
	}
	if !strings.Contains(html, "；原因：") {
		t.Error("陈旧快照行应带出失败原因")
	}
	// 拼接式里 esc(...) 只应包住说明文案与原因，不应把结果再整体转义一次。
	if strings.Count(html, "esc(\"本次刷新失败，显示上次成功抓取的额度\"") != 1 {
		t.Error("陈旧快照说明文案的转义调用应恰好一处")
	}
}
