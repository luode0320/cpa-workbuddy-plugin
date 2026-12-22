// keepalive.go implements proactive token refresh for traework auths.
//
// Motivation: Trae access tokens carry an expiredAt; when the token passes it,
// every chat / points call for the account fails auth (the upstream returns a
// 4xx instead of a completion). The Trae OAuth flow rotates tokens via the
// cloudide ExchangeToken endpoint — the same endpoint the reference gateway
// (F:\trae-proto\trae-gateway-go\internal\credential\refresh.go) uses. This
// module refreshes the access token before it expires so a long-lived account
// keeps working without a manual storage.json re-import.
//
// Design:
//   - Runs on an hourly check point (keepaliveCheckInterval = 1h), checking
//     each auth that is due: expired / within keepaliveLeadWindow (24h) /
//     last successful refresh older than keepaliveRefreshThreshold().
//   - POST {host}/cloudide/api/v3/trae/oauth/ExchangeToken with the stored
//     refresh token via the host HTTP bridge (host.http.do).
//   - On success the runtime fields (token/refreshToken/expiredAt/
//     refreshExpiredAt) are persisted at the TOP LEVEL of the physical auth
//     file via persistAuthDirect — keepalive never rewrites the client-
//     encrypted credential blob (see parseTraeAuth priority note in
//     credential.go: top-level runtime fields win over the blob).
//   - On a refresh rejection (refresh token dead) markSessionDead writes the
//     re-login NOTE only — disabled:true is manual-toggle-only (user
//     mandate 2026-09-08); routing failover keeps dead accounts out of
//     rotation via the laddered cooldown without needing the disabled flag.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// keepaliveHours is the token refresh schedule (local time). Runs every 4 hours
// alongside the checkin schedule so the two cadences stay aligned.
var keepaliveHours = []int{0, 4, 8, 12, 16, 20}

// keepaliveLeadWindow is how far ahead of expiry we refresh. An account whose
// token expires within this window (or already expired) gets refreshed.
const keepaliveLeadWindow = 24 * time.Hour

// defaultKeepaliveActiveInterval 是「主动续期」承诺的最大实际间隔：距上次
// 成功续期满这个时长就触发一次续期，不等 access token 临期。
//
// 为什么不能只看「到期前 24h 才刷」：那种口径下账号在两次到期之间可能几十天
// 都不产生任何续期动作，临期那一轮若没跑成或续期失败，token 就带着过期凭据
// 继续被路由。生产实测（2026-12-13）traework 的定时轮因实例交接停摆 27 小时，
// 24h 窗口内的唯一机会直接消失。改成「至少每 8 小时主动续一次 + 到期前 24h
// 临期兜底」后，窗口内恒有 2~3 次机会。
const defaultKeepaliveActiveInterval = 8 * time.Hour

// maxKeepaliveActiveInterval 是主动续期间隔的硬上限。
//
// 用户口径是「每 8 小时至少主动续一次」，这是上限而不是目标值：配置调大只能
// 让续期更稀疏，不能突破 8 小时这条红线。超过上限的取值一律夹到 8 小时，
// 并由 /keepalive/status 暴露 requested 与 effective 两个值以便运维核对。
// 最近修改时间：2026-12-14 02:10:00；改动原因：新增，防止配置把间隔调出 8h 红线。
const maxKeepaliveActiveInterval = 8 * time.Hour

// keepaliveCheckInterval 是续期判定的检查粒度（判定点之间的最大间隔）。
//
// 为什么判定粒度必须比承诺间隔细：判定是离散采样，只有当「阈值 + 采样间隔」
// 不超过承诺间隔时，实际刷新间隔才真的落在承诺范围内。上一版把阈值设成 8h、
// 判定点设成 4h 一档，实际间隔因此落在 (8h, 12h]，生产实测 11.4h，直接违反
// 「每 8 小时至少主动续一次」。改成「每小时判定一次 + 阈值 = 承诺间隔 − 1h」后，
// 实际间隔稳定落在 [7h, 8h]。
// 最近修改时间：2026-12-14 02:10:00；改动原因：新增，消除实际间隔超标的根因。
const keepaliveCheckInterval = 1 * time.Hour

