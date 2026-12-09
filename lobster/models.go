package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const maxCompletionTokens int64 = 32768

// modelSpec is one statically declared model. modelID is the id sent upstream;
// aliases are extra ids clients may request for the same upstream model.
type modelSpec struct {
	modelID       string
	displayName   string
	contextLength int64
}

// staticModels is the last-resort table, used only when no credential has ever
// produced a live catalog. It must stay a superset of the models the upstream
// currently serves: the host turns this catalog into the "excludable models" list
// and the global model registry, so a missing entry makes a real model
// unselectable in the management UI. Refreshed 2026-12-09 against
// GET /api/models/available (23 models live).
var staticModels = []modelSpec{
	{modelID: "deepseek-flash", displayName: "DeepSeek-V4.1-Flash", contextLength: 131072},
	{modelID: "deepseek-v4-pro", displayName: "DeepSeek-V4-Pro", contextLength: 131072},
	{modelID: "deepseek-v4-flash", displayName: "DeepSeek-V4-Flash", contextLength: 131072},
	{modelID: "deepseek-v4-flash-vision-exp", displayName: "DeepSeek-V4-Flash-Vision-Exp", contextLength: 131072},
	{modelID: "MiniMax-M4", displayName: "MiniMax-M4", contextLength: 131072},
	{modelID: "MiniMax-M3.1-Flash", displayName: "MiniMax-M3.1-Flash", contextLength: 131072},
	{modelID: "MiniMax-M3", displayName: "MiniMax-M3", contextLength: 131072},
	{modelID: "qwen4-max", displayName: "Qwen4-Max", contextLength: 131072},
	{modelID: "qwen3.8-max", displayName: "Qwen3.8-Max", contextLength: 131072},
	{modelID: "qwen3.8-flash", displayName: "Qwen3.8-Flash", contextLength: 131072},
	{modelID: "qwen3.8-omni-flash", displayName: "Qwen3.8-Omni-Flash", contextLength: 131072},
	{modelID: "qwen3.7-max", displayName: "Qwen3.7-Max", contextLength: 131072},
	{modelID: "qwen3.7-plus", displayName: "Qwen3.7-Plus", contextLength: 131072},
	{modelID: "kimi-k3.1-pro", displayName: "Kimi-K3.1-Pro", contextLength: 131072},
	{modelID: "kimi-k3.1-pro-highspeed", displayName: "Kimi-K3.1-Pro-Highspeed", contextLength: 131072},
	{modelID: "kimi-k3", displayName: "Kimi-K3", contextLength: 131072},
	{modelID: "kimi-k2.8-preview", displayName: "Kimi-K2.8-Preview", contextLength: 131072},
	{modelID: "glm-5.4", displayName: "GLM-5.4", contextLength: 131072},
	{modelID: "glm-5.3", displayName: "GLM-5.3", contextLength: 131072},
	{modelID: "glm-5.3-flash", displayName: "GLM-5.3-Flash", contextLength: 131072},
	{modelID: "glm-5.3-flashx", displayName: "GLM-5.3-FlashX", contextLength: 131072},
	{modelID: "glm-5.2", displayName: "GLM-5.2", contextLength: 131072},
	{modelID: "doubao-seed-2-1-pro-260915", displayName: "Doubao-Seed-2.1-Pro", contextLength: 131072},
}

// ---------------------------------------------------------------------------
// Dynamic model cache
// ---------------------------------------------------------------------------

type modelCacheEntry struct {
	models    []modelSpec
	fetchedAt time.Time
}

var (
	modelCacheMu sync.Mutex
	modelCache   = map[string]modelCacheEntry{}
	// modelDenied records models the upstream rejected for a given account
	// (code 40301) so they are not advertised once the cache refreshes.
	modelDeniedMu sync.Mutex
	modelDenied   = map[string]map[string]struct{}{}
)

// noteModelDenied remembers that one credential cannot use model.
func noteModelDenied(uid, model string) {
	uid = strings.ToLower(strings.TrimSpace(uid))
	model = strings.TrimSpace(model)
	if uid == "" || model == "" {
		return
	}
	modelDeniedMu.Lock()
	set := modelDenied[uid]
	if set == nil {
		set = map[string]struct{}{}
		modelDenied[uid] = set
	}
	set[model] = struct{}{}
	modelDeniedMu.Unlock()
}

func isModelDenied(uid, model string) bool {
	modelDeniedMu.Lock()
	defer modelDeniedMu.Unlock()
	set := modelDenied[strings.ToLower(strings.TrimSpace(uid))]
	if set == nil {
		return false
	}
	_, denied := set[strings.TrimSpace(model)]
	return denied
}

const modelCacheTTL = time.Hour

