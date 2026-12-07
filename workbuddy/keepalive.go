// keepalive.go implements proactive daily token refresh for workbuddy auths.
//
// Motivation: upstream (codebuddy.cn / workbuddy.ai) periodically kills
// Keycloak offline sessions; once that happens the stored refresh token is
// rejected with 12153 "Offline user session not found" and every billing /
// chat call for the account returns a 401 HTML page (surfacing in the panel
// as "parse failed: invalid character '<'"). Refreshing the access token
// daily keeps the offline session alive, the same way a real client would.
//
// Design:
//   - Runs on the existing schedulerLoop every 4 hours (keepaliveHours is
//     separate from checkinHours so the two cadences can evolve independently).
//   - Iterates all workbuddy auths via host.auth.list/get, calls
//     {realm-base}/v2/plugin/auth/token/refresh with X-Refresh-Token via
//     the host HTTP bridge (host.http.do).
//   - On success the auth file is persisted via host.auth.save (host watcher
//     reloads it; in-memory host token stays stale until then, which is fine
//     since the old access token typically remains valid for a long time).
//   - On 12153 (session dead) the auth is flagged disabled + note prefixed
//     "[SESSION-DEAD]" so it stops receiving traffic until manual re-login.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// keepaliveHours is the token refresh schedule (local time). Runs every 4 hours
// alongside the checkin schedule so the two cadences stay aligned.
var keepaliveHours = []int{0, 4, 8, 12, 16, 20}

// keepaliveAuto gates the daily refresh. Default true; configurable via
// plugin config key "token_keepalive" (config_yaml line "token_keepalive: false").
var (
	keepaliveAuto   = true
	keepaliveAutoMu sync.RWMutex
)

func keepaliveEnabled() bool {
	keepaliveAutoMu.RLock()
	defer keepaliveAutoMu.RUnlock()
	return keepaliveAuto
}

// sessionDeadMarkers identify a server-side revoked offline session.
var sessionDeadMarkers = []string{
	"Offline user session not found",
	"12153",
}

func isSessionDeadError(msg string) bool {
	for _, m := range sessionDeadMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// refreshHeaders populates the upstream token/refresh request headers so they
// match the real WorkBuddy client (including per-account stable device headers
// and realm-appropriate Origin/Referer) without leaking third-party plugin IDs.
func refreshHeaders(req *http.Request, sa *storedAuth) {
	commonHeaders(req)
	origin := originRefererFor(sa)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("X-Refresh-Token", sa.Auth.RefreshToken)
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("X-IDE-Type", ideNameHeaderValue)
	req.Header.Set("X-IDE-Name", ideNameHeaderValue)
	req.Header.Set("X-Auth-Refresh-Source", strings.ToLower(ideNameHeaderValue))
	injectAccountDeviceHeaders(req, sa)
	if sa.Account.UID != "" {
		req.Header.Set("X-User-Id", sa.Account.UID)
	}
	if sa.Account.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", sa.Account.EnterpriseID)
	}
	if sa.Auth.Domain != "" {
		req.Header.Set("X-Domain", sa.Auth.Domain)
	}
}

// refreshCall posts to the upstream token/refresh endpoint and returns the
// decoded envelope data plus the raw body (raw needed for error classification
// — doJSON collapses 4xx bodies into "http_error: upstream NNN" and drops the
// business code, e.g. 12153 "Offline user session not found").
//
// v0.8.0: routed via host.http.do so request-log captures the call.
func refreshCall(sa *storedAuth) (json.RawMessage, []byte, int, error) {
	url := endpointTokenRefreshFor(sa)
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	refreshHeaders(req, sa)
	resp, err := hostHTTPDo(req)
	if err != nil {
		return nil, nil, 0, err
	}
	raw := resp.Body
	if resp.StatusCode >= 400 {
		return nil, raw, resp.StatusCode, fmt.Errorf("upstream %d", resp.StatusCode)
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, raw, resp.StatusCode, fmt.Errorf("parse failed: %w", err)
	}
	if env.Code != 0 {
		return nil, raw, resp.StatusCode, fmt.Errorf("code=%d msg=%s", env.Code, truncateRedacted(env.Msg, 120))
	}
	return env.Data, raw, resp.StatusCode, nil
}

