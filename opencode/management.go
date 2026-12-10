// management.go registers and dispatches this plugin's management routes.
//
// Layout mirrors workbuddy-provider so the two panels behave identically in the
// host console:
//
//	/v0/management/plugins/opencode-provider/*   JSON APIs (management key)
//	/v0/resource/plugins/opencode-provider/panel HTML resource (no key)
//
// The base path is host-injected rather than hardcoded: an installation may
// mount the management API under a custom prefix.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

type managementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

type resourceRoute struct {
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

// managementRequest and managementResponse are taken straight from the SDK.
//
// They used to be hand-rolled here with `Headers map[string]string` and
// `Query string`, which both disagree with the host's wire format: HTTP headers
// are multi-valued (map[string][]string / http.Header) and query parameters are
// url.Values. The hand-rolled version made every management call fail with
//   json: cannot unmarshal array into Go struct field
//   managementRequest.headers of type string
// which the host surfaced as an opaque 502 "plugin management handler failed".
// Using the SDK type keeps the wire format correct by construction.
type managementRequest = pluginapi.ManagementRequest
type managementResponse = pluginapi.ManagementResponse

// managementResponseWire is the JSON shape of a management response.
//
// The SDK type only describes the in-process Go contract and carries no JSON
// tags, so serialising it directly yields "StatusCode"/"Headers"/"Body". The
// host tolerates both spellings; snake_case is kept here for symmetry with the
// request payload. Body stays []byte because the envelope carries it base64 --
// panel HTML included.
type managementResponseWire struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers,omitempty"`
	Body       []byte      `json:"body,omitempty"`
}

var (
	managementBasePathCache   = "/v0/management"
	managementBasePathCacheMu sync.RWMutex
)

func loadedManagementBasePath() string {
	managementBasePathCacheMu.RLock()
	defer managementBasePathCacheMu.RUnlock()
	return managementBasePathCache
}

func setManagementBasePath(p string) {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if p == "" {
		return
	}
	managementBasePathCacheMu.Lock()
	managementBasePathCache = p
	managementBasePathCacheMu.Unlock()
}

// managementBase returns the plugin's management path prefix. providerID is
// spelled character-for-character: a mismatch yields a whole-panel 404.
func managementBase() string {
	return loadedManagementBasePath() + "/plugins/" + providerID
}

func resourceBase() string {
	return "/v0/resource/plugins/" + providerID
}

func managementRegistration() managementRegistrationResponse {
	base := "/plugins/" + providerID
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "List OpenCode Go credentials with plan, quota and usage summary."},
			{Method: http.MethodGet, Path: base + "/quota/overview", Description: "Quota buckets (5h / weekly / monthly) across all accounts, for the first paint. Per-account quota uses the host-owned GET /quota?auth_index=."},
			{Method: http.MethodGet, Path: base + "/usage", Description: "Token and allowance totals per model for one account or all accounts."},
			{Method: http.MethodGet, Path: base + "/models", Description: "Model catalog with protocol, context limits and thinking levels."},
			{Method: http.MethodGet, Path: base + "/status", Description: "Plugin config, catalog freshness and tracked event counters."},
			{Method: http.MethodPost, Path: base + "/refresh", Description: "Force re-fetch of the upstream model catalog."},
			{Method: http.MethodPost, Path: base + "/plan", Description: "Override the plan tier for one account (body: {auth_index, plan})."},
			{Method: http.MethodPost, Path: base + "/import", Description: "Import an OpenCode Go credential JSON into the host auth store."},
			{Method: http.MethodPost, Path: base + "/test-active", Description: "Run one minimal completion on a free model to verify the credential."},
			{Method: http.MethodPost, Path: base + "/reset-usage", Description: "Clear the in-memory allowance counters."},
		},
		Resources: []resourceRoute{
			// The menu label is what the operator clicks in the sidebar. It must
			// read as this plugin, not as the upstream service: a console that
			// also hosts the third-party opencode-go-oauth plugin would otherwise
			// show two OpenCode entries and nobody can tell which one this is.
			{Path: "/panel", Menu: "OpenCode", Description: "OpenCode dashboard: plan, rolling quota, model catalog, model test."},
		},
	}
}

