package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 书签一键授权（2026-12-13）。
// 判据：token 只走 fragment + 自定义头，不进 URL；书签固定可复用；
// state 会话只能领取一次；回环 origin 不污染公网地址。

// TestBookmarkletUsesTemptokenEndpoint 验证书签调用华为取票接口。
func TestBookmarkletUsesTemptokenEndpoint(t *testing.T) {
	script := buildBookmarkletScript()
	if !strings.HasPrefix(script, "javascript:") {
		t.Fatalf("bookmarklet must start with javascript:, got %q", script)
	}
	if !strings.Contains(script, "/authrouter/auth/api/temptoken") {
		t.Error("bookmarklet must call temptoken endpoint")
	}
	if !strings.Contains(script, "Ide-Port") {
		t.Error("bookmarklet must send Ide-Port header")
	}
	if !strings.Contains(script, "credentials:'include'") {
		t.Error("bookmarklet must include credentials for logged-in cookie")
	}
	if !strings.Contains(script, "j.success===false") {
		t.Error("bookmarklet must reject error responses before treating body as token")
	}
}

// TestBookmarkletFixedNoState 验证固定书签不含一次性 state，可长期复用。
func TestBookmarkletFixedNoState(t *testing.T) {
	a := buildBookmarkletScript()
	b := buildBookmarkletScript()
	if a != b {
		t.Fatal("fixed bookmarklet must be deterministic")
	}
	if strings.Contains(a, "state=") {
		t.Error("fixed bookmarklet must not bake in state")
	}
}

// TestBookmarkletTokenInFragment 验证 token 放 fragment 而非 query。
func TestBookmarkletTokenInFragment(t *testing.T) {
	script := buildBookmarkletScript()
	if !strings.Contains(script, "#token=") {
		t.Error("token must be carried in URL fragment")
	}
	if strings.Contains(script, "?token=") {
		t.Error("token must not appear in query string")
	}
	if !strings.Contains(script, cpaOriginPlaceholder) {
		t.Error("bookmarklet must carry origin placeholder for replacement")
	}
}

// TestBookmarkletRejectsNonCNStation 验证书签取票前先校验中国站。
//
// 失败背景：用户在 sg.devecostudio.huawei.com 国际站页面点书签，
// 取到的是国际站票据，提交中国站换票得到 200 空体，回调页只报
// "non-jwt payload"。书签必须在取票前拦住非中国站页面并给出可读原因。
func TestBookmarkletRejectsNonCNStation(t *testing.T) {
	script := buildBookmarkletScript()
	for _, needle := range []string{
		"location.hostname",
		"window.siteId",
		cnStationHost,
		cnStationID,
		"只支持中国站",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("bookmarklet must guard CN station with %q", needle)
		}
	}
}

// TestBridgeURLUsesConfiguredPublicBaseURL 验证显式公网配置优先于观测 origin。
func TestBridgeURLUsesConfiguredPublicBaseURL(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = "https://observed.example.com"
	publicOriginMu.Unlock()
	setConfigForTest(featureConfig{PublicBaseURL: "https://cpa.example.com"})
	defer resetConfigForTest()
	got := bridgeURL("st-1")
	want := "https://cpa.example.com/v0/resource/plugins/" + providerName + "/login?state=st-1"
	if got != want {
		t.Errorf("bridgeURL = %q, want %q", got, want)
	}
}

// TestBridgeURLRejectsLoopbackPublicBaseURL 验证回环配置不作为用户入口。
func TestBridgeURLRejectsLoopbackPublicBaseURL(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = ""
	publicOriginMu.Unlock()
	setConfigForTest(featureConfig{PublicBaseURL: "http://127.0.0.1:8317"})
	defer resetConfigForTest()
	got := bridgeURL("st-2")
	want := "/v0/resource/plugins/" + providerName + "/login?state=st-2"
	if got != want {
		t.Errorf("bridgeURL = %q, want %q", got, want)
	}
}

// TestBridgeURLFallsBackToObservedOrigin 验证无配置时用观测到的公网 origin。
func TestBridgeURLFallsBackToObservedOrigin(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = "https://observed.example.com"
	publicOriginMu.Unlock()
	setConfigForTest(featureConfig{})
	defer resetConfigForTest()
	got := bridgeURL("st-3")
	want := "https://observed.example.com/v0/resource/plugins/" + providerName + "/login?state=st-3"
	if got != want {
		t.Errorf("bridgeURL = %q, want %q", got, want)
	}
}

