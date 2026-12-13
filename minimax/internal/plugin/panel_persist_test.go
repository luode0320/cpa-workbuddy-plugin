// panel_persist_test.go 覆盖面板快照按宿主账号清单过滤的写盘语义。
//
// 2026-12-13 生产取证：sidecar 曾残留 1 个宿主早已不存在的孤儿键，
// 根因是面板写盘路径以 nil 表示「不剔除」，把已删除账号的旧条目写回磁盘。
package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// readSnapshotFile 读取落盘的 sidecar 内容。
//
// [参数] t：测试上下文；base：临时根目录。
// [返回] 落盘快照。
func readSnapshotFile(t *testing.T, base string) panelSnapshotFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(base, "data", defaultPanelSnapshotName))
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var file panelSnapshotFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	return file
}

// TestPersistPanelSnapshotForLiveDropsOrphan 验证按 live 集合落盘时，
// 宿主已不存在的孤儿键会被剔除，仍在宿主里的账号则保留。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestPersistPanelSnapshotForLiveDropsOrphan(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	// 1. 先落一份含两个键的快照：idx-live 仍在宿主清单里，idx-orphan 已不在。
	seed := panelSnapshotFile{
		Version:   panelSnapshotVersion,
		UpdatedAt: "2026-12-13T10:00:00Z",
		Accounts: map[string]panelSnapshotEntry{
			"idx-live":   {Quota: &quotaSnapshot{Credit: "100", FetchedAt: "2026-12-13T10:00:00Z"}},
			"idx-orphan": {Quota: &quotaSnapshot{Credit: "999", FetchedAt: "2026-12-13T10:00:00Z"}},
		},
	}
	raw, _ := json.MarshalIndent(seed, "", "  ")
	if err := os.WriteFile(filepath.Join(base, "data", defaultPanelSnapshotName), raw, 0o644); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// 2. 宿主清单里只有 idx-live。
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: []pluginapi.HostAuthFileEntry{
				{AuthIndex: "idx-live", ID: "minimax-oauth-live", Name: "minimax-oauth-live.json", Provider: ProviderID, Type: ProviderID},
			}}), nil
		}
		return hostOK(map[string]any{}), nil
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })

	m.persistPanelSnapshotForLive()

	// 3. 落盘结果里孤儿键必须消失，live 键必须保留。
	file := readSnapshotFile(t, base)
	if _, ok := file.Accounts["idx-orphan"]; ok {
		t.Fatal("orphan key must be dropped from snapshot")
	}
	if _, ok := file.Accounts["idx-live"]; !ok {
		t.Fatal("live key must be kept in snapshot")
	}
}

// TestPersistPanelSnapshotForLiveSkipsWhenListFails 验证读不到账号清单时
// 跳过落盘：宁可本次不写，也不退回无过滤写入把孤儿键写回。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestPersistPanelSnapshotForLiveSkipsWhenListFails(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	// 1. 造一份含孤儿键的既有快照。
	seed := panelSnapshotFile{
		Version:   panelSnapshotVersion,
		UpdatedAt: "2026-12-13T10:00:00Z",
		Accounts: map[string]panelSnapshotEntry{
			"idx-orphan": {Quota: &quotaSnapshot{Credit: "999", FetchedAt: "2026-12-13T10:00:00Z"}},
		},
	}
	raw, _ := json.MarshalIndent(seed, "", "  ")
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// 2. 宿主账号清单返回错误。
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostAuthList {
			return hostErr("auth_list_failed", "simulated failure"), nil
		}
		return hostOK(map[string]any{}), nil
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })

	m.persistPanelSnapshotForLive()

	// 3. 快照内容必须保持原样，不得被无过滤写入改写。
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var file panelSnapshotFile
	if err := json.Unmarshal(after, &file); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if _, ok := file.Accounts["idx-orphan"]; !ok {
		t.Fatal("snapshot must not be rewritten when account list is unavailable")
	}
}