func mgmtJSONResponse(status int, v any) managementResponseWire {
	body, _ := marshalJSONNoEscape(v)
	return managementResponseWire{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}
}

func mgmtHTMLResponse(body []byte) managementResponseWire {
	return managementResponseWire{
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		Body:       body,
	}
}

// decodeManagementRequest unmarshals a management.handle payload.
//
// It is a named function rather than an inline json.Unmarshal so the wire
// contract (multi-valued headers, form-encoded query) can be exercised by tests
// with the exact shape the host sends.
func decodeManagementRequest(raw []byte) (managementRequest, error) {
	var req managementRequest
	if len(raw) == 0 {
		return req, nil
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return managementRequest{}, err
	}
	return req, nil
}

// handleManagement is the RPC entry point for management.handle.
func handleManagement(raw []byte) ([]byte, error) {
	req, errDecode := decodeManagementRequest(raw)
	if errDecode != nil {
		return nil, errDecode
	}
	if basePath := managementBasePathFrom(req); basePath != "" {
		setManagementBasePath(basePath)
	}

	path := strings.TrimRight(req.Path, "/")
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	// Panel HTML is served unauthenticated so the iframe can load without
	// carrying the management key; every JSON route below stays key-gated.
	if method == http.MethodGet && strings.HasPrefix(path, resourceBase()) {
		sub := strings.TrimPrefix(path, resourceBase())
		if sub == "" || sub == "/panel" || sub == "/" {
			return okEnvelope(mgmtHTMLResponse(panelHTML()))
		}
		return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path}))
	}

	base := managementBase()
	switch {
	case method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildAccountsView()))
	case method == http.MethodGet && path == base+"/quota":
		// NOT the quota endpoint.
		//
		// The host already owns GET /v0/management/plugins/<id>/quota
		// (server_management.go -> GetPluginQuota), and its router wins: it
		// demands auth_index and 400s before the request ever reaches this
		// plugin. Verified in production -- the identical 400 "auth_index is
		// required" comes back for workbuddy-provider, qoderwork-provider and
		// glm-provider too, so this behaviour is the host's, not ours.
		//
		// /quota/overview is a distinct path the host does not claim, so the
		// panel's unselected-account aggregate actually reaches this code.
		return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{
			"error": "use /quota/overview; /quota is served by the host router and requires auth_index",
		}))
	case method == http.MethodGet && path == base+"/quota/overview":
		// 无 auth_index 是合法调用：面板首屏还没选中账号时用它渲染全局视图。
		// buildQuotaView 对空 auth_index 已经走 enabledModelsForAuth 的全量目录回退。
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildQuotaView(queryAuthIndex(req))))
	case method == http.MethodGet && path == base+"/usage":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, usageSnapshot(queryAuthIndex(req))))
	case method == http.MethodGet && path == base+"/models":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildModelsView(queryAuthIndex(req))))
	case method == http.MethodGet && path == base+"/status":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildStatusView()))
	case method == http.MethodPost && path == base+"/refresh":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelRefresh(req)))
	case method == http.MethodPost && path == base+"/plan":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelPlan(req)))
	case method == http.MethodPost && path == base+"/test-active":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelTestActive(req)))
	case method == http.MethodPost && path == base+"/reset-usage":
		handleQuotaReset(nil)
		return okEnvelope(mgmtJSONResponse(http.StatusOK, map[string]any{"success": true}))
	case method == http.MethodPost && path == base+"/import":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handlePanelImport(req)))
	}
	return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path}))
}

// managementBasePathFrom recovers the host's management mount point. The host
// may supply it on the request or embedded in the path itself; both are tried
// so a custom prefix is picked up without configuration.
func managementBasePathFrom(req managementRequest) string {
	// http.Header values are slices; take the first entry of each candidate key.
	// Get is case-insensitive, so the lowercase variant is redundant -- it is
	// kept only to document the header name the host actually sends.
	for _, key := range []string{"X-Management-Base-Path"} {
		if val := strings.TrimSpace(req.Headers.Get(key)); val != "" {
			return val
		}
	}
	if idx := strings.Index(req.Path, "/plugins/"); idx > 0 {
		return req.Path[:idx]
	}
	return ""
}

