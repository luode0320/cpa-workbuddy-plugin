package main

import (
	"sync"
	"time"
)

// accountRow 是面板的一行账号。
type accountRow struct {
	AuthIndex string `json:"auth_index"`
	Name      string `json:"name"`
	Label     string `json:"label"`
	Nickname  string `json:"nickname,omitempty"`
	UID       string `json:"uid,omitempty"`
	Status    string `json:"status"`
	Disabled  bool   `json:"disabled"`
	Note      string `json:"note,omitempty"`
	// TokenExpiry 是 access token 到期时间，RFC3339 UTC。
	TokenExpiry string `json:"token_expiry,omitempty"`
	// QuotaEnabled 表示上游周期配额是否生效。
	QuotaEnabled bool `json:"quota_enabled"`
	// QuotaPeriodHours 是配额周期小时数。
	QuotaPeriodHours int `json:"quota_period_hours,omitempty"`
	// QuotaResetTime 是配额重置时间。
	QuotaResetTime string `json:"quota_reset_time,omitempty"`
	// Models 是按上游键统计的周期用量。
	Models []quotaModelUsage `json:"models,omitempty"`
	// Stale 标记配额来自缓存而非本次真实回源。
	Stale bool `json:"stale,omitempty"`
	// Success / Failed 是宿主统计的调用结果。
	Success   int64  `json:"success,omitempty"`
	Failed    int64  `json:"failed,omitempty"`
	Err       string `json:"error,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// quotaCacheEntry 是一份配额缓存。
type quotaCacheEntry struct {
	snapshot  *quotaSnapshot
	fetchedAt time.Time
}

var (
	// quotaCacheMu 保护配额缓存。
	quotaCacheMu sync.RWMutex
	// quotaCache 按凭据索引缓存配额快照。
	quotaCache = map[string]quotaCacheEntry{}
)

// quotaCacheTTL 是配额快照的缓存时长。
const quotaCacheTTL = 60 * time.Second

// buildDashboard 组装面板需要的账号列表。
//
// [参数] force 是否强制回源配额。
// [返回] map[string]any：面板数据。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func buildDashboard(force bool) map[string]any {
	rows := collectAccounts(force)
	cfg := currentConfig()
	return map[string]any{
		"provider":       providerName,
		"accounts":       rows,
		"summary":        summarizeAccounts(rows),
		"config":         effectiveConfig(),
		"upstream":       cfg.upstreamBase(),
		"client_version": cfg.clientVersion(),
		"server_time":    time.Now().Format("2006-01-02 15:04:05"),
	}
}

// summarizeAccounts 汇总账号统计。
//
// [参数] rows 账号行。
// [返回] map[string]any：统计结果。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func summarizeAccounts(rows []accountRow) map[string]any {
	disabledCount, errorCount := 0, 0
	for _, row := range rows {
		if row.Disabled {
			disabledCount++
		}
		if row.Err != "" {
			errorCount++
		}
	}
	return map[string]any{
		"account_count":  len(rows),
		"disabled_count": disabledCount,
		"error_count":    errorCount,
	}
}
