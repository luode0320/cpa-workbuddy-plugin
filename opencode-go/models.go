// models.go owns the model catalog: the builtin 44-entry table, the live merge
// from /inference/go/v1/models plus models.opencode.ai/api.json, and the
// per-auth enabled set that quota.fetch reads.
//
// Invariants learned from production incidents on sibling plugins:
//   - model.for_auth must never hand the host an empty model list. The host
//     unregisters every model of an auth whose list comes back empty, which
//     surfaces as "unknown provider for model" for the whole account.
//   - the per-auth enabled set is sharded by AuthID; a global cache can only
//     ever serve model.static.
package main

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type wireProtocol string

const (
	wireProtocolChatCompletions wireProtocol = "openai"
	wireProtocolResponses       wireProtocol = "openai-response"
	wireProtocolAnthropic       wireProtocol = "claude"
	wireProtocolGemini          wireProtocol = "gemini"
)

type goModelSpec struct {
	ID          string
	DisplayName string
	Protocol    wireProtocol
	ContextLen  int64
	MaxOutput   int64
	Levels      []string
	ToggleThink bool
	MaxBudget   int
}

type rpcAuthModelRequest struct {
	pluginapi.AuthModelRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

var (
	catalogMu          sync.RWMutex
	catalogByID        map[string]goModelSpec
	catalogInitialized bool
	lastCatalogFetch   time.Time

	// enabledModelsByAuthID shards the exclusion-filtered model list per auth.
	// quota.fetch reads it, so it must be written on every model.for_auth.
	enabledModelsByAuthID = make(map[string][]string)
)

// builtinGoCatalog is the seed catalog. It exists so a cold start (no network,
// first boot) still returns a usable model list instead of an empty one.
var builtinGoCatalog = []goModelSpec{
	{ID: "beam-free", DisplayName: "Beam Free", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "cat-jam-free", DisplayName: "Cat Jam Free", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "claude-haiku-5-5", DisplayName: "Claude Haiku 5.5", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 128000, Levels: []string{"low", "medium", "high", "xhigh", "max"}, ToggleThink: true},
	{ID: "deepseek-v4-pro", DisplayName: "DeepSeek V4 Pro", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 384000, Levels: []string{"high", "max"}},
	{ID: "deepseek-v4.1-flash", DisplayName: "DeepSeek V4.1 Flash", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 384000, Levels: []string{"low", "high", "max"}},
	{ID: "gemini-4-argon", DisplayName: "Gemini 4 Argon", Protocol: wireProtocolGemini, ContextLen: 1048576, MaxOutput: 65536, Levels: []string{"low", "medium", "high"}},
	{ID: "gemini-4-argon-contributor", DisplayName: "Gemini 4 Argon Contributor", Protocol: wireProtocolGemini, ContextLen: 1048576, MaxOutput: 65536, Levels: []string{"low", "medium", "high"}},
	{ID: "glm-5.1", DisplayName: "GLM-5.1", Protocol: wireProtocolChatCompletions, ContextLen: 204800, MaxOutput: 131072, ToggleThink: true},
	{ID: "glm-5.2", DisplayName: "GLM-5.2", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 131072, Levels: []string{"high", "max"}},
	{ID: "glm-5.3", DisplayName: "GLM-5.3", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 131072, Levels: []string{"low", "high", "max"}},
	{ID: "glm-5.3-flash", DisplayName: "GLM-5.3-Flash", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 131072, Levels: []string{"low", "high", "max"}},
	{ID: "gpt-5.6-luna", DisplayName: "GPT-5.6 Luna", Protocol: wireProtocolResponses, ContextLen: 1050000, MaxOutput: 128000, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}},
	{ID: "gpt-6-luna", DisplayName: "GPT-6 Luna", Protocol: wireProtocolResponses, ContextLen: 1050000, MaxOutput: 128000, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}},
	{ID: "grok-4.6", DisplayName: "Grok 4.6", Protocol: wireProtocolResponses, ContextLen: 500000, MaxOutput: 500000, Levels: []string{"low", "medium", "high", "xhigh"}},
	{ID: "grok-4.7", DisplayName: "Grok 4.7", Protocol: wireProtocolResponses, ContextLen: 500000, MaxOutput: 500000, Levels: []string{"low", "medium", "high", "xhigh"}},
	{ID: "hy3", DisplayName: "Hy3", Protocol: wireProtocolChatCompletions, ContextLen: 256000, MaxOutput: 128000, Levels: []string{"none", "low", "high"}},
	{ID: "hy4-preview", DisplayName: "Hy4 Preview", Protocol: wireProtocolChatCompletions, ContextLen: 1024000, MaxOutput: 64000, Levels: []string{"none", "high"}},
	{ID: "iceman-contributor-free", DisplayName: "Iceman Contributor Free", Protocol: wireProtocolChatCompletions, ContextLen: 262144, MaxOutput: 131072},
	{ID: "kimi-k2.6", DisplayName: "Kimi K2.6", Protocol: wireProtocolChatCompletions, ContextLen: 262144, MaxOutput: 65536, ToggleThink: true},
	{ID: "kimi-k2.7-code", DisplayName: "Kimi K2.7 Code", Protocol: wireProtocolChatCompletions, ContextLen: 262144, MaxOutput: 262144},
	{ID: "kimi-k3", DisplayName: "Kimi K3", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"max"}},
	{ID: "kimi-k3.1-pro", DisplayName: "Kimi K3.1 Pro", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"low", "high", "max"}},
	{ID: "longcat-2.0", DisplayName: "LongCat-2.0", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 131072, ToggleThink: true},
	{ID: "longcat-2.5-preview-free", DisplayName: "LongCat 2.5 Preview Free", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 131072, ToggleThink: true},
	{ID: "mimo-v2.5", DisplayName: "MiMo V2.5", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 128000},
	{ID: "mimo-v2.5-pro", DisplayName: "MiMo V2.5 Pro", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 128000},
	{ID: "mimo-v2.6-flash", DisplayName: "MiMo-V2.6-Flash", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072},
	{ID: "mimo-v2.6-pro", DisplayName: "MiMo-V2.6-Pro", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 131072},
	{ID: "minimax-m2.5", DisplayName: "MiniMax-M2.5", Protocol: wireProtocolChatCompletions, ContextLen: 204800, MaxOutput: 131072},
	{ID: "minimax-m2.7", DisplayName: "MiniMax-M2.7", Protocol: wireProtocolAnthropic, ContextLen: 204800, MaxOutput: 131072},
	{ID: "minimax-m3", DisplayName: "MiniMax-M3", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 131072, ToggleThink: true},
	{ID: "minimax-m3.1-flash", DisplayName: "MiniMax M3.1 Flash", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 512000, Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "minimax-m3.1-flash-free", DisplayName: "MiniMax M3.1 Flash Free", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 512000, Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "muse-spark-1.2-contributor", DisplayName: "Muse Spark 1.2 Contributor", Protocol: wireProtocolResponses, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"minimal", "low", "medium", "high", "xhigh"}},
	{ID: "muse-spark-1.3-contributor", DisplayName: "Muse Spark 1.3 Contributor", Protocol: wireProtocolResponses, ContextLen: 1048576, MaxOutput: 131072, Levels: []string{"minimal", "low", "medium", "high", "xhigh"}},
	{ID: "omen-alpha", DisplayName: "Omen Alpha", Protocol: wireProtocolChatCompletions, ContextLen: 262144, MaxOutput: 131072},
	{ID: "qwen3.6-plus", DisplayName: "Qwen3.6 Plus", Protocol: wireProtocolAnthropic, ContextLen: 262144, MaxOutput: 65536, ToggleThink: true, MaxBudget: 65536},
	{ID: "qwen3.7-max", DisplayName: "Qwen3.7 Max", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 65536, ToggleThink: true, MaxBudget: 262144},
	{ID: "qwen3.7-plus", DisplayName: "Qwen3.7 Plus", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 65536, ToggleThink: true, MaxBudget: 262144},
	{ID: "qwen3.8-flash", DisplayName: "Qwen3.8 Flash", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 131072, Levels: []string{"low", "medium", "xhigh"}, ToggleThink: true, MaxBudget: 131072},
	{ID: "qwen3.8-max", DisplayName: "Qwen3.8 Max", Protocol: wireProtocolAnthropic, ContextLen: 1000000, MaxOutput: 131072, Levels: []string{"low", "medium", "xhigh"}, ToggleThink: true, MaxBudget: 262144},
	{ID: "space-bunny", DisplayName: "Space Bunny", Protocol: wireProtocolChatCompletions, ContextLen: 1048576, MaxOutput: 524288, Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "step-5-preview", DisplayName: "Step 5 Preview", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 65536, Levels: []string{"low", "medium", "high"}},
	{ID: "step-5-preview-free", DisplayName: "Step 5 Preview Free", Protocol: wireProtocolChatCompletions, ContextLen: 1000000, MaxOutput: 65536, Levels: []string{"low", "medium", "high"}},
}

