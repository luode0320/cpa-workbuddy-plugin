package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// 授权回调（2026-12-13）。
//
// 判据：华为门户用 POST 表单回传 tempToken，只实现 GET 会让回调收到空参数，
// 面板侧表现为登录永远 pending。code 必须与本次登录的 secret 相等，
// 否则同一端口上的任意请求都能把自己的账号绑进来。

// TestCallbackParamsReadsQuery 验证 GET 查询串被解析。
func TestCallbackParamsReadsQuery(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/callback?tempToken=t-1&code=c-1", nil)
	params := callbackParams(req)
	if params.Get("tempToken") != "t-1" {
		t.Errorf("tempToken = %q, want t-1", params.Get("tempToken"))
	}
	if params.Get("code") != "c-1" {
		t.Errorf("code = %q, want c-1", params.Get("code"))
	}
}

// TestCallbackParamsReadsPostForm 验证 POST 表单被解析。
// 这是华为门户的实际回调形态。
func TestCallbackParamsReadsPostForm(t *testing.T) {
	form := url.Values{}
	form.Set("tempToken", "t-2")
	form.Set("code", "c-2")
	req := httptest.NewRequest(http.MethodPost, "/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	params := callbackParams(req)
	if params.Get("tempToken") != "t-2" {
		t.Errorf("tempToken = %q, want t-2", params.Get("tempToken"))
	}
	if params.Get("code") != "c-2" {
		t.Errorf("code = %q, want c-2", params.Get("code"))
	}
}

// TestCallbackParamsMergesBothCarriers 验证 GET 与 POST 参数合并。
func TestCallbackParamsMergesBothCarriers(t *testing.T) {
	form := url.Values{}
	form.Set("tempToken", "t-3")
	req := httptest.NewRequest(http.MethodPost, "/callback?code=c-3", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	params := callbackParams(req)
	if params.Get("tempToken") != "t-3" || params.Get("code") != "c-3" {
		t.Errorf("params = %v, want both tempToken and code", params)
	}
}

// TestCheckCallbackSecretRejectsMismatch 验证 code 不匹配时拒绝。
func TestCheckCallbackSecretRejectsMismatch(t *testing.T) {
	ls := &loginSession{state: "st-1", secret: "secret-1"}
	params := url.Values{}
	params.Set("code", "wrong")
	if err := checkCallbackSecret(ls, params); err == nil {
		t.Fatal("want error for mismatched code, got nil")
	}
}

// TestCheckCallbackSecretAcceptsMatch 验证 code 匹配时通过。
func TestCheckCallbackSecretAcceptsMatch(t *testing.T) {
	ls := &loginSession{state: "st-1", secret: "secret-1"}
	params := url.Values{}
	params.Set("code", "secret-1")
	if err := checkCallbackSecret(ls, params); err != nil {
		t.Errorf("checkCallbackSecret: %v", err)
	}
}

// TestCheckCallbackSecretFallsBackToState 验证缺 code 时用 state 兜底。
// 手工粘贴回调 URL 的路径不该绕过身份绑定。
func TestCheckCallbackSecretFallsBackToState(t *testing.T) {
	ls := &loginSession{state: "st-1", secret: "secret-1"}
	good := url.Values{}
	good.Set("state", "st-1")
	if err := checkCallbackSecret(ls, good); err != nil {
		t.Errorf("matching state must pass: %v", err)
	}
	bad := url.Values{}
	bad.Set("state", "other")
	if err := checkCallbackSecret(ls, bad); err == nil {
		t.Fatal("want error for mismatched state, got nil")
	}
}

// TestCheckCallbackSecretWithoutSecret 验证无 secret 时放行。
// 旧会话没有 secret 字段时不能把回调全拒掉。
func TestCheckCallbackSecretWithoutSecret(t *testing.T) {
	ls := &loginSession{state: "st-1"}
	params := url.Values{}
	params.Set("code", "anything")
	if err := checkCallbackSecret(ls, params); err != nil {
		t.Errorf("checkCallbackSecret: %v", err)
	}
}

// TestCallbackPathIsDevEcoPath 验证回调路径是官方客户端的 /callback。
// 多数 OAuth 实现用 /auth/callback，但华为门户就是 /callback。
func TestCallbackPathIsDevEcoPath(t *testing.T) {
	if callbackPath != "/callback" {
		t.Errorf("callbackPath = %q, want /callback", callbackPath)
	}
}

// TestBuildLoginURL 验证授权页地址构造。
// 实测官方客户端把 code 放在授权页 query 里，回调时原样带回。
func TestBuildLoginURL(t *testing.T) {
	cfg := defaultFeatureConfig()
	got := buildLoginURL(cfg, 34567, "sec-1")
	if !strings.Contains(got, "/console/DevEcoIDE/apply") {
		t.Errorf("url = %q, want the DevEco apply page", got)
	}
	if !strings.Contains(got, "port=34567") {
		t.Errorf("url = %q, want port=34567", got)
	}
	if !strings.Contains(got, "appid=1008") {
		t.Errorf("url = %q, want appid=1008", got)
	}
	if !strings.Contains(got, "code=sec-1") {
		t.Errorf("url = %q, want code=sec-1", got)
	}
}

// TestRandomHexLength 验证随机串长度符合预期。
func TestRandomHexLength(t *testing.T) {
	if got := len(randomHex(16)); got != 32 {
		t.Errorf("randomHex(16) length = %d, want 32", got)
	}
	if randomHex(16) == randomHex(16) {
		t.Error("randomHex must not repeat")
	}
}

// TestShortStateTruncates 验证 state 在日志里被截断。
// 完整 state 落日志没有必要，也会让日志噪音变大。
func TestShortStateTruncates(t *testing.T) {
	long := strings.Repeat("a", 40)
	got := shortState(long)
	if len(got) > 16 {
		t.Errorf("shortState length = %d, want <= 16", len(got))
	}
	if shortState("short") != "short" {
		t.Error("short state must pass through")
	}
}
