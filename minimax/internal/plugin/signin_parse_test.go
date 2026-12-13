// signin_parse_test.go 覆盖签到状态解析。
//
// 2026-12-13 生产取证发现：上游真实结构是 {scene, days[]}，此前按顶层
// {claimable, claimed_today, day_no, points} 解析，这些顶层字段上游一个都没有，
// 导致面板、积分兜底、探活提示三处恒空的死代码。本文件锁定新结构的解析语义。
package plugin

import (
	"encoding/json"
	"testing"
)

// TestNormalizeSigninParsesRealCalendar 锁定上游真实 {scene, days[]} 结构的解析。
//
// 生产实测的响应形状：scene=2 表示有签到日历；days 是未来若干天的奖励日历，
// 每项带 day_no / points / status / is_today。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:40:00；改动原因：新增，覆盖生产真实结构。
func TestNormalizeSigninParsesRealCalendar(t *testing.T) {
	cases := []struct {
		name          string
		data          string
		wantClaimable bool
		wantClaimed   bool
		wantDayNo     int
		wantPoints    int
	}{
		{
			name:          "today claimable",
			data:          `{"scene":2,"days":[{"day_no":1,"points":400,"status":3,"is_today":false},{"day_no":2,"points":1000,"status":2,"is_today":true}]}`,
			wantClaimable: true,
			wantDayNo:     2,
			wantPoints:    1000,
		},
		{
			name:        "today already claimed",
			data:        `{"scene":2,"days":[{"day_no":1,"points":400,"status":3,"is_today":false},{"day_no":2,"points":1000,"status":3,"is_today":true}]}`,
			wantClaimed: true,
			wantDayNo:   2,
			wantPoints:  1000,
		},
		{
			name:       "today pending",
			data:       `{"scene":2,"days":[{"day_no":1,"points":400,"status":1,"is_today":true}]}`,
			wantDayNo:  1,
			wantPoints: 400,
		},
		{
			name: "no calendar",
			data: `{"scene":2,"days":[]}`,
		},
		{
			name:          "scene absent",
			data:          `{"days":[{"day_no":3,"points":400,"status":2,"is_today":true}]}`,
			wantClaimable: true,
			wantDayNo:     3,
			wantPoints:    400,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := normalizeSignin(json.RawMessage(tc.data), false)
			if panel.Claimable != tc.wantClaimable {
				t.Fatalf("Claimable = %v, want %v", panel.Claimable, tc.wantClaimable)
			}
			if panel.ClaimedToday != tc.wantClaimed {
				t.Fatalf("ClaimedToday = %v, want %v", panel.ClaimedToday, tc.wantClaimed)
			}
			if panel.DayNo != tc.wantDayNo {
				t.Fatalf("DayNo = %d, want %d", panel.DayNo, tc.wantDayNo)
			}
			if panel.Points != tc.wantPoints {
				t.Fatalf("Points = %d, want %d", panel.Points, tc.wantPoints)
			}
		})
	}
}

// TestNormalizeSigninFallsBackToUniqueClaimableDay 验证 is_today 标记缺失时的退化路径：
// 日历里有且只有一个 status=2 的那天就把它当作今天。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:40:00；改动原因：新增。
func TestNormalizeSigninFallsBackToUniqueClaimableDay(t *testing.T) {
	data := `{"scene":2,"days":[{"day_no":1,"points":400,"status":3},{"day_no":2,"points":1000,"status":2}]}`
	panel := normalizeSignin(json.RawMessage(data), false)
	if !panel.Claimable {
		t.Fatalf("Claimable = false, want true (unique status=2 day)")
	}
	if panel.DayNo != 2 || panel.Points != 1000 {
		t.Fatalf("DayNo/Points = %d/%d, want 2/1000", panel.DayNo, panel.Points)
	}
}

// TestNormalizeSigninKeepsLegacyTopLevelCompatibility 验证旧顶层结构仍能解析：
// 上游若改回 {claimable, claimed_today, day_no, points}，插件不能因此退化。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:40:00；改动原因：新增。
func TestNormalizeSigninKeepsLegacyTopLevelCompatibility(t *testing.T) {
	data := `{"claimable":true,"claimed_today":false,"day_no":3,"points":400}`
	panel := normalizeSignin(json.RawMessage(data), false)
	if !panel.Claimable {
		t.Fatal("legacy claimable not parsed")
	}
	if panel.DayNo != 3 || panel.Points != 400 {
		t.Fatalf("DayNo/Points = %d/%d, want 3/400", panel.DayNo, panel.Points)
	}
}

// TestNormalizeSigninClaimMarksClaimed 验证领取请求后今日状态一律为已领取。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:40:00；改动原因：新增。
func TestNormalizeSigninClaimMarksClaimed(t *testing.T) {
	data := `{"scene":2,"days":[{"day_no":2,"points":1000,"status":2,"is_today":true}]}`
	panel := normalizeSignin(json.RawMessage(data), true)
	if !panel.ClaimedToday || panel.Claimable {
		t.Fatalf("after claim ClaimedToday=%v Claimable=%v, want true/false", panel.ClaimedToday, panel.Claimable)
	}
}

// TestSigninPointsNeverEnterCreditBalance 验证签到积分不写进余额口径。
//
// 待领积分尚未入账：写进 Credit 会让禁用判据读到虚高读数，
// 402 停用的账号下一轮就被判为「已回升」而恢复，恢复滞回线因此失效。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:40:00；改动原因：新增。
func TestSigninPointsNeverEnterCreditBalance(t *testing.T) {
	data := `{"scene":2,"days":[{"day_no":2,"points":1000,"status":2,"is_today":true}]}`
	panel := normalizeSignin(json.RawMessage(data), false)
	if panel.Points != 1000 {
		t.Fatalf("Points = %d, want 1000", panel.Points)
	}
	// 关键断言：签到积分形态是纯数字，但它属于「待领」额度，
	// 绝不能被当成余额参与禁用判据。
	if _, ok := parseCreditAmount("1000 积分"); ok {
		t.Fatal("signin credit form must stay unparsable as balance")
	}
}
