// models.go implements the ModelProvider capability: static and per-auth
// model lists, dynamic model discovery via the upstream models API, alias
// reverse resolution (client-facing alias → upstream model id), and the
// host-config oauth-excluded-models filter.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// wbModels 原为硬编码静态模型列表。现已根据需求完全去除写死模型，
// 模型完全依赖上游动态拉取（自动获取），返回 nil。
func wbModels() []pluginapi.ModelInfo {
	return nil
}

// configuredModels holds the config_yaml `models:` override. Empty means
// fall back to dynamic discovery / wbModels(). Guarded by its own RWMutex:
// configure() runs on a host RPC thread while model.static / model.for_auth
// run on other RPC threads, so the slice must never be written/read unlocked.
var (
	configuredModels   []pluginapi.ModelInfo
	configuredModelsMu sync.RWMutex
)

// setConfiguredModels 整体替换 config_yaml `models:` 覆盖列表。
//
// 释放 configuredModelsMu 之后再刷新归一表：refreshUpstreamModelIDCache 会
// 反向读 configuredModels，持写锁期间调用会自死锁。
// [参数] models：新的模型列表（非 nil 非空）
// [返回] 无
// 最近修改时间 2026-11-12（追加模型名大小写归一表刷新）
func setConfiguredModels(models []pluginapi.ModelInfo) {
	configuredModelsMu.Lock()
	configuredModels = models
	configuredModelsMu.Unlock()
	refreshUpstreamModelIDCache()
}

// clearConfiguredModels 清空覆盖，恢复动态获取 / 静态默认路径。
// [参数] 无
// [返回] 无
// 最近修改时间 2026-11-12（追加模型名大小写归一表刷新）
func clearConfiguredModels() {
	configuredModelsMu.Lock()
	configuredModels = nil
	configuredModelsMu.Unlock()
	refreshUpstreamModelIDCache()
}

// getConfiguredModels 返回当前覆盖列表的引用（调用方不得原地修改）。
// [参数] 无
// [返回] configuredModels 当前值，空切片语义为"未覆盖"
// 最近修改时间 2026-08-28 00:41:58（新增 config_yaml models 覆盖支持）
func getConfiguredModels() []pluginapi.ModelInfo {
	configuredModelsMu.RLock()
	defer configuredModelsMu.RUnlock()
	return configuredModels
}

// parseModelsConfig decodes the config_yaml `models:` list. Items may be a
// string (model id) or an object {id, name, alias, context, max_tokens,
// enabled, reasoning}; enabled=false entries are skipped. An explicit empty
// list clears the override (back to dynamic discovery / static defaults); a
// list whose entries are all malformed leaves the current value untouched so
// a bad edit never silently wipes a working override.
// [参数] v：config_yaml `models:` 的 JSON 值（字符串列表或对象列表）
// [返回] 无（内部写入 configuredModels）
// 最近修改时间 2026-08-28 00:41:58（新增 config_yaml models 覆盖支持）
func parseModelsConfig(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
	// 显式 `models: []` 表示"停止覆盖"，恢复动态获取 / 静态默认。
	if len(items) == 0 {
		clearConfiguredModels()
		return
	}
	var out []pluginapi.ModelInfo
	for _, item := range items {
		var s string
		if err := json.Unmarshal(item, &s); err == nil && strings.TrimSpace(s) != "" {
			out = append(out, modelInfoFromConfig(strings.TrimSpace(s), "", 0, 0))
			continue
		}
		var mi struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Alias     string `json:"alias"`
			Context   int64  `json:"context"`
			MaxTokens int64  `json:"max_tokens"`
			Enabled   *bool  `json:"enabled"`
			Reasoning bool   `json:"reasoning"`
		}
		if err := json.Unmarshal(item, &mi); err != nil || strings.TrimSpace(mi.ID) == "" {
			continue
		}
		if mi.Enabled != nil && !*mi.Enabled {
			continue
		}
		out = append(out, modelInfoFromConfig(strings.TrimSpace(mi.ID), strings.TrimSpace(mi.Name), mi.Context, mi.MaxTokens))
	}
	if len(out) > 0 {
		setConfiguredModels(out)
	}
}

// modelInfoFromConfig builds a ModelInfo for a config-declared model,
// normalizing fields to match the plugin's other model sources. alias /
// reasoning are accepted for schema compatibility but have no ModelInfo
// counterpart and are intentionally ignored here.
// [参数] id：模型 ID（必填）；name：显示名（空则用 id）；ctxLen：上下文长度；maxTok：最大输出 token 数
// [返回] 规范化后的 pluginapi.ModelInfo
// 最近修改时间 2026-08-28 00:41:58（新增 config_yaml models 覆盖支持）
func modelInfoFromConfig(id, name string, ctxLen, maxTok int64) pluginapi.ModelInfo {
	if name == "" {
		name = id
	}
	return pluginapi.ModelInfo{
		ID:                         id,
		Name:                       name,
		ContextLength:              ctxLen,
		MaxCompletionTokens:        maxTok,
		OwnedBy:                    providerName,
		SupportedGenerationMethods: []string{"chat"},
	}
}

