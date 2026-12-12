package main

import (
	"net/url"
	"testing"
)

// 手动回调登录（2026-12-13）。
//
// 判据：tempToken 只能来自 tempToken 字段；code 是 clientSecret，绝不能兜底；
// 非 CN 区域必须拒绝，否则会把境外账号错误绑定到 CN 通道。

// TestParseManualCallbackURL 验证完整回调 URL 被解析。
func TestParseManualCallbackURL(t *testing.T) {
	v, err := parseManualCallback("http://127.0.0.1:10101/callback?tempToken=tok-1&siteId=1&code=sec-1")
	if err != nil {
		t.Fatalf("parseManualCallback: %v", err)
	}
	if tempTokenFromValues(v) != "tok-1" {
		t.Errorf("tempToken = %q, want tok-1", tempTokenFromValues(v))
	}
}

// TestParseManualCallbackBareToken 验证裸 tempToken 也能提交。
func TestParseManualCallbackBareToken(t *testing.T) {
	v, err := parseManualCallback("tok-bare")
	if err != nil {
		t.Fatalf("parseManualCallback: %v", err)
	}
	if tempTokenFromValues(v) != "tok-bare" {
		t.Errorf("tempToken = %q, want tok-bare", tempTokenFromValues(v))
	}
}

// TestParseManualJSONResponse 验证 temptoken 接口的 JSON 响应被解析。
func TestParseManualJSONResponse(t *testing.T) {
	v, err := parseManualCallback(`{"tempToken":"tok-json","siteId":"1"}`)
	if err != nil {
		t.Fatalf("parseManualCallback: %v", err)
	}
	if tempTokenFromValues(v) != "tok-json" {
		t.Errorf("tempToken = %q, want tok-json", tempTokenFromValues(v))
	}
	if err := checkManualCallback("any", v); err != nil {
		t.Errorf("checkManualCallback: %v", err)
	}
}

// TestTempTokenNeverFallsBackToCode 验证 code 不被当作 tempToken。
// 这是本轮修复的关键：旧实现把 code 当 tempToken，必然换票失败。
func TestTempTokenNeverFallsBackToCode(t *testing.T) {
	v := url.Values{}
	v.Set("code", "client-secret-1")
	if got := tempTokenFromValues(v); got != "" {
		t.Errorf("tempToken = %q, want empty (code must not be used as tempToken)", got)
	}
}

// TestCheckManualCallbackRejectsOverseas 验证非 CN 区域被拒绝。
func TestCheckManualCallbackRejectsOverseas(t *testing.T) {
	v := url.Values{}
	v.Set("tempToken", "tok-1")
	v.Set("siteId", "2")
	if err := checkManualCallback("sec-1", v); err == nil {
		t.Fatal("want error for siteId=2, got nil")
	}
}

// TestCheckManualCallbackAcceptsCN 验证 CN 区域且 code 匹配时通过。
func TestCheckManualCallbackAcceptsCN(t *testing.T) {
	v := url.Values{}
	v.Set("tempToken", "tok-1")
	v.Set("siteId", "1")
	v.Set("code", "sec-1")
	if err := checkManualCallback("sec-1", v); err != nil {
		t.Errorf("checkManualCallback: %v", err)
	}
}

// TestCheckManualCallbackRejectsForeignCode 验证 code 不匹配时拒绝。
func TestCheckManualCallbackRejectsForeignCode(t *testing.T) {
	v := url.Values{}
	v.Set("tempToken", "tok-1")
	v.Set("code", "other-secret")
	if err := checkManualCallback("sec-1", v); err == nil {
		t.Fatal("want error for mismatched code, got nil")
	}
}
