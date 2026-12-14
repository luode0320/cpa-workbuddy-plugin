package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// 配额快照持久化的测试夹具与判据。

// isolateQuotaSnapshotPath 把快照落点指向临时目录并返回还原函数。
func isolateQuotaSnapshotPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, quotaSnapshotFileName)
	prev := quotaSnapshotPathOverride
	quotaSnapshotPathOverride = path
	resetQuotaSnapshotForTest()
	t.Cleanup(func() {
		quotaSnapshotPathOverride = prev
		resetQuotaSnapshotForTest()
	})
	return path
}

// TestQuotaSnapshotFileNameAvoidsCredentialScan 验证落点文件名不会被宿主当成凭据。
func TestQuotaSnapshotFileNameAvoidsCredentialScan(t *testing.T) {
	name := quotaSnapshotFileName
	if strings.HasPrefix(name, authFilePrefix) {
		t.Errorf("snapshot name %q must not start with %q", name, authFilePrefix)
	}
	if strings.HasSuffix(strings.ToLower(name), ".json") {
		t.Errorf("snapshot name %q must not end with .json", name)
	}
	if !strings.HasPrefix(name, ".") {
		t.Errorf("snapshot name %q should be a dotfile so listings stay tidy", name)
	}
}

// TestQuotaSnapshotRoundTrip 验证快照写入后能被读回。
func TestQuotaSnapshotRoundTrip(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	snapshot := &quotaSnapshot{
		Enabled:       true,
		PeriodHours:   24,
		NextResetTime: "2026-12-14 08:00:00",
		Models: []quotaPool{
			{Name: "pool-a", Total: 100, Used: 20, Remaining: 80},
		},
		FetchedAt: time.Now().UTC(),
	}
	recordQuotaSnapshot("auth-1", snapshot)
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	resetQuotaSnapshotForTest()
	entry, ok := quotaSnapshotLookup("auth-1")
	if !ok {
		t.Fatal("snapshot entry is missing after reload")
	}
	if !entry.Enabled || entry.PeriodHours != 24 {
		t.Errorf("entry = %+v, want enabled with 24h period", entry)
	}
	if len(entry.Pools) != 1 || entry.Pools[0].Remaining != 80 {
		t.Errorf("pools = %+v, want one pool with 80 remaining", entry.Pools)
	}
}

// TestQuotaSnapshotPersistsWithRestrictedPermission 验证落盘权限与文件名。
func TestQuotaSnapshotPersistsWithRestrictedPermission(t *testing.T) {
	path := isolateQuotaSnapshotPath(t)
	recordQuotaSnapshot("auth-1", &quotaSnapshot{Enabled: true, FetchedAt: time.Now().UTC()})
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Windows 不实现 POSIX 权限位，这里只确认文件确实落盘。
		if !info.Mode().IsRegular() {
			t.Errorf("snapshot mode = %v, want a regular file", info.Mode())
		}
		return
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("snapshot perm = %o, want 600", perm)
	}
}

// TestQuotaSnapshotMergesOnPersist 验证写盘按键级合并，不抹掉其它实例写入的账号。
func TestQuotaSnapshotMergesOnPersist(t *testing.T) {
	path := isolateQuotaSnapshotPath(t)
	// 1. 先写一个「另一个实例」的账号条目。
	foreign := quotaSnapshotFile{
		Version:  quotaSnapshotVersion,
		Accounts: map[string]quotaSnapshotEntry{"foreign": {Enabled: true}},
	}
	raw, err := json.Marshal(foreign)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write foreign snapshot: %v", err)
	}
	// 2. 本实例只记自己的账号，然后落盘。
	resetQuotaSnapshotForTest()
	recordQuotaSnapshot("mine", &quotaSnapshot{Enabled: true, FetchedAt: time.Now().UTC()})
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	// 3. 两个账号都必须还在。
	var disk quotaSnapshotFile
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if err := json.Unmarshal(content, &disk); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if _, ok := disk.Accounts["foreign"]; !ok {
		t.Errorf("foreign account was dropped: %+v", disk.Accounts)
	}
	if _, ok := disk.Accounts["mine"]; !ok {
		t.Errorf("own account is missing: %+v", disk.Accounts)
	}
}

// TestQuotaSnapshotIgnoresCorruptFile 验证损坏的快照按空快照处理。
func TestQuotaSnapshotIgnoresCorruptFile(t *testing.T) {
	path := isolateQuotaSnapshotPath(t)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt snapshot: %v", err)
	}
	if _, ok := quotaSnapshotLookup("auth-1"); ok {
		t.Error("corrupt snapshot must not yield entries")
	}
}