// resolveModels 按优先级链求最终模型列表：动态发现 > 配置 > 静态默认。
//
// 语义（2026-09-12 优先级反转）：
//   - 动态发现**有结果**时**完全忽略** config_yaml 覆盖与静态默认：上游是
//     权威全集，动态列表即最终列表，配置不再参与合并；
//   - 动态发现无结果（无凭据 / 上游失败 / 空列表）时，才使用配置覆盖；
//   - 配置也为空时，最后回退静态默认列表。
//
// 之所以要"动态优先"：上游新增模型（如 deepseek-v4.1-flash）只能从动态发现
// 拿到；若配置优先，用户手工配过的旧列表会永久遮蔽上游新模型。配置与静态
// 列表降级为**保底**，仅在动态发现不可用时起作用。
//
// 返回新切片，不修改入参（动态列表可能来自 dynamicModelsCache 的共享底层
// 数组，原地修改会污染缓存）。
// [参数] dynamic：动态发现列表（可为空，空表示"动态不可用"）
//
//	configured：config_yaml `models:` 覆盖列表（可为空）
//	fallback：静态默认列表（wbModels()）
//
// [返回] 按优先级链选出的最终列表
// 最近修改时间 2026-09-12（由"合并去重、配置优先"反转为"动态优先、配置保底"）
func resolveModels(dynamic, configured, fallback []pluginapi.ModelInfo) []pluginapi.ModelInfo {
	// 先过滤空 ID 再看长度：只含空 ID 的动态列表语义上等于"没有结果"，
	// 不能因为它 len>0 就遮蔽配置或静态兜底。
	if dm := nonEmptyModels(dynamic); len(dm) > 0 {
		return dm
	}
	if cm := nonEmptyModels(configured); len(cm) > 0 {
		return cm
	}
	return nonEmptyModels(fallback)
}

// nonEmptyModels 过滤空 ID 条目并返回新切片，避免调用方拿到含空 ID 的列表或
// 共享底层数组（dynModelsCache / wbModels 的切片不可原地改写）。
// [参数] models：待过滤列表
// [返回] 去掉空 ID 后的新切片
// 最近修改时间 2026-09-12（随优先级反转新增，替代原合并逻辑的去重职责）
func nonEmptyModels(models []pluginapi.ModelInfo) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		if m.ID == "" {
			continue
		}
		out = append(out, m)
	}
	return out
}

// cachedDynamicModels 读取指定账号未过期的模型缓存。
//
// 无账号上下文（authID 为空）时回退到聚合视图：宿主在部分调用路径上不带
// AuthID，此时只有全局聚合结果可用。
// [参数] authID：账号标识；空串表示无账号上下文
// [返回] 缓存命中的模型列表与 true；未命中或已过期返回 nil, false
// 最近修改时间 2026-12-03（改为按账号分片）
func cachedDynamicModels(authID string) ([]pluginapi.ModelInfo, bool) {
	key := dynamicModelsCacheKey(authID)
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if key == "" {
		return widestCachedDynamicModelsLocked()
	}
	entry := dynamicModelsCache.byAccount[key]
	if entry != nil && len(entry.models) > 0 && time.Since(entry.fetched) < dynamicModelsCacheTTL {
		return entry.models, true
	}
	return nil, false
}

// widestCachedDynamicModels 返回所有账号缓存中最完整的一份，供无账号上下文的
// model.static 使用。
//
// model.static 描述插件整体可提供的模型全集，没有账号信息；取份数最多的一份
// 而非任意一份，是因为各账号清单之间存在包含关系（健康账号 ⊇ 额度耗尽账号），
// 缺失模型会让宿主的全局模型表漏项。
// [参数] 无
// [返回] 未过期缓存中模型最多的一份；全部未命中或过期时返回 nil, false
// 最近修改时间 2026-12-03（新增：分片缓存后的全局聚合视图）
func widestCachedDynamicModels() ([]pluginapi.ModelInfo, bool) {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	return widestCachedDynamicModelsLocked()
}

// widestCachedDynamicModelsLocked 是 widestCachedDynamicModels 的加锁版本。
// 调用方必须已持有 dynamicModelsCache 的读锁。
// [参数] 无
// [返回] 未过期缓存中模型最多的一份；全部未命中或过期时返回 nil, false
// 最近修改时间 2026-12-03（新增：拆出加锁版本供嵌套调用）
func widestCachedDynamicModelsLocked() ([]pluginapi.ModelInfo, bool) {
	var best []pluginapi.ModelInfo
	for _, entry := range dynamicModelsCache.byAccount {
		if entry == nil || len(entry.models) == 0 {
			continue
		}
		if time.Since(entry.fetched) >= dynamicModelsCacheTTL {
			continue
		}
		if len(entry.models) > len(best) {
			best = entry.models
		}
	}
	if len(best) == 0 {
		return nil, false
	}
	return best, true
}

