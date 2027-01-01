package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

var (
	managementBasePathMu sync.RWMutex
	managementBasePath   = "/v0/management"
)

// setManagementBasePath 记录宿主下发的管理路由前缀。
// [参数] base: 宿主管理 API 基础路径。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，管理前缀热更新入口。
func setManagementBasePath(base string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return
	}
	managementBasePathMu.Lock()
	managementBasePath = base
	managementBasePathMu.Unlock()
}

// getManagementBasePath 读取当前管理路由前缀。
// [参数] 无。
// [返回] 管理基础路径。
// 最近修改时间：2026-10-17；改动原因：新增，前缀读取入口。
func getManagementBasePath() string {
	managementBasePathMu.RLock()
	defer managementBasePathMu.RUnlock()
	return managementBasePath
}

type managementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

type resourceRoute struct {
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

// managementRegistration 声明插件对宿主暴露的管理路由与资源页。
// [参数] 无。
// [返回] 路由与资源注册结构。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增面板总览与强制刷新模型目录路由。
func managementRegistration() managementRegistrationResponse {
	base := "/plugins/" + providerName
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodGet, Path: base + "/overview", Description: "读取插件版本、模型数量与账号登录概览。"},
			{Method: http.MethodGet, Path: base + "/accounts", Description: "列出豆包账号。"},
			{Method: http.MethodGet, Path: base + "/status", Description: "列出豆包账号状态。"},
			{Method: http.MethodPost, Path: base + "/login/start", Description: "启动插件内置扫码登录并返回二维码图片（body: {label?}）。"},
			{Method: http.MethodGet, Path: base + "/login/poll", Description: "轮询扫码登录状态（query: state）。"},
			{Method: http.MethodPost, Path: base + "/login/send-code", Description: "发送二次验证短信验证码（body: {state}）。"},
			{Method: http.MethodPost, Path: base + "/login/verify-code", Description: "提交二次验证短信验证码（body: {state, code}）。"},
			{Method: http.MethodPost, Path: base + "/logout", Description: "删除一个豆包账号（body: {auth_id}）。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除一个豆包账号。"},
			{Method: http.MethodPost, Path: base + "/enable", Description: "启用一个豆包账号。"},
			{Method: http.MethodPost, Path: base + "/disable", Description: "禁用一个豆包账号。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "列出账号可测试的模型（query: auth_index）。"},
			{Method: http.MethodPost, Path: base + "/models/refresh", Description: "强制刷新账号的豆包模型目录。"},
			{Method: http.MethodPost, Path: base + "/test-active", Description: "对单个账号发起一次真实推理测试（body: {auth_index, model?}）。"},
		},
		Resources: []resourceRoute{
			{Path: "/panel", Menu: "Doubao", Description: "豆包 Provider 管理面板：扫码登录、账号管理与状态诊断。"},
			{Path: "/login", Description: "扫码登录页：展示二维码、轮询登录结果与处理二次验证。"},
			{Path: "/login/status", Description: "扫码登录状态查询（免管理密钥，供登录页轮询）。"},
			{Path: "/login/send-code", Description: "二次验证短信验证码发送（供登录页调用）。"},
			{Path: "/login/verify-code", Description: "二次验证短信验证码提交（供登录页调用）。"},
		},
	}
}

// normalizeMgmtSubPath 归一化管理子路径，兼容宿主三种前缀形态。
// [参数] rawPath: 宿主传入的原始路径。
// [返回] 归一化子路径与从路径解析出的查询参数。
// 最近修改时间：2026-10-17；改动原因：新增，兼容 resource 前缀与 management 前缀两种形态。
func normalizeMgmtSubPath(rawPath string) (string, url.Values) {
	u, err := url.Parse(rawPath)
	path := rawPath
	var query url.Values
	if err == nil {
		path = u.Path
		query = u.Query()
	}
	path = strings.TrimRight(path, "/")

	// 兼容 /v0/resource/plugins/doubao-provider/...
	resPrefix := "/v0/resource/plugins/" + providerName
	if strings.HasPrefix(path, resPrefix) {
		sub := strings.TrimPrefix(path, resPrefix)
		if sub == "" {
			return "/panel", query
		}
		return sub, query
	}

	// 兼容 /v0/management/plugins/doubao-provider/... 与 /plugins/doubao-provider/...
	fullPrefix := getManagementBasePath() + "/plugins/" + providerName
	shortPrefix := "/plugins/" + providerName
	switch {
	case strings.HasPrefix(path, fullPrefix):
		path = strings.TrimPrefix(path, fullPrefix)
	case strings.HasPrefix(path, shortPrefix):
		path = strings.TrimPrefix(path, shortPrefix)
	}
	if path == "" {
		path = "/"
	}
	return path, query
}

