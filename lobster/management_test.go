package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func TestServePanelRoutes(t *testing.T) {
	for _, sub := range []string{"", "/", resourcePath, resourcePath + ".html"} {
		body := string(servePanel(sub))
		if !strings.Contains(body, "Lobster 面板") {
			t.Fatalf("servePanel(%q) did not return the dashboard", sub)
		}
	}
	for _, sub := range []string{"/other", "/panel/extra"} {
		if body := string(servePanel(sub)); !strings.Contains(body, "404") {
			t.Fatalf("servePanel(%q) should 404, got %q", sub, body)
		}
	}
}

func TestPanelUsesOwnProviderNamespace(t *testing.T) {
	body := string(panelHTML)
	if !strings.Contains(body, "/v0/management/plugins/"+providerName) {
		t.Fatalf("panel API base must be /v0/management/plugins/%s", providerName)
	}
	if strings.Contains(body, "/plugins/lobsterai/") {
		t.Fatal("panel still points at the upstream plugin id (lobsterai)")
	}
	// The management key bootstrap must follow the CPA panel storage contract,
	// otherwise the page renders but every request returns 401.
	for _, want := range []string{"cli-proxy-auth", "cli-proxy-api-webui::secure-storage", "enc::v2::"} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel missing management-key contract token %q", want)
		}
	}
}

func TestManagementRegistrationCoversPanelAndAccounts(t *testing.T) {
	reg := managementRegistration()
	var hasAccounts, hasPanel bool
	for _, r := range reg.Routes {
		if r.Path == "/plugins/"+providerName+"/accounts" && r.Method == http.MethodGet {
			hasAccounts = true
		}
		if strings.Contains(r.Path, "lobsterai") {
			t.Fatalf("route %q leaks the upstream provider id", r.Path)
		}
	}
	for _, r := range reg.Resources {
		if r.Path == resourcePath {
			hasPanel = true
		}
	}
	if !hasAccounts || !hasPanel {
		t.Fatalf("registration incomplete: accounts=%v panel=%v", hasAccounts, hasPanel)
	}
}

func TestEffectiveConfigHasNoSecrets(t *testing.T) {
	raw, _ := json.Marshal(effectiveConfig())
	lower := strings.ToLower(string(raw))
	for _, banned := range []string{"access_token", "accesstoken", "refresh_token", "refreshtoken", "management_key"} {
		if strings.Contains(lower, banned) {
			t.Fatalf("effective config leaked %q", banned)
		}
	}
}

func TestManagementUnknownPath(t *testing.T) {
	body, err := handleManagement([]byte(`{"method":"GET","path":"/v0/management/plugins/lobster-provider/nope"}`))
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil || !env.OK {
		t.Fatalf("unexpected envelope: %s", body)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}
