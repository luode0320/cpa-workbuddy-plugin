package main

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Account suspension is not rate limiting.
//
// When upstream decides an account has been used abusively it answers with a
// sentence that names a recovery moment and warns that further abnormal use may
// be permanent:
//
//	账号暂时无法使用相关服务，预计于 2026-11-18 11:08:21 (UTC+08:00) 恢复。
//	请通过有道龙虾官方客户端或官网使用服务，勿通过第三方反向代理或插件转接、
//	共享本账号的服务额度。再次出现异常使用可能导致永久停用。
//
// The recovery window is part of the penalty: every request an account makes
// while suspended is an extra violation. Rotating to another account (what the
// host does with any classified failure) or retrying after a short cooldown both
// fight the penalty instead of obeying it. So a suspended account is parked
// locally for the whole window, the plugin answers from that park without
// touching the network, and the wall-clock recovery time is persisted so a
// plugin reload does not restart the abuse.
//
// The sentence is upstream's wording, not a contract; it can be reworded at any
// time. The marker list therefore only holds phrases that carry the penalty
// meaning, and a detection requires a marker AND a structured recovery time
// unless the warning marker itself is present. A generic 429/400 with familiar
// words must never park a healthy account.
const (
	// suspendMarker is the hard phrase of the notice: it only appears when the
	// account is actually restricted.
	suspendMarker = "账号暂时无法使用"
	// suspendWarnMarker is the escalation sentence. On its own it is a warning,
	// so it only parks when a recovery moment is present as well.
	suspendWarnMarker = "永久停用"
	// suspendPolicyMarker names the violated policy (third-party relay). Along
	// with suspendWarnMarker it identifies the notice without the hard phrase.
	suspendPolicyMarker = "勿通过第三方"
)

const suspendLayout = "2006-01-02 15:04:05"

// suspendRecoverOffset matches "预计于 2026-11-18 11:08:21 (UTC+08:00) 恢复".
var suspendRecoverOffset = regexp.MustCompile(
	"预计于\\s*(\\d{4}-\\d{2}-\\d{2}[ T]\\d{2}:\\d{2}:\\d{2})\\s*\\(\\s*UTC\\s*([+-]\\d{2}:?\\d{2})\\s*\\)",
)

// suspendRecoverBare matches "预计于 2026-11-18 11:08:21 恢复" without an offset.
var suspendRecoverBare = regexp.MustCompile(
	"预计于\\s*(\\d{4}-\\d{2}-\\d{2}[ T]\\d{2}:\\d{2}:\\d{2})",
)

// suspendDefaultWindow caps a suspension whose recovery moment could not be
// read. Erring long is deliberate: a false-long park costs one idle account,
// while a false-short park keeps violating the same penalty.
const suspendDefaultWindow = 24 * time.Hour

// suspendClock is the time source, overridable in tests.
var suspendClock = time.Now

// chinaTime is the zone the notice is written in (and what the desktop client
// reports), used when the notice omits the offset.
var chinaTime = time.FixedZone("UTC+08:00", 8*60*60)

// suspension is one parked account.
type suspension struct {
	Until      time.Time `json:"until"`
	Reason     string    `json:"reason,omitempty"`
	DetectedAt time.Time `json:"detected_at,omitempty"`
}

// isAccountSuspended reports whether err carries upstream's suspension notice,
// and until when the account must stay untouched.
func isAccountSuspended(err error) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	msg := err.Error()
	until, hasUntil := parseSuspendRecovery(msg)
	switch {
	case strings.Contains(msg, suspendMarker):
		// The hard phrase alone is conclusive.
		if hasUntil {
			return until, true
		}
		return suspendClock().Add(suspendDefaultWindow), true
	case strings.Contains(msg, suspendWarnMarker) && strings.Contains(msg, suspendPolicyMarker) && hasUntil:
		// Escalation wording plus a named window: the same notice, reworded.
		return until, true
	default:
		return time.Time{}, false
	}
}