// refreshCallFn is a test seam for refreshCall.
var refreshCallFn = refreshCall

type refreshFlight struct {
	done   chan struct{}
	tokens storedTokens
	status int
	raw    []byte
	err    error
}

type refreshedRecord struct {
	prevRefreshToken string
	tokens           storedTokens
	at               time.Time
}

var (
	refreshFlightMu      sync.Mutex
	refreshFlights       = make(map[string]*refreshFlight)
	latestRefreshedByKey = make(map[string]refreshedRecord)
)

func resetRefreshSingleFlightForTest() {
	refreshFlightMu.Lock()
	refreshFlights = make(map[string]*refreshFlight)
	latestRefreshedByKey = make(map[string]refreshedRecord)
	refreshFlightMu.Unlock()
}

func refreshAccountKey(sa *storedAuth, authIndex, authID string) string {
	if sa != nil {
		if uid := strings.TrimSpace(sa.Account.UID); uid != "" {
			return "uid:" + uid
		}
	}
	if idx := strings.TrimSpace(authIndex); idx != "" {
		return "idx:" + idx
	}
	if id := strings.TrimSpace(authID); id != "" {
		return "id:" + id
	}
	if sa != nil && strings.TrimSpace(sa.Auth.RefreshToken) != "" {
		return "rt:" + strings.TrimSpace(sa.Auth.RefreshToken)
	}
	return "unknown"
}

func cloneStoredAuth(sa *storedAuth) *storedAuth {
	if sa == nil {
		return &storedAuth{}
	}
	cp := *sa
	return &cp
}

func applyRefreshedTokens(old storedTokens, tok tokenData) storedTokens {
	updated := old
	updated.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		updated.RefreshToken = tok.RefreshToken
	}
	if tok.Domain != "" {
		updated.Domain = tok.Domain
	}
	var newExp int64
	if tok.ExpiresIn > 0 {
		newExp = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix()
	}
	updated.ExpiresAt = preserveExpiry(newExp, old.ExpiresAt)
	return updated
}