// queryAuthIndex reads auth_index from the query string or a JSON body. Panels
// pass it both ways depending on the route.
func queryAuthIndex(req managementRequest) string {
	// Query is url.Values, so Get already handles decoding and the
	// first-value-wins rule for repeated parameters.
	if val := strings.TrimSpace(req.Query.Get("auth_index")); val != "" {
		return val
	}
	if len(req.Body) > 0 {
		var body map[string]any
		if json.Unmarshal(req.Body, &body) == nil {
			return stringFromMap(body, "auth_index", "auth_id")
		}
	}
	return ""
}

// buildAccountsView renders one row per credential with its resolved plan and
// the aggregate spend across the three rolling windows.
func buildAccountsView() map[string]any {
	entries, foreignCount, err := authListSnapshot()
	if err != nil {
		return map[string]any{"error": err.Error(), "accounts": []any{}}
	}
	now := timeNow()
	rows := make([]map[string]any, 0, len(entries))
	var totalEvents int
	for _, entry := range entries {
		cred, _ := parseStoredCredential([]byte(entry.JSON))
		tier := firstNonEmpty(normalizePlanTier(cred.Note), cred.Plan)
		if tier == "" {
			tier = planForEntry(entry)
		}
		if tier == "" {
			tier = currentConfig().Plan
		}
		tierID, planLabel := planTierAndLabel(tier)

		perModel := computeModelWindowTotals(entry.AuthIndex, now)
		var spent5h, spentWeekly, spentMonthly float64
		inTok, outTok, requests := int64(0), int64(0), 0
		for _, u := range perModel {
			spent5h += u.Allowance[0]
			spentWeekly += u.Allowance[1]
			spentMonthly += u.Allowance[2]
			inTok += u.InTokens
			outTok += u.OutTokens
			requests += u.Requests
		}
		totalEvents += requests
		// The allowance is shared by every paid model (see buildAccountWindows),
		// so there is no account-wide dollar ceiling to report: a percentage of
		// the shared pool is the only honest total.
		official := officialUsageFor(entry)
		windows := applyOfficialWindows(buildAccountWindows(perModel, tierID, now), official)
		// 每次面板刷新 / quota.fetch 都会走到这里，守卫就在这一处把"任何窗口
		// 打满"落到宿主的 auth 文件上，并把该账号的下一次复查排进队列。
		guard := applyQuotaGuard(entry, windows, official)
		rows = append(rows, map[string]any{
			"usage_key":        usageAuthKey(entry),
			"quota_groups":     buildModelQuotaGroups(perModel, tierID, now),
			"auth_index":      entry.AuthIndex,
			"auth_id":         entry.ID,
			"name":            firstNonEmpty(cred.Email, entry.Label, entry.Name),
			"label":           entry.Label,
			"email":           cred.Email,
			"org_name":        cred.OrgName,
			"org_id":          cred.OrgID,
			"plan":            tierID,
			"plan_label":      planLabel,
			"disabled":        entry.Disabled,
			"status":          entry.Status,
			"expires_at":      formatExpiry(cred.ExpiresAtMs),
			"has_refresh":     cred.RefreshToken != "",
			"has_api_key":     cred.APIKey != "",
			"models":          len(perModel),
			"requests":        requests,
			"input_tokens":    inTok,
			"output_tokens":   outTok,
			"spent_5h":        round4(spent5h),
			"spent_weekly":    round4(spentWeekly),
			"spent_monthly":   round4(spentMonthly),
			"official_usage":  official.view(),
			"official_error":  official.Err,
			"windows":         windows,
			"quota_guard":     guard.view(),
			"auto_disabled":   entry.Disabled && isGuardDisabledReason(entry.StatusMessage),
			"status_message":  entry.StatusMessage,
		})
	}
	return map[string]any{
		"accounts":         rows,
		"count":            len(rows),
		"total_events":     totalEvents,
		"foreign_accounts": foreignCount,
		"foreign_provider": siblingOpenCodeProvider,
		"version":          pluginVersion(),
		"auth_prefix":      opencodeAuthPrefix,
		"catalog":          catalogStatus(),
		"config":           configView(),
	}
}

