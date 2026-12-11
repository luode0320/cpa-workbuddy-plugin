package plugin

import (
	_ "embed"

	"encoding/json"
	"net/http"
	"strings"
	"sync"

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

// managementBasePath 缓存宿主在 management.register 中注入的路径前缀
// （通常是 /v0/management）。宿主透传给插件的 ManagementRequest.Path 是
// 带该前缀的完整路径，分派时必须按它匹配，否则会全部落到 404 分支。
var (
	managementBasePathMu    sync.RWMutex
	managementBasePathValue string
)

// setManagementBasePath 记录宿主下发的前缀；空值不覆盖已知值。
// [参数] p：宿主注入的 BasePath，例如 /v0/management。
func setManagementBasePath(p string) {
	if trimmed := strings.TrimRight(strings.TrimSpace(p), "/"); trimmed != "" {
		managementBasePathMu.Lock()
		managementBasePathValue = trimmed
		managementBasePathMu.Unlock()
	}
}

// loadedManagementBasePath 返回当前已知前缀，未收到时回落到默认值。
// [返回] 形如 /v0/management 的前缀。
func loadedManagementBasePath() string {
	managementBasePathMu.RLock()
	defer managementBasePathMu.RUnlock()
	if managementBasePathValue != "" {
		return managementBasePathValue
	}
	return "/v0/management"
}

// managementRegistration 声明本插件拥有的全部管理路由与面板资源。
// [返回] 注册响应；路径统一以插件 ID 结尾，避免与其他插件冲突。
func managementRegistration() managementRegistrationResponse {
	base := "/plugins/" + pluginName
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "列出全部 MiniMax 账号及其额度状态。"},
			{Method: http.MethodPost, Path: base + "/refresh", Description: "刷新全部账号额度快照（可选 auth_index 只刷一个）。"},
			{Method: http.MethodPost, Path: base + "/test", Description: "对指定账号发起一次最小推理探活（body: {auth_index, model}，model 可选）。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "列出账号可用于模型测试的模型（query: auth_index）。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除指定账号及其凭据文件（body: {auth_index}）。"},
			{Method: http.MethodPost, Path: base + "/priority", Description: "调整账号调度优先级（body: {auth_index, priority}）。"},
			{Method: http.MethodPost, Path: base + "/checkin", Description: "对登录授权账号执行每日签到（body: {auth_index}，留空表示全部）。"},
			{Method: http.MethodPost, Path: base + "/login/start", Description: "面板发起设备码登录并返回授权页地址（body: {region}）。"},
			{Method: http.MethodPost, Path: base + "/login/poll", Description: "轮询面板发起的登录会话，成功后凭据已写入账号库（body: {state}）。"},
			{Method: http.MethodPost, Path: base + "/import", Description: "导入 MiniMax 凭据 JSON（API Key 或登录授权）到宿主账号库。"},
			{Method: http.MethodGet, Path: base + "/export", Description: "导出全部 MiniMax 凭据为单个 JSON 文档。"},
			{Method: http.MethodGet, Path: base + "/export/zip", Description: "导出每个账号为独立 JSON 文件的 zip 归档。"},
		},
		Resources: []resourceRoute{
			{Path: "/panel", Menu: "MiniMax", Description: "MiniMax 账号面板：区域、套餐、额度窗口与探活结果。"},
		},
	}
}

