// beta_header_fold_test.go 锁定「Anthropic-Beta 过滤必须大小写无关」这条契约。
//
// 与污点头同源缺陷：http.Header.Values / Set / Del 都只作用于
// CanonicalMIMEHeaderKey(key) 这一个 map key。插件的 headers 来自
// executorRequest.Headers（JSON 反序列化，保留原始大小写），宿主透传小写
// "anthropic-beta" 时：
//   - Values("Anthropic-Beta") 恒返回空 ⇒ beta 过滤整体跳过，危险 beta 不被剔除
//   - Del("Anthropic-Beta") 删不掉真实的小写 key ⇒ 过滤后的值也没真正生效
//
// 本文件用 headerFoldValues（大小写无关读）断言真实行为。
package main

import (
	"net/http"
	"testing"
)

// betaHeadersForTest 返回一个含危险 beta 的头（可指定 key 大小写）。
//
// 危险 token 取自 filterBetaTokens 的真实规则：
//   - DisableUpstreamServerFallback ⇒ 剔除 server-side-fallback-* / fallback-credit-*
//   - BypassAutoModeClassifier     ⇒ 剔除 dangerous-tool-use-* / auto-mode-classifier-*
func betaHeadersForTest(key string) http.Header {
	return http.Header{key: {"server-side-fallback-2025-08-07,dangerous-tool-use-2025-06-01,keep-me-2025-01-01"}}
}

// TestSanitizeRequestFiltersBetaWithLowercaseKey 锁定小写 key 也参与 beta 过滤。
func TestSanitizeRequestFiltersBetaWithLowercaseKey(t *testing.T) {
	cfg := groupConfig()
	// 打开会让 filterBetaTokens 剔除危险 token 的开关。
	cfg.Features.DisableUpstreamServerFallback = true
	cfg.Features.BypassAutoModeClassifier = true

	lower := betaHeadersForTest("anthropic-beta")
	_, headersOut, clearHeaders, _ := sanitizeRequest([]byte(`{"model":"m"}`), lower, cfg)

	got := headerFoldValues(headersOut, "Anthropic-Beta")
	if len(got) == 0 {
		// 全部被剔除时应当留下清除指令，这也是有效结果。
		if len(clearHeaders) == 0 {
			t.Fatalf("小写 anthropic-beta 既未过滤也未下清除指令，headers = %v", headersOut)
		}
		return
	}
	joined := got[0]
	for _, banned := range []string{"server-side-fallback-2025-08-07", "dangerous-tool-use-2025-06-01"} {
		if containsToken(joined, banned) {
			t.Fatalf("危险 beta %s 未被剔除，实际 %q", banned, joined)
		}
	}
	if !containsToken(joined, "keep-me-2025-01-01") {
		t.Fatalf("无害 beta 被误删，实际 %q", joined)
	}
}

// TestSanitizeRequestFiltersBetaWithCanonicalKey 锁定 canonical key 行为不变。
func TestSanitizeRequestFiltersBetaWithCanonicalKey(t *testing.T) {
	cfg := groupConfig()
	cfg.Features.DisableUpstreamServerFallback = true
	cfg.Features.BypassAutoModeClassifier = true

	canonical := betaHeadersForTest("Anthropic-Beta")
	_, headersOut, clearHeaders, _ := sanitizeRequest([]byte(`{"model":"m"}`), canonical, cfg)

	got := headerFoldValues(headersOut, "Anthropic-Beta")
	if len(got) == 0 && len(clearHeaders) == 0 {
		t.Fatalf("canonical key 既未过滤也未下清除指令，headers = %v", headersOut)
	}
	if len(got) > 0 && containsToken(got[0], "server-side-fallback-2025-08-07") {
		t.Fatalf("危险 beta 未被剔除，实际 %q", got[0])
	}
}

// TestHeaderFoldValuesReadsAnyCase 锁定大小写无关读取助手本身。
func TestHeaderFoldValuesReadsAnyCase(t *testing.T) {
	for _, key := range []string{"anthropic-beta", "Anthropic-Beta", "ANTHROPIC-BETA", "AnThRoPiC-BeTa"} {
		h := http.Header{key: {"a,b"}}
		got := headerFoldValues(h, "Anthropic-Beta")
		if len(got) != 1 || got[0] != "a,b" {
			t.Fatalf("key=%q 读取失败，got %v", key, got)
		}
	}
	if got := headerFoldValues(nil, "Anthropic-Beta"); got != nil {
		t.Fatalf("nil headers 必须返回 nil，got %v", got)
	}
}

// TestHeaderFoldValuesNoFalsePositive 锁定不会把同前缀的其他头读进来。
func TestHeaderFoldValuesNoFalsePositive(t *testing.T) {
	h := http.Header{
		"anthropic-beta-extra": {"nope"},
		"X-Other":              {"nope"},
	}
	if got := headerFoldValues(h, "Anthropic-Beta"); len(got) != 0 {
		t.Fatalf("不得读到同前缀其他头，got %v", got)
	}
}

// containsToken 判断逗号分隔串里是否含某个 token（精确匹配）。
func containsToken(joined, want string) bool {
	for _, part := range splitComma(joined) {
		if part == want {
			return true
		}
	}
	return false
}

// splitComma 按逗号切分并去除空白。
func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			part := trimSpace(s[start:i])
			if part != "" {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	return out
}

// trimSpace 去掉首尾空白。
func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