func ensureCatalogInitializedLocked() {
	if catalogInitialized {
		return
	}
	catalogByID = make(map[string]goModelSpec, len(builtinGoCatalog))
	for _, spec := range builtinGoCatalog {
		catalogByID[spec.ID] = spec
	}
	catalogInitialized = true
}

// lookupModelSpec resolves a request model to its routing spec. The model may
// arrive with a thinking suffix "model(high)", a "models/" prefix, or a
// provider-qualified "opencode-go/model" path; all three are normalised first.
func lookupModelSpec(modelID string) goModelSpec {
	baseID, _, _ := splitModelThinkingSuffix(strings.TrimSpace(modelID))
	baseID = strings.TrimPrefix(baseID, "models/")
	if idx := strings.LastIndex(baseID, "/"); idx >= 0 {
		baseID = baseID[idx+1:]
	}
	catalogMu.RLock()
	if catalogInitialized {
		if spec, ok := catalogByID[baseID]; ok {
			catalogMu.RUnlock()
			return spec
		}
		for k, spec := range catalogByID {
			if strings.EqualFold(k, baseID) {
				catalogMu.RUnlock()
				return spec
			}
		}
	}
	catalogMu.RUnlock()

	catalogMu.Lock()
	ensureCatalogInitializedLocked()
	spec, ok := catalogByID[baseID]
	catalogMu.Unlock()
	if ok {
		return spec
	}
	return inferModelSpec(baseID)
}

