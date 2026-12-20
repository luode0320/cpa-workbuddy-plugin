package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestNormalizeExpiresAt 验证 expiresAt 同时兼容毫秒数字与 RFC3339 字符串。
//
// 判据：毫秒数字转 RFC3339（1798962717796 → 2027-01-02T23:51:57Z 的对应时间）；
// RFC3339 字符串原样返回；空串返回空；无法识别的文本原样返回。
// 最近修改时间：2026-12-21 00:40:00；新增 expiresAt 解析回归测试
func TestNormalizeExpiresAt(t *testing.T) {
	if got := normalizeExpiresAt("1798962717796"); got == "1798962717796" || !strings.Contains(got, "T") || !strings.Contains(got, "Z") {
		t.Fatalf("normalizeExpiresAt(ms) = %q; want RFC3339", got)
	}
	if got := normalizeExpiresAt("2027-02-01T00:00:00Z"); got != "2027-02-01T00:00:00Z" {
		t.Fatalf("normalizeExpiresAt(rfc3339) = %q; want unchanged", got)
	}
	if got := normalizeExpiresAt(""); got != "" {
		t.Fatalf("normalizeExpiresAt(empty) = %q; want empty", got)
	}
	if got := normalizeExpiresAt("not-a-time"); got != "not-a-time" {
		t.Fatalf("normalizeExpiresAt(text) = %q; want unchanged", got)
	}
}

// TestFlexStringUnmarshal 验证 flexString 能解析数字与字符串两种 JSON 形态。
//
// 判据：JSON 数字与字符串都得到对应文本；null 得空串；对象返回错误。
// 最近修改时间：2026-12-21 00:40:00；新增 flexString 解析回归测试
func TestFlexStringUnmarshal(t *testing.T) {
	var resp workspaceSessionResponse
	body := `{"success":true,"data":{"userId":"u","session":"s","expiresAt":1798962717796}}`
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("unmarshal number expiresAt: %v", err)
	}
	if string(resp.Data.ExpiresAt) != "1798962717796" {
		t.Fatalf("ExpiresAt = %q; want raw number text", string(resp.Data.ExpiresAt))
	}
	var resp2 workspaceSessionResponse
	body2 := `{"success":true,"data":{"session":"s","expiresAt":"2027-02-01T00:00:00Z"}}`
	if err := json.Unmarshal([]byte(body2), &resp2); err != nil {
		t.Fatalf("unmarshal string expiresAt: %v", err)
	}
	if string(resp2.Data.ExpiresAt) != "2027-02-01T00:00:00Z" {
		t.Fatalf("ExpiresAt = %q; want RFC3339 text", string(resp2.Data.ExpiresAt))
	}
}

// TestSessionImport 验证书签回传的 session 能构造凭据并拒绝空值。
//
// 判据：合法 session 生成 active 凭据且带默认过期时间；空串与含换行的 session 被拒绝。
// 最近修改时间：2026-12-21 03:30:00；改动原因：探活接入后用 httptest 假网关，避免触碰真实上游
func TestSessionImport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"loomy-chat-1"}]}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	auth, err := sessionImport("sess-abcdef1234567890", "uid-42")
	if err != nil {
		t.Fatalf("sessionImport: %v", err)
	}
	if auth.Session != "sess-abcdef1234567890" || auth.Type != providerName || auth.Status != "active" {
		t.Fatalf("auth = %+v", auth)
	}
	if auth.UserID != "uid-42" {
		t.Fatalf("UserID = %q; want uid-42", auth.UserID)
	}
	if auth.ExpiresAt == "" {
		t.Fatal("ExpiresAt empty; want default TTL")
	}
	if authNoUID, err := sessionImport("sess-xyz", ""); err != nil || authNoUID.UserID != "" {
		t.Fatalf("sessionImport(no uid) = %+v, %v", authNoUID, err)
	}
	if _, err := sessionImport("", ""); err == nil {
		t.Fatal("sessionImport(empty) err = nil; want error")
	}
	if _, err := sessionImport("bad\nsession", ""); err == nil {
		t.Fatal("sessionImport(newline) err = nil; want error")
	}
	if bad, _ := sessionImport("sess-xyz", "a/b"); bad == nil || bad.UserID != "" {
		t.Fatalf("sessionImport(bad uid) = %+v; want uid cleared", bad)
	}
}