// staleDynamicModels 返回指定账号最近一次成功的模型列表，忽略 TTL。
//
// 用于 stale-while-error 兜底：上游 401 / 网络抖动时，上一次成功的清单仍是
// 有效的事实——模型集合不会因为一次探测失败而消失。若此处返回空，宿主会在
// model.for_auth 收到空列表后注销该账号登记的全部模型，导致 /v1/models 里
// 模型整体消失（生产事故：unknown provider for model deepseek-v4.1-flash）。
//
// 无账号上下文时回退到聚合视图。
// [参数] authID：账号标识；空串表示无账号上下文
// [返回] 最近一次成功的模型列表；从未成功过返回 nil
// 最近修改时间 2026-12-03（新增：发现失败时的兜底）
func staleDynamicModels(authID string) []pluginapi.ModelInfo {
	key := dynamicModelsCacheKey(authID)
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if key == "" {
		best, _ := widestCachedDynamicModelsLocked()
		return best
	}
	entry := dynamicModelsCache.byAccount[key]
	if entry == nil || len(entry.models) == 0 {
		return nil
	}
	return entry.models
}

// inDynamicModelsFailWindow 判断指定账号是否处于模型发现负缓存窗口内。
//
// 窗口按账号分片：单账号 token 过期只影响该账号自身的重试节奏，
// 不应连带全池账号放弃发现（那会触发宿主按账号注销模型）。
// [参数] authID：账号标识；空串表示无账号上下文，返回 false
// [返回] true 表示窗口内，调用方应直接放弃本次上游请求
// 最近修改时间 2026-12-03（改为按账号分片）
func inDynamicModelsFailWindow(authID string) bool {
	key := dynamicModelsCacheKey(authID)
	if key == "" {
		return false
	}
	dynamicModelsFails.RLock()
	defer dynamicModelsFails.RUnlock()
	failedAt, ok := dynamicModelsFails.byAccount[key]
	if !ok || failedAt.IsZero() {
		return false
	}
	return time.Since(failedAt) < dynamicModelsFailCacheTTL
}

// callModelsAPIFn 是 callModelsAPI 的可替换入口（探活模块同款惯例），
// 供负缓存行为单测注入假上游，避免真实网络与宿主 RPC 依赖。
var callModelsAPIFn = callModelsAPI

// markDynamicModelsFailed 记录一次发现失败，开启该账号的负缓存窗口。
// [参数] authID：账号标识；空串表示无账号上下文，不记录
// [返回] 无
// 最近修改时间 2026-12-03（改为按账号分片）
func markDynamicModelsFailed(authID string) {
	key := dynamicModelsCacheKey(authID)
	if key == "" {
		return
	}
	dynamicModelsFails.Lock()
	if dynamicModelsFails.byAccount == nil {
		dynamicModelsFails.byAccount = make(map[string]time.Time)
	}
	dynamicModelsFails.byAccount[key] = time.Now()
	dynamicModelsFails.Unlock()
}

// storeDynamicModels 写入动态发现结果，并同步刷新模型名大小写归一表。
//
// 归一表必须在释放 dynamicModelsCache 写锁之后刷新：refreshUpstreamModelIDCache
// 会反向读 dynamicModelsCache，持锁调用会自死锁。
//
// 无账号上下文时写入聚合键：这类结果的语义是「插件整体可提供的模型全集」，
// 与具体账号无关，存进聚合槽可被所有查询复用。
// [参数] authID：账号标识；空串表示无账号上下文，写入聚合槽
// [参数] models：上游返回的模型列表
// [返回] 无
// 最近修改时间 2026-12-05（成功时一并解除聚合负缓存窗口；2026-12-03 改为按账号分片）
func storeDynamicModels(authID string, models []pluginapi.ModelInfo) {
	key := dynamicModelsCacheKey(authID)
	if key == "" {
		key = dynamicModelsAggregateKey
	}
	dynamicModelsCache.Lock()
	if dynamicModelsCache.byAccount == nil {
		dynamicModelsCache.byAccount = make(map[string]*dynamicModelsCacheEntry)
	}
	dynamicModelsCache.byAccount[key] = &dynamicModelsCacheEntry{models: models, fetched: time.Now()}
	dynamicModelsCache.Unlock()
	// 成功即清除该账号的负缓存窗口；任一账号成功也意味着聚合扫描
	// （fetchDynamicModelsFromAnyAuth）不必再被上一轮「全部失败」拦住。
	dynamicModelsFails.Lock()
	delete(dynamicModelsFails.byAccount, key)
	delete(dynamicModelsFails.byAccount, dynamicModelsAggregateKey)
	dynamicModelsFails.Unlock()
	refreshUpstreamModelIDCache()
}

