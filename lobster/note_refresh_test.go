package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func setConfigForTest(t *testing.T, cfg featureConfig) {
	t.Helper()
	cfgMu.Lock()
	prev := activeCfg
	activeCfg = cfg
	cfgMu.Unlock()
	t.Cleanup(func() {
		cfgMu.Lock()
		activeCfg = prev
		cfgMu.Unlock()
	})
}

func intPtrForTest(v int) *int { return &v }

// fleet is the credential list a round is driven with. The host seam reports no
// credentials outside a host, so the per-account decisions (skip, back-off) are
// exercised through tickEntries with this explicit list.
func fleet() []pluginapi.HostAuthFileEntry {
	return []pluginapi.HostAuthFileEntry{
		{AuthIndex: "auth-a", Name: "lobster-a.json", Path: "lobster-a.json"},
		{AuthIndex: "auth-b", Name: "lobster-b.json", Path: "lobster-b.json"},
	}
}

func resetNoteRefresher(t *testing.T) {
	t.Helper()
	noteRefresher = &noteRefreshState{accounts: map[string]*noteRefreshAccount{}}
	purgeCreditCacheForTest()
}

// seedKnownBalances records a successful round at one shared balance, which is
// the state the refresher reaches once every note has been written and read back.
func (s *noteRefreshState) seedKnownBalances(credits float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.accounts {
		value := credits
		st.knownCredits = &value
		st.knownNote = creditNoteFor(credits)
		st.failures = 0
	}
}

// TestNoteRefreshNoUpstreamWhenBalanceUnchanged is the core of the change: once
// every note already states the live balance, a full round costs zero upstream
// requests.
func TestNoteRefreshNoUpstreamWhenBalanceUnchanged(t *testing.T) {
	resetNoteRefresher(t)
	setConfigForTest(t, featureConfig{NoteRefreshMin: intPtrForTest(60), NoteRefreshJitterPct: intPtrForTest(0)})
	entries := fleet()

	// First round: nothing is known yet, so both accounts are read.
	if got := totalUpstreamReads(noteRefresher.tickEntries(time.Now(), nil, entries, nil)); got != len(entries) {
		t.Fatalf("first round reads = %d, want %d", got, len(entries))
	}
	noteRefresher.seedKnownBalances(42)

	probeCalls := 0
	probe := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		probeCalls++
		return creditNoteFor(42), 42, true, nil
	}
	// Two hours later every deadline has passed, so only the unchanged balance
	// can keep the round from calling upstream.
	second := noteRefresher.tickEntries(time.Now().Add(2*time.Hour), probe, entries, nil)
	if got := totalUpstreamReads(second); got != 0 {
		t.Fatalf("second round made %d upstream read(s), want 0", got)
	}
	if second["unchanged"] != len(entries) {
		t.Fatalf("unchanged = %d, want %d (stats=%v)", second["unchanged"], len(entries), second)
	}
	if probeCalls != len(entries) {
		t.Fatalf("note reads = %d, want %d (the note is read, upstream is not)", probeCalls, len(entries))
	}
}

// TestNoteRefreshReadsWhenBalanceChanged keeps the shortcut honest: a note that
// disagrees with the last observation forces a real read.
func TestNoteRefreshReadsWhenBalanceChanged(t *testing.T) {
	resetNoteRefresher(t)
	setConfigForTest(t, featureConfig{NoteRefreshMin: intPtrForTest(60), NoteRefreshJitterPct: intPtrForTest(0)})
	entries := fleet()
	noteRefresher.tickEntries(time.Now(), nil, entries, nil)
	noteRefresher.seedKnownBalances(42)

	probe := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		return creditNoteFor(7), 7, true, nil
	}
	stats := noteRefresher.tickEntries(time.Now().Add(2*time.Hour), probe, entries, nil)
	if got := totalUpstreamReads(stats); got != len(entries) {
		t.Fatalf("reads = %d, want %d after the stored balance changed", got, len(entries))
	}
	if stats["unchanged"] != 0 {
		t.Fatalf("unchanged = %d, want 0", stats["unchanged"])
	}
}

