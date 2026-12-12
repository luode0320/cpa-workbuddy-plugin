package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// dashboardModels 返回某账号可用的模型列表。
//
// [参数] authIndex 凭据索引。
// [返回] map[string]any：模型列表。
// 最近修改时间：2026-12-13 06:05:00；改动原因：新增面板模型查询。
func dashboardModels(authIndex string) map[string]any {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := credentialsForAuth(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	specs := modelsForAuth(context.Background(), sa)
	out := make([]map[string]any, 0, len(specs))
	seen := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		if _, dup := seen[spec.modelID]; dup {
			continue
		}
		seen[spec.modelID] = struct{}{}
		out = append(out, map[string]any{
			"id":             spec.modelID,
			"display_name":   spec.displayName,
			"context_length": spec.contextLength,
			"output_limit":   spec.outputLimit,
			"modalities":     spec.modalities,
		})
	}
	return map[string]any{"auth_index": authIndex, "models": out, "count": len(out)}
}

// handleDeleteAuth 删除一个账号及其认证文件。
//
// [参数] req 管理请求。
// [返回] map[string]any：删除结果。
// 最近修改时间：2026-12-13 06:05:00；改动原因：新增面板账号删除。
//
// 删除前必须确认文件确实属于本插件，且路径不逃出宿主凭据目录：
// 宿主报的是绝对路径，删除动作绝不能越界。
func handleDeleteAuth(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	record, err := hostAuthGetRecord(authIndex)
	if err != nil {
		return map[string]any{"error": "host.auth.get: " + err.Error(), "auth_index": authIndex}
	}
	path := strings.TrimSpace(record.Path)
	if path == "" {
		return map[string]any{"error": "认证文件路径缺失，无法安全删除", "auth_index": authIndex}
	}
	base := strings.ToLower(filepath.Base(path))
	if !strings.HasSuffix(base, ".json") || !strings.HasPrefix(base, authFilePrefix) {
		return map[string]any{"error": "拒绝删除：文件名不属于 DevEco 凭据", "auth_index": authIndex}
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || strings.Contains(clean, "..") {
		return map[string]any{"error": "拒绝删除：路径不安全", "auth_index": authIndex}
	}
	if err := os.Remove(path); err != nil {
		return map[string]any{"error": "删除认证文件失败: " + err.Error(), "auth_index": authIndex}
	}
	quotaCacheMu.Lock()
	delete(quotaCache, authIndex)
	quotaCacheMu.Unlock()
	return map[string]any{"ok": true, "auth_index": authIndex, "deleted": base}
}