// fetchDynamicModelsFromStorage 拉取动态模型列表，**不**在此处兜底静态列表。
//
// 返回空切片语义为"动态发现不可用"（无凭据 / 上游失败 / 空结果），由调用方
// 按 resolveModels 的优先级链回退到配置或静态默认。若这里直接返回
// wbModels()，调用方将无法区分"上游真的只有这些模型"与"上游调用失败"，
// 导致新增模型被静默遮蔽且无任何可观测信号。
// [参数] authID：账号标识，用于缓存分片与负缓存
// [参数] storageJSON：宿主传入的账号凭据 JSON
// [返回] 动态模型列表；从未成功过且本次失败时返回 nil
// 最近修改时间 2026-12-03（新增：失败回退上次成功列表 + 按账号分片）
func fetchDynamicModelsFromStorage(authID string, storageJSON []byte) []pluginapi.ModelInfo {
	if models, ok := cachedDynamicModels(authID); ok {
		return models
	}
	// 负缓存窗口内不再打上游（防风暴），但仍回退上次成功的结果。
	if inDynamicModelsFailWindow(authID) {
		return staleDynamicModels(authID)
	}
	accessToken := ""
	if len(storageJSON) > 0 {
		if tok, ok := extractAccessToken(storageJSON); ok {
			accessToken = tok
		}
	}
	if accessToken == "" {
		// 可观测性（2026-09-12）：StorageJSON 提取不到 token 是动态发现静默
		// 失效的候选根因之一，必须留痕——否则生产只能看到兜底列表而无线索。
		log.Printf("[workbuddy] models: dynamic discovery skipped, no access token in StorageJSON (len=%d)", len(storageJSON))
		return staleDynamicModels(authID)
	}
	dyn, err := callModelsAPIFn(accessToken)
	if err != nil {
		log.Printf("[workbuddy] models: dynamic discovery failed: %v", err)
		markDynamicModelsFailed(authID)
		return staleDynamicModels(authID)
	}
	if len(dyn) == 0 {
		log.Printf("[workbuddy] models: dynamic discovery returned 0 models")
		markDynamicModelsFailed(authID)
		return staleDynamicModels(authID)
	}
	log.Printf("[workbuddy] models: dynamic discovery ok: %d models", len(dyn))
	storeDynamicModels(authID, dyn)
	return dyn
}

// fetchDynamicModels calls the WorkBuddy API to get the latest model list.
// Falls back to the hardcoded list on any error.
// extractAccessToken handles both flat (CPA UI) and nested (plugin OAuth) auth file shapes.
func extractAccessToken(raw []byte) (string, bool) {
	// flat shape from CPA-Manager-Plus UI
	var flat struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(raw, &flat); err == nil && strings.TrimSpace(flat.AccessToken) != "" {
		return flat.AccessToken, true
	}
	// nested shape from plugin OAuth
	var nested storedAuth
	if err := json.Unmarshal(raw, &nested); err == nil && strings.TrimSpace(nested.Auth.AccessToken) != "" {
		return nested.Auth.AccessToken, true
	}
	return "", false
}

// realmFromToken decodes the JWT iss claim to determine the account realm.
// Global tokens have iss=...workbuddy.ai...; CN tokens have iss=...codebuddy.cn...
// Returns true if the token is Global.
func isGlobalToken(accessToken string) bool {
	parts := strings.Split(accessToken, ".")
	if len(parts) < 2 {
		return false
	}
	payload := parts[1]
	// base64url padding
	if pad := len(payload) % 4; pad != 0 {
		payload += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return false
	}
	var claims struct {
		ISS string `json:"iss"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return false
	}
	return strings.Contains(strings.ToLower(claims.ISS), "workbuddy.ai")
}

// callModelsAPI GETs /console/enterprises/personal/models from the upstream.
// Uses the shared client (connection pooling) with a per-request 15s budget;
// the shared client's own 120s timeout stays as the outer bound.
func callModelsAPI(accessToken string) ([]pluginapi.ModelInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Model discovery is per-realm: Global tokens must query workbuddy.ai,
	// not copilot.tencent.com (which 500s for Global tokens). Decode JWT iss.
	isGlobal := isGlobalToken(accessToken)
	modelsURL := endpointModels
	origin := originReferer
	if isGlobal {
		modelsURL = upstreamBaseGlobal + "/console/enterprises/personal/models"
		origin = originRefererGlobal
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("User-Agent", currentUserAgent())
	req.Header.Set("X-IDE-Version", currentIDEVersionHeader())
	resp, err := hostHTTPDo(req)
	if err != nil {
		log.Printf("[workbuddy] models: GET %s transport failed: %v", modelsURL, err)
		return nil, err
	}
	body := resp.Body
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("models API status %d", resp.StatusCode)
		log.Printf("[workbuddy] models: GET %s -> %d (aborting dynamic discovery)", modelsURL, resp.StatusCode)
		return nil, err
	}
	return parseModelsAPIResponse(body)
}

// parseModelsAPIResponse 把上游 /console/enterprises/personal/models 的响应体
// 解析为模型列表。
//
// 抽取为纯函数便于用真实上游响应做回归测试：字段名与实际响应不匹配这类问题
// 在集成路径上表现为"静默取到 0"，没有单元测试很难发现（实测上游给的是
// maxInputTokens / maxOutputTokens，而非早期假设的 contextWindow / maxTokens）。
//
// [参数] body：上游响应体原始字节
// [返回] 模型列表；HTTP 之外的结构性错误（code!=0 / 无 cli 白名单）返回 error
// 最近修改时间 2026-09-12（字段名对齐真实上游并抽取为可测纯函数）
func parseModelsAPIResponse(body []byte) ([]pluginapi.ModelInfo, error) {
	var apiResp struct {
		Code int `json:"code"`
		Data struct {
			Models []upstreamModelEntry `json:"models"`
			Agents []struct {
				Name   string   `json:"name"`
				Models []string `json:"models"`
			} `json:"agents"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, err
	}
	if apiResp.Code != 0 {
		return nil, fmt.Errorf("models API code %d", apiResp.Code)
	}
	var cliModelIDs []string
	for _, a := range apiResp.Data.Agents {
		if a.Name == "cli" {
			cliModelIDs = a.Models
			break
		}
	}
	if len(cliModelIDs) == 0 {
		return nil, fmt.Errorf("no cli agent models found")
	}
	dynMap := make(map[string]upstreamModelEntry, len(apiResp.Data.Models))
	for _, m := range apiResp.Data.Models {
		dynMap[m.ID] = m
	}
	out := make([]pluginapi.ModelInfo, 0, len(cliModelIDs))
	for _, id := range cliModelIDs {
		m, ok := dynMap[id]
		if !ok {
			continue
		}
		if m.Disabled {
			continue
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         m.ID,
			Name:                       m.Name,
			ContextLength:              m.contextLength(),
			MaxCompletionTokens:        m.maxOutputTokens(),
			OwnedBy:                    providerName,
			SupportedGenerationMethods: []string{"chat"},
		})
	}
	return out, nil
}