// keepaliveAuto gates the daily refresh. Default true; configurable via
// plugin config key "token_keepalive" (config_yaml line "token_keepalive: false").
var (
	keepaliveAuto   = true
	keepaliveAutoMu sync.RWMutex
	// keepaliveIntervalHours 是主动续期的最长间隔（小时），由插件配置
	// keepalive_interval_hours 覆盖；0 表示使用 defaultKeepaliveActiveInterval。
	// 配置项存在的意义：上游对续期频率敏感时（限流、offline session 存活期），
	// 运维可以不改代码直接把间隔调宽或调窄。
	keepaliveIntervalHours = 0
	keepaliveIntervalMu    sync.RWMutex
)

func keepaliveEnabled() bool {
	keepaliveAutoMu.RLock()
	defer keepaliveAutoMu.RUnlock()
	return keepaliveAuto
}

// keepaliveActiveInterval 返回当前生效的主动续期「承诺间隔」。
//
// 这是用户口径「每 N 小时至少主动续一次」里的 N，返回值恒不超过
// maxKeepaliveActiveInterval（8h）：配置调大只会被夹到 8h，不会突破红线。
// [返回] 承诺的主动续期间隔。
// 最近修改时间：2026-12-14 02:15:00；改动原因：新增，把配置夹到 8h 红线内。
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
// 最近修改时间：2026-12-14 02:15:00；改动原因：新增，供状态接口暴露配置原值。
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
// 最近修改时间：2026-12-14 02:15:00；改动原因：新增，消除「阈值+采样间隔」超标的根因。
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
// 最近修改时间：2026-12-14 00:15:00；改动原因：新增，配置项写入入口。
func setKeepaliveIntervalHours(hours int) {
	keepaliveIntervalMu.Lock()
	keepaliveIntervalHours = hours
	keepaliveIntervalMu.Unlock()
}

func setKeepaliveEnabled(on bool) {
	keepaliveAutoMu.Lock()
	keepaliveAuto = on
	keepaliveAutoMu.Unlock()
}

// OAuth client identity for the cloudide ExchangeToken endpoint — the shared
// client id/secret from the reference gateway (all Trae SOLO clients share
// these; the secret is the literal "-" placeholder).
const (
	oauthClientID     = "ono9krqynydwx5"
	oauthClientSecret = "-"
	exchangeTokenPath = "/cloudide/api/v3/trae/oauth/ExchangeToken"
)

