// credit_markers_test.go 锁定「余额不足必须被识别为硬额度错误」这条契约。
//
// 背景（2026-11-29 生产取证）：QwenWork MaaS 的权威余额不足响应是
//
//	429 {"error":{"code":"balance_insufficient","message":"insufficient balance",
//	     "param":null,"type":"insufficient_quota"}}
//
// 而 hardCreditMarkers 里只有 "insufficient credit" / "quota exceeded" 等，
// 不含 "insufficient balance" / "insufficient_quota" / "balance_insufficient"。
// 于是 isHardCreditError 返回 false ⇒ isSoftRateLimit(429) 返回 true ⇒
// 该账号被判成「软限流」，只走阶梯冷却、到期自动复活，永远不会被认定为
// 余额耗尽，reconcileByUID 也因此不会禁用账号。
//
// 生产后果：24h 内 5 个账号（u7d227baa / u1fef651f / uad9e6102 / ue452661e /
// uc206dd68）各 33~37 次尝试全部 429，一次成功都没有，却持续被调度选中，
// 每次失败都触发换号 —— 正是用户反馈的「频繁失败、频繁切换账号」。
package main

import "testing"

// TestIsHardCreditError_BalanceInsufficient 锁定 QwenWork 的余额不足响应被识别。
func TestIsHardCreditError_BalanceInsufficient(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			"QwenWork MaaS 原始响应",
			`{"error":{"code":"balance_insufficient","message":"insufficient balance","param":null,"type":"insufficient_quota"}}`,
		},
		{"仅 code", `{"error":{"code":"balance_insufficient"}}`},
		{"仅 message", `{"error":{"message":"insufficient balance"}}`},
		{"仅 type", `{"error":{"type":"insufficient_quota"}}`},
		{"中文余额不够", `{"error":{"message":"余额不够"}}`},
		{"中文账户余额不足", `{"error":{"message":"账户余额不足"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 上游用 429 承载这个业务错误。
			if !isHardCreditError(429, tc.body) {
				t.Fatalf("必须识别为硬额度错误，body=%s", tc.body)
			}
			// 硬额度错误不得再被当成软限流，否则账号只会冷却不会禁用。
			if isSoftRateLimit(429, tc.body) {
				t.Fatalf("不得判成软限流，body=%s", tc.body)
			}
			if !isAccountFailure(429, tc.body) {
				t.Fatalf("必须计入账号失败，body=%s", tc.body)
			}
		})
	}
}

// TestIsSoftRateLimit_Pure429StillSoft 锁定真正的限流仍走软路径。
//
// 修复不能把「所有 429」都当余额不足：上游容量限流必须保持软语义，
// 否则健康账号会被逐个禁用。
func TestIsSoftRateLimit_Pure429StillSoft(t *testing.T) {
	cases := []string{
		`{"error":{"code":"rate_limit_exceeded","message":"too many requests"}}`,
		`{"error":{"message":"Rate limit reached for requests"}}`,
		`{"error":{"message":"upstream throttled"}}`,
	}
	for _, body := range cases {
		if isHardCreditError(429, body) {
			t.Fatalf("纯限流不得判成硬额度错误，body=%s", body)
		}
		if !isSoftRateLimit(429, body) {
			t.Fatalf("必须判成软限流，body=%s", body)
		}
	}
}

// TestIsHardCreditError_402StillHard 锁定 402 语义未被改动。
func TestIsHardCreditError_402StillHard(t *testing.T) {
	if !isHardCreditError(402, "") {
		t.Fatal("402 必须始终是硬额度错误")
	}
}