// upstreamModelEntry 是上游 models 数组的单个条目。
//
// 字段名以真实上游响应为准（2026-09-12 实测 copilot.tencent.com）：
// 上下文上限是 maxInputTokens / maxAllowedSize，输出上限是 maxOutputTokens。
// 旧实现读 contextWindow / maxTokens —— 这两个字段上游从不返回，导致
// 所有动态模型的 ContextLength / MaxCompletionTokens 恒为 0。
type upstreamModelEntry struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Disabled           bool            `json:"disabled"`
	MaxInputTokens     *int64          `json:"maxInputTokens"`
	MaxOutputTokens    *int64          `json:"maxOutputTokens"`
	MaxAllowedSize     *int64          `json:"maxAllowedSize"`
	MaxContextLength   *int64          `json:"maxContextLength"`
	ContextWindow      json.RawMessage `json:"contextWindow"`
	MaxTokens          *int64          `json:"maxTokens"`
	MaxCompletionToken *int64          `json:"maxCompletionTokens"`
}

// firstPositive 返回第一个非 nil 且为正数的值，全无时返回 0。
// [参数] vals：候选值指针列表（按优先级排列）
// [返回] 首个有效值；都不满足时 0
// 最近修改时间 2026-09-12（随字段名对齐新增，兼容新旧字段形态）
func firstPositive(vals ...*int64) int64 {
	for _, v := range vals {
		if v != nil && *v > 0 {
			return *v
		}
	}
	return 0
}

// contextWindowVal 尝试从 ContextWindow 解析出有效长度值。
// 兼容整型（如 1000000）或复合对象（如 {"defaultLength": 300000, "supportedLengths": [300000, 1000000]}）。
func (m upstreamModelEntry) contextWindowVal() *int64 {
	if len(m.ContextWindow) == 0 {
		return nil
	}
	var n int64
	if err := json.Unmarshal(m.ContextWindow, &n); err == nil && n > 0 {
		return &n
	}
	var cw struct {
		DefaultLength    *int64  `json:"defaultLength"`
		SupportedLengths []int64 `json:"supportedLengths"`
	}
	if err := json.Unmarshal(m.ContextWindow, &cw); err == nil {
		var maxLen int64
		for _, v := range cw.SupportedLengths {
			if v > maxLen {
				maxLen = v
			}
		}
		if maxLen > 0 {
			return &maxLen
		}
		if cw.DefaultLength != nil && *cw.DefaultLength > 0 {
			return cw.DefaultLength
		}
	}
	return nil
}

// contextLength 取上下文上限，优先真实字段，兼容旧字段别名。
// [参数] 无（接收者为上游条目）
// [返回] 上下文长度；缺失时 0
// 最近修改时间 2026-09-18（兼容上游 contextWindow 对象与数值双形态）
func (m upstreamModelEntry) contextLength() int64 {
	if v := firstPositive(m.MaxInputTokens, m.MaxAllowedSize, m.MaxContextLength, m.contextWindowVal()); v > 0 {
		return v
	}
	// 上游未上报上下文长度时用高估值兜底：低估会让客户端误判上下文不足而
	// 提前截断历史，高估只会让客户端多塞一些再被上游按真实值拒绝。
	return defaultContextWindow
}

