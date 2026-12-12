package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// submitManualLogin 用用户提交的 tempToken 换取凭据并记录到会话。
//
// [参数] state 会话标识；raw 用户粘贴的回调内容。
// [返回] error 失败原因。
// 最近修改时间：2026-12-13 08:20:00；改动原因：新增手动回调换票。
func submitManualLogin(state, raw string) error {
	s, err := loadManualSession(state)
	if err != nil {
		return err
	}
	values, err := parseManualCallback(raw)
	if err != nil {
		return err
	}
	tempToken := tempTokenFromValues(values)
	if err := checkManualCallback(s.secret, values); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sa, err := newClient(currentConfig()).exchangeCredentials(ctx, tempToken)
	s.mu.Lock()
	if !s.done {
		s.auth = sa
		s.err = err
		s.done = true
	}
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("凭据换取失败: %w", err)
	}
	return nil
}

// manualLoginResult 承载一次手动登录换票的结果。
type manualLoginResult struct {
	auth *storedAuth
	err  error
}

// manualSessionResult 读取会话结果。
//
// [参数] state 会话标识。
// [返回] *manualLoginResult 结果（nil 表示仍在等待）；bool 会话是否存在。
// 最近修改时间：2026-12-13 08:50:00；改动原因：收敛为两返回值，符合代码基线。
func manualSessionResult(state string) (*manualLoginResult, bool) {
	s, err := loadManualSession(state)
	if err != nil {
		return &manualLoginResult{err: err}, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		return nil, false
	}
	return &manualLoginResult{auth: s.auth, err: s.err}, true
}

// handleManualSubmit 处理面板提交的 tempToken。
//
// [参数] req 管理请求（body: {state, callback}）。
// [返回] map[string]any 提交结果。
// 最近修改时间：2026-12-13 08:20:00；改动原因：新增手动回调提交接口。
func handleManualSubmit(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		State    string `json:"state"`
		Callback string `json:"callback"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return map[string]any{"ok": false, "error": "请求格式错误"}
	}
	if err := submitManualLogin(body.State, body.Callback); err != nil {
		return map[string]any{"ok": false, "error": truncate(err.Error(), 240)}
	}
	return map[string]any{"ok": true}
}

// manualStartResponse 把发起结果包装成面板响应。
//
// [参数] 无。
// [返回] map[string]any 授权地址与会话标识。
// 最近修改时间：2026-12-13 08:20:00；改动原因：新增手动回调发起响应。
func manualStartResponse() map[string]any {
	loginURL, state, err := startManualLogin()
	if err != nil {
		return map[string]any{"ok": false, "error": truncate(err.Error(), 240)}
	}
	return map[string]any{
		"ok": true, "url": loginURL, "state": state,
		"expires_at": time.Now().Add(manualLoginTTL).UTC().Format("2006-01-02T15:04:05Z"),
	}
}

// manualPollResult 轮询会话并把成功凭据落盘。
//
// [参数] state 会话标识。
// [返回] map[string]any 轮询状态。
// 最近修改时间：2026-12-13 08:20:00；改动原因：新增手动回调轮询落盘。
func manualPollResult(state string) map[string]any {
	result, done := manualSessionResult(state)
	if !done {
		return map[string]any{"status": "pending", "message": "等待提交 tempToken"}
	}
	if result.err != nil {
		return map[string]any{"status": "error", "error": truncate(strings.TrimSpace(result.err.Error()), 240)}
	}
	ad := toAuthData(result.auth)
	name, err := saveLoginCredential(ad)
	if err != nil {
		return map[string]any{"status": "error", "error": truncate(err.Error(), 240)}
	}
	return map[string]any{"status": "success", "saved": name}
}
