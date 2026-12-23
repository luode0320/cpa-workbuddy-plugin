// management.go 实现 shangtang 插件的管理接口注册声明与请求入口。
// 管理路由统一登记在 managementRegistration() 表中，处理函数经 registerManagementRoute 挂接，
// 避免路由路径散落在各处；handleManagement 把处理结果统一包装为 pluginapi.ManagementResponse 供宿主解码。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// managementBase 是宿主管理 API 中本插件的路由前缀。
const managementBase = "/plugins/" + providerName

// resourceBase 是宿主为插件暴露浏览器可访问资源的路由前缀。
const resourceBase = "/v0/resource/plugins/" + providerName

// 管理路由路径后缀常量：路由登记表与面板动作共用同一命名，避免路径字面量散落。
const (
	// mgmtPathAccounts 是账号列表路由后缀。
	mgmtPathAccounts = "/accounts"
	// mgmtPathRefresh 是手动刷新积分路由后缀。
	mgmtPathRefresh = "/refresh"
	// mgmtPathRefreshStatus 是刷新摘要查询路由后缀。
	mgmtPathRefreshStatus = "/refresh/status"
	// mgmtPathCredits 是实时积分查询路由后缀。
	mgmtPathCredits = "/credits"
	// mgmtPathCheckin 是手动签到路由后缀。
	mgmtPathCheckin = "/checkin"
	// mgmtPathCheckinConfig 是签到配置路由后缀。
	mgmtPathCheckinConfig = "/checkin/config"
	// mgmtPathImport 是账号导入路由后缀。
	mgmtPathImport = "/import"
	// mgmtPathExport 是整库 JSON 导出路由后缀。
	mgmtPathExport = "/export"
	// mgmtPathExportZip 是逐账号 zip 导出路由后缀。
	mgmtPathExportZip = "/export/zip"
	// mgmtPathSelect 是选择账号路由后缀。
	mgmtPathSelect = "/select"
	// mgmtPathDelete 是删除账号路由后缀。
	mgmtPathDelete = "/delete"
	// mgmtPathPermanentClear 是清除账号失败状态路由后缀。
	mgmtPathPermanentClear = "/permanent/clear"
	// mgmtPathModels 是账号可用模型列表路由后缀。
	mgmtPathModels = "/models"
	// mgmtPathTestActive 是账号探活测试路由后缀。
	mgmtPathTestActive = "/test-active"
	// mgmtPathLoginStart 是面板登录发起路由后缀。
	mgmtPathLoginStart = "/login/start"
	// mgmtPathLoginPoll 是面板登录轮询路由后缀。
	mgmtPathLoginPoll = "/login/poll"
)

// 管理请求读取的查询参数键名。
const (
	// mgmtQueryAuthID 是指定单个账号的 auth_id 查询键。
	mgmtQueryAuthID = "auth_id"
	// mgmtQueryState 是登录轮询的 state 查询键。
	mgmtQueryState = "state"
	// mgmtQueryCode 是登录轮询提交的授权码查询键。
	mgmtQueryCode = "code"
	// mgmtQueryInput 是登录轮询提交的授权码或回调地址查询键。
	mgmtQueryInput = "input"
)

// authDirUnavailableMessage 是管理路由与导入流程共用的 auth 目录不可用文案。
const authDirUnavailableMessage = "auth 目录不可用"

// managementRoute 描述一条管理 API 路由声明。
// handler 与宿主 ManagementRoute.Handler 语义一致：宿主注册时据 Non-nil 判定有效，
// 无效路由（Handler 为 nil）会被宿主静默跳过，对应请求一律 404/502。
type managementRoute struct {
	Method      string                       `json:"method"`
	Path        string                       `json:"path"`
	Description string                       `json:"description,omitempty"`
	Handler     pluginapi.ManagementHandler  `json:"-"`
}