// modelsForAuth returns the model list for one credential, refreshing the live
// list from upstream when the cache is cold or stale. Discovery failures fall
// back to the static table so the provider never becomes unusable.
func modelsForAuth(ctx context.Context, sa *storedAuth) []modelSpec {
	key := strings.ToLower(sa.Account.UID)
	if key == "" {
		key = "default"
	}
	modelCacheMu.Lock()
	entry, ok := modelCache[key]
	modelCacheMu.Unlock()
	if ok && time.Since(entry.fetchedAt) < modelCacheTTL && len(entry.models) > 0 {
		return entry.models
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	upstream, err := newClient(currentConfig()).fetchModels(fetchCtx, sa)
	if err != nil || len(upstream) == 0 {
		if err != nil {
			logWarn("model discovery failed, using static table", map[string]any{
				"uid":   key,
				"error": truncate(err.Error(), 200),
			})
		}
		if ok && len(entry.models) > 0 {
			return entry.models
		}
		return staticModels
	}

	specs := make([]modelSpec, 0, len(upstream))
	for _, m := range upstream {
		modelID := strings.TrimSpace(m.ModelID)
		if modelID == "" {
			continue
		}
		if isModelDenied(key, modelID) || modelExcluded(modelID) {
			continue
		}
		specs = append(specs, modelSpec{
			modelID:       modelID,
			displayName:   firstNonEmpty(m.ModelName, modelID),
			contextLength: 131072,
		})
	}
	specs = dedupeSpecs(specs)
	modelCacheMu.Lock()
	modelCache[key] = modelCacheEntry{models: specs, fetchedAt: time.Now()}
	modelCacheMu.Unlock()
	return specs
}

// dedupeSpecs collapses repeated model ids while keeping first-seen order. The
// upstream catalog can list the same id twice; without this the panel picker
// renders twin rows and the host registry registers the model twice.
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

// aliasDescription explains the naming for Management Center catalog entries.
func aliasDescription(m modelSpec) string {
	if aliasFor(m.modelID) == m.modelID {
		return ""
	}
	return "LobsterAI 专属别名：上游模型 " + m.modelID + "（裸 id 归其他 provider）"
}

func toModelInfos(specs []modelSpec) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(specs))
	for _, m := range specs {
		if modelExcluded(m.modelID) {
			continue
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         aliasFor(m.modelID),
			Object:                     "model",
			OwnedBy:                    providerName,
			DisplayName:                m.displayName,
			Name:                       m.modelID, // provider-native id
			Description:                aliasDescription(m),
			SupportedGenerationMethods: []string{"chat"},
			ContextLength:              m.contextLength,
			MaxCompletionTokens:        maxCompletionTokens,
			UserDefined:                true,
		})
	}
	return out
}

// widestCachedModels returns the most complete unexpired per-credential catalog.
// The host builds the "excludable models" list and the global model registry from
// model.static, which carries no credential context, so returning the widest live
// catalog is what makes every real upstream model selectable in the panel.
func widestCachedModels() ([]modelSpec, bool) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	var best []modelSpec
	for _, entry := range modelCache {
		if len(entry.models) == 0 || time.Since(entry.fetchedAt) >= modelCacheTTL {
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

// staleCachedModels returns the most complete catalog even if expired. A failed
// refresh must not shrink the advertised model set, or the host would drop models
// that still work. Returns nil when no credential has ever been discovered.
func staleCachedModels() []modelSpec {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	var best []modelSpec
	for _, entry := range modelCache {
		if len(entry.models) > len(best) {
			best = entry.models
		}
	}
	return best
}

// staticCatalog resolves the catalog advertised through model.static:
// live cache -> one discovery attempt with any credential -> hardcoded table.
// Without the middle step a fresh process would advertise the stale hardcoded
// table until some other code path happened to populate the cache.
func staticCatalog(ctx context.Context) []modelSpec {
	if specs, ok := widestCachedModels(); ok {
		return specs
	}
	if specs := discoverWithAnyAuth(ctx); len(specs) > 0 {
		return specs
	}
	if specs := staleCachedModels(); len(specs) > 0 {
		return specs
	}
	return staticModels
}

// discoverWithAnyAuth runs one live discovery against the first usable
// credential so model.static is accurate before the host ever asks for a
// per-credential catalog.
func discoverWithAnyAuth(ctx context.Context) []modelSpec {
	entries, err := hostAuthList()
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !isLobsterAuthEntry(e) || e.Disabled || strings.TrimSpace(e.AuthIndex) == "" {
			continue
		}
		raw, errGet := hostAuthGet(e.AuthIndex)
		if errGet != nil {
			continue
		}
		sa, errParse := parseStored(raw)
		if errParse != nil {
			continue
		}
		if specs := modelsForAuth(ctx, sa); len(specs) > 0 {
			return specs
		}
	}
	return nil
}

// handleStaticModels serves the provider catalog. It prefers live discovery
// because the host derives both the global registry and the excludable-model
// list from this reply. The budget stays well under the host's registration
// patience so a slow upstream cannot stall plugin registration.
func handleStaticModels() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: toModelInfos(staticCatalog(ctx))})
}

// handleModelsForAuth serves the per-credential list, preferring live discovery.
func handleModelsForAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: toModelInfos(staticCatalog(ctx))})
	}
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   toModelInfos(modelsForAuth(context.Background(), sa)),
	})
}
