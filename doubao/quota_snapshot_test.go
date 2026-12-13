package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// isolateQuotaSnapshots 把额度快照落点指到临时目录并清空内存镜像。
//
// 快照文件不能落在仓库或生产安装根：单测写脏真实落点会污染工作区，
// 也可能在 CI 上写出无法清理的残留。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，测试隔离快照落点。
func isolateQuotaSnapshots(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	prev := quotaSnapshotPathOverride
	quotaSnapshotPathOverride = filepath.Join(dir, quotaSnapshotFileName)
	resetQuotaSnapshotsForTest()
	t.Cleanup(func() {
		quotaSnapshotPathOverride = prev
		resetQuotaSnapshotsForTest()
	})
}

// TestParseQuotaAmountHandlesThousandSeparator 校验千分位额度能正确解析。
//
// 豆包额度是带千分位的字符串（形如 "2,128"）：直接 ParseFloat 会失败，
// 求和时若把它当未知，总积分卡片会一直显示「—」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，千分位额度解析。
func TestParseQuotaAmountHandlesThousandSeparator(t *testing.T) {
	value, ok := parseQuotaAmount("2,128")
	if !ok {
		t.Fatal("带千分位的额度应能解析")
	}
	if value != 2128 {
		t.Errorf("千分位额度应解析为 2128，实际 %v", value)
	}
}

// TestParseQuotaAmountRejectsUnknownForms 校验未知形态不被当成 0。
//
// 负数、带单位文本与空串都按未知处理：把未知当 0 会让总积分少算，
// 也会被读成「额度已耗尽」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，未知额度形态拒绝。
func TestParseQuotaAmountRejectsUnknownForms(t *testing.T) {
	cases := []string{"", "  ", "-5", "abc", "100 积分"}
	for _, raw := range cases {
		if _, ok := parseQuotaAmount(raw); ok {
			t.Errorf("额度原文 %q 应按未知处理", raw)
		}
	}
}

// TestSumAvailableQuotaAggregatesKnownAmounts 校验总积分汇总口径。
//
// 只统计可解析的额度；未知不计入，合计为空时返回 nil（面板显示「—」）。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，总积分汇总口径。
func TestSumAvailableQuotaAggregatesKnownAmounts(t *testing.T) {
	summary := sumAvailableQuota([]*quotaInfo{
		{AuthID: "a", RemainingAmount: "2,128"},
		{AuthID: "b", RemainingAmount: "14"},
		{AuthID: "c", RemainingAmount: ""},
	})
	if summary.Remaining == nil {
		t.Fatal("存在已知额度时不应返回空合计")
	}
	if *summary.Remaining != 2142 {
		t.Errorf("总积分应为 2142，实际 %v", *summary.Remaining)
	}
	if summary.KnownCount != 2 {
		t.Errorf("已知账号数应为 2，实际 %d", summary.KnownCount)
	}
	if summary.UnknownCount != 1 {
		t.Errorf("未知账号数应为 1，实际 %d", summary.UnknownCount)
	}
}

// TestSumAvailableQuotaReturnsNilWhenAllUnknown 校验全部未知时不伪造 0。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，全部未知的合计口径。
func TestSumAvailableQuotaReturnsNilWhenAllUnknown(t *testing.T) {
	summary := sumAvailableQuota([]*quotaInfo{
		{AuthID: "a", RemainingAmount: ""},
		{AuthID: "b", Error: "上游不可达"},
	})
	if summary.Remaining != nil {
		t.Errorf("全部未知时合计应为 nil，实际 %v", *summary.Remaining)
	}
	if summary.UnknownCount != 2 {
		t.Errorf("未知账号数应为 2，实际 %d", summary.UnknownCount)
	}
}

// TestQuotaSnapshotRoundTripsThroughDisk 校验快照落盘后能读回。
//
// 快照是跨重启的唯一真相源：写进去读不回来等于没持久化。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，快照落盘读回。
func TestQuotaSnapshotRoundTripsThroughDisk(t *testing.T) {
	isolateQuotaSnapshots(t)

	recordQuotaSnapshot(quotaInfo{
		AuthID:          "doubao-snapshot-1",
		RemainingAmount: "2,128",
		FetchedAt:       time.Now().UTC().Format(time.RFC3339),
	})
	if err := persistQuotaSnapshots(); err != nil {
		t.Fatalf("快照落盘失败：%v", err)
	}

	if _, err := os.Stat(quotaSnapshotPath()); err != nil {
		t.Fatalf("快照文件应存在：%v", err)
	}

	// 清空内存镜像后重新载入，验证读回路径。
	resetQuotaSnapshotsForTest()
	entry, ok := quotaSnapshotOf("doubao-snapshot-1")
	if !ok {
		t.Fatal("快照读回后应能查到账号")
	}
	if entry.RemainingAmount != "2,128" {
		t.Errorf("读回的额度应为 2,128，实际 %q", entry.RemainingAmount)
	}
}

