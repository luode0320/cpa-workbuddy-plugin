// models_negative_cache_test.go 覆盖周期 P1：模型发现失败负缓存（workbuddy 形态）。
//
// 与 qoder 系同一防风暴不变量：全量失败后开窗口，窗口内入口不再向上游发起
// 注定失败的请求；成功即清除窗口。
//
// ⚠️ 2026-12-03 语义变更（生产事故修复）：
//   负缓存与模型缓存均改为**按账号分片**。原实现是全局单例，一个账号 token
//   过期（上游 401）会让全池账号一起放弃发现；宿主在 model.for_auth 收到空
//   列表后注销该账号登记的全部模型，最终 /v1/models 里模型整体消失，客户端
//   报 "unknown provider for model deepseek-v4.1-flash"。
//
//   同时新增 stale-while-error 兜底：发现失败时回退该账号上一次成功的列表，
//   绝不返回空列表。
package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// withFakeCallModelsAPI 替换 callModelsAPIFn 并在用例结束后恢复。
// [参数] fn：注入的假上游实现（workbuddy 形态：入参为 accessToken）
func withFakeCallModelsAPI(t *testing.T, fn func(string) ([]pluginapi.ModelInfo, error)) {
	t.Helper()
	old := callModelsAPIFn
	callModelsAPIFn = fn
	t.Cleanup(func() { callModelsAPIFn = old })
}

// resetDynamicFailCache 清空负缓存时间戳，避免用例间串扰。
func resetDynamicFailCache() {
	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount = nil
	dynamicModelsFails.Unlock()
}

// TestNegativeCache_WindowBlocksRescan 验证「失败后窗口内不再重扫」。
// 变异对照：删除 fetchDynamicModelsFromStorage 的窗口检查 → 第二次调用
// 仍会打到假上游 → calls==2 → 本用例 FAIL。
func TestNegativeCache_WindowBlocksRescan(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf(`upstream 403: {"code":"101","message":"Signature invalid"}`)
	})

	storage := []byte(`{"accessToken":"wb-neg-1"}`)
	if got := fetchDynamicModelsFromStorage("acct-neg-1", storage); got != nil {
		t.Fatalf("首轮应失败返回 nil，got %d 个模型", len(got))
	}
	if calls != 1 {
		t.Fatalf("首轮应调用上游 1 次，got %d", calls)
	}

	// 下一个账号的 model.for_auth 事件：必须命中窗口，不再打上游。
	if got := fetchDynamicModelsFromStorage("acct-neg-1", []byte(`{"accessToken":"wb-neg-2"}`)); got != nil {
		t.Fatalf("窗口内应直接返回 nil，got %d 个模型", len(got))
	}
	if calls != 1 {
		t.Fatalf("窗口内不应重扫上游，calls = %d, want 1", calls)
	}
}

// TestNegativeCache_WindowExpires 验证窗口到期后恢复探测能力。
// 变异对照：把窗口判断改成恒真 → 过期后仍拦截 → 本用例 FAIL。
func TestNegativeCache_WindowExpires(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 403")
	})

	fetchDynamicModelsFromStorage("acct-neg-expire", []byte(`{"accessToken":"wb-neg-expire"}`))
	if calls != 1 {
		t.Fatalf("首轮应调用 1 次，got %d", calls)
	}

	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount["acct-neg-expire"] = time.Now().Add(-dynamicModelsFailCacheTTL - time.Minute)
	dynamicModelsFails.Unlock()

	fetchDynamicModelsFromStorage("acct-neg-expire", []byte(`{"accessToken":"wb-neg-expire"}`))
	if calls != 2 {
		t.Fatalf("窗口过期后应恢复探测，calls = %d, want 2", calls)
	}
}

