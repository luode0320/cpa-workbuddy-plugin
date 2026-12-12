package main

import (
	"context"
	"sort"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// collectAccounts 遍历宿主已知凭据并组装账号行。
//
// [参数] force 是否强制回源配额。
// [返回] []accountRow：账号行。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func collectAccounts(force bool) []accountRow {
	entries, err := hostAuthList()
	if err != nil {
		return []accountRow{{Name: "-", Status: "读取凭据失败", Err: truncate(err.Error(), 160)}}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	rows := make([]accountRow, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, accountRowFor(entry, force))
	}
	return rows
}

// accountRowFor 组装单个账号行。
//
// [参数] entry 宿主凭据条目；force 是否强制回源配额。
// [返回] accountRow：账号行。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func accountRowFor(entry pluginapi.HostAuthFileEntry, force bool) accountRow {
	row := accountRow{
		AuthIndex: entry.AuthIndex,
		Name:      entry.Name,
		Label:     firstNonEmpty(entry.Label, entry.Name),
		Status:    "ok",
		Disabled:  entry.Disabled,
		Success:   entry.Success,
		Failed:    entry.Failed,
	}
	if !entry.CreatedAt.IsZero() {
		row.CreatedAt = entry.CreatedAt.Format(time.RFC3339)
	}
	if row.Disabled {
		row.Status = "已禁用"
	}
	sa, err := credentialsForAuth(entry.AuthIndex)
	if err != nil {
		row.Status = "读取失败"
		row.Err = truncate(err.Error(), 160)
		return row
	}
	row.UID = sa.Account.UID
	row.Nickname = sa.Account.Nickname
	row.Note = sa.Note
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		row.TokenExpiry = time.Unix(exp, 0).UTC().Format(time.RFC3339)
	}
	if row.Label == "" {
		row.Label = sa.displayName()
	}
	fillQuota(&row, sa, force)
	return row
}

// fillQuota 填入账号的配额信息。
//
// [参数] row 账号行；sa 凭据；force 是否强制回源。
// [返回] 无。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func fillQuota(row *accountRow, sa *storedAuth, force bool) {
	cacheKey := firstNonEmpty(row.AuthIndex, row.Name)
	quotaCacheMu.RLock()
	cached, ok := quotaCache[cacheKey]
	quotaCacheMu.RUnlock()
	if ok && !force && time.Since(cached.fetchedAt) < quotaCacheTTL && cached.snapshot != nil {
		applyQuota(row, cached.snapshot)
		row.Stale = true
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	snapshot, err := newClient(currentConfig()).fetchQuota(ctx, sa)
	if err != nil {
		row.Status = "配额查询失败"
		row.Err = truncate(err.Error(), 160)
		if ok && cached.snapshot != nil {
			applyQuota(row, cached.snapshot)
			row.Stale = true
		}
		return
	}
	quotaCacheMu.Lock()
	quotaCache[cacheKey] = quotaCacheEntry{snapshot: snapshot, fetchedAt: time.Now()}
	quotaCacheMu.Unlock()
	applyQuota(row, snapshot)
}

// applyQuota 把配额快照写进账号行。
//
// [参数] row 账号行；snapshot 配额快照。
// [返回] 无。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func applyQuota(row *accountRow, snapshot *quotaSnapshot) {
	if snapshot == nil {
		return
	}
	row.QuotaEnabled = snapshot.Enabled
	row.QuotaPeriodHours = snapshot.PeriodHours
	row.QuotaResetTime = snapshot.NextResetTime
	row.Models = snapshot.Models
}
