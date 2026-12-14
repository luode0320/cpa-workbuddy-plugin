package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// 本文件实现账号的签到、导入与导出。
// 账号两类形态共用同一份凭据文件结构（authRecord）：
//   - API Key 账号：api_key 非空，key_type 为 subscription 或 api
//   - 登录授权账号：access_token 非空，key_type 为 oauth

// handleCheckin 对一个或全部登录授权账号执行每日签到。
//
// 2026-12-14 变更两处：
//  1. 计数口径修正：此前按 panel.Claimable 统计 claimed，但领取成功后
//     normalizeSignin 会把 Claimable 置为 false（已领取就不可再领），
//     于是 claimed 恒为 0。改为按「今日已领取」统计。
//  2. 领取成功后立即刷新额度快照并判档：签到积分当天入账，
//     被禁用的账号不必等下一次小时级快照才恢复。
//
// 全量领取走共享限速器串行执行，耗时按账号数线性增长
// （生产 50 个账号、间隔 3 秒约需 150 秒）。
//
// [参数] req：管理请求，body 形如 {"auth_index":"..."}；留空表示全部授权账号。
// [返回] 每个账号的签到结果。
// 最近修改时间：2026-12-14 05:00:00；改动原因：修正 claimed 计数口径，
// 并在领取成功后立即刷新额度快照与恢复判档。
func (m *Manager) handleCheckin(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	if raw := managementBody(req); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	targets, err := m.quotaTargets(strings.TrimSpace(body.AuthIndex))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	ctx := m.workContext()
	results := make([]map[string]any, 0, len(targets))
	claimed, skipped := 0, 0
	for _, entry := range targets {
		record := readAuthRecord(entry.Path)
		if record.AccessToken == "" {
			skipped++
			continue
		}
		panel, err := m.fetchSignin(ctx, record, true)
		item := map[string]any{"auth_index": entry.AuthIndex, "label": entry.Label}
		if err != nil {
			item["ok"] = false
			item["error"] = err.Error()
			// 1. 限流与其它失败分开标记：限流是「暂不可领」，不是账号失效。
			var signinErr *signinError
			if errors.As(err, &signinErr) && signinErr.Kind == signinErrorRateLimited {
				item["rate_limited"] = true
			}
		} else {
			item["ok"] = true
			item["panel"] = panel
			// 2. 计数口径改为「今日已领取」：领取成功后 Claimable 必为 false。
			if panel.ClaimedToday {
				claimed++
			}
			// 3. 领取后立即刷新额度快照并判档，让账号当轮就恢复。
			m.refreshCreditAfterSignin(ctx, entry)
		}
		results = append(results, item)
	}
	return map[string]any{"ok": true, "claimed": claimed, "skipped": skipped, "results": results}
}

