// taint_headers_test.go 锁定「分组执行路径必须剔除拒答污点请求头」这条契约。
//
// 背景：sanitizeRequest 会返回 headersOut（已剔除 refusalTaintHeaders）。两条分组
// 执行路径（groups.go 的 executeGroup / executeGroupStream）把它原样交给
// host.model.execute，因此 headersOut 就是真正下发上游的头。
//
// 隐藏缺陷：原实现用 http.Header.Del 剔除，而 Del 只删 CanonicalMIMEHeaderKey
// 那一个 map key。插件的 headers 来自 executorRequest.Headers —— http.Header 经
// JSON 反序列化而来，JSON 只做字符串 key 拷贝、不做 canonicalization。宿主透传
// 小写 key 时剔除完全失效，上游读到上一轮拒答留下的 x-cc-fallback-* / x-cc-atis，
// 把本次请求判成「已降级过的流量」而再次拒答。
//
// 注意：断言必须用 headerFold（大小写无关读），不能用 http.Header.Get ——
// Get 同样做 canonicalization，小写 key 恒读空，会让用例假通过。
package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// taintHeadersFixture 是客户端带来的污点头 + 一个正常头。
func taintHeadersFixture() http.Header {
	return http.Header{
		"x-cc-fallback-latched-by": {"safeguard"},
		"x-cc-fallback-from-model": {"claude-opus-4-8"},
		"x-cc-fallback-category":   {"cyber"},
		"x-cc-fallback-trigger":    {"refusal"},
		"x-cc-original-request-id": {"req-1"},
		"x-cc-atis":                {"1"},
		"X-Keep-Me":                {"yes"},
	}
}

// assertTaintStripped 断言污点头全部消失、正常头保留。
func assertTaintStripped(t *testing.T, got http.Header, label string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: 必须向宿主下发请求头", label)
	}
	for _, h := range refusalTaintHeaders {
		if v := headerFold(got, h); v != "" {
			t.Fatalf("%s: 污点头 %s 未被剔除，值为 %q（上游会把它读成上一轮已降级的标记）", label, h, v)
		}
	}
	if headerFold(got, "X-Keep-Me") != "yes" {
		t.Fatalf("%s: 正常头 X-Keep-Me 被误删，headers = %v", label, got)
	}
}

// TestExecuteGroupStripsTaintHeaders 锁定非流式分组路径剔除污点头。
func TestExecuteGroupStripsTaintHeaders(t *testing.T) {
	var got http.Header
	stubHost(t, func(method string, payload any) (json.RawMessage, error) {
		if method != methodHostModelExecute {
			t.Fatalf("unexpected host call %s", method)
		}
		got = payload.(hostModelRequest).Headers
		return json.Marshal(hostModelResponse{StatusCode: 200, Body: []byte(`{"ok":true}`)})
	})

	cfg := groupConfig()
	cfg.Features.StripRefusalTaintHeaders = true

	reqJSON, _ := json.Marshal(map[string]any{
		"Model":        "uncensored-models",
		"SourceFormat": "openai",
		"Format":       "openai",
		"Payload":      []byte(`{"model":"uncensored-models","messages":[]}`),
		"Headers":      taintHeadersFixture(),
	})
	if _, errExec := executeGroup(reqJSON, cfg); errExec != nil {
		t.Fatalf("executeGroup() error = %v", errExec)
	}
	assertTaintStripped(t, got, "非流式分组")
}

// TestExecuteGroupStreamStripsTaintHeaders 锁定流式分组路径剔除污点头。
func TestExecuteGroupStreamStripsTaintHeaders(t *testing.T) {
	var got http.Header
	// done 用于等待 forwardStream goroutine 收尾：它会在测试返回后继续回调
	// hostStreamEmit / hostStreamClose，而 stubHost 是全局变量，下一个用例
	// 一旦替换它，残留 goroutine 就会把新 stub 的 payload 断言成错误类型而 panic。
	done := make(chan struct{}, 4)
	stubHost(t, func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case methodHostModelStream:
			got = payload.(hostModelRequest).Headers
			return json.Marshal(hostModelStreamResponse{StatusCode: 200, StreamID: "s1"})
		case methodHostModelStreamRead:
			return json.Marshal(hostStreamReadResponse{Done: true})
		case methodHostStreamEmit, methodHostStreamClose:
			done <- struct{}{}
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	})

	cfg := groupConfig()
	cfg.Features.StripRefusalTaintHeaders = true

	reqJSON, _ := json.Marshal(map[string]any{
		"Model":        "uncensored-models",
		"SourceFormat": "openai",
		"Format":       "openai",
		"Payload":      []byte(`{"model":"uncensored-models","messages":[],"stream":true}`),
		"Headers":      taintHeadersFixture(),
		"stream_id":    "client-stream",
	})
	if _, errExec := executeGroupStream(reqJSON, cfg); errExec != nil {
		t.Fatalf("executeGroupStream() error = %v", errExec)
	}
	assertTaintStripped(t, got, "流式分组")
	// 等 goroutine 把流关掉再返回，避免它跨用例调用全局 hostCall。
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("forwardStream goroutine 未在 2s 内收尾")
	}
}

