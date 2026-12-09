package main

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// The auth file prefix and the provider id are deliberately different
// concepts. A plugin-id rename (or a "-provider" suffix change) must never
// strand credentials that are already on disk, so this test pins them apart.
func TestAuthFilePrefixIsDecoupledFromProviderName(t *testing.T) {
	if authFilePrefix == providerName+"-" {
		t.Fatalf("authFilePrefix (%q) must not be derived from providerName (%q)", authFilePrefix, providerName)
	}
	if !strings.HasSuffix(authFilePrefix, "-") {
		t.Fatalf("authFilePrefix %q must end in '-' so filenames read <prefix><uid>.json", authFilePrefix)
	}
	if providerName != "lobster-provider" {
		t.Fatalf("providerName = %q, want lobster-provider", providerName)
	}
}

func TestAuthDataFileNameUsesPrefixOnce(t *testing.T) {
	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "tok"},
		Account: storedAccount{UID: "u-123", Nickname: "龙虾"},
	}
	data := toAuthData(sa)
	want := authFilePrefix + "u-123.json"
	if data.ID != want || data.FileName != want {
		t.Fatalf("filename = %q/%q, want %q", data.ID, data.FileName, want)
	}
	if data.Provider != providerName {
		t.Fatalf("provider = %q, want %q", data.Provider, providerName)
	}
	if data.Label != "龙虾" {
		t.Fatalf("label = %q, want nickname", data.Label)
	}
	// The prefix must appear exactly once; a double prefix would make the
	// host list filter and the on-disk name disagree.
	if strings.Count(data.FileName, authFilePrefix) != 1 {
		t.Fatalf("filename %q contains the prefix more than once", data.FileName)
	}
}

func TestIsLobsterAuthEntryAcceptsPrefixWithoutType(t *testing.T) {
	legacy := pluginapi.HostAuthFileEntry{Name: authFilePrefix + "abc.json"}
	if !isLobsterAuthEntry(legacy) {
		t.Fatal("entry with only the filename prefix must be accepted")
	}
	foreign := pluginapi.HostAuthFileEntry{Name: "workbuddy-abc.json", Type: "workbuddy-provider", Provider: "workbuddy-provider"}
	if isLobsterAuthEntry(foreign) {
		t.Fatal("foreign entry must be rejected")
	}
	typed := pluginapi.HostAuthFileEntry{Name: "whatever.json", Type: providerName}
	if !isLobsterAuthEntry(typed) {
		t.Fatal("entry carrying the provider type must be accepted")
	}
}

func TestDeriveUIDDoesNotCarryFilePrefix(t *testing.T) {
	uid := deriveUID("some-access-token")
	if strings.HasPrefix(uid, authFilePrefix) {
		t.Fatalf("deriveUID(%q) = %q embeds the file prefix; toAuthData would double it", "some-access-token", uid)
	}
	if !strings.HasPrefix(uid, "anon-") || len(uid) != len("anon-")+16 {
		t.Fatalf("deriveUID shape = %q, want anon-<16 hex>", uid)
	}
}