func readStoredAuthFromPath(path string) (*storedAuth, error) {
	path = strings.TrimSpace(path)
	if !isSafeWorkbuddyAuthPath(path) {
		return nil, fmt.Errorf("unsafe auth path")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseStored(raw)
}

// refreshTokensSingleFlight deduplicates concurrent token refresh attempts for
// the same account across both keepalive (POST /keepalive) and host-triggered
// MethodAuthRefresh (handleRefreshAuth). Because WorkBuddy/Keycloak rotates
// refresh tokens on single use and revokes the entire offline session (12153)
// if a spent refresh token is replayed, this guard:
//  1. Returns cached rotated tokens immediately if the caller presents an older
//     refreshToken that this process already rotated (covering the async
//     file-watcher reload window after persistAuthDirect).
//  2. Serializes concurrent callers on one in-flight upstream call per account.
//  3. Checks disk via readDiskFn before calling upstream and again on 12153,
//     adopting newer tokens rotated by another process/writer instead of
//     replaying a spent refresh token.
func refreshTokensSingleFlight(
	key string,
	sa *storedAuth,
	readDiskFn func() (*storedAuth, error),
	adoptOnDiskPreChange bool,
) (storedTokens, int, []byte, error) {
	if sa == nil || strings.TrimSpace(sa.Auth.RefreshToken) == "" {
		return storedTokens{}, 0, nil, fmt.Errorf("no refreshToken")
	}
	callerRT := sa.Auth.RefreshToken

	refreshFlightMu.Lock()
	if rec, ok := latestRefreshedByKey[key]; ok {
		if rec.prevRefreshToken != "" &&
			rec.prevRefreshToken == callerRT &&
			rec.tokens.AccessToken != "" &&
			rec.tokens.RefreshToken != callerRT {
			refreshFlightMu.Unlock()
			return rec.tokens, http.StatusOK, nil, nil
		}
	}
	if existing, ok := refreshFlights[key]; ok {
		refreshFlightMu.Unlock()
		<-existing.done
		return existing.tokens, existing.status, existing.raw, existing.err
	}
	flight := &refreshFlight{done: make(chan struct{})}
	refreshFlights[key] = flight
	refreshFlightMu.Unlock()

	defer func() {
		refreshFlightMu.Lock()
		delete(refreshFlights, key)
		refreshFlightMu.Unlock()
		close(flight.done)
	}()

	reqSA := cloneStoredAuth(sa)
	if readDiskFn != nil {
		if diskSA, derr := readDiskFn(); derr == nil && diskSA != nil {
			diskRT := strings.TrimSpace(diskSA.Auth.RefreshToken)
			if diskRT != "" && diskRT != reqSA.Auth.RefreshToken {
				if adoptOnDiskPreChange && strings.TrimSpace(diskSA.Auth.AccessToken) != "" {
					flight.tokens = diskSA.Auth
					flight.status = http.StatusOK
					refreshFlightMu.Lock()
					latestRefreshedByKey[key] = refreshedRecord{
						prevRefreshToken: callerRT,
						tokens:           diskSA.Auth,
						at:               time.Now(),
					}
					refreshFlightMu.Unlock()
					return flight.tokens, flight.status, nil, nil
				}
				reqSA.Auth = diskSA.Auth
			}
		}
	}

	sentRT := reqSA.Auth.RefreshToken
	data, raw, status, err := refreshCallFn(reqSA)
	if err != nil {
		if status != http.StatusTooManyRequests &&
			status < 500 &&
			(isSessionDeadError(string(raw)) || isSessionDeadError(err.Error())) &&
			readDiskFn != nil {
			if diskSA, derr := readDiskFn(); derr == nil && diskSA != nil {
				diskRT := strings.TrimSpace(diskSA.Auth.RefreshToken)
				if diskRT != "" && diskRT != sentRT && strings.TrimSpace(diskSA.Auth.AccessToken) != "" {
					flight.tokens = diskSA.Auth
					flight.status = http.StatusOK
					refreshFlightMu.Lock()
					latestRefreshedByKey[key] = refreshedRecord{
						prevRefreshToken: sentRT,
						tokens:           diskSA.Auth,
						at:               time.Now(),
					}
					refreshFlightMu.Unlock()
					return flight.tokens, flight.status, nil, nil
				}
			}
		}
		flight.status = status
		flight.raw = raw
		flight.err = err
		return storedTokens{}, status, raw, err
	}

	var tok tokenData
	if err := json.Unmarshal(data, &tok); err != nil || tok.AccessToken == "" {
		flight.status = status
		flight.raw = raw
		flight.err = fmt.Errorf("refresh_failed: no accessToken in response")
		return storedTokens{}, status, raw, flight.err
	}
	updated := applyRefreshedTokens(reqSA.Auth, tok)
	flight.tokens = updated
	flight.status = status
	flight.raw = raw

	refreshFlightMu.Lock()
	latestRefreshedByKey[key] = refreshedRecord{
		prevRefreshToken: sentRT,
		tokens:           updated,
		at:               time.Now(),
	}
	refreshFlightMu.Unlock()

	return updated, status, raw, nil
}

// refreshOneAuth refreshes the access token for a single workbuddy auth and
// persists the result. Returns a short status string for logging/tests.
func refreshOneAuth(authIndex, authID string) (string, error) {
	sa, err := hostAuthGet(authIndex)
	if err != nil {
		return "error", fmt.Errorf("get auth: %w", err)
	}
	if strings.TrimSpace(sa.Auth.RefreshToken) == "" {
		return "skipped", fmt.Errorf("no refreshToken")
	}

	key := refreshAccountKey(sa, authIndex, authID)
	readDisk := func() (*storedAuth, error) {
		return hostAuthGet(authIndex)
	}
	updated, status, raw, err := refreshTokensSingleFlight(key, sa, readDisk, false)
	if err != nil {
		if status == http.StatusTooManyRequests {
			return "rate-limited", fmt.Errorf("refresh rate-limited (HTTP 429): %s", truncateRedacted(err.Error(), 120))
		}
		msg := string(raw)
		if status < 500 && (isSessionDeadError(msg) || isSessionDeadError(err.Error())) {
			// Upstream killed the offline session: refresh token is dead and
			// every API call for this account will 401. Flag note so the
			// keepalive helper and operator see re-login is required.
			if derr := markSessionDead(authIndex, authID, sa); derr != nil {
				return "session-dead", fmt.Errorf("session dead; flag failed: %v", derr)
			}
			return "session-dead", fmt.Errorf("session dead (12153): flagged disabled")
		}
		return "failed", fmt.Errorf("refresh rejected (HTTP %d): %s", status, truncateRedacted(err.Error(), 120))
	}

	sa.Auth = updated
	if err := persistAuthTokens(authIndex, sa); err != nil {
		return "error", fmt.Errorf("persist: %w", err)
	}
	return "refreshed", nil
}

// persistAuthTokens writes the updated credential back to the physical auth
// file. The host's file watcher reloads it into the scheduler.
//
// Bug A fix (both layers): the original json.Marshal(sa) OVERWROTE the whole
// file and dropped every top-level key (disabled/note/type/provider/logo/
// manual_disable) — each keepalive refresh re-enabled accounts disabled
// via the panel. v0.9.2 fixed the doc merge; this fix replaces the final
// host.auth.save hop, because that RPC rebuilds the auth record with
// StatusActive hardcoded and resets the in-memory scheduler state to enabled
// on every write, undoing the merge we just preserved. A direct physical
// write is the only channel where the watcher applies top-level disabled to
// the scheduler.
func persistAuthTokens(authIndex string, sa *storedAuth) error {
	phys, err := hostAuthGetPhysical(authIndex)
	if err != nil {
		return err
	}
	name := phys.Name
	if name == "" {
		name = authFileNameFor(sa)
	}
	// Keep the existing top-level doc as-is; replace only auth/account.
	raw, err := mergeAuthDoc(phys.JSON, sa)
	if err != nil {
		return err
	}
	return persistAuthDirect(name, phys.Path, "", raw)
}

// markSessionDead logs the session-dead condition but does NOT write
// disabled:true — the user explicitly requested that only manual panel
// toggle controls the disabled flag. Auto-failover routing handles dead
// accounts via the failure cooldown (laddered 60s..10min) without needing
// disabled:true.
func markSessionDead(authIndex, authID string, sa *storedAuth) error {
	phys, err := hostAuthGetPhysical(authIndex)
	if err != nil {
		return err
	}
	if phys.Disabled {
		// Already manually disabled — nothing to do.
		return nil
	}
	log.Printf("[keepalive] session dead for %s (auth_index=%s): refresh token expired, not auto-disabling (manual-toggle-only policy)", authID, authIndex)
	var doc map[string]any
	if err := json.Unmarshal(phys.JSON, &doc); err != nil {
		return err
	}
	doc["note"] = "Session dead (12153): re-login required"
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	name := phys.Name
	if name == "" {
		name = authFileNameFor(sa)
	}
	return persistAuthDirect(name, phys.Path, "", raw)
}

// keepaliveSummary is one row of the daily run, surfaced via the
// management route for observability.
type keepaliveSummary struct {
	When    time.Time      `json:"when"`
	Results []keepaliveRow `json:"results"`
}

type keepaliveRow struct {
	AuthIndex string `json:"auth_index"`
	Nickname  string `json:"nickname,omitempty"`
	Region    string `json:"region"`
	Status    string `json:"status"` // refreshed | skipped | failed | session-dead | error
	Detail    string `json:"detail,omitempty"`
}

var (
	lastKeepaliveMu sync.RWMutex
	lastKeepalive   *keepaliveSummary
)

func recordKeepalive(s *keepaliveSummary) {
	lastKeepaliveMu.Lock()
	lastKeepalive = s
	lastKeepaliveMu.Unlock()
}

func getLastKeepalive() *keepaliveSummary {
	lastKeepaliveMu.RLock()
	defer lastKeepaliveMu.RUnlock()
	return lastKeepalive
}

// runTokenKeepalive refreshes every workbuddy auth once. Returns the summary.
func runTokenKeepalive() *keepaliveSummary {
	sum := &keepaliveSummary{When: time.Now()}
	if !keepaliveEnabled() {
		return sum
	}
	files, err := hostAuthList()
	if err != nil {
		sum.Results = append(sum.Results, keepaliveRow{Status: "error", Detail: err.Error()})
		recordKeepalive(sum)
		return sum
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2)
	var mu sync.Mutex
	for _, f := range files {
		f := f
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			row := keepaliveRow{AuthIndex: f.AuthIndex}
			// Cheap pre-read for nickname/region; refreshOneAuth re-reads anyway
			// but the row should be populated even when refresh errors early.
			if sa, err := hostAuthGet(f.AuthIndex); err == nil {
				row.Nickname = sa.Account.Nickname
				row.Region = accountRegion(sa)
			}
			status, err := refreshOneAuth(f.AuthIndex, f.ID)
			row.Status = status
			if err != nil {
				row.Detail = truncateRedacted(err.Error(), 200)
			}
			mu.Lock()
			sum.Results = append(sum.Results, row)
			mu.Unlock()
		}()
	}
	wg.Wait()
	recordKeepalive(sum)
	return sum
}

