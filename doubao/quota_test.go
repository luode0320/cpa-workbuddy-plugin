package main

import (
	"encoding/json"
	"testing"
	"time"
)

// quotaSummaryFixture 是按 2026-12-13 生产实测响应结构构造的额度汇总样本。
//
// 字段名与嵌套层级照抄真实响应：quota_blance_usage 的拼写、window_limit_groups
// 的 feature_group 分组、display 下的 product_name / short_name 都不能改。
const quotaSummaryFixture = `{
  "code": 0,
  "msg": "",
  "data": {
    "quota_remaining_amount": "2,128",
    "quota_blance_usage": [
      {"category": 1, "title": "套餐", "total_amount": "2,142", "used_amount": "14", "used_percent": 0}
    ],
    "window_limit_section": {
      "entitlement_count": 0,
      "usage_exhausted": false,
      "window_limit_groups": [
        {
          "feature_group": "monthly_quota",
          "feature_group_name": "",
          "window_limits": [
            {
              "end_time": 1797254460185,
              "start_time": 0,
              "total_amount": "2,142",
              "used_amount": "14",
              "used_percent": 0,
              "less_than_one_percent": true,
              "window_type": 4,
              "item_type": 1
            }
          ]
        }
      ]
    },
    "current_subscription": {
      "start_time": 1794662460185,
      "end_time": 1797254460185,
      "status": 3,
      "timezone": -480,
      "sku_key": "doubao_personal_exp_work",
      "display": {"product_name": "个人订阅", "short_name": "免费体验"}
    },
    "member_info": {"hasActiveSubscription": true, "hasEnterpriseSubscription": false, "usr_type": 1}
  }
}`

// cardBalanceFixture 是按 2026-12-13 生产实测响应结构构造的重置卡余额样本。
const cardBalanceFixture = `{
  "code": 0,
  "msg": "",
  "data": {
    "available_count": 2,
    "available_count_by_card_key": {"quota_reset_card": 2, "pc_quota_reset_card": 0},
    "has_available_card": true,
    "hide_entry": false
  }
}`

// parseQuotaSummaryFixture 解析额度汇总样本。
// [参数] t: 测试上下文。
// [返回] 解析后的额度汇总。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，样本解析夹具。
func parseQuotaSummaryFixture(t *testing.T) *quotaSummary {
	t.Helper()
	var out quotaSummary
	if err := json.Unmarshal([]byte(quotaSummaryFixture), &out); err != nil {
		t.Fatalf("解析额度汇总样本失败：%v", err)
	}
	return &out
}

// TestQuotaSummaryParsesUpstreamShape 校验额度汇总按上游真实结构解析。
//
// 锁的是字段名而不是数值：上游把 balance 拼成 blance、把窗口组按 feature_group
// 嵌套、额度写成带千分位的字符串，任一处照抄错都会静默变成空值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，额度汇总解析回归。
func TestQuotaSummaryParsesUpstreamShape(t *testing.T) {
	out := parseQuotaSummaryFixture(t)

	if out.Data.QuotaRemainingAmount != "2,128" {
		t.Errorf("剩余额度应为 %q，实际 %q", "2,128", out.Data.QuotaRemainingAmount)
	}
	if len(out.Data.QuotaBalanceUsage) != 1 {
		t.Fatalf("套餐用量应有 1 条，实际 %d 条", len(out.Data.QuotaBalanceUsage))
	}
	if got := out.Data.QuotaBalanceUsage[0].TotalAmount; got != "2,142" {
		t.Errorf("套餐总额应为 %q，实际 %q", "2,142", got)
	}
	if got := out.Data.CurrentSubscription.Display.ProductName; got != "个人订阅" {
		t.Errorf("套餐名应为 %q，实际 %q", "个人订阅", got)
	}
	if got := out.Data.CurrentSubscription.Display.ShortName; got != "免费体验" {
		t.Errorf("套餐简称应为 %q，实际 %q", "免费体验", got)
	}
	if !out.Data.MemberInfo.HasActiveSubscription {
		t.Error("会员状态应显示存在有效订阅")
	}
	if got := out.Data.CurrentSubscription.EndTime; got != 1797254460185 {
		t.Errorf("订阅结束时间应为 1797254460185，实际 %d", got)
	}
}

// TestPickQuotaWindowLimitPrefersMonthlyGroup 校验优先取 monthly_quota 分组。
//
// 上游的分组顺序由上游决定：若把 general 分组排在前面，硬编码取 [0] 就会选错
// 窗口，重置时间与百分比都会跟着错。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，窗口选择优先级回归。
func TestPickQuotaWindowLimitPrefersMonthlyGroup(t *testing.T) {
	groups := []quotaWindowGroup{
		{
			FeatureGroup: "general",
			WindowLimits: []quotaWindowLimit{
				{EndTime: 111, UsedPercent: 40},
			},
		},
		{
			FeatureGroup: "monthly_quota",
			WindowLimits: []quotaWindowLimit{
				{EndTime: 222, UsedPercent: 7},
			},
		},
	}

	limit, ok := pickQuotaWindowLimit(groups)
	if !ok {
		t.Fatal("应能选到额度窗口")
	}
	if limit.EndTime != 222 {
		t.Errorf("应选 monthly_quota 分组的窗口（end_time=222），实际 %d", limit.EndTime)
	}
	if limit.UsedPercent != 7 {
		t.Errorf("应取 monthly_quota 分组的百分比，实际 %d", limit.UsedPercent)
	}
}

