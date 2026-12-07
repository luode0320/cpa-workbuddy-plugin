// panel_accounts.go is the read-side bridge between the management panel and the
// host auth store. It exists because the panel must list every OpenCode Go
// credential the host knows about, and the only way to do that from inside a
// plugin is host.auth.list plus host.auth.get.
//
// Ownership rule: a credential belongs to this plugin when its parsed type
// resolves to our provider AND its file name carries opencodeAuthPrefix. Both
// checks are required — the type alone would claim credentials an operator
// pasted under a different file name, and the prefix alone would claim files an
// older build wrote.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// hostAuthEntry mirrors pluginapi.HostAuthFileEntry. Keep the field set in sync
// with the host: a field this struct does not declare is silently dropped by
// encoding/json, and a field whose JSON type disagrees aborts the whole decode.
//
// JSON is deliberately json.RawMessage and NOT []byte: the host serialises the
// credential payload as a JSON object, and []byte would only accept a base64
// string. Note that host.auth.list carries metadata only -- the payload arrives
// from host.auth.get (see authListSnapshot).
type hostAuthEntry struct {
	AuthIndex     string          `json:"auth_index"`
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Type          string          `json:"type"`
	Label         string          `json:"label"`
	Provider      string          `json:"provider"`
	Path          string          `json:"path"`
	Email         string          `json:"email"`
	Note          string          `json:"note"`
	Status        string          `json:"status"`
	StatusMessage string          `json:"status_message"`
	Disabled      bool            `json:"disabled"`
	Unavailable   bool            `json:"unavailable"`
	Success       int64           `json:"success"`
	Failed        int64           `json:"failed"`
	JSON          json.RawMessage `json:"json"`
	Attributes    map[string]string `json:"attributes,omitempty"`
	Metadata      map[string]any    `json:"metadata,omitempty"`
}

type rpcHostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

// hostAuthList returns every credential the host currently holds.
//
// The host answers {"files":[...]}. This function previously decoded into an
// "auths" key, and encoding/json treats an absent key as zero value rather than
// an error: the decode "succeeded", the slice stayed nil, and the panel reported
// "0 accounts" while the console listed the credential. Probe the envelope keys
// explicitly so a future rename surfaces as an error instead of an empty list.
func hostAuthList() ([]hostAuthEntry, error) {
	raw, err := callHost(pluginabi.MethodHostAuthList, map[string]any{})
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// Some host builds answer with a bare array.
	if trimmed[0] == '[' {
		var direct []hostAuthEntry
		if errDirect := json.Unmarshal(trimmed, &direct); errDirect != nil {
			return nil, fmt.Errorf("decode host.auth.list array: %w", errDirect)
		}
		return direct, nil
	}
	var envelope map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(trimmed, &envelope); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host.auth.list envelope: %w", errUnmarshal)
	}
	for _, key := range []string{"files", "auths"} {
		payload, ok := envelope[key]
		if !ok {
			continue
		}
		var entries []hostAuthEntry
		if errList := json.Unmarshal(payload, &entries); errList != nil {
			return nil, fmt.Errorf("decode host.auth.list %q: %w", key, errList)
		}
		return entries, nil
	}
	keys := make([]string, 0, len(envelope))
	for key := range envelope {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return nil, fmt.Errorf("decode host.auth.list: response has no files/auths key (keys=%v)", keys)
}

// hostAuthGetJSON fetches the credential payload for one auth index.
//
// host.auth.list returns metadata only, so every field that lives inside the
// credential body (email, note, plan, refresh token, expiry) is unavailable
// until this call runs. The host serialises the payload as a JSON object, which
// is why rpcHostAuthGetResponse.JSON is json.RawMessage.
func hostAuthGetJSON(authIndex string) (json.RawMessage, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, fmt.Errorf("auth_index is required")
	}
	raw, err := callHost(pluginabi.MethodHostAuthGet, map[string]any{"auth_index": authIndex})
	if err != nil {
		return nil, err
	}
	var resp rpcHostAuthGetResponse
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host.auth.get: %w", errUnmarshal)
	}
	return resp.JSON, nil
}

