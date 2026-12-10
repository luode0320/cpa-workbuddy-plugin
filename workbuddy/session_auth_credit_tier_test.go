package main

import "testing"

// cacheTestCredits 写入一条积分缓存，供分档与分配用例构造候选余额。
// [参数] id：账号标识；remain：剩余积分。
// [返回] 无。
// 最近修改时间：2026-12-11；改动原因：新增，配合积分档位用例。
func cacheTestCredits(id string, remain int64) {
	accountCache.Store(id, &accountCacheEntry{credits: &creditsSummary{TotalRemain: remain, TotalSize: remain}})
}

// TestCreditAbundanceRank_Tiers 验证充裕度分档的边界值。
//
// 分档是 session 模式新会话分配的第一优先级，边界错一档就会把低额度号
// 误判成充裕档，等于本次修复失效，因此逐边界覆盖。
func TestCreditAbundanceRank_Tiers(t *testing.T) {
	// 固定基线阈值，避免其他用例改动全局配置后污染分档断言。
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	cases := []struct {
		name   string
		id     string
		remain int64
		cached bool
		want   int
	}{
		{name: "unknown_not_cached", id: "wb-rank-unknown", remain: -1, cached: false, want: 3},
		{name: "high_exact_boundary", id: "wb-rank-high", remain: defaultCreditAbundanceHigh, cached: true, want: 0},
		{name: "high_above", id: "wb-rank-high2", remain: 5300, cached: true, want: 0},
		{name: "medium_exact_boundary", id: "wb-rank-mid", remain: defaultCreditAbundanceMedium, cached: true, want: 1},
		{name: "medium_just_below_high", id: "wb-rank-mid2", remain: defaultCreditAbundanceHigh - 1, cached: true, want: 1},
		{name: "low_just_below_medium", id: "wb-rank-low", remain: defaultCreditAbundanceMedium - 1, cached: true, want: 2},
		{name: "zero", id: "wb-rank-zero", remain: 0, cached: true, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cached {
				cacheTestCredits(tc.id, tc.remain)
				t.Cleanup(func() { accountCache.Delete(tc.id) })
			}
			if got := creditAbundanceRank(tc.id); got != tc.want {
				t.Fatalf("creditAbundanceRank(remain=%d) = %d, want %d", tc.remain, got, tc.want)
			}
		})
	}
}

// TestCreditAbundanceRank_Configurable 验证阈值可通过 configure 覆盖且立即生效。
func TestCreditAbundanceRank_Configurable(t *testing.T) {
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)

	id := "wb-rank-config"
	cacheTestCredits(id, 100)
	t.Cleanup(func() { accountCache.Delete(id) })

	if got := creditAbundanceRank(id); got != 0 {
		t.Fatalf("default thresholds: rank(100) = %d, want 0", got)
	}

	// 把充裕线抬到 150：同一个 100 余量应降到中等档。
	restore2 := setCreditAbundanceThresholds(150, defaultCreditAbundanceMedium)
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

// TestPickSessionAuth_HighCreditTierLeads 覆盖高积分优先：低额度号即使完全空闲
// 也必须让位给充裕档账号。
//
// 回归点：修正前新分配只看「未绑定账号数」，低额度号只要没被绑定就会被优先选中。
func TestPickSessionAuth_HighCreditTierLeads(t *testing.T) {
	resetSessionRouting(t)
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	small, large := "wb-small-credit", "wb-large-credit"
	cacheTestCredits(small, 5)
	cacheTestCredits(large, 3000)
	t.Cleanup(func() {
		accountCache.Delete(small)
		accountCache.Delete(large)
	})

	// 低额度号故意排在前面：旧逻辑会选中它。
	cands := []activeAuthCandidate{{ID: small}, {ID: large}}
	if got := pickSessionAuth("session-tier", cands); got != large {
		t.Fatalf("picked %q, want %q (abundant tier must lead)", got, large)
	}
}