// TestBridgeURLNoAbsoluteOrigin 验证既无配置也无观测时回退相对地址。
func TestBridgeURLNoAbsoluteOrigin(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = ""
	publicOriginMu.Unlock()
	setConfigForTest(featureConfig{})
	defer resetConfigForTest()
	got := bridgeURL("st-4")
	want := "/v0/resource/plugins/" + providerName + "/login?state=st-4"
	if got != want {
		t.Errorf("bridgeURL = %q, want %q", got, want)
	}
}

// TestBridgeScriptHasState 验证一次性脚本带 state 兜底。
func TestBridgeScriptHasState(t *testing.T) {
	script := buildBridgeScript("abc123")
	if !strings.Contains(script, "?state=abc123") {
		t.Errorf("one-shot script must include state, got %q", script)
	}
}

// TestJsStringEscape 验证 state 被安全嵌入脚本字面量。
func TestJsStringEscape(t *testing.T) {
	if got := jsStringEscape("a'b<c"); got != "a\\'b\\x3cc" {
		t.Errorf("jsStringEscape = %q, want a\\'b\\x3cc", got)
	}
}

// TestJsLiteral 验证脚本被编码为可安全嵌入 HTML 的字面量。
func TestJsLiteral(t *testing.T) {
	got := jsLiteral("</script>")
	if strings.Contains(got, "</") {
		t.Errorf("jsLiteral must escape closing tag, got %q", got)
	}
}

// TestBridgeSessionLifecycle 验证会话登记、领取与一次性消费。
func TestBridgeSessionLifecycle(t *testing.T) {
	state := newBridgeSession()
	if !validBridgeState(state) {
		t.Fatal("new session must be valid")
	}
	ad := pluginapi.AuthData{FileName: "deveco-u.json"}
	rec := bridgeAuthRecord{authFile: "deveco-u.json", auth: ad, label: "test"}
	if !markBridgeSaved(state, rec) {
		t.Fatal("markBridgeSaved must succeed for valid session")
	}
	first := bridgePoll(state)
	if !first.ok || first.auth == nil || first.auth.FileName != "deveco-u.json" {
		t.Fatalf("first poll must return auth, got %+v", first)
	}
	consumeBridgeSession(state)
	second := bridgePoll(state)
	if second.auth != nil {
		t.Error("second poll must not return auth after consume")
	}
}

// TestAdoptPendingBridgeSession 验证固定书签认领最近的待完成会话。
func TestAdoptPendingBridgeSession(t *testing.T) {
	s1 := newBridgeSession()
	s2 := newBridgeSession()
	ad := pluginapi.AuthData{FileName: "deveco-adopt.json"}
	rec := bridgeAuthRecord{authFile: "deveco-adopt.json", auth: ad, label: "adopt"}
	if !adoptPendingBridgeSession(rec) {
		t.Fatal("adopt must find a pending session")
	}
	first := bridgePoll(s1)
	second := bridgePoll(s2)
	if (first.auth == nil) == (second.auth == nil) {
		t.Error("exactly one pending session should be adopted")
	}
	if s1 == s2 {
		t.Fatal("two sessions must differ")
	}
}

// TestIsLoopbackHost 验证回环地址判定，避免自测污染公网 origin。
func TestIsLoopbackHost(t *testing.T) {
	for _, h := range []string{
		"127.0.0.1", "localhost:8317", "::1", "0.0.0.0",
		"127.0.0.2:8317", "[::1]:8317", "0.0.0.0:8317",
	} {
		if !isLoopbackHost(h) {
			t.Errorf("%q must be loopback", h)
		}
	}
	for _, h := range []string{"cpa.example.com", "cpa.example.com:443", "10.0.0.5"} {
		if isLoopbackHost(h) {
			t.Errorf("%q must not be loopback", h)
		}
	}
}

// TestRememberPublicOrigin 验证公网 origin 记录与回环不覆盖。
func TestRememberPublicOrigin(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = ""
	publicOriginMu.Unlock()
	h := http.Header{}
	h.Set("X-Forwarded-Host", "cpa.example.com")
	h.Set("X-Forwarded-Proto", "https")
	rememberPublicOrigin(h)
	if got := currentPublicOrigin(); got != "https://cpa.example.com" {
		t.Errorf("origin = %q, want https://cpa.example.com", got)
	}
	loopback := http.Header{}
	loopback.Set("Host", "127.0.0.1:8317")
	rememberPublicOrigin(loopback)
	if got := currentPublicOrigin(); got != "https://cpa.example.com" {
		t.Errorf("loopback must not override origin, got %q", got)
	}
}