// buildAccountWindows condenses per-model usage into the three account-level
// windows the panel draws.
//
// Go's paid models share ONE allowance: a model's published monthly cap means
// "this much usage if you used only this model". So the account's consumption
// is the sum of each model's share of its own cap, not a sum of dollar caps
// (which produced a fictional $1110 ceiling on a $10 plan). The panel now shows
// that single number per window; per-model breakdowns live in the auth file
// page, which is where an operator looks for them.
//
// reset_at follows the rolling semantics used by quota.fetch: a window frees up
// when its oldest still-counted event ages out, so an idle account reports the
// full window ahead instead of a meaningless epoch. When upstream /v1/usage is
// reachable, applyOfficialWindows overwrites both percentage and reset instant
// with the authoritative values.
func buildAccountWindows(perModel map[string]modelWindowUsage, tierID string, now time.Time) []map[string]any {
	out := make([]map[string]any, 0, len(rollingWindows))
	for i, w := range rollingWindows {
		var used, usedPct float64
		var oldest time.Time
		models := 0
		for model, u := range perModel {
			used += u.Allowance[i]
			models++
			if !u.Oldest[i].IsZero() && (oldest.IsZero() || u.Oldest[i].Before(oldest)) {
				oldest = u.Oldest[i]
			}
			caps, ok := capsForModel(tierID, model)
			if !ok || caps.Unbounded {
				continue
			}
			// Share of the shared allowance: $1.50 against a $15 model is 10%,
			// exactly like the docs example.
			usedPct += u.Allowance[i] / caps.Caps[i] * 100
		}
		usedPct = math.Min(math.Max(usedPct, 0), 100)
		resetAt := now.Add(w.dur)
		if !oldest.IsZero() {
			resetAt = oldest.Add(w.dur)
		}
		if w.name == "weekly" {
			// The weekly meter resets Monday 00:00 UTC, not seven days after
			// first use; using the documented boundary keeps the local estimate
			// from drifting by up to six days.
			resetAt = nextMondayUTC(now)
		}
		out = append(out, map[string]any{
			"id":            w.name,
			"label":         windowLabel(w.name),
			"used":          round4(used),
			"used_pct":      round1(usedPct),
			"remaining_pct": round1(100 - usedPct),
			"status":        meterStatus(usedPct),
			"source":        "local",
			"reset_at":      resetAt.UTC().Format(time.RFC3339),
			"reset_in_sec":  int64(resetAt.Sub(now).Seconds()),
			"models":        models,
		})
	}
	return out
}

// nextMondayUTC returns the next Monday 00:00 UTC strictly after now.
func nextMondayUTC(now time.Time) time.Time {
	t := now.UTC()
	days := (8 - int(t.Weekday())) % 7
	if days == 0 {
		days = 7
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, days)
}

// meterStatus mirrors the upstream vocabulary so the panel renders official and
// estimated rows the same way.
func meterStatus(percent float64) string {
	if percent >= 100 {
		return "rate-limited"
	}
	return "ok"
}

// applyOfficialWindows overwrites the estimates with upstream /v1/usage meters
// when they are available. Missing meters leave the local estimate in place, so
// an expired token degrades to "approximate" instead of blanking the card.
func applyOfficialWindows(windows []map[string]any, usage officialUsage) []map[string]any {
	if !usage.available() {
		return windows
	}
	byID := map[string]officialMeter{
		"5h":      usage.Rolling,
		"weekly":  usage.Weekly,
		"monthly": usage.Monthly,
	}
	for _, row := range windows {
		id, _ := row["id"].(string)
		meter, ok := byID[id]
		if !ok || meter.Status == "" {
			continue
		}
		percent := math.Min(math.Max(meter.Percent, 0), 100)
		row["used_pct"] = round1(percent)
		row["remaining_pct"] = round1(100 - percent)
		row["status"] = meter.Status
		row["source"] = "official"
		if meter.ResetsAt != "" {
			row["reset_at"] = meter.ResetsAt
			if at, errParse := time.Parse(time.RFC3339, meter.ResetsAt); errParse == nil {
				row["reset_in_sec"] = int64(at.Sub(timeNow()).Seconds())
			}
		}
	}
	return windows
}

