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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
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

// Usage telemetry lives in memory, so every plugin reload started the panel at
// $0 even though the account had been serving requests for hours — and a reload
// happens on every deploy. The snapshot below makes the counters survive
// `plugin hot reload`, which is the only restart this deployment performs.
const (
	usageStateVersion  = 1
	usageStateFileName = ".opencode-provider-usage.json"
	usageSaveInterval  = 5 * time.Second
)

type usageStateFile struct {
	Version int              `json:"version"`
	SavedAt time.Time        `json:"saved_at"`
	Events  []allowanceEvent `json:"events"`
}

var (
	usageStateOnce sync.Once
	usageSaveMu    sync.Mutex
	usageSavedAt   time.Time

	// usageStatePathOverride points the snapshot at an explicit file; tests use
	// it so a run never reads counters left behind by a previous one.
	usageStatePathOverride string
	// usagePersistenceEnabled is switched off by the unit-test reset helper:
	// quota arithmetic is deterministic only with an empty accumulator.
	usagePersistenceEnabled = true
)

// usageStatePath prefers an explicit override, then the bind-mounted plugins
// directory (survives container recreation), then the container's writable
// layer. The auth directory is deliberately never used: the host scans it for
// *.json credentials and would surface this file as a phantom account.
func usageStatePath() string {
	if usageStatePathOverride != "" {
		return usageStatePathOverride
	}
	if p := strings.TrimSpace(os.Getenv("OPENCODE_PROVIDER_STATE_FILE")); p != "" {
		return p
	}
	for _, dir := range []string{"/CLIProxyAPI/plugins", "/root", os.TempDir()} {
		if dir == "" {
			continue
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return filepath.Join(dir, usageStateFileName)
		}
	}
	return filepath.Join(os.TempDir(), usageStateFileName)
}

// ensureUsageLoaded merges the persisted snapshot into memory exactly once.
// Events older than the widest rolling window are dropped: they cannot
// contribute to any of the three windows and would only grow the file.
func ensureUsageLoaded() {
	if !usagePersistenceEnabled {
		return
	}
	usageStateOnce.Do(func() {
		raw, errRead := os.ReadFile(usageStatePath())
		if errRead != nil {
			return
		}
		var state usageStateFile
		if errUnmarshal := json.Unmarshal(raw, &state); errUnmarshal != nil {
			logHost("warn", fmt.Sprintf("usage state: %s is unreadable (%v); starting empty", usageStatePath(), errUnmarshal))
			return
		}
		cutoff := time.Now().UTC().Add(-rollingMonthWindow)
		kept := make([]allowanceEvent, 0, len(state.Events))
		for _, ev := range state.Events {
			if ev.Timestamp.Before(cutoff) {
				continue
			}
			kept = append(kept, ev)
		}
		if len(kept) > maxRecordedEvents {
			kept = kept[len(kept)-maxRecordedEvents:]
		}
		if len(kept) == 0 {
			return
		}
		usageMu.Lock()
		usageEvents = append(kept, usageEvents...)
		for _, ev := range kept {
			if tier := normalizePlanTier(ev.BillingSource); tier != "" && ev.AuthID != "" {
				planByAuthID[ev.AuthID] = tier
			}
		}
		usageMu.Unlock()
	})
}

// persistUsage snapshots the counters and writes them out, throttled so a burst
// of streaming responses cannot turn into a burst of disk writes.
func persistUsage(force bool) {
	if !usagePersistenceEnabled {
		return
	}
	usageMu.RLock()
	events := append([]allowanceEvent(nil), usageEvents...)
	usageMu.RUnlock()

	usageSaveMu.Lock()
	if !force && time.Since(usageSavedAt) < usageSaveInterval {
		usageSaveMu.Unlock()
		return
	}
	usageSavedAt = time.Now()
	usageSaveMu.Unlock()

	payload, errMarshal := json.Marshal(usageStateFile{
		Version: usageStateVersion,
		SavedAt: time.Now().UTC(),
		Events:  events,
	})
	if errMarshal != nil {
		logHost("warn", fmt.Sprintf("usage state: marshal failed: %v", errMarshal))
		return
	}
	path := usageStatePath()
	if errDir := os.MkdirAll(filepath.Dir(path), 0o755); errDir != nil {
		logHost("warn", fmt.Sprintf("usage state: mkdir %s failed: %v", filepath.Dir(path), errDir))
		return
	}
	tmp := path + ".tmp"
	if errWrite := os.WriteFile(tmp, payload, 0o600); errWrite != nil {
		logHost("warn", fmt.Sprintf("usage state: write %s failed: %v", tmp, errWrite))
		return
	}
	if errRename := os.Rename(tmp, path); errRename != nil {
		logHost("warn", fmt.Sprintf("usage state: rename to %s failed: %v", path, errRename))
		_ = os.Remove(tmp)
	}
}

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
	// Load before appending: persistence overwrites the file with the in-memory
	// slice, so committing first would erase the restored history.
	ensureUsageLoaded()
	now := time.Now().UTC()
	model = strings.TrimSpace(model)
	if model == "" {
		model = "unknown"
	}

	if tier := normalizePlanTier(sample.BillingSource); tier != "" && strings.TrimSpace(authID) != "" {
		// Store the spelling telemetry actually uses. No host round-trip here:
		// this runs on the request path, and reads resolve auth_index aliases
		// through the cached list instead.
		key := strings.TrimSpace(authID)
		usageMu.Lock()
		planByAuthID[key] = tier
		planByAuthID[strings.TrimSuffix(key, ".json")] = tier
		usageMu.Unlock()
	}

	// Persist outside the lock: the snapshot helper takes a read lock, and taking
	// one while this goroutine still holds the write lock deadlocks.
	usageMu.Lock()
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
	usageMu.Unlock()
	persistUsage(false)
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

