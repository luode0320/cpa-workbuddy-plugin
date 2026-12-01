package main

import (
	"net/http"
	"strings"
	"testing"
)

// headerFold 按大小写无关语义读取一个请求头的第一个值。
//
// 为什么测试里不能用 http.Header.Get：它内部查的是 CanonicalMIMEHeaderKey(key)。
// 插件的 headers 来自 JSON 反序列化，key 可能是小写（"x-cc-atis"），而
// Get("x-cc-atis") 查的是 "X-Cc-Atis" ⇒ 恒返回空串。用 Get 断言「头已剔除」
// 会**假通过**：无论剔除是否生效，读出来都是空。
func headerFold(headers http.Header, name string) string {
	for key, values := range headers {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// hasHeaderFold 判断某头是否存在（任意大小写）。
func hasHeaderFold(headers http.Header, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// TestHeaderDelMissesNonCanonicalKeys 记录 http.Header.Del 的真实局限。
//
// Header.Del(key) 删的是 CanonicalMIMEHeaderKey(key) 这一个 map key
// （"x-cc-atis" ⇒ "X-Cc-Atis"）。JSON 反序列化得到的 http.Header 保留原始
// key 大小写、不做 canonicalization，所以小写 key 删不掉。
//
// 本用例把这个标准库行为钉死：它解释「为什么必须用 deleteHeaderFold」。
func TestHeaderDelMissesNonCanonicalKeys(t *testing.T) {
	h := http.Header{"x-cc-atis": {"1"}}
	h.Del("x-cc-atis")
	if !hasHeaderFold(h, "x-cc-atis") {
		t.Skip("当前 Go 版本的 Del 已能删非 canonical key，deleteHeaderFold 仍保持兼容")
	}
	// Del 漏删了 —— 这正是 deleteHeaderFold 存在的理由。
	if got := headerFold(h, "x-cc-atis"); got != "1" {
		t.Fatalf("预期 Del 漏删后仍能读到 1，实际 %q", got)
	}
}

// TestDeleteHeaderFoldRemovesAnyCase 锁定大小写无关的删除助手。
func TestDeleteHeaderFoldRemovesAnyCase(t *testing.T) {
	cases := []map[string][]string{
		{"x-cc-atis": {"1"}},
		{"X-Cc-Atis": {"1"}},
		{"X-CC-ATIS": {"1"}},
		{"x-CC-Atis": {"1"}},
	}
	for _, raw := range cases {
		h := http.Header{}
		for k, v := range raw {
			h[k] = v
		}
		deleteHeaderFold(h, "x-cc-atis")
		if hasHeaderFold(h, "x-cc-atis") {
			t.Fatalf("deleteHeaderFold 未删除，headers = %v", h)
		}
	}
}

// TestDeleteHeaderFoldNilSafe 锁定 nil headers 不 panic。
func TestDeleteHeaderFoldNilSafe(t *testing.T) {
	deleteHeaderFold(nil, "x-cc-atis")
}

// TestDeleteHeaderFoldKeepsOtherHeaders 锁定不误删无关头。
func TestDeleteHeaderFoldKeepsOtherHeaders(t *testing.T) {
	h := http.Header{
		"x-cc-atis":  {"1"},
		"X-Keep-Me":  {"yes"},
		"x-cc-atis2": {"keep"},
	}
	deleteHeaderFold(h, "x-cc-atis")
	if headerFold(h, "X-Keep-Me") != "yes" {
		t.Fatalf("误删无关头，headers = %v", h)
	}
	if headerFold(h, "x-cc-atis2") != "keep" {
		t.Fatalf("前缀相同但不同名，不得误删，headers = %v", h)
	}
}
