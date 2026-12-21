// model_cache.go 实现上游模型目录获取、按账号 TTL 缓存与规格回读。
// 模型列表主来源是上游动态目录，缓存缺失或上游不可达时才回退 models.go 的兜底表。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// modelCatalogTTL 是模型目录缓存的存活时间。
	modelCatalogTTL = 6 * time.Hour
	// modelCatalogChatType 是模型目录中对话模型分类的 type 取值。
	modelCatalogChatType = "chat"
	// modelCatalogDefaultKey 是账号键缺失时的缓存兜底键。
	modelCatalogDefaultKey = "default"
)

// modelCatalogNow 是模型目录缓存读取的当前时间函数，测试可替换以验证 TTL 过期。
var modelCatalogNow = time.Now

// thinkingDef 是模型目录 raccoon_thinking 的思考档位声明。
type thinkingDef struct {
	// Managed 表示思考档位由上游托管。
	Managed bool `json:"managed"`
	// Supported 表示该模型支持思考模式。
	Supported bool `json:"supported"`
	// CanDisable 表示允许关闭思考模式。
	CanDisable bool `json:"can_disable"`
	// DefaultLevel 是默认思考档位。
	DefaultLevel string `json:"default_level,omitempty"`
	// DisplayLevels 是可展示的思考档位列表。
	DisplayLevels []string `json:"display_levels,omitempty"`
}

// modelDef 是模型目录中单个模型的规范化定义，供缓存、输出与规格解析复用。
type modelDef struct {
	// ID 是模型标识，取自目录的 model_name 键。
	ID string `json:"id"`
	// Name 是展示名称，取自目录的 name 键。
	Name string `json:"name,omitempty"`
	// Description 是模型说明。
	Description string `json:"description,omitempty"`
	// BillingStatus 是计费状态原值。
	BillingStatus string `json:"billing_status,omitempty"`
	// BillingEffectiveMultiplier 是实付计费倍率，0 为合法值（限免）。
	BillingEffectiveMultiplier *float64 `json:"billing_effective_multiplier,omitempty"`
	// ContextWindow 是上下文窗口上限。
	ContextWindow int64 `json:"context_window,omitempty"`
	// MaxTokens 是输出上限。
	MaxTokens int64 `json:"max_tokens,omitempty"`
	// Thinking 是思考档位声明，目录未给出时为 nil。
	Thinking *thinkingDef `json:"thinking,omitempty"`
	// SupportsTools 表示是否支持工具调用，目录未声明时按不支持处理。
	SupportsTools bool `json:"supports_tools"`
	// SupportsImages 表示是否支持图片输入，目录未声明时按不支持处理。
	SupportsImages bool `json:"supports_images"`
}

// modelEntry 与任务卡缓存条目命名对齐，是 modelDef 的别名。
type modelEntry = modelDef

// modelCatalogCache 是模型目录缓存结构，用互斥锁保护模型条目与抓取时间两张表。
type modelCatalogCache struct {
	// mu 保护以下三张表的并发读写。
	mu sync.RWMutex
	// models 按账号键保存已过滤可见性的模型条目。
	models map[string][]modelEntry
	// fetched 按账号键保存最近一次成功抓取时间。
	fetched map[string]time.Time
	// defaults 按账号键保存目录下发的默认模型。
	defaults map[string]string
}

// catalogCache 是全局唯一的模型目录缓存实例，所有读写都经它加锁完成。
var catalogCache = &modelCatalogCache{
	models:   map[string][]modelEntry{},
	fetched:  map[string]time.Time{},
	defaults: map[string]string{},
}

// init 把模型目录缓存接入 TASK-04 预留的规格钩子，使目录规格优先于前缀兜底表。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 注入模型目录规格读取钩子。
func init() {
	modelCatalogAvailable = func() bool { return true }
	modelCatalogModelSpec = modelCatalogSpecForAuth
}

// catalogAccountKey 返回账号对应的缓存键，优先 user_id，其次设备标识与兜底键。
// [参数] sa：账号凭据，可为 nil。
// [返回] string：清洗后的缓存键。
// 最近修改时间：2026-12-21；改动原因：TASK-05 建立按账号分片的模型目录缓存键。
func catalogAccountKey(sa *storedAuth) string {
	if sa == nil {
		return modelCatalogDefaultKey
	}
	if uid := sanitizeAuthUID(sa.UserID); uid != "" {
		return uid
	}
	if deviceID := sanitizeAuthUID(sa.DeviceID); deviceID != "" {
		return deviceID
	}
	return modelCatalogDefaultKey
}

