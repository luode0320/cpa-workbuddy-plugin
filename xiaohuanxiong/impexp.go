// impexp.go 实现管理接口 /import、/export 与 /export/zip：凭据导入、整库 JSON 导出与逐账号 zip 打包。
// 导出保留物理 auth 文件的全部原始字段，导入经 mergeAuthDoc 落盘并保留未知顶层键，保证可往返回灌。
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// exportDocVersion 是整库导出文档的版本号。
	exportDocVersion = 1
	// exportZipContentType 是 zip 导出响应的内容类型。
	exportZipContentType = "application/zip"
	// headerContentDisposition 是下载响应的文件名头名称。
	headerContentDisposition = "Content-Disposition"
	// exportZipCredentialLabel 是 zip 下载文件名中的凭据标识片段。
	exportZipCredentialLabel = "credentials"
	// exportZipExtension 是 zip 下载文件名后缀。
	exportZipExtension = ".zip"
	// exportZipReadErrorSuffix 是 zip 内读取失败说明文件的后缀。
	exportZipReadErrorSuffix = ".error.txt"
	// exportJSONExtension 是 JSON 文件扩展名。
	exportJSONExtension = ".json"
	// exportDocAccountsKey 是导出文档与导入负载中的账号数组键名。
	exportDocAccountsKey = "accounts"
	// exportItemCredentialKey 是导出文档单账号条目中的凭据键名。
	exportItemCredentialKey = "credential"
	// importPayloadMissingMessage 是导入请求缺少凭据负载时的错误文案。
	importPayloadMissingMessage = "missing json/raw credential payload"
	// importNoCredentialMessage 是没有可导入账号时的错误文案。
	importNoCredentialMessage = "没有可导入的账号"
)

// exportAccount 是整库导出文档里的单个账号条目。
type exportAccount struct {
	// Name 是账号展示名（物理文件名）。
	Name string `json:"name"`
	// AuthIndex 是账号索引（优先 user_id，其次文件名主体）。
	AuthIndex string `json:"auth_index"`
	// UID 是账号 user_id。
	UID string `json:"uid,omitempty"`
	// File 是账号物理 auth 文件名。
	File string `json:"file,omitempty"`
	// Credential 是原始 auth 文档 JSON，保留全部字段与未知键。
	Credential json.RawMessage `json:"credential,omitempty"`
	// Error 是读取或解析该账号失败的原因，成功时为空。
	Error string `json:"error,omitempty"`
}

// exportDoc 是 GET /export 返回的整库导出文档。
type exportDoc struct {
	// Version 是导出文档版本号。
	Version int `json:"version"`
	// ExportedAt 是导出时间（UTC，RFC3339）。
	ExportedAt string `json:"exported_at"`
	// Plugin 是导出方插件 id。
	Plugin string `json:"plugin"`
	// Count 是导出账号条目数。
	Count int `json:"count"`
	// Accounts 是逐账号导出条目。
	Accounts []exportAccount `json:"accounts"`
	// Error 是整次导出失败（如列举目录失败）时的原因，成功时为空。
	Error string `json:"error,omitempty"`
}

// importAccountResult 是导入单个账号的结果条目。
type importAccountResult struct {
	// AuthIndex 是导入成功后的账号索引。
	AuthIndex string `json:"auth_index,omitempty"`
	// UID 是账号 user_id。
	UID string `json:"uid,omitempty"`
	// File 是落盘的物理 auth 文件名。
	File string `json:"file,omitempty"`
	// Error 是该账号导入失败的原因，成功时为空。
	Error string `json:"error,omitempty"`
}

// buildExportDoc 把账号条目组装为带版本、时间与计数的整库导出文档。
// [参数] accounts：逐账号导出条目，可为 nil。
// [返回] exportDoc：整库导出文档，Accounts 恒为非 nil 切片。
// 最近修改时间：2026-12-21；改动原因：TASK-14 新建整库导出文档组装入口。
func buildExportDoc(accounts []exportAccount) exportDoc {
	if accounts == nil {
		accounts = []exportAccount{}
	}
	return exportDoc{
		Version:    exportDocVersion,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Plugin:     providerName,
		Count:      len(accounts),
		Accounts:   accounts,
	}
}