// resourceRoute 描述一个静态资源入口（如面板）。
// Handler 与宿主 ResourceRoute.Handler 语义一致，必须指向本插件管理入口。
type resourceRoute struct {
	Path        string                       `json:"path"`
	Menu        string                       `json:"menu,omitempty"`
	Description string                       `json:"description,omitempty"`
	// Type 是资源响应的内容类型，供宿主与前台识别响应格式。
	Type    string                      `json:"type,omitempty"`
	Handler pluginapi.ManagementHandler `json:"-"`
}

// managementRegistrationResponse 是 management.register 的响应结构。
type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

// managementRouteSpec 是路由表里的一条注册项，同时保存声明与处理函数。
// managementRouteFunc 把普通处理函数适配成宿主需要的 pluginapi.ManagementHandler。
// 宿主经 RPC 解码后会用自己的适配器覆盖 Handler，本地非空实例只用于满足路由有效性判定。
type managementRouteFunc func(pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error)

// HandleManagement 实现 pluginapi.ManagementHandler 接口，直接转调函数体。
// [参数] ctx：宿主请求上下文（本地适配不使用）；req：宿主管理请求。
// [返回] pluginapi.ManagementResponse：处理结果；error：处理失败时的错误。
// 最近修改时间：2026-12-22；改动原因：修复管理路由与资源路由因 Handler 为 nil 被宿主跳过导致的 404/502。
func (f managementRouteFunc) HandleManagement(_ context.Context, req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	return f(req)
}

// managementRouteSpec 是路由表里的一条注册项，同时保存声明与处理函数。
type managementRouteSpec struct {
	// route 是暴露给宿主的路由声明（方法、路径与说明）。
	route managementRoute
	// handler 是该路由的管理请求处理函数。
	handler func(pluginapi.ManagementRequest) any
}

// managementRefreshSummary 是 POST /refresh 与 GET /refresh/status 共享的刷新摘要。
type managementRefreshSummary struct {
	// UpdatedAt 是最近一次刷新时间（UTC，RFC3339）。
	UpdatedAt string `json:"updated_at"`
	// Count 是本次刷新遍历到的账号条数。
	Count int `json:"count"`
	// Total 是非未知账号可用积分之和。
	Total int64 `json:"total"`
	// UnknownCount 是积分未知（-1）的账号条数。
	UnknownCount int `json:"unknown_count"`
}

var (
	// managementRoutes 是当前已登记的路由表，按登记顺序保存。
	managementRoutes []managementRouteSpec
	// managementResources 是当前已登记的静态资源列表。
	managementResources []resourceRoute
	// managementTableMu 保护管理路由表与资源列表的并发重建与查找。
	managementTableMu sync.Mutex
	// managementStateMu 保护面板级内存状态（选中账号与最近刷新摘要）。
	managementStateMu sync.Mutex
	// managementSelectedAuth 是面板当前选中的账号索引，空串表示未选中。
	managementSelectedAuth = ""
	// managementLastRefresh 是最近一次 /refresh 记录的刷新摘要。
	managementLastRefresh = managementRefreshSummary{}
)

// registerManagementRoute 把一条管理路由登记到路由表，供注册声明与请求分派共用。
// 调用方须为 init 单线程阶段或已持有 managementTableMu（managementRegistration 重建时）。
// [参数] method：HTTP 方法；path：完整管理路径（含 /plugins/<provider> 前缀）；description：路由说明；handler：处理函数。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 新增统一路由注册辅助函数，后续任务复用。
func registerManagementRoute(method, path, description string, handler func(pluginapi.ManagementRequest) any) {
	if handler == nil {
		return
	}
	spec := managementRouteSpec{
		route: managementRoute{
			Method:      method,
			Path:        path,
			Description: description,
		},
		handler: handler,
	}
	// 宿主 normalizeManagementRoute 以 Handler != nil 判定路由有效，
	// 缺失时整条路由被静默跳过（请求 404）。经宿主 RPC 调用时真正的 Handler 由宿主适配器注入，
	// 这里只需保证非 nil 且不参与 JSON 序列化。
	spec.route.Handler = managementRouteFunc(func(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
		return managementResultResponse(handler(req)), nil
	})
	managementRoutes = append(managementRoutes, spec)
}