// TestExecuteGroupKeepsTaintHeadersWhenDisabled 锁定开关关闭时原样透传。
func TestExecuteGroupKeepsTaintHeadersWhenDisabled(t *testing.T) {
	var got http.Header
	stubHost(t, func(method string, payload any) (json.RawMessage, error) {
		got = payload.(hostModelRequest).Headers
		return json.Marshal(hostModelResponse{StatusCode: 200, Body: []byte(`{"ok":true}`)})
	})

	cfg := groupConfig()
	cfg.Features.StripRefusalTaintHeaders = false

	reqJSON, _ := json.Marshal(map[string]any{
		"Model":        "uncensored-models",
		"SourceFormat": "openai",
		"Format":       "openai",
		"Payload":      []byte(`{"model":"uncensored-models","messages":[]}`),
		"Headers":      map[string][]string{"x-cc-fallback-latched-by": {"safeguard"}},
	})
	if _, errExec := executeGroup(reqJSON, cfg); errExec != nil {
		t.Fatalf("executeGroup() error = %v", errExec)
	}
	if got == nil {
		t.Fatal("必须向宿主下发请求头")
	}
	if v := headerFold(got, "x-cc-fallback-latched-by"); v != "safeguard" {
		t.Fatalf("开关关闭时必须原样透传污点头，实际 %q，headers = %v", v, got)
	}
}

// TestSanitizeRequestClearHeadersCoversTaint 锁定 clearHeaders 也覆盖污点头。
//
// 请求拦截路径靠 clearHeaders 告诉宿主「把这些头从真实请求里删掉」；
// 它与 headersOut 的剔除是两条互补通道，必须同时覆盖。
func TestSanitizeRequestClearHeadersCoversTaint(t *testing.T) {
	cfg := groupConfig()
	cfg.Features.StripRefusalTaintHeaders = true

	_, headersOut, clearHeaders, _ := sanitizeRequest(
		[]byte(`{"model":"m"}`),
		http.Header{"x-cc-atis": {"1"}},
		cfg,
	)
	joined := strings.ToLower(strings.Join(clearHeaders, ","))
	for _, h := range refusalTaintHeaders {
		if !strings.Contains(joined, strings.ToLower(h)) {
			t.Fatalf("clearHeaders 缺少污点头 %s，实际 %v", h, clearHeaders)
		}
	}
	if hasHeaderFold(headersOut, "x-cc-atis") {
		t.Fatalf("headersOut 必须已剔除污点头，实际 %v", headersOut)
	}
}

// TestSanitizeRequestStripsLowercaseTaintKeys 锁定小写 key 也能被剔除。
//
// 这是本轮修掉的核心 bug：JSON 反序列化得到的 http.Header 保留小写 key，
// http.Header.Del 只删 canonical key，导致剔除静默失效。
func TestSanitizeRequestStripsLowercaseTaintKeys(t *testing.T) {
	cfg := groupConfig()
	cfg.Features.StripRefusalTaintHeaders = true

	// 全部小写 —— 模拟宿主 JSON 透传的形态。
	lower := http.Header{}
	for _, h := range refusalTaintHeaders {
		lower[strings.ToLower(h)] = []string{"tainted"}
	}
	lower["X-Keep-Me"] = []string{"yes"}

	_, headersOut, _, _ := sanitizeRequest([]byte(`{"model":"m"}`), lower, cfg)
	for _, h := range refusalTaintHeaders {
		if v := headerFold(headersOut, h); v != "" {
			t.Fatalf("小写污点头 %s 未被剔除，值为 %q", h, v)
		}
	}
	if headerFold(headersOut, "X-Keep-Me") != "yes" {
		t.Fatalf("正常头被误删，headers = %v", headersOut)
	}
}
