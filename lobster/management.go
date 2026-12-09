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
	CreatedAt      string `json:"created_at,omitempty"`
	Success        int64  `json:"success,omitempty"`
	Failed         int64  `json:"failed,omitempty"`
	Err            string `json:"error,omitempty"`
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

// collectCredits walks every LobsterAI credential the host knows about and
// resolves its live balance, writing the value back into the credential note so
// the Management Center's credential list shows it inline.
func collectCredits(force bool) []accountCredits {
	entries, err := hostAuthList()
	if err != nil {
		return []accountCredits{{Name: "-", Status: "读取凭据失败", Err: err.Error()}}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	out := make([]accountCredits, 0, len(entries))
	for _, e := range entries {
		out = append(out, creditsForEntry(e, force))
	}
	return out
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
		return row
	}
	sa, err := parseStored(raw)
	if err != nil {
		row.Status = "凭据解析失败"
		row.Err = truncate(err.Error(), 160)
		return row
	}
	row.UID = sa.Account.UID
	row.Nickname = sa.Account.Nickname
	row.Note = sa.Note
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
		// An expired login must not display a stale balance as if it were live;
		// a transient query failure may fall back to the last persisted note.
		if !authErr {
			if stale, ok := parseNoteCredits(sa.Note); ok {
				row.Credits = stale
				row.Stale = true
			}
		}
		return row
	}
	row.Credits = quota.TotalCreditsRemaining
	row.Items = quota.CreditItems

	creditCacheMu.Lock()
	creditCache[cacheKey] = cachedCredits{credits: row.Credits, items: row.Items, at: time.Now()}
	creditCacheMu.Unlock()

	note := fmt.Sprintf("龙虾 · 剩余 %s 积分", formatCredits(row.Credits))
	if err := persistNote(firstNonEmpty(e.Path, e.Name), raw, note); err != nil {
		logWarn("persist credit note failed", map[string]any{"name": e.Name, "error": truncate(err.Error(), 160)})
	} else {
		row.Status = "ok（已同步到凭据备注）"
	}
	return row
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

// startNoteRefresher keeps each credential's note (shown in the Management
// Center credential list) roughly in sync with the live balance, so the UI
// shows the current credit count without opening the credits page.
func startNoteRefresher() {
	noteRefresherOnce.Do(func() {
		go func() {
			// Let the host finish registering credentials before the first pass.
			time.Sleep(20 * time.Second)
			for {
				if retireIfSuperseded("credit-note") {
					return
				}
				minutes := currentConfig().quotaRefreshMinutes()
				if minutes <= 0 {
					time.Sleep(5 * time.Minute)
					continue
				}
				if rows := collectCredits(true); len(rows) > 0 {
					logInfo("credit notes refreshed", map[string]any{"accounts": len(rows)})
				}
				time.Sleep(time.Duration(minutes) * time.Minute)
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
