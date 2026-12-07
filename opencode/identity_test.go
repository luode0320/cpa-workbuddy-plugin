// identity_test.go pins the three things that decide whether an authorised
// account shows up in THIS plugin or in the third-party opencode-go-oauth
// plugin that can be installed alongside it:
//
//  1. the provider identifier returned by auth.identifier,
//  2. the display name the console prints on the OAuth tile,
//  3. the auth-file prefix and the accepted credential types.
//
// All three drifted once and produced two identical "OpenCode Go" tiles plus a
// credential this plugin could not see. These assertions make the collision a
// test failure instead of a production mystery.
package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

const siblingPluginName = "OpenCode Go" // esauvisky/CLIProxyAPI-OpenCode-Go-Plugin
const siblingAuthPrefix = "opencode-go-"

// TestAuthIdentifierAdvertisesDistinctEntry guards the OAuth tile label.
func TestAuthIdentifierAdvertisesDistinctEntry(t *testing.T) {
	raw, err := okEnvelope(authIdentifierPayload())
	if err != nil {
		t.Fatalf("encode envelope: %v", err)
	}
	var env struct {
		Result struct {
			Identifier string `json:"identifier"`
			Entries    []struct {
				Identifier string `json:"identifier"`
				Name       string `json:"name"`
				Logo       string `json:"logo"`
			} `json:"entries"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Result.Identifier != providerID {
		t.Fatalf("identifier = %q, want %q", env.Result.Identifier, providerID)
	}
	if len(env.Result.Entries) != 1 {
		t.Fatalf("entries = %d, want exactly 1 so the host does not report a multi-portal provider", len(env.Result.Entries))
	}
	entry := env.Result.Entries[0]
	if entry.Identifier != providerID {
		t.Errorf("entry identifier = %q, want %q", entry.Identifier, providerID)
	}
	if entry.Name != pluginName {
		t.Errorf("entry name = %q, want %q", entry.Name, pluginName)
	}
	if strings.EqualFold(entry.Name, siblingPluginName) {
		t.Errorf("entry name %q collides with the third-party opencode-go-oauth plugin; "+
			"the console would render two identical OAuth tiles", entry.Name)
	}
	if entry.Logo == "" {
		t.Error("entry logo must be set or the tile falls back to the plugin logo")
	}
}

// TestPluginNameIsDistinctFromSibling keeps the fallback path safe: hosts that
// only read auth.identifier's "identifier" label the tile with the plugin name.
func TestPluginNameIsDistinctFromSibling(t *testing.T) {
	if strings.EqualFold(pluginName, siblingPluginName) {
		t.Fatalf("pluginName %q collides with the third-party plugin; rename it", pluginName)
	}
	if !strings.Contains(strings.ToLower(pluginName), "provider") {
		t.Errorf("pluginName %q should describe this implementation to avoid look-alike tiles", pluginName)
	}
}

// TestPanelMenuIsDistinctFromSibling pins the sidebar label. The OAuth tile and
// the sidebar entry are rendered by different code paths upstream, so fixing
// the tile alone still left an "OpenCode Go" menu item pointing at this panel.
//
// The two labels are deliberately different strings: the sidebar is the short
// product name an operator scans for, while the OAuth tile uses the provider id
// so an authorising user can tell this implementation from the third-party
// opencode-go-oauth plugin. Uniqueness against the sibling is the invariant that
// actually prevents two indistinguishable entries.
func TestPanelMenuIsDistinctFromSibling(t *testing.T) {
	reg := managementRegistration()
	if len(reg.Resources) != 1 {
		t.Fatalf("resources = %d, want exactly 1 panel entry", len(reg.Resources))
	}
	menu := reg.Resources[0].Menu
	if strings.EqualFold(menu, siblingPluginName) {
		t.Errorf("menu label %q collides with the third-party plugin; the sidebar would show two OpenCode entries", menu)
	}
	if strings.Contains(strings.ToLower(menu), "provider") {
		t.Errorf("menu label %q should read as the product name (%q), not the provider id", menu, "OpenCode")
	}
	if menu != "OpenCode" {
		t.Errorf("menu label = %q, want %q", menu, "OpenCode")
	}
}

// TestAuthPrefixDoesNotOverlapSibling is the credential-ownership lock.
//
// Both plugins built "opencode-go-<email>.json" for the same account, so the
// second login silently overwrote the first plugin's credential file.
func TestAuthPrefixDoesNotOverlapSibling(t *testing.T) {
	if opencodeAuthPrefix == siblingAuthPrefix {
		t.Fatalf("auth prefix %q is also used by the third-party plugin", opencodeAuthPrefix)
	}
	if strings.HasPrefix(opencodeAuthPrefix, siblingAuthPrefix) ||
		strings.HasPrefix(siblingAuthPrefix, opencodeAuthPrefix) {
		t.Fatalf("auth prefix %q overlaps the sibling prefix %q", opencodeAuthPrefix, siblingAuthPrefix)
	}
}

// TestParseRejectsSiblingCredential keeps auth.parse from claiming a foreign
// credential: "type": "opencode-go" belongs to the other plugin.
func TestParseRejectsSiblingCredential(t *testing.T) {
	raw := []byte(`{"type":"opencode-go","access_token":"tok","refresh_token":"ref","email":"a@b.c"}`)
	if cred, ok := parseStoredCredential(raw); ok {
		t.Fatalf("must not claim a sibling credential, got %+v", cred)
	}

	own := []byte(`{"type":"opencode-provider","access_token":"tok","refresh_token":"ref","email":"a@b.c"}`)
	cred, ok := parseStoredCredential(own)
	if !ok {
		t.Fatal("must accept our own credential type")
	}
	if cred.Type != providerID {
		t.Errorf("parsed type = %q, want %q", cred.Type, providerID)
	}
}

// TestBuildAccountWindowsMatchesOfficialShape checks the three windows the panel
// renders: 5h / weekly / monthly, each with a comparable percentage.
func TestBuildAccountWindowsMatchesOfficialShape(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	oldest := now.Add(-1 * time.Hour)
	perModel := map[string]modelWindowUsage{
		"deepseek-v4.1-flash": {
			Allowance: [3]float64{0.26, 0.9, 2.2},
			Oldest:    [3]time.Time{oldest, oldest, oldest},
			Requests:  3,
		},
	}
	// deepseek-v4.1-flash is published at $100/month on the go plan, so the 5h
	// window is $20 — the same number the upstream console prints.
	windows := buildAccountWindows(perModel, "go", now)
	if len(windows) != 3 {
		t.Fatalf("windows = %d, want 3", len(windows))
	}
	wantLabels := []string{"5 小时窗口", "每周窗口", "每月窗口"}
	for i, w := range windows {
		if w["label"] != wantLabels[i] {
			t.Errorf("window %d label = %v, want %v", i, w["label"], wantLabels[i])
		}
		if _, hasCap := w["cap"]; hasCap {
			t.Errorf("window %d still reports a dollar cap; the allowance is shared across models", i)
		}
		usedPct := w["used_pct"].(float64)
		if usedPct < 0 || usedPct > 100 {
			t.Errorf("window %d used_pct = %v out of range", i, usedPct)
		}
		if w["source"] != "local" {
			t.Errorf("window %d source = %v, want local without official meters", i, w["source"])
		}
	}
	// $0.26 against the 5h share of a $100 model cap ($20) is 1.3%.
	if got := windows[0]["used_pct"].(float64); got != 1.3 {
		t.Errorf("5h used_pct = %v, want 1.3", got)
	}
	if got := windows[0]["reset_in_sec"].(int64); got != int64(4*time.Hour/time.Second) {
		t.Errorf("5h reset_in_sec = %d, want 14400 (oldest event + 5h)", got)
	}
}

// TestAuthListSnapshotCountsForeignCredentials covers the panel banner: a
// credential minted by the sibling plugin must be counted, never listed.
//
// It also asserts the payload backfill: host.auth.list returns metadata only, so
// an account whose body never arrives would render with no email and no plan.
func TestAuthListSnapshotCountsForeignCredentials(t *testing.T) {
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.RawMessage(`{"files":[
			{"auth_index":"1","name":"opencode-provider-a@example.com","type":"` + providerID + `","provider":"` + providerID + `","label":"a@example.com"},
			{"auth_index":"2","name":"opencode-go-b@example.com","type":"` + siblingOpenCodeProvider + `","provider":"` + siblingOpenCodeProvider + `","label":"b@example.com"}
		]}`), nil
		case pluginabi.MethodHostAuthGet:
			return json.RawMessage(`{"auth_index":"1","name":"opencode-provider-a@example.com","json":{"type":"` + providerID + `","access_token":"tok","email":"a@example.com","note":"max"}}`), nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	}

	ours, foreign, err := authListSnapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(ours) != 1 || ours[0].AuthIndex != "1" {
		t.Fatalf("ours = %+v, want only the local credential", ours)
	}
	if foreign != 1 {
		t.Errorf("foreign = %d, want 1", foreign)
	}
	cred, okParse := parseStoredCredential([]byte(ours[0].JSON))
	if !okParse || cred.Email != "a@example.com" {
		t.Fatalf("credential body = %s (parsed=%v); host.auth.get backfill missing", ours[0].JSON, okParse)
	}
}

// TestHostAuthListReadsHostFilesEnvelope pins the response key. The host answers
// {"files":[...]}; decoding into any other key succeeds silently and yields an
// empty list, which is exactly how the panel reported zero accounts while the
// console listed one credential.
func TestHostAuthListReadsHostFilesEnvelope(t *testing.T) {
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		return json.RawMessage(`{"files":[{"auth_index":"7","name":"opencode-provider-x@example.com","provider":"` + providerID + `"}]}`), nil
	}

	entries, err := hostAuthList()
	if err != nil {
		t.Fatalf("hostAuthList: %v", err)
	}
	if len(entries) != 1 || entries[0].AuthIndex != "7" {
		t.Fatalf("entries = %+v, want the single files[] element", entries)
	}
}

// TestHostAuthListRejectsUnknownEnvelope locks the anti-silent-failure rule: an
// envelope this plugin does not understand must surface as an error, because an
// empty account list is otherwise indistinguishable from zero credentials.
func TestHostAuthListRejectsUnknownEnvelope(t *testing.T) {
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		return json.RawMessage(`{"entries":[{"auth_index":"7"}]}`), nil
	}

	if _, err := hostAuthList(); err == nil {
		t.Fatal("hostAuthList accepted an unknown envelope; it must report the key mismatch")
	}
}

// TestFindAuthByIndexBackfillsOnlyTheTarget keeps the console's per-credential
// quota path cheap: the host asks once per account, so resolving one index must
// not fetch every account's body.
func TestFindAuthByIndexBackfillsOnlyTheTarget(t *testing.T) {
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	var getCalls []string
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.RawMessage(`{"files":[
			{"auth_index":"1","name":"opencode-provider-a@example.com","provider":"` + providerID + `"},
			{"auth_index":"2","name":"opencode-provider-b@example.com","provider":"` + providerID + `"}
		]}`), nil
		case pluginabi.MethodHostAuthGet:
			req, _ := payload.(map[string]any)
			if index, _ := req["auth_index"].(string); index != "" {
				getCalls = append(getCalls, index)
				return json.RawMessage(`{"auth_index":"` + index + `","json":{"type":"` + providerID + `","email":"` + index + `@example.com"}}`), nil
			}
			return nil, nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	}

	entry, err := findAuthByIndex("2")
	if err != nil {
		t.Fatalf("findAuthByIndex: %v", err)
	}
	if entry.AuthIndex != "2" {
		t.Fatalf("auth_index = %q, want 2", entry.AuthIndex)
	}
	if len(getCalls) != 1 || getCalls[0] != "2" {
		t.Fatalf("host.auth.get calls = %v, want exactly [2]", getCalls)
	}
}