// handleManagement 分发设备管理请求：资源路由直出面板 HTML，其余按路径分派。
// [参数] raw：宿主透传的管理请求原始 JSON。
// [返回] 信封化响应体；请求体无法解析时返回错误。
// handleManagementRegister 接收宿主下发的管理前缀并返回路由声明。
// [参数] request：宿主透传的 management.register 请求体。
// [返回] 信封化的注册响应。
func (m *Manager) handleManagementRegister(request []byte) ([]byte, error) {
	var req pluginapi.ManagementRegistrationRequest
	if err := json.Unmarshal(request, &req); err == nil {
		setManagementBasePath(req.BasePath)
	}
	return okEnvelope(managementRegistration()), nil
}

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

	// 宿主透传的是带管理前缀的完整路径（例如 /v0/management/plugins/minimax-provider/accounts），
	// 这里先剥离宿主前缀，再按 /plugins/<id> 之后的相对路径分派。
	base := "/plugins/" + pluginName
	if trimmed := strings.TrimPrefix(path, loadedManagementBasePath()); trimmed != path {
		path = trimmed
	}
	switch {
	case req.Method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.buildDashboard())), nil
	case req.Method == http.MethodPost && path == base+"/refresh":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleRefresh(req))), nil
	case req.Method == http.MethodPost && path == base+"/test":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleTest(req))), nil
	case req.Method == http.MethodGet && path == base+"/models":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handlePanelModels(req))), nil
	case req.Method == http.MethodPost && path == base+"/delete":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleDelete(req))), nil
	case req.Method == http.MethodPost && path == base+"/priority":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handlePriority(req))), nil
	case req.Method == http.MethodPost && path == base+"/checkin":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleCheckin(req))), nil
	case req.Method == http.MethodPost && path == base+"/login/start":
		return okEnvelope(m.handleLoginStart(req)), nil
	case req.Method == http.MethodPost && path == base+"/login/poll":
		return okEnvelope(m.handleLoginPoll(req)), nil
	case req.Method == http.MethodPost && path == base+"/import":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleImport(req))), nil
	case req.Method == http.MethodGet && path == base+"/export":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, m.handleExport(req))), nil
	case req.Method == http.MethodGet && path == base+"/export/zip":
		return okEnvelope(m.handleExportZip(req)), nil
	}
	return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path})), nil
}

// handleLoginStart 供面板发起设备码登录，返回授权页地址与会话标识。
// [参数] req：管理请求，body 形如 {"region":"cn"}。
// [返回] 200 + {ok, url, state, region, expires_at}；失败时 ok=false 并带 error。
// 最近修改时间：2026-12-11 14:12:00；改动原因：新增，面板登录改走插件自有管理路由。
func (m *Manager) handleLoginStart(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	// 1. 解析面板选择的区域，缺省时由 OAuth 流程回落到国内版。
	var payload struct {
		Region string `json:"region"`
	}
	if body := managementBody(req); len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		}
	}
	// 2. 申请设备码并登记登录会话。
	start, err := m.startDeviceLogin(m.workContext(), payload.Region, m.hostDoFunc())
	if err != nil {
		return mgmtJSONResponse(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
	}
	// 3. 返回面板打开授权页与会话轮询所需的字段。
	return mgmtJSONResponse(http.StatusOK, map[string]any{
		"ok":         true,
		"url":        start.URL,
		"state":      start.State,
		"region":     start.Metadata["region"],
		"expires_at": start.ExpiresAt,
	})
}

// handleLoginPoll 供面板轮询登录结果，成功时凭据已写入宿主账号库。
// [参数] req：管理请求，body 形如 {"state":"..."}。
// [返回] 200 + {ok, phase, message}，phase 取 pending / success / error。
// 最近修改时间：2026-12-11 14:12:00；改动原因：新增，面板登录轮询入口。
func (m *Manager) handleLoginPoll(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	// 1. 解析面板持有的会话标识。
	var payload struct {
		State string `json:"state"`
	}
	if body := managementBody(req); len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"ok": false, "phase": "error", "message": "请求体不是合法 JSON"})
		}
	}
	// 2. 轮询一次会话状态。
	poll, err := m.pollDeviceLogin(m.workContext(), payload.State, m.hostDoFunc())
	if err != nil {
		return mgmtJSONResponse(http.StatusOK, map[string]any{"ok": false, "phase": "error", "message": err.Error()})
	}
	// 3. 把宿主登录状态归一到面板可判断的三态。
	phase := "pending"
	switch poll.Status {
	case pluginapi.AuthLoginStatusSuccess:
		phase = "success"
	case pluginapi.AuthLoginStatusError:
		phase = "error"
	}
	return mgmtJSONResponse(http.StatusOK, map[string]any{
		"ok":      phase == "success",
		"phase":   phase,
		"message": poll.Message,
	})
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
