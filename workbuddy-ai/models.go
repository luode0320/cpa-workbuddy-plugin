package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// wbModels 原为硬编码静态模型列表。现已根据规范彻底去除写死模型，
// 模型完全依赖上游动态拉取（自动获取），返回 nil。
func wbModels() []pluginapi.ModelInfo {
	return nil
}

var (
	configuredModels   []pluginapi.ModelInfo
	configuredModelsMu sync.RWMutex
)

func setConfiguredModels(models []pluginapi.ModelInfo) {
	configuredModelsMu.Lock()
	configuredModels = models
	configuredModelsMu.Unlock()
}

func clearConfiguredModels() {
	configuredModelsMu.Lock()
	configuredModels = nil
	configuredModelsMu.Unlock()
}

func getConfiguredModels() []pluginapi.ModelInfo {
	configuredModelsMu.RLock()
	defer configuredModelsMu.RUnlock()
	return configuredModels
}

func parseModelsConfig(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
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
			Context   int64  `json:"context"`
			MaxTokens int64  `json:"max_tokens"`
			Enabled   *bool  `json:"enabled"`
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

// resolveModels 按优先级链解析最终模型列表：动态拉取 > config_yaml 覆盖 > 静态兜底(nil)。
// 动态拉取或配置有值时直接返回该列表；未配置且动态不可用时返回空切片，严禁注入硬编码写死模型。
func resolveModels(dynamic, configured, fallback []pluginapi.ModelInfo) []pluginapi.ModelInfo {
	if dm := nonEmptyModels(dynamic); len(dm) > 0 {
		return dm
	}
	if cm := nonEmptyModels(configured); len(cm) > 0 {
		return cm
	}
	return nonEmptyModels(fallback)
}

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
	if entry == nil || len(entry.models) == 0 || time.Since(entry.fetched) > dynamicModelsCacheTTL {
		return nil, false
	}
	out := make([]pluginapi.ModelInfo, len(entry.models))
	copy(out, entry.models)
	return out, true
}

// widestCachedDynamicModels 返回所有账号缓存中最完整的一份，供无账号上下文的
// model.static 使用。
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
		if time.Since(entry.fetched) > dynamicModelsCacheTTL {
			continue
		}
		if len(entry.models) > len(best) {
			best = entry.models
		}
	}
	if len(best) == 0 {
		return nil, false
	}
	out := make([]pluginapi.ModelInfo, len(best))
	copy(out, best)
	return out, true
}

// staleDynamicModels 返回指定账号最近一次成功的模型列表，忽略 TTL。
//
// 用于 stale-while-error 兜底：上游 401 / 网络抖动时，上一次成功的清单仍是
// 有效的事实。若此处返回空，宿主会在 model.for_auth 收到空列表后注销该账号
// 登记的全部模型，导致 /v1/models 里模型整体消失（生产 2026-12-03 事故）。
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
	out := make([]pluginapi.ModelInfo, len(entry.models))
	copy(out, entry.models)
	return out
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

// storeDynamicModels 写入动态发现结果。
//
// 无账号上下文时写入聚合键：这类结果的语义是「插件整体可提供的模型全集」，
// 与具体账号无关，存进聚合槽可被所有查询复用。
// [参数] authID：账号标识；空串表示无账号上下文，写入聚合槽
// [参数] models：上游返回的模型列表
// [返回] 无
// 最近修改时间 2026-12-03（改为按账号分片）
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
	// 成功即清除该账号的负缓存窗口。
	dynamicModelsFails.Lock()
	delete(dynamicModelsFails.byAccount, key)
	dynamicModelsFails.Unlock()
}

// upstreamModelEntry 承载 models 接口返回的单个条目，兼容驼峰、下划线及对象形式。
type upstreamModelEntry struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Disabled           bool            `json:"disabled"`
	Status             string          `json:"status"`
	MaxInputTokens     *int64          `json:"maxInputTokens"`
	MaxOutputTokens    *int64          `json:"maxOutputTokens"`
	MaxAllowedSize     *int64          `json:"maxAllowedSize"`
	MaxContextLength   *int64          `json:"maxContextLength"`
	ContextWindow      json.RawMessage `json:"contextWindow"`
	MaxTokens          *int64          `json:"maxTokens"`
	MaxCompletionToken *int64          `json:"maxCompletionTokens"`

	// 兼容蛇形命名
	MaxInputTokensSnake     *int64 `json:"max_input_tokens"`
	MaxOutputTokensSnake    *int64 `json:"max_output_tokens"`
	MaxTokensSnake          *int64 `json:"max_tokens"`
	RecommendedContextSnake *int64 `json:"recommended_context"`
}

func firstPositive(vals ...*int64) int64 {
	for _, v := range vals {
		if v != nil && *v > 0 {
			return *v
		}
	}
	return 0
}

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

