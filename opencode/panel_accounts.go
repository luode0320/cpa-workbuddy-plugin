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
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

type hostAuthEntry struct {
	AuthIndex  string `json:"auth_index"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Label      string `json:"label"`
	Provider   string `json:"provider"`
	Path       string `json:"path"`
	Disabled   bool   `json:"disabled"`
	Status     string `json:"status"`
	JSON       []byte `json:"json"`
	Attributes map[string]string `json:"attributes,omitempty"`
	Metadata   map[string]any    `json:"metadata,omitempty"`
}

type rpcHostAuthListResponse struct {
	Auths []hostAuthEntry `json:"auths"`
}

type rpcHostAuthGetResponse struct {
	AuthIndex string `json:"auth_index"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	JSON      []byte `json:"json"`
}

// hostAuthList returns every credential the host currently holds. A host error
// is surfaced rather than swallowed: an empty panel is indistinguishable from a
// broken host bridge otherwise.
func hostAuthList() ([]hostAuthEntry, error) {
	raw, err := callHost(pluginabi.MethodHostAuthList, map[string]any{})
	if err != nil {
		return nil, err
	}
	var resp rpcHostAuthListResponse
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		// Some host builds answer with a bare array.
		var direct []hostAuthEntry
		if errDirect := json.Unmarshal(raw, &direct); errDirect != nil {
			return nil, fmt.Errorf("decode host.auth.list: %w", errUnmarshal)
		}
		return direct, nil
	}
	return resp.Auths, nil
}

// siblingOpenCodeProvider is the provider id used by the third-party
// opencode-go-oauth plugin (esauvisky/CLIProxyAPI-OpenCode-Go-Plugin).
//
// Its credentials are not ours and cannot be: the host routes auth.parse and
// model.for_auth by the credential's own provider, so an account authorised
// through that plugin's tile never reaches this one. The panel counts them
// separately so "0 accounts" comes with an explanation instead of a mystery.
const siblingOpenCodeProvider = "opencode-go"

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
		if strings.EqualFold(strings.TrimSpace(entry.Provider), siblingOpenCodeProvider) {
			foreign++
			continue
		}
		if ownsAuthEntry(entry) {
			ours = append(ours, entry)
		}
	}
	sort.Slice(ours, func(i, j int) bool {
		return strings.ToLower(firstNonEmpty(ours[i].Label, ours[i].Name, ours[i].ID)) <
			strings.ToLower(firstNonEmpty(ours[j].Label, ours[j].Name, ours[j].ID))
	})
	return ours, foreign, nil
}

// opencodeGoAuths filters the host list down to this plugin's credentials.
func opencodeGoAuths() ([]hostAuthEntry, error) {
	ours, _, err := authListSnapshot()
	return ours, err
}

// ownsAuthEntry is the single ownership predicate used by every panel path, so
// listing and acting can never disagree about which accounts are ours.
func ownsAuthEntry(entry hostAuthEntry) bool {
	if strings.EqualFold(strings.TrimSpace(entry.Provider), providerID) {
		return true
	}
	if cred, ok := parseStoredCredential(entry.JSON); ok && cred.Type == providerID {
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
func findAuthByIndex(authIndex string) (*hostAuthEntry, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, fmt.Errorf("auth_index is required")
	}
	entries, err := opencodeGoAuths()
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].AuthIndex == authIndex || entries[i].ID == authIndex {
			return &entries[i], nil
		}
	}
	return nil, fmt.Errorf("OpenCode Go credential not found: %s", authIndex)
}

func logHost(level, message string) {
	payload := map[string]any{"level": level, "message": "[opencode-go] " + message}
	_, _ = callHost(pluginabi.MethodHostLog, payload)
}
