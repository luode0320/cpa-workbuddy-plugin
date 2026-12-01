package main

import (
	"fmt"
	"testing"
)

// TestIsHardCreditErrorFromErr 锁定「从上游错误还原余额耗尽语义」的解析。
//
// 背景：摘要链路（runContextSummary）只拿得到 error，而余额判据需要
// (status, body) 两个独立值。上游错误统一由
// `fmt.Errorf("upstream %d: %s", statusCode, body)` 构造，因此必须能从中
// 还原出 429 + balance_insufficient，否则余额耗尽的账号会一直被摘要任务
// 命中、反复失败（summary_injected 长期 false ⇒ 前缀不稳、首字变慢）。
func TestIsHardCreditErrorFromErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil 错误",
			err:  nil,
			want: false,
		},
		{
			name: "真实上游 429 余额不足（balance_insufficient）",
			err:  fmt.Errorf("upstream %d: %s", 429, `{"error":{"code":"balance_insufficient","message":"insufficient balance","param":null,"type":"insufficient_quota"}}`),
			want: true,
		},
		{
			name: "402 Payment Required（无正文也应判余额类）",
			err:  fmt.Errorf("upstream %d: %s", 402, ""),
			want: true,
		},
		{
			name: "insufficient credit 文案",
			err:  fmt.Errorf("upstream %d: %s", 429, `{"error":"insufficient credits"}`),
			want: true,
		},
		{
			name: "中文积分不足",
			err:  fmt.Errorf("upstream %d: %s", 429, `{"message":"积分不足"}`),
			want: true,
		},
		{
			name: "普通限流 429（无余额语义）不应判余额耗尽",
			err:  fmt.Errorf("upstream %d: %s", 429, `{"error":"rate limit exceeded"}`),
			want: false,
		},
		{
			name: "500 服务端错误不应判余额耗尽",
			err:  fmt.Errorf("upstream %d: %s", 500, `{"error":"internal"}`),
			want: false,
		},
		{
			name: "无状态码前缀但正文含余额语义",
			err:  fmt.Errorf("wrapped: %s", `{"code":"balance_insufficient"}`),
			want: true,
		},
		{
			name: "无状态码前缀且无余额语义",
			err:  fmt.Errorf("connection reset by peer"),
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isHardCreditErrorFromErr(c.err); got != c.want {
				t.Fatalf("isHardCreditErrorFromErr(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}