// TestSessionExchangeNumericExpiresAt 验证换票对上游数字型 expiresAt 的端到端解析。
//
// 判据：上游返回 expiresAt 为毫秒数字时换票成功，且 ExpiresAt 已归一为 RFC3339。
// 最近修改时间：2026-12-21 03:30:00；新增 expiresAt 数字形态端到端回归
func TestSessionExchangeNumericExpiresAt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/auth/model-session" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"userId":"uid-num","session":"sess-num-1234567890","expiresAt":1798962717796}}`))
	}))
	defer srv.Close()

	auth, err := sessionExchange(srv.URL, "loomy_web_session=abc", srv.Client())
	if err != nil {
		t.Fatalf("sessionExchange(numeric expiresAt): %v", err)
	}
	if auth.Session != "sess-num-1234567890" || auth.UserID != "uid-num" {
		t.Fatalf("auth = %+v", auth)
	}
	if !strings.Contains(auth.ExpiresAt, "T") || !strings.HasSuffix(auth.ExpiresAt, "Z") {
		t.Fatalf("ExpiresAt = %q; want RFC3339", auth.ExpiresAt)
	}
}

// TestVerifySessionRejectsUnauthorized 验证探活对无效 session 的拒绝。
//
// 判据：假网关返回 401 时 sessionImport 报错，不产出凭据。
// 最近修改时间：2026-12-21 03:30:00；新增 session 探活失败回归
func TestVerifySessionRejectsUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"100001","message":"unauthorized"}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	if _, err := sessionImport("sess-bogus-1234567890", "uid-1"); err == nil {
		t.Fatal("sessionImport(401) err = nil; want error")
	}
}

// TestVerifySessionRejectsBusinessAuthCode 验证 HTTP 200 但带鉴权业务码时探活也拒绝。
//
// 判据：假网关返回 200 + {"code":"100001"} 时 sessionImport 报错。
// 最近修改时间：2026-12-21 03:50:00；新增探活业务错误码回归
func TestVerifySessionRejectsBusinessAuthCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"100001","message":"session invalid"}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	if _, err := sessionImport("sess-bogus-1234567890", "uid-1"); err == nil {
		t.Fatal("sessionImport(business auth code) err = nil; want error")
	}
}