// siblingOpenCodeProvider is the provider id used by the third-party
// opencode-go-oauth plugin (esauvisky/CLIProxyAPI-OpenCode-Go-Plugin).
//
// Its credentials are not ours and cannot be: the host routes auth.parse and
// model.for_auth by the credential's own provider, so an account authorised
// through that plugin's tile never reaches this one. The panel counts them
// separately so "0 accounts" comes with an explanation instead of a mystery.
const siblingOpenCodeProvider = "opencode-go"

// usageAuthKey returns the key this credential is addressed by in usage
// telemetry.
//
// The host reports UsageRecord.AuthID (and the pluginapi request AuthID) as the
// credential FILE name, e.g. "opencode-provider-me@example.com.json". The
// management views address the same credential by its opaque auth_index
// ("7ee9d09062d15b19"). Querying an auth_index against telemetry therefore
// matched nothing and every panel window rendered as $0 while the console showed
// real spend. Both spellings are accepted so a host that switches to auth_index
// keeps working.
func usageAuthKey(entry hostAuthEntry) string {
	name := baseName(firstNonEmpty(entry.Path, entry.Name))
	name = strings.TrimSuffix(name, ".json")
	if name == "" {
		return entry.AuthIndex
	}
	// host.auth.list exposes the bare account name ("me@example.com"); the
	// executor is handed the file name ("opencode-provider-me@example.com.json").
	if !strings.HasPrefix(name, opencodeAuthPrefix) {
		name = opencodeAuthPrefix + name
	}
	return name + ".json"
}

// cachedAuthEntries memoises host.auth.list for a few seconds.
//
// Usage reads happen on every panel refresh and on every quota.fetch, and a
// commit path that called the host per request would put an RPC in front of
// every inference call. The alias set changes only when a credential is added or
// removed, so a short TTL is enough to keep the join correct.
var (
	authEntriesMu     sync.Mutex
	authEntriesCached []hostAuthEntry
	authEntriesAt     time.Time
)

const authEntriesTTL = 30 * time.Second

func cachedAuthEntries() []hostAuthEntry {
	authEntriesMu.Lock()
	defer authEntriesMu.Unlock()
	if time.Since(authEntriesAt) < authEntriesTTL {
		return authEntriesCached
	}
	entries, err := hostAuthList()
	if err != nil {
		// Keep the previous snapshot: a transient host error must not silently
		// collapse every account's usage to zero.
		return authEntriesCached
	}
	authEntriesCached = entries
	authEntriesAt = time.Now()
	return entries
}

// planForEntry resolves the tier telemetry recorded for a credential. The map is
// written with the auth file name, so an auth_index lookup has to go through the
// alias set.
func planForEntry(entry hostAuthEntry) string {
	// Resolve aliases before locking: that path may talk to the host, and the
	// usage lock must never be held across an RPC.
	keys := usageKeysForAuth(entry.AuthIndex)
	usageMu.RLock()
	defer usageMu.RUnlock()
	for _, key := range keys {
		if tier := strings.TrimSpace(planByAuthID[key]); tier != "" {
			return tier
		}
	}
	return ""
}

// usageKeysForAuth lists every spelling an auth selector may arrive as, so a
// lookup by auth_index or by file name both land on the same events.
func usageKeysForAuth(authIndex string) []string {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil
	}
	seen := map[string]bool{authIndex: true}
	keys := []string{authIndex}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		keys = append(keys, v)
	}
	for _, entry := range cachedAuthEntries() {
		if entry.AuthIndex != authIndex && entry.ID != authIndex && entry.Name != authIndex {
			continue
		}
		add(entry.ID)
		add(entry.Name)
		add(usageAuthKey(entry))
		if stem := strings.TrimSuffix(baseName(entry.Name), ".json"); stem != "" {
			add(stem)
			add(stem + ".json")
			if !strings.HasPrefix(stem, opencodeAuthPrefix) {
				add(opencodeAuthPrefix + stem)
				add(opencodeAuthPrefix + stem + ".json")
			}
		}
	}
	return keys
}

