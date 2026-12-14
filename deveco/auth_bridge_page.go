package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// bridgeHTMLResponse 构造 HTML 管理回包。
//
// [参数] body 页面字节。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增桥接页回包。
func bridgeHTMLResponse(body string) pluginapi.ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: []byte(body)}
}

// bridgeJSONResponse 构造 JSON 管理回包。
//
// [参数] status HTTP 状态码；payload 响应对象。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增回调结果回包。
func bridgeJSONResponse(status int, payload map[string]any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(payload)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: h, Body: body}
}

// handleLoginBridge 渲染书签授权引导页。
//
// [参数] state 会话标识（可为空，空时为面板独立入口）。
// [返回] pluginapi.ManagementResponse 页面回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签授权引导页。
func handleLoginBridge(state string) pluginapi.ManagementResponse {
	state = strings.TrimSpace(state)
	if state != "" && !validBridgeState(state) {
		return bridgeErrorPage("授权会话不存在或已过期（15 分钟有效）。请回到管理页重新发起。")
	}
	return bridgeHTMLResponse(bridgePageHTML(state))
}

// bridgeErrorPage 渲染桥接页错误态。
//
// [参数] detail 错误说明。
// [返回] pluginapi.ManagementResponse 页面回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增，授权会话失效提示。
func bridgeErrorPage(detail string) pluginapi.ManagementResponse {
	var b strings.Builder
	writeBridgeHead(&b, "", "DevEco 账号授权")
	b.WriteString("<h1>无法继续</h1><div class=\"err\">" + htmlEscape(detail) + "</div>")
	b.WriteString("</div></body></html>")
	return bridgeHTMLResponse(b.String())
}

// bridgePageHTML 生成引导页 HTML 全文。
//
// [参数] state 会话标识（可为空）。
// [返回] string 完整 HTML。
// 最近修改时间：2026-12-15 00:10:00；改动原因：补充仅支持中国站的站点限制与书签重装提示。
func bridgePageHTML(state string) string {
	var b strings.Builder
	writeBridgeHead(&b, state, "DevEco 账号授权")
	b.WriteString("<h1>授权 DevEco Code 账号</h1>")
	b.WriteString("<p>DevEco 的登录票据只能在已登录的华为页面内取得。下面的书签替你在页面内取票并交给插件——装一次即可长期复用。</p>")
	b.WriteString("<p style=\"margin-top:16px\"><b>① 安装授权书签（只做一次）</b><br>把下面的按钮拖到浏览器书签栏（不要直接点击）：</p>")
	b.WriteString("<p><a id=\"bmLink\" class=\"bm\" href=\"#\" draggable=\"true\">DevEco 一键授权</a></p>")
	b.WriteString("<p style=\"margin-top:14px\"><b>② 打开华为 DevEco 页面并登录</b></p>")
	b.WriteString("<button id=\"openHuawei\" type=\"button\">打开华为授权页</button>")
	b.WriteString("<p style=\"margin-top:14px\"><b>③ 在 DevEco 控制台页面点一下书签</b><br>登录完成后，确认地址栏是 <code>cn.devecostudio.huawei.com/console</code>（不是 CAS 登录页），再点书签栏里的「DevEco 一键授权」；页面会自动跳回这里完成授权。</p>")
	b.WriteString("<p style=\"margin-top:14px\"><b>只支持中国站账号</b><br>页面必须是 <code>cn.devecostudio.huawei.com</code>（siteId=1）。如果被跳到国际站 <code>sg.devecostudio.huawei.com</code>，说明浏览器出口在海外或该华为账号属于国际站：请先关闭代理（或改用中国区华为账号）再点书签。旧版书签请从步骤①重新拖装一次。</p>")
	b.WriteString("<div id=\"hint\" class=\"note\">提示：如果浏览器不允许 javascript: 书签，展开下方「一次性脚本」，复制到华为页面的 Console 执行，效果相同。</div>")
	b.WriteString("<details><summary>方式二：一次性脚本</summary>")
	b.WriteString("<p style=\"margin-top:10px\">复制到华为页面的 Console 执行：</p>")
	b.WriteString("<pre id=\"authScript\">" + htmlEscape(buildBridgeScript(state)) + "</pre>")
	b.WriteString("<button id=\"copyScript\" type=\"button\">复制脚本</button>")
	b.WriteString("<div id=\"copyHint\"></div>")
	b.WriteString("</details>")
	b.WriteString("<p style=\"margin-top:16px\">华为授权页地址（可直接复制）：</p>")
	b.WriteString("<pre id=\"authURL\">" + htmlEscape(defaultUpstreamBase+"/console/DevEcoIDE/apply?port=10101&appid=1008") + "</pre>")
	b.WriteString("<button id=\"copyURL\" type=\"button\">复制授权页地址</button>")
	b.WriteString("<div id=\"copyURLHint\"></div>")
	writeBridgeScript(&b)
	b.WriteString("</div></body></html>")
	return b.String()
}

