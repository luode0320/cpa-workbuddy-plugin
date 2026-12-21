// oauth.go 提供宿主 auth 登录与刷新方法的处理器入口。
package main

import (
	"context"
	"encoding/json"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleStartLogin 是宿主 auth.login.start 的处理器，委托 handleLoginStart 返回授权页与 state。
// [参数] raw：宿主 AuthLoginStartRequest JSON。
// [返回] []byte：AuthLoginStartResponse 响应信封；error：处理失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对照 EXT-02 的 oauth.go 签名提供 start 登录入口。
func handleStartLogin(raw []byte) ([]byte, error) {
	return handleLoginStart(raw)
}

// handlePollLogin 是宿主 auth.login.poll 的处理器，委托 handleLoginPoll 按 pending state 推进登录。
// [参数] raw：宿主 AuthLoginPollRequest JSON。
// [返回] []byte：AuthLoginPollResponse 响应信封；error：state 无效或处理失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对照 EXT-02 的 oauth.go 签名提供 poll 登录入口。
func handlePollLogin(raw []byte) ([]byte, error) {
	return handleLoginPoll(raw)
}

// handleRefreshAuth 处理宿主 auth.refresh：刷新非 IAM 令牌并回传合并后的完整文档。
// [参数] raw：宿主 AuthRefreshRequest JSON。
// [返回] []byte：AuthRefreshResponse 响应信封；error：需重登、刷新失败或文档解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对照 EXT-02 的 handleRefreshAuth 形态实现宿主刷新处理。
func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	setAuthDir(req.Host.AuthDir)
	sa, err := parseStoredAuth(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	next, err := refreshAuthToken(ctx, sa)
	if err != nil {
		return nil, err
	}
	storage, err := mergeAuthDoc(req.StorageJSON, next)
	if err != nil {
		return nil, err
	}
	authData := toAuthData(next, storage)
	authData.Disabled = parseDisabledFromAuthDoc(req.StorageJSON)
	// 刷新回传沿用盘上原有文件名与标识，由宿主按原路径回填，避免改名产生重复条目。
	authData.FileName = ""
	authData.ID = ""
	return okEnvelope(pluginapi.AuthRefreshResponse{Auth: authData})
}
