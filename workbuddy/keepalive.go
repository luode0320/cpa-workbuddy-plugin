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
//   - Runs on its own hourly check point loop (keepaliveCheckInterval = 1h,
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
	// keepaliveIntervalHours 是主动续期的最长间隔（小时），由插件配置
	// keepalive_interval_hours 覆盖；0 表示使用 defaultKeepaliveActiveInterval。
	keepaliveIntervalHours = 0
	keepaliveIntervalMu    sync.RWMutex
)

// defaultKeepaliveActiveInterval 是「主动续期」的最长间隔：距上次成功续期满
// 这个时长就触发一次续期，不等 access token 临期。
//
// 为什么不能只看「到期前才刷」：那种口径下账号在两次到期之间可能几十天都不
// 产生任何续期动作，临期那一轮若没跑成或续期失败，凭据就会带着过期状态继续
// 被路由。改成「至少每 8 小时主动续一次 + 到期前 24h 临期兜底」后，窗口内
// 恒有 2~3 次机会。
const defaultKeepaliveActiveInterval = 8 * time.Hour

// maxKeepaliveActiveInterval 是主动续期间隔的硬上限。
//
// 用户口径是「每 8 小时至少主动续一次」，这是上限而不是目标值：配置调大只能
// 让续期更稀疏，不能突破 8 小时这条红线。超过上限的取值一律夹到 8 小时，
// 并由 /keepalive/status 暴露 requested 与 effective 两个值以便运维核对。
// 最近修改时间：2026-12-14 02:50:00；改动原因：新增，防止配置把间隔调出 8h 红线。
const maxKeepaliveActiveInterval = 8 * time.Hour

// keepaliveCheckInterval 是续期判定的检查粒度（判定点之间的最大间隔）。
//
// 为什么判定粒度必须比承诺间隔细：判定是离散采样，只有当「阈值 + 采样间隔」
// 不超过承诺间隔时，实际刷新间隔才真的落在承诺范围内。上一版把阈值设成 8h、
// 判定点设成 4h 一档，实际间隔因此落在 (8h, 12h]，生产实测 11.1h，直接违反
// 「每 8 小时至少主动续一次」。改成「每小时判定一次 + 阈值 = 承诺间隔 − 1h」后，
// 实际间隔稳定落在 [7h, 8h]。
// 最近修改时间：2026-12-14 02:50:00；改动原因：新增，消除实际间隔超标的根因。
const keepaliveCheckInterval = 1 * time.Hour

// keepaliveLeadWindow 是到期前的临期兜底窗口：access token 在这个窗口内过期
// 时，无论距上次续期多久都要刷一次。
const keepaliveLeadWindow = 24 * time.Hour

// keepaliveActiveInterval 返回当前生效的主动续期「承诺间隔」。
//
// 这是用户口径「每 N 小时至少主动续一次」里的 N，返回值恒不超过
// maxKeepaliveActiveInterval（8h）：配置调大只会被夹到 8h，不会突破红线。
// [返回] 承诺的主动续期间隔。
// 最近修改时间：2026-12-14 02:55:00；改动原因：新增，把配置夹到 8h 红线内。
func keepaliveActiveInterval() time.Duration {
	keepaliveIntervalMu.RLock()
	hours := keepaliveIntervalHours
	keepaliveIntervalMu.RUnlock()
	if hours <= 0 {
		return defaultKeepaliveActiveInterval
	}
	d := time.Duration(hours) * time.Hour
	if d > maxKeepaliveActiveInterval {
		return maxKeepaliveActiveInterval
	}
	return d
}

// keepaliveRequestedInterval 返回配置里请求的间隔（未夹取），供
// /keepalive/status 暴露 requested 值：运维要能看到「我填了 24，实际生效 8」。
// [返回] 请求的间隔；未配置时返回缺省值。
// 最近修改时间：2026-12-14 02:55:00；改动原因：新增，供状态接口暴露配置原值。
func keepaliveRequestedInterval() time.Duration {
	keepaliveIntervalMu.RLock()
	hours := keepaliveIntervalHours
	keepaliveIntervalMu.RUnlock()
	if hours <= 0 {
		return defaultKeepaliveActiveInterval
	}
	return time.Duration(hours) * time.Hour
}

