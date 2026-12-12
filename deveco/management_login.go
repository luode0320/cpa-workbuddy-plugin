package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handlePanelLoginStart 从面板发起一次浏览器授权登录。
//
// [参数] 无。
// [返回] map[string]any 授权页地址与轮询键。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板驱动的授权登录入口。
//
// 面板不走宿主「添加账号」弹窗，因此需要自己拿授权地址：
// 复用宿主流同一条 StartLogin 通路，保证两边生成的回调端口与校验串一致。
func handlePanelLoginStart() map[string]any {
	raw, err := handleStartLogin(nil)
	if err != nil {
		return map[string]any{"ok": false, "error": truncate(err.Error(), 240)}
	}
	var resp pluginapi.AuthLoginStartResponse
	if err := unwrapEnvelopeResult(raw, &resp); err != nil {
		return map[string]any{"ok": false, "error": truncate(err.Error(), 240)}
	}
	return map[string]any{
		"ok":         true,
		"url":        resp.URL,
		"state":      resp.State,
		"expires_at": resp.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
}

// handlePanelLoginPoll 轮询授权结果，成功后把凭据落盘。
//
// [参数] req 管理请求（state 取自 query 或 body）。
// [返回] map[string]any 轮询状态。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板驱动的授权登录轮询。
func handlePanelLoginPoll(req pluginapi.ManagementRequest) map[string]any {
	state := loginStateFromRequest(req)
	if state == "" {
		return map[string]any{"status": "error", "error": "missing state"}
	}
	body, err := json.Marshal(pluginapi.AuthLoginPollRequest{Provider: providerName, State: state})
	if err != nil {
		return map[string]any{"status": "error", "error": truncate(err.Error(), 240)}
	}
	raw, err := handlePollLogin(body)
	if err != nil {
		return map[string]any{"status": "error", "error": truncate(err.Error(), 240)}
	}
	var resp pluginapi.AuthLoginPollResponse
	if err := unwrapEnvelopeResult(raw, &resp); err != nil {
		return map[string]any{"status": "error", "error": truncate(err.Error(), 240)}
	}
	if resp.Status != pluginapi.AuthLoginStatusSuccess {
		return map[string]any{"status": string(resp.Status), "message": resp.Message}
	}
	name, err := saveLoginCredential(resp.Auth)
	if err != nil {
		return map[string]any{"status": "error", "error": truncate(err.Error(), 240)}
	}
	return map[string]any{"status": "success", "message": "已授权并保存账号", "saved": name}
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
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板驱动的授权登录落盘。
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
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板驱动的授权登录落盘。
//
// 文件名来自宿主契约，仍必须自证归属：写错前缀会污染其它 provider 的凭据命名空间。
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

// unwrapEnvelopeResult 解开插件信封并反序列化结果体。
//
// [参数] raw 信封字节；out 结果体目标。
// [返回] error 失败原因。
// 最近修改时间：2026-12-13 06:50:00；改动原因：新增面板管理接口的信封复用。
func unwrapEnvelopeResult(raw []byte, out any) error {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decode envelope: %w", err)
	}
	if !env.OK {
		if env.Error != nil {
			return fmt.Errorf("%s", env.Error.Message)
		}
		return errHostReturnedNotOK
	}
	return json.Unmarshal(env.Result, out)
}
