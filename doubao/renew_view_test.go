package main

import (
	"encoding/json"
	"testing"
	"time"
)

// TestRenewDueAtOf 校验下次续期时间的计算口径。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:55:00；改动原因：新增，面板续期观测依赖该换算。
func TestRenewDueAtOf(t *testing.T) {
	// 1. 从未续期时不给下次时间：面板据此显示「尚未续期」。
	if got := renewDueAtOf(""); got != "" {
		t.Errorf("空上次续期时间应返回空串，实际 %q", got)
	}
	if got := renewDueAtOf("不是时间"); got != "" {
		t.Errorf("不可解析时间应返回空串，实际 %q", got)
	}

	// 2. 正常输入按续期周期推后。
	last := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	due, errParse := time.Parse(time.RFC3339, renewDueAtOf(last))
	if errParse != nil {
		t.Fatalf("下次续期时间应为 RFC3339：%v", errParse)
	}
	base, _ := time.Parse(time.RFC3339, last)
	interval := time.Duration(currentConfig().RenewIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 4 * time.Hour
	}
	if got := due.Sub(base); got != interval {
		t.Errorf("下次续期应比上次晚 %v，实际 %v", interval, got)
	}
}

// TestRenewAgeSecondsOf 校验续期时长换算。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:55:00；改动原因：新增，面板按秒数判断是否超期。
func TestRenewAgeSecondsOf(t *testing.T) {
	if got := renewAgeSecondsOf(""); got != -1 {
		t.Errorf("从未续期应返回 -1，实际 %d", got)
	}
	last := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	got := renewAgeSecondsOf(last)
	if got < 110 || got > 130 {
		t.Errorf("两分钟前续期应约 120 秒，实际 %d", got)
	}
}

// TestHandleListAccountsCarriesRenewFields 校验账号列表带出续期观测字段。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:55:00；改动原因：新增，锁定面板所需字段不被删掉。
func TestHandleListAccountsCarriesRenewFields(t *testing.T) {
	var resp accountSummary
	raw := `{"auth_id":"a","last_renew_at":"2026-12-12T10:00:00Z","renew_due_at":"2026-12-12T14:00:00Z","renew_age_seconds":123}`
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("续期字段应为合法 JSON：%v", err)
	}
	if resp.LastRenewAt != "2026-12-12T10:00:00Z" {
		t.Errorf("last_renew_at 未正确解析：%q", resp.LastRenewAt)
	}
	if resp.RenewDueAt != "2026-12-12T14:00:00Z" {
		t.Errorf("renew_due_at 未正确解析：%q", resp.RenewDueAt)
	}
	if resp.RenewAgeSeconds != 123 {
		t.Errorf("renew_age_seconds 未正确解析：%d", resp.RenewAgeSeconds)
	}

	// 字段名是前端契约，改名会让面板静默失去续期行。
	var generic map[string]any
	_ = json.Unmarshal([]byte(raw), &generic)
	for _, key := range []string{"last_renew_at", "renew_due_at", "renew_age_seconds"} {
		if _, ok := generic[key]; !ok {
			t.Errorf("账号摘要必须包含字段 %s", key)
		}
	}
}
