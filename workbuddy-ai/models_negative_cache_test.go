// models_negative_cache_test.go 覆盖周期 P1：模型发现失败负缓存（workbuddy-ai 形态）。
//
// 与 workbuddy 同一防风暴不变量：全量失败后开窗口，窗口内入口不再向上游发起
// 注定失败的请求；成功即清除窗口。workbuddy-ai 的动态发现入参带企业 ID
// （accessToken + enterpriseID）。
//
// ⚠️ 2026-12-03 语义变更（生产事故修复）：
//   负缓存与模型缓存均改为**按账号分片**。原实现是全局单例，一个账号 token
//   过期（上游 401）会让全池账号一起放弃发现；宿主在 model.for_auth 收到空
//   列表后注销该账号登记的全部模型，最终 /v1/models 里模型整体消失，客户端
//   报 "unknown provider for model"。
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
// [参数] fn：注入的假上游实现（workbuddy-ai 形态：入参 accessToken + enterpriseID）
func withFakeCallModelsAPI(t *testing.T, fn func(string, string) ([]pluginapi.ModelInfo, error)) {
	t.Helper()
	old := callModelsAPIFn
	callModelsAPIFn = fn
	t.Cleanup(func() { callModelsAPIFn = old })
}

// clearAllDynamicModelsCache 清空全部分片的模型缓存与负缓存。
//
// 模型缓存按账号分片（key=AuthID），负缓存也按账号分片；测试需要在用例之间
// 把两者一并清干净，否则残留状态会让断言互相串扰。
func clearAllDynamicModelsCache() {
	dynamicModelsCache.Lock()
	dynamicModelsCache.byAccount = nil
	dynamicModelsCache.Unlock()
	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount = nil
	dynamicModelsFails.Unlock()
}

// resetDynamicFailCache 清空负缓存时间戳，避免用例间串扰。
func resetDynamicFailCache() {
	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount = nil
	dynamicModelsFails.Unlock()
}

// resetDynamicCache 同时清空正向与负向动态缓存，供每个用例建立干净起点。
func resetDynamicCache(t *testing.T) {
	t.Helper()
	clearAllDynamicModelsCache()
	t.Cleanup(func() {
		clearAllDynamicModelsCache()
	})
}

// TestNegativeCache_WindowBlocksRescan 验证「失败后窗口内不再重扫」。
// 变异对照：删除 fetchDynamicModelsFromStorage 的窗口检查 → 第二次调用
// 仍会打到假上游 → calls==2 → 本用例 FAIL。
func TestNegativeCache_WindowBlocksRescan(t *testing.T) {
	resetDynamicCache(t)

	calls := 0
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 403")
	})

	if got := fetchDynamicModelsFromStorage("acct-neg-1", []byte(`{"accessToken":"wa-neg-1"}`)); got != nil {
		t.Fatalf("首轮应失败返回 nil，got %d 个模型", len(got))
	}
	if calls != 1 {
		t.Fatalf("首轮应调用上游 1 次，got %d", calls)
	}

	if got := fetchDynamicModelsFromStorage("acct-neg-1", []byte(`{"accessToken":"wa-neg-2"}`)); got != nil {
		t.Fatalf("窗口内应直接返回 nil，got %d 个模型", len(got))
	}
	if calls != 1 {
		t.Fatalf("窗口内不应重扫上游，calls = %d, want 1", calls)
	}
}

// TestNegativeCache_WindowExpires 验证窗口到期后恢复探测能力。
// 变异对照：把窗口判断改成恒真 → 过期后仍拦截 → 本用例 FAIL。
func TestNegativeCache_WindowExpires(t *testing.T) {
	resetDynamicCache(t)

	calls := 0
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 403")
	})

	fetchDynamicModelsFromStorage("acct-neg-expire", []byte(`{"accessToken":"wa-neg-expire"}`))
	if calls != 1 {
		t.Fatalf("首轮应调用 1 次，got %d", calls)
	}

	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount["acct-neg-expire"] = time.Now().Add(-dynamicModelsFailCacheTTL - time.Minute)
	dynamicModelsFails.Unlock()

	fetchDynamicModelsFromStorage("acct-neg-expire", []byte(`{"accessToken":"wa-neg-expire"}`))
	if calls != 2 {
		t.Fatalf("窗口过期后应恢复探测，calls = %d, want 2", calls)
	}
}