// exportAccountFromRaw 用物理文件路径与原始字节组装单个导出条目。
// [参数] path：auth 文件路径；raw：文件原始字节；sa：解析后的凭据，可为 nil；parseErr：解析错误。
// [返回] exportAccount：导出条目，凭据非法时省略 Credential 并记录 Error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 让 /export 保留原始凭据字段并容忍坏文件。
func exportAccountFromRaw(path string, raw []byte, sa *storedAuth, parseErr error) exportAccount {
	base := filepath.Base(path)
	entry := exportAccount{
		Name:      base,
		AuthIndex: strings.TrimSuffix(base, exportJSONExtension),
		File:      base,
	}
	if sa != nil {
		if idx := creditsAuthIndex(sa, path); idx != "" {
			entry.AuthIndex = idx
		}
		entry.UID = strings.TrimSpace(sa.UserID)
	}
	if parseErr != nil {
		entry.Error = redactErrorMessage(parseErr.Error())
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && json.Valid(trimmed) {
		entry.Credential = json.RawMessage(trimmed)
	}
	return entry
}

// exportFilterAuthIndex 从查询参数读取导出过滤的账号索引（auth_id 或 auth_index）。
// [参数] req：宿主管理请求。
// [返回] string：过滤索引，未指定时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-14 让 /export 支持按单账号导出。
func exportFilterAuthIndex(req pluginapi.ManagementRequest) string {
	for _, key := range []string{mgmtQueryAuthID, creditsQueryAuthIndexKey} {
		if vals := req.Query[key]; len(vals) > 0 {
			if trimmed := strings.TrimSpace(vals[0]); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// exportAccountMatches 判断导出条目是否命中过滤索引（user_id、文件名或文件名主体）。
// [参数] entry：导出条目；filter：过滤索引。
// [返回] bool：命中或未指定过滤时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-14 支持按账号索引筛选导出条目。
func exportAccountMatches(entry exportAccount, filter string) bool {
	if filter == "" {
		return true
	}
	if entry.AuthIndex == filter || entry.UID == filter {
		return true
	}
	if entry.File == filter || strings.TrimSuffix(entry.File, exportJSONExtension) == filter {
		return true
	}
	if entry.UID != "" && sanitizeAuthUID(entry.UID) == filter {
		return true
	}
	return false
}

// handleExportAuth 处理 GET /export：导出整库或指定账号的凭据 JSON 文档。
// [参数] req：宿主管理请求，Query 可带 auth_id 或 auth_index 过滤单个账号。
// [返回] exportDoc：含版本、时间、插件、计数与逐账号原始凭据的导出文档。
// 最近修改时间：2026-12-21；改动原因：TASK-14 实现整库 JSON 导出管理接口。
func handleExportAuth(req pluginapi.ManagementRequest) exportDoc {
	filter := exportFilterAuthIndex(req)
	files, err := listAuthFiles()
	if err != nil {
		doc := buildExportDoc([]exportAccount{})
		doc.Error = "list auth files failed: " + redactErrorMessage(err.Error())
		return doc
	}
	accounts := make([]exportAccount, 0, len(files))
	for _, path := range files {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			entry := exportAccountFromRaw(path, nil, nil, readErr)
			if exportAccountMatches(entry, filter) {
				accounts = append(accounts, entry)
			}
			continue
		}
		sa, parseErr := parseStoredAuth(raw)
		entry := exportAccountFromRaw(path, raw, sa, parseErr)
		if exportAccountMatches(entry, filter) {
			accounts = append(accounts, entry)
		}
	}
	return buildExportDoc(accounts)
}

// handleExportAuthZip 处理 GET /export/zip：把每个账号原始凭据打成 zip 返回宿主响应。
// [参数] req：宿主管理请求（当前不读取参数）。
// [返回] pluginapi.ManagementResponse：zip 二进制响应，无账号时 404，列举或打包失败时 500。
// 最近修改时间：2026-12-21；改动原因：TASK-14 实现逐账号 zip 导出管理接口。
func handleExportAuthZip(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	return exportAllZip(req)
}

// exportAllZip 枚举当前 auth 目录并打包为逐账号一个 JSON 文件的 zip 响应。
// [参数] req：宿主管理请求（当前不读取参数）。
// [返回] pluginapi.ManagementResponse：200 zip 响应；无账号 404；失败 500。
// 最近修改时间：2026-12-21；改动原因：TASK-14 承载 zip 导出响应头与错误分支。
func exportAllZip(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	_ = req
	files, err := listAuthFiles()
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{
			"error": "list auth files failed: " + redactErrorMessage(err.Error()),
		})
	}
	if len(files) == 0 {
		return mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "没有可导出的账号"})
	}
	archive, err := zipExport(files)
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{
			"error": "zip finalize failed: " + redactErrorMessage(err.Error()),
		})
	}
	header := http.Header{}
	header.Set(headerContentType, exportZipContentType)
	header.Set(headerContentDisposition, fmt.Sprintf(`attachment; filename="%s-%s-%s%s"`, providerName, exportZipCredentialLabel, time.Now().Format(time.DateOnly), exportZipExtension))
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: header, Body: archive}
}

