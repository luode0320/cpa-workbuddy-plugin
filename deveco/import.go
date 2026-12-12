package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleImportAccounts 从 JSON 请求体导入账号并写入宿主凭据目录。
//
// [参数] req 管理请求，body 为导出 JSON 或账号数组。
// [返回] map[string]any 导入统计。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增 DevEco 账号导入接口。
func handleImportAccounts(req pluginapi.ManagementRequest) map[string]any {
	entries, err := parseImportEntries(req.Body)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	imported, skipped := 0, 0
	for _, entry := range entries {
		if entry.Credential == nil {
			skipped++
			continue
		}
		ad := toAuthData(entry.Credential)
		name := strings.TrimSpace(ad.FileName)
		if err := checkAuthFileName(name); err != nil {
			skipped++
			continue
		}
		raw, errBuild := buildAuthFileJSON(entry.Credential, existingAuthDisabled(name))
		if errBuild != nil {
			skipped++
			continue
		}
		if errSave := hostAuthSaveJSON(name, raw); errSave != nil {
			skipped++
			continue
		}
		imported++
	}
	quotaCacheMu.Lock()
	quotaCache = map[string]quotaCacheEntry{}
	quotaCacheMu.Unlock()
	return map[string]any{"ok": true, "imported": imported, "skipped": skipped}
}

// parseImportEntries 兼容整库导出结构与单数组结构。
//
// [参数] raw 请求字节。
// [返回] []exportEntry 账号条目；error 解析失败原因。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增导入数据兼容解析。
func parseImportEntries(raw []byte) ([]exportEntry, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("导入内容为空")
	}
	if strings.HasPrefix(trimmed, "[") {
		var entries []exportEntry
		if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
			return nil, fmt.Errorf("导入 JSON 解析失败: %w", err)
		}
		return entries, nil
	}
	var payload exportPayload
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, fmt.Errorf("导入 JSON 解析失败: %w", err)
	}
	if payload.Plugin != "" && !strings.EqualFold(payload.Plugin, providerName) {
		return nil, fmt.Errorf("导入文件属于其它插件: %s", payload.Plugin)
	}
	return payload.Accounts, nil
}
