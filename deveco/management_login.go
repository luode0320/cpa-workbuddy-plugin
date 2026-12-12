package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handlePanelLoginStart 从面板发起一次手动回调授权登录。
//
// [参数] 无。
// [返回] map[string]any 授权页地址与轮询键。
// 最近修改时间：2026-12-13 08:25:00；改动原因：改用手动提交 tempToken 完成授权。
func handlePanelLoginStart() map[string]any {
	return manualStartResponse()
}

// handlePanelLoginPoll 轮询手动回调授权结果，成功后落盘。
//
// [参数] req 管理请求（state 取自 query 或 body）。
// [返回] map[string]any 轮询状态。
// 最近修改时间：2026-12-13 08:25:00；改动原因：轮询手动回调会话并落盘。
func handlePanelLoginPoll(req pluginapi.ManagementRequest) map[string]any {
	state := loginStateFromRequest(req)
	if state == "" {
		return map[string]any{"status": "error", "error": "missing state"}
	}
	return manualPollResult(state)
}

// loginStateFromRequest 取出轮询用的 state。
//
// [参数] req 管理请求。
// [返回] string：state，缺失时为空串。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板驱动的授权登录轮询。
func loginStateFromRequest(req pluginapi.ManagementRequest) string {
	if v := strings.TrimSpace(req.Query.Get("state")); v != "" {
		return v
	}
	var body struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(req.Body, &body)
	return strings.TrimSpace(body.State)
}

// saveLoginCredential 把宿主契约里的凭据写成本插件的认证文件。
//
// [参数] auth 宿主要求落盘的凭据。
// [返回] string 落盘文件名；error 失败原因。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板授权登录落盘。
func saveLoginCredential(auth pluginapi.AuthData) (string, error) {
	name := strings.TrimSpace(auth.FileName)
	if err := checkAuthFileName(name); err != nil {
		return "", err
	}
	sa, err := parseStored(auth.StorageJSON)
	if err != nil {
		return "", err
	}
	raw, err := buildAuthFileJSON(sa, existingAuthDisabled(name))
	if err != nil {
		return "", err
	}
	if err := hostAuthSaveJSON(name, raw); err != nil {
		return "", err
	}
	logInfo("deveco credential saved", map[string]any{"name": name, "uid": sa.Account.UID})
	return name, nil
}

// checkAuthFileName 校验待落盘的文件名确实属于本插件。
//
// [参数] name 文件名。
// [返回] error 拒绝原因。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板授权登录落盘。
func checkAuthFileName(name string) error {
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".json") || !strings.HasPrefix(lower, authFilePrefix) {
		return fmt.Errorf("refuse to save: %q is not a DevEco auth file", name)
	}
	if strings.ContainsAny(name, "/\\:") {
		return fmt.Errorf("refuse to save: unsafe file name")
	}
	return nil
}