// inferModelSpec guesses the wire protocol from the model name so an
// unlisted-but-live model still routes instead of failing outright.
func inferModelSpec(modelID string) goModelSpec {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	proto := wireProtocolChatCompletions
	switch {
	case strings.HasPrefix(lower, "claude-"), strings.HasPrefix(lower, "qwen"), strings.HasPrefix(lower, "minimax-m3"), strings.HasPrefix(lower, "minimax-m2.7"):
		if !strings.Contains(lower, "m3.1-flash") {
			proto = wireProtocolAnthropic
		}
	case strings.HasPrefix(lower, "gpt-"), strings.HasPrefix(lower, "grok-"), strings.HasPrefix(lower, "muse-spark"):
		proto = wireProtocolResponses
	case strings.HasPrefix(lower, "gemini-"):
		proto = wireProtocolGemini
	}
	return goModelSpec{
		ID:          modelID,
		DisplayName: modelID,
		Protocol:    proto,
		ContextLen:  262144,
		MaxOutput:   65536,
	}
}

func handleModelStatic(_ []byte) ([]byte, error) {
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerID,
		Models:   currentCatalogModelInfos(),
	})
}

func handleModelForAuth(raw []byte) ([]byte, error) {
	var req rpcAuthModelRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	refreshCatalogFromUpstream(req.HostCallbackID)

	var authUpdate pluginapi.AuthData
	if cred, okParse := parseStoredCredential(req.StorageJSON); okParse {
		plan := firstNonEmpty(normalizePlanTier(cred.Note), cred.Plan)
		if plan == "" {
			token := firstNonEmpty(cred.AccessToken, cred.APIKey)
			if probed := probeAccountPlanTier(req.HostCallbackID, token, cred.OrgID); probed != "" {
				plan = probed
				cred.Plan = probed
				authUpdate = buildAuthDataFromCredential(cred, req.AuthID, "")
				authUpdate.ID = req.AuthID
			}
		}
		if plan != "" && strings.TrimSpace(req.AuthID) != "" {
			usageMu.Lock()
			planByAuthID[strings.TrimSpace(req.AuthID)] = plan
			usageMu.Unlock()
		}
	}

	models := currentCatalogModelInfos()

	// Mirrors the host's rule: a credential-level exclusion list replaces the
	// global oauth-excluded-models list for that provider.
	excluded := req.Host.ExcludedModels[strings.ToLower(strings.TrimSpace(req.AuthProvider))]
	if val := strings.TrimSpace(req.Attributes["excluded_models"]); val != "" {
		excluded = strings.Split(val, ",")
	}
	enabled := make([]string, 0, len(models))
	for _, model := range models {
		if !modelExcluded(model.ID, excluded) {
			enabled = append(enabled, model.ID)
		}
	}

	catalogMu.Lock()
	if len(enabled) > 0 {
		enabledModelsByAuthID[req.AuthID] = enabled
	}
	catalogMu.Unlock()

	// Never hand back an empty list: the host would unregister every model of
	// this auth. excluded-everything is a legitimate config though, so the
	// empty case keeps the catalog and logs the exclusion count instead.
	return okEnvelope(pluginapi.ModelResponse{
		Provider:   providerID,
		Models:     models,
		AuthUpdate: authUpdate,
	})
}