// TestQuotaSnapshotFileNameAvoidsAuthNamespace 校验快照文件名不会被当成账号。
//
// 账号扫描按 doubao-*.json 判定命名空间，快照一旦撞名就会被拉进账号池。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，快照命名空间隔离。
func TestQuotaSnapshotFileNameAvoidsAuthNamespace(t *testing.T) {
	if isDoubaoAuthFileName(quotaSnapshotFileName) {
		t.Errorf("快照文件名 %q 不应命中账号命名空间", quotaSnapshotFileName)
	}
}

// TestDegradedQuotaViewFallsBackToSnapshot 校验查询失败时回显上次快照。
//
// 上游不可达时面板必须显示上次成功的额度并标注陈旧，
// 而不是一片空白——空白会被读成「额度为零」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，失败回显快照。
func TestDegradedQuotaViewFallsBackToSnapshot(t *testing.T) {
	isolateQuotaSnapshots(t)

	fetchedAt := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)
	recordQuotaSnapshot(quotaInfo{
		AuthID:          "doubao-degraded",
		RemainingAmount: "2,128",
		FetchedAt:       fetchedAt,
	})

	view := degradedQuotaView(&StoredAuth{AuthID: "doubao-degraded"}, os.ErrDeadlineExceeded)
	if view.RemainingAmount != "2,128" {
		t.Errorf("失败时应回显上次额度，实际 %q", view.RemainingAmount)
	}
	if !view.Stale {
		t.Error("回显的快照应带 stale 标记")
	}
	if view.Error == "" {
		t.Error("回显的快照应带本次失败原因")
	}
	if view.FetchedAt != fetchedAt {
		t.Errorf("回显时应保留快照原抓取时刻，实际 %q", view.FetchedAt)
	}
}

// TestDegradedQuotaViewWithoutSnapshotKeepsFailure 校验无快照时保留纯失败视图。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，无快照时的失败视图。
func TestDegradedQuotaViewWithoutSnapshotKeepsFailure(t *testing.T) {
	isolateQuotaSnapshots(t)

	view := degradedQuotaView(&StoredAuth{AuthID: "doubao-no-snapshot"}, os.ErrDeadlineExceeded)
	if view.RemainingAmount != "" {
		t.Errorf("无快照时不应有额度值，实际 %q", view.RemainingAmount)
	}
	if view.Stale {
		t.Error("无快照时不应标 stale")
	}
	if view.Error == "" {
		t.Error("无快照时仍应带失败原因")
	}
}

// TestCorruptedSnapshotDegradesToEmpty 校验损坏快照降级为空且不阻断。
//
// 快照文件被截断或手改坏时，插件必须照常工作：磁盘 IO 故障不该拖垮面板。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，损坏快照降级。
func TestCorruptedSnapshotDegradesToEmpty(t *testing.T) {
	isolateQuotaSnapshots(t)

	if err := os.WriteFile(quotaSnapshotPath(), []byte("{broken"), 0o644); err != nil {
		t.Fatalf("写入损坏快照失败：%v", err)
	}

	entries := quotaSnapshotAll()
	if len(entries) != 0 {
		t.Errorf("损坏快照应降级为空，实际 %d 条", len(entries))
	}
}

// TestQuotaSnapshotNeedsRefreshByAge 校验快照过期判定。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，快照新鲜度判定。
func TestQuotaSnapshotNeedsRefreshByAge(t *testing.T) {
	fresh := quotaInfo{FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	if quotaSnapshotNeedsRefresh(fresh, true) {
		t.Error("刚抓到的快照不应需要刷新")
	}

	old := quotaInfo{FetchedAt: time.Now().UTC().Add(-quotaSnapshotStaleWindow - time.Minute).Format(time.RFC3339)}
	if !quotaSnapshotNeedsRefresh(old, true) {
		t.Error("超过陈旧阈值的快照应需要刷新")
	}

	if !quotaSnapshotNeedsRefresh(quotaInfo{}, false) {
		t.Error("没有快照时应需要刷新")
	}
}

// TestHandleQuotaQueryReportsTotalSummary 校验额度响应带总额度汇总。
//
// 面板的总积分卡片要直接用这个汇总，不能在前端再算一遍：
// 前端算只能拿到本轮结果，上游不可达时会退化成 0。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:00:00；改动原因：新增，响应汇总字段。
func TestHandleQuotaQueryReportsTotalSummary(t *testing.T) {
	isolateAccounts(t)
	isolateQuotaSnapshots(t)

	res := handleQuotaQuery(pluginapi.ManagementRequest{})
	total, ok := res["total"].(quotaTotalSummary)
	if !ok {
		t.Fatalf("响应应带 total 汇总，实际 %+v", res["total"])
	}
	if total.Remaining != nil {
		t.Errorf("无账号时合计应为 nil，实际 %v", *total.Remaining)
	}
}
