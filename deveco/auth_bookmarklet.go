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

// bridgeURL 构造桥接页地址；优先用宿主下发的绝对 BaseURL 提取 origin。
//
// [参数] state 会话标识；baseURL 宿主回调基址（可为空）。
// [返回] string 桥接页地址。
// 最近修改时间：2026-12-13 10:30:00；改动原因：宿主 OAuth 弹窗首请求可能尚无 origin 观测，
// 改为优先使用 StartLogin 请求自带的 BaseURL，避免返回弹窗打不开的相对地址。
func bridgeURL(state, baseURL string) string {
	rel := "/v0/resource/plugins/" + providerName + "/login?state=" + urlQueryEscape(state)
	if origin := bridgeOrigin(baseURL); origin != "" {
		return origin + rel
	}
	return rel
}

// bridgeOrigin 从宿主 BaseURL 或观测记录中取可点击的 origin。
//
// [参数] baseURL 宿主回调基址（可为空）。
// [返回] string origin，无可用绝对地址时为空串。
// 最近修改时间：2026-12-13 10:30:00；改动原因：抽取 origin 选择逻辑便于测试。
func bridgeOrigin(baseURL string) string {
	if parsed, err := url.Parse(strings.TrimSpace(baseURL)); err == nil {
		if parsed.Scheme == "http" || parsed.Scheme == "https" {
			if host := parsed.Host; host != "" {
				return parsed.Scheme + "://" + host
			}
		}
	}
	return currentPublicOrigin()
}

// buildBookmarkletScript 生成可长期复用的固定书签脚本。
//
// 脚本在华为 DevEco 页面上下文执行，因此 fetch 天然带登录 Cookie；
// 取到 tempToken 后跳回插件回调页，token 放 fragment，服务端日志只看到路径。
// 脚本不含 state，装一次即可长期复用。
//
// [参数] 无。
// [返回] string javascript: 开头的单行脚本（含 origin 占位符）。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签一键授权脚本。
func buildBookmarkletScript() string {
	callback := "/v0/resource/plugins/" + providerName + bridgeCallbackPath
	var b strings.Builder
	b.WriteString("javascript:(async()=>{try{")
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