// TestNegativeCache_SuccessClearsWindow 验证成功发现即清除负缓存。
// 变异对照：storeDynamicModels 不清失败记录 → 成功后的下一轮被误拦 → FAIL。
func TestNegativeCache_SuccessClearsWindow(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	var failNext bool
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		if failNext {
			return nil, fmt.Errorf("upstream 403")
		}
		return []pluginapi.ModelInfo{{ID: "m-ok", Name: "m-ok"}}, nil
	})

	failNext = true
	fetchDynamicModelsFromStorage("acct-neg-clear", []byte(`{"accessToken":"wb-neg-clear"}`))
	if calls != 1 {
		t.Fatalf("失败轮应调用 1 次，got %d", calls)
	}

	// 模拟窗口过期后恢复并成功
	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount["acct-neg-clear"] = time.Now().Add(-dynamicModelsFailCacheTTL - time.Minute)
	dynamicModelsFails.Unlock()
	failNext = false
	if got := fetchDynamicModelsFromStorage("acct-neg-clear", []byte(`{"accessToken":"wb-neg-clear"}`)); len(got) != 1 {
		t.Fatalf("成功轮应返回 1 个模型，got %d", len(got))
	}
	dynamicModelsFails.RLock()
	failed := dynamicModelsFails.byAccount["acct-neg-clear"]
	dynamicModelsFails.RUnlock()
	if !failed.IsZero() {
		t.Fatalf("成功后应清除负缓存，failedAt = %v", failed)
	}

	// 清除后再次失败要能重新开窗口。先清空正向缓存：成功后的模型列表本身
	// 有效，cachedDynamicModels 会直接命中并短路整条链路（生产正确行为）。
	clearAllDynamicModelsCache()
	failNext = true
	fetchDynamicModelsFromStorage("acct-neg-clear2", []byte(`{"accessToken":"wb-neg-clear2"}`))
	dynamicModelsFails.RLock()
	_, failed2 := dynamicModelsFails.byAccount["acct-neg-clear2"]
	dynamicModelsFails.RUnlock()
	if !failed2 {
		t.Fatal("二次失败必须重新开启负缓存窗口")
	}
}

// TestNegativeCache_FailureIsolatedPerAccount 验证「一个账号失败不牵连其它账号」。
//
// 变异对照：把负缓存改回全局单例 → 账号 A 失败后账号 B 也被拦截 → 本用例 FAIL。
// 这是 2026-12-03 生产事故的核心不变量：单账号 token 过期不得让全池放弃发现。
func TestNegativeCache_FailureIsolatedPerAccount(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 401")
	})

	// 账号 A 失败，开启 A 的负缓存窗口。
	fetchDynamicModelsFromStorage("acct-A", []byte(`{"accessToken":"tok-A"}`))
	if calls != 1 {
		t.Fatalf("账号 A 首轮应调用 1 次，got %d", calls)
	}
	if !inDynamicModelsFailWindow("acct-A") {
		t.Fatal("账号 A 应处于负缓存窗口内")
	}
	// 账号 B 未失败，不应被 A 的失败牵连。
	if inDynamicModelsFailWindow("acct-B") {
		t.Fatal("账号 B 不应受账号 A 失败影响")
	}
	// 账号 B 仍应能真正发起上游请求。
	fetchDynamicModelsFromStorage("acct-B", []byte(`{"accessToken":"tok-B"}`))
	if calls != 2 {
		t.Fatalf("账号 B 应独立发起上游请求，calls = %d, want 2", calls)
	}
}