// writeBridgeHead 写出页面头部与样式。
//
// [参数] b 输出缓冲；state 会话标识；title 页面标题。
// [返回] 无。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增，桥接页与回调页共用头部。
func writeBridgeHead(b *strings.Builder, state, title string) {
	b.WriteString("<!DOCTYPE html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	b.WriteString("<title>" + htmlEscape(title) + "</title>")
	b.WriteString("<style>")
	b.WriteString("body{font-family:-apple-system,'Segoe UI','Microsoft YaHei',sans-serif;background:#faf9f5;color:#2d2a26;margin:0;padding:32px 16px;display:flex;justify-content:center}")
	b.WriteString(".card{background:#fff;border:1px solid #e3e1db;border-radius:14px;max-width:660px;width:100%;padding:26px 28px}")
	b.WriteString("h1{font-size:19px;margin:0 0 10px}p{line-height:1.7;margin:8px 0;font-size:14px;color:#6d6760}")
	b.WriteString("code{background:#f0eee8;border-radius:4px;padding:2px 6px;font-size:13px}")
	b.WriteString("pre{background:#26241f;color:#ede9e3;border-radius:9px;padding:13px 15px;font:12px/1.6 ui-monospace,Consolas,monospace;overflow-x:auto;white-space:pre-wrap;word-break:break-all}")
	b.WriteString("button{margin-top:12px;background:#4c8dff;color:#fff;border:0;border-radius:8px;padding:9px 18px;font-size:14px;cursor:pointer}")
	b.WriteString("a.bm{display:inline-block;background:#4c8dff;color:#fff;border-radius:8px;padding:9px 18px;font-size:14px;text-decoration:none;cursor:grab;user-select:none}")
	b.WriteString("details{margin-top:16px}details summary{cursor:pointer;color:#4c8dff;font-size:14px;outline:none}")
	b.WriteString(".err{background:#fdf1ef;border:1px solid #e8b9b1;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:14px;color:#a8452f}")
	b.WriteString(".ok{background:#eaf8f2;border:1px solid #a8dcc7;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:14px;color:#0d7a55}")
	b.WriteString(".note{background:#fdf7e6;border:1px solid #edd9a3;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:13px;color:#8a6a10}")
	b.WriteString("</style></head><body data-state=\"" + htmlEscape(state) + "\"><div class=\"card\">")
}

// writeBridgeScript 写出引导页脚本（书签注入、复制、打开华为页）。
//
// [参数] b 输出缓冲。
// [返回] 无。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增，书签绑定与交互。
func writeBridgeScript(b *strings.Builder) {
	b.WriteString("<script>")
	b.WriteString("var BM=" + jsLiteral(buildBookmarkletScript()) + ";")
	b.WriteString("var bmLink=document.getElementById('bmLink');")
	b.WriteString("if(bmLink){bmLink.href=BM.split('" + cpaOriginPlaceholder + "').join(location.origin);bmLink.addEventListener('click',function(e){e.preventDefault();alert('请把这个按钮拖到浏览器书签栏（不要直接点击），然后在华为 DevEco 页面点击该书签。')})}")
	b.WriteString("var scriptEl=document.getElementById('authScript');if(scriptEl){scriptEl.textContent=scriptEl.textContent.split('" + cpaOriginPlaceholder + "').join(location.origin)}")
	b.WriteString("function bindCopy(btnId,hintId,textGetter,okText){var btn=document.getElementById(btnId);if(!btn)return;btn.addEventListener('click',function(){var hint=document.getElementById(hintId);var done=function(){hint.className='ok';hint.textContent=okText};var fail=function(){hint.className='err';hint.textContent='自动复制失败，请手动选中复制'};var text=textGetter();if(navigator.clipboard&&navigator.clipboard.writeText){navigator.clipboard.writeText(text).then(done).catch(fail)}else{fail()}})}")
	b.WriteString("bindCopy('copyURL','copyURLHint',function(){var el=document.getElementById('authURL');return el?el.textContent:''},'已复制授权页地址');")
	b.WriteString("bindCopy('copyScript','copyHint',function(){var el=document.getElementById('authScript');return el?el.textContent:''},'已复制，请到华为页面 Console 粘贴执行');")
	b.WriteString("var openBtn=document.getElementById('openHuawei');if(openBtn){openBtn.addEventListener('click',function(){window.open('" + defaultUpstreamBase + "/console/DevEcoIDE/apply?port=10101&appid=1008','_blank','noopener')})}")
	b.WriteString("</script>")
}
