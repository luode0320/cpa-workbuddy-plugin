package main

import (
	"encoding/json"
	"net/url"
	"strings"
)

// bridgeCallbackPath 是书签回传 tempToken 的回调资源路径（免管理密钥）。
const bridgeCallbackPath = "/login/callback"

// bridgeTokenHeader 是回调页同源回传 tempToken 的请求头。
// tempToken 走 fragment + 自定义头，绝不进 URL query，避免落进宿主访问日志。
const bridgeTokenHeader = "X-DevEco-TempToken"

// bridgeErrorHeader 是回调页同源上报失败原因的请求头。
const bridgeErrorHeader = "X-DevEco-Error"

// cpaOriginPlaceholder 是书签脚本里等待替换成插件域 origin 的占位符。
// 书签在华为页面执行，那里的 origin 是 huawei.com，回调必须指向插件所在域。
const cpaOriginPlaceholder = "__CPA_ORIGIN__"

// temptokenPort 是华为授权页传给 tempToken 接口的 Ide-Port 值。
// 官方 apply 链接用 10101，书签按同一固定值取票即可。
const temptokenPort = "10101"

// cnStationHost 是插件唯一支持的华为 DevEco 中国站主机名。
//
// 华为会按账号区域或浏览器出口把授权页路由到国际站（如
// sg.devecostudio.huawei.com，siteId=5）；国际站签发的 tempToken
// 无法拿到中国站换票（200 空体），书签必须在取票前拦截并说明原因。
const cnStationHost = "cn.devecostudio.huawei.com"

// cnStationID 是中国站的 window.siteId（由华为页面 domain.js 注入）。
const cnStationID = "1"

// bridgeURL 构造桥接页地址；origin 取用户浏览器可访问的公网基址。
//
// [参数] state 会话标识。
// [返回] string 桥接页地址。
// 最近修改时间：2026-12-13 14:20:00；改动原因：宿主下发的 BaseURL 是服务端回调地址，
// 直接返回会让用户浏览器打不开，改由 public_base_url 与观测 origin 决定用户入口。
func bridgeURL(state string) string {
	rel := "/v0/resource/plugins/" + providerName + "/login?state=" + urlQueryEscape(state)
	if origin := bridgeOrigin(); origin != "" {
		return origin + rel
	}
	return rel
}

// bridgeOrigin 选出用户浏览器可访问的 origin。
//
// 宿主 StartLogin 下发的 BaseURL 是服务端回调基址，生产恒为 127.0.0.1:8317，
// 把它当用户入口就是「授权入口打不开」的根因，因此不参与用户入口选择。
//
// [参数] 无。
// [返回] string origin，无可用绝对地址时为空串。
// 最近修改时间：2026-12-13 14:20:00；改动原因：改为显式公网配置优先，回环地址一律拒绝。
func bridgeOrigin() string {
	if origin := normalizeOrigin(currentConfig().publicBaseURL()); origin != "" {
		return origin
	}
	return normalizeOrigin(currentPublicOrigin())
}

// normalizeOrigin 校验并归一化 origin；回环与通配地址不是用户可访问入口。
//
// [参数] raw 原始 origin 文本。
// [返回] string 归一化后的 origin，无效时为空串。
// 最近修改时间：2026-12-13 14:20:00；改动原因：新增，统一拒绝回环地址。
func normalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	host := parsed.Host
	if host == "" || isLoopbackHost(host) {
		return ""
	}
	return parsed.Scheme + "://" + host
}

// buildBookmarkletScript 生成可长期复用的固定书签脚本。
//
// 脚本在华为 DevEco 页面上下文执行，因此 fetch 天然带登录 Cookie；
// 取到 tempToken 后跳回插件回调页，token 放 fragment，服务端日志只看到路径。
// 脚本不含 state，装一次即可长期复用。
//
// [参数] 无。
// [返回] string javascript: 开头的单行脚本（含 origin 占位符）。
// 最近修改时间：2026-12-15 00:10:00；改动原因：取票前校验当前页面是中国站，
// 非中国站页面直接提示，不再把国际站票据送进回调报晦涩的 non-jwt 错误。
func buildBookmarkletScript() string {
	callback := "/v0/resource/plugins/" + providerName + bridgeCallbackPath
	var b strings.Builder
	b.WriteString("javascript:(async()=>{try{")
	b.WriteString("const host=location.hostname;const sid=String(window.siteId||'');")
	b.WriteString("if(host!=='" + cnStationHost + "'||(sid&&sid!=='" + cnStationID + "')){")
	b.WriteString("alert('当前页面是华为非中国站（'+location.host+(sid?' / siteId='+sid:'')+'），本插件只支持中国站账号：请关闭代理或换用中国区华为账号，打开 https://" + cnStationHost + "/console/DevEcoIDE/apply?port=10101&appid=1008 登录后再点书签');return}")
	b.WriteString("const r=await fetch('/authrouter/auth/api/temptoken',{credentials:'include',headers:{'Ide-Port':'" + temptokenPort + "'}});")
	b.WriteString("const txt=await r.text();let j={};try{j=JSON.parse(txt)||{}}catch(e){}")
	b.WriteString("let t=(j.tempToken||j.temptoken||'');")
	b.WriteString("const bad=(j.success===false)||(j.code&&j.code!==0);")
	b.WriteString("if(!t&&!bad){const b=(typeof j.body==='string'?j.body:'');t=(txt.trim().split('.').length===3)?txt.trim():(b.length>32?b:'')}")
	b.WriteString("if(!t){alert('未检测到华为登录态：'+((j.body||j.message||j.data)||'请先在华为页面完成登录'));return}")
	b.WriteString("location.href='" + cpaOriginPlaceholder + callback + "#token='+encodeURIComponent(t)")
	b.WriteString("}catch(e){alert('取票失败：'+e)}})()")
	return b.String()
}

// buildBridgeScript 生成带 state 的一次性脚本（书签被 CSP 拦截时的兜底）。
//
// [参数] state 会话标识。
// [返回] string 可粘贴执行的 JS 源码。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增一次性授权脚本。
func buildBridgeScript(state string) string {
	base := buildBookmarkletScript()
	// 一次性脚本需要把 state 带进回调；在跳转地址上追加查询参数。
	suffix := "?state=" + jsStringEscape(state)
	return strings.Replace(base, cpaOriginPlaceholder+"/v0/resource/plugins/"+providerName+bridgeCallbackPath+"#",
		cpaOriginPlaceholder+"/v0/resource/plugins/"+providerName+bridgeCallbackPath+suffix+"#", 1)
}

// jsStringEscape 转义要嵌入单引号 JS 字符串的文本。
//
// [参数] s 原始文本。
// [返回] string 转义后的文本。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增，避免 state 破坏脚本字面量。
func jsStringEscape(s string) string {
	r := strings.NewReplacer("\\", "\\\\", "'", "\\'", "\n", "\\n", "\r", "\\r", "<", "\\x3c")
	return r.Replace(s)
}

// jsLiteral 把脚本编码成可安全嵌入 <script> 的 JSON 字符串字面量。
//
// [参数] s 原始脚本文本。
// [返回] string 带引号的 JSON 字面量。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签脚本安全注入。
func jsLiteral(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return "\"\""
	}
	return strings.ReplaceAll(string(raw), "</", "<\\/")
}
