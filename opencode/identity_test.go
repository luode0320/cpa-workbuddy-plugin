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
func TestPanelMenuIsDistinctFromSibling(t *testing.T) {
	reg := managementRegistration()
	if len(reg.Resources) != 1 {
		t.Fatalf("resources = %d, want exactly 1 panel entry", len(reg.Resources))
	}
	menu := reg.Resources[0].Menu
	if strings.EqualFold(menu, siblingPluginName) {
		t.Errorf("menu label %q collides with the third-party plugin; the sidebar would show two OpenCode entries", menu)
	}
	if menu != pluginName {
		t.Errorf("menu label %q should match pluginName %q so the console reads consistently", menu, pluginName)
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
		"grok-code": {
			Allowance: [3]float64{0.26, 0.9, 2.2},
			Oldest:    [3]time.Time{oldest, oldest, oldest},
		},
	}
	// $10/month plan: each model has its own cap, so the account ceiling here is
	// passed explicitly to keep the arithmetic obvious.
	windows := buildAccountWindows(perModel, 20, now)
	if len(windows) != 3 {
		t.Fatalf("windows = %d, want 3", len(windows))
	}
	wantShares := []float64{0.2, 0.5, 1.0}
	wantLabels := []string{"5 小时窗口", "每周窗口", "每月窗口"}
	for i, w := range windows {
		if w["label"] != wantLabels[i] {
			t.Errorf("window %d label = %v, want %v", i, w["label"], wantLabels[i])
		}
		wantCap := 20 * wantShares[i]
		if got := w["cap"].(float64); got != round4(wantCap) {
			t.Errorf("window %d cap = %v, want %v", i, got, wantCap)
		}
		usedPct := w["used_pct"].(float64)
		if usedPct < 0 || usedPct > 100 {
			t.Errorf("window %d used_pct = %v out of range", i, usedPct)
		}
	}
	// 0.26 against a 4.00 cap is 6.5%.
	if got := windows[0]["used_pct"].(float64); got != 6.5 {
		t.Errorf("5h used_pct = %v, want 6.5", got)
	}
	if got := windows[0]["reset_in_sec"].(int64); got != int64(4*time.Hour/time.Second) {
		t.Errorf("5h reset_in_sec = %d, want 14400 (oldest event + 5h)", got)
	}
}

// TestAuthListSnapshotCountsForeignCredentials covers the panel banner: a
// credential minted by the sibling plugin must be counted, never listed.
func TestAuthListSnapshotCountsForeignCredentials(t *testing.T) {
	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostAuthList {
			t.Fatalf("unexpected host call %s", method)
		}
		return json.RawMessage(`{"auths":[
			{"auth_index":"1","name":"ours","provider":"` + providerID + `","label":"me@example.com"},
			{"auth_index":"2","name":"theirs","provider":"` + siblingOpenCodeProvider + `","label":"me@example.com"}
		]}`), nil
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
}
