package main

import (
	"context"
	"sync"
	"time"
)

// quotaApplyParams 是给账号行填充配额的输入。
type quotaApplyParams struct {
	// Rows 是账号行。
	Rows []accountRow
	// Creds 与 Rows 同序的凭据；读取失败的账号对应项为 nil。
	Creds []*storedAuth
	// Force 表示是否强制回源。
	Force bool
	// OnlyAuthIndex 非空时只回源该凭据索引的账号，其余账号仍读持久化快照。
	OnlyAuthIndex string
}

// applyQuotas 给每个账号行填入配额信息。
//
// 默认路径只读持久化快照，只有显式「刷新配额」才回源；
// 指定 OnlyAuthIndex 时仅目标账号回源，其余账号退回快照路径。
//
// [参数] params 本次填充的输入。
// [返回] 无。
// 最近修改时间：2026-12-15 01:30:00；改动原因：支持按 auth_index 单账号回源。
func applyQuotas(params quotaApplyParams) {
	// 1. 默认路径只读持久化快照。
	if !params.Force {
		for i := range params.Rows {
			fillQuotaFromSnapshot(&params.Rows[i])
		}
		return
	}
	// 2. 显式刷新才回源，多账号并行发起；限定单账号时其余账号走快照。
	var wg sync.WaitGroup
	for i := range params.Rows {
		if params.OnlyAuthIndex != "" && params.Rows[i].AuthIndex != params.OnlyAuthIndex {
			fillQuotaFromSnapshot(&params.Rows[i])
			continue
		}
		if params.Creds[i] == nil {
			// 凭据读不出来的账号没有回源能力，状态由身份装配阶段标记。
			continue
		}
		wg.Add(1)
		slot := quotaSlot{Row: &params.Rows[i], Auth: params.Creds[i], Wait: &wg}
		go fillQuotaSlot(slot)
	}
	wg.Wait()
}

// quotaSlot 是一个账号的配额回源槽位。
type quotaSlot struct {
	// Row 是该账号的账号行。
	Row *accountRow
	// Auth 是该账号的凭据。
	Auth *storedAuth
	// Wait 是等待该账号回源完成的等待组。
	Wait *sync.WaitGroup
}

// fillQuotaSlot 回源单个账号的配额并写回账号行。
//
// [参数] slot 本账号槽位。
// [返回] 无。
// 最近修改时间：2026-12-14 01:15:00；改动原因：参数收敛到槽位结构体。
func fillQuotaSlot(slot quotaSlot) {
	defer slot.Wait.Done()
	fillQuotaFromUpstream(slot.Row, slot.Auth)
}

// fillQuotaFromSnapshot 用持久化快照填充账号行。
//
// 没有磁盘快照时退回内存缓存，两者都没有时只标记「暂无配额快照」。
// 快照缺失不改写账号状态。
//
// [参数] row 账号行。
// [返回] 无。
// 最近修改时间：2026-12-14 00:10:00；改动原因：修正快照缺失时误判账号不可用。
func fillQuotaFromSnapshot(row *accountRow) {
	cacheKey := firstNonEmpty(row.AuthIndex, row.Name)
	if entry, ok := quotaSnapshotLookup(cacheKey); ok {
		applySnapshotEntry(row, entry)
		row.Stale = true
		return
	}
	quotaCacheMu.RLock()
	cached, ok := quotaCache[cacheKey]
	quotaCacheMu.RUnlock()
	if ok && cached.snapshot != nil {
		applyQuota(row, cached.snapshot)
		row.Stale = true
		return
	}
	row.QuotaSnapshotMissing = true
}

// fillQuotaFromUpstream 回源配额并填充账号行。
//
// 回源成功后记入内存镜像与持久化快照。
//
// [参数] row 账号行；sa 凭据。
// [返回] 无。
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，回源并落盘快照。
func fillQuotaFromUpstream(row *accountRow, sa *storedAuth) {
	cacheKey := firstNonEmpty(row.AuthIndex, row.Name)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	snapshot, err := newClient(currentConfig()).fetchQuota(ctx, sa)
	if err != nil {
		row.Status = "配额查询失败"
		row.Err = truncate(err.Error(), 160)
		if entry, ok := quotaSnapshotLookup(cacheKey); ok {
			applySnapshotEntry(row, entry)
			row.Stale = true
		}
		return
	}
	quotaCacheMu.Lock()
	quotaCache[cacheKey] = quotaCacheEntry{snapshot: snapshot, fetchedAt: time.Now()}
	quotaCacheMu.Unlock()
	recordQuotaSnapshot(cacheKey, snapshot)
	applyQuota(row, snapshot)
}

// applySnapshotEntry 把持久化快照写进账号行。
//
// [参数] row 账号行；entry 快照条目。
// [返回] 无。
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，快照回填账号行。
func applySnapshotEntry(row *accountRow, entry quotaSnapshotEntry) {
	row.QuotaEnabled = entry.Enabled
	row.QuotaPeriodHours = entry.PeriodHours
	row.QuotaResetTime = entry.NextResetTime
	row.Models = entry.Pools
	row.QuotaFetchedAt = entry.FetchedAt
	row.QuotaSnapshotMissing = false
	applyQuotaTotals(row)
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
	row.QuotaFetchedAt = snapshot.FetchedAt.UTC().Format(time.RFC3339)
	row.QuotaSnapshotMissing = false
	applyQuotaTotals(row)
}