// usageAuthKeyForRequest resolves the telemetry key of the credential a request
// landed on, so quota.fetch reports precisely the windows for that account.
func usageAuthKeyForRequest(req rpcQuotaFetchRequest) string {
	if req.AuthID == "" {
		return ""
	}
	entries, _, err := authListSnapshot()
	if err != nil {
		return req.AuthID
	}
	for _, entry := range entries {
		if entry.AuthIndex == req.AuthID {
			return usageAuthKey(entry)
		}
	}
	return req.AuthID
}

// modelCap returns one model's published monthly allowance on a plan. Caps are
// PER MODEL: summing them into a single account ceiling produced a number no
// OpenCode console ever shows ($1110 for a $10/月 plan) and made every progress
// bar read as ~0% however much was actually spent.
func modelCap(tierID, model string) (float64, bool) {
	if unlimitedModels[model] {
		return 0, true
	}
	capVal, ok := monthlyCapByPlan[tierID][model]
	return capVal, ok
}

// windowCaps describes the three rolling windows for one model. unbounded is
// true for free models (no published cap, never quota-blocked).
type windowCaps struct {
	Caps      [3]float64
	Unbounded bool
}

func capsForModel(tierID, model string) (windowCaps, bool) {
	capVal, ok := modelCap(tierID, model)
	if !ok {
		return windowCaps{}, false
	}
	if unlimitedModels[model] {
		return windowCaps{Unbounded: true}, true
	}
	var out windowCaps
	for i := range rollingWindows {
		out.Caps[i] = capVal * windowShareOfMonthly[i]
	}
	return out, true
}

// canonicalUsageKey folds whatever credential spelling telemetry used into the
// one the panel joins on.
//
// Two things made the plain string comparison fail in production: the host
// hands the executor the auth FILE name while management views use auth_index,
// and some hosts append the credential's own id to the name
// ("...codex-ac9....json"). The suffix is opaque, so every key is normalised
// down to "<prefix><account>.json" before matching.
func canonicalUsageKey(authID string) string {
	key := baseName(strings.TrimSpace(authID))
	key = strings.TrimSuffix(key, ".json")
	if key == "" {
		return ""
	}
	if !strings.HasPrefix(key, opencodeAuthPrefix) {
		return key
	}
	key = strings.TrimPrefix(key, opencodeAuthPrefix)
	if at := strings.LastIndex(key, "@"); at >= 0 {
		if dash := strings.LastIndex(key, "-"); dash > at {
			key = key[:dash]
		}
	}
	return key
}

// usageAliasTable maps every spelling of a credential (file name, bare account,
// auth_index) to its canonical form, so a lookup by any of them lands on the
// same events.
func usageAliasTable() map[string]string {
	table := make(map[string]string)
	for _, entry := range cachedAuthEntries() {
		canonical := canonicalUsageKey(usageAuthKey(entry))
		if canonical == "" {
			continue
		}
		table[entry.AuthIndex] = canonical
		table[entry.ID] = canonical
		table[canonical] = canonical
		for _, alias := range []string{usageAuthKey(entry), baseName(entry.Name), entry.Name + ".json"} {
			if alias = strings.TrimSpace(alias); alias != "" {
				table[alias] = canonical
			}
		}
	}
	return table
}

func resolveUsageKey(authID string, table map[string]string) string {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return ""
	}
	if canonical, ok := table[authID]; ok {
		return canonical
	}
	for candidate, canonical := range table {
		if candidate != "" && strings.Contains(authID, candidate) {
			return canonical
		}
	}
	return canonicalUsageKey(authID)
}

// computeModelWindowTotals aggregates telemetry per model, scoped to authID.
//
// Telemetry keys credentials by file name while the panel addresses them by
// auth_index, so a non-empty authID is expanded through usageKeysForAuth into
// every accepted spelling. An empty authID means "unattributed" and keeps the
// event visible in the global view.
func computeModelWindowTotals(authID string, now time.Time) map[string]modelWindowUsage {
	ensureUsageLoaded()
	// Resolve the requested credential to its canonical form before taking the
	// usage lock: the alias table may consult the host.
	want := ""
	if strings.TrimSpace(authID) != "" {
		want = resolveUsageKey(authID, usageAliasTable())
	}

	usageMu.RLock()
	defer usageMu.RUnlock()

	out := make(map[string]modelWindowUsage)
	for _, ev := range usageEvents {
		if want != "" && ev.AuthID != "" && canonicalUsageKey(ev.AuthID) != want {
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

	perModel := computeModelWindowTotals(usageAuthKeyForRequest(req), now)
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
	ensureUsageLoaded()
	usageMu.Lock()
	usageEvents = nil
	planByAuthID = make(map[string]string)
	usageMu.Unlock()
	persistUsage(true)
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