// maxOutputTokens 取最大输出 token 数，优先真实字段，兼容旧字段别名。
//
// 2026-11-07 按社区共识改造：原样透传上游给出的值，不再与统一上限比较后
// 抬升至 128000，也不再套 32768 地板。旧实现会把上游如实上报的 32000
// 覆盖成 128000（虚报 4 倍），掩盖了「多数模型真实输出上限就是 32K」这一
// 社区实测事实。上游未提供时返回 0（元信息如实缺省），不猜值。
// [参数] 无（接收者为上游条目）
// [返回] 最大输出 token 数；缺失时 0
// 最近修改时间 2026-11-07（删除统一上限与地板抬升）
func (m upstreamModelEntry) maxOutputTokens() int64 {
	return firstPositive(m.MaxOutputTokens, m.MaxCompletionToken, m.MaxTokens)
}

func cacheModelAliases(host pluginapi.HostConfigSummary) {
	entries := host.OAuthModelAlias[providerName]
	if len(entries) == 0 {
		// Host may key the channel case-insensitively; fall back to a scan.
		for channel, list := range host.OAuthModelAlias {
			if strings.EqualFold(strings.TrimSpace(channel), providerName) {
				entries = list
				break
			}
		}
	}
	byAlias := make(map[string]string, len(entries))
	for _, e := range entries {
		name := strings.TrimSpace(e.Name)
		alias := strings.TrimSpace(e.Alias)
		if name == "" || alias == "" || strings.EqualFold(name, alias) {
			continue
		}
		byAlias[strings.ToLower(alias)] = name
	}
	modelAliasCache.Lock()
	modelAliasCache.byAlias = byAlias
	modelAliasCache.Unlock()
}

// upstreamModelIDCache 保存「小写 → 上游真实注册 ID」归一表，供
// canonicalUpstreamModelID 把客户端随意大小写的模型名折叠回上游注册时的
// 精确大小写。上游 CodeBuddy 的模型 ID 大小写敏感：请求 DeepSeek-V4-Pro
// 时上游返回 11102 model service info not found，只有 deepseek-v4-pro 可用。
// 数据源与 resolveModels 的优先级链一致（动态发现 + config_yaml 覆盖）。
var upstreamModelIDCache struct {
	sync.RWMutex
	byLower map[string]string
}

// refreshUpstreamModelIDCache 重建模型 ID 归一表。
//
// 调用时机：动态模型列表写入 / 清空、config_yaml models 覆盖变更。
// 重建而非增量写入，保证列表整体替换后不残留已下线的旧 ID。
// 先取齐两份数据再拿写锁，避免与 configuredModelsMu / dynamicModelsCache
// 形成嵌套持锁。
// [参数] 无
// [返回] 无
// 最近修改时间 2026-11-12（新增：模型名大小写归一）
func refreshUpstreamModelIDCache() {
	byLower := make(map[string]string)
	collect := func(models []pluginapi.ModelInfo) {
		for _, m := range models {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				continue
			}
			byLower[strings.ToLower(id)] = id
		}
	}
	collect(getConfiguredModels())
	dynamicModelsCache.RLock()
	for _, entry := range dynamicModelsCache.byAccount {
		if entry != nil {
			collect(entry.models)
		}
	}
	dynamicModelsCache.RUnlock()
	upstreamModelIDCache.Lock()
	upstreamModelIDCache.byLower = byLower
	upstreamModelIDCache.Unlock()
}

// canonicalUpstreamModelID 把模型名折回上游注册时的精确大小写。
//
// 归一表未命中时原样返回：上游模型列表尚未拉取（无凭据 / 发现失败）时
// 归一表为空，此时保持透传语义，绝不猜测大小写。
// [参数] model：待归一的模型名，允许带首尾空白
// [返回] 归一表中记录的注册 ID；未命中时返回去空白后的原值
// 最近修改时间 2026-11-12（新增：模型名大小写归一）
func canonicalUpstreamModelID(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return model
	}
	upstreamModelIDCache.RLock()
	id, ok := upstreamModelIDCache.byLower[strings.ToLower(m)]
	upstreamModelIDCache.RUnlock()
	if ok {
		return id
	}
	// 归一表未命中：只去空白后原样返回，绝不猜测大小写。
	return m
}

// resolveUpstreamModel maps an aliased requested model back to the real
// upstream model ID. Returns the input unchanged when nothing matches.
//
// 2026-11-12：alias 表按小写索引，反向解析出的目标名与原始模型名都要再经
// canonicalUpstreamModelID 折叠大小写——客户端发来的 DeepSeek-V4-Pro 与上游
// 注册的 deepseek-v4-pro 只差大小写，alias 表里没有这条记录，旧实现直接透传，
// 上游返回 11102 后插件按账号级故障逐个换号，把一次拼写问题放大成整池遍历。
func resolveUpstreamModel(model string, attributes map[string]string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return model
	}
	key := strings.ToLower(m)
	if name, ok := parseModelAliasAttribute(attributes)[key]; ok {
		return canonicalUpstreamModelID(name)
	}
	modelAliasCache.RLock()
	name, ok := modelAliasCache.byAlias[key]
	modelAliasCache.RUnlock()
	if ok {
		return canonicalUpstreamModelID(name)
	}
	return canonicalUpstreamModelID(m)
}