// TestNegativeCache_SuccessClearsWindow 验证成功发现即清除负缓存。
// 变异对照：storeDynamicModels 不清失败记录 → 成功后的下一轮被误拦 → FAIL。
func TestNegativeCache_SuccessClearsWindow(t *testing.T) {
	resetDynamicCache(t)

	calls := 0
	var failNext bool
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
		calls++
		if failNext {
			return nil, fmt.Errorf("upstream 403")
		}
		return []pluginapi.ModelInfo{{ID: "m-ok", Name: "m-ok"}}, nil
	})

	failNext = true
	fetchDynamicModelsFromStorage("acct-neg-clear", []byte(`{"accessToken":"wa-neg-clear"}`))
	if calls != 1 {
		t.Fatalf("失败轮应调用 1 次，got %d", calls)
	}

	dynamicModelsFails.Lock()
	dynamicModelsFails.byAccount["acct-neg-clear"] = time.Now().Add(-dynamicModelsFailCacheTTL - time.Minute)
	dynamicModelsFails.Unlock()
	failNext = false
	if got := fetchDynamicModelsFromStorage("acct-neg-clear", []byte(`{"accessToken":"wa-neg-clear"}`)); len(got) != 1 {
		t.Fatalf("成功轮应返回 1 个模型，got %d", len(got))
	}
	dynamicModelsFails.RLock()
	failed, ok := dynamicModelsFails.byAccount["acct-neg-clear"]
	dynamicModelsFails.RUnlock()
	if ok && !failed.IsZero() {
		t.Fatalf("成功后应清除负缓存，failedAt = %v", failed)
	}

	// 清除后再次失败要能重新开窗口。先清空正向缓存：成功后的模型列表本身
	// 有效，cachedDynamicModels 会直接命中并短路整条链路（生产正确行为）。
	clearAllDynamicModelsCache()
	failNext = true
	fetchDynamicModelsFromStorage("acct-neg-clear2", []byte(`{"accessToken":"wa-neg-clear2"}`))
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
	resetDynamicCache(t)

	calls := 0
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
		calls++
		return nil, fmt.Errorf("upstream 401")
	})

	fetchDynamicModelsFromStorage("acct-A", []byte(`{"accessToken":"tok-A"}`))
	if calls != 1 {
		t.Fatalf("账号 A 首轮应调用 1 次，got %d", calls)
	}
	if !inDynamicModelsFailWindow("acct-A") {
		t.Fatal("账号 A 应处于负缓存窗口内")
	}
	if inDynamicModelsFailWindow("acct-B") {
		t.Fatal("账号 B 不应受账号 A 失败影响")
	}
	fetchDynamicModelsFromStorage("acct-B", []byte(`{"accessToken":"tok-B"}`))
	if calls != 2 {
		t.Fatalf("账号 B 应独立发起上游请求，calls = %d, want 2", calls)
	}
}

// TestStaleFallback_DiscoveryFailureKeepsLastSuccess 验证「发现失败回退上次成功列表」。
//
// 这是事故修复的核心断言：宿主在 model.for_auth 拿到空列表时会注销该账号
// 登记的全部模型，表现为 /v1/models 里模型整体消失。
//
// 变异对照：把 fetchDynamicModelsFromStorage 的失败分支改回 return nil →
// 本用例 FAIL。
func TestStaleFallback_DiscoveryFailureKeepsLastSuccess(t *testing.T) {
	resetDynamicCache(t)

	failNext := false
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
		if failNext {
			return nil, fmt.Errorf("upstream 401")
		}
		return []pluginapi.ModelInfo{{ID: "deepseek-v4.1-flash", Name: "deepseek-v4.1-flash"}}, nil
	})

	got := fetchDynamicModelsFromStorage("acct-stale", []byte(`{"accessToken":"tok-1"}`))
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("首轮应返回 1 个模型 deepseek-v4.1-flash，got %+v", got)
	}

	failNext = true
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
	resetDynamicCache(t)

	failNext := false
	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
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

	fetchDynamicModelsFromStorage("acct-stale-win", []byte(`{"accessToken":"tok-1"}`))
	if !inDynamicModelsFailWindow("acct-stale-win") {
		t.Fatal("应已开启负缓存窗口")
	}

	got := fetchDynamicModelsFromStorage("acct-stale-win", []byte(`{"accessToken":"tok-1"}`))
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("负缓存窗口内应回退上次成功列表，got %+v", got)
	}
}

// TestStaleFallback_NeverSuccessReturnsNil 验证「从未成功过且失败时返回空」。
func TestStaleFallback_NeverSuccessReturnsNil(t *testing.T) {
	resetDynamicCache(t)

	withFakeCallModelsAPI(t, func(string, string) ([]pluginapi.ModelInfo, error) {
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
	resetDynamicCache(t)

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

	widest, ok := widestCachedDynamicModels()
	if !ok || len(widest) != 2 {
		t.Fatalf("聚合视图应返回份数最多的 2 个模型，ok=%v got=%+v", ok, widest)
	}
}