// TestStaleFallback_DiscoveryFailureKeepsLastSuccess 验证「发现失败回退上次成功列表」。
//
// 这是事故修复的核心断言：宿主在 model.for_auth 拿到空列表时会注销该账号
// 登记的全部模型（sdk/cliproxy/service_models.go 的 unregisterModelsForAuthFenced），
// 表现为 /v1/models 里模型整体消失。动态发现失败必须回退到上一次成功的列表。
//
// 变异对照：把 fetchDynamicModelsFromStorage 的失败分支改回 return nil →
// 本用例 FAIL。
func TestStaleFallback_DiscoveryFailureKeepsLastSuccess(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	failNext := false
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		if failNext {
			return nil, fmt.Errorf("upstream 401")
		}
		return []pluginapi.ModelInfo{{ID: "deepseek-v4.1-flash", Name: "deepseek-v4.1-flash"}}, nil
	})

	// 首轮成功，写入该账号的模型缓存。
	got := fetchDynamicModelsFromStorage("acct-stale", []byte(`{"accessToken":"tok-1"}`))
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("首轮应返回 1 个模型 deepseek-v4.1-flash，got %+v", got)
	}

	// 第二轮上游失败：必须回退到上次成功的列表，而不是返回空。
	failNext = true
	// 让正向缓存过期，强制走真实的上游调用路径（而非缓存短路）。
	dynamicModelsCache.Lock()
	dynamicModelsCache.byAccount["acct-stale"].fetched = time.Now().Add(-dynamicModelsCacheTTL - time.Minute)
	dynamicModelsCache.Unlock()

	got = fetchDynamicModelsFromStorage("acct-stale", []byte(`{"accessToken":"tok-1"}`))
	if len(got) != 1 {
		t.Fatalf("发现失败时应回退上次成功列表（1 个模型），got %d 个", len(got))
	}
	if got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("回退列表内容错误，got %q", got[0].ID)
	}
}

// TestStaleFallback_FailWindowKeepsLastSuccess 验证负缓存窗口内同样回退。
//
// 变异对照：把窗口内分支改回 return nil → 本用例 FAIL。
func TestStaleFallback_FailWindowKeepsLastSuccess(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	failNext := false
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		if failNext {
			return nil, fmt.Errorf("upstream 401")
		}
		return []pluginapi.ModelInfo{{ID: "deepseek-v4.1-flash"}}, nil
	})

	fetchDynamicModelsFromStorage("acct-stale-win", []byte(`{"accessToken":"tok-1"}`))

	failNext = true
	dynamicModelsCache.Lock()
	dynamicModelsCache.byAccount["acct-stale-win"].fetched = time.Now().Add(-dynamicModelsCacheTTL - time.Minute)
	dynamicModelsCache.Unlock()

	// 首轮失败 → 开启该账号的负缓存窗口。
	fetchDynamicModelsFromStorage("acct-stale-win", []byte(`{"accessToken":"tok-1"}`))
	if !inDynamicModelsFailWindow("acct-stale-win") {
		t.Fatal("应已开启负缓存窗口")
	}

	// 窗口内再次调用：不打上游，但仍回退上次成功列表。
	got := fetchDynamicModelsFromStorage("acct-stale-win", []byte(`{"accessToken":"tok-1"}`))
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("负缓存窗口内应回退上次成功列表，got %+v", got)
	}
}

// TestStaleFallback_NeverSuccessReturnsNil 验证「从未成功过且失败时返回空」。
//
// 边界：没有历史结果可回退时只能返回空，这是链路上配置的兜底生效的入口。
func TestStaleFallback_NeverSuccessReturnsNil(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		return nil, fmt.Errorf("upstream 401")
	})

	got := fetchDynamicModelsFromStorage("acct-never", []byte(`{"accessToken":"tok-1"}`))
	if got != nil {
		t.Fatalf("从未成功过时应返回 nil，got %d 个模型", len(got))
	}
}

// TestCache_ShardedByAccount 验证模型缓存按账号分片，互不覆盖。
//
// 变异对照：把缓存改回全局单例 → 账号 B 写入后账号 A 的列表被覆盖 → 本用例 FAIL。
func TestCache_ShardedByAccount(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	storeDynamicModels("acct-1", []pluginapi.ModelInfo{{ID: "m-1"}, {ID: "m-2"}})
	storeDynamicModels("acct-2", []pluginapi.ModelInfo{{ID: "m-3"}})

	got1, ok := cachedDynamicModels("acct-1")
	if !ok || len(got1) != 2 {
		t.Fatalf("账号 acct-1 应命中 2 个模型，ok=%v got=%+v", ok, got1)
	}
	got2, ok := cachedDynamicModels("acct-2")
	if !ok || len(got2) != 1 || got2[0].ID != "m-3" {
		t.Fatalf("账号 acct-2 应命中 1 个模型 m-3，ok=%v got=%+v", ok, got2)
	}

	// 聚合视图应取份数最多的一份（model.static 依赖它构造全局模型表）。
	widest, ok := widestCachedDynamicModels()
	if !ok || len(widest) != 2 {
		t.Fatalf("聚合视图应返回份数最多的 2 个模型，ok=%v got=%+v", ok, widest)
	}
}

