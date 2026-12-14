package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleRenewNow 手动触发一次全量令牌换票（「保号刷新」）。
//
// 语义与定时轮不同：忽略 keepaliveDue 判定，全部账号都真换票，
// 也不受任何开关限制。
//
// 为什么需要这条入口：定时轮按「距上次换票满 7 小时」判定，
// 点下去时多数账号「还没到期」会被整批跳过，按钮等于无效。
// 手动操作的语义就是「我现在就要换一批新令牌」，必须强制执行。
//
// [参数] req 管理请求。
// [返回] pluginapi.ManagementResponse：回包。
// 最近修改时间：2026-12-14 06:05:00；改动原因：新增，手动全量换票入口。
func handleRenewNow(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	body, err := parseRenewRequestBody(req.Body)
	if err != nil {
		return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	if index := strings.TrimSpace(body.AuthIndex); index != "" {
		return mgmtJSONResponse(http.StatusOK, renewOneByAuthIndex(index))
	}
	refreshed := renewAllCredentials(time.Now(), true)
	return mgmtJSONResponse(http.StatusOK, map[string]any{
		"refreshed": refreshed,
		"forced":    true,
		"when":      time.Now().UTC().Format(time.RFC3339),
	})
}

// renewOneByAuthIndex 对单个凭据强制换票。
//
// [参数] authIndex 凭据索引。
// [返回] map[string]any：换票结果。
// 最近修改时间：2026-12-14 06:05:00；改动原因：新增，单账号手动换票。
func renewOneByAuthIndex(authIndex string) map[string]any {
	sa, err := credentialsForAuth(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"error": "read credential failed", "auth_index": authIndex}
	}
	if ok := renewOneCredential(authIndex, sa); ok {
		return map[string]any{"refreshed": 1, "auth_index": authIndex, "forced": true}
	}
	return map[string]any{"refreshed": 0, "auth_index": authIndex, "forced": true,
		"error": "renew failed, see plugin log"}
}

// handleRenewStatus 返回续期状态，供面板与运维核对口径。
//
// 字段语义与 traework/workbuddy 同款：
//  - active_interval_hours 是生效的承诺间隔（恒为 8，不可突破）；
//  - check_interval_hours 是判定粒度（1 小时）；
//  - refresh_threshold_hours 是触发阈值（= 承诺间隔 − 判定粒度 = 7）。
//
// [参数] 无。
// [返回] pluginapi.ManagementResponse：回包。
// 最近修改时间：2026-12-14 06:05:00；改动原因：新增，续期状态自检端点。
func handleRenewStatus() pluginapi.ManagementResponse {
	return mgmtJSONResponse(http.StatusOK, map[string]any{
		"active_interval_hours":   int(keepaliveActiveInterval.Hours()),
		"check_interval_hours":    int(keepaliveCheckInterval.Hours()),
		"refresh_threshold_hours": int(keepaliveRefreshThreshold().Hours()),
		"lead_window_hours":       int(keepaliveLeadWindow.Hours()), // 距上次换票满 24h 的兜底窗口
		"last_slot":               renewSlotText(renewLoopLastSlotSnapshot()),
	})
}

// renewSlotText 把判定槽位渲染成可读时刻。
//
// 槽位结构体的字段未导出，直接序列化只会得到空对象，
// 运维侧看不到「上一次判定在哪个小时」，排查就无从下手。
//
// [参数] slot 判定槽位。
// [返回] string：RFC3339 时刻；槽位为零值时返回空串。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增，槽位可读化。
func renewSlotText(slot renewLoopSlot) string {
	if slot.day <= 0 && slot.hour <= 0 {
		return ""
	}
	return fmt.Sprintf("day=%d hour=%d", slot.day, slot.hour)
}

// renewRequestBody 是手动续期请求的可选参数。
//
// 目前只有 auth_index 可选：不带就是全量，带上就是只换那一个账号。
type renewRequestBody struct {
	// AuthIndex 是要续期的凭据索引，留空表示全部账号。
	AuthIndex string `json:"auth_index"`
}

// parseRenewRequestBody 解析手动续期请求体。
//
// [参数] raw 请求体字节。
// [返回] renewRequestBody：解析结果；error 解析失败原因。
// 最近修改时间：2026-12-14 06:05:00；改动原因：新增，请求体解析。
func parseRenewRequestBody(raw []byte) (renewRequestBody, error) {
	var body renewRequestBody
	if len(raw) == 0 {
		return body, nil
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return body, err
	}
	return body, nil
}