// parseModelAliasAttribute decodes a per-auth alias override from auth
// attributes. Accepts JSON ([{"name":...,"alias":...}] or {alias:name}) or
// comma-separated "alias=name" pairs.
func parseModelAliasAttribute(attributes map[string]string) map[string]string {
	if len(attributes) == 0 {
		return nil
	}
	raw := ""
	for _, k := range []string{"model_alias", "model-alias", "oauth-model-alias"} {
		if v := strings.TrimSpace(attributes[k]); v != "" {
			raw = v
			break
		}
	}
	if raw == "" {
		return nil
	}
	out := make(map[string]string)
	add := func(name, alias string) {
		name, alias = strings.TrimSpace(name), strings.TrimSpace(alias)
		if name != "" && alias != "" && !strings.EqualFold(name, alias) {
			out[strings.ToLower(alias)] = name
		}
	}
	if strings.HasPrefix(raw, "[") {
		var list []struct {
			Name  string `json:"name"`
			Alias string `json:"alias"`
		}
		if json.Unmarshal([]byte(raw), &list) == nil {
			for _, e := range list {
				add(e.Name, e.Alias)
			}
			return out
		}
	}
	if strings.HasPrefix(raw, "{") {
		var m map[string]string
		if json.Unmarshal([]byte(raw), &m) == nil {
			for alias, name := range m {
				add(name, alias)
			}
			return out
		}
	}
	for _, pair := range strings.Split(raw, ",") {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) == 2 {
			add(kv[1], kv[0])
		}
	}
	return out
}

// filterExcludedModels removes models listed in oauth-excluded-models for
// the workbuddy provider. The host passes this config via HostConfigSummary.
func filterExcludedModels(models []pluginapi.ModelInfo, host pluginapi.HostConfigSummary) []pluginapi.ModelInfo {
	if len(host.ExcludedModels) == 0 {
		return models
	}
	// Try exact provider match, then case-insensitive scan.
	excluded := host.ExcludedModels[providerName]
	if len(excluded) == 0 {
		for channel, list := range host.ExcludedModels {
			if strings.EqualFold(strings.TrimSpace(channel), providerName) {
				excluded = list
				break
			}
		}
	}
	if len(excluded) == 0 {
		return models
	}
	excludeSet := make(map[string]struct{}, len(excluded))
	for _, m := range excluded {
		excludeSet[strings.ToLower(strings.TrimSpace(m))] = struct{}{}
	}
	// Use a fresh slice — models[:0] would alias the input's backing array,
	// which may be the dynamicModelsCache's own slice. Mutating it in place
	// would corrupt the cache for subsequent callers (P0 bug: after one
	// filterExcludedModels call, cache returns the filtered list as the
	// "full" list on the next fetch).
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		if _, skip := excludeSet[strings.ToLower(m.ID)]; skip {
			continue
		}
		out = append(out, m)
	}
	return out
}

// publishUsage reports one upstream attempt into CPAMP request monitoring.
// requestedModel is client-facing (may be alias); upstreamModel is resolved.

// handleModelStatic 返回宿主要求的全局模型列表。
//
// 优先级链与 handleModelForAuth 一致（动态 > 配置 > 静态默认）：
// 静态默认已去除硬编码写死模型，完全依赖动态获取；
// StaticModelRequest 不带账号凭据，因此优先命中已有缓存（5 分钟 TTL）；
// 缓存未命中时，尝试读取宿主已有有效凭据主动拉取一次上游模型并写入缓存；
// 动态与配置均不可用时返回空列表。
// [参数] raw：宿主传入的 StaticModelRequest
// [返回] 成功 envelope；请求解析失败时返回错误
// 最近修改时间 2026-09-18（去除写死模型，静态路径未命中缓存时尝试通过已有凭据主动拉取）
func handleModelStatic(raw []byte) ([]byte, error) {
	var req pluginapi.StaticModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	cacheModelAliases(req.Host)
	models := resolveModels(dynamicModelsFromCacheOrAuth(), getConfiguredModels(), wbModels())
	models = filterExcludedModels(models, req.Host)
	return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: models})
}

// dynamicModelsFromCache 只读返回未过期的动态模型缓存，不触发上游请求。
// 供 model.static 这类没有账号凭据的路径使用。
// [参数] 无
// [返回] 缓存中的模型列表；无有效缓存时返回 nil
// 最近修改时间 2026-09-12（随 handleModelStatic 接入动态发现新增）
func dynamicModelsFromCache() []pluginapi.ModelInfo {
	if models, ok := widestCachedDynamicModels(); ok {
		return models
	}
	return nil
}

// dynamicModelsFromCacheOrAuth 优先使用未过期缓存；若缓存未命中，尝试从宿主已有的有效凭据拉取一次并写入缓存。
func dynamicModelsFromCacheOrAuth() []pluginapi.ModelInfo {
	if models, ok := widestCachedDynamicModels(); ok {
		return models
	}
	return fetchDynamicModelsFromAnyAuth()
}