// TestNoteRefreshReadsWhenNoteMissing covers a cleared and an unreadable note:
// not knowing the balance must never be mistaken for "unchanged".
func TestNoteRefreshReadsWhenNoteMissing(t *testing.T) {
	resetNoteRefresher(t)
	setConfigForTest(t, featureConfig{NoteRefreshMin: intPtrForTest(60), NoteRefreshJitterPct: intPtrForTest(0)})
	entries := fleet()
	noteRefresher.tickEntries(time.Now(), nil, entries, nil)
	noteRefresher.seedKnownBalances(42)

	empty := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		return "", 0, false, nil
	}
	if got := totalUpstreamReads(noteRefresher.tickEntries(time.Now().Add(2*time.Hour), empty, entries, nil)); got != len(entries) {
		t.Fatalf("reads = %d, want %d when the stored note carries no balance", got, len(entries))
	}
	broken := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		return "", 0, false, errors.New("host.auth.get unavailable")
	}
	if got := totalUpstreamReads(noteRefresher.tickEntries(time.Now().Add(4*time.Hour), broken, entries, nil)); got != len(entries) {
		t.Fatalf("reads = %d, want %d when the note cannot be read", got, len(entries))
	}
}

// TestNoteRefreshBacksOffAfterFailure pins the per-account back-off: a failed
// account is not retried on the next round, and the wait doubles per failure.
func TestNoteRefreshBacksOffAfterFailure(t *testing.T) {
	resetNoteRefresher(t)
	setConfigForTest(t, featureConfig{
		NoteRefreshMin:       intPtrForTest(60),
		NoteRefreshJitterPct: intPtrForTest(0),
		NoteRefreshRetryMin:  intPtrForTest(10),
	})
	entries := fleet()
	start := time.Now()

	// The host seam fails every credential read, so this round fails both
	// accounts and schedules their retry ten minutes out.
	if got := totalUpstreamReads(noteRefresher.tickEntries(start, nil, entries, nil)); got != len(entries) {
		t.Fatalf("first round reads = %d, want %d", got, len(entries))
	}
	if failures := noteFailureCount(noteRefresher); failures != len(entries) {
		t.Fatalf("failures = %d, want %d", failures, len(entries))
	}

	probeCalls := 0
	probe := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		probeCalls++
		return "", 0, false, nil
	}
	early := noteRefresher.tickEntries(start.Add(time.Minute), probe, entries, nil)
	if got := totalUpstreamReads(early); got != 0 {
		t.Fatalf("reads = %d one minute after a failure, want 0 (back-off running)", got)
	}
	if probeCalls != 0 {
		t.Fatalf("probe calls = %d while backing off, want 0", probeCalls)
	}

	// Past the back-off both accounts are retried exactly once.
	if got := totalUpstreamReads(noteRefresher.tickEntries(start.Add(11*time.Minute), probe, entries, nil)); got != len(entries) {
		t.Fatalf("retry reads = %d, want %d", got, len(entries))
	}
	// The second consecutive failure doubles the wait, so one minute later the
	// accounts are still parked.
	if got := totalUpstreamReads(noteRefresher.tickEntries(start.Add(12*time.Minute), probe, entries, nil)); got != 0 {
		t.Fatalf("reads = %d while the doubled back-off runs, want 0", got)
	}
}

// TestNoteRefreshDisabledMakesNoCalls locks note_refresh_minutes: 0 — the
// background loop must not touch credentials (and therefore not upstream).
func TestNoteRefreshDisabledMakesNoCalls(t *testing.T) {
	resetNoteRefresher(t)
	setConfigForTest(t, featureConfig{NoteRefreshMin: intPtrForTest(0)})

	probeCalls := 0
	probe := func(pluginapi.HostAuthFileEntry) (string, float64, bool, error) {
		probeCalls++
		return "", 0, false, nil
	}
	stats := noteRefresher.tickEntries(time.Now(), probe, fleet(), nil)
	if totalUpstreamReads(stats) != 0 || probeCalls != 0 {
		t.Fatalf("disabled refresh must not touch accounts: stats=%v probe=%d", stats, probeCalls)
	}
	if stats["disabled"] != 1 {
		t.Fatalf("stats = %v, want disabled=1", stats)
	}
}

