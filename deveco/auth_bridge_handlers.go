package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// adoptPendingBridgeSession 把固定书签的无 state 结果认领到最近的待完成会话。
//
// [参数] rec 凭据记录。
// [返回] bool 是否认领成功。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增固定书签结果回传宿主弹窗。
func adoptPendingBridgeSession(rec bridgeAuthRecord) bool {
	if rec.authFile == "" {
		return false
	}
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	var target string
	var latest time.Time
	for state, s := range bridgeSessions {
		if s == nil || s.result.authFile != "" {
			continue
		}
		if time.Since(s.startedAt) > bridgeTTL {
			delete(bridgeSessions, state)
			continue
		}
		if target == "" || s.startedAt.After(latest) {
			target = state
			latest = s.startedAt
		}
	}
	if target == "" {
		return false
	}
	bridgeSessions[target].result = rec
	bridgeSessions[target].lastError = ""
	return true
}

// handleStartLogin 响应宿主 auth.login.start，返回桥接页地址供弹窗打开。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 失败原因。
// 最近修改时间：2026-12-13 14:20:00；改动原因：宿主下发的 BaseURL 是服务端回调地址，
// 改由 public_base_url 与观测 origin 决定用户可访问的桥接页地址。
func handleStartLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginStartRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	state := newBridgeSession()
	absURL := bridgeURL(state)
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       absURL,
		State:     state,
		ExpiresAt: time.Now().Add(bridgeTTL).UTC(),
		Metadata: map[string]any{
			"logo":       pluginLogoURL,
			"bridge_url": absURL,
			"prompt":     "在打开的引导页安装一次授权书签，之后在华为 DevEco 页面点一下书签即可完成登录。",
		},
	})
}

// handlePollLogin 响应宿主 auth.login.poll，返回书签授权结果。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 失败原因。
// 最近修改时间：2026-12-13 10:00:00；改动原因：修复宿主授权轮询报错。
func handlePollLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("解析轮询请求失败: %w", err)
		}
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf("缺少登录会话标识")
	}
	result := bridgePoll(state)
	if !result.ok {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: result.err.Error(),
		})
	}
	if result.auth == nil {
		message := "等待在华为 DevEco 页面点击授权书签"
		if last := bridgeLastError(state); last != "" {
			message = "上次尝试失败：" + last
		}
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: message,
		})
	}
	consumeBridgeSession(state)
	return okEnvelope(pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: "DevEco 授权成功",
		Auth:    *result.auth,
	})
}
