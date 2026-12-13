package main

import (
	"fmt"
	"sort"
	"strconv"
)

// quotaPool 是一份共享的账号级配额池。
//
// 上游把同一个额度池挂在多个模型名下：2026-12-13 生产实测 queryUsageQuota
// 返回 25 个键，但它们的 total/used/remaining 完全相同，userMonthly 与
// userWeekly 又都是 enabled=false，只有 userHourly 生效。
// 也就是说这 25 个键是同一个 24 小时池的命名变体，不是 25 份独立额度。
//
// 按用量签名分组后，每组只代表一份真实额度池；
// 组内其余模型名是同池的别名，合并进 Aliases 供面板折叠展示。
type quotaPool struct {
	// Name 是该池的代表名，取组内字典序最小的模型名。
	Name string `json:"name"`
	// Total 是池的总量。
	Total float64 `json:"total"`
	// Used 是池的已用量。
	Used float64 `json:"used"`
	// Remaining 是池的剩余量。
	Remaining float64 `json:"remaining"`
	// Aliases 是同池的其它模型名，按字典序排列。
	Aliases []string `json:"aliases,omitempty"`
}

// quotaUsageSignature 是用量的分组签名。
//
// 三个数值全部按位格式化再拼接，避免浮点格式化差异把同一个池拆成多组。
func quotaUsageSignature(usage quotaModelUsage) string {
	return strconv.FormatFloat(usage.Total, 'f', 6, 64) + "|" +
		strconv.FormatFloat(usage.Used, 'f', 6, 64) + "|" +
		strconv.FormatFloat(usage.Remaining, 'f', 6, 64)
}

// foldQuotaUsage 把上游的模型用量折叠成真实配额池。
//
// 同签名的条目合并成一个池，代表名取字典序最小的模型名，其余作为别名。
// 取值不同的条目各自成组，真实的独立配额池不会被误合并。
//
// [参数] models 上游返回的模型用量。
// [返回] []quotaPool：按代表名排序的配额池列表。
// 最近修改时间：2026-12-13 15:10:00；改动原因：新增配额池折叠，消除面板重复条目。
func foldQuotaUsage(models []quotaModelUsage) []quotaPool {
	if len(models) == 0 {
		return nil
	}
	groups := make(map[string][]quotaModelUsage, len(models))
	for _, usage := range models {
		sig := quotaUsageSignature(usage)
		groups[sig] = append(groups[sig], usage)
	}
	pools := make([]quotaPool, 0, len(groups))
	for _, members := range groups {
		pools = append(pools, buildQuotaPool(members))
	}
	sort.Slice(pools, func(i, j int) bool { return pools[i].Name < pools[j].Name })
	return pools
}

// buildQuotaPool 把同签名的模型用量合成一个配额池。
//
// [参数] members 同签名的模型用量。
// [返回] quotaPool：合并后的配额池。
// 最近修改时间：2026-12-13 15:10:00；改动原因：新增配额池合并。
func buildQuotaPool(members []quotaModelUsage) quotaPool {
	names := make([]string, 0, len(members))
	for _, usage := range members {
		names = append(names, usage.Name)
	}
	sort.Strings(names)
	first := members[0]
	return quotaPool{
		Name:      names[0],
		Total:     first.Total,
		Used:      first.Used,
		Remaining: first.Remaining,
		Aliases:   names[1:],
	}
}

// quotaPoolUsage 把配额池还原成一条模型用量，数值取池的共享值。
//
// [参数] pool 配额池。
// [返回] quotaModelUsage：代表该池的用量条目。
// 最近修改时间：2026-12-13 15:10:00；改动原因：新增配额池还原，供宿主配额契约使用。
func quotaPoolUsage(pool quotaPool) quotaModelUsage {
	return quotaModelUsage{
		Name:      pool.Name,
		Total:     pool.Total,
		Used:      pool.Used,
		Remaining: pool.Remaining,
	}
}

// quotaPoolLabel 生成配额池的展示名。
//
// 代表名后面带上别名数量，让用户一眼看出这条额度被多少个模型名共用。
//
// [参数] pool 配额池。
// [返回] string：展示名。
// 最近修改时间：2026-12-13 15:10:00；改动原因：新增配额池展示名。
func quotaPoolLabel(pool quotaPool) string {
	if len(pool.Aliases) == 0 {
		return pool.Name
	}
	return fmt.Sprintf("%s（与 %d 个模型名共用）", pool.Name, len(pool.Aliases))
}
