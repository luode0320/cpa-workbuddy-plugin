package main

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// resourcePath 是面板在管理中心侧栏的挂载路径。
const resourcePath = "/panel"

// menuLabel 是侧栏菜单展示名。
const menuLabel = "Loomy"

//go:embed panel.html
var panelHTML []byte

// mgmtJSONResponse 构造 JSON 管理回包。
//
// [参数] status HTTP 状态码；v 响应对象。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 管理回包构造。
func mgmtJSONResponse(status int, v any) pluginapi.ManagementResponse {
	body, err := json.Marshal(v)
	if err != nil {
		body = []byte(`{"error":"encode failed"}`)
		status = http.StatusInternalServerError
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: header, Body: body}
}

// mgmtHTMLResponse 构造 HTML 管理回包。
//
// [参数] body 页面字节。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 面板 HTML 回包。
func mgmtHTMLResponse(body []byte) pluginapi.ManagementResponse {
	header := http.Header{}
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: body}
}

// servePanel 返回面板 HTML。
//
// [参数] sub 资源路径剩余部分。
// [返回] []byte 页面字节。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 面板资源服务。
func servePanel(sub string) []byte {
	if sub != "" && sub != "/" && sub != resourcePath && sub != resourcePath+".html" {
		return []byte("<h1>404</h1>")
	}
	return panelHTML
}