// parseSuspendRecovery reads the recovery moment out of the notice.
func parseSuspendRecovery(msg string) (time.Time, bool) {
	if m := suspendRecoverOffset.FindStringSubmatch(msg); len(m) == 3 {
		stamp := strings.ReplaceAll(strings.TrimSpace(m[1]), "T", " ")
		if offset := normalizeUTCOffset(m[2]); offset != "" {
			if t, err := time.Parse(suspendLayout+" -07:00", stamp+" "+offset); err == nil {
				return t, true
			}
		}
		if t, err := time.ParseInLocation(suspendLayout, stamp, chinaTime); err == nil {
			return t, true
		}
	}
	if m := suspendRecoverBare.FindStringSubmatch(msg); len(m) == 2 {
		stamp := strings.ReplaceAll(strings.TrimSpace(m[1]), "T", " ")
		if t, err := time.ParseInLocation(suspendLayout, stamp, chinaTime); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// normalizeUTCOffset converts "+0800"/"+08:00" into "+08:00" because time.Parse
// only accepts the colon form.
func normalizeUTCOffset(raw string) string {
	raw = strings.TrimSpace(raw)
	switch len(raw) {
	case 5:
		return raw[:3] + ":" + raw[3:]
	case 6:
		return raw
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// suspension store
// ---------------------------------------------------------------------------

// suspendStore parks accounts that upstream has suspended. It mirrors the
// quota-hold design (in-memory map keyed by normalized uid, consulted by the
// executor before any upstream call) but adds persistence, because upstream's
// window is measured in hours to days and a reload must not restart the clock.
type suspendStore struct {
	mu      sync.Mutex
	entries map[string]suspension
	loaded  bool
}

var accountSuspensions = &suspendStore{entries: map[string]suspension{}}

// suspended reports whether the account is parked, and until when.
func (s *suspendStore) suspended(uid string) (time.Time, bool) {
	key := normalizeAccountKey(uid)
	if key == "" {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hydrateLocked()
	entry, ok := s.entries[key]
	if !ok {
		return time.Time{}, false
	}
	if !suspendClock().Before(entry.Until) {
		delete(s.entries, key)
		s.persistLocked()
		return time.Time{}, false
	}
	return entry.Until, true
}

// suspend parks an account until the given moment. A shorter window never
// shortens an existing park: upstream's warning only escalates.
func (s *suspendStore) suspend(uid string, until time.Time, reason string) {
	key := normalizeAccountKey(uid)
	if key == "" || until.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hydrateLocked()
	if prev, ok := s.entries[key]; ok && prev.Until.After(until) {
		return
	}
	s.entries[key] = suspension{Until: until.UTC(), Reason: truncate(reason, 200), DetectedAt: suspendClock().UTC()}
	s.persistLocked()
}

// clear lifts a park; used by tests and by an explicit manual override.
func (s *suspendStore) clear(uid string) {
	key := normalizeAccountKey(uid)
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.entries[key]; !ok {
		return
	}
	delete(s.entries, key)
	s.persistLocked()
}

// snapshot returns every active park for the dashboard (normalized uid -> until).
func (s *suspendStore) snapshot() map[string]time.Time {
	now := suspendClock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hydrateLocked()
	out := make(map[string]time.Time, len(s.entries))
	changed := false
	for key, entry := range s.entries {
		if now.Before(entry.Until) {
			out[key] = entry.Until
			continue
		}
		delete(s.entries, key)
		changed = true
	}
	if changed {
		s.persistLocked()
	}
	return out
}

// hydrateLocked merges the persisted parks into memory once per process.
func (s *suspendStore) hydrateLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	st, ok := loadState()
	if !ok || len(st.Suspensions) == 0 {
		return
	}
	now := suspendClock()
	for key, entry := range st.Suspensions {
		if entry.Until.IsZero() || !now.Before(entry.Until) {
			continue
		}
		if prev, exists := s.entries[key]; exists && prev.Until.After(entry.Until) {
			continue
		}
		s.entries[key] = entry
	}
}

// persistLocked writes the live parks back to the state document. Callers hold
// s.mu; mutateState takes the state lock afterwards, so the two locks are
// always taken in this order.
func (s *suspendStore) persistLocked() {
	now := suspendClock()
	live := make(map[string]suspension, len(s.entries))
	for key, entry := range s.entries {
		if now.Before(entry.Until) {
			live[key] = entry
		}
	}
	mutateState(func(st *pluginState) {
		if len(live) == 0 {
			st.Suspensions = nil
			return
		}
		st.Suspensions = live
	})
}

// resetSuspensionsForTest clears the store and lets it re-hydrate from the
// current state path (tests point stateDirOverride at a temp directory).
func resetSuspensionsForTest() {
	accountSuspensions.mu.Lock()
	accountSuspensions.entries = map[string]suspension{}
	accountSuspensions.loaded = false
	accountSuspensions.mu.Unlock()
}

// suspendFault classifies a parked account. 403 rather than 429: the host parks
// a 403 credential immediately instead of walking the rate-limit ladder, and the
// message tells a human not to rotate accounts.
func suspendFault(until time.Time) error {
	return newPluginFault("credential_suspended", http.StatusForbidden,
		"credential_suspended: 账号已被上游风控停用至 "+until.Local().Format("2006-01-02 15:04:05")+
			"（请勿换号重试或缩短等待，提前重试可能导致永久停用）", nil)
}

// suspendCause extracts a suspension from any error in the chain.
func suspendCause(err error) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	var fault *pluginFault
	if errors.As(err, &fault) && fault != nil && fault.code == "credential_suspended" {
		return time.Time{}, false
	}
	return isAccountSuspended(err)
}
