package main

import (
	"context"
	"strings"
	"sync"
	"time"
)

// modelCacheEntry 是一份按账号缓存的模型清单。
type modelCacheEntry struct {
	models    []modelSpec
	fetchedAt time.Time
}

var (
	// modelCacheMu 保护模型缓存。
	modelCacheMu sync.Mutex
	// modelCache 按账号 uid 缓存模型清单。
	modelCache = map[string]modelCacheEntry{}
	// modelFetchMu 串行化同一账号的发现请求，避免并发重复回源。
	modelFetchMu sync.Mutex
	// modelFetching 记录每个账号的发现锁。
	modelFetching = map[string]*sync.Mutex{}
)

// modelCacheWindow 返回模型清单的有效时长。
//
// [参数] 无。
// [返回] time.Duration：有效时长。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型缓存策略。
func modelCacheWindow() time.Duration {
	seconds := currentConfig().modelCacheSeconds()
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// modelFetchLock 返回某账号的发现锁。
//
// [参数] key 账号键。
// [返回] *sync.Mutex：该账号的锁。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型发现串行化。
func modelFetchLock(key string) *sync.Mutex {
	modelFetchMu.Lock()
	defer modelFetchMu.Unlock()
	mu, ok := modelFetching[key]
	if !ok {
		mu = &sync.Mutex{}
		modelFetching[key] = mu
	}
	return mu
}

// cachedModels 读取某账号的缓存清单。
//
// [参数] key 账号键。
// [返回] []modelSpec 清单；ok 为 false 表示没有缓存。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型缓存读取。
func cachedModels(key string) ([]modelSpec, bool) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	entry, ok := modelCache[key]
	if !ok || len(entry.models) == 0 {
		return nil, false
	}
	return entry.models, true
}

// storeModels 写入某账号的模型清单缓存。
//
// [参数] key 账号键；models 模型清单。
// [返回] 无。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型缓存写入。
func storeModels(key string, models []modelSpec) {
	modelCacheMu.Lock()
	modelCache[key] = modelCacheEntry{models: models, fetchedAt: time.Now()}
	modelCacheMu.Unlock()
}

// accountKey 返回账号在缓存里的稳定键。
//
// [参数] sa 凭据。
// [返回] string：缓存键。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型缓存键。
func accountKey(sa *storedAuth) string {
	if sa == nil {
		return "default"
	}
	key := strings.ToLower(strings.TrimSpace(sa.Account.UID))
	if key == "" {
		return "default"
	}
	return key
}

// modelsForAuth 返回某账号的模型清单，缓存冷或过期时回源发现。
//
// [参数] ctx 上下文；sa 凭据。
// [返回] []modelSpec 模型清单。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增动态模型发现入口。
//
// 发现失败时回落到兜底表，保证模型清单非空。
func modelsForAuth(ctx context.Context, sa *storedAuth) []modelSpec {
	key := accountKey(sa)
	window := modelCacheWindow()
	if cached, ok := cachedModels(key); ok && window > 0 && time.Since(cachedModelsAt(key)) < window {
		return cached
	}
	mu := modelFetchLock(key)
	mu.Lock()
	defer mu.Unlock()
	if cached, ok := cachedModels(key); ok && window > 0 && time.Since(cachedModelsAt(key)) < window {
		return cached
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	upstream, err := newClient(currentConfig()).fetchModels(fetchCtx, sa)
	if err != nil || len(upstream) == 0 {
		if err != nil {
			logWarn("model discovery failed, falling back to the static table", map[string]any{
				"uid":   key,
				"error": truncate(err.Error(), 200),
			})
		}
		if cached, ok := cachedModels(key); ok {
			return cached
		}
		return staticModels
	}
	specs := dedupeSpecs(upstream)
	storeModels(key, specs)
	return specs
}

// cachedModelsAt 返回某账号缓存的抓取时刻。
//
// [参数] key 账号键。
// [返回] time.Time：抓取时刻。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型缓存读取。
func cachedModelsAt(key string) time.Time {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	return modelCache[key].fetchedAt
}

// dedupeSpecs 折叠重复模型 id，同时保持首次出现的顺序。
//
// [参数] specs 模型清单。
// [返回] []modelSpec：去重后的清单。
// 最近修改时间：2026-12-13 05:00:00；改动原因：新增模型清单去重。
func dedupeSpecs(specs []modelSpec) []modelSpec {
	if len(specs) < 2 {
		return specs
	}
	seen := make(map[string]struct{}, len(specs))
	out := make([]modelSpec, 0, len(specs))
	for _, m := range specs {
		if _, dup := seen[m.modelID]; dup {
			continue
		}
		seen[m.modelID] = struct{}{}
		out = append(out, m)
	}
	return out
}