// cloneModelEntries 复制模型条目切片，避免缓存内外共享同一底层数组。
// [参数] entries：待复制条目切片。
// [返回] []modelEntry：复制后的切片，空输入返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-05 避免缓存读出后被调用方修改。
func cloneModelEntries(entries []modelEntry) []modelEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]modelEntry, len(entries))
	copy(out, entries)
	return out
}

// get 读取账号缓存，仅当条目存在且未超过 TTL 时返回命中。
// [参数] accountKey：账号缓存键。
// [返回] []modelEntry：模型条目副本；string：默认模型；bool：是否命中。
// 最近修改时间：2026-12-21；改动原因：TASK-05 实现缓存 TTL 命中判定。
func (c *modelCatalogCache) get(accountKey string) ([]modelEntry, string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entries, ok := c.models[accountKey]
	if !ok || len(entries) == 0 {
		return nil, "", false
	}
	fetchedAt, ok := c.fetched[accountKey]
	if !ok || fetchedAt.IsZero() {
		return nil, "", false
	}
	if modelCatalogNow().Sub(fetchedAt) >= modelCatalogTTL {
		return nil, "", false
	}
	return cloneModelEntries(entries), c.defaults[accountKey], true
}

// getStale 读取账号缓存，不校验 TTL，用于上游失败时回退上次成功的模型列表。
// [参数] accountKey：账号缓存键。
// [返回] []modelEntry：模型条目副本；string：默认模型；bool：是否存在历史缓存。
// 最近修改时间：2026-12-21；改动原因：TASK-05 避免上游瞬时失败导致模型整体消失。
func (c *modelCatalogCache) getStale(accountKey string) ([]modelEntry, string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entries, ok := c.models[accountKey]
	if !ok || len(entries) == 0 {
		return nil, "", false
	}
	return cloneModelEntries(entries), c.defaults[accountKey], true
}

// set 写入账号缓存条目、抓取时间与默认模型。
// [参数] accountKey：账号缓存键；defaultModel：目录下发的默认模型；entries：模型条目。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 写入模型目录缓存。
func (c *modelCatalogCache) set(accountKey, defaultModel string, entries []modelEntry) {
	if strings.TrimSpace(accountKey) == "" {
		return
	}
	c.mu.Lock()
	c.models[accountKey] = cloneModelEntries(entries)
	c.fetched[accountKey] = modelCatalogNow()
	c.defaults[accountKey] = defaultModel
	c.mu.Unlock()
}

// freshEntry 在未过期缓存中按模型标识查找单个条目。
// [参数] accountKey：账号缓存键；model：客户端模型标识。
// [返回] modelEntry：命中的条目；bool：是否命中。
// 最近修改时间：2026-12-21；改动原因：TASK-05 为规格钩子提供目录条目查找。
func (c *modelCatalogCache) freshEntry(accountKey, model string) (modelEntry, bool) {
	entries, _, ok := c.get(accountKey)
	if !ok {
		return modelEntry{}, false
	}
	trimmed := strings.TrimSpace(model)
	base := reasoningModelBase(trimmed)
	for _, entry := range entries {
		if strings.EqualFold(entry.ID, base) || strings.EqualFold(entry.ID, trimmed) {
			return entry, true
		}
	}
	return modelEntry{}, false
}

// invalidateModelCatalog 清除指定账号的模型目录缓存，账号键为空时清空全部缓存。
// [参数] accountKey：账号缓存键或空串。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 提供主动失效入口。
func invalidateModelCatalog(accountKey string) {
	key := strings.TrimSpace(accountKey)
	cleaned := sanitizeAuthUID(key)
	catalogCache.mu.Lock()
	defer catalogCache.mu.Unlock()
	if key == "" {
		catalogCache.models = map[string][]modelEntry{}
		catalogCache.fetched = map[string]time.Time{}
		catalogCache.defaults = map[string]string{}
		return
	}
	delete(catalogCache.models, key)
	delete(catalogCache.fetched, key)
	delete(catalogCache.defaults, key)
	if cleaned != "" && cleaned != key {
		delete(catalogCache.models, cleaned)
		delete(catalogCache.fetched, cleaned)
		delete(catalogCache.defaults, cleaned)
	}
}

