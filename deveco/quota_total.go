package main

// quota_total.go 汇总账号级「总余额」。
//
// 口径：按账号去重后的真实配额池求和，单位 tokens。
//
// 最近修改时间：2026-12-13 22:45:00；改动原因：新增，总余额汇总。
// 最近修改时间：2026-12-13 22:45:00；改动原因：新增，总余额汇总。

// quotaTotalSummary 是总余额汇总结果。
type quotaTotalSummary struct {
	// Remaining 是已知余额合计；没有任何已知余额时为 nil（面板显示「—」）。
	Remaining *float64 `json:"remaining"`
	// KnownCount 是参与合计的账号数。
	KnownCount int `json:"known_count"`
	// UnknownCount 是余额未知、未参与合计的账号数。
	UnknownCount int `json:"unknown_count"`
	// DisabledCount 是已禁用账号数，余额不计入合计。
	DisabledCount int `json:"disabled_count"`
}

// accountQuotaRemaining 返回单账号的余额合计。
//
// 一个账号可能有多个真实配额池，池之间额度独立，按池累加。
// 余额为 0 时返回 ok=true，区别于余额未知。
//
// [参数] row 账号行。
// [返回] 余额合计；ok 为 false 表示余额未知。
// 最近修改时间：2026-12-14 00:10:00；改动原因：修正，零余额不再被当作未知。
func accountQuotaRemaining(row accountRow) (float64, bool) {
	if len(row.Models) == 0 {
		return 0, false
	}
	total := 0.0
	for _, pool := range row.Models {
		if pool.Remaining <= 0 {
			continue
		}
		total += pool.Remaining
	}
	return total, true
}

// accountQuotaAmount 返回单账号配额池的总量合计。
//
// [参数] row 账号行。
// [返回] 总量合计，单位 tokens。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，账号级总量换算。
func accountQuotaAmount(row accountRow) float64 {
	total := 0.0
	for _, pool := range row.Models {
		if pool.Total <= 0 {
			continue
		}
		total += pool.Total
	}
	return total
}

// accountQuotaUsed 返回单账号配额池的已用量合计。
//
// [参数] row 账号行。
// [返回] 已用量合计，单位 tokens。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，账号级已用量换算。
func accountQuotaUsed(row accountRow) float64 {
	total := 0.0
	for _, pool := range row.Models {
		if pool.Used <= 0 {
			continue
		}
		total += pool.Used
	}
	return total
}

// sumAccountQuota 汇总全部账号的总余额。
//
// 已禁用账号与余额未知的账号不计入合计。
//
// [参数] rows 账号行。
// [返回] quotaTotalSummary：汇总结果。
// 最近修改时间：2026-12-13 22:45:00；改动原因：新增，总余额汇总。
func sumAccountQuota(rows []accountRow) quotaTotalSummary {
	summary := quotaTotalSummary{}
	total := 0.0
	for _, row := range rows {
		if row.Disabled {
			summary.DisabledCount++
			continue
		}
		value, ok := accountQuotaRemaining(row)
		if !ok {
			summary.UnknownCount++
			continue
		}
		total += value
		summary.KnownCount++
	}
	if summary.KnownCount > 0 {
		rounded := float64(int64(total*1000+0.5)) / 1000
		summary.Remaining = &rounded
	}
	return summary
}
