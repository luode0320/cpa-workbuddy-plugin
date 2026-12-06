// quota.go owns allowance telemetry and the quota.fetch answer.
//
// OpenCode Go reports usage inside every inference response at usage.opencode:
//
//	{ billing_source, list_cost, allowance, tokens: {input,output,reasoning,cache_read} }
//
// "allowance" is the *billed* amount against the plan's monthly cap, which is
// what the quota buckets track. Usage is accumulated in memory and bucketed into
// three rolling windows (5h / weekly / monthly) whose caps are 20% / 50% / 100%
// of the published monthly cap.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

const (
	rolling5hWindow     = 5 * time.Hour
	rollingWeeklyWindow = 7 * 24 * time.Hour
	rollingMonthWindow  = 30 * 24 * time.Hour
	// maxRecordedEvents caps memory growth. 20k events is roughly a week of
	// heavy single-account use and costs ~2MB.
	maxRecordedEvents = 20000
)

type openCodeUsageSample struct {
	Recorded      bool
	BillingSource string
	ListCost      float64
	Allowance     float64
	Cost          float64
	InputTokens   int64
	OutputTokens  int64
	ReasoningToks int64
	CacheReadToks int64
}

type allowanceEvent struct {
	Timestamp     time.Time `json:"timestamp"`
	AuthID        string    `json:"auth_id"`
	Model         string    `json:"model"`
	BillingSource string    `json:"billing_source,omitempty"`
	ListCost      float64   `json:"list_cost"`
	Allowance     float64   `json:"allowance"`
	InputTokens   int64     `json:"input_tokens"`
	OutputTokens  int64     `json:"output_tokens"`
	ReasoningToks int64     `json:"reasoning_tokens"`
	CacheReadToks int64     `json:"cache_read_tokens"`
}

var (
	usageMu      sync.RWMutex
	usageEvents  []allowanceEvent
	planByAuthID = make(map[string]string)
)

type rpcQuotaFetchRequest struct {
	pluginapi.QuotaFetchRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// normalizePlanTier folds the many spellings upstream uses into our two tiers.
// Returns "" when the input carries no tier information, so callers can fall
// through to the next resolution source.
func normalizePlanTier(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == "go-plus" || s == "goplus" || s == "plus" || strings.Contains(s, "go-plus") || strings.Contains(s, "go plus") || strings.Contains(s, "$40") || s == "40":
		return "go-plus"
	case s == "go" || strings.Contains(s, "$10") || s == "10":
		return "go"
	default:
		return ""
	}
}

// probeAccountPlanTier detects the credential's tier by issuing one minimal
// completion on a free model and reading back usage.opencode.billing_source.
// Free models are used so the probe costs nothing against the allowance.
func probeAccountPlanTier(hostCallbackID, token, orgID string) string {
	if strings.TrimSpace(hostCallbackID) == "" || strings.TrimSpace(token) == "" {
		return ""
	}
	cfg := currentConfig()
	headers := http.Header{
		"Authorization":      []string{"Bearer " + strings.TrimSpace(token)},
		"Content-Type":       []string{"application/json"},
		"Accept":             []string{"application/json"},
		"User-Agent":         []string{cfg.UserAgent},
		"x-opencode-session": []string{cfg.SessionID},
	}
	if strings.TrimSpace(orgID) != "" {
		headers.Set("x-opencode-org-id", strings.TrimSpace(orgID))
	}
	body := []byte(`{"model":"beam-free","messages":[{"role":"user","content":"hi"}],"max_tokens":1,"stream":false}`)
	resp, errHTTP := doHostHTTP(hostCallbackID, http.MethodPost, cfg.InferenceBaseURL+"/openai/v1/chat/completions", headers, body)
	if errHTTP != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	return normalizePlanTier(gjson.GetBytes(resp.Body, "usage.opencode.billing_source").String())
}

