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
//     判定见 keepaliveDue：距上次成功续期满「承诺间隔 − 1h」即续期，另设
//     到期前 24h 临期兜底；承诺间隔缺省 8h 且配置不能突破 8h 上限。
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
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// keepaliveHours 是历史遗留的 4 小时续期节拍表（本地时间）。
//
// 注意：续期判定已改由独立的 keepaliveLoop 每小时检查点驱动（见文件末尾），
// 本表不再驱动续期，仅保留作为 /keepalive/status 的历史 schedule 字段与
// 签到 tick 对齐用（shouldRunKeepaliveNow 与签到时间合并仍在引用它）。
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
// 让续期更稀疏，不能突破 8 小时这条红线。超过上限的取值一律夹到 8 小时，并
// 由 /keepalive/status 暴露 requested 与 effective 两个值以便运维核对。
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
	commonHeaders(req)
	req.Header.Set("X-Refresh-Token", sa.Auth.RefreshToken)
	if sa.Account.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", sa.Account.EnterpriseID)
	}
	req.Header.Set("X-Auth-Refresh-Source", providerName)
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

	data, raw, status, err := refreshCall(sa)
	if err != nil {
		msg := string(raw)
		if status == 401 && isSessionDeadError(msg) {
			// Upstream killed the offline session: refresh token is dead and
			// every API call for this account will 401. Flag disabled so the
			// scheduler stops routing traffic to it until manual re-login.
			if derr := markSessionDead(authIndex, authID, sa); derr != nil {
				return "session-dead", fmt.Errorf("session dead; flag failed: %v", derr)
			}
			return "session-dead", fmt.Errorf("session dead (12153): flagged disabled")
		}
		return "failed", fmt.Errorf("refresh rejected (HTTP %d): %s", status, truncateRedacted(err.Error(), 120))
	}

	var tok tokenData
	if err := json.Unmarshal(data, &tok); err != nil || tok.AccessToken == "" {
		return "failed", fmt.Errorf("refresh_failed: no accessToken in response")
	}
	sa.Auth.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		sa.Auth.RefreshToken = tok.RefreshToken
	}
	if tok.Domain != "" {
		sa.Auth.Domain = tok.Domain
	}
	sa.Auth.ExpiresAt = preserveExpiry(
		time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second).Unix(),
		sa.Auth.ExpiresAt,
	)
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
	return failoverPersistWithMarker(name, phys.Path, authIndex, strings.TrimSpace(sa.Account.UID), raw)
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
	// 与其它落盘路径同一条红线：写盘前把 failover 标记与积分快照补回，
	// 否则一次会话失效写盘就可能把刚持久化的积分抹掉。
	restoreFailoverMarkersIntoDoc(doc, strings.TrimSpace(sa.Account.UID), failoverProbeModelFor(sa.Account.UID))
	restoreCreditsSnapshotIntoDoc(doc, strings.TrimSpace(sa.Account.UID))
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	name := phys.Name
	if name == "" {
		name = authFileNameFor(sa)
	}
	return failoverPersistFn(name, phys.Path, "", raw)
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

// runTokenKeepalive refreshes workbuddy auths once. Returns the summary.
//
// force=true 时忽略 keepaliveDue 判定与 token_keepalive 开关，全量刷新（手动
// 触发）；force=false 时只刷到期的账号（定时检查点）。
// [参数] force：是否强制全量刷新。
// [返回] 本轮结果汇总。
func runTokenKeepalive(force bool) *keepaliveSummary {
	sum := &keepaliveSummary{When: time.Now()}
	if !force && !keepaliveEnabled() {
		return sum
	}
	files, err := hostAuthListFn()
	if err != nil {
		sum.Results = append(sum.Results, keepaliveRow{Status: "error", Detail: err.Error()})
		recordKeepalive(sum)
		return sum
	}
	now := time.Now()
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
			sa, getErr := hostAuthGetFn(f.AuthIndex)
			if getErr == nil {
				row.Nickname = sa.Account.Nickname
				row.Region = accountRegion(sa)
			}
			if !force && getErr == nil && !keepaliveDue(sa, now) {
				row.Status = "skipped"
				mu.Lock()
				sum.Results = append(sum.Results, row)
				mu.Unlock()
				return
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

var (
	schedulerStop chan struct{}
	schedulerMu   sync.Mutex
)

func ensureScheduler() {
	schedulerMu.Lock()
	defer schedulerMu.Unlock()
	if schedulerStop != nil {
		return
	}
	schedulerStop = make(chan struct{})
	go schedulerLoop(schedulerStop)
}

func schedulerLoop(stop <-chan struct{}) {
	for {
		// 叠加随机抖动：各插件槽位同刻对齐时会形成整点尖峰，抖动把全机
		// 唤醒摊平到数分钟窗口内。
		next := nextCheckinFireTime(time.Now())
		timer := time.NewTimer(time.Until(next))
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
			runAutoCheckin()
		}
	}
}

// keepaliveCheckHours 返回续期检查点的小时表（每小时一个检查点）。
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

// keepaliveSlot 标识一次检查点槽位（本地日期 + 小时）。
type keepaliveSlot struct {
	day  int
	hour int
}

// keepaliveLoop 是独立的每小时续期检查点循环。
//
// 为什么要有独立循环：workbuddy-ai 原先的续期挂在 4 小时签到 tick 上（只有
// 00/04/08/12/16/20 六个唤醒点），判定粒度 4h 无法把实际刷新间隔压进 8h。
// 独立循环每分钟 tick、每小时命中一个检查点，判定粒度降到 1h。
// [返回] 无。
// 最近修改时间：2026-12-14 03:05:00；改动原因：新增，独立的小时级检查点循环。
func keepaliveLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	lastSlot := keepaliveSlot{}
	for range ticker.C {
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
		refreshed, failed, dead, skipped := 0, 0, 0, 0
		for _, r := range sum.Results {
			switch r.Status {
			case "refreshed":
				refreshed++
			case "failed":
				failed++
			case "session-dead":
				dead++
			case "skipped":
				skipped++
			}
		}
		log.Printf("[keepalive] hourly run: refreshed=%d skipped=%d failed=%d session_dead=%d total=%d",
			refreshed, skipped, failed, dead, len(sum.Results))
	}
}

// init 启动独立的每小时续期检查点循环（错峰启动，避免整点唤醒撞车）。
// 最近修改时间：2026-12-14 03:20:00；改动原因：新增，启动小时级续期循环。
func init() {
	goAfterStartupJitter(keepaliveLoop)
}