// handleManagement 分发插件管理路由。
// [参数] raw: 宿主 management.handle 载荷。
// [返回] 管理响应信封与错误。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增总览与模型刷新分发，保留命令行管理路由。
func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}

	subPath, urlQuery := normalizeMgmtSubPath(req.Path)
	method := strings.ToUpper(req.Method)

	// 插件跑在容器里看不到用户实际访问的域名，只能从请求头把公网来源记下来，
	// 供扫码登录页拼绝对地址。
	rememberPublicOrigin(req.Headers)

	if method == http.MethodGet && (subPath == "/" || subPath == "/panel") {
		return handlePanelPage(), nil
	}

	if method == http.MethodGet && subPath == "/login" {
		state := ""
		if vals := req.Query["state"]; len(vals) > 0 {
			state = strings.TrimSpace(vals[0])
		}
		if state == "" && urlQuery != nil {
			state = strings.TrimSpace(urlQuery.Get("state"))
		}
		return okEnvelope(handleLoginBridge(state, req.Path))
	}

	if method == http.MethodGet && subPath == "/login/status" {
		return okEnvelope(handleScanLoginStatus(req, urlQuery))
	}

	switch {
	case method == http.MethodPost && subPath == "/login/start":
		return handleScanLoginStartRoute(req)
	case method == http.MethodGet && subPath == "/login/poll":
		return handleScanLoginPollRoute(req, urlQuery)
	case method == http.MethodPost && subPath == "/login/send-code":
		return handleScanLoginSendCodeRoute(req)
	case method == http.MethodPost && subPath == "/login/verify-code":
		return handleScanLoginVerifyCodeRoute(req)
	case method == http.MethodPost && subPath == "/logout":
		return okEnvelope(handleLogoutAccount(req))
	case method == http.MethodGet && subPath == "/overview":
		return makeJSONResponse(handlePanelOverview())
	case method == http.MethodPost && subPath == "/models/refresh":
		return makeJSONResponse(handleRefreshModels())
	case method == http.MethodGet && (subPath == "/accounts" || subPath == "/status"):
		return handleListAccounts()

	case method == http.MethodPost && subPath == "/delete":
		return handleDeleteAccount(req.Body)

	case method == http.MethodPost && subPath == "/enable":
		return handleSetAccountStatus(req.Body, false)

	case method == http.MethodPost && subPath == "/disable":
		return handleSetAccountStatus(req.Body, true)

	case method == http.MethodGet && subPath == "/models":
		return makeJSONResponse(handleModelsQuery(req))

	case method == http.MethodPost && subPath == "/test-active":
		return makeJSONResponse(handleTestActive(req))

	default:
		return makeHTTPResponse(http.StatusNotFound, []byte(`{"error":"not_found"}`))
	}
}

const panelModelRefreshTimeout = 30 * time.Second

// handlePanelOverview 汇总插件版本、模型数量与账号登录概览。
// [参数] 无。
// [返回] 面板总览对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为直连运行态，移除命令行安装状态探测。
func handlePanelOverview() map[string]any {
	cfg := currentConfig()
	payload := map[string]any{
		"mode":           "direct",
		"version":        version,
		"models_count":   len(testableModelIDs()),
		"default_effort": cfg.DefaultEffort,
		"accounts":       map[string]int{"total": 0, "ok": 0, "disabled": 0, "expired": 0},
	}
	if accounts, errList := listAllAuthFiles(); errList == nil {
		counts := map[string]int{"total": 0, "ok": 0, "disabled": 0, "expired": 0}
		for _, acc := range accounts {
			if acc == nil {
				continue
			}
			counts["total"]++
			switch {
			case acc.Disabled:
				counts["disabled"]++
			case acc.AuthInvalid:
				counts["expired"]++
			default:
				counts["ok"]++
			}
		}
		payload["accounts"] = counts
	}
	return payload
}

// handleRefreshModels 强制刷新全部账号的直连模型目录并返回成功数量与错误清单。
// [参数] 无。
// [返回] 含 ok、refreshed、models、errors 的结果对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为逐账号强制刷新直连模型目录。
func handleRefreshModels() map[string]any {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return map[string]any{"ok": false, "error": errList.Error()}
	}
	targets := make([]*StoredAuth, 0, len(accounts))
	for _, acc := range accounts {
		if acc == nil || !storedAuthUsable(acc) {
			continue
		}
		targets = append(targets, acc)
	}
	if len(targets) == 0 {
		return map[string]any{"ok": false, "error": "暂无可刷新模型目录的账号"}
	}
	refreshed := 0
	errors := make([]string, 0)
	for _, acc := range targets {
		ctx, cancel := context.WithTimeout(context.Background(), panelModelRefreshTimeout)
		_, errRefresh := forceRefreshDirectModelCatalog(ctx, acc)
		cancel()
		if errRefresh != nil {
			errors = append(errors, acc.AuthID+": "+errRefresh.Error())
			continue
		}
		refreshed++
	}
	result := map[string]any{
		"ok":        refreshed > 0,
		"refreshed": refreshed,
		"models":    len(testableModelIDs()),
		"errors":    errors,
	}
	if refreshed == 0 {
		result["error"] = strings.Join(errors, "；")
	}
	return result
}