// uniqueZipEntryName 生成 zip 内不重名的条目文件名，重名时追加序号。
// [参数] base：基础文件名（以 .json 结尾）；used：已用文件名主体计数表。
// [返回] string：唯一的 zip 条目名。
// 最近修改时间：2026-12-21；改动原因：TASK-14 避免 zip 内条目重名被覆盖。
func uniqueZipEntryName(base string, used map[string]int) string {
	stem := strings.TrimSuffix(base, exportJSONExtension)
	used[stem]++
	if n := used[stem]; n > 1 {
		return fmt.Sprintf("%s-%d%s", stem, n, exportJSONExtension)
	}
	return base
}

// zipExport 把给定物理 auth 文件逐个打成 zip，读取失败的条目写 .error.txt 说明。
// [参数] files：auth 文件路径列表。
// [返回] []byte：zip 归档字节；error：zip 收尾失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-14 用标准库 archive/zip 实现逐账号打包。
func zipExport(files []string) ([]byte, error) {
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	used := make(map[string]int, len(files))
	for _, path := range files {
		base := filepath.Base(path)
		if !strings.HasSuffix(strings.ToLower(base), exportJSONExtension) {
			base += exportJSONExtension
		}
		name := uniqueZipEntryName(base, used)
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			entry, createErr := writer.Create(strings.TrimSuffix(name, exportJSONExtension) + exportZipReadErrorSuffix)
			if createErr != nil {
				_ = writer.Close()
				return nil, createErr
			}
			if _, writeErr := entry.Write([]byte("读取出错：" + redactErrorMessage(readErr.Error()))); writeErr != nil {
				_ = writer.Close()
				return nil, writeErr
			}
			continue
		}
		entry, createErr := writer.Create(name)
		if createErr != nil {
			_ = writer.Close()
			return nil, createErr
		}
		if _, writeErr := entry.Write(raw); writeErr != nil {
			_ = writer.Close()
			return nil, writeErr
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// looksLikeCredentialDoc 判断请求体本身是否是凭据文档（数组、含 accounts 的导出文档或单账号文档）。
// [参数] raw：请求体 JSON 字节。
// [返回] bool：形如凭据文档时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-14 兼容直接把凭据 JSON 作为 /import 请求体的调用。
func looksLikeCredentialDoc(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '[' {
		return true
	}
	if trimmed[0] != '{' {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return false
	}
	for _, key := range []string{exportDocAccountsKey, "access_token", "accessToken", "token"} {
		if _, ok := fields[key]; ok {
			return true
		}
	}
	return false
}

// extractImportCredentials 从导入负载中拆出逐个凭据 JSON：支持数组、导出文档与单账号对象。
// [参数] raw：导入负载 JSON 字节。
// [返回] []json.RawMessage：逐个凭据文档；error：负载为空或结构不支持时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-14 统一导入负载的多形态解析。
func extractImportCredentials(raw []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf(importPayloadMissingMessage)
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("invalid credential array: %w", err)
		}
		return items, nil
	case '{':
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return nil, fmt.Errorf("invalid credential object: %w", err)
		}
		if accountsRaw, ok := fields[exportDocAccountsKey]; ok {
			var items []json.RawMessage
			if err := json.Unmarshal(accountsRaw, &items); err != nil {
				return nil, fmt.Errorf("invalid accounts array: %w", err)
			}
			out := make([]json.RawMessage, 0, len(items))
			for _, item := range items {
				var wrapper map[string]json.RawMessage
				if json.Unmarshal(item, &wrapper) == nil {
					if cred, okCred := wrapper[exportItemCredentialKey]; okCred && len(bytes.TrimSpace(cred)) > 0 {
						out = append(out, cred)
						continue
					}
				}
				out = append(out, item)
			}
			return out, nil
		}
		return []json.RawMessage{json.RawMessage(trimmed)}, nil
	default:
		return nil, fmt.Errorf("unsupported credential payload")
	}
}

