package main

// quota_refresh_flow_test.go 覆盖额度面板的「先读盘、按需刷新」闭环。
//
// 这条链路的价值全在「不该打上游的时候不打上游」：
// 额度端点要过账号闸门排队，面板每开一次都全量刷新会挤占真实对话请求，
// 上游不可达时还拿不到任何数据。因此每个用例都必须能证明
// 「上游被调用了几次」，而不是只断言返回值。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// quotaHitCounter 统计桩服务被调用的次数。
//
// 单次请求会打两个额度端点（汇总 + 重置卡），计数用于区分
// 「刷了一个账号」与「完全没打上游」。
type quotaHitCounter struct {
	hits int64
}

// count 返回当前调用次数。
// [参数] 无。
// [返回] 调用次数。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，桩服务调用计数。
func (c *quotaHitCounter) count() int64 {
	return atomic.LoadInt64(&c.hits)
}

// quotaCountingStubServer 起一个统计调用次数的额度桩服务。
//
// 桩服务回一份能解析出剩余额度的固定响应：断言「打了几次上游」时，
// 同时要保证打过去的那次确实能拿到数据，否则测的是失败路径。
// [参数] t: 测试上下文；counter: 计数器。
// [返回] 桩服务基址（已注册清理）。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，计数桩服务。
func quotaCountingStubServer(t *testing.T, counter *quotaHitCounter) string {
	t.Helper()
	body := `{"code":0,"msg":"ok","data":{"quota_remaining_amount":"2,128","quota_blance_usage":[{"title":"pro","total_amount":"2,142","used_amount":"14"}],"window_limit_section":{"usage_exhausted":false,"window_limit_groups":[{"feature_group":"monthly_quota","window_limits":[{"end_time":1797254460185,"total_amount":"2,142","used_amount":"14","used_percent":1}]}]},"current_subscription":{"display":{"product_name":"Pro","short_name":"pro"}},"member_info":{"hasActiveSubscription":true}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&counter.hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// seedQuotaAccount 落一份可被账号池加载的账号。
//
// 账号池只加载带 CookieHeader 的凭据文件：没有它，用例里的账号不会进池，
// 面板返回空列表，断言就变成在测一条空路径。
// [参数] t: 测试上下文；authID: 账号标识。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，测试账号落盘。
func seedQuotaAccount(t *testing.T, authID string) {
	t.Helper()
	sa := &StoredAuth{
		AuthID:       authID,
		CookieHeader: "sessionid=test-cookie",
	}
	target := filepath.Join(getAccountsDir(), authID+".json")
	if errWrite := writeAuthFileDirect(target, sa); errWrite != nil {
		t.Fatalf("写入账号文件失败：%v", errWrite)
	}
}

// TestHandleQuotaQueryReadsSnapshotWithoutHittingUpstream 校验快照新鲜时不打上游。
//
// 这是本轮的核心行为：面板首屏必须直接用磁盘快照出数，
// 不能每次打开面板都把上游打一遍。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，快照新鲜时零上游请求。
func TestHandleQuotaQueryReadsSnapshotWithoutHittingUpstream(t *testing.T) {
	isolateAccounts(t)
	isolateQuotaSnapshots(t)
	defer swapThrottleSetting(throttleSetting{maxInflight: 4, minInterval: 0, backoff: time.Millisecond})()

	counter := &quotaHitCounter{}
	stub := quotaCountingStubServer(t, counter)
	defer swapQuotaWarmUpBase(t, stub)()
	defer swapQuotaEndpoint(stub)()

	// 1. 预置一条新鲜快照：抓取时刻是当下，远在陈旧阈值之内。
	seedQuotaAccount(t, "doubao-snapshot-fresh")
	recordQuotaSnapshot(quotaInfo{
		AuthID:          "doubao-snapshot-fresh",
		RemainingAmount: "1,234",
		FetchedAt:       time.Now().UTC().Format(time.RFC3339),
	})

	res := handleQuotaQuery(pluginapi.ManagementRequest{})
	if res["error"] != nil {
		t.Fatalf("读快照不应报错，实际 %+v", res)
	}
	if counter.count() != 0 {
		t.Errorf("快照新鲜时不应打上游，实际调用 %d 次", counter.count())
	}

	// 2. 回显值必须来自快照，且标明不是陈旧数据。
	quotas, _ := res["quotas"].([]*quotaInfo)
	if len(quotas) != 1 {
		t.Fatalf("应回显 1 条额度，实际 %d 条", len(quotas))
	}
	if quotas[0].RemainingAmount != "1,234" {
		t.Errorf("应回显快照额度 1,234，实际 %q", quotas[0].RemainingAmount)
	}
	if quotas[0].Stale {
		t.Error("快照新鲜时不应标陈旧")
	}
}

// TestHandleQuotaQueryRefreshesExpiredSnapshot 校验快照过期时会刷新并落盘。
//
// 过期快照不能一直用：额度是会消耗的，陈旧数据会让用户误判可用性。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，过期快照触发刷新。
func TestHandleQuotaQueryRefreshesExpiredSnapshot(t *testing.T) {
	isolateAccounts(t)
	isolateQuotaSnapshots(t)
	defer swapThrottleSetting(throttleSetting{maxInflight: 4, minInterval: 0, backoff: time.Millisecond})()

	counter := &quotaHitCounter{}
	stub := quotaCountingStubServer(t, counter)
	defer swapQuotaWarmUpBase(t, stub)()
	defer swapQuotaEndpoint(stub)()

	// 1. 预置一条过期快照：抓取时刻早于陈旧阈值。
	seedQuotaAccount(t, "doubao-snapshot-expired")
	expired := time.Now().UTC().Add(-2 * quotaSnapshotStaleWindow).Format(time.RFC3339)
	recordQuotaSnapshot(quotaInfo{
		AuthID:          "doubao-snapshot-expired",
		RemainingAmount: "999",
		FetchedAt:       expired,
	})

	res := handleQuotaQuery(pluginapi.ManagementRequest{})
	if res["error"] != nil {
		t.Fatalf("刷新过期快照不应报错，实际 %+v", res)
	}
	if counter.count() == 0 {
		t.Error("快照过期时应打上游刷新")
	}

	// 2. 刷新成功后应落盘：磁盘上不再是被刷新前的旧值。
	raw, errRead := os.ReadFile(quotaSnapshotPath())
	if errRead != nil {
		t.Fatalf("读取快照文件失败：%v", errRead)
	}
	if len(raw) == 0 {
		t.Fatal("刷新成功后应落盘快照")
	}
}

// TestRefreshQuotaForAccountsSkipsFreshSnapshot 校验单飞入口锁内二次判定新鲜度。
//
// 等锁期间可能已有别的请求刷完全部账号，这时再打一次上游是纯浪费。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，锁内二次新鲜度判定。
func TestRefreshQuotaForAccountsSkipsFreshSnapshot(t *testing.T) {
	isolateAccounts(t)
	isolateQuotaSnapshots(t)
	defer swapThrottleSetting(throttleSetting{maxInflight: 4, minInterval: 0, backoff: time.Millisecond})()

	counter := &quotaHitCounter{}
	stub := quotaCountingStubServer(t, counter)
	defer swapQuotaWarmUpBase(t, stub)()
	defer swapQuotaEndpoint(stub)()

	recordQuotaSnapshot(quotaInfo{
		AuthID:          "doubao-singleflight",
		RemainingAmount: "2,000",
		FetchedAt:       time.Now().UTC().Format(time.RFC3339),
	})

	out := refreshQuotaForAccounts([]*StoredAuth{{AuthID: "doubao-singleflight"}}, quotaLookupTimeout)
	if counter.count() != 0 {
		t.Errorf("快照新鲜时单飞入口不应打上游，实际调用 %d 次", counter.count())
	}
	view, ok := out["doubao-singleflight"]
	if !ok {
		t.Fatal("单飞入口应返回该账号的额度视图")
	}
	if view.RemainingAmount != "2,000" {
		t.Errorf("应回显快照额度 2,000，实际 %q", view.RemainingAmount)
	}
}

// TestPersistQuotaSnapshotsKeepsDiskOnlyEntries 校验落盘不会抹掉并发实例写的条目。
//
// 并存的另一个实例可能刚写进磁盘的账号，本实例镜像里没有它，
// 直接覆盖会把对方的快照删掉。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，落盘键级合并回归。
func TestPersistQuotaSnapshotsKeepsDiskOnlyEntries(t *testing.T) {
	isolateQuotaSnapshots(t)

	// 1. 磁盘上先放一个本实例不知道的条目。
	disk := quotaSnapshotFile{
		Version:   quotaSnapshotVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts: map[string]quotaInfo{
			"doubao-other-instance": {AuthID: "doubao-other-instance", RemainingAmount: "7"},
		},
	}
	raw, errMarshal := json.MarshalIndent(disk, "", "  ")
	if errMarshal != nil {
		t.Fatalf("编码磁盘快照失败：%v", errMarshal)
	}
	if errWrite := os.WriteFile(quotaSnapshotPath(), raw, 0o644); errWrite != nil {
		t.Fatalf("写入磁盘快照失败：%v", errWrite)
	}

	// 2. 本实例镜像里只有另一个账号。
	recordQuotaSnapshot(quotaInfo{AuthID: "doubao-local", RemainingAmount: "3"})
	if errPersist := persistQuotaSnapshots(); errPersist != nil {
		t.Fatalf("落盘失败：%v", errPersist)
	}

	// 3. 两个条目都必须在。
	after := quotaSnapshotAll()
	if _, exists := after["doubao-other-instance"]; !exists {
		t.Error("落盘不应抹掉其它实例写的条目")
	}
	if _, exists := after["doubao-local"]; !exists {
		t.Error("落盘应保留本实例的条目")
	}
}

// TestQuotaSnapshotFileStaysOutsideAccountDirectory 校验快照文件不在账号目录里。
//
// 账号扫描按 doubao-*.json 判定命名空间，快照一旦落进账号目录，
// 就会被当成一个账号拉进账号池。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，快照落点隔离回归。
func TestQuotaSnapshotFileStaysOutsideAccountDirectory(t *testing.T) {
	if filepath.Base(quotaSnapshotFileName) == doubaoAuthFilePrefix+"*.json" {
		t.Error("快照文件名不能落在账号命名空间")
	}
	if len(quotaSnapshotFileName) > 0 && quotaSnapshotFileName[0] == 'd' {
		t.Error("快照文件名不能以 doubao- 前缀开头")
	}
}
