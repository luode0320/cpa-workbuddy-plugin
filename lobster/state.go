package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// stateFileName lives next to the credentials but deliberately does NOT end in
// ".json": the host only loads/changes auth files matching *.json, so a sibling
// state document can never be mistaken for a credential.
const stateFileName = ".lobster-provider-state"

// pluginState is the on-disk runtime state that must survive a plugin reload.
//
// Credentials, tokens and the authoritative credit balance live elsewhere (the
// auth JSON and the upstream service). What is persisted here is only what the
// host does not own: which account already claimed today's reward, the manual
// check-in switch, and the last scheduler snapshot. Losing the file degrades
// behaviour to "one extra upstream context call per account", never to a double
// reward claim, because the upstream claimedToday flag is authoritative.
type pluginState struct {
	Version     int                         `json:"version"`
	CheckinAuto *bool                       `json:"checkin_auto,omitempty"`
	Checkin     map[string]persistedCheckin `json:"checkin,omitempty"`
	LastRun     string                      `json:"last_run,omitempty"`
	LastResult  []map[string]any            `json:"last_result,omitempty"`
	// InstallationUUID is the install fingerprint the official client persists
	// once per installation and reuses forever (localStorage/electron-store key
	// "installation_uuid"). It must NOT rotate per login: a rotating value makes
	// the same account look like it moves between machines every time it is
	// re-authorised, which is the exact pattern account-sharing detection looks
	// for. InstallationKeyfrom is the matching first-seen timestamp.
	InstallationUUID    string `json:"installation_uuid,omitempty"`
	InstallationKeyfrom string `json:"installation_keyfrom,omitempty"`
	// Suspensions parks accounts upstream has restricted, keyed by the
	// normalized uid. The recovery moment is wall-clock and absolute, so the
	// park survives a reload instead of restarting the abuse window; see
	// suspend.go for why a suspended account must receive no traffic at all.
	Suspensions map[string]suspension `json:"suspensions,omitempty"`
}

