package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// resourcePath 是面板在管理中心侧栏的挂载路径。
	resourcePath = "/panel"
	// menuLabel 是侧栏菜单展示名。
	menuLabel = "DevEco"
)

//go:embed panel.html
var panelHTML []byte

// managementRegistration 声明本插件的管理接口与资源页路由。
//
// [参数] 无。
// [返回] pluginapi.ManagementRegistrationResponse：登记信息。
// 最近修改时间：2026-12-15 01:30:00；改动原因：刷新配额路由描述支持指定 auth_index。
func managementRegistration() pluginapi.ManagementRegistrationResponse {
	base := "/plugins/" + providerName
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "DevEco 账号列表：身份、令牌到期、配额与错误信息。"},
			{Method: http.MethodPost, Path: base + "/refresh", Description: "强制刷新全部账号（或 auth_index 指定账号）的配额与令牌状态。"},
			{Method: http.MethodPost, Path: base + "/renew", Description: "保号刷新：强制为全部账号（或 auth_index 指定账号）换一次新令牌。"},
			{Method: http.MethodGet, Path: base + "/renew/status", Description: "续期状态：承诺间隔、判定粒度、触发阈值与 24h 兜底窗口。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "某账号可用模型列表（auth_index 查询参数）。"},
			{Method: http.MethodPost, Path: base + "/test-active", Description: "对某账号的指定模型发起一次最小推理探测（body: {auth_index, model}）。"},
			{Method: http.MethodPost, Path: base + "/login/start", Description: "发起书签授权，返回引导页地址与轮询 state。"},
			{Method: http.MethodGet, Path: base + "/login/poll", Description: "轮询书签授权结果，成功后落盘账号（query: state）。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除一个账号及其认证文件（body: {auth_index}）。"},
			{Method: http.MethodGet, Path: base + "/export", Description: "导出全部账号为 JSON 备份文件。"},
			{Method: http.MethodGet, Path: base + "/export/zip", Description: "导出全部账号为 ZIP（每账号一个 JSON）。"},
			{Method: http.MethodPost, Path: base + "/import", Description: "从导出的 JSON 导入账号并写入宿主凭据目录。"},
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: resourcePath, Menu: menuLabel, Description: "DevEco Code 面板：账号授权登录、配额、模型与数据导入导出。"},
			{Path: "/login", Description: "书签授权引导页：安装一次授权书签，之后在华为页面点一下即可完成授权。"},
			{Path: bridgeCallbackPath, Description: "书签授权回调页：接收 tempToken 并换票落盘（免管理密钥）。"},
		},
	}
}

// handleManagement 分派管理接口请求。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-15 01:30:00；改动原因：刷新配额支持按 auth_index 单账号回源。
func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")
	rememberPublicOrigin(req.Headers)

	// 浏览器资源页不鉴权：页面是静态 HTML，不含任何凭据；
	// 所有数据都走带鉴权的 management 前缀。
	resPrefix := "/v0/resource/plugins/" + providerName
	if req.Method == http.MethodGet && strings.HasPrefix(path, resPrefix) {
		sub := strings.TrimPrefix(path, resPrefix)
		if sub == "/login" {
			return okEnvelope(handleLoginBridge(req.Query.Get("state")))
		}
		if sub == bridgeCallbackPath {
			return okEnvelope(handleLoginCallback(req))
		}
		return okEnvelope(mgmtHTMLResponse(servePanel(sub)))
	}

	base := "/v0/management/plugins/" + providerName
	switch {
	case req.Method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildDashboard(req.Query.Get("refresh") == "1", "")))
	case req.Method == http.MethodPost && path == base+"/refresh":
		authIndex := strings.TrimSpace(req.Query.Get("auth_index"))
		if authIndex == "" && len(req.Body) > 0 {
			var body struct {
				AuthIndex string `json:"auth_index"`
			}
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return okEnvelope(mgmtJSONResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
			}
			authIndex = strings.TrimSpace(body.AuthIndex)
		}
		// 指定单账号时先确认凭据可读，避免不存在的 auth_index 被静默当成成功。
		if authIndex != "" {
			if sa, err := credentialsForAuth(authIndex); err != nil || sa == nil {
				return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{
					"error":      "read credential failed",
					"auth_index": authIndex,
				}))
			}
		}
		dashboard := buildDashboard(true, authIndex)
		// 回源成功后立刻落盘快照。
		if errPersist := persistQuotaSnapshot(); errPersist != nil {
			logWarn("quota snapshot persist failed", map[string]any{
				"error": truncate(errPersist.Error(), 200),
			})
		}
		return okEnvelope(mgmtJSONResponse(http.StatusOK, dashboard))
	case req.Method == http.MethodPost && path == base+"/renew":
		return okEnvelope(handleRenewNow(req))
	case req.Method == http.MethodGet && path == base+"/renew/status":
		return okEnvelope(handleRenewStatus())
	case req.Method == http.MethodGet && path == base+"/models":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, dashboardModels(req.Query.Get("auth_index"))))
	case req.Method == http.MethodPost && path == base+"/test-active":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleTestActive(req)))
	case req.Method == http.MethodPost && path == base+"/login/start":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelLoginStart()))
	case req.Method == http.MethodGet && path == base+"/login/poll":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelLoginPoll(req)))
	case req.Method == http.MethodPost && path == base+"/delete":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleDeleteAuth(req)))
	case req.Method == http.MethodGet && path == base+"/export":
		return okEnvelope(handleExportJSON())
	case req.Method == http.MethodGet && path == base+"/export/zip":
		return okEnvelope(handleExportZIP())
	case req.Method == http.MethodPost && path == base+"/import":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleImportAccounts(req)))
	default:
		return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path}))
	}
}

// mgmtHTMLResponse 构造 HTML 回包。
//
// [参数] body 页面字节。
// [返回] pluginapi.ManagementResponse：回包。
// 最近修改时间：2026-12-13 05:50:00；改动原因：新增管理回包构造。
func mgmtHTMLResponse(body []byte) pluginapi.ManagementResponse {
	header := http.Header{}
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: body}
}

// mgmtJSONResponse 构造 JSON 回包。
//
// [参数] status HTTP 状态码；v 响应对象。
// [返回] pluginapi.ManagementResponse：回包。
// 最近修改时间：2026-12-13 05:50:00；改动原因：新增管理回包构造。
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

// servePanel 返回面板 HTML。
//
// [参数] sub 资源路径剩余部分。
// [返回] []byte：页面字节。
// 最近修改时间：2026-12-13 05:50:00；改动原因：新增面板资源服务。
func servePanel(sub string) []byte {
	if sub != "" && sub != "/" && sub != resourcePath && sub != resourcePath+".html" {
		return []byte("<h1>404</h1>")
	}
	return panelHTML
}