// tokenExpiry parses an RFC3339 expiredAt and returns the expiry time.
// ok=false when the field is empty or malformed.
func tokenExpiry(expiredAt string) (time.Time, bool) {
	expiredAt = strings.TrimSpace(expiredAt)
	if expiredAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, expiredAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// needsKeepalive reports whether the auth's token needs refreshing. No
// refresh token → skipped by the caller.
//
// 三条命中任一即续期：
//  1. access token 已过期，或将在 keepaliveLeadWindow（24h）内过期 —— 临期兜底；
//  2. 距上次成功续期满 keepaliveRefreshThreshold()（默认 7h）—— 主动续期，消除
//     「长时间无续期动作、直到临期才第一次刷」的空窗；
//  3. 从未续期过（refreshedAt 缺失或不可解析）—— 先刷一次建立基准。
//
// 到期时间不可解析时按需要续期处理（保守）。
// 最近修改时间：2026-12-14 02:20:00；改动原因：改用「承诺间隔−判定粒度」的阈值，
// 使实际刷新间隔稳定落在 [7h, 8h]，修掉上一版实际间隔可达 12h 的缺陷。
func needsKeepalive(sa *traeAuth) bool {
	return needsKeepaliveAt(sa, time.Now())
}

// needsKeepaliveAt 是 needsKeepalive 的时间参数化版本，供单测枚举
// 「判定点偏移 + 抖动」下的实际间隔上界。
// [参数] sa：账号凭据；now：判定时刻。
// [返回] true 表示本轮需要续期。
// 最近修改时间：2026-12-14 02:20:00；改动原因：新增，可测的时间参数化入口。
func needsKeepaliveAt(sa *traeAuth, now time.Time) bool {
	if sa == nil {
		return false
	}
	exp, ok := tokenExpiry(sa.ExpiredAt)
	if !ok {
		return true // unparseable expiry: refresh to be safe
	}
	if now.Add(keepaliveLeadWindow).After(exp) {
		return true // already expired or expiring within the lead window
	}
	last, ok := tokenExpiry(sa.RefreshedAt)
	if !ok {
		return true // never refreshed: refresh once to establish the baseline
	}
	return now.Sub(last) >= keepaliveRefreshThreshold()
}

// Test seam: keepaliveExchange routes its upstream call through this var so
// tests can capture the outbound request (URL/auth host) without hitting the
// network — hostHTTPDo itself falls back to a real direct HTTP call when the
// host bridge is unavailable (unit tests).
var hostHTTPDoFn = hostHTTPDo

// keepaliveExchange calls the cloudide ExchangeToken endpoint with the stored
// refresh token and returns the rotated token envelope. The auth host is
// FIXED to defaultAPIHost (api.trae.cn): the ExchangeToken route lives there
// (verified 2026-09-06 — TLB 404 on the chat host trae-api-cn.mchost.guru),
// and reusing sa.Host (a chat/account host) is what caused the 2026-09-05
// keepalive mass-disable incident. The refresh token is sent as-is (no extra
// headers — the endpoint authenticates via the body).
//
// The response is a two-layer envelope {ResponseMetadata, Result}: token fields
// live under Result with PascalCase keys and expiry fields arrive as millisecond
// timestamps (TokenExpireAt/RefreshExpireAt). Decoding into a flat lowercase
// struct (the 2026-11-25 bug) yields an empty token on every HTTP 200, so
// keepalive reported "returned no token" and never persisted a fresh access
// token — expired accounts then failed chat calls with 401. Parsing mirrors
// browserLoginExchange (browserlogin.go:794-822).
func keepaliveExchange(sa *traeAuth) (*traeCredential, error) {
	primary := strings.TrimSpace(sa.OAuthClientID)
	if primary == "" {
		primary = oauthClientID
	}
	cred, err := keepaliveExchangeWithClientID(sa, primary)
	if err == nil {
		sa.OAuthClientID = primary
		return cred, nil
	}
	if !strings.Contains(err.Error(), "refresh token is not matched to the client") {
		return nil, err
	}
	fallback := browserLoginClientID
	if primary == browserLoginClientID {
		fallback = oauthClientID
	}
	cred, err2 := keepaliveExchangeWithClientID(sa, fallback)
	if err2 != nil {
		return nil, err2
	}
	sa.OAuthClientID = fallback
	return cred, nil
}

func keepaliveExchangeWithClientID(sa *traeAuth, clientID string) (*traeCredential, error) {
	host := defaultAPIHost
	body, _ := json.Marshal(map[string]string{
		"ClientID":     clientID,
		"RefreshToken": strings.TrimSpace(sa.RefreshToken),
		"ClientSecret": oauthClientSecret,
		"UserID":       strings.TrimSpace(sa.UserID),
	})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(host, "/")+exchangeTokenPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hostHTTPDoFn(req)
	if err != nil {
		return nil, err
	}
	raw := resp.Body
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("ExchangeToken: HTTP %d %s", resp.StatusCode, truncateRedacted(string(raw), 160))
	}
	var env struct {
		ResponseMetadata *struct {
			Error *struct {
				Code    string `json:"Code"`
				Message string `json:"Message"`
			} `json:"Error"`
		} `json:"ResponseMetadata"`
		Result map[string]any `json:"Result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("ExchangeToken decode: %w", err)
	}
	if env.ResponseMetadata != nil && env.ResponseMetadata.Error != nil && trimSpace(env.ResponseMetadata.Error.Code) != "" {
		return nil, fmt.Errorf("ExchangeToken upstream %s: %s", trimSpace(env.ResponseMetadata.Error.Code), truncateRedacted(env.ResponseMetadata.Error.Message, 120))
	}
	if env.Result == nil {
		var envLower struct {
			Result map[string]any `json:"result"`
		}
		if json.Unmarshal(raw, &envLower) == nil {
			env.Result = envLower.Result
		}
	}
	if env.Result == nil {
		return nil, fmt.Errorf("ExchangeToken returned no Result")
	}
	token := pickString(env.Result, "Token", "token")
	if token == "" {
		return nil, fmt.Errorf("ExchangeToken returned no token")
	}
	expiredAt := pickString(env.Result, "ExpiredAt", "expiredAt")
	if expiredAt == "" {
		expiredAt = unixMillisRFC3339(env.Result["TokenExpireAt"])
	}
	refreshExpiredAt := pickString(env.Result, "RefreshExpiredAt", "refreshExpiredAt")
	if refreshExpiredAt == "" {
		refreshExpiredAt = unixMillisRFC3339(env.Result["RefreshExpireAt"])
	}
	return &traeCredential{
		Token:            token,
		RefreshToken:     pickString(env.Result, "RefreshToken", "refreshToken"),
		ExpiredAt:        expiredAt,
		RefreshExpiredAt: refreshExpiredAt,
		TokenReleaseAt:   pickString(env.Result, "TokenReleaseAt", "tokenReleaseAt"),
	}, nil
}

// unixMillisRFC3339 converts a JSON-decoded millisecond timestamp to RFC3339
// so it can fill traeCredential.ExpiredAt. JSON numbers decode to float64;
// int64/int are accepted for direct map construction in tests. A missing,
// non-numeric or non-positive value returns "" so the caller keeps its old
// expiry instead of writing a bogus one.
func unixMillisRFC3339(v any) string {
	var ms int64
	switch n := v.(type) {
	case float64:
		ms = int64(n)
	case json.Number:
		parsed, err := n.Int64()
		if err != nil {
			return ""
		}
		ms = parsed
	case int64:
		ms = n
	case int:
		ms = int64(n)
	default:
		return ""
	}
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// refreshOneAuth refreshes the access token for a single traework auth and
// persists the runtime fields. Returns a short status string for logs/tests:
// refreshed | skipped | failed | session-dead | error.
func refreshOneAuth(authIndex, authID string) (string, error) {
	sa, err := hostAuthGet(authIndex)
	if err != nil {
		return "error", fmt.Errorf("get auth: %w", err)
	}
	if strings.TrimSpace(sa.RefreshToken) == "" {
		return "skipped", fmt.Errorf("no refreshToken")
	}

	next, err := keepaliveExchange(sa)
	if err != nil {
		if isRefreshRateLimited(err.Error()) {
			return "rate-limited", fmt.Errorf("refresh rate-limited: %s", truncateRedacted(err.Error(), 160))
		}
		if isRefreshDeadError(err.Error()) {
			if derr := markSessionDead(authIndex, authID, sa); derr != nil {
				return "session-dead", fmt.Errorf("refresh token dead; note failed: %v", derr)
			}
			return "session-dead", fmt.Errorf("refresh token dead (re-login required): noted, not disabled (manual-toggle-only policy)")
		}
		return "failed", fmt.Errorf("refresh rejected: %s", truncateRedacted(err.Error(), 160))
	}

	// Apply rotated fields onto the in-memory auth.
	if next.Token != "" {
		sa.Token = next.Token
	}
	if next.RefreshToken != "" {
		sa.RefreshToken = next.RefreshToken
	}
	if next.ExpiredAt != "" {
		sa.ExpiredAt = next.ExpiredAt
	}
	if next.RefreshExpiredAt != "" {
		sa.RefreshExpiredAt = next.RefreshExpiredAt
	}
	// 记录本次成功续期时间：主动续期判定依赖它，写盘后下一轮才能算间隔。
	sa.RefreshedAt = time.Now().UTC().Format(time.RFC3339)
	if err := persistKeepaliveTokens(authIndex, sa); err != nil {
		return "error", fmt.Errorf("persist: %w", err)
	}
	return "refreshed", nil
}

// isRefreshRateLimited reports whether the refresh failure is an upstream rate
// limit (HTTP 429). 限流不是凭据失效：既不能判死号，也不能当普通失败丢掉——
// 它必须进重试队列，等限流窗口过去再刷。
// [参数] msg：刷新错误文本。
// [返回] true 表示上游限流。
// 最近修改时间：2026-12-14 00:25:00；改动原因：新增，区分限流与凭据失效。
func isRefreshRateLimited(msg string) bool {
	return strings.Contains(msg, "HTTP 429")
}

// isRefreshDeadError reports whether a refresh failure means the refresh
// token itself is dead (business-level auth rejection on the correct auth
// host), not a transport/gateway/parameter problem. Only 401/403 count: 404
// here is the TLB gateway page for a route that does not exist on that host
// (the 2026-09-05 mass-disable incident killed healthy accounts this way),
// 400 is request-parameter validation (the token is never evaluated), and
// 5xx/transport are transient.
//
// Exception: HTTP 400 carrying "refresh token is not matched to the client"
// IS a definitive business rejection (observed 2026-09-08 — the endpoint
// validated the token and found it belongs to another client). Classifying
// it as dead stops the pointless 50×/day retry churn; under the
// manual-toggle-only policy session-dead only writes the re-login note.
func isRefreshDeadError(msg string) bool {
	for _, marker := range []string{"HTTP 401", "HTTP 403", "refresh token is not matched to the client"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// persistKeepaliveTokens writes the rotated runtime token fields onto the TOP
// LEVEL of the physical auth file, preserving every other key (disabled/note/
// test_failed/anomaly/counters/credential). Goes through persistAuthDirect — the
// same direct-write channel as test_failed/counter, because host.auth.save
// rebuilds the record and drops unknown top-level fields.
func persistKeepaliveTokens(authIndex string, sa *traeAuth) error {
	phys, err := hostAuthGetPhysical(authIndex)
	if err != nil {
		return err
	}
	if phys == nil || len(phys.JSON) == 0 {
		return errAuthMissing()
	}
	raw := foldKeepaliveIntoDoc(phys.JSON, sa)
	name := phys.Name
	if name == "" {
		name = authFileNameFor(sa)
	}
	return persistAuthDirect(name, phys.Path, "", raw)
}

// foldKeepaliveIntoDoc updates the runtime token fields on a top-level auth
// JSON doc, preserving every other key. Extracted so the fold is unit-testable
// without host RPC.
func foldKeepaliveIntoDoc(base []byte, sa *traeAuth) []byte {
	var doc map[string]any
	if json.Unmarshal(base, &doc) != nil || doc == nil {
		doc = map[string]any{}
	}
	if sa != nil {
		doc["token"] = sa.Token
		if sa.RefreshToken != "" {
			doc["refreshToken"] = sa.RefreshToken
		}
		if sa.ExpiredAt != "" {
			doc["expiredAt"] = sa.ExpiredAt
		}
		if sa.RefreshExpiredAt != "" {
			doc["refreshExpiredAt"] = sa.RefreshExpiredAt
		}
		if sa.RefreshedAt != "" {
			doc["refreshedAt"] = sa.RefreshedAt
		}
		if strings.TrimSpace(sa.OAuthClientID) != "" {
			doc["oauthClientId"] = strings.TrimSpace(sa.OAuthClientID)
		}
		if note, ok := doc["note"].(string); ok {
			low := strings.ToLower(note)
			if strings.Contains(low, "refresh token dead") || strings.Contains(low, "session expired") {
				delete(doc, "note")
			}
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return base
	}
	return raw
}

// markSessionDead logs the session-dead condition but does NOT write
// disabled:true — the user explicitly requested that only manual panel
// toggle controls the disabled flag. Auto-failover routing handles dead
// accounts via anomaly/failure counters without needing disabled:true.
func markSessionDead(authIndex, authID string, sa *traeAuth) error {
	phys, err := hostAuthGetPhysical(authIndex)
	if err != nil {
		return err
	}
	if phys.Disabled {
		// Already manually disabled — nothing to do.
		return nil
	}
	log.Printf("[keepalive] session dead for %s (auth_index=%s): refresh token expired, not auto-disabling (manual-toggle-only policy)", authID, authIndex)
	// Write a note so the panel can surface the stale-session state, but
	// do NOT set disabled:true — the routing layer will handle it via
	// failover/anomaly counters.
	var doc map[string]any
	if err := json.Unmarshal(phys.JSON, &doc); err != nil {
		return err
	}
	note := "Session expired (refresh token dead): re-login required"
	doc["note"] = note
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

// refreshRetryMax is the per-account daily retry budget for failed refreshes
// (user decision 2026-09-06: retry every 10 minutes, at most 50 attempts per
// account, never concurrently for the same account; the scheduled pass
// resets the budget).
const refreshRetryMax = 50

// refreshRetryEntry tracks one account's refresh attempts since the last
// daily pass. retryable marks a failed refresh worth re-running; maxed marks
// an account whose budget is exhausted for the day.
type refreshRetryEntry struct {
	authIndex string
	attempts  int
	retryable bool
	maxed     bool
	inFlight  bool
}

var (
	refreshRetryMu sync.Mutex
	refreshRetry   = map[string]*refreshRetryEntry{} // key: authID (empty → authIndex)
)

// Test seam: refreshAuthGuarded delegates the actual refresh here so the
// retry-budget and in-flight-mutex behavior is unit-testable without the
// host bridge.
var refreshOneAuthFn = refreshOneAuth

func resetRetryBudgets() {
	refreshRetryMu.Lock()
	refreshRetry = map[string]*refreshRetryEntry{}
	refreshRetryMu.Unlock()
}

// retryBudgetDate 记录当前重试预算所属的自然日。
var (
	retryBudgetMu   sync.Mutex
	retryBudgetDate = ""
)

// resetRetryBudgetsIfNewDay 只在跨天时清空每账号重试预算。
//
// 预算是「每账号每天 50 次」。定时轮从每天一轮改成每 4 小时一轮后，若仍每轮
// 都清，日上限实际会变成 6×50 次，失败风暴再也打不死账号。
// [参数] now：当前时间。
// [返回] 无。
// 最近修改时间：2026-12-14 00:35:00；改动原因：新增，按天保留重试预算语义。
func resetRetryBudgetsIfNewDay(now time.Time) {
	day := now.Format("2006-01-02")
	retryBudgetMu.Lock()
	if day == retryBudgetDate {
		retryBudgetMu.Unlock()
		return
	}
	retryBudgetDate = day
	retryBudgetMu.Unlock()
	resetRetryBudgets()
}

// refreshAuthGuarded runs the refresh under the per-account in-flight mutex
// (the same account must never refresh concurrently — daily pass, retry
// ticks and manual triggers all funnel through here) and maintains the retry
// budget. Budget exhaustion only filters the retry scheduler's target list;
// the daily pass resets budgets and manual single-account runs are never
// blocked by it.
func refreshAuthGuarded(authIndex, authID string) (string, error) {
	key := strings.TrimSpace(authID)
	if key == "" {
		key = strings.TrimSpace(authIndex)
	}
	refreshRetryMu.Lock()
	e := refreshRetry[key]
	if e == nil {
		e = &refreshRetryEntry{authIndex: authIndex}
		refreshRetry[key] = e
	}
	if authIndex != "" {
		e.authIndex = authIndex
	}
	if e.inFlight {
		refreshRetryMu.Unlock()
		return "skipped", fmt.Errorf("refresh already in flight for this account")
	}
	e.inFlight = true
	refreshRetryMu.Unlock()

	status, err := refreshOneAuthFn(authIndex, authID)

	refreshRetryMu.Lock()
	e.inFlight = false
	switch status {
	case "refreshed":
		e.attempts, e.retryable, e.maxed = 0, false, false
	case "failed", "rate-limited":
		e.attempts++
		e.retryable = true
		if e.attempts >= refreshRetryMax {
			e.maxed = true
		}
	default: // skipped / session-dead / error — nothing worth retrying
		e.retryable = false
	}
	refreshRetryMu.Unlock()
	return status, err
}

// retryFailedRefreshes re-runs refreshes that failed since the last daily
// pass, every 10 minutes, honouring the per-account daily budget. Cross-
// account concurrency stays at 4 like the daily pass; per-account mutual
// exclusion is enforced inside refreshAuthGuarded.
func retryFailedRefreshes() {
	refreshRetryMu.Lock()
	type retryTarget struct{ authIndex, authID string }
	var targets []retryTarget
	for id, e := range refreshRetry {
		if e.retryable && !e.maxed && !e.inFlight && e.attempts < refreshRetryMax {
			targets = append(targets, retryTarget{authIndex: e.authIndex, authID: id})
		}
	}
	refreshRetryMu.Unlock()
	if len(targets) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2)
	for _, tg := range targets {
		tg := tg
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			status, err := refreshAuthGuarded(tg.authIndex, tg.authID)
			if status == "skipped" && err == nil {
				return
			}
			detail := ""
			if err != nil {
				detail = truncateRedacted(err.Error(), 200)
			}
			log.Printf("[keepalive] retry %s: %s (%s)", tg.authID, status, detail)
		}()
	}
	wg.Wait()
}

// keepaliveSummary is one row set of the daily run, surfaced via the
// management route for observability.
type keepaliveSummary struct {
	When    time.Time      `json:"when"`
	Results []keepaliveRow `json:"results"`
}

type keepaliveRow struct {
	AuthIndex string `json:"auth_index"`
	Nickname  string `json:"nickname,omitempty"`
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

// runTokenKeepalive refreshes every traework auth that needs it. Returns the
// summary. Manual runs ignore the token_keepalive toggle — the toggle gates
// only the scheduled auto-run.
//
// force=true 时忽略「是否到期」判定，强制刷新全部账号：手动「保号刷新」就是
// 这个语义。上一版手动路径复用了同一条判定链路，手动点下去会被
// 「not due for refresh yet」全部跳过，等于按钮无效。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，区分定时轮与手动全量刷新。
func runTokenKeepalive(force bool) *keepaliveSummary {
	sum := &keepaliveSummary{When: time.Now()}
	resetRetryBudgetsIfNewDay(time.Now())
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
			if sa, err := hostAuthGetFn(f.AuthIndex); err == nil {
				row.Nickname = sa.Nickname
				if !force && !needsKeepalive(sa) {
					// 未到续期时间：定时轮不刷。手动「保号刷新」走 force 路径，强制刷新。
					row.Status = "skipped"
					row.Detail = "not due for refresh yet"
					mu.Lock()
					sum.Results = append(sum.Results, row)
					mu.Unlock()
					return
				}
			}
			status, err := refreshAuthGuarded(f.AuthIndex, f.ID)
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

// handleKeepaliveNow triggers a manual refresh (all accounts, or one when the
// body carries auth_index).
func handleKeepaliveNow(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		// 手动全量刷新：force=true，忽略到期判定，强制刷全部账号。
		sum := runTokenKeepalive(true)
		return map[string]any{"when": sum.When, "results": sum.Results}
	}
	sa, err := hostAuthGet(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	row := keepaliveRow{AuthIndex: authIndex, Nickname: sa.Nickname}
	row.Status, err = refreshAuthGuarded(authIndex, authIndex)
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
// 最近修改时间：2026-12-14 02:45:00；改动原因：新增，暴露可核对的有效间隔。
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

// keepaliveCheckHours 是续期判定的检查点小时（本地整点，每小时一个）。
//
// 为什么从 4 小时节拍改成每小时判定：判定是离散采样，实际刷新间隔 = 阈值 +
// 采样间隔。上一版「阈值 8h + 采样 4h」让实际间隔落在 (8h, 12h]（生产实测
// 11.4h），违反「每 8 小时至少主动续一次」。改成每小时判定后，阈值取
// 「承诺间隔 − 1h」，实际间隔稳定落在 [7h, 8h]，且续期次数从 6 次/天降到
// 约 3 次/天，对上游更友好。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，判定粒度改为每小时。
func keepaliveCheckHours() []int {
	hours := make([]int, 24)
	for i := range hours {
		hours[i] = i
	}
	return hours
}

// keepaliveSlot 标识一次调度槽位（本地日期 + 小时）。
//
// 为什么用「日期 + 小时」而不是只记日期：调度窗口是整点后一小时，每分钟 tick
// 都会命中窗口，需要槽位标记才能做到「每槽位只跑一轮」；而只记日期会让六个
// 槽位每天只跑一轮（早先的实现就是这样），临期窗口内实际只有一次续期机会。
// 最近修改时间：2026-12-14 00:25:00；改动原因：新增，恢复每 4 小时一轮的节奏。
type keepaliveSlot struct {
	day  int
	hour int
}

// keepaliveSlotOf 返回当前时刻所属的调度槽位。
// [参数] now：当前时间。
// [返回] 槽位标识（本地日期 + 小时）。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，槽位判定抽成可测函数。
func keepaliveSlotOf(now time.Time) keepaliveSlot {
	return keepaliveSlot{day: now.Day(), hour: now.Hour()}
}

// keepaliveDueInSlot 判断当前时刻是否要触发一轮续期，并给出本轮应记下的槽位。
//
// 两个条件缺一不可：命中检查点窗口（整点后一小时内的检查点小时），且不在
// 已经跑过的槽位内。少了第二条，窗口内每分钟 tick 都会重复跑一轮；少了
// 「按小时」的槽位粒度，检查点会退化成每天只跑一轮（早先的实现就是这样）。
// [参数] now：当前时间；last：已经跑过的槽位。
// [返回] 本轮应记下的槽位；bool 表示是否需要触发。
// 最近修改时间：2026-12-14 02:35:00；改动原因：改为按每小时检查点判定。
func keepaliveDueInSlot(now time.Time, last keepaliveSlot) (keepaliveSlot, bool) {
	if !keepaliveCheckDue(now) {
		return last, false
	}
	slot := keepaliveSlotOf(now)
	if slot == last {
		return last, false
	}
	return slot, true
}

// keepaliveCheckDue 判断当前时刻是否落在一个续期检查点内。
//
// 检查点 = 每小时整点后的那一小时窗口（与 4 小时节拍网格解耦）。
// [参数] now：当前时间。
// [返回] true 表示命中检查点。
// 最近修改时间：2026-12-14 02:35:00；改动原因：新增，检查点判定抽成可测函数。
func keepaliveCheckDue(now time.Time) bool {
	h := now.Hour()
	for _, c := range keepaliveCheckHours() {
		if h == c {
			return true
		}
	}
	return false
}

// keepaliveLoop wakes every minute; every hourly check point it runs
// runTokenKeepalive once (force=false，走到期判定），并且每 10 分钟重跑上一轮
// 失败账号（per-account budget: 50 attempts/day, no same-account concurrency）。
func keepaliveLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var lastSlot keepaliveSlot
	for range ticker.C {
		// 实例守卫：刷新令牌会打上游并写账号文件，旧实例继续跑等于同一批账号
		// 被多次刷新，是 keepalive 侧「refresh rejected」噪声的来源之一。
		if retireIfSuperseded("keepalive loop") {
			return
		}
		if !keepaliveEnabled() {
			continue
		}
		now := time.Now().Local()
		slot, run := keepaliveDueInSlot(now, lastSlot)
		if run {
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
			log.Printf("[keepalive] daily run: refreshed=%d failed=%d session_dead=%d total=%d",
				refreshed, failed, dead, len(sum.Results))
			// Per-account details into the container log — the summary line
			// alone made the 2026-09-05 mass-disable undiagnosable without
			// manually replaying refresh calls on the server.
			for _, r := range sum.Results {
				if r.Status == "skipped" {
					continue
				}
				log.Printf("[keepalive]   %s: %s (%s)", r.Nickname, r.Status, r.Detail)
			}
		}
		if now.Minute()%10 == 0 {
			retryFailedRefreshes()
		}
	}
}

func init() {
	goAfterStartupJitter(keepaliveLoop)
}
