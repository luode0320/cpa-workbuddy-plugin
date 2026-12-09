package main

import "testing"

// TestCreditAbundanceRank_Tiers 验证充裕度分档的边界值。
//
// 分档是 session 模式新会话分配的第一优先级，边界错一档就会把低额度号
// 误判成充裕档，等于本次修复失效，因此逐边界覆盖。
func TestCreditAbundanceRank_Tiers(t *testing.T) {
	// 固定基线阈值，避免其他用例改动全局配置后污染分档断言。
	restore := setCreditAbundanceThresholds(70, 30)
	t.Cleanup(restore)
	cases := []struct {
		name   string
		id     string
		remain int64
		cached bool
		want   int
	}{
		{name: "unknown_not_cached", id: "tr-rank-unknown", remain: -1, cached: false, want: 3},
		{name: "high_exact_boundary", id: "tr-rank-high", remain: creditAbundanceHighThreshold, cached: true, want: 0},
		{name: "high_above", id: "tr-rank-high2", remain: 5300, cached: true, want: 0},
		{name: "medium_exact_boundary", id: "tr-rank-mid", remain: creditAbundanceMediumThreshold, cached: true, want: 1},
		{name: "medium_just_below_high", id: "tr-rank-mid2", remain: creditAbundanceHighThreshold - 1, cached: true, want: 1},
		{name: "low_just_below_medium", id: "tr-rank-low", remain: creditAbundanceMediumThreshold - 1, cached: true, want: 2},
		{name: "zero", id: "tr-rank-zero", remain: 0, cached: true, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cached {
				cacheCredits(tc.id, &traeCredits{TotalRemain: tc.remain})
				t.Cleanup(func() { accountCache.Delete(tc.id) })
			}
			if got := creditAbundanceRank(tc.id); got != tc.want {
				t.Fatalf("creditAbundanceRank(remain=%d) = %d, want %d", tc.remain, got, tc.want)
			}
		})
	}
}

// TestCreditAbundanceRank_Configurable 验证阈值可通过配置调整，且调整后立即生效。
//
// Trae 的日额度不是固定值（签到规则或套餐变化都会改变），阈值写死会导致某个
// 时期全池同档、分档静默失效——2026-12-10 用累计额度阈值 2000/500 就是这样。
func TestCreditAbundanceRank_Configurable(t *testing.T) {
	restore := setCreditAbundanceThresholds(70, 30)
	t.Cleanup(restore)

	id := "tr-rank-config"
	cacheCredits(id, &traeCredits{TotalRemain: 100})
	t.Cleanup(func() { accountCache.Delete(id) })

	if got := creditAbundanceRank(id); got != 0 {
		t.Fatalf("default thresholds: rank(100) = %d, want 0", got)
	}

	// 把充裕线抬到 150：同一个 100 余量应降到中等档。
	restore2 := setCreditAbundanceThresholds(150, 30)
	if got := creditAbundanceRank(id); got != 1 {
		t.Fatalf("raised high threshold: rank(100) = %d, want 1", got)
	}
	restore2()

	// 负数按 0 处理，不应把阈值留在负值区间。
	restore3 := setCreditAbundanceThresholds(-5, -5)
	high, medium := loadedCreditAbundanceThresholds()
	if high != 0 || medium != 0 {
		t.Fatalf("negative thresholds must clamp to 0, got high=%d medium=%d", high, medium)
	}
	restore3()
}

//
// 回归点：修正前 usable 顺序第一个就胜出（低额度号排在前面时会被优先选中），
// 修正后必须由充裕档接管，即使它排在候选列表后面且完全空闲。
func TestPickSessionAuth_AbundantTierLeads(t *testing.T) {
	resetSessionRouting(t)
	small, large := "tr-small-credit", "tr-large-credit"
	cacheCredits(small, &traeCredits{TotalRemain: 20})
	cacheCredits(large, &traeCredits{TotalRemain: 3000})
	t.Cleanup(func() {
		accountCache.Delete(small)
		accountCache.Delete(large)
	})

	// 低额度号故意排在前面：旧逻辑会选中它。
	cands := []activeAuthCandidate{{ID: small}, {ID: large}}
	if got := pickSessionAuth("session-abundant", cands); got != large {
		t.Fatalf("picked %q, want %q (abundant tier must lead)", got, large)
	}
}

// TestPickSessionAuth_LowTierTakesOverflowOnlyWhenAbundantSaturated 验证低积分号
// 是「溢出档」而不是「永久次等」：充裕档未满载时不选它，整档占满软上限后才承接。
func TestPickSessionAuth_LowTierTakesOverflowOnlyWhenAbundantSaturated(t *testing.T) {
	resetSessionRouting(t)
	large, small := "tr-large-cap", "tr-small-cap"
	cacheCredits(large, &traeCredits{TotalRemain: 3000})
	cacheCredits(small, &traeCredits{TotalRemain: 20})
	t.Cleanup(func() {
		accountCache.Delete(large)
		accountCache.Delete(small)
	})

	cands := []activeAuthCandidate{{ID: small}, {ID: large}}

	// 1) 充裕档完全空闲：选充裕档。
	if got := pickSessionAuth("session-overflow-1", cands); got != large {
		t.Fatalf("idle abundant: picked %q, want %q", got, large)
	}

	// 2) 把充裕档堆到软上限：它已满载，必须降档给偏低账号承接。
	releases := make([]func(), 0, sessionAccountInflightSoftCap)
	for i := 0; i < sessionAccountInflightSoftCap; i++ {
		releases = append(releases, accountLoadAcquire(large))
	}
	t.Cleanup(func() {
		for _, r := range releases {
			r()
		}
	})
	if got := pickSessionAuth("session-overflow-2", cands); got != small {
		t.Fatalf("abundant saturated: picked %q, want %q", got, small)
	}
}

// TestPickSessionAuth_AllSaturatedFallsBackToLoad 验证全体满载时不按积分档位硬分，
// 退化为纯负载比较（与修正前行为一致），避免把请求继续堆给高积分号。
func TestPickSessionAuth_AllSaturatedFallsBackToLoad(t *testing.T) {
	resetSessionRouting(t)
	large, small := "tr-large-full", "tr-small-full"
	cacheCredits(large, &traeCredits{TotalRemain: 3000})
	cacheCredits(small, &traeCredits{TotalRemain: 20})
	t.Cleanup(func() {
		accountCache.Delete(large)
		accountCache.Delete(small)
	})

	releases := make([]func(), 0, sessionAccountInflightSoftCap*3)
	for i := 0; i < sessionAccountInflightSoftCap+2; i++ {
		releases = append(releases, accountLoadAcquire(large))
	}
	for i := 0; i < sessionAccountInflightSoftCap; i++ {
		releases = append(releases, accountLoadAcquire(small))
	}
	t.Cleanup(func() {
		for _, r := range releases {
			r()
		}
	})

	// 两个号都超过软上限，small 更闲；退化逻辑应选更闲的 small。
	cands := []activeAuthCandidate{{ID: large}, {ID: small}}
	if got := pickSessionAuth("session-full", cands); got != small {
		t.Fatalf("picked %q, want %q (all saturated must fall back to load)", got, small)
	}
}