func parseOpenCodeUsageNode(u gjson.Result) (openCodeUsageSample, bool) {
	if !u.Exists() {
		return openCodeUsageSample{}, false
	}
	oc := u.Get("opencode")
	if !oc.Exists() {
		return openCodeUsageSample{}, false
	}
	toks := oc.Get("tokens")
	sample := openCodeUsageSample{
		Recorded:      true,
		BillingSource: strings.TrimSpace(oc.Get("billing_source").String()),
		ListCost:      oc.Get("list_cost").Float(),
		Allowance:     oc.Get("allowance").Float(),
		Cost:          u.Get("cost").Float(),
		InputTokens:   toks.Get("input").Int(),
		OutputTokens:  toks.Get("output").Int(),
		ReasoningToks: toks.Get("reasoning").Int(),
		CacheReadToks: toks.Get("cache_read").Int(),
	}
	// Non-OpenCode upstreams omit the nested token block; fall back to the
	// protocol-native counters so token totals are still useful.
	if sample.InputTokens == 0 {
		sample.InputTokens = firstPositiveInt64(
			u.Get("prompt_tokens").Int(), u.Get("input_tokens").Int(), u.Get("promptTokenCount").Int())
	}
	if sample.OutputTokens == 0 {
		sample.OutputTokens = firstPositiveInt64(
			u.Get("completion_tokens").Int(), u.Get("output_tokens").Int(), u.Get("candidatesTokenCount").Int())
	}
	return sample, true
}

func recordUsagePayload(authID, model string, proto wireProtocol, body []byte) {
	if len(body) == 0 {
		return
	}
	var u gjson.Result
	if proto == wireProtocolGemini {
		u = gjson.GetBytes(body, "usageMetadata")
	} else {
		u = gjson.GetBytes(body, "usage")
	}
	if sample, ok := parseOpenCodeUsageNode(u); ok {
		commitUsage(authID, model, sample)
	}
}

// observeStreamLineUsage extracts the newest usage sample from one SSE line.
// Later frames win, so the final sample handed to commitUsage is the last
// observed one, which is where upstream reports totals.
func observeStreamLineUsage(line []byte, dst *openCodeUsageSample) {
	if dst == nil || len(line) == 0 {
		return
	}
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return
	}
	jsonPart := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
	if len(jsonPart) == 0 || bytes.Equal(jsonPart, []byte("[DONE]")) {
		return
	}
	for _, path := range []string{"usage", "response.usage", "message.usage", "usageMetadata"} {
		if sample, ok := parseOpenCodeUsageNode(gjson.GetBytes(jsonPart, path)); ok {
			*dst = sample
			return
		}
	}
}

func commitUsage(authID, model string, sample openCodeUsageSample) {
	if !sample.Recorded {
		return
	}
	now := time.Now().UTC()
	model = strings.TrimSpace(model)
	if model == "" {
		model = "unknown"
	}

	usageMu.Lock()
	defer usageMu.Unlock()

	if tier := normalizePlanTier(sample.BillingSource); tier != "" && strings.TrimSpace(authID) != "" {
		planByAuthID[strings.TrimSpace(authID)] = tier
	}

	usageEvents = append(usageEvents, allowanceEvent{
		Timestamp:     now,
		AuthID:        strings.TrimSpace(authID),
		Model:         model,
		BillingSource: sample.BillingSource,
		ListCost:      sample.ListCost,
		Allowance:     sample.Allowance,
		InputTokens:   sample.InputTokens,
		OutputTokens:  sample.OutputTokens,
		ReasoningToks: sample.ReasoningToks,
		CacheReadToks: sample.CacheReadToks,
	})
	if len(usageEvents) > maxRecordedEvents {
		usageEvents = append([]allowanceEvent(nil), usageEvents[len(usageEvents)-maxRecordedEvents:]...)
	}
}

var rollingWindows = [3]struct {
	name string
	dur  time.Duration
}{
	{"5h", rolling5hWindow},
	{"weekly", rollingWeeklyWindow},
	{"monthly", rollingMonthWindow},
}

// modelWindowUsage is one model's accumulated allowance spend plus the oldest
// contributing event per window, which anchors the reset time.
type modelWindowUsage struct {
	Allowance [3]float64
	Oldest    [3]time.Time
	Requests  int
	InTokens  int64
	OutTokens int64
}

func computeModelWindowTotals(authID string, now time.Time) map[string]modelWindowUsage {
	usageMu.RLock()
	defer usageMu.RUnlock()

	out := make(map[string]modelWindowUsage)
	for _, ev := range usageEvents {
		// An empty authID on either side means "unattributed": keep it visible in
		// the global view instead of filtering it away.
		if authID != "" && ev.AuthID != "" && ev.AuthID != authID {
			continue
		}
		usage := out[ev.Model]
		usage.Requests++
		usage.InTokens += ev.InputTokens
		usage.OutTokens += ev.OutputTokens
		for i, w := range rollingWindows {
			if ev.Timestamp.After(now.Add(-w.dur)) {
				usage.Allowance[i] += ev.Allowance
				if usage.Oldest[i].IsZero() || ev.Timestamp.Before(usage.Oldest[i]) {
					usage.Oldest[i] = ev.Timestamp
				}
			}
		}
		out[ev.Model] = usage
	}
	return out
}