// importAccountsFromDoc 解析导入负载并逐账号经 writeAuthFileDirect 落盘，保留未知顶层键。
// [参数] raw：导入负载 JSON 字节（数组、导出文档或单账号对象）。
// [返回] []importAccountResult：逐账号导入结果；error：负载为空或结构不支持时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-14 实现账号导入落盘并逐账号回报结果。
func importAccountsFromDoc(raw []byte) ([]importAccountResult, error) {
	creds, err := extractImportCredentials(raw)
	if err != nil {
		return nil, err
	}
	results := make([]importAccountResult, 0, len(creds))
	for _, cred := range creds {
		trimmed := bytes.TrimSpace(cred)
		sa, parseErr := parseStoredAuth(trimmed)
		if parseErr != nil {
			results = append(results, importAccountResult{Error: redactErrorMessage(parseErr.Error())})
			continue
		}
		uid := strings.TrimSpace(sa.UserID)
		merged, mergeErr := mergeAuthDoc(trimmed, sa)
		if mergeErr != nil {
			results = append(results, importAccountResult{UID: uid, Error: redactErrorMessage(mergeErr.Error())})
			continue
		}
		dir := currentAuthDir()
		if dir == "" {
			results = append(results, importAccountResult{UID: uid, Error: authDirUnavailableMessage})
			continue
		}
		fileName := authFileNameFor(sa)
		target := filepath.Join(dir, fileName)
		if writeErr := writeAuthFileDirect(target, merged); writeErr != nil {
			results = append(results, importAccountResult{UID: uid, File: fileName, Error: redactErrorMessage(writeErr.Error())})
			continue
		}
		results = append(results, importAccountResult{
			AuthIndex: creditsAuthIndex(sa, target),
			UID:       uid,
			File:      fileName,
		})
	}
	return results, nil
}

// handleImportAuth 处理 POST /import：解析 body 的 json 或 raw 凭据负载并导入账号。
// [参数] req：宿主管理请求，Body 含 json（对象或数组）或 raw（字符串）。
// [返回] map[string]any：success、count 与逐账号 accounts 结果；缺负载或全部失败时附 error。
// 最近修改时间：2026-12-21；改动原因：TASK-14 实现账号导入管理接口。
func handleImportAuth(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		JSON json.RawMessage `json:"json"`
		Raw  string          `json:"raw"`
	}
	if len(bytes.TrimSpace(req.Body)) > 0 {
		_ = json.Unmarshal(req.Body, &body)
	}
	payload := []byte(strings.TrimSpace(body.Raw))
	if len(bytes.TrimSpace(body.JSON)) > 0 {
		payload = bytes.TrimSpace(body.JSON)
	}
	if len(payload) == 0 && looksLikeCredentialDoc(req.Body) {
		payload = bytes.TrimSpace(req.Body)
	}
	if len(payload) == 0 {
		return map[string]any{"success": false, "error": importPayloadMissingMessage}
	}
	results, err := importAccountsFromDoc(payload)
	if err != nil {
		return map[string]any{"success": false, "error": redactErrorMessage(err.Error())}
	}
	succeeded := 0
	firstError := ""
	for _, result := range results {
		if result.Error == "" {
			succeeded++
			continue
		}
		if firstError == "" {
			firstError = result.Error
		}
	}
	out := map[string]any{"success": succeeded > 0, "count": succeeded, "accounts": results}
	if succeeded == 0 {
		if firstError == "" {
			firstError = importNoCredentialMessage
		}
		out["error"] = firstError
	}
	return out
}
