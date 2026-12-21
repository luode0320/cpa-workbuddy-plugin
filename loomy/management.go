package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// managementRegistration 声明本插件的管理接口与资源页路由。
//
// [参数] 无。
// [返回] pluginapi.ManagementRegistrationResponse 登记信息。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 管理路由登记。
func managementRegistration() pluginapi.ManagementRegistrationResponse {
	base := "/plugins/" + providerName
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "Loomy 账号列表：身份、状态与凭据存活信息。"},
			{Method: http.MethodGet, Path: base + "/points", Description: "积分概览：总积分与每账号积分。"},
			{Method: http.MethodGet, Path: base + "/usage", Description: "用量看板：7 天消耗与业务日汇总。"},
			{Method: http.MethodGet, Path: base + "/activities", Description: "活动概览：签到、任务与邀请码状态。"},
			{Method: http.MethodPost, Path: base + "/checkin", Description: "每日签到（body: {auth_id}）。"},
			{Method: http.MethodPost, Path: base + "/tasks/claim", Description: "领取新手任务（body: {auth_id}）。"},
			{Method: http.MethodPost, Path: base + "/invite/bind", Description: "绑定邀请码（body: {auth_id, code}）。"},
			{Method: http.MethodGet, Path: base + "/export", Description: "导出全部账号为 JSON 备份。"},
			{Method: http.MethodGet, Path: base + "/export/zip", Description: "导出全部账号为 ZIP。"},
			{Method: http.MethodPost, Path: base + "/import", Description: "从导出的 JSON 导入账号。"},
			{Method: http.MethodPost, Path: base + "/guard/settings", Description: "读写护栏开关（daily_only / prefer_daily / daily_floor）。"},
			{Method: http.MethodPost, Path: base + "/risk/release", Description: "解除风控熔断。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "按账号拉取可用模型清单（?auth_id= 指定账号）。"},
			{Method: http.MethodPost, Path: base + "/selftest", Description: "一键自测：对指定或全部账号发流式探活。"},
			{Method: http.MethodPost, Path: base + "/ping", Description: "探活单个会话，首个输出帧即返回。"},
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: resourcePath, Menu: menuLabel, Description: "Loomy 面板：账号、积分、签到与导入导出。"},
			// 登录桥接页与提交入口必须登记：宿主只放行 Resources 里声明过的
			// resource 路径，未登记的 /login 会在宿主层直接 404（生产实证）。
			{Path: "/login", Description: "Loomy 登录桥接：书签一键授权或粘贴 workspace cookie 完成登录（免管理密钥）。"},
			{Path: loginBridgeSubmitPath, Description: "Loomy 登录桥接提交入口（免管理密钥，state 短时凭证）。"},
			{Path: loginCallbackPath, Description: "Loomy 书签回调入口：接收 model-session 并落盘（免管理密钥，state 短时凭证）。"},
		},
	}
}

// handleManagement 分派管理接口请求。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 管理接口分派。
func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")

	resPrefix := "/v0/resource/plugins/" + providerName
	if req.Method == http.MethodGet && strings.HasPrefix(path, resPrefix) {
		sub := strings.TrimPrefix(path, resPrefix)
		// 登录桥接页与提交入口：宿主把 resource 请求改写成 GET，与面板同挂在该前缀下。
		switch sub {
		case "/login":
			return okEnvelope(handleLoginBridgePage(req))
		case loginBridgeSubmitPath:
			return okEnvelope(handleLoginBridgeSubmit(req))
		case loginCallbackPath:
			return okEnvelope(handleLoginCallback(req))
		}
		return okEnvelope(mgmtHTMLResponse(servePanel(sub)))
	}

	base := "/v0/management/plugins/" + providerName
	force := req.Query.Get("refresh") == "1"
	switch {
	case req.Method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, accountsResponse()))
	case req.Method == http.MethodGet && path == base+"/points":
		return okEnvelope(handleCreditsOverview(force))
	case req.Method == http.MethodGet && path == base+"/usage":
		return okEnvelope(handleUsageOverview(force))
	case req.Method == http.MethodGet && path == base+"/activities":
		return okEnvelope(handleActivitiesOverview(force))
	case req.Method == http.MethodPost && path == base+"/checkin":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleCheckinRequest(req.Body)))
	case req.Method == http.MethodPost && path == base+"/tasks/claim":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleClaimTasksRequest(req.Body)))
	case req.Method == http.MethodPost && path == base+"/invite/bind":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleBindInviteRequest(req.Body)))
	case req.Method == http.MethodGet && path == base+"/export":
		return okEnvelope(handleExportAuth(req))
	case req.Method == http.MethodGet && path == base+"/export/zip":
		return okEnvelope(handleExportAuthZip(req))
	case req.Method == http.MethodPost && path == base+"/import":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleImportAuth(req)))
	case req.Method == http.MethodPost && path == base+"/guard/settings":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleGuardSettingsRequest(req.Body)))
	case req.Method == http.MethodPost && path == base+"/risk/release":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleRiskReleaseRequest(req.Body)))
	case req.Method == http.MethodGet && path == base+"/models":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleModelsForPanel(req.Query.Get("auth_id"))))
	case req.Method == http.MethodPost && path == base+"/selftest":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleSelfTest(req.Body)))
	case req.Method == http.MethodPost && path == base+"/ping":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePingRequest(req.Body)))
	default:
		return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "unknown management path: " + path}))
	}
}

// accountsResponse 汇总账号列表与状态。
//
// [参数] 无。
// [返回] map[string]any 账号列表对象。
// 最近修改时间：2026-12-21 06:10:00；改动原因：账号列表读取前按需刷新账号池。
func accountsResponse() map[string]any {
	ensurePool()
	records := pool.snapshot()
	items := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		row := map[string]any{
			"auth_id":  rec.Name,
			"account":  accountLabel(rec.Auth),
			"disabled": rec.Disabled,
		}
		if rec.Auth != nil {
			row["status"] = rec.Auth.Status
			row["expires_at"] = rec.Auth.ExpiresAt
			if days, ok := sessionDaysLeft(rec.Auth); ok {
				row["days_left"] = days
			}
		}
		items = append(items, row)
	}
	return map[string]any{"items": items, "count": len(items), "at": nowRFC3339()}
}
