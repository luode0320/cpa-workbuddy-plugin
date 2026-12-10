package plugin

import (
	_ "embed"

	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 面板 HTML 由 panel.html 内嵌进插件二进制，随 .so 一起分发。
//
//go:embed panel.html
var panelHTML []byte

// 本文件实现 minimax-provider 的管理面板契约：
//   - Management API 路由：/v0/management/plugins/minimax-provider/*
//   - 浏览器资源路由：/v0/resource/plugins/minimax-provider/panel
// 路由风格与仓库内 workbuddy 等插件保持一致，宿主按注册表透传请求。

// managementRoute 是注册给宿主的一条管理路由。
type managementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description"`
}

// resourceRoute 是注册给宿主的一条浏览器可访问资源路由。
type resourceRoute struct {
	Path        string `json:"path"`
	Menu        string `json:"menu"`
	Description string `json:"description"`
}

// managementRegistrationResponse 是 management.register 的返回体。
type managementRegistrationResponse struct {
	Routes    []managementRoute  `json:"routes"`
	Resources []resourceRoute    `json:"resources"`
}

// managementRegistration 声明本插件拥有的全部管理路由与面板资源。
// [返回] 注册响应；路径统一以插件 ID 结尾，避免与其他插件冲突。
func managementRegistration() managementRegistrationResponse {
	base := "/plugins/" + pluginName
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "列出全部 MiniMax 账号及其额度状态。"},
			{Method: http.MethodPost, Path: base + "/refresh", Description: "刷新全部账号额度快照（可选 auth_index 只刷一个）。"},
			{Method: http.MethodPost, Path: base + "/test", Description: "对指定账号发起一次最小推理探活（body: {auth_index}）。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除指定账号及其凭据文件（body: {auth_index}）。"},
			{Method: http.MethodPost, Path: base + "/priority", Description: "调整账号调度优先级（body: {auth_index, priority}）。"},
		},
		Resources: []resourceRoute{
			{Path: "/panel", Menu: "MiniMax", Description: "MiniMax 账号面板：区域、套餐、额度窗口与探活结果。"},
		},
	}
}

// handleManagement 分发设备管理请求：资源路由直出面板 HTML，其余按路径分派。
// [参数] raw：宿主透传的管理请求原始 JSON。
// [返回] 信封化响应体；请求体无法解析时返回错误。
func (m *Manager) handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")

	// 浏览器资源路由不带管理鉴权，由宿主中间件负责整体保护。
	if req.Method == http.MethodGet && strings.HasSuffix(path, "/resource/plugins/"+pluginName+"/panel") {
		return okEnvelope(mgmtHTMLResponse(panelHTML)), nil
	}

	base := "/plugins/" + pluginName
	switch {
	case req.Method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.buildDashboard())), nil
	case req.Method == http.MethodPost && path == base+"/refresh":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleRefresh(req))), nil
	case req.Method == http.MethodPost && path == base+"/test":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleTest(req))), nil
	case req.Method == http.MethodPost && path == base+"/delete":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleDelete(req))), nil
	case req.Method == http.MethodPost && path == base+"/priority":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handlePriority(req))), nil
	}
	return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path})), nil
}

// mgmtJSONResponse 封装一个 JSON 管理响应。
// [参数] status：HTTP 状态码；v：任意可序列化结构。
// [返回] 带 Content-Type 的管理响应。
func mgmtJSONResponse(status int, v any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(v)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: h, Body: body}
}

// mgmtHTMLResponse 封装一个 HTML 管理响应。
// [参数] body：面板 HTML 字节。
// [返回] status=200 的管理响应。
func mgmtHTMLResponse(body []byte) pluginapi.ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: body}
}

// managementBody 解析管理请求的 JSON body，解析失败时返回空请求体。
func managementBody(req pluginapi.ManagementRequest) []byte {
	if len(req.Body) == 0 {
		return nil
	}
	return req.Body
}
