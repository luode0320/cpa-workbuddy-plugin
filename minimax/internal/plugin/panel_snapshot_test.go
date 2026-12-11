package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// withTempPanelSnapshotDir 把 sidecar 指向临时目录，避免测试写到真实安装根目录。
// [参数] t：测试上下文。
// [返回] 临时根目录。
func withTempPanelSnapshotDir(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	// 1. 造一个含 plugins 与 data 子目录的结构，让根目录推导成功。
	if err := os.MkdirAll(filepath.Join(base, "plugins"), 0o755); err != nil {
		t.Fatalf("mkdir plugins: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(base, "data"), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(base); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(orig)
		resetPanelCacheForTest()
	})
	return base
}

// setPanelCacheForTest 写入一条内存快照记录，供测试构造场景。
// [参数] authIndex：账号索引；quota：额度快照；test：探活结果。
// [返回] 无。
func setPanelCacheForTest(authIndex string, quota *quotaSnapshot, test *testResult) {
	panelCache.mu.Lock()
	defer panelCache.mu.Unlock()
	if quota != nil {
		panelCache.quota[authIndex] = quota
	}
	if test != nil {
		panelCache.test[authIndex] = test
	}
}

// getPanelCacheForTest 读取一条内存快照记录，供测试断言。
// [参数] authIndex：账号索引。
// [返回] 额度快照与探活结果。
func getPanelCacheForTest(authIndex string) (*quotaSnapshot, *testResult) {
	panelCache.mu.Lock()
	defer panelCache.mu.Unlock()
	return panelCache.quota[authIndex], panelCache.test[authIndex]
}

// TestPanelSnapshotRoundTrip 验证额度与探活结果落盘后能重新载入内存镜像。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，锁定面板数据持久化往返。
func TestPanelSnapshotRoundTrip(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "1200", FetchedAt: "2026-12-11T12:00:00Z"}, &testResult{OK: true, At: "2026-12-11T12:00:00Z"})
	if err := persistPanelSnapshot(nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	// 1. 落盘文件应含版本与账号数据。
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var file panelSnapshotFile
	if json.Unmarshal(raw, &file) != nil || file.Version != panelSnapshotVersion {
		t.Fatalf("snapshot file invalid: %s", raw)
	}
	// 2. 落盘后目录里不应残留临时文件。
	entries, err := os.ReadDir(filepath.Join(base, "data"))
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("落盘后残留临时文件 %s", e.Name())
		}
	}
	// 3. 清空内存后重新载入，额度与探活都应恢复。
	resetPanelCacheForTest()
	ensurePanelCacheLoaded()
	quota, testResult := getPanelCacheForTest("idx-a")
	if quota == nil || quota.Credit != "1200" {
		t.Fatalf("quota not restored: %+v", quota)
	}
	if testResult == nil || !testResult.OK {
		t.Fatalf("test result not restored: %+v", testResult)
	}
}

// TestPanelSnapshotMergeKeepsDiskOnlyAccounts 验证落盘按账号键合并，不抹掉他实例写入的账号。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，锁定多实例并存时的合并语义。
func TestPanelSnapshotMergeKeepsDiskOnlyAccounts(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	// 1. 造一份磁盘快照，含本实例内存里没有的账号 B。
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	disk := panelSnapshotFile{
		Version:   panelSnapshotVersion,
		UpdatedAt: "2026-12-11T12:00:00Z",
		Accounts: map[string]panelSnapshotEntry{
			"idx-b": {Quota: &quotaSnapshot{Credit: "999", FetchedAt: "2026-12-11T12:00:00Z"}},
		},
	}
	raw, _ := json.MarshalIndent(disk, "", "  ")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write disk snapshot: %v", err)
	}
	// 2. 内存里只有 A，落盘后 B 必须仍在。
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "100", FetchedAt: "2026-12-11T12:00:00Z"}, nil)
	if err := persistPanelSnapshot(nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	resetPanelCacheForTest()
	ensurePanelCacheLoaded()
	quotaA, _ := getPanelCacheForTest("idx-a")
	quotaB, _ := getPanelCacheForTest("idx-b")
	if quotaA == nil || quotaA.Credit != "100" {
		t.Fatalf("A missing: %+v", quotaA)
	}
	if quotaB == nil || quotaB.Credit != "999" {
		t.Fatalf("disk-only B was wiped: %+v", quotaB)
	}
}

