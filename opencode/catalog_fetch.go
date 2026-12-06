// catalog_fetch.go refreshes the model catalog from two upstream sources:
//
//  1. {inference}/v1/models        -- the authoritative live id list for this plan
//  2. models.opencode.ai/api.json  -- rich metadata (display name, context limit,
//     reasoning options, npm provider) keyed by provider section
//
// The merge is additive: the builtin table is the floor, upstream only enriches
// it. A failed fetch therefore degrades to the builtin catalog rather than
// clearing it.
package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const (
	// catalogRefreshInterval throttles upstream catalog fetches. model.for_auth
	// runs on every auth load, so without this the plugin would hammer the
	// models endpoint on every restart.
	catalogRefreshInterval = 10 * time.Minute
	// modelsDevURL is the community-maintained metadata index OpenCode publishes.
	modelsDevURL = "https://models.opencode.ai/api.json"
)

// modelsDevEntry is one model record inside models.opencode.ai/api.json.
type modelsDevEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider struct {
		NPM string `json:"npm"`
		API string `json:"api"`
	} `json:"provider"`
	Limit struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	ReasoningOptions []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
		Max    int      `json:"max"`
	} `json:"reasoning_options"`
}

// refreshCatalogFromUpstream performs the throttled two-source merge. A
// non-empty hostCallbackID is required because the plugin has no direct network
// access: every outbound call goes back through the host.
func refreshCatalogFromUpstream(hostCallbackID string) {
	if strings.TrimSpace(hostCallbackID) == "" {
		return
	}
	catalogMu.RLock()
	recentlyFetched := !lastCatalogFetch.IsZero() && time.Since(lastCatalogFetch) < catalogRefreshInterval
	catalogMu.RUnlock()
	if recentlyFetched {
		return
	}

	cfg := currentConfig()
	headers := http.Header{
		"Accept":     []string{"application/json"},
		"User-Agent": []string{cfg.UserAgent},
	}

	liveIDs := fetchLiveModelIDs(hostCallbackID, cfg, headers)
	devRoot := fetchModelsDevIndex(hostCallbackID, headers)

	catalogMu.Lock()
	defer catalogMu.Unlock()
	ensureCatalogInitializedLocked()
	lastCatalogFetch = time.Now()

	if goSection, ok := devRoot["opencode-go"]; ok {
		for id, entry := range goSection.Models {
			applyDevEntry(id, entry)
		}
	}
	for _, id := range liveIDs {
		if goSection, ok := devRoot["opencode-go"]; ok {
			if entry, okEntry := goSection.Models[id]; okEntry {
				applyDevEntry(id, entry)
				continue
			}
		}
		if ocSection, ok := devRoot["opencode"]; ok {
			if entry, okEntry := ocSection.Models[id]; okEntry {
				applyDevEntry(id, entry)
				continue
			}
		}
		if _, exists := catalogByID[id]; !exists {
			catalogByID[id] = inferModelSpec(id)
		}
	}
}

func fetchLiveModelIDs(hostCallbackID string, cfg pluginConfig, headers http.Header) []string {
	resp, errHTTP := doHostHTTP(hostCallbackID, http.MethodGet, cfg.InferenceBaseURL+"/v1/models", headers, nil)
	if errHTTP != nil || resp.StatusCode != http.StatusOK {
		return nil
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(resp.Body, &parsed) != nil {
		return nil
	}
	ids := make([]string, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		if id := strings.TrimSpace(item.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func fetchModelsDevIndex(hostCallbackID string, headers http.Header) map[string]struct {
	Models map[string]modelsDevEntry `json:"models"`
} {
	resp, errHTTP := doHostHTTP(hostCallbackID, http.MethodGet, modelsDevURL, headers, nil)
	if errHTTP != nil || resp.StatusCode != http.StatusOK {
		return nil
	}
	var root map[string]struct {
		Models map[string]modelsDevEntry `json:"models"`
	}
	if json.Unmarshal(resp.Body, &root) != nil {
		return nil
	}
	return root
}

// applyDevEntry folds one metadata record into the catalog. Callers must hold
// catalogMu because it mutates catalogByID in place.
func applyDevEntry(id string, entry modelsDevEntry) {
	existing, hasExisting := catalogByID[id]
	if !hasExisting {
		existing = inferModelSpec(id)
	}
	if strings.TrimSpace(entry.Name) != "" {
		existing.DisplayName = strings.TrimSpace(entry.Name)
	}
	switch strings.TrimSpace(entry.Provider.NPM) {
	case "@ai-sdk/openai":
		existing.Protocol = wireProtocolResponses
	case "@ai-sdk/anthropic":
		existing.Protocol = wireProtocolAnthropic
	case "@ai-sdk/google":
		existing.Protocol = wireProtocolGemini
	default:
		if strings.Contains(entry.Provider.API, "/anthropic") {
			existing.Protocol = wireProtocolAnthropic
		} else if strings.Contains(entry.Provider.API, "/google") {
			existing.Protocol = wireProtocolGemini
		}
	}
	if entry.Limit.Context > 0 {
		existing.ContextLen = entry.Limit.Context
	}
	if entry.Limit.Output > 0 {
		existing.MaxOutput = entry.Limit.Output
	}
	for _, ro := range entry.ReasoningOptions {
		switch ro.Type {
		case "effort":
			if len(ro.Values) > 0 {
				existing.Levels = append([]string(nil), ro.Values...)
			}
		case "toggle":
			existing.ToggleThink = true
		case "budget_tokens":
			if ro.Max > 0 {
				existing.MaxBudget = ro.Max
			}
		}
	}
	catalogByID[id] = existing
}