// buildModelQuotaGroups renders the per-model rows the panel expands under an
// account: one group per model with the three rolling windows, matching the
// granularity of the upstream console ("DeepSeek V4.1 Flash  5h $0.05/$20.00").
// Only models with observed spend are listed, plus free models that consumed
// something; an account with 40 idle models would otherwise bury the live ones.
func buildModelQuotaGroups(perModel map[string]modelWindowUsage, tierID string, now time.Time) []map[string]any {
	models := make([]string, 0, len(perModel))
	for model, u := range perModel {
		if u.Requests == 0 {
			continue
		}
		if _, ok := capsForModel(tierID, model); !ok {
			continue
		}
		models = append(models, model)
	}
	sort.Strings(models)

	groups := make([]map[string]any, 0, len(models))
	for _, model := range models {
		u := perModel[model]
		caps, _ := capsForModel(tierID, model)
		windows := make([]map[string]any, 0, len(rollingWindows))
		for i, w := range rollingWindows {
			capVal := caps.Caps[i]
			usedPct := 0.0
			if !caps.Unbounded && capVal > 0 {
				usedPct = math.Min(math.Max(u.Allowance[i]/capVal*100, 0), 100)
			}
			resetAt := now.Add(w.dur)
			if !u.Oldest[i].IsZero() {
				resetAt = u.Oldest[i].Add(w.dur)
			}
			windows = append(windows, map[string]any{
				"id":            w.name,
				"label":         windowLabel(w.name),
				"used":          round4(u.Allowance[i]),
				"cap":           round4(capVal),
				"used_pct":      round1(usedPct),
				"remaining_pct": round1(100 - usedPct),
				"reset_at":      resetAt.UTC().Format(time.RFC3339),
				"reset_in_sec":  int64(resetAt.Sub(now).Seconds()),
				"capped":        !caps.Unbounded && capVal > 0,
				"unbounded":     caps.Unbounded,
			})
		}
		groups = append(groups, map[string]any{
			"model":    model,
			"requests": u.Requests,
			"peak_pct": round1(peakWindowUsage(caps, u)),
			"unbounded": caps.Unbounded,
			"windows":  windows,
		})
	}
	return groups
}

// peakWindowUsage returns the most consumed share across the three windows for
// one model, which is the honest headline number for that model.
func peakWindowUsage(caps windowCaps, u modelWindowUsage) float64 {
	if caps.Unbounded {
		return 0
	}
	peak := 0.0
	for i := range rollingWindows {
		if caps.Caps[i] <= 0 {
			continue
		}
		if pct := u.Allowance[i] / caps.Caps[i] * 100; pct > peak {
			peak = pct
		}
	}
	return peak
}

// windowLabel is the operator-facing name of each rolling window. The official
// console calls them 5-hour / weekly / monthly; the Chinese panel mirrors that
// wording so the two screenshots line up.
func windowLabel(id string) string {
	switch id {
	case "5h":
		return "5 小时窗口"
	case "weekly":
		return "每周窗口"
	case "monthly":
		return "每月窗口"
	default:
		return id
	}
}

