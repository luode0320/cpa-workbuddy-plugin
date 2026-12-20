package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// catalogRequestError 保留模型目录请求的上游状态码，供执行前校验分流。
type catalogRequestError struct {
	status  int
	message string
}

// Error 返回错误描述。
func (e *catalogRequestError) Error() string { return e.message }

// catalogCache 是单个凭据的模型清单缓存。
type catalogCache struct {
	mu         sync.Mutex
	models     []gatewayModel
	at         time.Time
	retryAt    time.Time
	staleUntil time.Time
	err        error
	refreshing bool
}

var (
	modelCacheMu  sync.Mutex
	modelCaches   = map[string]*catalogCache{}
	modelErrLogAt time.Time
)

// accountCatalogCache 返回某个凭据对应的缓存条目。
//
// 每个凭据独立缓存：不同账号可能被放开不同的模型，不能互相借用。
//
// [参数] session 凭据 session。
// [返回] *catalogCache 缓存条目。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型清单缓存。
func accountCatalogCache(session string) *catalogCache {
	key := sessionKey(session)
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	entry := modelCaches[key]
	if entry == nil {
		entry = &catalogCache{}
		modelCaches[key] = entry
	}
	return entry
}

// sessionKey 把 session 摘要成缓存键，避免在内存里留明文。
//
// [参数] session 凭据 session。
// [返回] string 摘要键。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型缓存键。
func sessionKey(session string) string {
	if len(session) <= 8 {
		return fmt.Sprintf("len-%d", len(session))
	}
	return fmt.Sprintf("%d:%s:%d", len(session), session[:4], len(session))
}

// noteModelsFailure 记录模型目录拉取失败，最多每 10 分钟打一条日志。
//
// [参数] msg 失败原因。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型目录失败日志。
func noteModelsFailure(msg string) {
	modelCacheMu.Lock()
	logIt := time.Since(modelErrLogAt) > 10*time.Minute
	if logIt {
		modelErrLogAt = time.Now()
	}
	modelCacheMu.Unlock()
	if logIt {
		logWarn("拉取上游模型目录失败", map[string]any{"error": truncate(msg, 300)})
	}
}

// fetchModels 拉取并缓存某个凭据可见的模型清单。
//
// 缓存时长取配置的 model_cache_seconds（默认 30 分钟）。刷新失败时：
//   - 5xx 或传输错误：沿用上次成功清单 60 秒，避免一次抖动把请求打回 502；
//   - 401/403/429：立即返回错误，不沿用旧清单，让上层做冷却与换号。
//
// [参数] ctx 上下文；session 凭据；force 是否强制回源。
// [返回] []gatewayModel 模型清单；error 失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型清单拉取与缓存。
func fetchModels(ctx context.Context, session string, force bool) (models []gatewayModel, resultErr error) {
	entry := accountCatalogCache(session)
	entry.mu.Lock()
	defer entry.mu.Unlock()

	ttl := time.Duration(currentConfig().modelCacheSeconds()) * time.Second
	useStale := func() bool {
		if len(entry.models) == 0 {
			return false
		}
		entry.staleUntil = time.Now().Add(60 * time.Second)
		logWarn("模型目录刷新失败，沿用上次成功目录", map[string]any{"error": truncate(resultErr.Error(), 200)})
		return true
	}
	if !force && len(entry.models) > 0 && time.Now().Before(entry.staleUntil) {
		return entry.models, nil
	}
	if !force && entry.err != nil && time.Now().Before(entry.retryAt) {
		return nil, entry.err
	}
	defer func() {
		if resultErr != nil {
			entry.err = resultErr
			entry.retryAt = time.Now().Add(5 * time.Second)
			return
		}
		entry.err = nil
		entry.retryAt = time.Time{}
	}()
	if !force && len(entry.models) > 0 && ttl > 0 && time.Since(entry.at) < ttl {
		return entry.models, nil
	}

	raw, status, err := gatewayGet(modelsPath, session, modelsTimeout, maxModelsBody)
	if err != nil {
		resultErr = fmt.Errorf("models request: %v", err)
		noteModelsFailure(resultErr.Error())
		if useStale() {
			return entry.models, nil
		}
		return nil, resultErr
	}
	if code, desc := appErr(raw); code != "" {
		mapped := businessStatus(code, desc)
		if !isAuthCode(code) && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests) {
			mapped = status
		}
		resultErr = &catalogRequestError{status: mapped, message: fmt.Sprintf("models http %d, code %s: %s", status, code, desc)}
		noteModelsFailure(resultErr.Error())
		if mapped != http.StatusUnauthorized && mapped != http.StatusForbidden && mapped != http.StatusTooManyRequests && useStale() {
			return entry.models, nil
		}
		return nil, resultErr
	}
	if status >= 400 {
		resultErr = &catalogRequestError{status: status, message: fmt.Sprintf("models http %d: %s", status, truncate(strings.TrimSpace(string(raw)), 200))}
		noteModelsFailure(resultErr.Error())
		if status >= 500 && useStale() {
			return entry.models, nil
		}
		return nil, resultErr
	}
	out, skipped, parseErr := parseGatewayModels(raw)
	if parseErr != nil {
		resultErr = fmt.Errorf("models http %d: %v", status, parseErr)
		noteModelsFailure(resultErr.Error())
		if useStale() {
			return entry.models, nil
		}
		return nil, resultErr
	}
	if skipped > 0 {
		logWarn("模型目录有记录无法解析，已跳过", map[string]any{"skipped": skipped})
	}
	if len(out) == 0 {
		// 空清单不能覆盖已有缓存：上游一次空响应不该把模型从宿主注销掉。
		resultErr = fmt.Errorf("models http %d: catalogue has no supported model (skipped %d)", status, skipped)
		noteModelsFailure(resultErr.Error())
		if useStale() {
			return entry.models, nil
		}
		return nil, resultErr
	}
	entry.models, entry.at, entry.staleUntil = out, time.Now(), time.Time{}
	return out, nil
}

