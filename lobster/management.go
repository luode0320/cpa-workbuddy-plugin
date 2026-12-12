// management.go implements the plugin-owned Management API and the browser
// dashboard. The API shape mirrors the workbuddy provider: a resource page at
// /v0/resource/plugins/<id>/panel plus JSON endpoints under
// /v0/management/plugins/<id>/.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	resourcePath = "/panel"
	menuLabel    = "Lobster"
)

// managementRegistration advertises the plugin-owned Management API routes and
// the browser-navigable resource page rendered as a sidebar menu in the CPA
// Management Center.
func managementRegistration() pluginapi.ManagementRegistrationResponse {
	base := "/plugins/" + providerName
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "LobsterAI 账号列表：积分、签到状态、错误信息。"},
			{Method: http.MethodPost, Path: base + "/refresh", Description: "强制刷新全部账号积分并写回凭据备注。"},
			{Method: http.MethodGet, Path: base + "/credits", Description: "积分快照（兼容旧接口，refresh=1 强制回源）。"},
			{Method: http.MethodPost, Path: base + "/checkin", Description: "执行每日签到，可选 body {auth_index} 指定单个账号。"},
			{Method: http.MethodGet, Path: base + "/checkin/status", Description: "自动签到调度状态。"},
			{Method: http.MethodPost, Path: base + "/checkin/config", Description: "开关自动签到（body: {enabled:true|false}）。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "某账号可用模型列表（auth_index 查询参数）。"},
			{Method: http.MethodPost, Path: base + "/test-active", Description: "对某账号的指定模型发起一次最小推理探测（body: {auth_index, model}），无副作用。"},
			{Method: http.MethodGet, Path: base + "/export", Description: "导出全部 LobsterAI 凭据为单个 JSON 备份文档（可再导入）。"},
			{Method: http.MethodGet, Path: base + "/export/zip", Description: "导出 zip，每个账号一个独立 JSON 凭据文件。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除一个账号及其认证文件（body: {auth_index}）。"},
			{Method: http.MethodGet, Path: base + "/config", Description: "当前生效配置（脱敏）。"},
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: resourcePath, Menu: menuLabel, Description: "LobsterAI 面板：账号积分、签到、模型与配置。"},
		},
	}
}

