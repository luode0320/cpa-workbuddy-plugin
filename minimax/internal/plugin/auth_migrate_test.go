package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// migrationFixture 准备一个只实现了 host.auth.save 的宿主替身：保存时把 JSON
// 写回凭据目录，模拟宿主 saveAuthFile 的落盘行为。
func migrationFixture(t *testing.T, dir string) (*Manager, *int) {
	t.Helper()
	saves := 0
	f := &fakeCaller{responder: func(method string, data []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthSave:
			var req pluginapi.HostAuthSaveRequest
			if err := json.Unmarshal(data, &req); err != nil {
				return nil, err
			}
			saves++
			return hostOK(struct{}{}), os.WriteFile(filepath.Join(dir, req.Name), req.JSON, 0600)
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{}), nil
		default:
			return hostOK(struct{}{}), nil
		}
	}}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall(pluginabi.MethodPluginShutdown, nil) })
	return m, &saves
}

func readRecordFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return record
}

// 存量 OAuth 凭据（type 仍是旧名）必须被迁移到当前 ProviderID，
// 且令牌、id、label、region 等字段一字不动。
func TestMigrateLegacyAuthProviderRewritesTypeOnly(t *testing.T) {
	dir := t.TempDir()
	name := "minimax-oauth-legacy.json"
	path := filepath.Join(dir, name)
	original := map[string]any{
		"type":          LegacyProviderID,
		"id":            "minimax-oauth-legacy",
		"label":         "MiniMax M Plan CN",
		"access_token":  "access-value",
		"refresh_token": "refresh-value",
		"expires_at":    "2026-12-12T00:00:00Z",
		"region":        "cn",
		"key_type":      "oauth",
		"disabled":      false,
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	m, saves := migrationFixture(t, dir)
	entries := []pluginapi.HostAuthFileEntry{{Name: name, Path: path, Type: LegacyProviderID, Provider: LegacyProviderID, AuthIndex: "idx"}}
	m.migrateLegacyAuthProviders(context.Background(), entries)

	if *saves != 1 {
		t.Fatalf("auth saves = %d, want 1", *saves)
	}
	migrated := readRecordFile(t, path)
	if migrated["type"] != ProviderID {
		t.Fatalf("type = %v, want %s", migrated["type"], ProviderID)
	}
	for _, key := range []string{"id", "label", "access_token", "refresh_token", "expires_at", "region", "key_type"} {
		if migrated[key] != original[key] {
			t.Fatalf("%s = %v, want %v", key, migrated[key], original[key])
		}
	}
	if migrated["disabled"] != false {
		t.Fatalf("disabled = %v, want false", migrated["disabled"])
	}
}

// 迁移必须幂等：已是当前 ProviderID 的记录不产生任何保存动作。
func TestMigrateLegacyAuthProviderIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	name := "minimax-oauth-current.json"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, mustJSON(map[string]any{"type": ProviderID, "id": "current"}), 0600); err != nil {
		t.Fatal(err)
	}
	m, saves := migrationFixture(t, dir)
	entries := []pluginapi.HostAuthFileEntry{{Name: name, Path: path, Type: ProviderID, Provider: ProviderID}}
	m.migrateLegacyAuthProviders(context.Background(), entries)
	if *saves != 0 {
		t.Fatalf("auth saves = %d, want 0", *saves)
	}
	if readRecordFile(t, path)["type"] != ProviderID {
		t.Fatalf("type changed unexpectedly")
	}
}

// 其他插件的凭据、runtime-only 条目、无绝对路径的条目一律不得改写。
func TestMigrateLegacyAuthProviderLeavesForeignRecordsAlone(t *testing.T) {
	dir := t.TempDir()
	name := "codex-account.json"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, mustJSON(map[string]any{"type": "codex", "id": "codex-1"}), 0600); err != nil {
		t.Fatal(err)
	}
	m, saves := migrationFixture(t, dir)
	entries := []pluginapi.HostAuthFileEntry{
		{Name: name, Path: path, Type: "codex", Provider: "codex"},
		{Name: "runtime.json", Path: filepath.Join(dir, "runtime.json"), Type: LegacyProviderID, RuntimeOnly: true},
		{Name: "relative.json", Path: "relative.json", Type: LegacyProviderID},
	}
	m.migrateLegacyAuthProviders(context.Background(), entries)
	if *saves != 0 {
		t.Fatalf("auth saves = %d, want 0", *saves)
	}
	if readRecordFile(t, path)["type"] != "codex" {
		t.Fatalf("foreign record was modified")
	}
}

// 非法 JSON 的凭据不得被改写，也不能让整轮迁移中断。
func TestMigrateLegacyAuthProviderSkipsMalformedFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(bad, []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, mustJSON(map[string]any{"type": LegacyProviderID, "id": "good"}), 0600); err != nil {
		t.Fatal(err)
	}
	m, saves := migrationFixture(t, dir)
	entries := []pluginapi.HostAuthFileEntry{
		{Name: "broken.json", Path: bad, Type: LegacyProviderID},
		{Name: "good.json", Path: good, Type: LegacyProviderID},
	}
	m.migrateLegacyAuthProviders(context.Background(), entries)
	if *saves != 1 {
		t.Fatalf("auth saves = %d, want 1", *saves)
	}
	if readRecordFile(t, good)["type"] != ProviderID {
		t.Fatalf("good record was not migrated")
	}
}
