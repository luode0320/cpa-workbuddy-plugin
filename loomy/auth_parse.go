package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// authRefreshHold 是刷新回执里把下次刷新时间推远的时长。
//
// Loomy 的 model-session 上游不发 refresh token，插件无法自行续期；宿主一旦
// 触发 auth.refresh，只能原样交回现有凭据并把下次刷新推远，避免宿主把账号
// 标成刷新失败。
const authRefreshHold = 24 * time.Hour

// handleParseAuth 响应宿主 auth.parse：把 loomy-*.json 认领成本插件账号。
//
// 宿主在 host.auth.save（登录落盘）与目录重扫时都会调用本方法；未实现时宿主
// 收到 unknown_method 并以 "invalid auth file" 拒绝保存（生产实证）。
//
// [参数] raw 宿主 auth.parse 请求载荷。
// [返回] []byte 解析响应信封；error 请求解析失败原因。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 auth.parse 认领 Loomy 凭据。
func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode auth.parse request: %w", err)
		}
	}
	if !claimsLoomyAuthFile(req) {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	sa, err := parseStored(req.RawJSON)
	if err != nil {
		// 不是有效的 Loomy 凭据，交回宿主按其它插件或通用路径处理。
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	disabled := authDisabledFromRaw(req.RawJSON)
	fileName := strings.TrimSpace(req.FileName)
	if fileName == "" {
		fileName = authFileName(sa.UserID)
	}
	ad := authDataFromStored(sa, fileName, disabled)
	// 宿主按物理路径派生 ID（authIDForPath，相对 auth 目录的文件名）；这里留空
	// 由宿主回填，保证与文件监听登记同一键，不会重复注册账号。
	ad.ID = ""
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: ad})
}

// claimsLoomyAuthFile 判断一份凭据文件是否归属本插件。
//
// 有顶层 type 时只认 providerName；没有 type 时只认 loomy- 文件名前缀。
// 不能用 req.Provider 判断：宿主在 req.Provider 为空时会把它改写成插件的
// portalIdentifier，等于恒真，会误认领其他插件缺 type 的旧凭据。
//
// [参数] req 宿主 auth.parse 请求。
// [返回] bool 归属本插件时返回 true。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 Loomy 凭据归属判定。
func claimsLoomyAuthFile(req pluginapi.AuthParseRequest) bool {
	var probe struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(req.RawJSON, &probe)
	declared := strings.ToLower(strings.TrimSpace(probe.Type))
	if declared != "" {
		return declared == providerName
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(req.FileName)))
	return strings.HasPrefix(base, authFilePrefix)
}

// handleRefreshAuth 响应宿主 auth.refresh。
//
// 上游不发 refresh token，插件无法续期：原样交回现有凭据，把下次刷新推远，
// 避免宿主把账号标成刷新失败。Metadata 原样回显再补 type，防止 note /
// priority / disabled 等宿主托管字段在刷新后丢失。
//
// [参数] raw 宿主 auth.refresh 请求载荷。
// [返回] []byte 刷新响应信封；error 凭据缺失或解析失败原因。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 auth.refresh 原样回执。
func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode auth.refresh request: %w", err)
		}
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, fmt.Errorf("refresh: %w", err)
	}
	disabled := authDisabledFromMetadata(req.Metadata) || authDisabledFromRaw(req.StorageJSON)
	ad := authDataFromStored(sa, "", disabled)
	meta := make(map[string]any, len(req.Metadata)+1)
	for k, v := range req.Metadata {
		meta[k] = v
	}
	meta["type"] = providerName
	ad.Metadata = meta
	// ID / FileName / Attributes 留空由宿主按原 auth 记录回填，防止刷新后重复注册。
	ad.ID = ""
	ad.FileName = ""
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             ad,
		NextRefreshAfter: time.Now().Add(authRefreshHold).UTC(),
	})
}

// authDataFromStored 把类型化凭据转成宿主 AuthData。
//
// 登录轮询、auth.parse 与 auth.refresh 三条路径共用同一构造，保证落盘正文
// （含 provider / disabled / status 等字段）与展示名形态一致。
//
// [参数] sa 类型化凭据（可为 nil）；fileName 凭据文件名；disabled 是否禁用。
// [返回] pluginapi.AuthData 宿主认证数据。
// 最近修改时间：2026-12-21 04:10:00；改动原因：统一 Loomy AuthData 构造。
func authDataFromStored(sa *StoredAuth, fileName string, disabled bool) pluginapi.AuthData {
	storage := []byte("{}")
	label := "Loomy"
	if sa != nil {
		// buildAuthFileJSON 会在缺省时补 created_at / status，先拷贝再补，
		// 避免改动账号池里共享的凭据对象。
		snapshot := *sa
		if raw, err := buildAuthFileJSON(&snapshot, disabled); err == nil {
			storage = raw
		}
		label = authLabel(sa)
	}
	fileName = strings.TrimSpace(fileName)
	return pluginapi.AuthData{
		Provider:    providerName,
		ID:          fileName,
		FileName:    fileName,
		Label:       label,
		Disabled:    disabled,
		StorageJSON: storage,
		Metadata:    map[string]any{"type": providerName},
	}
}

// authDisabledFromRaw 从凭据正文读取 disabled 标志。
//
// [参数] raw 凭据正文 JSON。
// [返回] bool 是否禁用；缺失或无法解析时返回 false。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增凭据禁用标志读取。
func authDisabledFromRaw(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc struct {
		Disabled any `json:"disabled"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return parseAuthDisabledValue(doc.Disabled)
}

// authDisabledFromMetadata 从宿主下发的 Metadata 读取 disabled 标志。
//
// [参数] meta 宿主 Metadata。
// [返回] bool 是否禁用。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 Metadata 禁用标志读取。
func authDisabledFromMetadata(meta map[string]any) bool {
	if len(meta) == 0 {
		return false
	}
	return parseAuthDisabledValue(meta["disabled"])
}

// parseAuthDisabledValue 解析 bool 或字符串形态的 disabled 值。
//
// [参数] raw 原始值。
// [返回] bool 是否禁用。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增禁用值解析辅助。
func parseAuthDisabledValue(raw any) bool {
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		return err == nil && parsed
	}
	return false
}