// TestPickQuotaWindowLimitFallsBackWhenNoMonthlyGroup 校验缺少月度分组时回落兜底窗口。
//
// 没有 monthly_quota 分组时也要展示点什么：回落第一个有效窗口好过整行空白。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，窗口回落回归。
func TestPickQuotaWindowLimitFallsBackWhenNoMonthlyGroup(t *testing.T) {
	groups := []quotaWindowGroup{
		{
			FeatureGroup: "general",
			WindowLimits: []quotaWindowLimit{
				{EndTime: 333, UsedPercent: 12},
			},
		},
	}

	limit, ok := pickQuotaWindowLimit(groups)
	if !ok {
		t.Fatal("缺少月度分组时也应回落到有效窗口")
	}
	if limit.EndTime != 333 {
		t.Errorf("应回落到唯一有效窗口（end_time=333），实际 %d", limit.EndTime)
	}
}

// TestPickQuotaWindowLimitSkipsZeroEndTime 校验跳过没有结束时间的窗口。
//
// end_time 为 0 表示这条窗口没有重置语义，展示成 1970 年的时间是噪声。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，空窗口过滤回归。
func TestPickQuotaWindowLimitSkipsZeroEndTime(t *testing.T) {
	groups := []quotaWindowGroup{
		{
			FeatureGroup: "monthly_quota",
			WindowLimits: []quotaWindowLimit{
				{EndTime: 0},
			},
		},
	}

	if _, ok := pickQuotaWindowLimit(groups); ok {
		t.Error("end_time 为 0 的窗口不应被选中")
	}
}

// TestFormatQuotaResetTimeUsesUTC8 校验重置时间按东八区展示。
//
// 上游时间戳是标准 UTC 毫秒，当前订阅的 timezone 字段是 -480 分钟即 UTC+8；
// 展示若按 UTC 算会整整差 8 小时，用户看到的重置时刻就是错的。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，重置时间时区回归。
func TestFormatQuotaResetTimeUsesUTC8(t *testing.T) {
	// 1797254460185 对应 UTC 2026-12-14 13:21:00，东八区为 2026-12-14 21:21:00。
	got := formatQuotaResetTime(1797254460185)
	if got != "2026-12-14 21:21:00" {
		t.Errorf("重置时间应按东八区显示为 %q，实际 %q", "2026-12-14 21:21:00", got)
	}
	if got := formatQuotaResetTime(0); got != "" {
		t.Errorf("无重置时间应返回空串，实际 %q", got)
	}
}

// TestQuotaCardBalanceParsesUpstreamShape 校验重置卡余额按上游真实结构解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，重置卡解析回归。
func TestQuotaCardBalanceParsesUpstreamShape(t *testing.T) {
	var out quotaCardBalance
	if err := json.Unmarshal([]byte(cardBalanceFixture), &out); err != nil {
		t.Fatalf("解析重置卡样本失败：%v", err)
	}
	if out.Data.AvailableCount != 2 {
		t.Errorf("可用重置卡应为 2 张，实际 %d", out.Data.AvailableCount)
	}
	if !out.Data.HasAvailableCard {
		t.Error("有卡时 has_available_card 应为 true")
	}
}

// TestQuotaSummaryRejectsBusinessError 校验业务错误码被识别为上游错误。
//
// code 非 0 说明是账号侧问题，必须走 upstreamError 才能让调用方区分
// 「登录态失效」与「请求本身有问题」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，业务错误码回归。
func TestQuotaSummaryRejectsBusinessError(t *testing.T) {
	raw := `{"code":710012001,"msg":"未登录","data":{}}`
	var out quotaSummary
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("解析业务错误样本失败：%v", err)
	}
	if out.Code == 0 {
		t.Fatal("业务错误码应被保留，不能当作成功")
	}
	if !(&upstreamError{Code: out.Code}).isAuthFailure() {
		t.Error("710012001 应被识别为登录态失效")
	}
}

// TestFetchQuotaRejectsNilAccount 校验空账号被挡住。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，空账号防护回归。
func TestFetchQuotaRejectsNilAccount(t *testing.T) {
	if _, err := fetchQuota(nil, time.Second); err == nil {
		t.Error("空账号应返回错误而不是发起请求")
	}
}

// TestQuotaInfoJSONOmitsEmptyFields 校验额度视图的 JSON 标签与面板契约一致。
//
// 面板按字段是否存在判断是否展示该行，标签写错会让额度行整体不显示。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 01:50:00；改动原因：新增，面板契约回归。
func TestQuotaInfoJSONOmitsEmptyFields(t *testing.T) {
	info := &quotaInfo{
		AuthID:          "doubao-test",
		RemainingAmount: "2,128",
		TotalAmount:     "2,142",
		UsedAmount:      "14",
		ResetTimeText:   "2026-12-14 21:21:00",
	}

	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("编码额度视图失败：%v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("解码额度视图失败：%v", err)
	}

	for _, key := range []string{"auth_id", "remaining_amount", "total_amount", "used_amount", "reset_time_text"} {
		if _, exists := decoded[key]; !exists {
			t.Errorf("额度视图应包含字段 %s", key)
		}
	}
	if _, exists := decoded["quota_detail_url"]; exists {
		t.Error("额度视图不应包含上游不存在的 quota_detail_url 字段")
	}
}
