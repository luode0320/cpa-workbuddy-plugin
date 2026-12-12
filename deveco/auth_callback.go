package main

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleLoginCallback 处理书签回传的 tempToken。
//
// 书签跳回本路径时 token 放在 URL fragment（服务端看不到），由回调页脚本
// 经同源自定义头回传。首次打开只返回接收页，第二次请求才真正换票落盘。
// token 绝不进 query，避免落进宿主访问日志。
//
// [参数] req 宿主透传的管理请求。
// [返回] pluginapi.ManagementResponse 页面或 JSON 回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签授权回调处理。
func handleLoginCallback(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	strict := state != ""
	if strict && !validBridgeState(state) {
		return bridgeCallbackShell(state, "授权会话不存在或已过期（15 分钟有效）。请回到管理页重新发起。")
	}

	tempToken := strings.TrimSpace(req.Headers.Get(bridgeTokenHeader))
	upstreamErr := strings.TrimSpace(req.Headers.Get(bridgeErrorHeader))

	// 首次打开：服务端看不到 fragment，先返回接收页由脚本回传。
	if tempToken == "" && upstreamErr == "" {
		return bridgeCallbackShell(state, "")
	}

	// 重放保护：会话已成功登记时不再二次兑换。
	if strict && bridgeHasResult(state) {
		return bridgeJSONResponse(http.StatusOK, map[string]any{
			"ok": true, "message": "该授权已完成，请回到管理页查看账号。",
		})
	}

	if tempToken == "" {
		reason := "书签未取到 tempToken"
		if upstreamErr != "" {
			reason = "页面报告：" + upstreamErr
		}
		if strict {
			markBridgeFailed(state, reason)
		}
		return bridgeJSONResponse(http.StatusOK, map[string]any{
			"ok": false, "message": reason + "。请确认已在华为页面完成登录后重试。",
		})
	}

	rec, err := exchangeAndSaveBridgeAuth(tempToken)
	if err != nil {
		if strict {
			markBridgeFailed(state, err.Error())
		}
		return bridgeJSONResponse(http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}

	adopted := false
	if strict {
		markBridgeSaved(state, rec)
	} else {
		// 固定书签不带 state，认领最近的宿主弹窗会话让其自动关闭。
		adopted = adoptPendingBridgeSession(rec)
	}
	message := "授权成功，账号已保存；回到面板点「刷新账号」即可看到。"
	if adopted || strict {
		message = "授权成功，正在通知管理页…"
	}
	return bridgeJSONResponse(http.StatusOK, map[string]any{
		"ok": true, "label": rec.label, "message": message,
	})
}

// bridgeHasResult 判断会话是否已有成功结果。
//
// [参数] state 会话标识。
// [返回] bool 是否已完成。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增回调重放保护。
func bridgeHasResult(state string) bool {
	result := bridgePoll(state)
	return result.ok && result.auth != nil
}

// exchangeAndSaveBridgeAuth 用 tempToken 换取凭据并落盘。
//
// [参数] tempToken 华为页面取到的临时票据。
// [返回] bridgeAuthRecord 落盘记录；error 失败原因。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签授权换票落盘。
func exchangeAndSaveBridgeAuth(tempToken string) (bridgeAuthRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sa, err := newClient(currentConfig()).exchangeCredentials(ctx, tempToken)
	if err != nil {
		return bridgeAuthRecord{}, err
	}
	ad := toAuthData(sa)
	name, err := saveLoginCredential(ad)
	if err != nil {
		return bridgeAuthRecord{}, err
	}
	return bridgeAuthRecord{authFile: name, auth: ad, label: ad.Label}, nil
}

// bridgeCallbackShell 渲染 token 接收页。
//
// [参数] state 会话标识；detail 非空时为错误说明。
// [返回] pluginapi.ManagementResponse 页面回包。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增 fragment 接收页。
func bridgeCallbackShell(state, detail string) pluginapi.ManagementResponse {
	var b strings.Builder
	writeBridgeHead(&b, state, "DevEco 授权回调")
	if detail != "" {
		b.WriteString("<h1>无法继续</h1><div class=\"err\">" + htmlEscape(detail) + "</div>")
		b.WriteString("</div></body></html>")
		return bridgeHTMLResponse(b.String())
	}
	b.WriteString("<h1>正在完成授权</h1><div id=\"result\" class=\"note\">正在接收票据…</div>")
	b.WriteString("<script>")
	b.WriteString("var STATE=document.body.getAttribute('data-state')||'';")
	b.WriteString("var IMPORT='/v0/resource/plugins/" + providerName + bridgeCallbackPath + "'+(STATE?'?state='+encodeURIComponent(STATE):'');")
	b.WriteString("var p=new URLSearchParams(location.hash.replace(/^#/,''));")
	b.WriteString("var token=p.get('token')||'';var err=p.get('err')||'';")
	b.WriteString("var box=document.getElementById('result');")
	b.WriteString("function show(t,c){box.className=c;box.textContent=t}")
	b.WriteString("if(!token&&!err){show('未收到票据，请回到管理页重新发起授权。','err')}else{")
	b.WriteString("var headers={};if(token){headers['" + bridgeTokenHeader + "']=token}else{headers['" + bridgeErrorHeader + "']=err}")
	b.WriteString("fetch(IMPORT,{method:'GET',cache:'no-store',headers:headers})")
	b.WriteString(".then(function(r){return r.json()}).then(function(d){")
	b.WriteString("history.replaceState(null,'',location.pathname+location.search);")
	b.WriteString("if(d&&d.ok){document.querySelector('h1').textContent='授权成功';show((d.message||'')+(d.label?'　账号：'+d.label:''),'ok')}")
	b.WriteString("else{document.querySelector('h1').textContent='授权失败';show((d&&d.message)||'未知错误','err')}")
	b.WriteString("}).catch(function(e){show('提交失败：'+(e&&e.message?e.message:String(e)),'err')})}")
	b.WriteString("</script></div></body></html>")
	return bridgeHTMLResponse(b.String())
}
