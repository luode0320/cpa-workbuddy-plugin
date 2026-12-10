// session_auth.go implements per-conversation account routing for workbuddy.
//
// scheduler_mode=session spreads conversations across the available workbuddy
// accounts: the SAME conversation is pinned to the SAME account for a bounded
// window (sessionStickinessTTL, default 1h), while DIFFERENT conversations are
// assigned to different accounts (unbound-account first, then round-robin).
//
// Session identity comes from the scheduler pick request Options, which the
// host fills before every pick (see sdk/cliproxy/session.Enrich in
// CLIProxyAPI): Options.Metadata carries the host-derived/execution session
// identity, Options.Headers carries explicit client session headers. When no
// session signal is present (rare), routing falls back to the panel-selected
// account via pickActiveAuth — identical behavior to scheduler_mode=credits.
package main

import (
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// Session metadata keys written by the host (sdk/cliproxy/executor/types.go).
// Kept as local constants instead of importing the SDK executor package so the
// plugin never depends on a specific CLIProxyAPI version for routing keys.
const (
	executionSessionIDMetadataKey = "execution_session_id"
	derivedSessionIDMetadataKey   = "derived_session_id"
)

// sessionStickinessTTL bounds how long one conversation keeps its account.
// After expiry the binding is released and the next pick re-assigns (variable
// so tests can shrink it; default 1h per product requirement).
var sessionStickinessTTL = time.Hour

// sessionPruneInterval bounds how often expired bindings are swept.
const sessionPruneInterval = 5 * time.Minute

// sessionAuthBinding pins one conversation to one account until ExpiresAt.
type sessionAuthBinding struct {
	AuthID    string
	ExpiresAt time.Time
}

var (
	// sessionAuthMu guards sessionAuthBindings and sessionRR.
	sessionAuthMu sync.RWMutex
	// sessionAuthBindings maps a session key (see extractSessionKey) to its
	// pinned account. Entries are created on first pick of a conversation and
	// removed by the pruner after expiry.
	sessionAuthBindings = make(map[string]sessionAuthBinding)
	// sessionRR is a monotonically increasing counter used to spread new
	// conversations across accounts when every usable account already has
	// bindings.
	sessionRR uint64
)

func init() {
	go func() {
		ticker := time.NewTicker(sessionPruneInterval)
		defer ticker.Stop()
		for range ticker.C {
			pruneSessionBindings()
		}
	}()
}

// normalizeSessionID validates and trims a raw session identifier, mirroring
// the host's session.NormalizeExplicitID contract: opaque printable values up
// to 256 bytes; control-bearing or oversized values are rejected.
func normalizeSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 256 {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return raw
}

// sessionHeaderValue returns the first normalized value of a case-insensitive
// header. Only printable non-empty values are accepted.
func sessionHeaderValue(headers map[string][]string, name string) string {
	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}
		for _, value := range values {
			if id := normalizeSessionID(value); id != "" {
				return id
			}
		}
	}
	return ""
}

// extractSessionKeyFromSources derives a stable conversation key from raw
// headers + metadata. Both scheduler.SchedulerOptions and
// executor.ExecutorRequest expose these as flat (headers, metadata) fields,
// so the same priority chain works on both sides of the pick → execute
// handshake. Returns "" when no session signal is present; callers then fall
// back to the panel-selected account.
//
// Priority (strongest signal first):
//  1. explicit execution session metadata (e.g. Codex websocket call id)
//  2. explicit client session headers (Claude Code / Codex / Responses / OpenCode)
//  3. host-derived session identity (stable hash of the conversation root)
//
// Headers are checked before the derived identity: host session.Enrich runs
// before scheduling, so explicit signals are NOT re-derived (their metadata
// stays empty), hence headers win over the derived fallback.
func extractSessionKeyFromSources(headers map[string][]string, metadata map[string]any) string {
	if v, ok := metadata[executionSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" {
			return "execution:" + id
		}
	}
	for _, header := range []string{
		"X-Claude-Code-Session-Id", "Session-Id", "Session_id",
		"X-Session-ID", "X-Session-Affinity", "X-Client-Request-Id",
	} {
		if sid := sessionHeaderValue(headers, header); sid != "" {
			return headerSessionPrefix(header) + sid
		}
	}
	if v, ok := metadata[derivedSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" {
			return "derived:" + id
		}
	}
	return ""
}

// extractSessionKey derives a stable conversation key from a scheduler pick
// request, using only information the host exposes to scheduler plugins.
// Thin adapter over extractSessionKeyFromSources — see that function for the
// priority chain and rationale.
func extractSessionKey(req pluginapi.SchedulerPickRequest) string {
	return extractSessionKeyFromSources(req.Options.Headers, req.Options.Metadata)
}

// headerSessionPrefix namespaces explicit session headers so different client
// types never collide on the same opaque id.
func headerSessionPrefix(header string) string {
	switch header {
	case "X-Claude-Code-Session-Id":
		return "claude:"
	case "Session-Id", "Session_id":
		return "codex:"
	case "X-Session-ID":
		return "header:"
	case "X-Session-Affinity":
		return "affinity:"
	case "X-Client-Request-Id":
		return "clientreq:"
	default:
		return "header:"
	}
}