// authListSnapshot returns this plugin's credentials plus the number of
// sibling-plugin OpenCode credentials the host holds. One host round-trip
// serves both counts.
func authListSnapshot() (ours []hostAuthEntry, foreign int, err error) {
	all, errList := hostAuthList()
	if errList != nil {
		return nil, 0, errList
	}
	ours = make([]hostAuthEntry, 0, len(all))
	for _, entry := range all {
		if isSiblingCredential(entry) {
			foreign++
			continue
		}
		if !ownsAuthEntry(entry) {
			continue
		}
		ours = append(ours, withCredentialBody(entry))
	}
	sort.Slice(ours, func(i, j int) bool {
		return strings.ToLower(firstNonEmpty(ours[i].Label, ours[i].Name, ours[i].ID)) <
			strings.ToLower(firstNonEmpty(ours[j].Label, ours[j].Name, ours[j].ID))
	})
	return ours, foreign, nil
}

// isSiblingCredential reports whether the entry was minted by the third-party
// opencode-go-oauth plugin. Both provider and type are checked because host
// builds disagree about which one carries the auth file's "type" value.
func isSiblingCredential(entry hostAuthEntry) bool {
	return strings.EqualFold(strings.TrimSpace(entry.Provider), siblingOpenCodeProvider) ||
		strings.EqualFold(strings.TrimSpace(entry.Type), siblingOpenCodeProvider)
}

// withCredentialBody fills the payload that host.auth.list omits, so callers can
// keep parsing a single shape regardless of whether the host included the body.
// A failed fetch leaves the entry listed: an account with missing plan details
// is still more useful than an account that silently disappears.
func withCredentialBody(entry hostAuthEntry) hostAuthEntry {
	if len(bytes.TrimSpace(entry.JSON)) > 0 {
		return entry
	}
	payload, err := hostAuthGetJSON(entry.AuthIndex)
	if err != nil {
		// Degrade instead of dropping the account, but leave a trace: a silent
		// failure here would render every card without plan or expiry and look
		// like a rendering bug rather than a host bridge problem.
		logHost("warn", "host.auth.get failed for "+entry.AuthIndex+": "+err.Error())
		return entry
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		logHost("warn", "host.auth.get returned an empty payload for "+entry.AuthIndex)
		return entry
	}
	entry.JSON = payload
	return entry
}

// ownsAuthEntry is the single ownership predicate used by every panel path, so
// listing and acting can never disagree about which accounts are ours.
func ownsAuthEntry(entry hostAuthEntry) bool {
	if strings.EqualFold(strings.TrimSpace(entry.Provider), providerID) {
		return true
	}
	// Host builds that leave provider empty still report the auth file's type.
	if strings.EqualFold(strings.TrimSpace(entry.Type), providerID) {
		return true
	}
	if cred, ok := parseStoredCredential([]byte(entry.JSON)); ok && strings.EqualFold(cred.Type, providerID) {
		return true
	}
	name := strings.ToLower(firstNonEmpty(entry.Name, entry.Path))
	name = baseName(name)
	return strings.HasPrefix(name, opencodeAuthPrefix)
}

func baseName(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

// findAuthByIndex resolves one credential for a panel action.
//
// It deliberately avoids authListSnapshot: the host asks for quota once per
// credential while rendering the console, and the snapshot fetches the payload
// of every account. Resolving just the requested index keeps that path at one
// extra call instead of one per account per request.
func findAuthByIndex(authIndex string) (*hostAuthEntry, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, fmt.Errorf("auth_index is required")
	}
	all, err := hostAuthList()
	if err != nil {
		return nil, err
	}
	for _, entry := range all {
		if entry.AuthIndex != authIndex && entry.ID != authIndex {
			continue
		}
		if !ownsAuthEntry(entry) {
			break
		}
		resolved := withCredentialBody(entry)
		return &resolved, nil
	}
	return nil, fmt.Errorf("OpenCode Provider credential not found: %s", authIndex)
}

func logHost(level, message string) {
	payload := map[string]any{"level": level, "message": "[opencode-go] " + message}
	_, _ = callHost(pluginabi.MethodHostLog, payload)
}