// TestPanelSnapshotMergeKeepsNewerFetchTime 验证合并按取回时刻取新者：
// 旧实例用旧数据写盘不得覆盖新实例刚取回的数据。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，锁定退役实例不得覆盖新数据的语义。
func TestPanelSnapshotMergeKeepsNewerFetchTime(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	// 1. 磁盘上是新实例刚取回的数据。
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	disk := panelSnapshotFile{
		Version:   panelSnapshotVersion,
		UpdatedAt: "2026-12-12T01:00:00Z",
		Accounts: map[string]panelSnapshotEntry{
			"idx-a": {Quota: &quotaSnapshot{Credit: "new", FetchedAt: "2026-12-12T01:00:00Z"}},
		},
	}
	raw, _ := json.MarshalIndent(disk, "", "  ")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write disk snapshot: %v", err)
	}
	// 2. 内存里是旧实例的旧数据，落盘后必须保留磁盘上的新值。
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "old", FetchedAt: "2026-12-12T00:00:00Z"}, nil)
	if err := persistPanelSnapshot(nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	resetPanelCacheForTest()
	ensurePanelCacheLoaded()
	quota, _ := getPanelCacheForTest("idx-a")
	if quota == nil || quota.Credit != "new" {
		t.Fatalf("stale data overwrote the newer one: %+v", quota)
	}
}

// TestDeletePanelSnapshotEntry 验证删除账号时从落盘快照移除该条目，不残留旧数据。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，锁定删除场景不走键级合并。
func TestDeletePanelSnapshotEntry(t *testing.T) {
	_ = withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "100", FetchedAt: "2026-12-11T12:00:00Z"}, nil)
	setPanelCacheForTest("idx-b", &quotaSnapshot{Credit: "200", FetchedAt: "2026-12-11T12:00:00Z"}, nil)
	if err := persistPanelSnapshot(nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	if err := deletePanelSnapshotEntry("idx-a"); err != nil {
		t.Fatalf("delete entry: %v", err)
	}
	resetPanelCacheForTest()
	ensurePanelCacheLoaded()
	quotaA, _ := getPanelCacheForTest("idx-a")
	quotaB, _ := getPanelCacheForTest("idx-b")
	if quotaA != nil {
		t.Fatalf("deleted account A still present in snapshot: %+v", quotaA)
	}
	if quotaB == nil || quotaB.Credit != "200" {
		t.Fatalf("B should survive deletion: %+v", quotaB)
	}
}

// TestPanelSnapshotCorruptFileTreatedAsEmpty 验证损坏的快照文件按空处理，不 panic。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，锁定坏文件容错。
func TestPanelSnapshotCorruptFileTreatedAsEmpty(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	if err := os.WriteFile(path, []byte("not-json"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	ensurePanelCacheLoaded()
	quota, _ := getPanelCacheForTest("idx-a")
	if quota != nil {
		t.Fatalf("corrupt file should load as empty, got %+v", quota)
	}
}

// TestBuildDashboardReadsQuotaFromDisk 验证打开面板直接读持久化数据：
// 磁盘已有快照时，buildDashboard 返回的账号额度必须来自磁盘而非空。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 01:20:00；改动原因：新增，锁定「打开面板读盘」这条核心路径。
func TestBuildDashboardReadsQuotaFromDisk(t *testing.T) {
	base := withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	m, dir := panelFixture(t)
	_ = dir
	// 1. 先从磁盘写入一条快照：只认宿主真实存在的账号索引。
	entries, err := m.minimaxAuthEntries(context.Background())
	if err != nil {
		t.Fatalf("list auth entries: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("panel fixture produced no auth entry")
	}
	authIndex := entries[0].AuthIndex
	setPanelCacheForTest(authIndex, &quotaSnapshot{Credit: "4242", FetchedAt: "2026-12-12T01:00:00Z"}, nil)
	if err := persistPanelSnapshot(nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
	// 2. 清空内存镜像后打开面板，额度必须仍能从磁盘读到。
	resetPanelCacheForTest()
	dashboard := m.buildDashboard()
	if dashboard.Total == 0 {
		t.Fatal("dashboard has no account")
	}
	found := false
	for _, account := range dashboard.Accounts {
		if account.AuthIndex != authIndex {
			continue
		}
		found = true
		if account.Quota == nil {
			t.Fatalf("quota not read from disk: %+v", account)
		}
		if account.Quota.Credit != "4242" {
			t.Fatalf("quota credit = %q, want the persisted value 4242", account.Quota.Credit)
		}
	}
	if !found {
		t.Fatalf("account %s not present in dashboard", authIndex)
	}
	// 3. 落盘文件应确实存在于 sidecar 路径。
	path := filepath.Join(base, "data", defaultPanelSnapshotName)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("sidecar not written: %v", err)
	}
}