// pickSessionAuth selects the account for one conversation.
//
// sessionKey != "" → sticky session routing:
//   - a fresh, still-usable binding is reused unchanged (1h stickiness);
//   - a stale binding (expired) or a binding whose account became
//     disabled/exhausted/cooling-down/测试失败 is re-assigned;
//   - new assignments lock the highest credit-abundance tier first, then spread
//     inside that tier by unbound-account count; lower tiers only take overflow
//     (the candidate slice is ordered HIGH-CREDIT-FIRST by handleSchedulerPick);
//     最近修改时间：2026-12-11；改动原因：新分配注释同步积分档位优先口径。
//   - when every account is unavailable, "" is returned so the scheduler
//     defers to the host's built-in scheduler (cross-provider failover); the
//     binding is kept for sticky recovery.
//
// sessionKey == "" → fall back to the panel-selected account (same behavior as
// scheduler_mode=credits).
func pickSessionAuth(sessionKey string, candidates []activeAuthCandidate) string {
	if len(candidates) == 0 {
		return ""
	}
	if sessionKey == "" {
		return pickActiveAuth(candidates)
	}

	live := make(map[string]struct{}, len(candidates))
	usable := make([]string, 0, len(candidates))
	usableSet := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		live[c.ID] = struct{}{}
		if !c.Disabled && !c.Exhausted && accountRoutable(c.ID) {
			usable = append(usable, c.ID)
			usableSet[c.ID] = struct{}{}
		}
	}

	now := time.Now()
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()

	// Sticky hit: binding fresh AND its account still usable.
	if b, ok := sessionAuthBindings[sessionKey]; ok {
		if _, isLive := live[b.AuthID]; isLive {
			if _, isUsable := usableSet[b.AuthID]; isUsable && now.Before(b.ExpiresAt) {
				return b.AuthID
			}
		}
	}

	if len(usable) == 0 {
		// Everything disabled/exhausted/cooling-down: no healthy workbuddy
		// account exists. Return "" so handleSchedulerPick defers (Handled:
		// false) to the host's built-in scheduler, which can fail over to
		// other providers' accounts (e.g. traework) instead of pinning this
		// conversation to a dead account. The existing binding is kept: once
		// an account recovers, the sticky re-hit restores the assignment.
		return ""
	}

	// Fresh assignment: 积分充裕度档位优先，档内按「未绑定会话数」平摊。
	//
	// 分档修正的是「额度小的号先被磨光」：原先只按未绑定账号数平摊，与各自
	// 额度存量无关，于是小额度号和大额度号承担同样多的会话。现在先锁定可用
	// 账号中的最高档位，只在该档内平摊；低积分号退化为溢出档，只在较高档都
	// 分不出来时才承接新会话。未测积分（-1）单独占最后一档，不参与优先。
	//
	// 粘性命中在上面已经直接返回，因此这里只影响新绑定，粘性行为保持不变。
	boundCounts := make(map[string]int, len(usable))
	for _, b := range sessionAuthBindings {
		if now.Before(b.ExpiresAt) {
			boundCounts[b.AuthID]++
		}
	}

	// 锁定最高积分档位作为候选集：档位只在档与档之间让位，档内仍按未绑定数
	// 平摊，避免把全部新会话堆到积分最高的单号上。
	tier := usable
	minRank := -1
	for _, id := range usable {
		if r := creditAbundanceRank(id); minRank < 0 || r < minRank {
			minRank = r
		}
	}
	if minRank >= 0 {
		// 优先取「最高档且仍有空闲容量」的账号；该档全部已绑定满时依次降档，
		// 这样新会话不会在低额度号空闲时仍硬塞给已被占用的高积分号。
		for rank := minRank; rank <= 3; rank++ {
			filtered := make([]string, 0, len(usable))
			for _, id := range usable {
				if creditAbundanceRank(id) != rank {
					continue
				}
				filtered = append(filtered, id)
			}
			if len(filtered) == 0 {
				continue
			}
			// 该档存在未绑定账号就锁定它；否则继续看下一档。
			free := false
			for _, id := range filtered {
				if boundCounts[id] == 0 {
					free = true
					break
				}
			}
			if free || rank == maxCreditAbundanceRank {
				tier = filtered
				break
			}
		}
	}

	next := ""
	for i := 0; i < len(tier); i++ {
		candID := tier[(int(sessionRR)+i)%len(tier)]
		if boundCounts[candID] == 0 {
			next = candID
			sessionRR++
			break
		}
	}
	if next == "" {
		next = tier[int(sessionRR%uint64(len(tier)))]
		sessionRR++
	}

	sessionAuthBindings[sessionKey] = sessionAuthBinding{AuthID: next, ExpiresAt: now.Add(sessionStickinessTTL)}
	return next
}

// pruneSessionBindings removes expired bindings. Called by the background
// pruner; also safe to call from tests directly.
func pruneSessionBindings() {
	now := time.Now()
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()
	for key, b := range sessionAuthBindings {
		if !now.Before(b.ExpiresAt) {
			delete(sessionAuthBindings, key)
		}
	}
}

// evictSessionBindingsForAuth removes every binding pinned to the given
// account (regardless of expiry), so conversations stuck on a failing account
// are re-assigned on the next pick. Returns the number of bindings removed.
// Called when the account enters failover cooldown.
func evictSessionBindingsForAuth(authID string) int {
	if authID == "" {
		return 0
	}
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()
	evicted := 0
	for key, b := range sessionAuthBindings {
		if b.AuthID == authID {
			delete(sessionAuthBindings, key)
			evicted++
		}
	}
	return evicted
}

// clearSessionBindings wipes all session bindings. Test helper; never called
// in production paths.
func clearSessionBindings() {
	sessionAuthMu.Lock()
	sessionAuthBindings = make(map[string]sessionAuthBinding)
	sessionRR = 0
	sessionAuthMu.Unlock()
}