// accountCredits is one dashboard row.
type accountCredits struct {
	AuthIndex string  `json:"auth_index"`
	Name      string  `json:"name"`
	Label     string  `json:"label"`
	Nickname  string  `json:"nickname,omitempty"`
	UID       string  `json:"uid,omitempty"`
	Status    string  `json:"status"`
	Disabled  bool    `json:"disabled"`
	Credits   float64 `json:"credits"`
	// Stale marks a balance recovered from the credential note because the live
	// profile-summary call failed. The panel renders it as a stale snapshot.
	Stale   bool           `json:"stale,omitempty"`
	Items   []creditItem   `json:"items,omitempty"`
	Note    string         `json:"note,omitempty"`
	Checkin map[string]any `json:"checkin,omitempty"`
	// QuotaHoldUntil is set while a local credit-exhaustion cooldown is active.
	QuotaHoldUntil string `json:"quota_hold_until,omitempty"`
	// TokenExpiry is the access token expiry, RFC3339 in UTC. Sourced from the
	// stored expiresAt (falling back to the JWT exp claim) so the panel can show
	// it without any extra credentialed upstream call.
	TokenExpiry string `json:"token_expiry,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	Success     int64  `json:"success,omitempty"`
	Failed      int64  `json:"failed,omitempty"`
	Err         string `json:"error,omitempty"`
	// Source says where Credits came from: a live upstream read, the short TTL
	// cache, or the persisted note (stale fallback).
	Source creditSource `json:"source,omitempty"`
	// outcome is internal: it distinguishes "upstream answered" from "we never
	// asked" so the background refresher cannot mistake a cache hit or a failed
	// read for an unchanged balance.
	outcome creditOutcome
}

func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")

	// Browser resource route (unauthenticated): the HTML is static and carries
	// no credentials; every data call goes through the authenticated management
	// prefix with the key the page reads from the CPA panel.
	resPrefix := "/v0/resource/plugins/" + providerName
	if req.Method == http.MethodGet && strings.HasPrefix(path, resPrefix) {
		sub := strings.TrimPrefix(path, resPrefix)
		return okEnvelope(mgmtHTMLResponse(servePanel(sub)))
	}

	base := "/v0/management/plugins/" + providerName
	switch {
	case req.Method == http.MethodGet && path == base+"/accounts":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildDashboard(req.Query.Get("refresh") == "1")))
	case req.Method == http.MethodPost && path == base+"/refresh":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, buildDashboard(true)))
	case req.Method == http.MethodGet && path == base+"/credits":
		rows := collectCredits(req.Query.Get("refresh") == "1")
		return okEnvelope(mgmtJSONResponse(http.StatusOK, creditsPayload(rows)))
	case req.Method == http.MethodPost && path == base+"/checkin":
		var body struct {
			AuthIndex string `json:"auth_index"`
		}
		_ = json.Unmarshal(req.Body, &body)
		return okEnvelope(mgmtJSONResponse(http.StatusOK, map[string]any{"results": runCheckin(body.AuthIndex)}))
	case req.Method == http.MethodGet && path == base+"/checkin/status":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, autoCheckinSnapshot()))
	case req.Method == http.MethodPost && path == base+"/checkin/config":
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if body.Enabled == nil {
			return okEnvelope(mgmtJSONResponse(http.StatusBadRequest, map[string]any{"error": "enabled is required"}))
		}
		setCheckinAuto(*body.Enabled)
		return okEnvelope(mgmtJSONResponse(http.StatusOK, autoCheckinSnapshot()))
	case req.Method == http.MethodGet && path == base+"/models":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleModelsForDashboard(req.Query.Get("auth_index"))))
	case req.Method == http.MethodPost && path == base+"/test-active":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleTestActive(req)))
	case req.Method == http.MethodGet && path == base+"/export":
		payload, errExport := handleExport()
		if errExport != nil {
			return okEnvelope(mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": errExport.Error()}))
		}
		return okEnvelope(mgmtJSONResponse(http.StatusOK, payload))
	case req.Method == http.MethodGet && path == base+"/export/zip":
		archive, errZip := handleExportZip()
		if errZip != nil {
			return okEnvelope(mgmtJSONResponse(http.StatusInternalServerError, map[string]any{"error": errZip.Error()}))
		}
		return okEnvelope(mgmtZipResponse(archive))
	case req.Method == http.MethodPost && path == base+"/delete":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, handleDeleteAuth(req)))
	case req.Method == http.MethodGet && path == base+"/config":
		return okEnvelope(mgmtJSONResponse(http.StatusOK, effectiveConfig()))
	default:
		return okEnvelope(mgmtJSONResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path}))
	}
}

func mgmtHTMLResponse(body []byte) pluginapi.ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: body}
}

func mgmtJSONResponse(status int, v any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(v)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: h, Body: body}
}

// mgmtZipResponse streams a binary attachment. The panel fetches it as a blob, so
// no filename is required here; the browser side names the download.
func mgmtZipResponse(body []byte) pluginapi.ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "application/zip")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: body}
}

func effectiveConfig() map[string]any {
	cfg := currentConfig()
	return map[string]any{
		"upstream_base":      cfg.upstreamBase(),
		"client_version":     cfg.clientVersion(),
		"force_stream":       cfg.forceStream(),
		"exclude_models":     cfg.ExcludeModels,
		"alias_models":       cfg.AliasModels,
		"alias_prefix":       cfg.aliasPrefix(),
		"checkin_auto":       cfg.checkinAuto(),
		"checkin_minutes":    cfg.checkinIntervalMinutes(),
		"quota_minutes":      cfg.quotaRefreshMinutes(),
		"callback_bind_host": cfg.callbackBindHost(),
		"callback_port":      cfg.callbackPort(),
	}
}

// buildDashboard assembles the account list consumed by panel.html.
func buildDashboard(force bool) map[string]any {
	rows := collectCredits(force)
	sum := summarize(rows)
	cfg := currentConfig()
	return map[string]any{
		"provider":       providerName,
		"accounts":       rows,
		"summary":        sum,
		"auto_checkin":   autoCheckinSnapshot(),
		"config":         effectiveConfig(),
		"server_time":    time.Now().Format("2006-01-02 15:04:05"),
		"upstream":       cfg.upstreamBase(),
		"client_version": cfg.clientVersion(),
	}
}

func summarize(rows []accountCredits) map[string]any {
	var total float64
	disabledN, errorN := 0, 0
	for _, r := range rows {
		total += r.Credits
		if r.Disabled {
			disabledN++
		}
		if r.Err != "" {
			errorN++
		}
	}
	return map[string]any{
		"account_count":  len(rows),
		"total_credits":  total,
		"disabled_count": disabledN,
		"error_count":    errorN,
	}
}

func creditsPayload(rows []accountCredits) map[string]any {
	sum := summarize(rows)
	return map[string]any{
		"provider":         providerName,
		"accounts":         rows,
		"total_credits":    sum["total_credits"],
		"account_count":    sum["account_count"],
		"generated_at":     time.Now().Format(time.RFC3339),
		"upstream":         currentConfig().upstreamBase(),
		"client_version":   currentConfig().clientVersion(),
		"auto_checkin":     autoCheckinSnapshot(),
		"effective_config": effectiveConfig(),
	}
}

// handleModelsForDashboard returns the model list for one credential so the
// panel can show what the account can actually call.
func handleModelsForDashboard(authIndex string) map[string]any {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	raw, err := hostAuthGet(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	sa, err := parseStored(raw)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	specs := modelsForAuth(context.Background(), sa)
	out := make([]map[string]any, 0, len(specs))
	// Second guard on the client-visible id: aliasFor is a plain prefix join, so
	// two distinct upstream ids can only collide if the prefix makes them equal.
	// Keeping the check here means the picker never renders the same row twice.
	seenIDs := make(map[string]struct{}, len(specs))
	for _, m := range specs {
		id := aliasFor(m.modelID)
		if _, dup := seenIDs[id]; dup {
			continue
		}
		seenIDs[id] = struct{}{}
		out = append(out, map[string]any{
			"id":             id,
			"name":           m.modelID,
			"display_name":   m.displayName,
			"context_length": m.contextLength,
		})
	}
	return map[string]any{"auth_index": authIndex, "models": out, "count": len(out)}
}

// handleDeleteAuth removes one credential file after validating that it really
// belongs to this plugin. The host file watcher drops the account afterwards.
func handleDeleteAuth(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	rec, err := hostAuthGetRecord(authIndex)
	if err != nil {
		return map[string]any{"error": "host.auth.get: " + err.Error(), "auth_index": authIndex}
	}
	path := strings.TrimSpace(rec.Path)
	if path == "" {
		return map[string]any{"error": "认证文件路径缺失，无法安全删除", "auth_index": authIndex}
	}
	base := strings.ToLower(filepath.Base(path))
	if !strings.HasSuffix(base, ".json") || !strings.HasPrefix(base, authFilePrefix) {
		return map[string]any{"error": "拒绝删除：文件名不属于 LobsterAI 凭据", "auth_index": authIndex}
	}
	// Refuse relative paths and any traversal component: the host reports an
	// absolute path under its auth directory, and deletion must never escape it.
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || strings.Contains(clean, "..") {
		return map[string]any{"error": "拒绝删除：路径不安全", "auth_index": authIndex}
	}
	if err := os.Remove(path); err != nil {
		return map[string]any{"error": "删除认证文件失败: " + err.Error(), "auth_index": authIndex}
	}
	creditCacheMu.Lock()
	delete(creditCache, authIndex)
	creditCacheMu.Unlock()
	return map[string]any{"ok": true, "auth_index": authIndex, "deleted": base}
}

// ---------------------------------------------------------------------------
// Credit collection
// ---------------------------------------------------------------------------

var (
	creditCacheMu sync.RWMutex
	creditCache   = map[string]cachedCredits{}
)

type cachedCredits struct {
	credits float64
	items   []creditItem
	at      time.Time
}

const creditCacheTTL = 60 * time.Second

// creditOutcome is what one credit lookup turned out to be: a live upstream
// reading, a cached one, or a refusal. Only creditLive may be handed to the
// background plane, because it is the only outcome that proves upstream
// actually answered — everything else must not be treated as "the balance is
// still the same, skip the note".
type creditOutcome int

const (
	creditLive creditOutcome = iota
	creditCached
	creditSkipped
	creditReadFailed
	creditFetchFailed
)

// creditSource describes where the reported balance came from.
type creditSource string

const (
	creditSourceLive  creditSource = "live"
	creditSourceCache creditSource = "cache"
	creditSourceNote  creditSource = "note"
)

// collectCredits walks every LobsterAI credential the host knows about and
// resolves its live balance, writing the value back into the credential note so
// the Management Center's credential list shows it inline. force bypasses the
// short TTL cache and is what the management endpoints use for refresh=1.
func collectCredits(force bool) []accountCredits {
	return collectCreditsWith(force, func(pluginapi.HostAuthFileEntry, creditOutcome) bool { return true })
}

// uidForAuthEntry resolves the account uid of a host credential entry without
// an upstream call. It is used by callers that must decide whether to contact
// the account at all (e.g. the suspension gate), so an unreadable credential
// yields "" and is handled by the caller's normal path.
func uidForAuthEntry(e pluginapi.HostAuthFileEntry) string {
	raw, err := hostAuthGet(e.AuthIndex)
	if err != nil {
		return ""
	}
	sa, err := parseStored(raw)
	if err != nil {
		return ""
	}
	return sa.Account.UID
}

// collectCreditsWith runs the same walk but gives the caller a veto per
// credential before anything is requested upstream: visit receives the entry
// and the outcome of a cache lookup that has already happened, and returning
// false skips the credential for this round.
func collectCreditsWith(force bool, visit func(pluginapi.HostAuthFileEntry, creditOutcome) bool) []accountCredits {
	entries, err := hostAuthList()
	return collectCreditsFrom(force, entries, err, visit)
}

// collectCreditsFrom is collectCreditsWith with the credential list supplied by
// the caller. The background refresher goes through it so tests can drive a real
// fleet: the host seam reports nothing outside a host, and a single sentinel row
// cannot show whether per-account decisions (skip, back-off) actually work.
func collectCreditsFrom(force bool, entries []pluginapi.HostAuthFileEntry, err error, visit func(pluginapi.HostAuthFileEntry, creditOutcome) bool) []accountCredits {
	if err != nil {
		// Sentinel row so the dashboard can show why the list is empty. The
		// background refresher must not mistake it for a credential read.
		row := accountCredits{Name: "-", Status: "读取凭据失败", Err: err.Error(), outcome: creditReadFailed}
		return []accountCredits{row}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	out := make([]accountCredits, 0, len(entries))
	for _, e := range entries {
		if visit != nil && !visit(e, cachedOutcome(e, force)) {
			continue
		}
		out = append(out, creditsForEntry(e, force))
	}
	return out
}

// purgeCreditCacheForTest drops every cached balance. Only tests need it: the
// cache is normally left to expire on its own TTL.
func purgeCreditCacheForTest() {
	creditCacheMu.Lock()
	creditCache = map[string]cachedCredits{}
	creditCacheMu.Unlock()
}

// cachedOutcome reports whether the next creditsForEntry call would be served
// from the TTL cache.
func cachedOutcome(e pluginapi.HostAuthFileEntry, force bool) creditOutcome {
	if force {
		return creditLive
	}
	creditCacheMu.RLock()
	cached, ok := creditCache[firstNonEmpty(e.AuthIndex, e.Name)]
	creditCacheMu.RUnlock()
	if ok && time.Since(cached.at) < creditCacheTTL {
		return creditCached
	}
	return creditLive
}

func creditsForEntry(e pluginapi.HostAuthFileEntry, force bool) accountCredits {
	row := accountCredits{
		AuthIndex: e.AuthIndex,
		Name:      e.Name,
		Label:     firstNonEmpty(e.Label, e.Name),
		Status:    "ok",
		Disabled:  e.Disabled,
		Success:   e.Success,
		Failed:    e.Failed,
		Checkin:   checkinStatusFor(e.AuthIndex),
	}
	if !e.CreatedAt.IsZero() {
		row.CreatedAt = e.CreatedAt.Format(time.RFC3339)
	}
	if e.Disabled {
		row.Status = "已禁用"
	}

	raw, err := hostAuthGet(e.AuthIndex)
	if err != nil {
		row.Status = "读取失败"
		row.Err = truncate(err.Error(), 160)
		row.outcome = creditReadFailed
		return row
	}
	sa, err := parseStored(raw)
	if err != nil {
		row.Status = "凭据解析失败"
		row.Err = truncate(err.Error(), 160)
		row.outcome = creditReadFailed
		return row
	}
	row.UID = sa.Account.UID
	row.Nickname = sa.Account.Nickname
	row.Note = sa.Note
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		row.TokenExpiry = time.Unix(exp, 0).UTC().Format(time.RFC3339)
	} else if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
		row.TokenExpiry = time.Unix(exp, 0).UTC().Format(time.RFC3339)
	}
	if row.Label == "" {
		row.Label = sa.displayName()
	}
	if until, ok := quotaHoldSnapshot()[normalizeAccountKey(sa.Account.UID)]; ok {
		row.QuotaHoldUntil = until.Format(time.RFC3339)
	}

	cacheKey := firstNonEmpty(e.AuthIndex, e.Name)
	creditCacheMu.RLock()
	cached, ok := creditCache[cacheKey]
	creditCacheMu.RUnlock()
	if ok && !force && time.Since(cached.at) < creditCacheTTL {
		row.Credits = cached.credits
		row.Items = cached.items
		row.Source = creditSourceCache
		row.outcome = creditCached
		return row
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	quota, err := newClient(currentConfig()).fetchQuota(ctx, sa)
	if err != nil {
		authErr := isAuthError(err)
		if authErr {
			row.Status = "登录已失效，需重新登录"
		} else {
			row.Status = "查询失败"
		}
		row.Err = truncate(err.Error(), 160)
		row.outcome = creditFetchFailed
		// An expired login must not display a stale balance as if it were live;
		// a transient query failure may fall back to the last persisted note.
		if !authErr {
			if stale, ok := parseNoteCredits(sa.Note); ok {
				row.Credits = stale
				row.Stale = true
				row.Source = creditSourceNote
			}
		}
		return row
	}
	row.Credits = quota.TotalCreditsRemaining
	row.Items = quota.CreditItems
	row.Source = creditSourceLive
	row.outcome = creditLive

	creditCacheMu.Lock()
	creditCache[cacheKey] = cachedCredits{credits: row.Credits, items: row.Items, at: time.Now()}
	creditCacheMu.Unlock()

	note := creditNoteFor(row.Credits)
	if want, ok := noteCreditsFor(sa.Note); ok && want == row.Credits {
		// The stored note already states this exact balance: rewriting the
		// credential file would only touch the auth directory (and re-trigger
		// the host's credential watcher) without changing anything a human can
		// see.
		row.Status = "ok"
		return row
	}
	if err := persistNote(firstNonEmpty(e.Path, e.Name), raw, note); err != nil {
		logWarn("persist credit note failed", map[string]any{"name": e.Name, "error": truncate(err.Error(), 160)})
	} else {
		row.Status = "ok（已同步到凭据备注）"
	}
	return row
}

// creditNoteFor renders the display-only balance note stored in a credential.
func creditNoteFor(credits float64) string {
	return fmt.Sprintf("龙虾 · 剩余 %s 积分", formatCredits(credits))
}

// noteCreditsFor reads the balance out of an existing note, accepting both the
// current "龙虾 · 剩余 12 积分" form and a bare "剩余 12 积分" prefix.
func noteCreditsFor(note string) (float64, bool) {
	return parseNoteCredits(note)
}

// persistNote rewrites the credential JSON with a human-readable balance note.
//
// The file is written directly (atomic temp+rename) rather than through
// host.auth.save: the host's save path re-parses auth files with its generic
// builder, which derives the credential label from the "type" field and would
// reset a friendly label back to the provider key. Writing the file lets the
// host watcher reload it through this plugin's own auth.parse, which keeps the
// label (nickname) intact.
func persistNote(path string, raw []byte, note string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("empty auth file path")
	}
	if !strings.HasSuffix(strings.ToLower(path), ".json") {
		return fmt.Errorf("credential %s is not backed by a json file", filepath.Base(path))
	}
	if current, errRead := os.ReadFile(path); errRead == nil && len(current) > 0 {
		// Prefer the freshest on-disk payload so a concurrent token refresh is
		// not clobbered by our stale copy.
		raw = current
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode auth file: %w", err)
	}
	quoted, err := json.Marshal(note)
	if err != nil {
		return err
	}
	if prev, ok := doc["note"]; ok && string(prev) == string(quoted) {
		return nil
	}
	doc["note"] = quoted
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------------------
// host callbacks
// ---------------------------------------------------------------------------

func hostAuthList() ([]pluginapi.HostAuthFileEntry, error) {
	rawEnv, err := hostCall(pluginabi.MethodHostAuthList, nil)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	// Filter by the plugin-owned prefix; the host list contains every provider.
	out := make([]pluginapi.HostAuthFileEntry, 0, len(resp.Files))
	for _, f := range resp.Files {
		if isLobsterAuthEntry(f) {
			out = append(out, f)
		}
	}
	return out, nil
}

// hostAuthGetRecord returns the full host.auth.get payload (path included).
func hostAuthGetRecord(authIndex string) (*rpcHostAuthGetResponse, error) {
	body, err := json.Marshal(pluginapi.HostAuthGetRequest{AuthIndex: authIndex})
	if err != nil {
		return nil, err
	}
	rawEnv, err := hostCall(pluginabi.MethodHostAuthGet, body)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp rpcHostAuthGetResponse
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

type rpcHostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

func hostAuthGet(authIndex string) ([]byte, error) {
	rec, err := hostAuthGetRecord(authIndex)
	if err != nil {
		return nil, err
	}
	if len(rec.JSON) == 0 {
		return nil, fmt.Errorf("credential %s has no payload", authIndex)
	}
	return rec.JSON, nil
}

func unwrapHostResult(raw []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode host envelope: %w", err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return nil, fmt.Errorf("host returned not-ok")
	}
	return env.Result, nil
}

// ---------------------------------------------------------------------------
// Daily check-in wrappers
// ---------------------------------------------------------------------------

// runCheckin claims the daily reward for one credential (authIndex != "") or all
// of them, returning one human-readable row per account.
func runCheckin(authIndex string) []map[string]any {
	entries, err := hostAuthList()
	if err != nil {
		return []map[string]any{{"error": err.Error()}}
	}
	out := make([]map[string]any, 0)
	for _, e := range entries {
		if authIndex != "" && e.AuthIndex != authIndex {
			continue
		}
		row := map[string]any{"auth_index": e.AuthIndex, "name": e.Name}
		raw, errGet := hostAuthGet(e.AuthIndex)
		if errGet != nil {
			row["error"] = errGet.Error()
			out = append(out, row)
			continue
		}
		sa, errParse := parseStored(raw)
		if errParse != nil {
			row["error"] = errParse.Error()
			out = append(out, row)
			continue
		}
		res, errCheckin := checkinWithTimeout(sa)
		if errCheckin != nil {
			row["status"] = "error"
			row["error"] = truncate(errCheckin.Error(), 200)
			recordCheckinOutcome(e.AuthIndex, time.Now(), "error", truncate(errCheckin.Error(), 200))
			out = append(out, row)
			continue
		}
		row["status"] = res.Status
		row["credits_granted"] = res.Credits
		row["note"] = res.Note
		if res.Balance > 0 {
			row["balance"] = res.Balance
		}
		recordCheckinOutcome(e.AuthIndex, time.Now(), res.Status, res.Note)
		out = append(out, row)
		// Drop the cached balance so the next dashboard load reflects the grant.
		creditCacheMu.Lock()
		delete(creditCache, e.AuthIndex)
		creditCacheMu.Unlock()
	}
	// A manual claim settles the day for the scheduler as well, so persist the
	// guard to both memory and disk.
	persistRuntimeState()
	return out
}

// runCheckinAll is the page-friendly wrapper returning display lines.
func runCheckinAll() []string {
	lines := make([]string, 0)
	for _, r := range runCheckin("") {
		name, _ := r["name"].(string)
		switch r["status"] {
		case "ok":
			lines = append(lines, fmt.Sprintf("%s 签到成功 +%s 积分", name, formatCredits(toFloat(r["credits_granted"]))))
		case "already":
			lines = append(lines, fmt.Sprintf("%s 今天已签到", name))
		case "unavailable":
			lines = append(lines, fmt.Sprintf("%s 当前无可用签到活动", name))
		default:
			lines = append(lines, fmt.Sprintf("%s 签到失败：%v", name, r["error"]))
		}
	}
	return lines
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	}
	return 0
}

// ---------------------------------------------------------------------------
// Background note refresher
// ---------------------------------------------------------------------------

var noteRefresherOnce sync.Once

// noteRefreshState is everything the background refresher remembers between
// rounds. It exists so the refresher can stop being "ask every account every
// interval": a round now only reaches upstream for accounts that are actually
// due, and an account whose last attempt failed is backed off instead of being
// retried on the next tick.
type noteRefreshState struct {
	mu sync.Mutex
	// per account: when it was last attempted, when it is due next, how many
	// consecutive failures it has, and the balance last persisted to its note.
	accounts map[string]*noteRefreshAccount
	// round counts completed rounds; observed is the balance this supervisor
	// last saw through the credential note (nil = never seen).
	round    int
	observed *float64
}

type noteRefreshAccount struct {
	lastAttempt time.Time
	nextDue     time.Time
	failures    int
	lastErr     string
	// knownCredits is the balance whose note was last observed on disk. When it
	// matches a previous note the account has not changed since, so an
	// unchanged upstream answer needs no request at all.
	knownCredits *float64
	knownNote    string
}

var noteRefresher = &noteRefreshState{accounts: map[string]*noteRefreshAccount{}}

// noteProbe reads one credential's stored note without touching upstream.
// credits/hasCredits report the balance recorded in the note, if any; err means
// the shortcut is unavailable (the account is then read live).
type noteProbe func(pluginapi.HostAuthFileEntry) (note string, credits float64, hasCredits bool, err error)

// tick is one round of the background refresher. It returns counters: accounts
// actually read from upstream ("accounts"), credentials skipped because they
// were not due or already matched ("skipped"/"unchanged") and failures.
//
// The decision uses only what the host reports without an upstream call: a
// credential whose stored note already records the same balance as the last
// observed value is skipped, and a failed account is skipped until its back-off
// expires. Anything the state cannot vouch for (new credential, changed note,
// never seen before) is read live, so the note is never left stale.
func (s *noteRefreshState) tick(now time.Time, probe noteProbe) map[string]int {
	entries, err := hostAuthList()
	return s.tickEntries(now, probe, entries, err)
}

// tickEntries is tick with an explicit credential list, so tests can run the
// per-account decisions against a real fleet instead of the host seam's sentinel.
func (s *noteRefreshState) tickEntries(now time.Time, probe noteProbe, entries []pluginapi.HostAuthFileEntry, listErr error) map[string]int {
	cfg := currentConfig()
	minutes := cfg.noteRefreshMinutes()
	if minutes <= 0 {
		return map[string]int{"accounts": 0, "skipped": 0, "disabled": 1}
	}
	window := time.Duration(minutes) * time.Minute
	base := cfg.noteRefreshJitter()
	retryBase := time.Duration(cfg.noteRefreshRetryMinutes()) * time.Minute

	s.mu.Lock()
	defer s.mu.Unlock()
	s.round++

	stats := map[string]int{"accounts": 0, "skipped": 0, "failed": 0, "unchanged": 0}
	rows := collectCreditsFrom(false, entries, listErr, func(e pluginapi.HostAuthFileEntry, _ creditOutcome) bool {
		key := firstNonEmpty(e.AuthIndex, e.Name)
		st := s.accounts[key]
		if st == nil {
			st = &noteRefreshAccount{}
			s.accounts[key] = st
		}
		if !st.nextDue.IsZero() && now.Before(st.nextDue) {
			stats["skipped"]++
			return false
		}
		// The first tick runs with a nil probe (no way to read notes yet), so
		// an account whose previous round failed must still be parked by its
		// back-off rather than retried just because the shortcut is unavailable.
		if st.failures > 0 && !noteRefreshDue(st, now) {
			stats["skipped"]++
			return false
		}
		// The note is read here, before any upstream call, because that is the
		// only way to tell "balance unchanged since we last wrote it" from "we
		// never looked". A read failure is not a reason to skip: it only means
		// the shortcut is unavailable and the account is read live.
		if noteUnchanged(st, probe, e) {
			stats["skipped"]++
			stats["unchanged"]++
			st.nextDue = now.Add(noteRefreshDelay(window, base))
			return false
		}
		st.lastAttempt = now
		return true
	})

	for _, row := range rows {
		key := firstNonEmpty(row.AuthIndex, row.Name)
		st := s.accounts[key]
		if st == nil {
			st = &noteRefreshAccount{}
			s.accounts[key] = st
		}
		switch row.outcome {
		case creditLive:
			stats["accounts"]++
			st.failures = 0
			st.lastErr = ""
			value := row.Credits
			st.knownCredits = &value
			st.knownNote = creditNoteFor(row.Credits)
			st.nextDue = now.Add(noteRefreshDelay(window, base))
		case creditCached:
			// Read through the TTL cache: retry shortly instead of burning a
			// full window on a value we already have.
			st.nextDue = now.Add(creditCacheTTL)
		default:
			// Read or upstream failure: back off exponentially instead of
			// re-hitting a broken or rate-limited account on the next round.
			stats["failed"]++
			st.failures++
			st.lastErr = row.Err
			st.nextDue = now.Add(noteRefreshBackoff(retryBase, window, st.failures))
		}
	}
	if value, ok := s.observedCredits(); ok {
		v := value
		s.observed = &v
	}
	return stats
}

// observedCredits returns the single balance all credentials currently share,
// or false when they disagree. The Management Center renders one stale-able
// number per account, so the refresher only needs to know whether anything
// changed; comparing against the shared value is what makes an unchanged fleet
// cost zero upstream calls.
func (s *noteRefreshState) observedCredits() (float64, bool) {
	var value float64
	seen := false
	for _, st := range s.accounts {
		if st.knownCredits == nil {
			continue
		}
		if !seen {
			value, seen = *st.knownCredits, true
			continue
		}
		if value != *st.knownCredits {
			return 0, false
		}
	}
	return value, seen
}

// sleepFor returns how long the loop may sleep before the next account is due.
// Bounded below by one minute so an all-back-off fleet does not spin, and above
// by half a window so a cancelled or re-keyed schedule is re-read promptly.
func (s *noteRefreshState) sleepFor(now time.Time, minutes int) time.Duration {
	floor := time.Minute
	ceiling := time.Duration(minutes) * time.Minute / 2
	if ceiling < floor {
		ceiling = floor
	}
	if next, ok := s.nextRunFor(now); ok {
		// Wake no more than a few seconds early: sleeping exactly until the
		// deadline makes the wall clock decide whether the account is due, which
		// is fragile against timer granularity and trivially ties in tests.
		const slack = 5 * time.Second
		if d := next.Sub(now); d > slack {
			return d - slack
		}
		return floor
	}
	return ceiling
}

// nextRunFor returns the earliest instant at which some account becomes due,
// or false when an account has no deadline yet (it must be read immediately).
// It is the single definition of "when does the next round matter" shared by the
// loop and by the tests.
func (s *noteRefreshState) nextRunFor(now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best time.Time
	for _, st := range s.accounts {
		if st.nextDue.IsZero() {
			return now, false
		}
		if best.IsZero() || st.nextDue.Before(best) {
			best = st.nextDue
		}
	}
	if best.IsZero() {
		return now, false
	}
	return best, true
}

// noteRefreshDelay spreads one account's next due time inside the cadence so a
// fleet does not fire in lockstep.
func noteRefreshDelay(window, jitter time.Duration) time.Duration {
	if jitter <= 0 {
		return window
	}
	return window - jitter + time.Duration(rand.Int63n(int64(2*jitter)))
}

// noteUnchanged reports whether the credential's stored note already states the
// balance this refresher last observed. It is the single definition of the
// "no upstream call needed" shortcut, shared by the round itself and by callers
// that only need the count.
//
// A nil probe or an unreadable note is not "unchanged": the shortcut only exists
// when the previous observation and the stored value agree.
func noteUnchanged(st *noteRefreshAccount, probe noteProbe, e pluginapi.HostAuthFileEntry) bool {
	if st == nil || probe == nil || st.knownCredits == nil {
		return false
	}
	_, credits, hasCredits, err := probe(e)
	if err != nil || !hasCredits {
		return false
	}
	return *st.knownCredits == credits
}

// noteRefreshDue reports whether an account may be retried at now, using the
// back-off deadline the previous failure scheduled.
func noteRefreshDue(st *noteRefreshAccount, now time.Time) bool {
	return st.nextDue.IsZero() || !now.Before(st.nextDue)
}

// noteRefreshBackoff doubles the retry step per consecutive failure, capped at
// the regular cadence so a recovered account still gets refreshed on time.
func noteRefreshBackoff(base, ceiling time.Duration, failures int) time.Duration {
	if base <= 0 {
		base = 30 * time.Minute
	}
	step := base
	for i := 1; i < failures && step < ceiling; i++ {
		step *= 2
	}
	if ceiling > 0 && step > ceiling {
		step = ceiling
	}
	return step
}

// startNoteRefresher keeps each credential's note (shown in the Management
// Center credential list) roughly in sync with the live balance, so the UI
// shows the current credit count without opening the credits page.
//
// The refresher is deliberately conservative: it runs on its own cadence
// (note_refresh_minutes, default 180), spreads accounts out (jitter), reads an
// account only when its note no longer matches the last observed balance, and
// backs off per account after a failure. Every request it makes is a
// credentialed GET /api/user/profile-summary, and steady periodic credentialed
// traffic is what upstream abuse controls look for.
func startNoteRefresher() {
	startNoteRefresherWith(func(e pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		raw, err := hostAuthGet(e.AuthIndex)
		if err != nil {
			return "", 0, false, err
		}
		sa, err := parseStored(raw)
		if err != nil {
			return "", 0, false, err
		}
		credits, ok := parseNoteCredits(sa.Note)
		return sa.Note, credits, ok, nil
	}, time.Now)
}

func startNoteRefresherWith(probe noteProbe, clock func() time.Time) {
	noteRefresherOnce.Do(func() {
		go func() {
			// Let the host finish registering credentials before the first pass.
			time.Sleep(20 * time.Second)
			for {
				if retireIfSuperseded("credit-note") {
					return
				}
				cfg := currentConfig()
				if cfg.noteRefreshMinutes() <= 0 {
					time.Sleep(5 * time.Minute)
					continue
				}
				stats := noteRefresher.tick(clock(), probe)
				if stats["accounts"] > 0 || stats["failed"] > 0 {
					logInfo("credit notes refreshed", map[string]any{
						"queried":   stats["accounts"],
						"skipped":   stats["skipped"],
						"failed":    stats["failed"],
						"unchanged": stats["unchanged"],
					})
				}
				// Sleep at the shortest pending deadline rather than the whole
				// window: accounts are jittered, so a fixed sleep would either
				// wake late for early accounts or spin on the late ones.
				time.Sleep(noteRefresher.sleepFor(clock(), cfg.noteRefreshMinutes()))
			}
		}()
	})
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

func servePanel(sub string) []byte {
	if sub != "" && sub != "/" && sub != resourcePath && sub != resourcePath+".html" {
		return []byte("<h1>404</h1>")
	}
	return panelHTML
}

//go:embed panel.html
var panelHTML []byte

func formatCredits(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.2f", v)
}

// parseNoteCredits extracts the last persisted balance from a credential note
// ("龙虾 · 剩余 12.5 积分"). It is a display-only fallback used when the live
// profile-summary call fails.
func parseNoteCredits(note string) (float64, bool) {
	const prefix = "剩余 "
	i := strings.Index(note, prefix)
	if i < 0 {
		return 0, false
	}
	rest := note[i+len(prefix):]
	j := strings.Index(rest, " 积分")
	if j <= 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rest[:j]), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// formatExpiry trims the ISO timestamp down to a readable date.
func formatExpiry(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Local().Format("2006-01-02")
	}
	if idx := strings.IndexAny(raw, "T "); idx > 0 {
		return raw[:idx]
	}
	return raw
}