// buildQuotaView returns the pluginapi quota shape plus a flat per-model view
// the panel renders directly. When auth_index is empty the aggregate across all
// credentials is reported.
func buildQuotaView(authIndex string) map[string]any {
	tier := currentConfig().Plan
	if strings.TrimSpace(authIndex) != "" {
		if entry, err := findAuthByIndex(authIndex); err == nil {
			cred, _ := parseStoredCredential([]byte(entry.JSON))
			tier = firstNonEmpty(normalizePlanTier(cred.Note), cred.Plan, currentPlanForAuth(authIndex), tier)
		}
	}
	tierID, planLabel := planTierAndLabel(tier)
	monthlyCaps := monthlyCapByPlan[tierID]

	enabled, _ := enabledModelsForAuth(authIndex)
	perModel := computeModelWindowTotals(authIndex, timeNow())

	groups := make([]map[string]any, 0, len(enabled))
	for _, id := range enabled {
		buckets, ok := buildModelBuckets(id, monthlyCaps, perModel[id], timeNow())
		if !ok {
			continue
		}
		flat := make([]map[string]any, 0, len(buckets))
		for _, b := range buckets {
			flat = append(flat, map[string]any{
				"window":     b.Window,
				"remaining":  b.RemainingFraction,
				"reset_time": b.ResetTime,
				"description": b.Description,
			})
		}
		spec := lookupModelSpec(id)
		groups = append(groups, map[string]any{
			"model":        id,
			"display_name": spec.DisplayName,
			"protocol":     string(spec.Protocol),
			"buckets":      flat,
		})
	}
	return map[string]any{
		"auth_index":   authIndex,
		"plan":         tierID,
		"plan_label":   planLabel,
		"monthly_cap":  round4(sumMonthlyCaps(monthlyCaps)),
		"groups":       groups,
		"group_count":  len(groups),
	}
}

// buildModelsView flattens the catalog for the panel table. With authIndex it
// narrows the list to the models the host enabled for that credential, which is
// what the model-test dialog must offer: running a model the account does not
// serve only produces "unknown provider for model ..." from upstream.
func buildModelsView(authIndex string) map[string]any {
	infos := currentCatalogModelInfos()
	allowed := map[string]bool{}
	scoped := false
	if strings.TrimSpace(authIndex) != "" {
		// enabledModelsByAuthID is keyed by the credential file name (what the
		// executor receives), while the panel only knows auth_index. Try every
		// spelling of this credential before accepting the fallback list, which
		// enabledModelsForAuth returns in full when nothing is cached.
		for _, key := range usageKeysForAuth(authIndex) {
			ids, errEnabled := enabledModelsForAuth(key)
			if errEnabled != nil || len(ids) == 0 || len(ids) >= len(infos) {
				continue
			}
			for _, id := range ids {
				allowed[id] = true
			}
			scoped = true
			break
		}
	}
	rows := make([]map[string]any, 0, len(infos))
	for _, info := range infos {
		if scoped && !allowed[info.ID] {
			continue
		}
		levels := []string{}
		maxBudget := 0
		if info.Thinking != nil {
			levels = info.Thinking.Levels
			maxBudget = info.Thinking.Max
		}
		rows = append(rows, map[string]any{
			"id":            info.ID,
			"display_name":  info.DisplayName,
			"protocol":      info.Type,
			"context":       info.ContextLength,
			"max_output":    info.MaxCompletionTokens,
			"levels":        levels,
			"thinking_max":  maxBudget,
			"has_quota_cap": hasPublishedCap(info.ID),
		})
	}
	return map[string]any{
		"models":      rows,
		"count":       len(rows),
		"auth_scoped": scoped,
	}
}

func buildStatusView() map[string]any {
	usageMu.RLock()
	events := len(usageEvents)
	plans := len(planByAuthID)
	usageMu.RUnlock()
	return map[string]any{
		"plugin":        pluginID,
		"version":       pluginVersion(),
		"config":        configView(),
		"catalog":       catalogStatus(),
		"usage_events":  events,
		"plans_tracked": plans,
		"auth_prefix":   opencodeAuthPrefix,
	}
}

func configView() map[string]any {
	cfg := currentConfig()
	return map[string]any{
		"enabled":             cfg.Enabled,
		"priority":            cfg.Priority,
		"plan":                cfg.Plan,
		"session_id":          cfg.SessionID,
		"console_url":         cfg.ConsoleURL,
		"inference_base_url":  cfg.InferenceBaseURL,
		"user_agent":          cfg.UserAgent,
	}
}