// TestQuotaSnapshotIgnoresUnknownVersion 验证版本不认识的快照按空快照处理。
func TestQuotaSnapshotIgnoresUnknownVersion(t *testing.T) {
	path := isolateQuotaSnapshotPath(t)
	raw, err := json.Marshal(quotaSnapshotFile{Version: quotaSnapshotVersion + 99,
		Accounts: map[string]quotaSnapshotEntry{"auth-1": {Enabled: true}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	if _, ok := quotaSnapshotLookup("auth-1"); ok {
		t.Error("unknown version snapshot must not yield entries")
	}
}

// TestFillQuotaFromSnapshotDoesNotCallUpstream 验证面板进入只读快照，不回源。
func TestFillQuotaFromSnapshotDoesNotCallUpstream(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	recordQuotaSnapshot("auth-1", &quotaSnapshot{
		Enabled:       true,
		PeriodHours:   24,
		NextResetTime: "2026-12-14 08:00:00",
		Models:        []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}},
		FetchedAt:     time.Now().UTC(),
	})
	row := accountRow{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"}
	// 凭据为 nil：一旦走了回源路径就会因凭据缺失而报错，不会静默成功。
	fillQuotaFromSnapshot(&row)
	if !row.Stale {
		t.Error("Stale = false, want true for snapshot-sourced quota")
	}
	if len(row.Models) != 1 {
		t.Fatalf("models = %+v, want one pool", row.Models)
	}
	if row.QuotaRemaining == nil || *row.QuotaRemaining != 80 {
		t.Errorf("QuotaRemaining = %v, want 80", row.QuotaRemaining)
	}
	if row.QuotaAmount != 100 || row.QuotaUsed != 20 {
		t.Errorf("amount/used = %v/%v, want 100/20", row.QuotaAmount, row.QuotaUsed)
	}
	if row.QuotaFetchedAt == "" {
		t.Error("QuotaFetchedAt is empty, want the snapshot timestamp")
	}
}

// TestFillQuotaFromSnapshotWithoutSnapshotKeepsAccountUsable 验证无快照时不回源。
//
// 关键判据：账号状态不被改写。
func TestFillQuotaFromSnapshotWithoutSnapshotKeepsAccountUsable(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	row := accountRow{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"}
	fillQuotaFromSnapshot(&row)
	if row.Stale {
		t.Error("Stale = true, want false when there is no snapshot")
	}
	if row.Status != "ok" {
		t.Errorf("Status = %q, want the account status to stay untouched", row.Status)
	}
	if !row.QuotaSnapshotMissing {
		t.Error("QuotaSnapshotMissing = false, want true")
	}
	if row.QuotaRemaining != nil {
		t.Errorf("QuotaRemaining = %v, want nil for an unknown balance", row.QuotaRemaining)
	}
}

// TestFillQuotaFromSnapshotKeepsZeroBalanceKnown 验证耗尽额度是已知的 0，不是未知。
func TestFillQuotaFromSnapshotKeepsZeroBalanceKnown(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	recordQuotaSnapshot("auth-1", &quotaSnapshot{
		Enabled:   true,
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 100, Remaining: 0}},
		FetchedAt: time.Now().UTC(),
	})
	row := accountRow{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"}
	fillQuotaFromSnapshot(&row)
	if row.QuotaRemaining == nil {
		t.Fatal("QuotaRemaining = nil, want a known zero balance")
	}
	if *row.QuotaRemaining != 0 {
		t.Errorf("QuotaRemaining = %v, want 0", *row.QuotaRemaining)
	}
}

// TestPersistQuotaSnapshotKeepsDiskOnlyAccount 验证只存在于磁盘的账号条目不会被抹掉。
//
// 判据：写盘前必须与磁盘做键级合并，否则另一个实例在本进程载入快照之后
// 写进去的账号会在本实例下一次落盘时消失。
func TestPersistQuotaSnapshotKeepsDiskOnlyAccount(t *testing.T) {
	path := isolateQuotaSnapshotPath(t)
	// 1. 先让本进程把磁盘快照载入内存镜像。
	recordQuotaSnapshot("mine", &quotaSnapshot{Enabled: true, FetchedAt: time.Now().UTC()})
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	// 2. 模拟另一个实例在本进程载入之后写进磁盘的账号条目。
	foreign := quotaSnapshotFile{
		Version:  quotaSnapshotVersion,
		Accounts: map[string]quotaSnapshotEntry{"disk-only": {Enabled: true, PeriodHours: 12}},
	}
	raw, err := json.Marshal(foreign)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write disk snapshot: %v", err)
	}
	// 3. 本实例落盘时必须把它合并进来。
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	var disk quotaSnapshotFile
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if err := json.Unmarshal(content, &disk); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	entry, ok := disk.Accounts["disk-only"]
	if !ok {
		t.Fatalf("disk-only account was dropped: %+v", disk.Accounts)
	}
	if !entry.Enabled || entry.PeriodHours != 12 {
		t.Errorf("disk-only entry = %+v, want the disk values preserved", entry)
	}
	if _, ok := disk.Accounts["mine"]; !ok {
		t.Errorf("own account is missing: %+v", disk.Accounts)
	}
}

// TestApplyQuotasReadsSnapshotWithoutUpstreamCall 验证默认路径不回源。
//
// 判据：上游地址指向一个会记录请求次数的测试服务，
// 进入面板读快照后该计数必须保持为 0。
func TestApplyQuotasReadsSnapshotWithoutUpstreamCall(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	var hits int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	t.Cleanup(resetConfigForTest)

	recordQuotaSnapshot("auth-1", &quotaSnapshot{
		Enabled:   true,
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}},
		FetchedAt: time.Now().UTC(),
	})
	rows := []accountRow{{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"}}
	creds := []*storedAuth{{}}

	applyQuotas(quotaApplyParams{Rows: rows, Creds: creds, Force: false})

	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Errorf("upstream hits = %d, want 0 when the snapshot path is used", hits)
	}
	if rows[0].QuotaRemaining == nil || *rows[0].QuotaRemaining != 80 {
		t.Errorf("QuotaRemaining = %v, want the snapshot value 80", rows[0].QuotaRemaining)
	}
}