// keepaliveRefreshThreshold 返回主动续期的触发阈值。
//
// 阈值 = 承诺间隔 − 判定粒度：判定点每 keepaliveCheckInterval 一次，所以从
// 「满阈值」到「下一次判定点」最多再等一个判定粒度，实际刷新间隔因此落在
// [承诺间隔 − 判定粒度, 承诺间隔] 区间内。承诺 8h ⇒ 实际间隔 [7h, 8h]。
// 阈值不会低于 1 分钟，避免极端配置下退化成每分钟刷一次。
// [返回] 主动续期触发阈值。
// 最近修改时间：2026-12-14 02:55:00；改动原因：新增，消除「阈值+采样间隔」超标的根因。
func keepaliveRefreshThreshold() time.Duration {
	d := keepaliveActiveInterval() - keepaliveCheckInterval
	if d < time.Minute {
		return time.Minute
	}
	return d
}

// setKeepaliveIntervalHours 设置主动续期间隔（小时）。非正数表示回落缺省值。
// [参数] hours：配置值，单位小时。
// [返回] 无。
// 最近修改时间：2026-12-14 00:45:00；改动原因：新增，配置项写入入口。
func setKeepaliveIntervalHours(hours int) {
	keepaliveIntervalMu.Lock()
	keepaliveIntervalHours = hours
	keepaliveIntervalMu.Unlock()
}