// TestRememberPublicOriginSkipsLoopbackOnly 验证只有回环来源时不产生公网 origin。
func TestRememberPublicOriginSkipsLoopbackOnly(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = ""
	publicOriginMu.Unlock()
	loopback := http.Header{}
	loopback.Set("Host", "127.0.0.1:8317")
	rememberPublicOrigin(loopback)
	if got := currentPublicOrigin(); got != "" {
		t.Errorf("loopback-only request must not record origin, got %q", got)
	}
}

// TestNormalizeOriginRejectsInvalid 验证非 http(s) 与无主机名都被拒绝。
func TestNormalizeOriginRejectsInvalid(t *testing.T) {
	for _, raw := range []string{"", "ftp://cpa.example.com", "cpa.example.com", "http://", "http://127.0.0.1:8317"} {
		if got := normalizeOrigin(raw); got != "" {
			t.Errorf("normalizeOrigin(%q) = %q, want empty", raw, got)
		}
	}
	if got := normalizeOrigin("https://cpa.example.com/"); got != "https://cpa.example.com" {
		t.Errorf("normalizeOrigin = %q, want https://cpa.example.com", got)
	}
}

// TestHandleStartLoginReturnsPublicBridgeURL 验证宿主授权入口返回用户可访问的公网地址。
//
// 宿主下发的 BaseURL 是服务端回调地址（生产恒为 127.0.0.1），
// 插件若把它当用户入口，弹窗里的链接用户就打不开。
func TestHandleStartLoginReturnsPublicBridgeURL(t *testing.T) {
	publicOriginMu.Lock()
	publicOrigin = ""
	publicOriginMu.Unlock()
	setConfigForTest(featureConfig{PublicBaseURL: "https://cpa.example.com"})
	defer resetConfigForTest()

	raw, err := json.Marshal(pluginapi.AuthLoginStartRequest{
		Provider: providerName,
		BaseURL:  "http://127.0.0.1:8317/v8/management/oauth/callback",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out, err := handleStartLogin(raw)
	if err != nil {
		t.Fatalf("handleStartLogin: %v", err)
	}
	var resp struct {
		OK     bool `json:"ok"`
		Result struct {
			URL string
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.OK {
		t.Fatal("handleStartLogin must return ok envelope")
	}
	if !strings.HasPrefix(resp.Result.URL, "https://cpa.example.com/v0/resource/plugins/") {
		t.Errorf("url = %q, want public bridge url", resp.Result.URL)
	}
	if strings.Contains(resp.Result.URL, "127.0.0.1") {
		t.Errorf("url must not point at the loopback callback base, got %q", resp.Result.URL)
	}
}

// TestBridgeCallbackShellNoTokenInQuery 验证回调页只从 fragment 读取 token。
func TestBridgeCallbackShellNoTokenInQuery(t *testing.T) {
	resp := bridgeCallbackShell("st-1", "")
	body := string(resp.Body)
	if !strings.Contains(body, "location.hash") {
		t.Error("callback shell must read token from location.hash")
	}
	if !strings.Contains(body, bridgeTokenHeader) {
		t.Error("callback shell must send token via custom header")
	}
}

// TestBridgePageShowsSteps 验证引导页给出书签安装步骤。
func TestBridgePageShowsSteps(t *testing.T) {
	state := newBridgeSession()
	resp := handleLoginBridge(state)
	body := string(resp.Body)
	if !strings.Contains(body, "DevEco 一键授权") {
		t.Error("bridge page must show bookmarklet link")
	}
	if !strings.Contains(body, "书签栏") {
		t.Error("bridge page must instruct dragging to bookmark bar")
	}
}

// TestLoginCallbackQueryState 验证 state 从 query 中提取，token 从头提取。
func TestLoginCallbackHeaders(t *testing.T) {
	q := url.Values{}
	q.Set("state", newBridgeSession())
	req := pluginapi.ManagementRequest{
		Method:  http.MethodGet,
		Path:    "/v0/resource/plugins/" + providerName + bridgeCallbackPath,
		Query:   q,
		Headers: http.Header{},
	}
	// 无 token 无错误：应返回接收页，不触发换票。
	resp := handleLoginCallback(req)
	if !strings.Contains(string(resp.Body), "正在接收票据") {
		t.Error("first callback must return shell page")
	}
}
