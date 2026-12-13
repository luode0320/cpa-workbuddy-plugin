package main

// quota_totals_apply.go 把配额池换算成账号级汇总数值。
//
// 账号卡片只出账号级合计数值，不出上游的模型名与别名。
//
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，账号级汇总换算。

// applyQuotaTotals 把账号行的配额池换算成账号级汇总数值。
//
// 余额未知（没有配额池）时只标记缺失，保留原有数值不变。
//
// [参数] row 账号行。
// [返回] 无。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，账号级汇总换算。
func applyQuotaTotals(row *accountRow) {
	if row == nil {
		return
	}
	remaining, ok := accountQuotaRemaining(*row)
	if !ok {
		row.QuotaRemaining = nil
		row.QuotaAmount = 0
		row.QuotaUsed = 0
		return
	}
	row.QuotaRemaining = &remaining
	row.QuotaAmount = accountQuotaAmount(*row)
	row.QuotaUsed = accountQuotaUsed(*row)
}