// setKeepaliveEnabled 设置定时续期开关。
//
// 开关只管定时轮；手动「保号刷新」走 force 路径，不受它影响。
// [参数] on：true 开启定时续期。
// [返回] 无。
// 最近修改时间：2026-12-14 03:50:00；改动原因：新增，抽出开关 setter 便于测试与配置写入。
func setKeepaliveEnabled(on bool) {
	keepaliveAutoMu.Lock()
	keepaliveAuto = on
	keepaliveAutoMu.Unlock()
}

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
// keepaliveDue 判断账号本轮是否需要续期。三条命中任一即续期：
//  1. access token 已过期，或将在 keepaliveLeadWindow（24h）内过期 —— 临期兜底；
//  2. 距上次成功续期满 keepaliveRefreshThreshold()（默认 7h）—— 主动续期；
//  3. 从未续期过（refreshedAt 缺失）—— 先刷一次建立基准。
//
// 到期时间未知时按需要续期处理（保守），与旧的无条件刷新行为一致。
// [参数] sa：账号凭据；now：当前时间。
// [返回] true 表示本轮需要续期。
// 最近修改时间：2026-12-14 03:00:00；改动原因：改用「承诺间隔−判定粒度」的阈值，
// 使实际刷新间隔稳定落在 [7h, 8h]，修掉上一版实际间隔可达 12h 的缺陷。
func keepaliveDue(sa *storedAuth, now time.Time) bool {
	if sa == nil {
		return false
	}
	if sa.Auth.ExpiresAt <= 0 {
		return true // expiry unknown: refresh to stay safe
	}
	if now.Add(keepaliveLeadWindow).After(time.Unix(sa.Auth.ExpiresAt, 0)) {
		return true // already expired or expiring within the lead window
	}
	if sa.RefreshedAt <= 0 {
		return true // never refreshed: refresh once to establish the baseline
	}
	return now.Sub(time.Unix(sa.RefreshedAt, 0)) >= keepaliveRefreshThreshold()
}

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
	// 记录本次成功续期时间：主动续期判定依赖它，写盘后下一轮才能算间隔。
	sa.RefreshedAt = time.Now().Unix()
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
//
// force=true 时忽略「是否到期」判定，强制刷新全部账号：手动「保号刷新」就是
// 这个语义。上一版手动路径复用了同一条判定链路，手动点下去会被
// 「not due for refresh yet」全部跳过，等于按钮无效。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增，区分定时轮与手动全量刷新。
func runTokenKeepalive(force bool) *keepaliveSummary {
	sum := &keepaliveSummary{When: time.Now()}
	// 手动全量刷新不受 token_keepalive 开关限制：开关只管定时轮。
	if !force && !keepaliveEnabled() {
		return sum
	}
	files, err := hostAuthListFn()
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
			if sa, err := hostAuthGetFn(f.AuthIndex); err == nil {
				row.Nickname = sa.Account.Nickname
				row.Region = accountRegion(sa)
				if !force && !keepaliveDue(sa, time.Now()) {
					// 未到续期时间：定时轮不刷。手动「保号刷新」走 force 路径，强制刷新。
					row.Status = "skipped"
					row.Detail = "not due for refresh yet"
					mu.Lock()
					sum.Results = append(sum.Results, row)
					mu.Unlock()
					return
				}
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

// keepaliveCheckHours 是续期判定的检查点小时（本地整点，每小时一个）。
//
// 为什么从 4 小时节拍改成每小时判定：判定是离散采样，实际刷新间隔 = 阈值 +
// 采样间隔。上一版「阈值 8h + 采样 4h」让实际间隔落在 (8h, 12h]（生产实测
// 11.1h），违反「每 8 小时至少主动续一次」。改成每小时判定后，阈值取
// 「承诺间隔 − 1h」，实际间隔稳定落在 [7h, 8h]，且续期次数从 6 次/天降到
// 约 3 次/天，对上游更友好。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，判定粒度改为每小时。
func keepaliveCheckHours() []int {
	hours := make([]int, 24)
	for i := range hours {
		hours[i] = i
	}
	return hours
}

// keepaliveCheckDue 判断当前时刻是否落在一个续期检查点内。
//
// 检查点 = 每小时整点后的那一小时窗口（与 4 小时签到节拍解耦）。
// [参数] now：当前时间。
// [返回] true 表示命中检查点。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，检查点判定抽成可测函数。
func keepaliveCheckDue(now time.Time) bool {
	h := now.Hour()
	for _, c := range keepaliveCheckHours() {
		if h == c {
			return true
		}
	}
	return false
}

// keepaliveLoop 是独立的每小时续期检查点循环。
//
// 为什么要有独立循环：workbuddy 原先的续期挂在 4 小时签到 tick 上（只有
// 00/04/08/12/16/20 六个唤醒点），判定粒度 4h 无法把实际刷新间隔压进 8h。
// 独立循环每分钟 tick、每小时命中一个检查点，判定粒度降到 1h。
// [返回] 无。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，独立的小时级检查点循环。
func keepaliveLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	lastSlot := keepaliveSlot{}
	for range ticker.C {
		// 实例守卫：旧实例继续跑等于同一批账号被重复刷新。
		if retireIfSuperseded("keepalive loop") {
			return
		}
		if !keepaliveEnabled() {
			continue
		}
		now := time.Now().Local()
		if !keepaliveCheckDue(now) {
			continue
		}
		slot := keepaliveSlot{day: now.Day(), hour: now.Hour()}
		if slot == lastSlot {
			continue
		}
		lastSlot = slot
		sum := runTokenKeepalive(false)
		refreshed, failed, dead := 0, 0, 0
		for _, r := range sum.Results {
			switch r.Status {
			case "refreshed":
				refreshed++
			case "failed":
				failed++
			case "session-dead":
				dead++
			}
		}
		log.Printf("[keepalive] hourly run: refreshed=%d failed=%d session_dead=%d total=%d",
			refreshed, failed, dead, len(sum.Results))
	}
}

// keepaliveSlot 标识一次检查点槽位（本地日期 + 小时）。
type keepaliveSlot struct {
	day  int
	hour int
}

// init 启动独立的每小时续期检查点循环。
//
// 启动走 jitter：与其它后台循环错开，避免整点唤醒撞车。
// 最近修改时间：2026-12-14 03:20:00；改动原因：新增，启动小时级续期循环。
func init() {
	goAfterStartupJitter(keepaliveLoop)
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
		// 手动全量刷新：force=true，忽略到期判定与 token_keepalive 开关。
		sum := runTokenKeepalive(true)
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
//
// 间隔字段的语义：active_interval_hours 是「实际生效的承诺间隔」（恒 ≤ 8），
// requested_interval_hours 是配置里请求的原值，refresh_threshold_hours 是
// 内部判定阈值（= 承诺间隔 − 判定粒度）。三者分开暴露，生产才能直接看出
// 「我填的间隔」是否被夹取、「实际刷新节奏」由哪个阈值驱动。
// 最近修改时间：2026-12-14 03:15:00；改动原因：新增，暴露可核对的有效间隔。
func handleKeepaliveStatus() map[string]any {
	return map[string]any{
		"enabled": keepaliveEnabled(),
		// schedule 是**签到节拍**（历史字段，保留兼容），不是续期判定网格。
		// 续期判定网格见 check_interval_hours（每小时一个检查点）。
		"schedule":                 keepaliveHours,
		"check_interval_hours":     int(keepaliveCheckInterval.Hours()),
		"active_interval_hours":    int(keepaliveActiveInterval().Hours()),
		"requested_interval_hours": int(keepaliveRequestedInterval().Hours()),
		"refresh_threshold_hours":  int(keepaliveRefreshThreshold().Hours()),
		"last_run":                 getLastKeepalive(),
	}
}
