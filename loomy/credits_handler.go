package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleImportAuth 处理导入账号的管理请求。
//
// [参数] req 管理请求。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 导入管理处理器。
func handleImportAuth(req pluginapi.ManagementRequest) map[string]any {
	return handleImportRequest(req.Body)
}

// handleExportAuth 返回 JSON 导出响应。
//
// [参数] req 管理请求。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy JSON 导出处理器。
func handleExportAuth(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	_ = req
	raw, err := exportJSON()
	if err != nil {
		return mgmtJSONResponse(http.StatusBadGateway, map[string]any{"error": err.Error()})
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Content-Disposition", `attachment; filename="loomy-accounts.json"`)
	header.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: raw}
}

// handleExportAuthZip 返回 ZIP 导出响应。
//
// [参数] req 管理请求。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy ZIP 导出处理器。
func handleExportAuthZip(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	_ = req
	raw, err := exportZip()
	if err != nil {
		return mgmtJSONResponse(http.StatusBadGateway, map[string]any{"error": err.Error()})
	}
	header := http.Header{}
	header.Set("Content-Type", "application/zip")
	header.Set("Content-Disposition", `attachment; filename="loomy-accounts.zip"`)
	header.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: raw}
}

// handleCreditsOverview 返回积分概览的管理响应。
//
// [参数] force 是否强制回源。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 积分概览处理器。
func handleCreditsOverview(force bool) pluginapi.ManagementResponse {
	return mgmtJSONResponse(http.StatusOK, overview(force))
}

// handleUsageOverview 返回用量看板的管理响应。
//
// [参数] force 是否强制回源。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 用量看板处理器。
func handleUsageOverview(force bool) pluginapi.ManagementResponse {
	return mgmtJSONResponse(http.StatusOK, usageOverview(force))
}

// handleActivitiesOverview 返回活动概览的管理响应。
//
// [参数] force 是否强制回源。
// [返回] pluginapi.ManagementResponse 回包。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 活动概览处理器。
func handleActivitiesOverview(force bool) pluginapi.ManagementResponse {
	return mgmtJSONResponse(http.StatusOK, activityOverview(force))
}

// handleCheckinRequest 处理签到管理请求。
//
// [参数] body 请求正文。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 签到处理器。
func handleCheckinRequest(body []byte) map[string]any {
	var payload struct {
		AuthID string `json:"auth_id"`
	}
	_ = json.Unmarshal(body, &payload)
	items := checkinAll(strings.TrimSpace(payload.AuthID), false)
	ok, already, failed := 0, 0, 0
	for _, it := range items {
		switch {
		case it.Skipped:
		case !it.OK:
			failed++
		case it.Already:
			already++
		default:
			ok++
		}
	}
	return map[string]any{"items": items, "ok": ok, "already": already, "failed": failed}
}

// handleClaimTasksRequest 处理新手任务领取请求。
//
// [参数] body 请求正文。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 任务领取处理器。
func handleClaimTasksRequest(body []byte) map[string]any {
	var payload struct {
		AuthID string `json:"auth_id"`
	}
	_ = json.Unmarshal(body, &payload)
	res := claimTasks(strings.TrimSpace(payload.AuthID))
	return map[string]any{"items": res.Items, "points": res.Points}
}

// handleBindInviteRequest 处理邀请码绑定请求。
//
// [参数] body 请求正文。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 邀请码绑定处理器。
func handleBindInviteRequest(body []byte) map[string]any {
	var payload struct {
		AuthID string `json:"auth_id"`
		Code   string `json:"code"`
	}
	_ = json.Unmarshal(body, &payload)
	ok, err := bindInviteCode(strings.TrimSpace(payload.AuthID), strings.TrimSpace(payload.Code))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "activated": ok}
}

// handleGuardSettingsRequest 处理护栏开关读写。
//
// [参数] body 请求正文，空表示读取。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 06:10:00；改动原因：回包补风控熔断状态字段供面板横幅展示。
func handleGuardSettingsRequest(body []byte) map[string]any {
	if len(body) > 0 {
		var payload struct {
			DailyOnly   *bool    `json:"daily_only"`
			PreferDaily *bool    `json:"prefer_daily"`
			DailyFloor  *float64 `json:"daily_floor"`
		}
		if err := json.Unmarshal(body, &payload); err == nil {
			next := currentGuardSettings()
			if payload.DailyOnly != nil {
				next.DailyOnly = *payload.DailyOnly
			}
			if payload.PreferDaily != nil {
				next.PreferDaily = *payload.PreferDaily
			}
			if payload.DailyFloor != nil {
				next.DailyFloor = *payload.DailyFloor
			}
			setGuardSettings(next)
		}
	}
	s := currentGuardSettings()
	reason, left := riskStatus()
	return map[string]any{
		"daily_only":    s.DailyOnly,
		"prefer_daily":  s.PreferDaily,
		"daily_floor":   s.DailyFloor,
		"paused":        left > 0,
		"pause_reason":  reason,
		"paused_left":   left,
	}
}

// handleRiskReleaseRequest 处理风控熔断解除请求。
//
// [参数] body 请求正文。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 风控解除处理器。
func handleRiskReleaseRequest(body []byte) map[string]any {
	_ = body
	releaseRiskPause()
	reason, left := riskStatus()
	return map[string]any{"ok": true, "reason": reason, "remaining_seconds": left}
}