// managementRegistration 返回本插件当前已注册的管理路由表。
// [参数] 无。
// [返回] managementRegistrationResponse：18 条路径共 19 条路由与 /panel 资源声明。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐账号、刷新、导入导出、选择删除与登录路由，形成完整管理路由表。
func managementRegistration() managementRegistrationResponse {
	managementTableMu.Lock()
	defer managementTableMu.Unlock()
	// 1. 路由表保持幂等：每次重建前先清空，避免重复登记。
	managementRoutes = managementRoutes[:0]
	managementResources = managementResources[:0]
	// 2. 账号与积分路由：账号列表、手动刷新、刷新摘要与实时积分。
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathAccounts, "List accounts with credits snapshot and selected account.", func(req pluginapi.ManagementRequest) any {
		return handleAccountsList(req)
	})
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathRefresh, "Refresh credits for all accounts and record refresh summary.", func(req pluginapi.ManagementRequest) any {
		return handleRefreshNow(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathRefreshStatus, "Read last refresh summary.", func(req pluginapi.ManagementRequest) any {
		return handleRefreshStatus(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathCredits, "Get real-time credits for one or all accounts.", func(req pluginapi.ManagementRequest) any {
		return handleCreditsQuery(req)
	})
	// 3. 续期路由与其它路由一起重建，避免 init() 登记的条目被清空。
	registerKeepaliveRoutes()
	// 4. 每日签到路由：手动签到与签到配置读取与写入。
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathCheckin, "Manual daily check-in for one account.", func(req pluginapi.ManagementRequest) any {
		return handleManualCheckin(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathCheckinConfig, "Read daily check-in config.", func(req pluginapi.ManagementRequest) any {
		return handleCheckinConfig(req)
	})
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathCheckinConfig, "Update daily check-in config.", func(req pluginapi.ManagementRequest) any {
		return handleCheckinConfig(req)
	})
	// 5. 导入导出路由：凭据导入、整库 JSON 导出与逐账号 zip 导出。
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathImport, "Import account credentials JSON into auth directory.", func(req pluginapi.ManagementRequest) any {
		return handleImportAuth(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathExport, "Export account credentials as JSON backup.", func(req pluginapi.ManagementRequest) any {
		return handleExportAuth(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathExportZip, "Export each credential as its own JSON file inside one zip archive.", func(req pluginapi.ManagementRequest) any {
		return handleExportAuthZip(req)
	})
	// 6. 账号运维路由：选择账号、删除账号与清除失败状态。
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathSelect, "Select the active account used by the panel.", func(req pluginapi.ManagementRequest) any {
		return handleSelectAuth(req)
	})
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathDelete, "Delete one account and its auth file.", func(req pluginapi.ManagementRequest) any {
		return handleDeleteAuth(req)
	})
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathPermanentClear, "Clear failure state of one account.", func(req pluginapi.ManagementRequest) any {
		return handleClearPermanent(req)
	})
	// 7. 模型列表与探活路由。
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathModels, "List models available for one account.", func(req pluginapi.ManagementRequest) any {
		return handleModelsQuery(req)
	})
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathTestActive, "Send an active ping chat inference request for one account.", func(req pluginapi.ManagementRequest) any {
		return handleTestActive(req)
	})
	// 8. 登录路由：面板发起授权码登录与轮询授权结果。
	registerManagementRoute(http.MethodPost, managementBase+mgmtPathLoginStart, "Start authorization code login and return auth URL and state.", func(req pluginapi.ManagementRequest) any {
		return handleLoginStartManagement(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+mgmtPathLoginPoll, "Poll login status with state and optional authorization code.", func(req pluginapi.ManagementRequest) any {
		return handleLoginPollManagement(req)
	})
	// 9. 面板资源条目：宿主据此暴露 <resourceBase>/panel。
	managementResources = append(managementResources, resourceRoute{
		Path:        panelResourcePath,
		Menu:        pluginDisplayName,
		Description: "shangtang 面板：积分汇总、账号运维、签到、模型测试与导入导出。",
		Type:        panelContentType,
		// 资源路由同样以 Handler != nil 判定有效；缺省会直接 502（management route not found）。
		Handler: managementRouteFunc(func(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
			return panelResourceResponse(req), nil
		}),
	})
	// 10. 登录桥接页资源条目：宿主「账号登录」弹窗打开的引导页，无需管理密钥。
	managementResources = append(managementResources, resourceRoute{
		Path:        loginBridgePath,
		Description: "shangtang 登录引导页：承接官方授权页回调并提交授权码。",
		Type:        "text/html; charset=utf-8",
		Handler: managementRouteFunc(func(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
			return handleLoginBridge(req), nil
		}),
	})
	routes := make([]managementRoute, 0, len(managementRoutes))
	for _, spec := range managementRoutes {
		routes = append(routes, spec.route)
	}
	resources := append([]resourceRoute(nil), managementResources...)
	return managementRegistrationResponse{Routes: routes, Resources: resources}
}

// handleManagement 处理宿主转发的管理 API 请求：解码请求后按路由表分派到对应处理函数。
// [参数] raw：宿主管理请求 JSON。
// [返回] []byte：统一响应封包（result 为 ManagementResponse）；error：请求解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-14 把路由处理结果统一包装为 ManagementResponse 供宿主解码。
func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	// 1. 确保路由表已按当前声明完整登记。
	_ = managementRegistration()
	path := strings.TrimRight(strings.TrimSpace(req.Path), "/")
	// 2. 无方法或路径时返回占位错误，保持对外可辨识。
	if req.Method == "" && path == "" {
		return errorEnvelope("management_not_ready", "management request is empty"), nil
	}
	// 3. 面板资源请求：仅 GET 可达，经响应捕获适配器返回宿主可解码的 ManagementResponse。
	if req.Method == http.MethodGet && path == resourceBase+panelResourcePath {
		return okEnvelope(panelResourceResponse(req))
	}
	// 3b. 登录桥接页：无需管理密钥的资源路由，承接宿主 OAuth 回调。
	if req.Method == http.MethodGet && path == loginBridgeFullPath {
		return okEnvelope(handleLoginBridge(req))
	}
	// 4. 面板脚本按完整管理前缀调用时归一化回路由表前缀，使面板接口可达。
	if path == panelAPIBase {
		path = managementBase
	} else if strings.HasPrefix(path, panelAPIBase+"/") {
		path = managementBase + strings.TrimPrefix(path, panelAPIBase)
	}
	// 5. 按方法加路径精确匹配路由表，处理结果统一包装成 ManagementResponse。
	managementTableMu.Lock()
	var routeHandler func(pluginapi.ManagementRequest) any
	for _, spec := range managementRoutes {
		if spec.route.Method == req.Method && spec.route.Path == path {
			routeHandler = spec.handler
			break
		}
	}
	managementTableMu.Unlock()
	if routeHandler != nil {
		return okEnvelope(managementResultResponse(routeHandler(req)))
	}
	return errorEnvelope("management_not_found", "management route not found: "+path), nil
}

// managementResultResponse 把路由处理函数返回值统一包装成宿主可解码的 ManagementResponse。
// [参数] result：处理函数返回的业务结构，或已经是 ManagementResponse 的响应。
// [返回] pluginapi.ManagementResponse：宿主管理通道响应。
// 最近修改时间：2026-12-21；改动原因：TASK-14 统一管理路由响应形态，避免宿主解出空 Body。
func managementResultResponse(result any) pluginapi.ManagementResponse {
	if resp, ok := result.(pluginapi.ManagementResponse); ok {
		return resp
	}
	return mgmtJSONResponse(http.StatusOK, result)
}

// mgmtJSONResponse 把业务结构序列化为 JSON 管理响应。
// [参数] status：HTTP 状态码；v：待序列化对象。
// [返回] pluginapi.ManagementResponse：带 JSON 内容类型的宿主响应。
// 最近修改时间：2026-12-21；改动原因：TASK-14 供各管理处理函数与导出接口复用 JSON 响应包装。
func mgmtJSONResponse(status int, v any) pluginapi.ManagementResponse {
	var body []byte
	if encoded, err := json.Marshal(v); err == nil {
		body = encoded
	} else {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"response marshal failed"}`)
	}
	header := http.Header{}
	header.Set(headerContentType, jsonContentType)
	return pluginapi.ManagementResponse{StatusCode: status, Headers: header, Body: body}
}

// managementSelectedAuthSnapshot 读取当前选中账号索引。
// [参数] 无。
// [返回] string：选中账号索引，未选中时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-14 为 /accounts 提供互斥读取选中状态。
func managementSelectedAuthSnapshot() string {
	managementStateMu.Lock()
	defer managementStateMu.Unlock()
	return managementSelectedAuth
}

// managementAuthIndexFromBody 从管理请求体读取 auth_index 或 auth_id 作为账号索引。
// [参数] req：宿主管理请求，Body 为 JSON。
// [返回] string：去除空白后的账号索引，缺省时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-14 让 /select、/delete 与 /permanent/clear 共用账号索引解析。
func managementAuthIndexFromBody(req pluginapi.ManagementRequest) string {
	var body struct {
		AuthIndex string `json:"auth_index"`
		AuthID    string `json:"auth_id"`
	}
	if len(bytes.TrimSpace(req.Body)) > 0 {
		_ = json.Unmarshal(req.Body, &body)
	}
	return firstNonEmptyString(body.AuthIndex, body.AuthID)
}

// handleAccountsList 处理 GET /accounts：列出本插件 auth 目录下的账号、积分快照与当前选中项。
// [参数] req：宿主管理请求（当前不读取参数）。
// [返回] map[string]any：items 账号列表与 selected 当前选中索引；读取目录失败时带 error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐账号列表管理路由。
func handleAccountsList(req pluginapi.ManagementRequest) map[string]any {
	_ = req
	selected := managementSelectedAuthSnapshot()
	files, err := listAuthFiles()
	if err != nil {
		return map[string]any{
			"items":    []map[string]any{},
			"selected": selected,
			"error":    redactErrorMessage(err.Error()),
		}
	}
	items := make([]map[string]any, 0, len(files))
	for _, path := range files {
		sa, loadErr := loadAuthFile(path)
		if loadErr != nil || sa == nil {
			continue
		}
		authIndex := creditsAuthIndex(sa, path)
		snap, ok := creditSnapshotGet(authIndex)
		if !ok {
			snap = unknownCreditSnapshot()
		}
		row := map[string]any{
			"auth_index": authIndex,
			"uid":        strings.TrimSpace(sa.UserID),
			"name":       firstNonEmptyString(strings.TrimSpace(sa.Note), shortAuthUID(sa.UserID)),
			"file":       authFileNameFor(sa),
			"disabled":   sa.Disabled,
			"credits":    snap,
		}
		// 授权到期时间只在凭据带 expires_at 时下发，0 表示未知（对齐 workbuddy 面板「授权到期」展示）。
		if expiresAt := authExpiresAtRFC3339(sa); expiresAt != "" {
			row["expires_at"] = expiresAt
		}
		items = append(items, row)
	}
	return map[string]any{"items": items, "selected": selected}
}

// handleRefreshNow 处理 POST /refresh：同步执行一次积分查询并把摘要记入内存。
// [参数] req：宿主管理请求，Query 可带 auth_index。
// [返回] creditsResponse：本次刷新得到的逐账号积分与汇总。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐手动刷新路由并记录 /refresh/status 摘要。
func handleRefreshNow(req pluginapi.ManagementRequest) creditsResponse {
	resp := handleCreditsQuery(req)
	managementStateMu.Lock()
	managementLastRefresh = managementRefreshSummary{
		UpdatedAt:    resp.UpdatedAt,
		Count:        len(resp.Items),
		Total:        resp.Total,
		UnknownCount: resp.UnknownCount,
	}
	managementStateMu.Unlock()
	return resp
}

// handleRefreshStatus 处理 GET /refresh/status：返回最近一次刷新的摘要，无记录时为零值。
// [参数] req：宿主管理请求（当前不读取参数）。
// [返回] managementRefreshSummary：最近一次刷新摘要。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐刷新状态查询路由。
func handleRefreshStatus(req pluginapi.ManagementRequest) managementRefreshSummary {
	_ = req
	managementStateMu.Lock()
	defer managementStateMu.Unlock()
	return managementLastRefresh
}

// managementAuthNotFound 构造管理路由查不到账号凭据时的错误文案。
// [参数] authIndex：请求传入的账号索引。
// [返回] string：带账号索引的错误文案。
// 最近修改时间：2026-12-21；改动原因：TASK-14 统一账号查找失败文案，避免跨文件重复字面量。
func managementAuthNotFound(authIndex string) string {
	return "未找到账号凭据: " + authIndex
}

// handleSelectAuth 处理 POST /select：校验账号存在后在内存记录选中索引。
// [参数] req：宿主管理请求，Body 含 auth_index 或 auth_id。
// [返回] map[string]any：selected 为规范化后的选中索引；缺参或账号不存在时返回 error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐面板选择账号管理路由。
func handleSelectAuth(req pluginapi.ManagementRequest) map[string]any {
	authIndex := managementAuthIndexFromBody(req)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"auth_index": authIndex, "error": managementAuthNotFound(authIndex)}
	}
	canonical := creditsAuthIndex(sa, sa.FilePath)
	managementStateMu.Lock()
	managementSelectedAuth = canonical
	managementStateMu.Unlock()
	return map[string]any{"selected": canonical}
}

// handleDeleteAuth 处理 POST /delete：校验安全路径后删除账号 auth 文件并清理失败状态与选中记录。
// [参数] req：宿主管理请求，Body 含 auth_index 或 auth_id。
// [返回] map[string]any：deleted 为 true 与删除文件名；缺参、账号不存在或路径不安全时返回 error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐面板删除账号管理路由。
func handleDeleteAuth(req pluginapi.ManagementRequest) map[string]any {
	authIndex := managementAuthIndexFromBody(req)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"auth_index": authIndex, "error": managementAuthNotFound(authIndex)}
	}
	target := filepath.Clean(strings.TrimSpace(sa.FilePath))
	dir := filepath.Clean(currentAuthDir())
	if !isSafeAuthPath(target) || dir == "" || filepath.Dir(target) != dir {
		return map[string]any{"auth_index": authIndex, "error": "拒绝删除非本插件 auth 目录内的文件"}
	}
	if removeErr := os.Remove(target); removeErr != nil {
		return map[string]any{"auth_index": authIndex, "error": "删除 auth 文件失败: " + redactErrorMessage(removeErr.Error())}
	}
	canonical := creditsAuthIndex(sa, target)
	resetAccountFailure(firstNonEmptyString(strings.TrimSpace(sa.UserID), canonical))
	managementStateMu.Lock()
	if managementSelectedAuth == canonical || managementSelectedAuth == authIndex || managementSelectedAuth == strings.TrimSpace(sa.UserID) {
		managementSelectedAuth = ""
	}
	managementStateMu.Unlock()
	return map[string]any{"deleted": true, "auth_index": canonical, "file": filepath.Base(target)}
}

// handleClearPermanent 处理 POST /permanent/clear：清零账号连续失败计数并解除冷却。
// [参数] req：宿主管理请求，Body 含 auth_index 或 auth_id。
// [返回] map[string]any：cleared 为 true 与账号索引；缺参或账号不存在时返回 error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 补齐清除账号失败状态的管理路由。
func handleClearPermanent(req pluginapi.ManagementRequest) map[string]any {
	authIndex := managementAuthIndexFromBody(req)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"auth_index": authIndex, "error": managementAuthNotFound(authIndex)}
	}
	canonical := creditsAuthIndex(sa, sa.FilePath)
	resetAccountFailure(firstNonEmptyString(strings.TrimSpace(sa.UserID), canonical))
	return map[string]any{"cleared": true, "auth_index": canonical}
}

// loginPollIntervalSeconds 从登录元数据中读取建议轮询间隔（秒），缺失时回退 loginPollInterval。
// [参数] metadata：登录发起响应携带的元数据。
// [返回] int：轮询间隔秒数。
// 最近修改时间：2026-12-21；改动原因：TASK-14 让面板登录弹窗拿到建议轮询间隔。
func loginPollIntervalSeconds(metadata map[string]any) int {
	if metadata != nil {
		if seconds, ok := jsonIntValue(metadata["poll_interval_seconds"]); ok && seconds > 0 {
			return seconds
		}
	}
	return int(loginPollInterval / time.Second)
}

// handleLoginStartManagement 处理 POST /login/start：生成 state 与官方授权页地址供面板展示。
// [参数] req：宿主管理请求（当前不读取参数）。
// [返回] map[string]any：provider、url、state、expires_at、poll_interval_seconds 与 metadata；失败时返回 status=error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 把宿主登录发起流程包装为面板可调用的管理路由。
func handleLoginStartManagement(req pluginapi.ManagementRequest) map[string]any {
	_ = req
	startReq, err := json.Marshal(pluginapi.AuthLoginStartRequest{
		Provider: providerName,
		Host:     pluginapi.HostConfigSummary{AuthDir: currentAuthDir()},
	})
	if err != nil {
		return map[string]any{"status": "error", "error": redactErrorMessage(err.Error())}
	}
	respRaw, err := handleLoginStart(startReq)
	if err != nil {
		return map[string]any{"status": "error", "error": redactErrorMessage(err.Error())}
	}
	var env envelope
	if err := json.Unmarshal(respRaw, &env); err != nil || !env.OK {
		message := "login start failed"
		if env.Error != nil && env.Error.Message != "" {
			message = env.Error.Message
		}
		return map[string]any{"status": "error", "error": message}
	}
	var start pluginapi.AuthLoginStartResponse
	if err := json.Unmarshal(env.Result, &start); err != nil {
		return map[string]any{"status": "error", "error": redactErrorMessage(err.Error())}
	}
	return map[string]any{
		"status":                "started",
		"provider":              start.Provider,
		// 面板直接给出带 loopback 回调参数的官方授权页地址，用户可复制到任意浏览器；宿主弹窗才走桥接页。
		"url":                   authorizeURL(start.State),
		"state":                 start.State,
		"expires_at":            start.ExpiresAt.UTC().Format(time.RFC3339),
		"poll_interval_seconds": loginPollIntervalSeconds(start.Metadata),
		"metadata":              start.Metadata,
	}
}

// handleLoginPollManagement 处理 GET /login/poll：按 state 推进登录，带授权码时兑换令牌并直写 auth 文件。
// [参数] req：宿主管理请求，Query 含 state 与可选 code 或 input，Body 也可携带同名 JSON 字段。
// [返回] map[string]any：status、message，成功时附 auth_id 与 file；不返回 StorageJSON 与令牌。
// 最近修改时间：2026-12-21；改动原因：TASK-14 把宿主登录轮询包装为面板可调用的管理路由并落盘新账号。
func handleLoginPollManagement(req pluginapi.ManagementRequest) map[string]any {
	queryValue := func(key string) string {
		if vals := req.Query[key]; len(vals) > 0 {
			return strings.TrimSpace(vals[0])
		}
		return ""
	}
	state := queryValue(mgmtQueryState)
	code := firstNonEmptyString(queryValue(mgmtQueryCode), queryValue(mgmtQueryInput))
	// 面板弹窗没有宿主回调文件通道：用户未粘贴授权码时由插件按 state 自取宿主回调文件。
	// 仅对存在待授权会话的 state 读取，避免误消费其它流程遗留的回调文件。
	if code == "" && state != "" {
		if _, ok := pendingLoginStore.get(state); ok {
			if callback, errCallback := readOAuthCallbackFile(currentAuthDir(), state); errCallback == nil {
				if msg := strings.TrimSpace(callback.Error); msg != "" {
					return map[string]any{"status": "error", "message": truncateAuthText(msg, authMsgMaxRunes)}
				}
				code = strings.TrimSpace(callback.Code)
			}
		}
	}
	if state == "" || code == "" {
		var body struct {
			State string `json:"state"`
			Code  string `json:"code"`
			Input string `json:"input"`
		}
		if len(bytes.TrimSpace(req.Body)) > 0 && json.Unmarshal(req.Body, &body) == nil {
			if state == "" {
				state = strings.TrimSpace(body.State)
			}
			if code == "" {
				code = firstNonEmptyString(body.Code, body.Input)
			}
		}
	}
	if state == "" {
		return map[string]any{"status": "error", "message": "missing state parameter"}
	}
	metadata := map[string]any{}
	if code != "" {
		metadata[mgmtQueryInput] = code
	}
	pollReq, err := json.Marshal(pluginapi.AuthLoginPollRequest{
		Provider: providerName,
		State:    state,
		Host:     pluginapi.HostConfigSummary{AuthDir: currentAuthDir()},
		Metadata: metadata,
	})
	if err != nil {
		return map[string]any{"status": "error", "message": redactErrorMessage(err.Error())}
	}
	pollRaw, err := handleLoginPoll(pollReq)
	if err != nil {
		return map[string]any{"status": "error", "message": redactErrorMessage(err.Error())}
	}
	var env envelope
	if err := json.Unmarshal(pollRaw, &env); err != nil || !env.OK {
		message := "login poll failed"
		if env.Error != nil && env.Error.Message != "" {
			message = env.Error.Message
		}
		return map[string]any{"status": "error", "message": message}
	}
	var poll pluginapi.AuthLoginPollResponse
	if err := json.Unmarshal(env.Result, &poll); err != nil {
		return map[string]any{"status": "error", "message": redactErrorMessage(err.Error())}
	}
	if poll.Status == pluginapi.AuthLoginStatusSuccess {
		sa, parseErr := parseStoredAuth(poll.Auth.StorageJSON)
		if parseErr != nil {
			return map[string]any{"status": "error", "message": "解析登录凭据失败: " + redactErrorMessage(parseErr.Error())}
		}
		fileName := filepath.Base(firstNonEmptyString(strings.TrimSpace(poll.Auth.FileName), authFileNameFor(sa)))
		if fileName == "." || fileName == "" {
			fileName = authFileNameFor(sa)
		}
		dir := currentAuthDir()
		if dir == "" {
			return map[string]any{"status": "error", "message": authDirUnavailableMessage}
		}
		target := filepath.Join(dir, fileName)
		if writeErr := writeAuthFileDirect(target, poll.Auth.StorageJSON); writeErr != nil {
			return map[string]any{"status": "error", "message": "写入 auth 文件失败: " + redactErrorMessage(writeErr.Error())}
		}
		return map[string]any{
			"status":  string(poll.Status),
			"message": poll.Message,
			"auth_id": poll.Auth.ID,
			"file":    fileName,
		}
	}
	return map[string]any{"status": string(poll.Status), "message": poll.Message}
}
