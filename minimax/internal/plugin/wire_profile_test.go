package plugin

import "testing"

// TestUpstreamWireProfileIsolatesAccountGateway 锁定 HTTP/1.1 强制范围。
//
// 隔离范围必须只覆盖账号网关（agent.minimaxi.com / agent.minimax.io）：
// 那两条链路的连接复用是 2026-12-13 生产事故的来源。开放平台的
// api.minimax.io / api.minimax.cn 不在范围内，保持宿主默认传输行为，
// 避免给无关链路引入行为变化。
func TestUpstreamWireProfileIsolatesAccountGateway(t *testing.T) {
	for _, tc := range []struct {
		name, rawURL string
		wantHTTP1    bool
	}{
		{"cn gateway", "https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages", true},
		{"global gateway", "https://agent.minimax.io/mavis/api/v1/llm/v1/messages", true},
		{"cn gateway with path", "https://agent.minimaxi.com/v1/chat/completions", true},
		{"openplatform global", "https://api.minimax.io/v1/chat/completions", false},
		{"openplatform cn", "https://api.minimax.cn/v1/chat/completions", false},
		{"unrelated host", "https://example.com/v1/chat/completions", false},
		{"empty", "", false},
		{"not a url", "://bad", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := upstreamWireProfile(tc.rawURL)
			if tc.wantHTTP1 {
				if profile == nil {
					t.Fatalf("upstreamWireProfile(%q) = nil, want HTTP/1.1 profile", tc.rawURL)
				}
				if !profile.HTTP1Only {
					t.Fatalf("upstreamWireProfile(%q).HTTP1Only = false, want true", tc.rawURL)
				}
				return
			}
			if profile != nil {
				t.Fatalf("upstreamWireProfile(%q) = %+v, want nil", tc.rawURL, profile)
			}
		})
	}
}

// TestUpstreamWireProfileMatchesHostWithoutPort 确认端口与大小写不影响判定。
//
// 上游地址可能带端口（代理部署）且主机名大小写不定，
// 判定必须只看主机名，否则这些形态会漏判成「不走账号网关」。
func TestUpstreamWireProfileMatchesHostWithoutPort(t *testing.T) {
	for _, rawURL := range []string{
		"https://agent.minimaxi.com:443/mavis/api/v1/llm/v1/messages",
		"https://AGENT.MINIMAXI.COM/mavis/api/v1/llm/v1/messages",
		"https://agent.minimax.io:8443/mavis",
	} {
		profile := upstreamWireProfile(rawURL)
		if profile == nil || !profile.HTTP1Only {
			t.Fatalf("upstreamWireProfile(%q) = %+v, want HTTP/1.1 profile", rawURL, profile)
		}
	}
}