// TestPickSessionAuth_AllTiersSpreadWithinTier 覆盖同档内平摊：两个充裕档账号
// 应当各分到一个会话，而不是全部堆到排在最前的那一个。
func TestPickSessionAuth_AllTiersSpreadWithinTier(t *testing.T) {
	resetSessionRouting(t)
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	a, b, low := "wb-tier-a", "wb-tier-b", "wb-tier-low"
	cacheTestCredits(a, 200)
	cacheTestCredits(b, 300)
	cacheTestCredits(low, 1)
	t.Cleanup(func() {
		accountCache.Delete(a)
		accountCache.Delete(b)
		accountCache.Delete(low)
	})
	cands := []activeAuthCandidate{{ID: low}, {ID: a}, {ID: b}}
	first := pickSessionAuth("tier-c1", cands)
	second := pickSessionAuth("tier-c2", cands)
	if first == low || second == low {
		t.Fatalf("overflow tier must not be chosen while abundant tier is available: %q / %q", first, second)
	}
	if first == second {
		t.Fatalf("two conversations should spread inside the tier, both got %q", first)
	}
}

// TestPickSessionAuth_FallsBackToLowerTierWhenHighBound 覆盖全档满载退化：
// 充裕档账号都已被绑定后，新会话应退到下一档，而不是返回空。
func TestPickSessionAuth_FallsBackToLowerTierWhenHighBound(t *testing.T) {
	resetSessionRouting(t)
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	// mid 取 35 分：落在中等档（30~69）且高于硬禁用线（默认 20），因此可路由，
	// 才可能作为「充裕档占满后的溢出档」被选中。
	high, mid := "wb-fb-high", "wb-fb-mid"
	cacheTestCredits(high, 500)
	cacheTestCredits(mid, 35)
	t.Cleanup(func() {
		accountCache.Delete(high)
		accountCache.Delete(mid)
	})
	cands := []activeAuthCandidate{{ID: high}, {ID: mid}}
	if got := pickSessionAuth("fb-c1", cands); got != high {
		t.Fatalf("first pick should take abundant tier, got %q", got)
	}
	// 充裕档已被占满：新会话只能落到中等档。
	if got := pickSessionAuth("fb-c2", cands); got != mid {
		t.Fatalf("second pick should overflow to medium tier, got %q", got)
	}
}

// TestPickSessionAuth_StickyIgnoresTierChange 覆盖粘性命中不变：会话已绑定的账号
// 即使后来积分档位低于别的账号，也必须继续粘住，不能被分档抢走。
func TestPickSessionAuth_StickyIgnoresTierChange(t *testing.T) {
	resetSessionRouting(t)
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	// low 取 25 分：高于硬禁用线（默认 20）所以可路由，但低于中等档下限（30），
	// 属于偏低档——用于验证粘性不会被更高的积分档抢走。
	low, high := "wb-sticky-low", "wb-sticky-high"
	cacheTestCredits(low, 25)
	cacheTestCredits(high, 800)
	t.Cleanup(func() {
		accountCache.Delete(low)
		accountCache.Delete(high)
	})

	// 首次分配时 low 是唯一候选，绑定到它。
	if got := pickSessionAuth("sticky-c", []activeAuthCandidate{{ID: low}}); got != low {
		t.Fatalf("first pick should bind %q, got %q", low, got)
	}
	// 充裕档账号出现后，同一会话仍须粘在原账号上。
	if got := pickSessionAuth("sticky-c", []activeAuthCandidate{{ID: low}, {ID: high}}); got != low {
		t.Fatalf("sticky session must stay on %q, got %q", low, got)
	}
}

// TestPicker_AllTiersSaturatedDegradesToRoundRobin 覆盖全档满载退化：所有账号
// 都已被绑定且没有更高档位可用时，分配仍必须给出账号而不是空。
func TestPicker_AllTiersSaturatedDegradesToRoundRobin(t *testing.T) {
	resetSessionRouting(t)
	restore := setCreditAbundanceThresholds(defaultCreditAbundanceHigh, defaultCreditAbundanceMedium)
	t.Cleanup(restore)
	a, b := "wb-sat-a", "wb-sat-b"
	cacheTestCredits(a, 400)
	cacheTestCredits(b, 400)
	t.Cleanup(func() {
		accountCache.Delete(a)
		accountCache.Delete(b)
	})
	cands := []activeAuthCandidate{{ID: a}, {ID: b}}
	got := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		id := pickSessionAuth("sat-"+string(rune('a'+i)), cands)
		if id == "" {
			t.Fatalf("pick %d returned empty, all accounts saturated should still assign", i)
		}
		got = append(got, id)
	}
	if got[0] == got[1] {
		t.Fatalf("saturated pool should still spread, first two both %q", got[0])
	}
}