type persistedCheckin struct {
	Day         string `json:"day,omitempty"`
	LastAttempt string `json:"last_attempt,omitempty"`
	LastStatus  string `json:"last_status,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

var (
	stateMu sync.Mutex
	// statePathMu guards the resolved-path cache. It is separate from stateMu so
	// path resolution never has to run under the state lock (which would invert
	// the lock order against checkinGuardMu).
	statePathMu sync.Mutex
	// stateDirOverride points the state document at an explicit directory. It
	// exists for tests; production always derives the directory from the
	// credentials the host reports.
	stateDirOverride string
	// statePathCache remembers the first resolved location. plugin.register runs
	// before the host finishes registering credentials, so the first lookup can
	// legitimately find nothing; caching a successful hit keeps later reads from
	// being affected by that ordering.
	statePathCache string
)

// stateFilePath resolves the state document next to the first LobsterAI
// credential. An empty result means "no credential yet": callers degrade to
// in-memory behaviour rather than inventing a directory.
func stateFilePath() string {
	if stateDirOverride != "" {
		return filepath.Join(stateDirOverride, stateFileName)
	}
	statePathMu.Lock()
	defer statePathMu.Unlock()
	if statePathCache != "" {
		return statePathCache
	}
	entries, err := hostAuthList()
	if err != nil {
		return ""
	}
	for _, e := range entries {
		path := strings.TrimSpace(e.Path)
		if path == "" {
			continue
		}
		dir := filepath.Dir(path)
		if dir == "" || dir == "." {
			continue
		}
		statePathCache = filepath.Join(dir, stateFileName)
		return statePathCache
	}
	return ""
}

// hydrateAfterCredentials retries the hydration once the host has had time to
// register credentials. plugin.register runs too early for the state path to be
// resolvable on a cold start.
var hydrateAfterCredentials sync.Once

// guardHydrated records whether the on-disk guard has been merged into memory.
// It is guarded by checkinGuardMu.
var guardHydrated bool

// loadState reads the state document. The path is resolved outside the state
// lock because resolution may issue a host RPC. The boolean reports whether a
// state file could be located at all - it is false when the host has not
// registered any credential yet, which must not be mistaken for "empty state".
func loadState() (pluginState, bool) {
	path := stateFilePath()
	if path == "" {
		return pluginState{}, false
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	return readStateAt(path), true
}

// readStateAt reads the state document. Callers must hold stateMu.
func readStateAt(path string) pluginState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pluginState{}
	}
	var st pluginState
	if err := json.Unmarshal(raw, &st); err != nil {
		logWarn("plugin state unreadable, starting empty", map[string]any{"error": truncate(err.Error(), 160)})
		return pluginState{}
	}
	return st
}

// writeStateAt persists the state document atomically. Callers must hold
// stateMu.
func writeStateAt(path string, st pluginState) {
	st.Version = 1
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		logWarn("plugin state write failed", map[string]any{"error": truncate(err.Error(), 160)})
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		logWarn("plugin state rename failed", map[string]any{"error": truncate(err.Error(), 160)})
	}
}

// mutateState applies fn to the current state and writes it back. The path is
// resolved before the lock is taken: resolution can wait on a host RPC, and the
// state lock must never be held across that call.
func mutateState(fn func(*pluginState)) {
	if fn == nil {
		return
	}
	path := stateFilePath()
	if path == "" {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := readStateAt(path)
	fn(&st)
	writeStateAt(path, st)
}

// applyPersistedState hydrates the in-memory control state after a plugin
// register/reconfigure. The persisted switch wins over config.yaml: the panel is
// the interactive control surface, and a deliberate "off" must not be undone by
// the next reconfigure.
func applyPersistedState() {
	st, ok := loadState()
	if !ok {
		// No credential registered yet: leave everything untouched so the
		// post-registration retry can hydrate properly.
		return
	}
	if st.CheckinAuto != nil {
		cfgMu.Lock()
		activeCfg.CheckinAuto = boolPtr(*st.CheckinAuto)
		cfgMu.Unlock()
	}

	checkinGuardMu.Lock()
	// Hydrate the guard only once per process. A later reconfigure must not
	// overwrite fresher in-memory outcomes with a stale on-disk snapshot.
	if !guardHydrated {
		for authIndex, entry := range st.Checkin {
			g := checkinGuard[authIndex]
			g.day = entry.Day
			g.lastStatus = entry.LastStatus
			g.lastError = entry.LastError
			if ts, err := time.Parse(time.RFC3339, entry.LastAttempt); err == nil {
				g.lastAttempt = ts
			}
			checkinGuard[authIndex] = g
		}
		guardHydrated = true
	}
	checkinGuardMu.Unlock()

	autoCheckinMu.Lock()
	if ts, err := time.Parse(time.RFC3339, st.LastRun); err == nil {
		autoCheckinStatus.LastRun = ts
	}
	if len(st.LastResult) > 0 {
		autoCheckinStatus.LastResult = st.LastResult
	}
	autoCheckinStatus.Enabled = currentConfig().checkinAuto()
	autoCheckinMu.Unlock()
}

// persistRuntimeState snapshots the in-memory check-in bookkeeping. The manual
// switch is written by persistCheckinAuto only, so a background save never
// freezes "unset" into an explicit value that would then shadow config.yaml.
func persistRuntimeState() {
	checkinGuardMu.Lock()
	guard := make(map[string]persistedCheckin, len(checkinGuard))
	for authIndex, g := range checkinGuard {
		entry := persistedCheckin{
			Day:        g.day,
			LastStatus: g.lastStatus,
			LastError:  g.lastError,
		}
		if !g.lastAttempt.IsZero() {
			entry.LastAttempt = g.lastAttempt.Format(time.RFC3339)
		}
		guard[authIndex] = entry
	}
	checkinGuardMu.Unlock()

	autoCheckinMu.RLock()
	lastRun := autoCheckinStatus.LastRun
	lastResult := autoCheckinStatus.LastResult
	autoCheckinMu.RUnlock()

	mutateState(func(st *pluginState) {
		st.Checkin = guard
		if lastRun.IsZero() {
			st.LastRun = ""
		} else {
			st.LastRun = lastRun.Format(time.RFC3339)
		}
		st.LastResult = lastResult
	})
}

// persistCheckinAuto records an explicit panel toggle.
func persistCheckinAuto(enabled bool) {
	mutateState(func(st *pluginState) {
		st.CheckinAuto = boolPtr(enabled)
	})
}

// ---------------------------------------------------------------------------
// installation identity
// ---------------------------------------------------------------------------

var (
	installIdentityMu sync.Mutex
	// installIdentityCache keeps the identity usable before a credential
	// directory exists. On a cold start with zero credentials stateFilePath()
	// cannot resolve, so the first login has nowhere to persist to; caching keeps
	// every login in this process on the same value and the next call persists it
	// once the host has written a credential.
	installIdentityUUID    string
	installIdentityKeyfrom string
)

// installationIdentity returns the persisted install fingerprint, creating it on
// first use. Empty credential directories degrade to a process-local value
// rather than inventing a directory.
func installationIdentity() (string, string) {
	installIdentityMu.Lock()
	defer installIdentityMu.Unlock()

	if st, ok := loadState(); ok && strings.TrimSpace(st.InstallationUUID) != "" {
		keyfrom := firstNonEmpty(st.InstallationKeyfrom, nowMillis())
		installIdentityUUID = st.InstallationUUID
		installIdentityKeyfrom = keyfrom
		return st.InstallationUUID, keyfrom
	}

	if installIdentityUUID != "" {
		// Derived earlier in this process; persist now that the state path may
		// have become resolvable.
		persistInstallationIdentity(installIdentityUUID, installIdentityKeyfrom)
		return installIdentityUUID, installIdentityKeyfrom
	}

	uuid, keyfrom := newUUID(), nowMillis()
	installIdentityUUID, installIdentityKeyfrom = uuid, keyfrom
	persistInstallationIdentity(uuid, keyfrom)
	return uuid, keyfrom
}

// persistInstallationIdentity writes the identity only when the document has no
// value yet, so a concurrent login can never overwrite an established one.
func persistInstallationIdentity(uuid, keyfrom string) {
	if strings.TrimSpace(uuid) == "" {
		return
	}
	mutateState(func(st *pluginState) {
		if strings.TrimSpace(st.InstallationUUID) != "" {
			return
		}
		st.InstallationUUID = uuid
		st.InstallationKeyfrom = keyfrom
	})
}

// noteRuntimeAuthDir points the state document at the host-reported credential
// directory. It closes the cold-start gap: the very first login happens before
// any credential file exists, and without this hint the identity could not be
// persisted until a second login.
func noteRuntimeAuthDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" || stateDirOverride != "" {
		return
	}
	statePathMu.Lock()
	defer statePathMu.Unlock()
	if statePathCache == "" {
		statePathCache = filepath.Join(dir, stateFileName)
	}
}