func (m upstreamModelEntry) contextLength() int64 {
	if v := firstPositive(m.MaxInputTokens, m.MaxAllowedSize, m.MaxContextLength, m.contextWindowVal(), m.MaxInputTokensSnake, m.RecommendedContextSnake); v > 0 {
		return v
	}
	// 上游未上报上下文长度时用高估值兜底：低估会让客户端误判上下文不足而
	// 提前截断历史，高估只会让客户端多塞一些再被上游按真实值拒绝。
	return defaultContextWindow
}

// maxOutputTokens 原样透传上游给出的输出上限。
// 2026-11-07 按社区共识改造：不再抬升至统一 128000，也不再套 32768 地板。
// 旧实现会把上游如实上报的 32000 覆盖成 128000（虚报 4 倍），掩盖「多数模型
// 真实输出上限就是 32K」这一社区实测事实。上游未提供时返回 0，不猜值。
func (m upstreamModelEntry) maxOutputTokens() int64 {
	return firstPositive(m.MaxOutputTokens, m.MaxCompletionToken, m.MaxTokens, m.MaxOutputTokensSnake, m.MaxTokensSnake)
}

func parseModelsAPIResponse(body []byte) ([]pluginapi.ModelInfo, error) {
	var rawEnvelope struct {
		Code int `json:"code"`
		Data struct {
			List   []upstreamModelEntry `json:"list"`
			Models []upstreamModelEntry `json:"models"`
			Agents []struct {
				Name   string   `json:"name"`
				Models []string `json:"models"`
			} `json:"agents"`
			Agent struct {
				Agents []struct {
					Name   string   `json:"name"`
					Models []string `json:"models"`
				} `json:"agents"`
			} `json:"agent"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &rawEnvelope); err != nil {
		return nil, err
	}
	if rawEnvelope.Code != 0 {
		return nil, fmt.Errorf("models API code %d", rawEnvelope.Code)
	}

	agents := rawEnvelope.Data.Agents
	if len(agents) == 0 && len(rawEnvelope.Data.Agent.Agents) > 0 {
		agents = rawEnvelope.Data.Agent.Agents
	}

	var cliModelIDs []string
	for _, a := range agents {
		if a.Name == "cli" {
			cliModelIDs = a.Models
			break
		}
	}

	var out []pluginapi.ModelInfo
	seen := make(map[string]struct{})

	addEntry := func(m upstreamModelEntry) {
		if m.ID == "" || m.Disabled || strings.EqualFold(m.Status, "offline") || strings.EqualFold(m.Status, "disabled") {
			return
		}
		lower := strings.ToLower(m.ID)
		if _, exists := seen[lower]; exists {
			return
		}
		seen[lower] = struct{}{}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         m.ID,
			Name:                       name,
			ContextLength:              m.contextLength(),
			MaxCompletionTokens:        m.maxOutputTokens(),
			OwnedBy:                    providerName,
			SupportedGenerationMethods: []string{"chat"},
		})
		if lower == "default-model" || lower == "default" {
			if _, exists := seen["auto"]; !exists {
				seen["auto"] = struct{}{}
				out = append(out, pluginapi.ModelInfo{
					ID:                         "auto",
					Name:                       "Auto",
					ContextLength:              m.contextLength(),
					MaxCompletionTokens:        m.maxOutputTokens(),
					OwnedBy:                    providerName,
					SupportedGenerationMethods: []string{"chat"},
				})
			}
		}
	}

	if len(cliModelIDs) > 0 {
		modelMap := make(map[string]upstreamModelEntry, len(rawEnvelope.Data.Models))
		for _, m := range rawEnvelope.Data.Models {
			modelMap[m.ID] = m
		}
		for _, id := range cliModelIDs {
			if m, ok := modelMap[id]; ok {
				addEntry(m)
			}
		}
	} else {
		for _, m := range rawEnvelope.Data.Models {
			addEntry(m)
		}
		for _, m := range rawEnvelope.Data.List {
			addEntry(m)
		}
	}

	return out, nil
}

func fetchModelsFromURL(accessToken, targetURL string) ([]pluginapi.ModelInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", originReferer)
	req.Header.Set("Referer", originReferer+"/")
	req.Header.Set("User-Agent", currentUserAgent())
	req.Header.Set("X-IDE-Version", currentIDEVersionHeader())
	resp, err := hostHTTPDo(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models API status %d", resp.StatusCode)
	}
	return parseModelsAPIResponse(resp.Body)
}

func callModelsAPI(accessToken, enterpriseID string) ([]pluginapi.ModelInfo, error) {
	if enterpriseID != "" {
		targetURL := upstreamBase + "/console/enterprises/" + enterpriseID + "/config/models"
		if models, err := fetchModelsFromURL(accessToken, targetURL); err == nil && len(models) > 0 {
			return models, nil
		}
	}
	return fetchModelsFromURL(accessToken, endpointModels)
}

func extractAuthInfo(raw []byte) (string, string, bool) {
	var flat struct {
		AccessToken  string `json:"accessToken"`
		EnterpriseID string `json:"enterpriseId"`
	}
	token := ""
	entID := ""
	if err := json.Unmarshal(raw, &flat); err == nil {
		token = strings.TrimSpace(flat.AccessToken)
		entID = strings.TrimSpace(flat.EnterpriseID)
	}
	var nested storedAuth
	if err := json.Unmarshal(raw, &nested); err == nil {
		if token == "" {
			token = strings.TrimSpace(nested.Auth.AccessToken)
		}
		if entID == "" {
			entID = strings.TrimSpace(nested.Account.EnterpriseID)
		}
	}
	return token, entID, token != ""
}

// fetchDynamicModelsFromStorage 用请求自带凭据拉取动态模型列表。
//
// ⚠️ 发现失败时**回退到该账号上一次成功的列表**（stale-while-error），不返回空：
// 宿主在 model.for_auth 拿到空列表时会注销该账号登记的全部模型
// （sdk/cliproxy/service_models.go 的 unregisterModelsForAuthFenced），
// 表现为 /v1/models 里模型整体消失、客户端报 "unknown provider for model"。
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
	enterpriseID := ""
	if len(storageJSON) > 0 {
		if tok, ent, ok := extractAuthInfo(storageJSON); ok {
			accessToken = tok
			enterpriseID = ent
		}
	}
	if accessToken == "" {
		log.Printf("[workbuddy-ai] models: dynamic discovery skipped, no access token in StorageJSON (len=%d)", len(storageJSON))
		return staleDynamicModels(authID)
	}
	dyn, err := callModelsAPIFn(accessToken, enterpriseID)
	if err != nil || len(dyn) == 0 {
		log.Printf("[workbuddy-ai] models: dynamic discovery failed (err=%v, count=%d)", err, len(dyn))
		markDynamicModelsFailed(authID)
		return staleDynamicModels(authID)
	}
	log.Printf("[workbuddy-ai] models: dynamic discovery ok: %d models", len(dyn))
	storeDynamicModels(authID, dyn)
	return dyn
}

// dynamicModelsFromCacheOrAuth 优先读缓存，未命中时逐账号拉取一次。
// [参数] 无
// [返回] 动态模型列表；负缓存窗口内或全部失败时返回已有缓存聚合视图
// 最近修改时间 2026-12-03（失败时回退已有缓存，不再返回空）
func dynamicModelsFromCacheOrAuth() []pluginapi.ModelInfo {
	if models, ok := widestCachedDynamicModels(); ok {
		return models
	}
	files, err := hostAuthList()
	if err != nil || len(files) == 0 {
		return nil
	}
	attempted := 0
	for _, f := range files {
		if f.Disabled {
			continue
		}
		sa, err := hostAuthGet(f.AuthIndex)
		if err != nil || sa == nil || sa.Auth.AccessToken == "" {
			continue
		}
		attempted++
		dyn, err := callModelsAPIFn(sa.Auth.AccessToken, sa.Account.EnterpriseID)
		if err == nil && len(dyn) > 0 {
			storeDynamicModels(f.AuthIndex, dyn)
			return dyn
		}
	}
	if attempted > 0 {
		markDynamicModelsFailed("")
	}
	return nil
}

func filterExcludedModels(models []pluginapi.ModelInfo, host pluginapi.HostConfigSummary) []pluginapi.ModelInfo {
	if len(host.ExcludedModels) == 0 {
		return models
	}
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
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		if _, skip := excludeSet[strings.ToLower(m.ID)]; skip {
			continue
		}
		out = append(out, m)
	}
	return out
}

func cacheModelAliases(host pluginapi.HostConfigSummary) {
	entries := host.OAuthModelAlias[providerName]
	if len(entries) == 0 {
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

func resolveUpstreamModel(model string, authAttrs map[string]string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return model
	}
	lower := strings.ToLower(model)
	if lower == "auto" {
		return "default-model"
	}
	for _, k := range []string{"model_alias", "model-alias", "oauth-model-alias"} {
		if mapping, ok := authAttrs[k]; ok {
			var m map[string]string
			if err := json.Unmarshal([]byte(mapping), &m); err == nil {
				for a, r := range m {
					if strings.ToLower(strings.TrimSpace(a)) == lower {
						return strings.TrimSpace(r)
					}
				}
			}
		}
	}
	modelAliasCache.RLock()
	defer modelAliasCache.RUnlock()
	if realID, ok := modelAliasCache.byAlias[lower]; ok && realID != "" {
		return realID
	}
	return model
}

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

func handleModelForAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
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
		if dyn, ferr := callModelsAPI(sa.Auth.AccessToken, sa.Account.EnterpriseID); ferr == nil && len(dyn) > 0 {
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