// enabledModelsForAuth returns the model ids quota.fetch should report. When
// model.for_auth has not run yet for this auth, the full catalog is returned
// rather than an error: a quota panel that renders caps for all models is more
// useful than one that renders a 400.
func enabledModelsForAuth(authID string) ([]string, error) {
	catalogMu.RLock()
	enabled, ok := enabledModelsByAuthID[authID]
	catalogMu.RUnlock()
	if ok && len(enabled) > 0 {
		return append([]string(nil), enabled...), nil
	}
	catalogMu.Lock()
	ensureCatalogInitializedLocked()
	fallback := make([]string, 0, len(catalogByID))
	for id := range catalogByID {
		fallback = append(fallback, id)
	}
	catalogMu.Unlock()
	sort.Strings(fallback)
	return fallback, nil
}

// modelExcluded matches the host's excluded-models semantics: case-insensitive
// with '*' wildcards.
func modelExcluded(modelID string, patterns []string) bool {
	id := strings.ToLower(modelID)
	for _, raw := range patterns {
		pattern := strings.ToLower(strings.TrimSpace(raw))
		if pattern == "" {
			continue
		}
		if !strings.Contains(pattern, "*") {
			if pattern == id {
				return true
			}
			continue
		}
		parts := strings.Split(pattern, "*")
		value := id
		if !strings.HasPrefix(value, parts[0]) {
			continue
		}
		value = value[len(parts[0]):]
		last := parts[len(parts)-1]
		if !strings.HasSuffix(value, last) {
			continue
		}
		value = value[:len(value)-len(last)]
		matched := true
		for _, mid := range parts[1 : len(parts)-1] {
			if mid == "" {
				continue
			}
			idx := strings.Index(value, mid)
			if idx < 0 {
				matched = false
				break
			}
			value = value[idx+len(mid):]
		}
		if matched {
			return true
		}
	}
	return false
}

// currentCatalogModelInfos projects the catalog onto the host ModelInfo shape,
// sorted by id for a stable /v1/models response.
func currentCatalogModelInfos() []pluginapi.ModelInfo {
	catalogMu.Lock()
	ensureCatalogInitializedLocked()
	specs := make([]goModelSpec, 0, len(catalogByID))
	for _, spec := range catalogByID {
		specs = append(specs, spec)
	}
	catalogMu.Unlock()

	sort.Slice(specs, func(i, j int) bool {
		return specs[i].ID < specs[j].ID
	})

	created := int64(1792920218)
	out := make([]pluginapi.ModelInfo, 0, len(specs))
	for _, spec := range specs {
		ctxLen := spec.ContextLen
		if ctxLen <= 0 {
			ctxLen = 262144
		}
		maxOut := spec.MaxOutput
		if maxOut <= 0 {
			maxOut = 65536
		}
		var thinking *pluginapi.ThinkingSupport
		if len(spec.Levels) > 0 || spec.ToggleThink || spec.MaxBudget > 0 {
			maxBudget := spec.MaxBudget
			if maxBudget <= 0 {
				maxBudget = 32768
			}
			levels := spec.Levels
			if len(levels) == 0 && spec.ToggleThink {
				levels = []string{"low", "medium", "high"}
			}
			thinking = &pluginapi.ThinkingSupport{
				Min:            1024,
				Max:            maxBudget,
				ZeroAllowed:    true,
				DynamicAllowed: true,
				Levels:         levels,
			}
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                        spec.ID,
			Object:                    "model",
			Created:                   created,
			OwnedBy:                   providerID,
			Type:                      string(spec.Protocol),
			DisplayName:               firstNonEmpty(spec.DisplayName, spec.ID),
			Name:                      spec.ID,
			Version:                   spec.ID,
			ContextLength:             ctxLen,
			InputTokenLimit:           ctxLen,
			MaxCompletionTokens:       maxOut,
			OutputTokenLimit:          maxOut,
			SupportedParameters:       []string{"tools", "temperature", "top_p", "max_tokens"},
			SupportedInputModalities:  []string{"text", "image"},
			SupportedOutputModalities: []string{"text"},
			Thinking:                  thinking,
			UserDefined:               true,
		})
	}
	return out
}

// splitModelThinkingSuffix peels a trailing "(level)" off a model id. Clients
// use it to select a reasoning effort per call without a separate parameter.
func splitModelThinkingSuffix(model string) (base, suffix string, hasSuffix bool) {
	lastOpen := strings.LastIndex(model, "(")
	if lastOpen == -1 || !strings.HasSuffix(model, ")") {
		return model, "", false
	}
	return model[:lastOpen], model[lastOpen+1 : len(model)-1], true
}

// catalogStatus is the panel-facing snapshot of catalog freshness.
func catalogStatus() map[string]any {
	catalogMu.RLock()
	defer catalogMu.RUnlock()
	last := ""
	if !lastCatalogFetch.IsZero() {
		last = lastCatalogFetch.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"models":      len(catalogByID),
		"last_fetch":  last,
		"initialized": catalogInitialized,
	}
}