// handleImport 把一份凭据 JSON 写入宿主账号库。
// [参数] req：管理请求，body 为凭据对象，或 {"credentials":[...]} / 顶层数组。
// [返回] 导入成功与失败的清单。
func (m *Manager) handleImport(req pluginapi.ManagementRequest) map[string]any {
	raw := managementBody(req)
	if len(raw) == 0 {
		return map[string]any{"ok": false, "error": "请求体为空"}
	}
	records, err := parseImportPayload(raw)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	imported := make([]string, 0, len(records))
	failed := make([]map[string]string, 0)
	for _, record := range records {
		label := orDefaultStr(record.Label, record.Type)
		if record.APIKey == "" && record.AccessToken == "" {
			failed = append(failed, map[string]string{"label": label, "error": "既没有 api_key 也没有 access_token"})
			continue
		}
		if record.Type == "" {
			record.Type = ProviderID
		}
		if !isOwnProvider(record.Type) {
			failed = append(failed, map[string]string{"label": label, "error": "type 不是 " + ProviderID})
			continue
		}
		if record.KeyType == "" {
			if record.AccessToken != "" {
				record.KeyType = "oauth"
			} else {
				keyType, ok := config.ResolveKeyType(record.APIKey, "")
				if !ok {
					keyType = config.KeyTypeAPI
				}
				record.KeyType = keyType
			}
		}
		if record.Region == "" {
			m.mu.RLock()
			record.Region = m.cfg.Region
			m.mu.RUnlock()
			if record.Region == "" {
				record.Region = config.DefaultRegion
			}
		}
		if record.ID == "" {
			if record.AccessToken != "" {
				record.ID = oauthCredentialID(record.RealUserID, record.AccessToken)
			} else {
				record.ID = credentialID(record.APIKey)
			}
		}
		payload, err := json.Marshal(record)
		if err != nil {
			failed = append(failed, map[string]string{"label": label, "error": "序列化失败"})
			continue
		}
		name := record.ID + ".json"
		ctx, cancel := context.WithTimeout(m.workContext(), registerRefreshTimeout)
		err = m.bridge.AuthSave(ctx, pluginapi.HostAuthSaveRequest{Name: name, JSON: payload})
		cancel()
		if err != nil {
			failed = append(failed, map[string]string{"label": label, "error": "写入宿主账号库失败"})
			continue
		}
		imported = append(imported, name)
	}
	return map[string]any{"ok": len(failed) == 0, "imported": imported, "failed": failed}
}

// parseImportPayload 解析多种导入形态：单对象、数组、或带 credentials 字段的对象。
// [参数] raw：请求体。
// [返回] 凭据列表。
func parseImportPayload(raw []byte) ([]authRecord, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("请求体为空")
	}
	if trimmed[0] == '[' {
		var list []authRecord
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("凭据数组格式无法解析")
		}
		return list, nil
	}
	var wrapper struct {
		Credentials []authRecord `json:"credentials"`
	}
	if json.Unmarshal(trimmed, &wrapper) == nil && len(wrapper.Credentials) > 0 {
		return wrapper.Credentials, nil
	}
	var single authRecord
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, fmt.Errorf("凭据格式无法解析")
	}
	return []authRecord{single}, nil
}

// handleExport 把全部 MiniMax 凭据导出为单个 JSON 文档。
// [参数] req：管理请求（未使用查询参数）。
// [返回] 可重新导入的凭据集合。
func (m *Manager) handleExport(req pluginapi.ManagementRequest) map[string]any {
	records, err := m.collectRecords()
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "count": len(records), "credentials": records}
}

// handleExportZip 把每个账号导出为独立 JSON 文件，打包成 zip。
// [参数] req：管理请求。
// [返回] 可直接下载的 zip 响应。
func (m *Manager) handleExportZip(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	records, err := m.collectRecords()
	if err != nil {
		return mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, record := range records {
		name := orDefaultStr(record.ID, "minimax-account") + ".json"
		payload, marshalErr := json.MarshalIndent(record, "", "  ")
		if marshalErr != nil {
			continue
		}
		writer, createErr := archive.Create(name)
		if createErr != nil {
			continue
		}
		_, _ = writer.Write(payload)
	}
	_ = archive.Close()
	headers := http.Header{}
	headers.Set("Content-Type", "application/zip")
	headers.Set("Content-Disposition", `attachment; filename="minimax-accounts.zip"`)
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: headers, Body: buf.Bytes()}
}

// collectRecords 读取全部 MiniMax 账号的凭据内容。
// [返回] 凭据列表；读取失败返回错误。
func (m *Manager) collectRecords() ([]authRecord, error) {
	entries, err := m.minimaxAuthEntries(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]authRecord, 0, len(entries))
	for _, entry := range entries {
		if !filepath.IsAbs(entry.Path) {
			continue
		}
		raw, readErr := os.ReadFile(entry.Path)
		if readErr != nil {
			continue
		}
		var record authRecord
		if json.Unmarshal(raw, &record) != nil {
			continue
		}
		out = append(out, record)
	}
	return out, nil
}