func handlePanelRefresh(req managementRequest) map[string]any {
	// Rewind the throttle so the next call really re-fetches instead of
	// returning the cached catalog.
	catalogMu.Lock()
	lastCatalogFetch = timeZero()
	catalogMu.Unlock()
	hostCallbackID := ""
	if len(req.Body) > 0 {
		var body map[string]any
		if json.Unmarshal(req.Body, &body) == nil {
			hostCallbackID = stringFromMap(body, "host_callback_id")
		}
	}
	refreshCatalogFromUpstream(hostCallbackID)
	return map[string]any{"success": true, "catalog": catalogStatus()}
}

// handlePanelPlan pins a tier for one credential. It writes to the in-memory
// map only: the panel override is a display decision, not a credential edit, so
// the stored auth JSON is left untouched.
func handlePanelPlan(req managementRequest) map[string]any {
	var body map[string]any
	if errUnmarshal := json.Unmarshal(req.Body, &body); errUnmarshal != nil {
		return map[string]any{"success": false, "error": errUnmarshal.Error()}
	}
	authIndex := stringFromMap(body, "auth_index", "auth_id")
	tier := normalizePlanTier(stringFromMap(body, "plan"))
	if authIndex == "" {
		return map[string]any{"success": false, "error": "auth_index is required"}
	}
	if tier == "" {
		return map[string]any{"success": false, "error": "plan must be 'go' or 'go-plus'"}
	}
	usageMu.Lock()
	planByAuthID[authIndex] = tier
	usageMu.Unlock()
	_, planLabel := planTierAndLabel(tier)
	return map[string]any{"success": true, "auth_index": authIndex, "plan": tier, "plan_label": planLabel}
}

// handlePanelTestActive sends one real completion through the executor path for
// the chosen model (body: {auth_index, model}). The request runs exactly like a
// client call, so it is billed and recorded in usage like any other request.
// Without a model it falls back to the tier probe, which also refreshes the
// detected plan. Outcomes are reported as data, never as a transport error, so
// the panel can render a failed row instead of a broken request.
func handlePanelTestActive(req managementRequest) map[string]any {
	var body map[string]any
	if errUnmarshal := json.Unmarshal(req.Body, &body); errUnmarshal != nil {
		return map[string]any{"success": false, "error": errUnmarshal.Error()}
	}
	authIndex := stringFromMap(body, "auth_index", "auth_id")
	model := strings.TrimSpace(stringFromMap(body, "model"))
	if model != "" {
		return handleTestModelCall(authIndex, model, stringFromMap(body, "host_callback_id"))
	}
	entry, errFind := findAuthByIndex(authIndex)
	if errFind != nil {
		return map[string]any{"success": false, "error": errFind.Error()}
	}
	cred, okParse := parseStoredCredential([]byte(entry.JSON))
	if !okParse {
		return map[string]any{"success": false, "error": "credential is not parseable"}
	}
	token := firstNonEmpty(cred.AccessToken, cred.APIKey)
	hostCallbackID := stringFromMap(body, "host_callback_id")
	tier := probeAccountPlanTier(hostCallbackID, token, cred.OrgID)
	if tier == "" {
		return map[string]any{
			"success":    false,
			"auth_index": entry.AuthIndex,
			"error":      "probe call failed: upstream did not report a billing source",
		}
	}
	usageMu.Lock()
	planByAuthID[entry.AuthIndex] = tier
	usageMu.Unlock()
	_, planLabel := planTierAndLabel(tier)
	return map[string]any{
		"success":    true,
		"auth_index": entry.AuthIndex,
		"plan":       tier,
		"plan_label": planLabel,
	}
}