func handleQuotaDescribe(_ []byte) ([]byte, error) {
	return okEnvelope(pluginapi.QuotaDescribeResponse{
		// Declaring both ids lets the host resolve quota.fetch whether it keys on
		// the plugin id or the provider id.
		SupportedProviders: []string{providerID, pluginID},
		DisplayName:        "OpenCode Go Allowance",
		SupportsReset:      true,
	})
}

func handleQuotaFetch(raw []byte) ([]byte, error) {
	var req rpcQuotaFetchRequest
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return nil, errUnmarshal
		}
	}
	now := time.Now().UTC()
	planRaw := resolvePlanForAuth(req)
	tierID, planLabel := planTierAndLabel(planRaw)
	monthlyCaps := monthlyCapByPlan[tierID]

	enabled, errEnabled := enabledModelsForAuth(req.AuthID)
	if errEnabled != nil {
		return nil, errEnabled
	}

	perModel := computeModelWindowTotals(req.AuthID, now)
	groups := make([]pluginapi.QuotaGroup, 0, len(enabled))
	for _, id := range enabled {
		buckets, ok := buildModelBuckets(id, monthlyCaps, perModel[id], now)
		if !ok {
			// No published cap and not unlimited: reporting a fake 100% remaining
			// would be worse than omitting the group.
			continue
		}
		groups = append(groups, pluginapi.QuotaGroup{
			DisplayName: lookupModelSpec(id).DisplayName,
			Buckets:     buckets,
		})
	}

	return okEnvelope(pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{
			Plan:     planLabel,
			TierName: planLabel,
			TierID:   tierID,
		},
		Groups: groups,
	})
}

// buildModelBuckets renders the three rolling windows for one model. Unlimited
// free models always read 100% remaining.
func buildModelBuckets(id string, monthlyCaps map[string]float64, usage modelWindowUsage, now time.Time) ([]pluginapi.QuotaBucket, bool) {
	buckets := make([]pluginapi.QuotaBucket, 0, len(rollingWindows))
	if unlimitedModels[id] {
		for _, w := range rollingWindows {
			buckets = append(buckets, pluginapi.QuotaBucket{
				Window:            w.name,
				RemainingFraction: 1,
				Description:       "unlimited (free model, limited time)",
			})
		}
		return buckets, true
	}
	monthly, documented := monthlyCaps[id]
	if !documented {
		return nil, false
	}
	for i, w := range rollingWindows {
		capVal := monthly * windowShareOfMonthly[i]
		rem := math.Min(math.Max(1.0-usage.Allowance[i]/capVal, 0), 1)
		resetAt := now.Add(w.dur)
		if !usage.Oldest[i].IsZero() {
			resetAt = usage.Oldest[i].Add(w.dur)
		}
		buckets = append(buckets, pluginapi.QuotaBucket{
			Window:            w.name,
			RemainingFraction: math.Round(rem*10000) / 10000,
			ResetTime:         resetAt.Format(time.RFC3339),
			Description:       fmt.Sprintf("$%.4f / $%.2f allowance used (%.1f%% remaining)", usage.Allowance[i], capVal, rem*100),
		})
	}
	return buckets, true
}

func handleQuotaReset(_ []byte) ([]byte, error) {
	usageMu.Lock()
	usageEvents = nil
	usageMu.Unlock()
	return okEnvelope(pluginapi.QuotaResetResponse{
		Success: true,
		Message: "Cleared tracked OpenCode Go usage counters",
	})
}

// usageSnapshot is the panel-facing aggregate: per-model totals plus the
// counter size, so the dashboard does not have to re-derive anything.
func usageSnapshot(authID string) map[string]any {
	now := time.Now().UTC()
	perModel := computeModelWindowTotals(authID, now)
	byModel := make(map[string]any, len(perModel))
	for model, u := range perModel {
		byModel[model] = map[string]any{
			"requests":      u.Requests,
			"input_tokens":  u.InTokens,
			"output_tokens": u.OutTokens,
			"5h":            math.Round(u.Allowance[0]*10000) / 10000,
			"weekly":        math.Round(u.Allowance[1]*10000) / 10000,
			"monthly":       math.Round(u.Allowance[2]*10000) / 10000,
		}
	}
	usageMu.RLock()
	events := len(usageEvents)
	usageMu.RUnlock()
	return map[string]any{
		"events":   events,
		"by_model": byModel,
	}
}