// withFakeHostAuths 替换 hostAuthListFn / hostAuthGetFn 并在用例结束后恢复，
// 为聚合路径（fetchDynamicModelsFromAnyAuth）注入一张假账号表。
// [参数] files：宿主 auth 列表
// [参数] tokens：各 AuthIndex 对应的 AccessToken
func withFakeHostAuths(t *testing.T, files []pluginapi.HostAuthFileEntry, tokens map[string]string) {
	t.Helper()
	oldList, oldGet := hostAuthListFn, hostAuthGetFn
	hostAuthListFn = func() ([]pluginapi.HostAuthFileEntry, error) { return files, nil }
	hostAuthGetFn = func(authIndex string) (*storedAuth, error) {
		return &storedAuth{Auth: storedTokens{AccessToken: tokens[authIndex]}}, nil
	}
	t.Cleanup(func() { hostAuthListFn, hostAuthGetFn = oldList, oldGet })
}

// TestAggregateScan_AllFailedOpensWindowAndBlocksRescan 验证「聚合路径全部账号失败后，
// 窗口内不再逐账号重扫」。
//
// 2026-12-03 负缓存改为按账号分片后，fetchDynamicModelsFromAnyAuth 末尾的
// markDynamicModelsFailed("") 成为空操作（空串不记账），聚合路径随之失去负缓存：
// 宿主每次 model.static 都会把全部账号逐个重扫（见 dynamicModelsFailCacheTTL 注释
// 所述的 N+1 请求风暴）。
//
// 变异对照：删除 fetchDynamicModelsFromAnyAuth 的窗口检查 → 第二次调用仍打假上游
// → calls == 4 → 本用例 FAIL。
func TestAggregateScan_AllFailedOpensWindowAndBlocksRescan(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 401")
	})
	withFakeHostAuths(t,
		[]pluginapi.HostAuthFileEntry{{ID: "wb-agg-a", AuthIndex: "idx-agg-a"}, {ID: "wb-agg-b", AuthIndex: "idx-agg-b"}},
		map[string]string{"idx-agg-a": "tok-a", "idx-agg-b": "tok-b"})

	if got := fetchDynamicModelsFromAnyAuth(); got != nil {
		t.Fatalf("全部账号失败时应返回 nil，got %d 个模型", len(got))
	}
	if calls != 2 {
		t.Fatalf("首轮应逐账号调用上游 2 次，got %d", calls)
	}
	if !inDynamicModelsFailWindow(dynamicModelsAggregateKey) {
		t.Fatal("全部账号失败后应开启聚合负缓存窗口")
	}

	// 窗口内的下一次 model.static：必须命中窗口，不再打上游。
	if got := fetchDynamicModelsFromAnyAuth(); got != nil {
		t.Fatalf("窗口内应直接返回 nil，got %d 个模型", len(got))
	}
	if calls != 2 {
		t.Fatalf("窗口内不应重扫上游，calls = %d, want 2", calls)
	}
}