// cachedModelUnion 返回所有凭据已缓存清单的并集。
//
// 只用于「本账号目录暂不可达」时的兜底判断，不改变单账号的能力边界。
//
// [参数] 无。
// [返回] []gatewayModel 并集清单。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型目录兜底并集。
func cachedModelUnion() []gatewayModel {
	modelCacheMu.Lock()
	entries := make([]*catalogCache, 0, len(modelCaches))
	for _, e := range modelCaches {
		entries = append(entries, e)
	}
	modelCacheMu.Unlock()
	var lists [][]gatewayModel
	ttl := time.Duration(currentConfig().modelCacheSeconds()) * time.Second
	for _, e := range entries {
		e.mu.Lock()
		if ttl > 0 && time.Since(e.at) < ttl {
			lists = append(lists, e.models)
		}
		e.mu.Unlock()
	}
	return mergeGatewayModels(lists...)
}

// businessStatus 把网关业务码映射成 HTTP 状态码。
//
// [参数] code 业务码；desc 描述。
// [返回] int HTTP 状态码。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 业务码映射。
func businessStatus(code, desc string) int {
	if isAuthCode(code) {
		return http.StatusUnauthorized
	}
	if isSoftRateLimit(0, desc) {
		return http.StatusTooManyRequests
	}
	if isQuotaError(desc) {
		return http.StatusPaymentRequired
	}
	return http.StatusBadGateway
}

// businessError 把业务错误包装成宿主错误回包。
//
// [参数] code 业务码；desc 描述。
// [返回] []byte 错误回包字节。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 业务错误回包。
func businessError(code, desc string) []byte {
	return errorEnvelope("upstream_business_error", code+" "+desc, businessStatus(code, desc))
}

// asCatalogError 判断错误是否为目录请求错误。
//
// [参数] err 错误。
// [返回] *catalogRequestError 目录错误；bool 是否为该类型。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 目录错误类型判定。
func asCatalogError(err error) (*catalogRequestError, bool) {
	var target *catalogRequestError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// modelsFromRaw 是测试与面板用的便捷入口：直接解析一段模型清单。
//
// [参数] raw 响应体。
// [返回] []gatewayModel 模型清单；error 解析失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型解析便捷入口。
func modelsFromRaw(raw []byte) ([]gatewayModel, error) {
	out, _, err := parseGatewayModels(raw)
	return out, err
}

// encodeModelsJSON 把模型清单序列化成 JSON，便于日志与测试断言。
//
// [参数] list 模型清单。
// [返回] []byte JSON 字节；error 序列化失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型清单序列化。
func encodeModelsJSON(list []gatewayModel) ([]byte, error) {
	return json.Marshal(list)
}
