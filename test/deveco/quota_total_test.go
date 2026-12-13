package main

import (
	"testing"
)

// 总余额汇总的测试夹具与判据。

// TestAccountQuotaRemainingCountsPoolOnce 验证一个账号只算一份额度。
func TestAccountQuotaRemainingCountsPoolOnce(t *testing.T) {
	row := accountRow{
		Models: []quotaPool{
			{Name: "pool-a", Total: 100, Used: 20, Remaining: 80},
		},
	}
	remaining, ok := accountQuotaRemaining(row)
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if remaining != 80 {
		t.Errorf("remaining = %v, want 80", remaining)
	}
}

// TestAccountQuotaRemainingSumsDistinctPools 验证同账号的多个独立池要相加。
func TestAccountQuotaRemainingSumsDistinctPools(t *testing.T) {
	row := accountRow{
		Models: []quotaPool{
			{Name: "pool-a", Total: 100, Used: 20, Remaining: 80},
			{Name: "pool-b", Total: 50, Used: 5, Remaining: 45},
		},
	}
	remaining, ok := accountQuotaRemaining(row)
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if remaining != 125 {
		t.Errorf("remaining = %v, want 125", remaining)
	}
}

// TestAccountQuotaRemainingUnknownWithoutPool 验证没有池时余额未知。
func TestAccountQuotaRemainingUnknownWithoutPool(t *testing.T) {
	if _, ok := accountQuotaRemaining(accountRow{}); ok {
		t.Error("ok = true, want false when there is no quota pool")
	}
}

// TestSumAccountQuotaDoesNotCountAliasesTwice 验证别名不会被重复计入。
func TestSumAccountQuotaDoesNotCountAliasesTwice(t *testing.T) {
	rows := []accountRow{
		{Models: []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}}},
	}
	summary := sumAccountQuota(rows)
	if summary.KnownCount != 1 {
		t.Errorf("KnownCount = %d, want 1", summary.KnownCount)
	}
	if summary.Remaining == nil {
		t.Fatal("Remaining = nil, want a known balance")
	}
	if *summary.Remaining != 80 {
		t.Errorf("Remaining = %v, want 80", *summary.Remaining)
	}
}

// TestSumAccountQuotaSkipsDisabled 验证已禁用账号不计入合计。
func TestSumAccountQuotaSkipsDisabled(t *testing.T) {
	rows := []accountRow{
		{Models: []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}}},
		{Disabled: true, Models: []quotaPool{{Name: "pool-b", Total: 100, Used: 0, Remaining: 100}}},
	}
	summary := sumAccountQuota(rows)
	if summary.DisabledCount != 1 {
		t.Errorf("DisabledCount = %d, want 1", summary.DisabledCount)
	}
	if summary.Remaining == nil || *summary.Remaining != 80 {
		t.Errorf("Remaining = %v, want 80", summary.Remaining)
	}
}

// TestSumAccountQuotaKeepsUnknownSeparate 验证未知余额不按 0 计入。
func TestSumAccountQuotaKeepsUnknownSeparate(t *testing.T) {
	rows := []accountRow{
		{Models: []quotaPool{{Name: "pool-a", Total: 100, Used: 20, Remaining: 80}}},
		{Name: "no-snapshot"},
	}
	summary := sumAccountQuota(rows)
	if summary.UnknownCount != 1 {
		t.Errorf("UnknownCount = %d, want 1", summary.UnknownCount)
	}
	if summary.KnownCount != 1 {
		t.Errorf("KnownCount = %d, want 1", summary.KnownCount)
	}
}

// TestSumAccountQuotaAllUnknownHasNoTotal 验证全部未知时不伪造 0。
func TestSumAccountQuotaAllUnknownHasNoTotal(t *testing.T) {
	summary := sumAccountQuota([]accountRow{{Name: "a"}, {Name: "b"}})
	if summary.Remaining != nil {
		t.Errorf("Remaining = %v, want nil when every balance is unknown", *summary.Remaining)
	}
}