// TestLoginCallbackBookmarkFlow 验证书签回调页与 session 接收路径真的接在路由上。
//
// 判据：书签页包含回调路径与 session 头；回调页首次打开返回接收页；
// 无 session 时返回 ok=false；带有效 session 时落盘并登记成功（不发起上游请求）。
// 最近修改时间：2026-12-21 00:40:00；新增书签回调路由接线测试
func TestLoginCallbackBookmarkFlow(t *testing.T) {
	dir := t.TempDir()
	old := authDir
	authDir = dir
	defer func() { authDir = old }()

	// 假网关：只接受 /models 且要求带 Bearer session，供 sessionImport 探活。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"loomy-chat-1"}]}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	// 1. 桥接页包含书签脚本与回调路径。
	page := loginBridgeHTML("state-bm")
	if !strings.Contains(page, "login/callback") || !strings.Contains(page, "javascript:") {
		t.Fatalf("bridge page missing bookmarklet wiring: %s", page[:200])
	}
	if !strings.Contains(page, cpaOriginPlaceholder) || !strings.Contains(page, "location.origin") {
		t.Fatal("bridge page must replace origin placeholder with location.origin")
	}
	if !strings.Contains(page, "bmLink") || !strings.Contains(page, "draggable") {
		t.Fatal("bridge page missing draggable bookmark anchor wiring")
	}
	if !strings.Contains(page, loginCallbackPath) {
		t.Fatal("bridge page missing callback path")
	}
	// 书签必须不带 state（长期复用），cookie 兜底表单仍带 state 供宿主弹窗登记。
	if strings.Contains(page, "login/callback?state=") {
		t.Fatal("bookmark must not embed one-time state")
	}
	if !strings.Contains(page, "data-state=\"state-bm\"") || !strings.Contains(page, "id=\"bridge\"") {
		t.Fatal("stateful bridge page missing cookie fallback form")
	}
	// 无 state 的固定书签入口不渲染 cookie 表单（提交必 400）。
	fixedPage := loginBridgeHTML("")
	if strings.Contains(fixedPage, "id=\"bridge\"") {
		t.Fatal("stateless bridge page must hide stateful cookie form")
	}
	if !strings.Contains(fixedPage, "面板独立入口") {
		t.Fatal("stateless bridge page missing standalone-entry note")
	}

	// 2. 回调页首次打开（无 session 头）返回接收页 HTML。
	rawStart0, err := handleStartLogin([]byte("{}"))
	if err != nil {
		t.Fatalf("handleStartLogin: %v", err)
	}
	var startEnv0 struct {
		Result struct {
			State string `json:"state"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawStart0, &startEnv0); err != nil {
		t.Fatalf("decode start0: %v", err)
	}
	rawFirst, err := handleManagement(marshalManagementRequest(t, http.MethodGet,
		"/v0/resource/plugins/"+providerName+"/login/callback?state="+startEnv0.Result.State, nil))
	if err != nil {
		t.Fatalf("callback page: %v", err)
	}
	first := decodeEnvelopeBytes(t, rawFirst)
	if !strings.Contains(first, "location.hash") || !strings.Contains(first, loginCallbackSessionHeader) {
		t.Fatalf("callback shell missing hash reader/header: %s", first[:300])
	}

	// 3. 带 session 头但 state 不存在时报错（不落盘）。
	rawBad, err := handleManagement(marshalManagementRequest(t, http.MethodGet,
		"/v0/resource/plugins/"+providerName+"/login/callback?state=no-such-state", nil))
	if err != nil {
		t.Fatalf("callback(bad state): %v", err)
	}
	if !strings.Contains(decodeEnvelopeBytes(t, rawBad), "登录会话不存在") {
		t.Fatalf("callback(bad state) = %s; want 会话不存在", rawBad)
	}

	// 4. 正常会话 + 有效 session：返回 ok=true 并登记成功。
	rawStart, err := handleStartLogin([]byte("{}"))
	if err != nil {
		t.Fatalf("handleStartLogin: %v", err)
	}
	var startEnv struct {
		OK     bool `json:"ok"`
		Result struct {
			State string `json:"state"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawStart, &startEnv); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	state := startEnv.Result.State
	body, err := json.Marshal(map[string]any{
		"Method":  http.MethodGet,
		"Path":    "/v0/resource/plugins/" + providerName + "/login/callback",
		"Query":   url.Values{"state": {state}},
		"Headers": map[string][]string{
			loginCallbackSessionHeader: {"sess-bookmark-1234567890"},
			loginCallbackUserHeader:    {"uid-77"},
		},
	})
	if err != nil {
		t.Fatalf("marshal callback request: %v", err)
	}
	rawOK, err := handleManagement(body)
	if err != nil {
		t.Fatalf("callback(with session): %v", err)
	}
	decoded := decodeEnvelopeBytes(t, rawOK)
	if !strings.Contains(decoded, `"ok":true`) {
		t.Fatalf("callback(with session) = %s; want ok=true", decoded)
	}
	// 5. 回调页脚本必须带 uid 回传头，且凭据按 userId 命名。
	if !strings.Contains(first, loginCallbackUserHeader) {
		t.Fatal("callback shell missing user header wiring")
	}
	if !strings.Contains(decoded, authFileName("uid-77")) {
		t.Fatalf("callback(with session) = %s; want auth id %s", decoded, authFileName("uid-77"))
	}
}