// fetchModelCatalog 请求上游模型目录并解析为可见模型条目列表。
// [参数] ctx：请求上下文；sa：账号凭据。
// [返回] []modelEntry：过滤可见性后的模型条目；string：默认模型；error：请求或结构校验失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-05 动态获取上游模型目录。
func fetchModelCatalog(ctx context.Context, sa *storedAuth) ([]modelEntry, string, error) {
	if sa == nil {
		return nil, "", fmt.Errorf("model catalog: nil stored auth")
	}
	token := strings.TrimSpace(sa.AccessToken)
	if token == "" {
		return nil, "", fmt.Errorf("model catalog: missing access token")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	endpoint := strings.TrimRight(upstreamBaseURL, "/") + modelCatalogPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	fp := currentFingerprint()
	deviceID := firstNonEmptyString(strings.TrimSpace(sa.DeviceID), deriveDeviceID(sa.UserID))
	applyWebHeaders(req, fp, deviceID, sa.OfficeIdentity, token)
	status, body, err := doUpstreamJSON(ctx, newUpstreamClient(upstreamTimeout), req)
	if err != nil {
		return nil, "", fmt.Errorf("model catalog request failed: %v", err)
	}
	if status != http.StatusOK {
		return nil, "", fmt.Errorf("model catalog http %d: %s", status, redactErrorMessage(upstreamErrorMessage(status, body)))
	}
	return parseModelCatalogResponse(body)
}

// parseModelCatalogResponse 解析模型目录响应，校验 data.categories 与 model_name 键并过滤可见模型。
// [参数] body：上游模型目录响应体字节。
// [返回] []modelEntry：可见模型条目；string：默认模型；error：业务码非 0 或结构缺键时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-05 按 L2 实测结构解析目录并只保留 visible 为 true 的条目。
func parseModelCatalogResponse(body []byte) ([]modelEntry, string, error) {
	var env struct {
		Code *int            `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, "", fmt.Errorf("model catalog decode failed: %w", err)
	}
	if env.Code != nil && *env.Code != 0 {
		return nil, "", fmt.Errorf("model catalog business code=%d msg=%s", *env.Code, firstNonEmptyString(env.Msg, "unknown error"))
	}
	if len(bytes.TrimSpace(env.Data)) == 0 {
		return nil, "", fmt.Errorf("model catalog response missing data.categories")
	}
	var data struct {
		DefaultModel string          `json:"default_model"`
		Categories   json.RawMessage `json:"categories"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return nil, "", fmt.Errorf("model catalog data decode failed: %w", err)
	}
	trimmedCats := bytes.TrimSpace(data.Categories)
	if len(trimmedCats) == 0 || bytes.Equal(trimmedCats, []byte("null")) {
		return nil, "", fmt.Errorf("model catalog response missing data.categories")
	}
	var categories []struct {
		Type   string           `json:"type"`
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(data.Categories, &categories); err != nil {
		return nil, "", fmt.Errorf("model catalog categories decode failed: %w", err)
	}
	entries := make([]modelEntry, 0, 8)
	seen := map[string]struct{}{}
	foundChat := false
	processed := 0
	for _, category := range categories {
		if !strings.EqualFold(strings.TrimSpace(category.Type), modelCatalogChatType) {
			continue
		}
		foundChat = true
		for _, item := range category.Models {
			rawName, ok := item["model_name"]
			if !ok {
				return nil, "", fmt.Errorf("model catalog response missing model_name")
			}
			id := strings.TrimSpace(jsonStringValue(rawName))
			if id == "" {
				return nil, "", fmt.Errorf("model catalog response missing model_name")
			}
			processed++
			visible, ok := item["visible"].(bool)
			if !ok || !visible {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			def := modelEntry{
				ID:          id,
				Name:        strings.TrimSpace(jsonStringValue(item["name"])),
				Description: strings.TrimSpace(jsonStringValue(item["description"])),
			}
			def.BillingStatus = strings.TrimSpace(jsonStringValue(item["billing_status"]))
			if multiplier, ok := item["billing_effective_multiplier"].(float64); ok {
				value := multiplier
				def.BillingEffectiveMultiplier = &value
			}
			if params, ok := item["params"].(map[string]any); ok {
				if value, ok := positiveIntValue(params["context_window"]); ok {
					def.ContextWindow = value
				}
				if value, ok := positiveIntValue(params["max_tokens"]); ok {
					def.MaxTokens = value
				}
				if thinking, ok := params["raccoon_thinking"].(map[string]any); ok {
					def.Thinking = parseThinkingDef(thinking)
				}
			}
			entries = append(entries, def)
		}
	}
	if !foundChat {
		return nil, "", fmt.Errorf("model catalog response missing chat category")
	}
	if processed == 0 {
		return nil, "", fmt.Errorf("model catalog response has no models")
	}
	if len(entries) == 0 {
		return nil, "", fmt.Errorf("model catalog has no visible models")
	}
	return entries, strings.TrimSpace(data.DefaultModel), nil
}

// parseThinkingDef 把目录 raccoon_thinking 对象解析为思考档位声明。
// [参数] raw：raccoon_thinking 原始 map。
// [返回] *thinkingDef：解析后的思考档位声明，永不为 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-05 读取模型思考档位参数。
func parseThinkingDef(raw map[string]any) *thinkingDef {
	def := &thinkingDef{}
	if value, ok := raw["managed"].(bool); ok {
		def.Managed = value
	}
	if value, ok := raw["supported"].(bool); ok {
		def.Supported = value
	}
	if value, ok := raw["can_disable"].(bool); ok {
		def.CanDisable = value
	}
	def.DefaultLevel = strings.TrimSpace(jsonStringValue(raw["default_level"]))
	if levels, ok := raw["display_levels"].([]any); ok {
		for _, level := range levels {
			if text := strings.TrimSpace(jsonStringValue(level)); text != "" {
				def.DisplayLevels = append(def.DisplayLevels, text)
			}
		}
	}
	return def
}

// catalogModelsForAuth 返回账号的模型目录，缓存命中直接复用，未命中或过期才请求上游；
// 上游失败但存在历史缓存时回退历史缓存，避免宿主注销该账号全部模型。
// [参数] ctx：请求上下文；sa：账号凭据。
// [返回] []modelEntry：模型条目；string：默认模型；error：无历史缓存且上游失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-05 统一模型目录缓存读写与失败回退。
func catalogModelsForAuth(ctx context.Context, sa *storedAuth) ([]modelEntry, string, error) {
	key := catalogAccountKey(sa)
	if entries, defaultModel, ok := catalogCache.get(key); ok {
		return entries, defaultModel, nil
	}
	entries, defaultModel, err := fetchModelCatalog(ctx, sa)
	if err != nil {
		if stale, staleDefault, ok := catalogCache.getStale(key); ok {
			log.Printf("[%s] model catalog fetch failed for %s, using stale cache: %s", providerName, key, redactErrorMessage(err.Error()))
			return stale, staleDefault, nil
		}
		return nil, "", err
	}
	catalogCache.set(key, defaultModel, entries)
	return entries, defaultModel, nil
}

// modelCatalogSpecForAuth 按账号缓存中的目录条目返回模型规格，供 max_tokens 自适应优先读取；
// 目录条目缺字段时回退 defaultModelSpecs，未命中条目返回 false 交回前缀兜底表。
// [参数] sa：账号凭据；model：客户端模型标识。
// [返回] modelSpec：规格；bool：是否命中目录缓存。
// 最近修改时间：2026-12-21；改动原因：TASK-05 实现规格钩子使目录 params 优先于兜底表。
func modelCatalogSpecForAuth(sa *storedAuth, model string) (modelSpec, bool) {
	entry, ok := catalogCache.freshEntry(catalogAccountKey(sa), model)
	if !ok {
		return modelSpec{}, false
	}
	spec := modelSpec{
		contextWindow:            entry.ContextWindow,
		maxOutputTokens:          entry.MaxTokens,
		reasoningMaxOutputTokens: entry.MaxTokens,
	}
	if fallback, hasFallback := defaultModelSpecFor(entry.ID); hasFallback {
		if spec.contextWindow <= 0 {
			spec.contextWindow = fallback.contextWindow
		}
		if spec.maxOutputTokens <= 0 {
			spec.maxOutputTokens = fallback.maxOutputTokens
			spec.reasoningMaxOutputTokens = fallback.reasoningMaxOutputTokens
		}
		if spec.reasoningMaxOutputTokens <= 0 {
			spec.reasoningMaxOutputTokens = fallback.reasoningMaxOutputTokens
		}
	}
	return normalizeModelSpec(spec), true
}