// nextKeepaliveTime mirrors nextCheckinTime but for keepaliveHours.
func nextKeepaliveTime(now time.Time) time.Time {
	var earliest time.Time
	for _, h := range keepaliveHours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		if !t.After(now) {
			t = t.Add(24 * time.Hour)
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// shouldRunKeepaliveNow reports whether the current local time is within
// one hour after any scheduled keepalive hour today. Used by schedulerLoop
// to fire keepalive on the same tick as checkin when the schedules coincide.
func shouldRunKeepaliveNow(now time.Time) bool {
	for _, h := range keepaliveHours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		// Within [t, t+1h) window.
		if !now.Before(t) && now.Before(t.Add(time.Hour)) {
			return true
		}
	}
	return false
}

// handleKeepaliveNow triggers a manual refresh (all accounts, or one when the
// body carries auth_index). Manual runs ignore the token_keepalive toggle —
// the toggle gates only the scheduled auto-run.
func handleKeepaliveNow(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		sum := runTokenKeepalive()
		return map[string]any{"when": sum.When, "results": sum.Results}
	}
	sa, err := hostAuthGet(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	row := keepaliveRow{AuthIndex: authIndex, Nickname: sa.Account.Nickname, Region: accountRegion(sa)}
	row.Status, err = refreshOneAuth(authIndex, "")
	if err != nil {
		row.Detail = truncateRedacted(err.Error(), 200)
	}
	return map[string]any{"when": time.Now(), "results": []keepaliveRow{row}}
}

// handleKeepaliveStatus returns the last scheduled-run summary plus config.
func handleKeepaliveStatus() map[string]any {
	return map[string]any{
		"enabled":  keepaliveEnabled(),
		"schedule": keepaliveHours,
		"last_run": getLastKeepalive(),
	}
}
