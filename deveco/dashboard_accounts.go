package main

import (
	"sort"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// collectAccounts 遍历宿主已知凭据并组装账号行。
//
// [参数] force 是否强制回源配额；onlyAuthIndex 非空时只回源该凭据索引的账号。
// [返回] []accountRow：账号行。
// 最近修改时间：2026-12-15 01:30:00；改动原因：支持按 auth_index 单账号回源。
func collectAccounts(force bool, onlyAuthIndex string) []accountRow {
	entries, err := hostAuthList()
	if err != nil {
		return []accountRow{{Name: "-", Status: "读取凭据失败", Err: truncate(err.Error(), 160)}}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	rows := make([]accountRow, 0, len(entries))
	creds := make([]*storedAuth, 0, len(entries))
	for _, entry := range entries {
		row, sa := accountRowFor(entry)
		rows = append(rows, row)
		creds = append(creds, sa)
	}
	applyQuotas(quotaApplyParams{Rows: rows, Creds: creds, Force: force, OnlyAuthIndex: onlyAuthIndex})
	return rows
}

// accountRowFor 组装单个账号行的身份部分。
//
// 配额单独由 applyQuotas 填充，这样回源配额可以并行。
//
// [参数] entry 宿主凭据条目。
// [返回] accountRow 账号行；*storedAuth 凭据（读取失败时为 nil）。
// 最近修改时间：2026-12-13 06:00:00；改动原因：新增面板数据组装。
func accountRowFor(entry pluginapi.HostAuthFileEntry) (accountRow, *storedAuth) {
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
		return row, nil
	}
	row.UID = sa.Account.UID
	row.Nickname = sa.Account.Nickname
	row.Note = sa.Note
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		row.TokenExpiry = time.Unix(exp, 0).UTC().Format(time.RFC3339)
	}
	if sa.RefreshedAt > 0 {
		row.RefreshedAt = time.Unix(sa.RefreshedAt, 0).UTC().Format(time.RFC3339)
	}
	if row.Label == "" {
		row.Label = sa.displayName()
	}
	return row, sa
}