// makeHTTPResponse 包装管理 API 的 JSON 响应信封。
// [参数] status: HTTP 状态码；body: 响应体字节。
// [返回] 管理响应信封与错误。
// 最近修改时间：2026-10-17；改动原因：新增，统一管理响应构造。
func makeHTTPResponse(status int, body []byte) ([]byte, error) {
	resp := pluginapi.ManagementResponse{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type": []string{"application/json; charset=utf-8"},
		},
		Body: body,
	}
	return okEnvelope(resp)
}

// makeJSONResponse 把 map 结果编码成 200 管理响应。
// [参数] payload: 结果对象。
// [返回] 管理响应信封与错误。
// 最近修改时间：2026-10-17；改动原因：新增，map 结果统一编码。
func makeJSONResponse(payload map[string]any) ([]byte, error) {
	body, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return makeHTTPResponse(http.StatusInternalServerError, []byte(`{"error":"结果编码失败"}`))
	}
	return makeHTTPResponse(http.StatusOK, body)
}

// accountSummary 是面板账号列表项。
type accountSummary struct {
	AuthID       string `json:"auth_id"`
	AuthIndex    string `json:"auth_index"`
	Label        string `json:"label"`
	UserID       int64  `json:"user_id,omitempty"`
	Disabled     bool   `json:"disabled"`
	AuthState    string `json:"auth_state"`
	AuthorizedAt string `json:"authorized_at"`
	ExpiresAt    string `json:"expires_at"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// handleListAccounts 返回全部豆包直连账号摘要。
// [参数] 无。
// [返回] 管理响应。
// 最近修改时间：2027-01-03 13:00:00；改动原因：补充授权时间与授权过期时间字段。
func handleListAccounts() ([]byte, error) {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return makeHTTPResponse(http.StatusInternalServerError, []byte(fmt.Sprintf(`{"error":%q}`, errList.Error())))
	}

	list := make([]accountSummary, 0, len(accounts))
	for _, acc := range accounts {
		state := "ok"
		if acc.Disabled {
			state = "disabled"
		} else if acc.AuthInvalid {
			state = "expired"
		}
		list = append(list, accountSummary{
			AuthID:       acc.AuthID,
			AuthIndex:    acc.AuthID,
			Label:        acc.Label,
			UserID:       acc.UserID,
			Disabled:     acc.Disabled,
			AuthState:    state,
			AuthorizedAt: accountAuthorizedAt(acc),
			ExpiresAt:    accountExpiresAt(acc),
			CreatedAt:    acc.CreatedAt,
			UpdatedAt:    acc.UpdatedAt,
		})
	}
	body, _ := json.Marshal(map[string]any{
		"accounts": list,
		"count":    len(list),
	})
	return makeHTTPResponse(http.StatusOK, body)
}

// handleDeleteAccount 删除指定账号。
// [参数] body: 含 auth_id 的请求体。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，账号删除入口。
func handleDeleteAccount(body []byte) ([]byte, error) {
	authID := extractAuthID(body)
	if authID == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"`+errMsgAuthIDRequired+`"}`))
	}
	if errDelete := deleteAuthFileDirect(authID); errDelete != nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(fmt.Sprintf(`{"error":%q}`, errDelete.Error())))
	}
	return makeHTTPResponse(http.StatusOK, []byte(`{"ok":true}`))
}

// handleSetAccountStatus 启用或禁用单个账号。
// [参数] body: 含 auth_id 的请求体；disabled: 目标状态。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，账号启停入口。
func handleSetAccountStatus(body []byte, disabled bool) ([]byte, error) {
	authID := extractAuthID(body)
	if authID == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"`+errMsgAuthIDRequired+`"}`))
	}
	if errSet := setAccountDisabled(authID, disabled); errSet != nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(fmt.Sprintf(`{"error":%q}`, errSet.Error())))
	}
	return makeHTTPResponse(http.StatusOK, []byte(`{"ok":true}`))
}

// extractAuthID 从请求体中提取 auth_id / auth_index / authID / id。
// [参数] body: 请求体字节。
// [返回] 账号标识；均缺失时返回空串。
// 最近修改时间：2026-10-17；改动原因：新增，账号标识提取。
func extractAuthID(body []byte) string {
	for _, key := range []string{"auth_id", "auth_index", "authID", "id"} {
		if v := strings.TrimSpace(gjson.GetBytes(body, key).String()); v != "" {
			return v
		}
	}
	return ""
}

// setAccountDisabled 修改指定账号的禁用状态并落盘。
// [参数] authID: 账号标识；disabled: 目标状态。
// [返回] 错误。
// 最近修改时间：2026-10-17；改动原因：新增，账号启停状态直写物理文件。
func setAccountDisabled(authID string, disabled bool) error {
	authID = strings.TrimSpace(authID)
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return errList
	}
	for _, acc := range accounts {
		if acc.AuthID != authID && acc.AuthID != strings.TrimSuffix(authID, ".json") {
			continue
		}
		acc.Disabled = disabled
		acc.UpdatedAt = time.Now().Format(time.RFC3339)
		path := acc.PhysicalPath
		if path == "" {
			path = getAccountsDir() + "/" + authID + ".json"
		}
		return writeAuthFileDirect(path, acc)
	}
	return fmt.Errorf("账号不存在：%s", authID)
}
