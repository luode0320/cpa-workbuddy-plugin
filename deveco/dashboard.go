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
	// RefreshedAt 是上次成功换票的时刻，RFC3339 UTC。
	//
	// 主动续期判定依赖它：距这个时刻满 7 小时就触发下一次换票。
	RefreshedAt string `json:"refreshed_at,omitempty"`
	// QuotaEnabled 表示上游周期配额是否生效。
	QuotaEnabled bool `json:"quota_enabled"`
	// QuotaPeriodHours 是配额周期小时数。
	QuotaPeriodHours int `json:"quota_period_hours,omitempty"`
	// QuotaResetTime 是配额重置时间。
	QuotaResetTime string `json:"quota_reset_time,omitempty"`
	// QuotaFetchedAt 是这次配额数据的抓取时刻，RFC3339 UTC。
	QuotaFetchedAt string `json:"quota_fetched_at,omitempty"`
	// QuotaRemaining 是该账号真实配额池的剩余额度合计，单位 tokens。
	//
	// 用指针承载：额度刚好耗尽时是已知的 0，与「余额未知」区分开。
	QuotaRemaining *float64 `json:"quota_remaining,omitempty"`
	// QuotaAmount 是该账号配额池的总量合计，单位 tokens。
	QuotaAmount float64 `json:"quota_amount,omitempty"`
	// QuotaUsed 是该账号配额池的已用量合计，单位 tokens。
	QuotaUsed float64 `json:"quota_used,omitempty"`
	// QuotaSnapshotMissing 标记该账号还没有配额快照。
	//
	// 只表示额度未知，不改变账号可用性状态。
	QuotaSnapshotMissing bool `json:"quota_snapshot_missing,omitempty"`
	// Models 是折叠后的配额池，仅供后端汇总计算，不序列化到接口。
	Models []quotaPool `json:"-"`
	// Stale 标记配额来自快照而非本次真实回源。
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

// buildDashboard 组装面板需要的账号列表。
//
// [参数] force 是否强制回源配额；onlyAuthIndex 非空时只回源该凭据索引的账号。
// [返回] map[string]any：面板数据。
// 最近修改时间：2026-12-15 01:30:00；改动原因：支持按 auth_index 单账号回源。
func buildDashboard(force bool, onlyAuthIndex string) map[string]any {
	rows := collectAccounts(force, onlyAuthIndex)
	cfg := currentConfig()
	summary := summarizeAccounts(rows)
	summary["quota_total"] = sumAccountQuota(rows)
	return map[string]any{
		"provider":       providerName,
		"accounts":       rows,
		"summary":        summary,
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