// TestNoteRefreshCadenceDefaults checks the compatibility contract: the new
// cadence has its own default and quota_refresh_minutes keeps its old meaning.
func TestNoteRefreshCadenceDefaults(t *testing.T) {
	var cfg featureConfig
	if got := cfg.noteRefreshMinutes(); got != 180 {
		t.Fatalf("default note_refresh_minutes = %d, want 180", got)
	}
	legacy := featureConfig{QuotaRefreshMin: intPtrForTest(30)}
	if got := legacy.noteRefreshMinutes(); got != 180 {
		t.Fatalf("note cadence = %d, want it independent of quota_refresh_minutes", got)
	}
	if got := legacy.quotaRefreshMinutes(); got != 30 {
		t.Fatalf("quota_refresh_minutes = %d, want 30 preserved", got)
	}
	disabled := featureConfig{QuotaRefreshMin: intPtrForTest(0)}
	if got := disabled.noteRefreshMinutes(); got != 180 {
		t.Fatalf("note cadence = %d, want 180 (quota_refresh_minutes no longer disables it)", got)
	}
	if got := disabled.quotaRefreshMinutes(); got != 0 {
		t.Fatalf("quota_refresh_minutes = %d, want 0 preserved", got)
	}

	jitter := featureConfig{NoteRefreshMin: intPtrForTest(100)}
	if got := jitter.noteRefreshJitter(); got != 20*time.Minute {
		t.Fatalf("default jitter = %v, want 20m (20%% of 100m)", got)
	}
	off := featureConfig{NoteRefreshMin: intPtrForTest(100), NoteRefreshJitterPct: intPtrForTest(-1)}
	if got := off.noteRefreshJitter(); got != 0 {
		t.Fatalf("jitter = %v, want 0 when disabled", got)
	}
	over := featureConfig{NoteRefreshMin: intPtrForTest(100), NoteRefreshJitterPct: intPtrForTest(500)}
	if got := over.noteRefreshJitter(); got > 100*time.Minute {
		t.Fatalf("jitter = %v, want it capped at the cadence", got)
	}
}

func TestNoteRefreshBackoffGrowsAndCaps(t *testing.T) {
	base, ceiling := 10*time.Minute, 60*time.Minute
	if got := noteRefreshBackoff(base, ceiling, 1); got != 10*time.Minute {
		t.Fatalf("backoff(1) = %v, want 10m", got)
	}
	if got := noteRefreshBackoff(base, ceiling, 2); got != 20*time.Minute {
		t.Fatalf("backoff(2) = %v, want 20m", got)
	}
	if got := noteRefreshBackoff(base, ceiling, 9); got != ceiling {
		t.Fatalf("backoff(9) = %v, want it capped at %v", got, ceiling)
	}
}

// TestNoteRefreshNoteRoundTrip pins the file-level half of the contract on both
// credential shapes: the note the refresher writes must be readable back from
// disk, otherwise the shortcut can never trigger and every round rewrites the
// file (and re-triggers the host credential watcher).
func TestNoteRefreshNoteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	note := creditNoteFor(42)
	quoted, _ := json.Marshal(note)

	nested := filepath.Join(dir, "lobster-nested.json")
	nestedRaw := []byte("{\"auth\":{\"accessToken\":\"tok\"},\"account\":{\"uid\":\"u1\"},\"note\":" + string(quoted) + "}")
	if err := os.WriteFile(nested, nestedRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if !noteMatchesCredits(nested, 42) {
		t.Fatal("nested credential: the note persistNote writes must be readable back")
	}
	if noteMatchesCredits(nested, 41) {
		t.Fatal("noteMatchesCredits must not match a different balance")
	}

	flat := filepath.Join(dir, "lobster-flat.json")
	flatRaw := []byte("{\"accessToken\":\"tok\",\"uid\":\"u2\",\"note\":" + string(quoted) + "}")
	if err := os.WriteFile(flat, flatRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if !noteMatchesCredits(flat, 42) {
		t.Fatal("flat credential: parseStored must keep the top-level note")
	}
}

// TestPersistNoteSkipsIdenticalRewrite locks persistNote's own short-circuit.
func TestPersistNoteSkipsIdenticalRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lobster-uid1.json")
	note := creditNoteFor(42)
	quoted, _ := json.Marshal(note)
	raw := []byte("{\"auth\":{\"accessToken\":\"tok\"},\"account\":{\"uid\":\"u1\"},\"note\":" + string(quoted) + "}")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := persistNote(path, raw, note); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("credential file rewritten for an unchanged note (%v != %v)", info.ModTime(), old)
	}
	if err := persistNote(path, raw, creditNoteFor(41)); err != nil {
		t.Fatal(err)
	}
	if !noteMatchesCredits(path, 41) {
		t.Fatal("a changed balance must be persisted")
	}
}

// totalUpstreamReads counts the accounts a round decided to read from upstream.
func totalUpstreamReads(stats map[string]int) int {
	return stats["accounts"] + stats["failed"]
}

// noteFailureCount sums the consecutive failures recorded per account.
func noteFailureCount(s *noteRefreshState) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, st := range s.accounts {
		total += st.failures
	}
	return total
}

// noteMatchesCredits reports whether the credential file on disk already records
// the given balance in its note.
func noteMatchesCredits(path string, credits float64) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sa, err := parseStored(raw)
	if err != nil {
		return false
	}
	got, ok := parseNoteCredits(sa.Note)
	return ok && got == credits
}
