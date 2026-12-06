// management_test.go pins the wire contract of the registration payload and the
// management route table. Both are decoded by the host, not by us, so a rename
// here is a silent production regression rather than a compile error.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRegistrationCapabilitiesWireTags guards the JSON tag the host decodes.
//
// A previous revision declared this field as `Management bool `json:"management"``.
// The host only looks at "management_api", so the flag was silently dropped and
// every management route plus the panel resource returned 404 while the plugin
// itself reported registered=true and worked fine as a model provider.
// Asserting the serialized key turns that class of typo into a test failure.
func TestRegistrationCapabilitiesWireTags(t *testing.T) {
	raw, err := json.Marshal(pluginRegistration())
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"management_api":true`) {
		t.Fatalf("registration payload must set management_api, got: %s", body)
	}
	if strings.Contains(body, `"management":`) {
		t.Fatalf("registration payload must not emit a bare management key, got: %s", body)
	}
	if !strings.Contains(body, `"quota_provider":true`) {
		t.Fatalf("registration payload must set quota_provider, got: %s", body)
	}
}

// TestManagementRegistrationRoutes checks the panel resource and the JSON routes
// the host is told to mount. Route paths carry the host-injected base path, so
// the assertion matches on the suffix to stay independent of the mount point.
func TestManagementRegistrationRoutes(t *testing.T) {
	reg := managementRegistration()

	hasPanel := false
	for _, r := range reg.Resources {
		if r.Path == "/panel" {
			hasPanel = true
			if r.Menu == "" {
				t.Error("/panel resource needs a menu label or the host hides the entry")
			}
		}
	}
	if !hasPanel {
		t.Error("registration must declare the /panel resource")
	}
	if len(reg.Resources) != 1 {
		t.Errorf("expected exactly one panel resource, got %d", len(reg.Resources))
	}

	wantSuffix := []string{
		// /quota itself is deliberately absent: the host registers
		// GET/POST/DELETE /v0/management/plugins/:id/quota before plugin routes,
		// so declaring it here only produced dead routes. The plugin exposes
		// /quota/overview for the aggregate view instead.
		"/accounts", "/quota/overview", "/usage", "/models", "/status",
		"/refresh", "/plan", "/import", "/test-active", "/reset-usage",
	}
	declared := make(map[string]bool, len(reg.Routes))
	for _, r := range reg.Routes {
		declared[r.Path] = true
	}
	if len(reg.Routes) != len(wantSuffix) {
		t.Errorf("route count changed: want %d, got %d", len(wantSuffix), len(reg.Routes))
	}
	for _, suffix := range wantSuffix {
		found := false
		for path := range declared {
			if strings.HasSuffix(path, suffix) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing management route ending in %s", suffix)
		}
	}
}

// TestManagementBasePathIsHostInjected ensures the dispatch prefix comes from the
// host rather than a hardcoded literal, so custom mounts keep working, and that
// an empty injected value never blanks the cached prefix.
func TestManagementBasePathIsHostInjected(t *testing.T) {
	original := loadedManagementBasePath()
	t.Cleanup(func() { setManagementBasePath(original) })

	setManagementBasePath("/custom/management")
	if got := loadedManagementBasePath(); got != "/custom/management" {
		t.Fatalf("base path not applied: %s", got)
	}

	setManagementBasePath("")
	if got := loadedManagementBasePath(); got != "/custom/management" {
		t.Fatalf("empty base path must be ignored, got %s", got)
	}
}
