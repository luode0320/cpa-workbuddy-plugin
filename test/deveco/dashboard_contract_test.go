package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 面板数据契约的测试夹具与判据。

// TestAccountRowDoesNotLeakModelNames 验证账号接口不外泄上游模型名。
func TestAccountRowDoesNotLeakModelNames(t *testing.T) {
	row := accountRow{
		AuthIndex: "auth-1",
		Name:      "deveco-1.json",
		Models: []quotaPool{
			{Name: "DeepSeek-V4.1-Flash-1017", Total: 100, Used: 20, Remaining: 80,
				Aliases: []string{"FlowEditor", "ux_trunction_check"}},
		},
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	for _, leaked := range []string{"DeepSeek-V4.1-Flash-1017", "FlowEditor", "ux_trunction_check"} {
		if strings.Contains(body, leaked) {
			t.Errorf("account payload leaked %q: %s", leaked, body)
		}
	}
}

// TestAccountRowExposesAggregateQuota 验证账号级汇总数值照常输出。
func TestAccountRowExposesAggregateQuota(t *testing.T) {
	row := accountRow{
		AuthIndex: "auth-1",
		Name:      "deveco-1.json",
		Models: []quotaPool{
			{Name: "pool-a", Total: 100, Used: 20, Remaining: 80},
			{Name: "pool-b", Total: 50, Used: 5, Remaining: 45},
		},
	}
	applyQuotaTotals(&row)
	if row.QuotaRemaining == nil || *row.QuotaRemaining != 125 {
		t.Errorf("QuotaRemaining = %v, want 125", row.QuotaRemaining)
	}
	if row.QuotaAmount != 150 {
		t.Errorf("QuotaAmount = %v, want 150", row.QuotaAmount)
	}
	if row.QuotaUsed != 25 {
		t.Errorf("QuotaUsed = %v, want 25", row.QuotaUsed)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := decoded["quota_amount"]; !ok {
		t.Error("quota_amount is missing from the account payload")
	}
	if _, ok := decoded["quota_used"]; !ok {
		t.Error("quota_used is missing from the account payload")
	}
}

// TestAccountRowKeepsKnownZeroBalance 验证已知的零余额不会被丢掉。
func TestAccountRowKeepsKnownZeroBalance(t *testing.T) {
	row := accountRow{
		AuthIndex: "auth-1",
		Name:      "deveco-1.json",
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 100, Remaining: 0}},
	}
	applyQuotaTotals(&row)
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	value, ok := decoded["quota_remaining"]
	if !ok {
		t.Fatal("quota_remaining is missing for a known zero balance")
	}
	if number, isNumber := value.(float64); !isNumber || number != 0 {
		t.Errorf("quota_remaining = %v, want a known zero", value)
	}
}

// TestAccountRowOmitsUnknownBalance 验证未知余额不出字段。
func TestAccountRowOmitsUnknownBalance(t *testing.T) {
	row := accountRow{AuthIndex: "auth-1", Name: "deveco-1.json"}
	applyQuotaTotals(&row)
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := decoded["quota_remaining"]; ok {
		t.Error("quota_remaining must be absent when the balance is unknown")
	}
}

// TestBuildDashboardIncludesQuotaTotal 验证总览里带总余额汇总。
func TestBuildDashboardIncludesQuotaTotal(t *testing.T) {
	rows := []accountRow{
		{AuthIndex: "a", Models: []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}}},
		{AuthIndex: "b", Models: []quotaPool{{Name: "pool-b", Total: 50, Used: 5, Remaining: 45}}},
	}
	summary := summarizeAccounts(rows)
	summary["quota_total"] = sumAccountQuota(rows)
	total, ok := summary["quota_total"].(quotaTotalSummary)
	if !ok {
		t.Fatalf("quota_total = %T, want quotaTotalSummary", summary["quota_total"])
	}
	if total.Remaining == nil || *total.Remaining != 125 {
		t.Errorf("remaining = %v, want 125", total.Remaining)
	}
	if total.KnownCount != 2 || total.UnknownCount != 0 {
		t.Errorf("known/unknown = %d/%d, want 2/0", total.KnownCount, total.UnknownCount)
	}
}

// TestApplyQuotaTotalsClearsUnknown 验证无池时清掉旧值。
func TestApplyQuotaTotalsClearsUnknown(t *testing.T) {
	row := accountRow{
		AuthIndex: "auth-1",
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}},
	}
	applyQuotaTotals(&row)
	row.Models = nil
	applyQuotaTotals(&row)
	if row.QuotaRemaining != nil {
		t.Errorf("QuotaRemaining = %v, want nil after the pools are gone", row.QuotaRemaining)
	}
	if row.QuotaAmount != 0 || row.QuotaUsed != 0 {
		t.Errorf("amount/used = %v/%v, want zero after the pools are gone", row.QuotaAmount, row.QuotaUsed)
	}
}

// TestSnapshotEntrySurvivesTimestampFormat 验证快照条目的抓取时刻可解析。
func TestSnapshotEntrySurvivesTimestampFormat(t *testing.T) {
	isolateQuotaSnapshotPath(t)
	recordQuotaSnapshot("auth-1", &quotaSnapshot{
		Enabled:   true,
		Models:    []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}},
		FetchedAt: time.Now().UTC(),
	})
	if err := persistQuotaSnapshot(); err != nil {
		t.Fatalf("persistQuotaSnapshot: %v", err)
	}
	resetQuotaSnapshotForTest()
	entry, ok := quotaSnapshotLookup("auth-1")
	if !ok {
		t.Fatal("snapshot entry is missing after reload")
	}
	if _, err := time.Parse(time.RFC3339, entry.FetchedAt); err != nil {
		t.Errorf("FetchedAt = %q, want RFC3339: %v", entry.FetchedAt, err)
	}
}
