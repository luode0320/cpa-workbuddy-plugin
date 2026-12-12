package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// exportEntry 是导出文件中的一个账号条目。
type exportEntry struct {
	Name       string      `json:"name"`
	AuthIndex  string      `json:"auth_index,omitempty"`
	Credential *storedAuth `json:"credential"`
}

// exportPayload 是整库导出 JSON 的顶层结构。
type exportPayload struct {
	Version    int           `json:"version"`
	ExportedAt string        `json:"exported_at"`
	Plugin     string        `json:"plugin"`
	Count      int           `json:"count"`
	Accounts   []exportEntry `json:"accounts"`
}

// buildExportPayload 从宿主凭据目录组装整库导出数据。
//
// [参数] 无。
// [返回] *exportPayload 导出数据；error 读取失败原因。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增 DevEco 账号导出。
func buildExportPayload() (*exportPayload, error) {
	entries, err := hostAuthList()
	if err != nil {
		return nil, fmt.Errorf("读取账号列表失败: %w", err)
	}
	out := &exportPayload{
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Plugin:     providerName,
		Accounts:   make([]exportEntry, 0, len(entries)),
	}
	for _, entry := range entries {
		sa, errEntry := credentialsForAuth(entry.AuthIndex)
		if errEntry != nil {
			continue
		}
		out.Accounts = append(out.Accounts, exportEntry{
			Name:       entry.Name,
			AuthIndex:  entry.AuthIndex,
			Credential: sa,
		})
	}
	out.Count = len(out.Accounts)
	return out, nil
}

// handleExportJSON 导出全部账号为单个 JSON 文件。
//
// [参数] 无。
// [返回] pluginapi.ManagementResponse：下载响应。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增 DevEco 账号导出接口。
func handleExportJSON() pluginapi.ManagementResponse {
	payload, err := buildExportPayload()
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", exportFileName("json")))
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: body}
}

// handleExportZIP 导出全部账号为 zip，每个账号一个 JSON 文件。
//
// [参数] 无。
// [返回] pluginapi.ManagementResponse：下载响应。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增 DevEco 账号 ZIP 导出接口。
func handleExportZIP() pluginapi.ManagementResponse {
	payload, err := buildExportPayload()
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	if len(payload.Accounts) == 0 {
		return mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "没有可导出的账号"})
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	used := make(map[string]int, len(payload.Accounts))
	for _, entry := range payload.Accounts {
		name := uniqueExportName(entry.Name, used)
		raw, errEntry := json.MarshalIndent(exportPayload{
			Version: 1, Plugin: providerName, Count: 1,
			Accounts: []exportEntry{entry},
		}, "", "  ")
		if errEntry != nil {
			continue
		}
		writer, errCreate := zw.Create(name)
		if errCreate != nil {
			continue
		}
		_, _ = writer.Write(raw)
	}
	if errClose := zw.Close(); errClose != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": errClose.Error()})
	}
	header := http.Header{}
	header.Set("Content-Type", "application/zip")
	header.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", exportFileName("zip")))
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: buf.Bytes()}
}

// uniqueExportName 避免 zip 内文件名重复。
//
// [参数] name 候选名；used 已用计数。
// [返回] string 唯一文件名。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增导出重名处理。
func uniqueExportName(name string, used map[string]int) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "account.json"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".json") {
		name += ".json"
	}
	used[name]++
	if used[name] > 1 {
		return fmt.Sprintf("%s-%d.json", strings.TrimSuffix(name, ".json"), used[name])
	}
	return name
}

// exportFileName 生成带日期的导出文件名。
//
// [参数] ext 扩展名。
// [返回] string 文件名。
// 最近修改时间：2026-12-13 07:30:00；改动原因：新增导出命名。
func exportFileName(ext string) string {
	return "deveco-credentials-" + time.Now().Format("2006-01-02") + "." + ext
}