// handleTestModelCall runs one minimal chat turn on model through the same
// executor path a client request takes, so the result also lands in usage.
// It reports the outcome as data: ok, elapsed and the model echo on success,
// error on failure.
func handleTestModelCall(authIndex, model, hostCallbackID string) map[string]any {
	entry, errFind := findAuthByIndex(authIndex)
	if errFind != nil {
		return map[string]any{"success": false, "error": errFind.Error(), "model": model}
	}
	// A host-dispatched executor request arrives with the credential already
	// unpacked; a management-triggered one must fetch it, or prepareUpstreamRequest
	// stops at "credential has no access token or API key".
	storage, errStorage := hostAuthGetJSON(authIndex)
	if errStorage != nil {
		return map[string]any{
			"success": false,
			"model":   model,
			"error":   fmt.Sprintf("读取凭据失败: %v", errStorage),
		}
	}
	if len(storage) == 0 {
		return map[string]any{"success": false, "model": model, "error": "读取凭据失败: 凭据为空"}
	}
	start := time.Now()
	// Marshal instead of concatenating: model comes from the request body, and a
	// quote in it would otherwise turn the probe into a malformed payload.
	payload, errPayload := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
		"max_tokens": 8,
		"stream":     false,
	})
	if errPayload != nil {
		return map[string]any{"success": false, "model": model, "error": errPayload.Error()}
	}
	call := rpcExecutorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			// The executor is handed the credential file name, while
			// host.auth.list exposes the bare account name; usageAuthKey is the
			// one place that reconciles the two, so a test call is recorded
			// under the same key real traffic uses.
			AuthID:          usageAuthKey(*entry),
			AuthProvider:    providerID,
			Model:           model,
			Format:          "openai",
			Payload:         payload,
			OriginalRequest: payload,
			StorageJSON:     storage,
		},
		HostCallbackID: hostCallbackID,
	}
	if _, errExec := executeNonStream(context.Background(), call); errExec != nil {
		return map[string]any{
			"success": false,
			"model":   model,
			"error":   fmt.Sprintf("测试失败 (模型: %s): %v", model, errExec),
		}
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	return map[string]any{
		"success": true,
		"model":   model,
		"elapsed": elapsed.String(),
		"message": fmt.Sprintf("测试成功 (模型: %s, 耗时: %v)", model, elapsed),
	}
}

// handlePanelImport accepts either a single credential object or a wrapped
// {"accounts":[...]} document and hands each entry to auth.parse, which is the
// same path a normal file drop takes.
func handlePanelImport(req managementRequest) map[string]any {
	if len(req.Body) == 0 {
		return map[string]any{"success": false, "error": "empty body"}
	}
	var single map[string]any
	if errSingle := json.Unmarshal(req.Body, &single); errSingle != nil {
		return map[string]any{"success": false, "error": "body must be a JSON object"}
	}
	candidates := []map[string]any{single}
	if list, ok := single["accounts"].([]any); ok {
		candidates = candidates[:0]
		for _, item := range list {
			if obj, okObj := item.(map[string]any); okObj {
				candidates = append(candidates, obj)
			}
		}
	}
	imported := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		raw, _ := marshalJSONNoEscape(candidate)
		cred, okParse := parseStoredCredential(raw)
		if !okParse {
			imported = append(imported, map[string]any{"success": false, "error": "unrecognised credential shape"})
			continue
		}
		authData := buildAuthDataFromCredential(cred, "", "")
		imported = append(imported, map[string]any{
			"success":   true,
			"file_name": authData.FileName,
			"label":     authData.Label,
			"auth_id":   authData.ID,
		})
	}
	return map[string]any{"success": true, "imported": imported, "count": len(imported)}
}

// -----------------------------------------------------------------------------
// Small shared helpers used only by the panel views.
// -----------------------------------------------------------------------------

func currentPlanForAuth(authIndex string) string {
	keys := usageKeysForAuth(authIndex)
	usageMu.RLock()
	defer usageMu.RUnlock()
	for _, key := range keys {
		if tier := planByAuthID[key]; tier != "" {
			return tier
		}
	}
	return ""
}

func sumMonthlyCaps(caps map[string]float64) float64 {
	var total float64
	for _, v := range caps {
		total += v
	}
	return total
}

func hasPublishedCap(modelID string) bool {
	if unlimitedModels[modelID] {
		return true
	}
	for _, caps := range monthlyCapByPlan {
		if _, ok := caps[modelID]; ok {
			return true
		}
	}
	return false
}

func round4(v float64) float64 {
	return float64(int64(v*10000+0.5)) / 10000
}

// round1 keeps percentages at one decimal, matching the official console's
// "13% used" / "45% used" presentation.
func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func formatExpiry(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return timeFromUnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")
}

var _ = fmt.Sprintf