// TestAggregateScan_WindowExpiryResumesScan 验证聚合窗口到期后恢复扫描能力。
// 变异对照：把窗口判断改成恒真 → 到期后仍拦截 → calls 停在 1 → 本用例 FAIL。
func TestAggregateScan_WindowExpiryResumesScan(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	calls := 0
	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 401")
	})
	withFakeHostAuths(t,
		[]pluginapi.HostAuthFileEntry{{ID: "wb-agg-exp", AuthIndex: "idx-agg-exp"}},
		map[string]string{"idx-agg-exp": "tok-exp"})

	fetchDynamicModelsFromAnyAuth()
	if calls != 1 {
		t.Fatalf("首轮应调用 1 次，got %d", calls)
	}

	// 先开窗再把窗口拨到过期之前：经 markDynamicModelsFailed 建键，
	// 不依赖上一轮扫描是否已初始化失败表。
	markDynamicModelsFailed(dynamicModelsAggregateKey)
	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount[dynamicModelsAggregateKey] = time.Now().Add(-dynamicModelsFailCacheTTL - time.Minute)
	dynamicModelsFails.Unlock()

	fetchDynamicModelsFromAnyAuth()
	if calls != 2 {
		t.Fatalf("窗口过期后应恢复扫描，calls = %d, want 2", calls)
	}
}

// TestAggregateScan_SuccessClearsAggregateWindow 验证任一账号发现成功即解除聚合窗口
// （「成功即清除窗口」不变量：窗口由按账号路径的 storeDynamicModels 一并清除）。
// 变异对照：storeDynamicModels 不清聚合键 → 成功后窗口仍在 → 本用例 FAIL。
func TestAggregateScan_SuccessClearsAggregateWindow(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	withFakeCallModelsAPI(t, func(string) ([]pluginapi.ModelInfo, error) {
		return []pluginapi.ModelInfo{{ID: "m-ok"}}, nil
	})
	markDynamicModelsFailed(dynamicModelsAggregateKey)
	if !inDynamicModelsFailWindow(dynamicModelsAggregateKey) {
		t.Fatal("前置条件：聚合窗口应已开启")
	}

	// 按账号路径（宿主 model.for_auth 事件）发现成功。
	if got := fetchDynamicModelsFromStorage("acct-agg-clear", []byte(`{"accessToken":"tok-agg-clear"}`)); len(got) != 1 {
		t.Fatalf("按账号发现应返回 1 个模型，got %d", len(got))
	}
	if inDynamicModelsFailWindow(dynamicModelsAggregateKey) {
		t.Fatal("任一账号发现成功后应解除聚合负缓存窗口")
	}
}

// TestAggregateScan_FallsBackToDisabledAccounts 验证未禁用账号全部失败时仍回退尝试
// 已禁用账号，成功即返回并按账号入缓存、不开启聚合窗口（行为回归保护）。
func TestAggregateScan_FallsBackToDisabledAccounts(t *testing.T) {
	resetDynamicModelsCache(t)
	resetDynamicFailCache()
	t.Cleanup(resetDynamicFailCache)

	var seen []string
	withFakeCallModelsAPI(t, func(token string) ([]pluginapi.ModelInfo, error) {
		seen = append(seen, token)
		if token == "tok-disabled" {
			return []pluginapi.ModelInfo{{ID: "m-disabled"}}, nil
		}
		return nil, fmt.Errorf("upstream 401")
	})
	withFakeHostAuths(t,
		[]pluginapi.HostAuthFileEntry{
			{ID: "wb-enabled", AuthIndex: "idx-enabled"},
			{ID: "wb-disabled", AuthIndex: "idx-disabled", Disabled: true},
		},
		map[string]string{"idx-enabled": "tok-enabled", "idx-disabled": "tok-disabled"})

	got := fetchDynamicModelsFromAnyAuth()
	if len(got) != 1 || got[0].ID != "m-disabled" {
		t.Fatalf("应回退到已禁用账号并返回其模型，got %+v", got)
	}
	if len(seen) != 2 || seen[0] != "tok-enabled" || seen[1] != "tok-disabled" {
		t.Fatalf("应先试未禁用账号再试已禁用账号，上游调用序列 = %v", seen)
	}
	if inDynamicModelsFailWindow(dynamicModelsAggregateKey) {
		t.Fatal("有账号成功时不应开启聚合负缓存窗口")
	}
	if cached, ok := cachedDynamicModels("idx-disabled"); !ok || len(cached) != 1 {
		t.Fatalf("成功结果应按账号入缓存，ok=%v got=%+v", ok, cached)
	}
}
