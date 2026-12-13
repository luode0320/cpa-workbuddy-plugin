package main

import (
	"testing"
)

// 配额池折叠（2026-12-13）。
//
// 判据：上游把同一个账号级额度池挂在多个模型名下，面板不得把它们
// 渲染成多条重复条目；取值真正不同的池不能被误合并。

// upstreamQuotaKeys 是 2026-12-13 生产实测 queryUsageQuota 返回的 25 个键。
//
// 它们的 total/used/remaining 完全相同，属于同一个 24 小时额度池的命名变体。
var upstreamQuotaKeys = []string{
	"Qwen3-Coder-480B-A35B-Instruct",
	"ux_trunction_check",
	"glm-5.3-clone",
	"deepseek-v3.2-Vfi8oh",
	"Kimi-K2",
	"Qwen3d5_397B_A17B_w8a8_mtp",
	"glm-5",
	"Qwen3_5_397B_A17B_w8a8_single",
	"Qwen3_5_122B_A10B_w8a8_mtp-1.0.0",
	"openpangu",
	"Qwen3_VL_235B_A22B_Instruct",
	"DeepSeek_4_1_Flash",
	"glm-5.2",
	"glm-5.3",
	"FlowEditor",
	"Qwen3-235B-A22B",
	"deepseek-v3.2",
	"Qwen2.5-VL-72B",
	"deepseek-v4-flash",
	"deepseek-v4.1-flash",
	"Qwen3d5_397B_A17B",
	"GLM-5.3",
	"DeepSeek-V4.1-Flash-1017",
	"deepseek-v4.1-flash-1017",
	"kimi-k2.6-kyVN2I",
}

// TestFoldQuotaUsageCollapsesSharedPool 验证同额度池被折叠成一条。
//
// 生产实测 25 个键共享同一份额度，逐条渲染会让用户以为有 25 份配额。
func TestFoldQuotaUsageCollapsesSharedPool(t *testing.T) {
	models := make([]quotaModelUsage, 0, len(upstreamQuotaKeys))
	for _, key := range upstreamQuotaKeys {
		models = append(models, quotaModelUsage{
			Name:      key,
			Total:     100000000,
			Used:      282,
			Remaining: 99999718,
		})
	}
	pools := foldQuotaUsage(models)
	if len(pools) != 1 {
		t.Fatalf("pools = %d, want 1: %+v", len(pools), pools)
	}
	pool := pools[0]
	if pool.Total != 100000000 || pool.Used != 282 || pool.Remaining != 99999718 {
		t.Errorf("pool values = %+v, want the shared upstream numbers", pool)
	}
	if len(pool.Aliases) != len(upstreamQuotaKeys)-1 {
		t.Errorf("aliases = %d, want %d", len(pool.Aliases), len(upstreamQuotaKeys)-1)
	}
	if pool.Name != "DeepSeek-V4.1-Flash-1017" {
		t.Errorf("representative = %q, want the lexicographically smallest key", pool.Name)
	}
}

// TestFoldQuotaUsageKeepsDistinctPools 验证取值不同的池不会被误合并。
//
// 两个额度池恰好同值时才可能共用分组，取值不同必须各自成组。
func TestFoldQuotaUsageKeepsDistinctPools(t *testing.T) {
	models := []quotaModelUsage{
		{Name: "M-A", Total: 100, Used: 10, Remaining: 90},
		{Name: "M-B", Total: 100, Used: 20, Remaining: 80},
		{Name: "M-C", Total: 100, Used: 10, Remaining: 90},
	}
	pools := foldQuotaUsage(models)
	if len(pools) != 2 {
		t.Fatalf("pools = %d, want 2: %+v", len(pools), pools)
	}
	if pools[0].Name != "M-A" || pools[1].Name != "M-B" {
		t.Errorf("pools = %+v, want M-A then M-B", pools)
	}
	if len(pools[0].Aliases) != 1 || pools[0].Aliases[0] != "M-C" {
		t.Errorf("aliases = %v, want [M-C]", pools[0].Aliases)
	}
}

// TestFoldQuotaUsageOrdersPools 验证输出顺序稳定。
func TestFoldQuotaUsageOrdersPools(t *testing.T) {
	models := []quotaModelUsage{
		{Name: "Z-Model", Total: 10, Used: 1, Remaining: 9},
		{Name: "A-Model", Total: 20, Used: 2, Remaining: 18},
	}
	pools := foldQuotaUsage(models)
	if len(pools) != 2 {
		t.Fatalf("pools = %d, want 2", len(pools))
	}
	if pools[0].Name != "A-Model" || pools[1].Name != "Z-Model" {
		t.Errorf("order = %s, %s, want A-Model then Z-Model", pools[0].Name, pools[1].Name)
	}
}

// TestFoldQuotaUsageEmpty 验证空输入不产出空池。
func TestFoldQuotaUsageEmpty(t *testing.T) {
	if pools := foldQuotaUsage(nil); pools != nil {
		t.Errorf("pools = %+v, want nil", pools)
	}
}

// TestQuotaPoolLabel 验证展示名带出共用模型名数量。
func TestQuotaPoolLabel(t *testing.T) {
	single := quotaPool{Name: "M-A"}
	if got := quotaPoolLabel(single); got != "M-A" {
		t.Errorf("label = %q, want M-A", got)
	}
	shared := quotaPool{Name: "M-A", Aliases: []string{"M-B", "M-C"}}
	if got := quotaPoolLabel(shared); got != "M-A（与 2 个模型名共用）" {
		t.Errorf("label = %q, want the shared hint", got)
	}
}

// TestQuotaResponseUsesFoldedPools 验证宿主配额契约按池输出。
//
// 宿主配额界面直接渲染 Buckets，折叠漏在这里会继续出现重复行。
func TestQuotaResponseUsesFoldedPools(t *testing.T) {
	snapshot := &quotaSnapshot{
		Enabled:       true,
		PeriodHours:   24,
		NextResetTime: "2026-12-14 00:00:00",
		Models:        foldQuotaUsage(sharedPoolModels()),
	}
	resp := quotaResponse(snapshot)
	if len(resp.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(resp.Groups))
	}
	if len(resp.Groups[0].Buckets) != 1 {
		t.Fatalf("buckets = %d, want 1: %+v", len(resp.Groups[0].Buckets), resp.Groups[0].Buckets)
	}
	if len(resp.Summary) != 1 {
		t.Fatalf("summary = %d, want 1: %+v", len(resp.Summary), resp.Summary)
	}
	bucket := resp.Groups[0].Buckets[0]
	if bucket.Window != "24h" {
		t.Errorf("window = %q, want 24h", bucket.Window)
	}
	if bucket.RemainingFraction <= 0.99 || bucket.RemainingFraction > 1 {
		t.Errorf("remainingFraction = %v, want ~1", bucket.RemainingFraction)
	}
}

// sharedPoolModels 造一份共享额度池的模型用量。
func sharedPoolModels() []quotaModelUsage {
	models := make([]quotaModelUsage, 0, len(upstreamQuotaKeys))
	for _, key := range upstreamQuotaKeys {
		models = append(models, quotaModelUsage{
			Name:      key,
			Total:     100000000,
			Used:      282,
			Remaining: 99999718,
		})
	}
	return models
}