// fetchDynamicModelsFromAnyAuth 在没有显式传入凭据的场景下（如 model.static），
// 尝试通过宿主 auth 列表读取任意可用 workbuddy 账号的 AccessToken 拉取动态模型并写入缓存。
// [参数] 无
// [返回] 动态模型列表；负缓存窗口内或全部失败时返回 nil，由调用方按 resolveModels 回退配置/静态列表
// 最近修改时间 2026-12-05（修复：聚合路径补回负缓存窗口，全败后窗口内不再逐账号重扫）
func fetchDynamicModelsFromAnyAuth() []pluginapi.ModelInfo {
	// 有未过期的账号缓存时直接复用最完整的一份，不触发上游请求。
	if models, ok := widestCachedDynamicModels(); ok {
		return models
	}
	// 负缓存窗口内不重扫（OOM 风暴防护）。聚合扫描以 dynamicModelsAggregateKey
	// 记账：窗口按账号分片后，空串既查不到也记不上窗口，全部账号失败时宿主每次
	// model.static 都会把全部账号逐个重扫一遍。
	if inDynamicModelsFailWindow(dynamicModelsAggregateKey) {
		return nil
	}
	files, err := hostAuthListFn()
	if err != nil || len(files) == 0 {
		return nil
	}
	attempted := 0
	// 优先挑选未禁用的账号
	for _, f := range files {
		if f.Disabled {
			continue
		}
		sa, err := hostAuthGetFn(f.AuthIndex)
		if err != nil || sa == nil || sa.Auth.AccessToken == "" {
			continue
		}
		attempted++
		dyn, err := callModelsAPIFn(sa.Auth.AccessToken)
		if err == nil && len(dyn) > 0 {
			storeDynamicModels(f.AuthIndex, dyn)
			return dyn
		}
	}
	// 若未禁用的账号拉取失败，回退尝试其它账号
	for _, f := range files {
		if !f.Disabled {
			continue
		}
		sa, err := hostAuthGetFn(f.AuthIndex)
		if err != nil || sa == nil || sa.Auth.AccessToken == "" {
			continue
		}
		attempted++
		dyn, err := callModelsAPIFn(sa.Auth.AccessToken)
		if err == nil && len(dyn) > 0 {
			storeDynamicModels(f.AuthIndex, dyn)
			return dyn
		}
	}
	if attempted > 0 {
		markDynamicModelsFailed(dynamicModelsAggregateKey)
	}
	return nil
}

// handleModelForAuth 返回指定账号的模型列表，优先级为动态 > 配置 > 静态默认。
// [参数] raw：宿主传入的 AuthModelRequest（含 StorageJSON 凭据）
// [返回] 成功 envelope；请求解析失败时返回错误
// 最近修改时间 2026-09-12（优先级由"配置优先合并"反转为"动态优先、配置保底"）
func handleModelForAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	// Always return the plugin's canonical provider key. The host skips any
	// response whose Provider doesn't match the auth's provider, so echoing
	// req.AuthProvider back would silently drop the model list whenever the
	// auth file carries a non-canonical provider string.
	cacheModelAliases(req.Host)
	models := resolveModels(fetchDynamicModelsFromStorage(req.AuthID, req.StorageJSON), getConfiguredModels(), wbModels())
	models = filterExcludedModels(models, req.Host)
	return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: models})
}

// authModelsForIndex 返回指定账号当前可用的模型列表，供面板「测试」弹窗选择。
//
// 复用账号级动态发现链路：优先未过期缓存，未命中时用该账号凭据实时拉取；
// 末尾追加随机兜底模型，保证上游瞬时失败时弹窗仍有一个可测选项。
//
// [参数] authIndex：宿主账号索引。
// [返回] 去重后的模型 ID 列表；账号凭据不可用时返回 nil。
// 最近修改时间 2026-10-09（新增测试按钮指定模型选择支持）
func authModelsForIndex(authIndex string) []string {
	sa, err := hostAuthGet(authIndex)
	if err != nil || sa == nil {
		return nil
	}
	models := dynamicModelsFromCacheOrAuth()
	if len(models) == 0 && strings.TrimSpace(sa.Auth.AccessToken) != "" {
		if dyn, ferr := callModelsAPI(sa.Auth.AccessToken); ferr == nil && len(dyn) > 0 {
			storeDynamicModels(authIndex, dyn)
			models = dyn
		}
	}
	seen := make(map[string]struct{}, len(models)+1)
	out := make([]string, 0, len(models)+1)
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if fallback := pickRandomWorkbuddyModel(sa); fallback != "" {
		if _, ok := seen[fallback]; !ok {
			out = append(out, fallback)
		}
	}
	return out
}

// handleModelsQuery 返回指定账号当前可用模型列表，供面板「测试」弹窗选择。
//
// [参数] req：管理请求，query 参数 auth_index 指定账号。
// [返回] {models:[...]}；缺少 auth_index 时返回 {error}。
// 最近修改时间 2026-10-09（新增测试按钮指定模型选择支持）
func handleModelsQuery(req pluginapi.ManagementRequest) map[string]any {
	authIndex := ""
	if vals := req.Query["auth_index"]; len(vals) > 0 {
		authIndex = strings.TrimSpace(vals[0])
	}
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	return map[string]any{"models": authModelsForIndex(authIndex)}
}
