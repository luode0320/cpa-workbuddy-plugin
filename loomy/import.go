package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// importOutcome 是一条导入结果。
type importOutcome struct {
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Skipped bool   `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
}

// importAuths 导入一批账号，不降级已有账号。
//
// 已有账号且新数据缺少会话或到期时间时不覆盖，避免一次导入把可用账号
// 降级成残缺状态。
//
// [参数] entries 导入条目。
// [返回] []importOutcome 各条目结果；error 整体失败原因。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 账号导入。
func importAuths(entries []exportEntry) ([]importOutcome, error) {
	if len(entries) == 0 {
		return nil, fmt.Errorf("no credentials to import")
	}
	out := make([]importOutcome, 0, len(entries))
	for _, entry := range entries {
		out = append(out, importOne(entry))
	}
	return out, nil
}

// importOne 导入单个账号。
//
// [参数] entry 导入条目。
// [返回] importOutcome 导入结果。
// 最近修改时间：2026-12-21 06:10:00；改动原因：导入前按需刷新账号池。
func importOne(entry exportEntry) importOutcome {
	res := importOutcome{Name: entry.Name}
	sa, err := parseStored([]byte(entry.JSON))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = authFileName(sa.UserID)
	}
	res.Name = name
	ensurePool()
	existing := pool.find(name)
	if existing != nil && existing.Auth != nil && degradesAuth(existing.Auth, sa) {
		res.Skipped = true
		res.Error = "existing credential kept: import payload is less complete"
		return res
	}
	raw, err := buildAuthFileJSON(sa, false)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if err := hostAuthSaveJSON(name, raw); err != nil {
		res.Error = err.Error()
		return res
	}
	res.Success = true
	return res
}

// degradesAuth 判断导入是否会让已有账号降级。
//
// 判据：已有账号有会话或到期时间，而导入缺少对应字段时视为降级。
//
// [参数] existing 已有凭据；incoming 导入凭据。
// [返回] bool 是否降级。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 导入降级判定。
func degradesAuth(existing, incoming *StoredAuth) bool {
	if existing == nil || incoming == nil {
		return false
	}
	if strings.TrimSpace(existing.Session) != "" && strings.TrimSpace(incoming.Session) == "" {
		return true
	}
	if strings.TrimSpace(existing.ExpiresAt) != "" && strings.TrimSpace(incoming.ExpiresAt) == "" {
		return true
	}
	return false
}

// handleImportRequest 处理导入请求正文。
//
// [参数] body 请求正文。
// [返回] map[string]any 回包对象。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 导入请求处理。
func handleImportRequest(body []byte) map[string]any {
	var payload struct {
		JSON json.RawMessage `json:"json"`
		Raw  string          `json:"raw"`
	}
	_ = json.Unmarshal(body, &payload)
	raw := []byte(strings.TrimSpace(payload.Raw))
	if len(payload.JSON) > 0 {
		raw = payload.JSON
	}
	if len(raw) == 0 {
		return map[string]any{"success": false, "error": "missing json/raw credential payload"}
	}
	entries, err := parseExportBundle(raw)
	if err != nil {
		return map[string]any{"success": false, "error": err.Error()}
	}
	outcomes, err := importAuths(entries)
	if err != nil {
		return map[string]any{"success": false, "error": err.Error()}
	}
	imported := 0
	for _, o := range outcomes {
		if o.Success {
			imported++
		}
	}
	return map[string]any{"success": imported > 0, "imported": imported, "items": outcomes}
}
