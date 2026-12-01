// routing_contract_test.go 补上哨兵反证发现的测试缺口。
//
// 背景：safeguard_killer_sentinel.py 的 S8/S9 变异（改坏 FallbackOnRefusal 关闭
// 分支、改坏分组策略排序）跑完仍是全绿，说明这两条契约此前**没有任何测试覆盖**。
// 哨兵的价值正在于此：它不仅验证「修复点有测试」，还主动暴露「哪些逻辑其实没测」。
package main

import (
	"testing"
)

// TestResolveTargetGroupFallbackDisabled 锁定 FallbackOnRefusal 关闭时不再兜底成组。
//
// 语义：关闭 fallback_on_refusal 后，请求一个「不属于任何分组、也不是分组服务模型」
// 的模型名时，插件必须放弃接管（ok=false），让宿主按普通模型走；而不是偷偷把
// 它塞进第一个分组做拒答降级。
func TestResolveTargetGroupFallbackDisabled(t *testing.T) {
	cfg := groupConfig()
	cfg.Features.FallbackOnRefusal = false

	// 分组 id 本身仍应命中（那是显式请求分组，与 fallback 无关）。
	if _, ok := resolveTargetGroup(cfg, "uncensored-models", ""); !ok {
		t.Fatal("显式请求分组 id 必须命中，与 fallback 开关无关")
	}

	// 未配置的模型 + fallback 关闭 ⇒ 不接管。
	group, ok := resolveTargetGroup(cfg, "claude-opus-4-8", "")
	if ok {
		t.Fatalf("fallback 关闭时不得接管未配置模型，got group %+v", group)
	}
}

// TestResolveTargetGroupFallbackEnabled 锁定 FallbackOnRefusal 开启时兜底到首个分组。
func TestResolveTargetGroupFallbackEnabled(t *testing.T) {
	cfg := groupConfig()
	cfg.Features.FallbackOnRefusal = true

	group, ok := resolveTargetGroup(cfg, "claude-opus-4-8", "")
	if !ok {
		t.Fatal("fallback 开启时必须兜底接管 claude-opus-4-8")
	}
	if group.ID != "uncensored-models" {
		t.Fatalf("兜底分组 = %q, want uncensored-models", group.ID)
	}
}

// TestResolveTargetGroupEmptyGroups 锁定没有配置任何分组时不 panic 也不接管。
func TestResolveTargetGroupEmptyGroups(t *testing.T) {
	cfg := defaultPluginConfig()
	cfg.Groups = nil
	cfg.Features.FallbackOnRefusal = true
	if _, ok := resolveTargetGroup(cfg, "claude-opus-4-8", ""); ok {
		t.Fatal("没有分组时不得接管")
	}
}

// TestOrderByStrategyRandomIsPermutation 锁定 random 策略是排列且确实打乱。
//
// 原哨兵 S9 把 `switch strategy` 改成 `switch "order"` 后测试仍全绿，
// 说明此前没有用例真正区分两条分支。
func TestOrderByStrategyRandomIsPermutation(t *testing.T) {
	models := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	got := orderByStrategy(models, groupStrategyRandom)
	if len(got) != len(models) {
		t.Fatalf("random 结果长度 = %d, want %d", len(got), len(models))
	}
	seen := make(map[string]int, len(got))
	for _, m := range got {
		seen[m]++
	}
	for _, m := range models {
		if seen[m] != 1 {
			t.Fatalf("random 结果必须是原集合的排列，%q 出现 %d 次，got %v", m, seen[m], got)
		}
	}
	// 8 个元素有 40320 种排列，连续 20 次都等于原序的概率可忽略。
	identical := 0
	for i := 0; i < 20; i++ {
		candidate := orderByStrategy(models, groupStrategyRandom)
		same := true
		for j := range models {
			if candidate[j] != models[j] {
				same = false
				break
			}
		}
		if same {
			identical++
		}
	}
	if identical == 20 {
		t.Fatal("random 策略 20 次都保持原序，随机分支实际未生效")
	}
}

// TestOrderByStrategyOrderKeepsSequence 锁定 order 策略严格保持配置顺序。
func TestOrderByStrategyOrderKeepsSequence(t *testing.T) {
	models := []string{"first", "second", "third"}
	for _, strategy := range []string{"", groupStrategyOrder, "fallback", "priority", "ORDER"} {
		got := orderByStrategy(models, strategy)
		for i := range models {
			if got[i] != models[i] {
				t.Fatalf("strategy=%q 必须保持顺序，got %v", strategy, got)
			}
		}
	}
}

// TestOrderByStrategyDoesNotMutateInput 锁定排序不修改入参。
func TestOrderByStrategyDoesNotMutateInput(t *testing.T) {
	models := []string{"a", "b", "c", "d"}
	snapshot := append([]string(nil), models...)
	_ = orderByStrategy(models, groupStrategyRandom)
	for i := range snapshot {
		if models[i] != snapshot[i] {
			t.Fatalf("入参被修改：%v -> %v", snapshot, models)
		}
	}
}