// TestApplyQuotasRefreshCallsUpstream 验证显式刷新才回源。
//
// 判据：Force 为 true 时必须真的打到上游，且回源成功后快照被更新。
func TestApplyQuotasRefreshCallsUpstream(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	var hits int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{
			"code": 0,
			"data": map[string]any{
				"userHourly": map[string]any{
					"enabled":       true,
					"nextResetTime": "2026-12-15 08:00:00",
					"periodHours":   24,
					"usage": map[string]any{
						"pool-a": map[string]any{"total": 100, "used": 30, "remaining": 70},
					},
				},
			},
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Errorf("marshal quota body: %v", err)
			return
		}
		if _, err := w.Write(raw); err != nil {
			t.Errorf("write quota body: %v", err)
		}
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	t.Cleanup(resetConfigForTest)

	rows := []accountRow{{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"}}
	creds := []*storedAuth{{}}

	applyQuotas(quotaApplyParams{Rows: rows, Creds: creds, Force: true})

	mu.Lock()
	hitsAfter := hits
	mu.Unlock()
	if hitsAfter == 0 {
		t.Error("upstream hits = 0, want the refresh path to call upstream")
	}
	if rows[0].QuotaRemaining == nil || *rows[0].QuotaRemaining != 70 {
		t.Errorf("QuotaRemaining = %v, want the upstream value 70", rows[0].QuotaRemaining)
	}
}

// TestApplyQuotasOnlyTargetAuthIndex 验证指定单账号刷新只回源目标账号。
//
// 判据：仅目标账号打到上游并拿到新值，另一个账号只读快照且不回源。
func TestApplyQuotasOnlyTargetAuthIndex(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	var hits int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{
			"code": 0,
			"data": map[string]any{
				"userHourly": map[string]any{
					"enabled":       true,
					"nextResetTime": "2026-12-15 08:00:00",
					"periodHours":   24,
					"usage": map[string]any{
						"pool-a": map[string]any{"total": 100, "used": 30, "remaining": 70},
					},
				},
			},
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Errorf("marshal quota body: %v", err)
			return
		}
		if _, err := w.Write(raw); err != nil {
			t.Errorf("write quota body: %v", err)
		}
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	t.Cleanup(resetConfigForTest)

	recordQuotaSnapshot("auth-2", &quotaSnapshot{
		Enabled:   true,
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 45, Remaining: 55}},
		FetchedAt: time.Now().UTC(),
	})
	rows := []accountRow{
		{AuthIndex: "auth-1", Name: "deveco-1.json", Status: "ok"},
		{AuthIndex: "auth-2", Name: "deveco-2.json", Status: "ok"},
	}
	creds := []*storedAuth{{}, {}}

	applyQuotas(quotaApplyParams{Rows: rows, Creds: creds, Force: true, OnlyAuthIndex: "auth-1"})

	mu.Lock()
	hitsAfter := hits
	mu.Unlock()
	if hitsAfter != 1 {
		t.Errorf("upstream hits = %d, want 1 when only auth-1 is refreshed", hitsAfter)
	}
	if rows[0].QuotaRemaining == nil || *rows[0].QuotaRemaining != 70 {
		t.Errorf("auth-1 QuotaRemaining = %v, want the upstream value 70", rows[0].QuotaRemaining)
	}
	if rows[1].QuotaRemaining == nil || *rows[1].QuotaRemaining != 55 {
		t.Errorf("auth-2 QuotaRemaining = %v, want the snapshot value 55", rows[1].QuotaRemaining)
	}
	if !rows[1].Stale {
		t.Error("auth-2 Stale = false, want true for snapshot-sourced quota")
	}
}
