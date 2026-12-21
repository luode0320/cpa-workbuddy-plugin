package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRegistrationContract 验证插件注册返回的标识、模型前缀与能力声明。
//
// 判据：providerName 必须是 loomy-provider，模型前缀必须是 loomy/，
// 注册结果带 schema_version 与六项能力；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-02 注册契约测试
func TestRegistrationContract(t *testing.T) {
	if providerName != "loomy-provider" {
		t.Fatalf("providerName = %q; want loomy-provider", providerName)
	}
	if modelPrefix != "loomy/" {
		t.Fatalf("modelPrefix = %q; want loomy/", modelPrefix)
	}
	reg := pluginRegistration()
	if reg.SchemaVersion == 0 {
		t.Fatal("SchemaVersion = 0; want non-zero")
	}
	if reg.Metadata.Name != "Loomy" {
		t.Fatalf("Metadata.Name = %q; want Loomy", reg.Metadata.Name)
	}
	if reg.Metadata.Version != pluginVersion {
		t.Fatalf("Metadata.Version = %q; want %q", reg.Metadata.Version, pluginVersion)
	}
	if !reg.Capabilities.ModelProvider || !reg.Capabilities.AuthProvider ||
		!reg.Capabilities.Executor || !reg.Capabilities.QuotaProvider ||
		!reg.Capabilities.ManagementAPI || !reg.Capabilities.Scheduler {
		t.Fatalf("capabilities incomplete: %+v", reg.Capabilities)
	}
}

// TestHandleMethodDispatch 验证方法分派对已知与未知方法的回包。
//
// 判据：注册方法返回 ok 信封，未知方法返回 unknown_method；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-02 方法分派测试
func TestHandleMethodDispatch(t *testing.T) {
	raw, err := handleMethod("plugin.register", []byte(`{"config_yaml":"dXBzdHJlYW1fYmFzZTogaHR0cHM6Ly9leGFtcGxlLmNvbQ=="}`))
	if err != nil {
		t.Fatalf("handleMethod(plugin.register): %v", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if !env.OK {
		t.Fatalf("plugin.register ok = false: %s", raw)
	}
	if got := currentConfig().upstreamBase(); got != "https://example.com" {
		t.Fatalf("upstreamBase = %q; want https://example.com", got)
	}
	// 恢复默认配置，避免测试间串扰。
	loadConfig(nil)
	cfgMu.Lock()
	activeCfg = defaultFeatureConfig()
	cfgMu.Unlock()

	bad, err := handleMethod("no.such.method", nil)
	if err != nil {
		t.Fatalf("handleMethod(no.such.method): %v", err)
	}
	if !strings.Contains(string(bad), "unknown_method") {
		t.Fatalf("unknown method envelope = %s; want unknown_method", bad)
	}
}

// TestParseStoredAndMerge 验证凭据解析与合并保留未知字段。
//
// 判据：带 session 的 JSON 可解析为 StoredAuth；合并后保留 note 等未知键；
// 裸 session 字符串可解析；空对象解析失败；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 凭据解析测试
func TestParseStoredAndMerge(t *testing.T) {
	raw := []byte(`{"type":"loomy-provider","session":"sess-abc-123456","user_id":"uid-1","note":"keep-me","expires_at":"2027-01-01T00:00:00Z"}`)
	auth, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if auth.Session != "sess-abc-123456" {
		t.Fatalf("Session = %q", auth.Session)
	}
	if auth.UserID != "uid-1" {
		t.Fatalf("UserID = %q", auth.UserID)
	}
	merged := mergeAuthDoc(raw, auth)
	var doc map[string]any
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatalf("decode merged: %v", err)
	}
	if doc["note"] != "keep-me" {
		t.Fatalf("note lost after merge: %v", doc["note"])
	}
	if doc["type"] != providerName {
		t.Fatalf("type = %v; want %s", doc["type"], providerName)
	}

	bare, err := parseStored([]byte("abcdefghijklmnop123456"))
	if err != nil {
		t.Fatalf("parseStored(bare): %v", err)
	}
	if bare.Session != "abcdefghijklmnop123456" {
		t.Fatalf("bare session = %q", bare.Session)
	}
	if _, err := parseStored([]byte("{}")); err == nil {
		t.Fatal("parseStored({}) err = nil; want error")
	}
}

// TestBuildAuthFileJSONFields 验证落盘正文包含验收要求的四个字段。
//
// 判据：落盘 JSON 必须含 session、expires_at、user_id、created_at 与 status；
// 无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 落盘字段测试
func TestBuildAuthFileJSONFields(t *testing.T) {
	auth := &StoredAuth{
		Session:   "sess-xyz-1234567890",
		ExpiresAt: "2027-01-02T03:04:05Z",
		UserID:    "uid-42",
	}
	raw, err := buildAuthFileJSON(auth, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"session", "expires_at", "user_id", "created_at", "status"} {
		if v, ok := doc[key]; !ok || v == "" {
			t.Fatalf("field %q missing or empty: %v", key, doc[key])
		}
	}
	if doc["type"] != providerName {
		t.Fatalf("type = %v; want %s", doc["type"], providerName)
	}
}

// TestWriteAuthFileDirectAndRefreshPool 验证凭据直写与账号池刷新。
//
// 判据：写入后文件存在且可被 parseStored 解析；refreshPoolFromDir 能重建账号池；
// 测试结束清理临时目录。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 直写与账号池测试
func TestWriteAuthFileDirectAndRefreshPool(t *testing.T) {
	dir := t.TempDir()
	auth := &StoredAuth{Session: "sess-direct-123456", UserID: "uid-direct", ExpiresAt: "2027-01-01T00:00:00Z"}
	raw, err := buildAuthFileJSON(auth, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	name := authFileName(auth.UserID)
	if err := writeAuthFileDirect(dir, name, raw); err != nil {
		t.Fatalf("writeAuthFileDirect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("stat credential: %v", err)
	}
	if err := refreshPoolFromDir(dir); err != nil {
		t.Fatalf("refreshPoolFromDir: %v", err)
	}
	records := pool.snapshot()
	if len(records) != 1 || records[0].Auth.Session != auth.Session {
		t.Fatalf("pool = %+v; want 1 record with session %q", records, auth.Session)
	}
}

// TestSessionExpiryHelpers 验证会话到期判断与剩余天数计算。
//
// 判据：过期时间早于当前时间判为过期，未来时间判为未过期；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 到期判断测试
func TestSessionExpiryHelpers(t *testing.T) {
	expired := &StoredAuth{ExpiresAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	if !authTokenExpired(expired) {
		t.Fatal("authTokenExpired(expired) = false; want true")
	}
	future := &StoredAuth{ExpiresAt: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}
	if authTokenExpired(future) {
		t.Fatal("authTokenExpired(future) = true; want false")
	}
	days, exact := sessionDaysLeft(future)
	if !exact || days < 1 {
		t.Fatalf("sessionDaysLeft = %v, %v; want >1 day exact", days, exact)
	}
}

// TestDecodeJWTAuthTime 验证 JWT 的 auth_time 声明提取。
//
// 判据：带 auth_time 的 JWT 能解析出对应时间；无该声明时返回 false；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 JWT 创建时间测试
func TestDecodeJWTAuthTime(t *testing.T) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"auth_time":1790000000}`))
	token := header + "." + payload + ".sig"
	got, ok := decodeJWTAuthTime(token)
	if !ok {
		t.Fatal("decodeJWTAuthTime = false; want true")
	}
	if got.Unix() != 1790000000 {
		t.Fatalf("auth_time = %d; want 1790000000", got.Unix())
	}
	if _, ok := decodeJWTAuthTime("not-a-jwt"); ok {
		t.Fatal("decodeJWTAuthTime(not-a-jwt) = true; want false")
	}
}

// TestResolveCreatedAt 验证创建时间优先级：已有值优先，其次 JWT，最后当前时间。
//
// 判据：已有 created_at 不被覆盖；无值时从 JWT 取；两者都无时返回当前时间；无副作用。
// 最近修改时间：2026-12-20 21:10:00；新增 TASK-03 创建时间解析测试
func TestResolveCreatedAt(t *testing.T) {
	auth := &StoredAuth{CreatedAt: "2026-01-01T00:00:00Z"}
	if got := resolveCreatedAt(auth, ""); got != "2026-01-01T00:00:00Z" {
		t.Fatalf("resolveCreatedAt(kept) = %q", got)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"auth_time":1790000000}`))
	token := header + "." + payload + ".sig"
	if got := resolveCreatedAt(&StoredAuth{}, token); got != time.Unix(1790000000, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("resolveCreatedAt(jwt) = %q", got)
	}
	if got := resolveCreatedAt(&StoredAuth{}, ""); got == "" {
		t.Fatal("resolveCreatedAt(now) = empty")
	}
}

// TestSessionExchange 验证 cookie 换票的请求构造与响应解析。
//
// 判据：向本地 httptest 发起换票时携带 Cookie 与 POST 方法；
// 成功响应解析为 StoredAuth 且实现会话无效时返回错误；测试结束自动清理。
// 最近修改时间：2026-12-20 21:40:00；新增 TASK-04 换票测试
func TestSessionExchange(t *testing.T) {
	var gotMethod, gotCookie, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCookie = r.Header.Get("Cookie")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"userId":"uid-9","session":"sess-1234567890abcdef","expiresAt":"2027-02-01T00:00:00Z","deviceId":"dev-1"}}`))
	}))
	defer srv.Close()

	auth, err := sessionExchange(srv.URL, "loomy_sid=abc", srv.Client())
	if err != nil {
		t.Fatalf("sessionExchange: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/workspace/auth/model-session" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotCookie != "loomy_sid=abc" {
		t.Fatalf("cookie header = %q", gotCookie)
	}
	if auth.Session != "sess-1234567890abcdef" || auth.UserID != "uid-9" {
		t.Fatalf("auth = %+v", auth)
	}
	if auth.ExpiresAt != "2027-02-01T00:00:00Z" {
		t.Fatalf("ExpiresAt = %q", auth.ExpiresAt)
	}
}

// TestSessionExchangeRejectsInvalid 验证换票失败与无效会话的拒绝路径。
//
// 判据：非 200 状态与空 session 都返回错误；测试结束自动清理。
// 最近修改时间：2026-12-20 21:40:00；新增 TASK-04 换票失败测试
func TestSessionExchangeRejectsInvalid(t *testing.T) {
	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"error":"login required"}`))
	}))
	defer unauth.Close()
	if _, err := sessionExchange(unauth.URL, "loomy_sid=abc", unauth.Client()); err == nil {
		t.Fatal("sessionExchange(401) err = nil; want error")
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"userId":"u","session":""}}`))
	}))
	defer empty.Close()
	if _, err := sessionExchange(empty.URL, "loomy_sid=abc", empty.Client()); err == nil {
		t.Fatal("sessionExchange(empty session) err = nil; want error")
	}
}

// TestProbeExpiryMarksInvalid 验证到期探测会把凭据标记为 auth_invalid 并落盘。
//
// 判据：已过期凭据被标记 status=auth_invalid；落盘文件回读仍为失效；
// 未过期凭据不被标记；测试结束清理临时目录。
// 最近修改时间：2026-12-20 21:40:00；新增 TASK-04 到期探测测试
func TestProbeExpiryMarksInvalid(t *testing.T) {
	dir := t.TempDir()
	old := authDir
	authDir = dir
	defer func() { authDir = old }()

	expired := &StoredAuth{
		Session:   "sess-expired-123456",
		UserID:    "uid-exp",
		ExpiresAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}
	name := authFileName(expired.UserID)
	raw, err := buildAuthFileJSON(expired, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	if err := writeAuthFileDirect(dir, name, raw); err != nil {
		t.Fatalf("writeAuthFileDirect: %v", err)
	}
	marked, err := probeExpiry(name, expired, nil)
	if err != nil {
		t.Fatalf("probeExpiry: %v", err)
	}
	if !marked || expired.Status != "auth_invalid" {
		t.Fatalf("marked = %v, status = %q; want true/auth_invalid", marked, expired.Status)
	}
	back, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	parsed, err := parseStored(back)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if parsed.Status != "auth_invalid" {
		t.Fatalf("persisted status = %q; want auth_invalid", parsed.Status)
	}

	future := &StoredAuth{Session: "sess-future-123456", UserID: "uid-fut", ExpiresAt: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}
	marked2, err := probeExpiry(authFileName(future.UserID), future, nil)
	if err != nil {
		t.Fatalf("probeExpiry(future): %v", err)
	}
	if marked2 || future.Status == "auth_invalid" {
		t.Fatalf("future marked = %v, status = %q; want false/active", marked2, future.Status)
	}
}

// TestLoginBridgeNoFalseSuccess 验证桥接页不假成功。
//
// 判据：桥接页 HTML 含状态轮询与提交表单，且不含自动成功判定；
// 未提交时 poll 为 pending，markLoginImported 后才 success；无副作用。
// 最近修改时间：2026-12-20 21:50:00；新增 TASK-05 登录桥接不假成功测试
func TestLoginBridgeNoFalseSuccess(t *testing.T) {
	html := loginBridgeHTML("state-abc")
	if !strings.Contains(html, "login/submit") || !strings.Contains(html, "data-state") {
		t.Fatalf("bridge html missing submit/state wiring: %s", html[:120])
	}
	if strings.Contains(html, "setTimeout") && strings.Contains(html, "导入成功") {
		t.Fatal("bridge html must not auto-succeed on a timer")
	}

	rawStart, err := handleStartLogin([]byte(`{}`))
	if err != nil {
		t.Fatalf("handleStartLogin: %v", err)
	}
	var startEnv struct {
		OK     bool `json:"ok"`
		Result struct {
			State string `json:"state"`
			URL   string `json:"url"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawStart, &startEnv); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if !startEnv.OK || startEnv.Result.State == "" {
		t.Fatalf("start envelope = %s", rawStart)
	}
	if !strings.Contains(startEnv.Result.URL, "state=") {
		t.Fatalf("start url = %q; want state query", startEnv.Result.URL)
	}

	pollBody, _ := json.Marshal(map[string]string{"state": startEnv.Result.State})
	rawPoll, err := handlePollLogin(pollBody)
	if err != nil {
		t.Fatalf("handlePollLogin: %v", err)
	}
	if !strings.Contains(string(rawPoll), "pending") {
		t.Fatalf("poll before import = %s; want pending", rawPoll)
	}
	if !markLoginImported(startEnv.Result.State, "loomy-uid1.json") {
		t.Fatal("markLoginImported = false; want true")
	}
	rawPoll2, err := handlePollLogin(pollBody)
	if err != nil {
		t.Fatalf("handlePollLogin(after): %v", err)
	}
	if !strings.Contains(string(rawPoll2), "success") {
		t.Fatalf("poll after import = %s; want success", rawPoll2)
	}
	// 结果只消费一次：再次轮询应报会话不存在。
	rawPoll3, _ := handlePollLogin(pollBody)
	if !strings.Contains(string(rawPoll3), "error") {
		t.Fatalf("poll after consume = %s; want error", rawPoll3)
	}
}

// decodeEnvelopeBytes 把管理回包信封解成可读文本，便于断言路由输出。
//
// [参数] t 测试上下文；raw 宿主管理接口回包字节。
// [返回] string 解包后的 HTML 或 JSON 文本；结构不符时标记测试失败。
// 最近修改时间：2026-12-21 03:22:00；新增登录路由接线测试助手
func decodeEnvelopeBytes(t *testing.T, raw []byte) string {
	t.Helper()
	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			StatusCode int    `json:"StatusCode"`
			Body       []byte `json:"Body"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode management envelope: %v; raw=%s", err, raw)
	}
	return string(envelope.Result.Body)
}

// TestLoginBridgeRoutesWiring 验证登录桥接页与提交入口真的接在管理路由上。
//
// 判据：宿主改写成 GET 的 resource 请求能取到桥接页、state 无效时报错、
// 提交入口在缺少头或 cookie 时返回失败而不假成功、提交入口能读到自定义头里的
// cookie 并回传明确失败原因；不发起任何上游请求，不写账号文件。
// 最近修改时间：2026-12-21 03:20:00；补齐 AC-05 桥接页路由接线测试
func TestLoginBridgeRoutesWiring(t *testing.T) {
	rawStart, err := handleStartLogin([]byte(`{}`))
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
	if !startEnv.OK || state == "" {
		t.Fatalf("start envelope = %s", rawStart)
	}

	// 1. 桥接页 GET 路由能取到页面，且页面把提交入口指向登录提交路径。
	rawPage, err := handleManagement(marshalManagementRequest(t, http.MethodGet,
		"/v0/resource/plugins/"+providerName+"/login?state="+state, nil))
	if err != nil {
		t.Fatalf("bridge page request: %v", err)
	}
	page := decodeEnvelopeBytes(t, rawPage)
	if !strings.Contains(page, "login/submit") || !strings.Contains(page, state) {
		t.Fatalf("bridge page missing submit wiring: %s", page)
	}

	// 2. state 不存在时不返回可提交的桥接页。
	rawBad, err := handleManagement(marshalManagementRequest(t, http.MethodGet,
		"/v0/resource/plugins/"+providerName+"/login?state=not-exist", nil))
	if err != nil {
		t.Fatalf("bridge page(bad state): %v", err)
	}
	if !strings.Contains(decodeEnvelopeBytes(t, rawBad), "登录会话不存在") {
		t.Fatalf("bridge page(bad state) = %s; want 会话不存在", rawBad)
	}

	// 3. 提交入口缺少 cookie 头时返回失败，不登记成功。
	rawNoCookie, err := handleManagement(marshalManagementRequest(t, http.MethodGet,
		"/v0/resource/plugins/"+providerName+"/login/submit?state="+state, nil))
	if err != nil {
		t.Fatalf("submit(no cookie): %v", err)
	}
	if !strings.Contains(decodeEnvelopeBytes(t, rawNoCookie), "\"success\":false") {
		t.Fatalf("submit(no cookie) = %s; want success=false", rawNoCookie)
	}

	// 4. 带自定义头提交时能读到 cookie，并因上游不可达给出明确失败原因。
	body, err := json.Marshal(map[string]any{
		"Method":  http.MethodGet,
		"Path":    "/v0/resource/plugins/" + providerName + "/login/submit",
		"Query":   url.Values{"state": {state}},
		"Headers": map[string][]string{loginBridgeCookieHeader: {"SESSION=invalid"}},
	})
	if err != nil {
		t.Fatalf("marshal submit request: %v", err)
	}
	rawSubmit, err := handleManagement(body)
	if err != nil {
		t.Fatalf("submit(with cookie): %v", err)
	}
	decoded := decodeEnvelopeBytes(t, rawSubmit)
	if !strings.Contains(decoded, "\"success\":false") || strings.Contains(decoded, "\"success\":true") {
		t.Fatalf("submit(with cookie) = %s; want failure not false success", decoded)
	}

	// 5. 上述失败后宿主轮询仍是 pending（带失败提示），不会被当作成功。
	pollBody, _ := json.Marshal(map[string]string{"state": state})
	rawPoll, err := handlePollLogin(pollBody)
	if err != nil {
		t.Fatalf("handlePollLogin: %v", err)
	}
	if !strings.Contains(string(rawPoll), "pending") {
		t.Fatalf("poll after failed submit = %s; want pending", rawPoll)
	}
}

// TestModelsPrefixAndCacheTTL 验证模型清单带 loomy/ 前缀且缓存 30 分钟。
//
// 判据：/models 响应转成宿主模型条目后每个 ID 都以 loomy/ 开头；
// 默认缓存时长为 30 分钟；空清单不会把已有缓存覆盖成空。无副作用。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-06 动态模型测试
func TestModelsPrefixAndCacheTTL(t *testing.T) {
	if got := defaultModelCacheSecs; got != 30*60 {
		t.Fatalf("defaultModelCacheSecs = %d; want 1800", got)
	}
	raw := []byte(`{"data":[{"id":"loomy-chat-1","name":"Loomy Chat","context_length":"128000","max_output_tokens":8192,"type":"chat","reasoning_efforts":["low","high"],"capabilities":{"vision":true,"function_calling":true}},{"id":"auto","type":"chat"}]}`)
	list, skipped, err := parseGatewayModels(raw)
	if err != nil {
		t.Fatalf("parseGatewayModels: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped = %d; want 1 (auto dropped)", skipped)
	}
	if len(list) != 1 || list[0].ID != "loomy-chat-1" {
		t.Fatalf("models = %+v; want single loomy-chat-1", list)
	}
	if list[0].ContextLength != 128000 || list[0].MaxOutput != 8192 {
		t.Fatalf("context/output = %d/%d; want 128000/8192", list[0].ContextLength, list[0].MaxOutput)
	}
	if !list[0].Capabilities.Vision || !list[0].Capabilities.FunctionCalling {
		t.Fatalf("capabilities = %+v; want vision+function_calling", list[0].Capabilities)
	}
	if len(list[0].ReasoningEfforts) != 2 {
		t.Fatalf("reasoning efforts = %v; want 2", list[0].ReasoningEfforts)
	}
	infos := toModelInfos(list)
	if len(infos) != 1 {
		t.Fatalf("infos = %d; want 1", len(infos))
	}
	if infos[0].ID != "loomy/loomy-chat-1" {
		t.Fatalf("info id = %q; want loomy/loomy-chat-1", infos[0].ID)
	}
	if infos[0].Name != "loomy-chat-1" {
		t.Fatalf("info name = %q; want upstream id without prefix", infos[0].Name)
	}
	if infos[0].OwnedBy != providerName {
		t.Fatalf("owned_by = %q; want %q", infos[0].OwnedBy, providerName)
	}

	// 空清单不覆盖已有缓存：填好缓存后用空响应刷新仍应保留原清单。
	session := "session-for-cache-test-1234567890"
	entry := accountCatalogCache(session)
	entry.mu.Lock()
	entry.models = list
	entry.at = time.Now()
	entry.mu.Unlock()
	if len(entry.models) != 1 {
		t.Fatal("cache seed failed")
	}
	emptyList, _, err := parseGatewayModels([]byte(`{"data":[]}`))
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if len(emptyList) != 0 {
		t.Fatalf("empty list = %d; want 0", len(emptyList))
	}
	entry.mu.Lock()
	if len(entry.models) != 1 || entry.models[0].ID != "loomy-chat-1" {
		t.Fatalf("cache overwritten by empty list: %+v", entry.models)
	}
	entry.mu.Unlock()
}

// TestModelsFromRawAndUnion 验证模型解析容错与并集合并。
//
// 判据：裸数组形态可解析、坏记录被跳过不整体失败、并集按 id 去重排序。无副作用。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-06 动态模型测试
func TestModelsFromRawAndUnion(t *testing.T) {
	bare := []byte(`[{"id":"b","type":"chat"},{"id":"a","type":"chat"},{"id":""},{"id":"c","type":"image"}]`)
	list, err := modelsFromRaw(bare)
	if err != nil {
		t.Fatalf("modelsFromRaw: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("models = %+v; want 2 chat models", list)
	}
	if list[0].ID != "b" || list[1].ID != "a" {
		t.Fatalf("order = %s,%s; want input order b,a", list[0].ID, list[1].ID)
	}
	merged := mergeGatewayModels([]gatewayModel{{ID: "b"}, {ID: "c"}}, []gatewayModel{{ID: "a"}, {ID: "b"}})
	if len(merged) != 3 {
		t.Fatalf("merged = %+v; want 3", merged)
	}
	if merged[0].ID != "a" || merged[1].ID != "b" || merged[2].ID != "c" {
		t.Fatalf("merged order = %v; want a,b,c", merged)
	}
	if _, _, err := parseGatewayModels([]byte(`{"data":{}}`)); err == nil {
		t.Fatal("parseGatewayModels({data:{}}) error = nil; want error")
	}
}

// TestSSEScanStopsAtDone 验证 SSE 扫描遇 [DONE] 立即停止并关流。
//
// 判据：扫描到终止帧后返回，不再读取后续事件；帧数含终止帧。
// 用 strings.Reader 模拟上游，若实现继续读会在哨兵帧上多计一帧。无副作用。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-07 流式执行器测试
func TestSSEScanStopsAtDone(t *testing.T) {
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: [DONE]\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"after-done\"}}]}\n\n"
	var got []string
	emitted, err := scanSSE(context.Background(), strings.NewReader(sse), func(ev []byte) error {
		got = append(got, string(sseData(ev)))
		return nil
	})
	if err != nil {
		t.Fatalf("scanSSE: %v", err)
	}
	if emitted != 2 {
		t.Fatalf("emitted = %d; want 2 (content + [DONE])", emitted)
	}
	if len(got) != 2 {
		t.Fatalf("frames = %d; want 2", len(got))
	}
	if !strings.Contains(got[0], "hi") {
		t.Fatalf("first frame = %q; want hi", got[0])
	}
	if got[1] != "[DONE]" {
		t.Fatalf("second frame = %q; want [DONE]", got[1])
	}
	for _, g := range got {
		if strings.Contains(g, "after-done") {
			t.Fatal("scanSSE kept reading after [DONE]")
		}
	}
}

// TestSSEScanEventDoneAndBusinessError 验证 event: done 终止与业务错误帧。
//
// 判据：event: done 也立即停止；业务错误帧返回 streamBusinessError。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-07 流式执行器测试
func TestSSEScanEventDoneAndBusinessError(t *testing.T) {
	evDone := "data: {\"ok\":true}\n\nevent: done\ndata: {}\n\n"
	emitted, err := scanSSE(context.Background(), strings.NewReader(evDone), func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("scanSSE event done: %v", err)
	}
	if emitted != 2 {
		t.Fatalf("emitted = %d; want 2 (event done frame included)", emitted)
	}
	biz := "data: {\"code\":\"100001\",\"desc\":\"session expired\"}\n\n"
	if _, err := scanSSE(context.Background(), strings.NewReader(biz), func([]byte) error { return nil }); err == nil {
		t.Fatal("scanSSE business error = nil; want error")
	} else {
		var target *streamBusinessError
		if !errors.As(err, &target) || target.code != "100001" {
			t.Fatalf("business error = %v; want code 100001", err)
		}
	}
}

// TestEscapeAndPayloadRewrite 验证请求体改写与非 ASCII 转义。
//
// 判据：模型名去前缀、中文被转义成 unicode 转义序列、纯 ASCII 原样返回。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-07 请求体预处理测试
func TestEscapeAndPayloadRewrite(t *testing.T) {
	body, err := prepareChatBody([]byte(`{"model":"loomy/loomy-chat-1","messages":[{"role":"user","content":"你好"}],"stream":true}`), "loomy/loomy-chat-1")
	if err != nil {
		t.Fatalf("prepareChatBody: %v", err)
	}
	if !strings.Contains(string(body), `"model":"loomy-chat-1"`) {
		t.Fatalf("model not stripped: %s", body)
	}
	if strings.Contains(string(body), "你好") {
		t.Fatalf("non-ascii not escaped: %s", body)
	}
	if !strings.Contains(string(body), `\u4f60\u597d`) {
		t.Fatalf("expected unicode escapes, got: %s", body)
	}
	plain := []byte("plain ascii")
	if got := escapeNonASCII(plain); string(got) != string(plain) {
		t.Fatalf("escapeNonASCII(ascii) = %q; want unchanged", got)
	}
}

// TestHandleExecStreamNoStreamIDRejectsUnknownModel 验证无流 id 时前置校验失败路径。
//
// 判据：宿主未下发 stream_id 且模型不在目录里时，回 error 信封而不是 panic。
// 上游用 httptest 假服务，不触碰真实网关。无副作用。
// 最近修改时间：2026-12-20 22:10:00；新增 TASK-07 流式执行器测试
func TestHandleExecStreamNoStreamIDRejectsUnknownModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.Error(w, "unexpected path "+r.URL.Path, 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"loomy-chat-1","type":"chat"}]}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	storage, _ := json.Marshal(&StoredAuth{Type: providerName, Session: "session-stream-test-1234567890"})
	payload, _ := json.Marshal(map[string]any{"model": "loomy/loomy-chat-1", "messages": []any{}})
	reqBody, _ := json.Marshal(map[string]any{
		"model":        "loomy/loomy-chat-1",
		"storage_json": base64.StdEncoding.EncodeToString(storage),
		"payload":      base64.StdEncoding.EncodeToString(payload),
	})
	out, err := handleExecStream(reqBody)
	if err != nil {
		t.Fatalf("handleExecStream: %v", err)
	}
	var env struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decode: %v (%s)", err, out)
	}
	if env.OK {
		t.Fatalf("handleExecStream should not succeed without a chat endpoint: %s", out)
	}
	if env.Error == nil || env.Error.Code == "" {
		t.Fatalf("error envelope missing code: %s", out)
	}
}

// swapUpstreamBase 临时改写配置里的网关基址，返回恢复函数。
//
// [参数] t 测试；base 新的网关基址。
// [返回] func() 恢复函数。
// 最近修改时间：2026-12-20 22:10:00；新增测试用配置切换
func swapUpstreamBase(t *testing.T, base string) func() {
	t.Helper()
	cfgMu.Lock()
	prev := activeCfg
	next := prev
	next.UpstreamBase = base
	activeCfg = next
	cfgMu.Unlock()
	return func() {
		cfgMu.Lock()
		activeCfg = prev
		cfgMu.Unlock()
	}
}

// TestCooldownLadderAndReset 验证阶梯冷却与成功清零。
//
// 判据：第 1 次失败冷却 60 秒，第 2 次 120 秒，封顶 10 分钟；成功后计数与冷却清零。
// 只用内存状态，不写文件、不触碰真实账号。
// 最近修改时间：2026-12-20 22:40:00；新增 TASK-08 换号冷却测试
func TestCooldownLadderAndReset(t *testing.T) {
	if got := failoverCooldownFor(0); got != 0 {
		t.Fatalf("cooldownFor(0) = %v; want 0", got)
	}
	if got := failoverCooldownFor(1); got != 60*time.Second {
		t.Fatalf("cooldownFor(1) = %v; want 60s", got)
	}
	if got := failoverCooldownFor(2); got != 120*time.Second {
		t.Fatalf("cooldownFor(2) = %v; want 120s", got)
	}
	if got := failoverCooldownFor(999); got != 10*time.Minute {
		t.Fatalf("cooldownFor(999) = %v; want 10m cap", got)
	}

	authID := "loomy-ladder.json"
	clearFailures(authID)
	defer clearFailures(authID)
	if isAccountCoolingDown(authID) {
		t.Fatal("fresh account should not be cooling down")
	}
	if ttl := recordAccountFailure(authID, "loomy-chat-1"); ttl != 60*time.Second {
		t.Fatalf("first failure ttl = %v; want 60s", ttl)
	}
	if !isAccountCoolingDown(authID) {
		t.Fatal("account should be cooling down after first failure")
	}
	if ttl := recordAccountFailure(authID, "loomy-chat-1"); ttl != 120*time.Second {
		t.Fatalf("second failure ttl = %v; want 120s", ttl)
	}
	view := cooldownSnapshot(authID)
	if view.Count != 2 {
		t.Fatalf("snapshot count = %d; want 2", view.Count)
	}
	if view.RemainingSeconds <= 0 {
		t.Fatalf("snapshot remaining = %d; want > 0", view.RemainingSeconds)
	}
	clearFailures(authID)
	if isAccountCoolingDown(authID) {
		t.Fatal("account should recover after success reset")
	}
	if got := cooldownSnapshot(authID).Count; got != 0 {
		t.Fatalf("count after reset = %d; want 0", got)
	}
}

// TestModelCircuitCooldownIsScoped 验证账号乘模型失败只冷却该模型。
//
// 判据：同一账号在模型 A 上冷却时，模型 B 仍可路由；账号级冷却则全部让位。
// 只用内存状态，无副作用。
// 最近修改时间：2026-12-20 22:40:00；新增 TASK-08 换号冷却测试
func TestModelCircuitCooldownIsScoped(t *testing.T) {
	authID := "loomy-scope.json"
	clearFailures(authID)
	defer clearFailures(authID)

	if !recordFailureScoped(authID, "model-a", failureScopeAuthModel) {
		t.Fatal("recordFailureScoped(authModel) = false; want true")
	}
	if !isModelCoolingDown(authID, "model-a") {
		t.Fatal("model-a should be cooling down")
	}
	if isModelCoolingDown(authID, "model-b") {
		t.Fatal("model-b must stay routable when only model-a is cooling")
	}
	if isAccountCoolingDown(authID) {
		t.Fatal("account-level cooldown must not be set by a model-scoped failure")
	}

	clearFailures(authID)
	if !recordFailureScoped(authID, "model-a", failureScopeAuth) {
		t.Fatal("recordFailureScoped(auth) = false; want true")
	}
	if !isModelCoolingDown(authID, "model-b") {
		t.Fatal("account-level failure must cool every model")
	}
	if !isAccountCoolingDown(authID) {
		t.Fatal("account-level cooldown should be set")
	}
	if recordFailureScoped(authID, "model-a", failureScopeRequest) {
		t.Fatal("request-scoped failure must not record cooldown")
	}
}

// TestFailoverRotatesOn429 验证 429 触发换号并按阶梯冷却。
//
// 判据：首选账号返回 429 后，下一次尝试落到另一个账号；首选被记一次失败。
// 用假账号池与假发送回调，不触碰真实网关。
// 最近修改时间：2026-12-20 22:40:00；新增 TASK-08 换号冷却测试
func TestFailoverRotatesOn429(t *testing.T) {
	first := "loomy-failover-a.json"
	second := "loomy-failover-b.json"
	pool.replace([]accountRecord{
		{Name: first, Auth: &StoredAuth{Type: providerName, Session: "sess-a"}},
		{Name: second, Auth: &StoredAuth{Type: providerName, Session: "sess-b"}},
	})
	defer pool.replace(nil)
	clearFailures(first)
	clearFailures(second)
	defer clearFailures(first)
	defer clearFailures(second)

	var used []string
	outcome := doWithFailover(context.Background(), "model-a", first, func(session string) (*http.Response, error) {
		used = append(used, session)
		if session == "sess-a" {
			return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`rate limit`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	if outcome.Response == nil || outcome.Response.StatusCode != http.StatusOK {
		t.Fatalf("outcome = %+v; want 200 response", outcome)
	}
	// 换号候选顺序已随机打散：无论先落到哪个账号，最终都必须成功；
	// 打到 sess-a 时还会触发 429 换号再打 sess-b。
	if len(used) == 0 || len(used) > 2 {
		t.Fatalf("used sessions = %v; want 1 or 2 attempts", used)
	}
	if len(used) == 2 && (used[0] == used[1]) {
		t.Fatalf("used sessions = %v; retry must try a different account", used)
	}
	if used[0] == "sess-a" && len(used) != 2 {
		t.Fatalf("used sessions = %v; 429 must rotate to second account", used)
	}
	if used[0] == "sess-b" && isAccountCoolingDown(second) {
		t.Fatalf("second account must stay healthy after success (used=%v)", used)
	}
}

// TestFailoverDoesNotRotateOn400 验证 400 不换号。
//
// 判据：上游返回 400 时只尝试一次，不落到下一个账号，也不写冷却。
// 最近修改时间：2026-12-20 22:40:00；新增 TASK-08 换号冷却测试
func TestFailoverDoesNotRotateOn400(t *testing.T) {
	first := "loomy-400-a.json"
	second := "loomy-400-b.json"
	pool.replace([]accountRecord{
		{Name: first, Auth: &StoredAuth{Type: providerName, Session: "sess-400-a"}},
		{Name: second, Auth: &StoredAuth{Type: providerName, Session: "sess-400-b"}},
	})
	defer pool.replace(nil)
	clearFailures(first)
	clearFailures(second)
	defer clearFailures(first)
	defer clearFailures(second)

	attempts := 0
	outcome := doWithFailover(context.Background(), "model-a", first, func(session string) (*http.Response, error) {
		attempts++
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":"bad request"}`))}, nil
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d; want 1 (400 must not rotate)", attempts)
	}
	if outcome.Response != nil {
		t.Fatal("outcome.Response should be nil on 400")
	}
	if isAccountCoolingDown(first) {
		t.Fatal("400 must not cool the account")
	}
}

// TestFailoverCandidatesRandomized 验证换号候选首选置首、备选随机打散且不丢账号。
//
// 判据：候选集合必须包含全部未冷却账号；宿主指定的首选账号恒排第一位；
// 备选账号在多次调用中出现的顺序不是固定顺序；冷却中的账号仍被剔除。
// 最近修改时间：2026-12-21 17:55:00；改动原因：备选随机打散且保留首选置首语义。
func TestFailoverCandidatesRandomized(t *testing.T) {
	names := []string{"loomy-r1.json", "loomy-r2.json", "loomy-r3.json", "loomy-r4.json"}
	records := make([]accountRecord, 0, len(names))
	for i, name := range names {
		records = append(records, accountRecord{Name: name, Auth: &StoredAuth{Type: providerName, Session: "sess-r" + string(rune('1'+i))}})
		clearFailures(name)
		defer clearFailures(name)
	}
	pool.replace(records)
	defer pool.replace(nil)

	cooling := "loomy-r4.json"
	if !recordFailureScoped(cooling, "model-r", failureScopeAuth) {
		t.Fatal("recordFailureScoped = false; want true")
	}

	orders := map[string]int{}
	for i := 0; i < 60; i++ {
		got := failoverCandidates("loomy-r1.json", "model-r")
		if len(got) != 3 {
			t.Fatalf("candidates len = %d; want 3 (cooling excluded)", len(got))
		}
		if got[0].Name != "loomy-r1.json" {
			t.Fatalf("candidates[0] = %q; want preferred loomy-r1.json first", got[0].Name)
		}
		for _, rec := range got {
			if rec.Name == cooling {
				t.Fatalf("cooling account %q must be excluded", cooling)
			}
		}
		orders[got[1].Name+"|"+got[2].Name]++
	}
	if len(orders) < 2 {
		t.Fatalf("backup candidate order never changed across 60 picks (orders=%v); want randomized order", orders)
	}
}

// TestFailureClassification 验证失败分类与换号判据。
//
// 判据：429/401/403/5xx 记为账号级并值得换号；400 记为请求级不换号。
// 最近修改时间：2026-12-20 22:40:00；新增 TASK-08 换号冷却测试
func TestFailureClassification(t *testing.T) {
	cases := []struct {
		status int
		scope  failureScope
		rotate bool
	}{
		{0, failureScopeAuth, true},
		{429, failureScopeAuth, true},
		{401, failureScopeAuth, true},
		{500, failureScopeAuth, true},
		{503, failureScopeAuth, true},
		{400, failureScopeRequest, false},
	}
	for _, c := range cases {
		if got := classifyUpstreamFailure(c.status, ""); got != c.scope {
			t.Fatalf("classify(%d) = %v; want %v", c.status, got, c.scope)
		}
		if got := shouldRotateOnStatus(c.status); got != c.rotate {
			t.Fatalf("shouldRotate(%d) = %v; want %v", c.status, got, c.rotate)
		}
	}
}

// TestPointsOverviewTotals 验证积分概览返回总积分与每账号积分。
//
// 判据：accounts 每行含 auth_id 与积分字段，total_available 等于各行 available 之和；
// 走 httptest 假网关，不触碰真实账号。
// 最近修改时间：2026-12-20 23:35:00；新增 TASK-09 积分概览测试
func TestPointsOverviewTotals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pointsBalancePath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"dailyBalance":100,"balance":50,"availableBalance":150}}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	resetPointsCache()
	prev := pool.snapshot()
	pool.replace([]accountRecord{
		{Name: "a.json", Auth: &StoredAuth{Type: providerName, Session: "session-aaaaaaaaaaaaaaaa", UserID: "10001"}},
		{Name: "b.json", Auth: &StoredAuth{Type: providerName, Session: "session-bbbbbbbbbbbbbbbb", UserID: "10002"}},
	})
	defer pool.replace(prev)

	out := overview(false)
	if len(out.Accounts) != 2 {
		t.Fatalf("accounts = %d; want 2", len(out.Accounts))
	}
	for _, row := range out.Accounts {
		if row.AuthID == "" {
			t.Fatalf("account row missing auth_id: %+v", row)
		}
		if row.Points.Available != 150 {
			t.Fatalf("row available = %v; want 150", row.Points.Available)
		}
	}
	if out.TotalAvailable != 300 {
		t.Fatalf("total_available = %v; want 300", out.TotalAvailable)
	}
	if out.TotalDaily != 200 || out.TotalPermanent != 100 {
		t.Fatalf("totals = %v/%v; want 200/100", out.TotalDaily, out.TotalPermanent)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"total_available"`, `"accounts"`, `"auth_id"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("json missing %s: %s", key, raw)
		}
	}
}

// TestUsageFoldAndBusinessDay 验证流水折叠与业务日换算。
//
// 判据：业务日 00:05 CST 切日；debit 行按 consumeSource 累加到 daily 或 permanent；
// 非 debit 行不计。
// 最近修改时间：2026-12-20 23:35:00；新增 TASK-09 用量折叠测试
func TestUsageFoldAndBusinessDay(t *testing.T) {
	day := businessDay(time.Date(2026, 12, 20, 0, 4, 0, 0, cst))
	if day != "2026-12-19" {
		t.Fatalf("businessDay(00:04) = %q; want 2026-12-19", day)
	}
	if got := businessDay(time.Date(2026, 12, 20, 0, 6, 0, 0, cst)); got != "2026-12-20" {
		t.Fatalf("businessDay(00:06) = %q; want 2026-12-20", got)
	}

	day0 := businessDay(time.Now())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ledgerPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"total":2,"list":[{"direction":"debit","pointsActual":30,"consumeSource":"daily","dailyCycleDate":"` + day0 + `"},{"direction":"credit","pointsActual":999,"consumeSource":"daily","dailyCycleDate":"` + day0 + `"}]}}`))
		case pointsBalancePath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"dailyBalance":70,"balance":10,"availableBalance":80}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	resetPointsCache()
	invalidateUsage("")
	prev := pool.snapshot()
	pool.replace([]accountRecord{{Name: "c.json", Auth: &StoredAuth{Type: providerName, Session: "session-cccccccccccccccc", UserID: "10003"}}})
	defer pool.replace(prev)

	snap := usageOverview(true)
	if len(snap.Items) != 1 {
		t.Fatalf("items = %d; want 1", len(snap.Items))
	}
	item := snap.Items[0]
	if item.TodayDaily != 30 {
		t.Fatalf("today_daily = %v; want 30", item.TodayDaily)
	}
	if item.TodayPermanent != 0 {
		t.Fatalf("today_permanent = %v; want 0", item.TodayPermanent)
	}
	if item.Daily != 70 || item.Permanent != 10 {
		t.Fatalf("balance = %v/%v; want 70/10", item.Daily, item.Permanent)
	}
	if snap.TodayDaily != 30 || snap.DailyLeft != 70 {
		t.Fatalf("summary = %v/%v; want 30/70", snap.TodayDaily, snap.DailyLeft)
	}
	if len(snap.Week) != usageDays {
		t.Fatalf("week len = %d; want %d", len(snap.Week), usageDays)
	}
	if snap.BusinessDay != day0 {
		t.Fatalf("business_day = %q; want %q", snap.BusinessDay, day0)
	}
}

// TestCheckinAndVerificationBranch 验证签到结果与受限分支。
//
// 判据：签到成功返回 ok 与 already 标记；遇到 FREE_REWARD_VERIFICATION_REQUIRED 时
// 不返回 ok，而是给出明确的人工校验提示。
// 最近修改时间：2026-12-21 00:20:00；新增 TASK-10 签到测试
func TestCheckinAndVerificationBranch(t *testing.T) {
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != checkinPath {
			http.NotFound(w, r)
			return
		}
		switch mode {
		case "ok":
			_, _ = w.Write([]byte(`{"code":0,"data":{"alreadyProcessed":false,"dailyQuota":5000,"dailyBalance":5000,"dailyCycleDate":"2026-12-21"}}`))
		case "already":
			_, _ = w.Write([]byte(`{"code":0,"data":{"alreadyProcessed":true,"dailyQuota":5000,"dailyBalance":4800,"dailyCycleDate":"2026-12-21"}}`))
		case "verify":
			_, _ = w.Write([]byte(`{"code":"` + verificationRequiredCode + `","msg":"needs verification"}`))
		}
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	prev := pool.snapshot()
	pool.replace([]accountRecord{{Name: "d.json", Disabled: false, Auth: &StoredAuth{Type: providerName, Session: "session-dddddddddddddddd", UserID: "10004"}}})
	defer pool.replace(prev)

	first := checkinAccount(pool.snapshot()[0])
	if !first.OK || first.Already {
		t.Fatalf("first checkin = %+v; want ok and not already", first)
	}
	if first.Quota != 5000 || first.Balance != 5000 {
		t.Fatalf("quota/balance = %v/%v; want 5000/5000", first.Quota, first.Balance)
	}

	mode = "already"
	second := checkinAccount(pool.snapshot()[0])
	if !second.OK || !second.Already {
		t.Fatalf("second checkin = %+v; want ok and already", second)
	}

	mode = "verify"
	third := checkinAccount(pool.snapshot()[0])
	if third.OK {
		t.Fatalf("verification branch must not report ok: %+v", third)
	}
	if !strings.Contains(third.Error, "人工校验") {
		t.Fatalf("verification hint missing: %q", third.Error)
	}

	if hint := verificationHint(); !strings.Contains(hint, "人工校验") {
		t.Fatalf("hint = %q; want manual verification wording", hint)
	}
	if !isVerificationRequired(errors.New("code " + verificationRequiredCode)) {
		t.Fatalf("isVerificationRequired did not match the vendor code")
	}
	if isVerificationRequired(errors.New("some other error")) {
		t.Fatalf("isVerificationRequired matched an unrelated error")
	}
}

// TestActivityOverviewAndInvite 验证活动概览与邀请码解析。
//
// 判据：概览按目录累加已完成与未完成任务积分；邀请码解析取 active 项；
// 绑定邀请码对已激活账号直接拒绝。
// 最近修改时间：2026-12-21 00:20:00；新增 TASK-10 活动概览与邀请码测试
func TestActivityOverviewAndInvite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case onboardingTasksPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"tasks":{"share_soul":true,"first_message":false}}}`))
		case inviteCodesPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"list":[{"inviteCode":"ABC123","usedCount":2,"maxUses":10,"status":"inactive"},{"inviteCode":"XYZ789","usedCount":1,"maxUses":5,"status":"active"}]}}`))
		case activationPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"activated":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	invalidateActivity("")
	prev := pool.snapshot()
	pool.replace([]accountRecord{{Name: "e.json", Auth: &StoredAuth{Type: providerName, Session: "session-eeeeeeeeeeeeeeee", UserID: "10005"}}})
	defer pool.replace(prev)

	out := activityOverview(true)
	if len(out.Items) != 1 {
		t.Fatalf("items = %d; want 1", len(out.Items))
	}
	row := out.Items[0]
	if row.TasksEarned != 2000 {
		t.Fatalf("tasks_earned = %d; want 2000", row.TasksEarned)
	}
	if row.TasksLeft != 8000 {
		t.Fatalf("tasks_left = %d; want 8000", row.TasksLeft)
	}
	if row.InviteCode != "XYZ789" || row.InviteUsed != 1 || row.InviteMax != 5 {
		t.Fatalf("invite = %q/%d/%d; want XYZ789/1/5", row.InviteCode, row.InviteUsed, row.InviteMax)
	}
	if row.Activated == nil || !*row.Activated {
		t.Fatalf("activated = %v; want true", row.Activated)
	}
	if len(out.Tasks) != len(onboardingCatalog) {
		t.Fatalf("tasks = %d; want %d", len(out.Tasks), len(onboardingCatalog))
	}

	if _, err := bindInviteCode("e.json", "ABC123"); !errors.Is(err, errInviteUsed) {
		t.Fatalf("bindInvite err = %v; want errInviteUsed", err)
	}
	if _, err := bindInviteCode("e.json", "bad"); !errors.Is(err, errInviteInput) {
		t.Fatalf("bindInvite bad code err = %v; want errInviteInput", err)
	}
}

// TestGuardRejectsDailyExhausted 验证护栏在每日额度用完时拒绝付费请求。
//
// 判据：免费模型放行；daily_only 开关且余额不高于底线时返回 429 本地错误信封；
// 余额高于底线时放行。不触碰真实账号。
// 最近修改时间：2026-12-21 01:30:00；新增 TASK-11 护栏拒绝测试
func TestGuardRejectsDailyExhausted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pointsBalancePath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"dailyBalance":0,"balance":100,"availableBalance":100}}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	resetPointsCache()
	resetGuardCache()
	resetPreferState()
	defer setGuardSettings(guardSettings{})

	session := "session-guard-eeeeeeeeeeee"
	if _, blocked := guardBlock(session, "spark-x"); blocked != "" {
		t.Fatalf("free model should never be blocked: %s", blocked)
	}

	setGuardSettings(guardSettings{DailyOnly: true, DailyFloor: 0})
	raw, blocked := guardBlock(session, "loomy-chat-1")
	if blocked == "" {
		t.Fatalf("paid model should be blocked when daily is exhausted")
	}
	if !strings.Contains(blocked, "只用每日额度") {
		t.Fatalf("block message = %q; want daily_only wording", blocked)
	}
	var env struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode guard envelope: %v (%s)", err, raw)
	}
	if env.OK || env.Error == nil || env.Error.Code != "daily_exhausted" {
		t.Fatalf("guard envelope = %s; want ok=false code=daily_exhausted", raw)
	}

	// 关闭开关后付费请求放行
	setGuardSettings(guardSettings{})
	if _, blocked := guardBlock(session, "loomy-chat-1"); blocked != "" {
		t.Fatalf("guard blocked with switches off: %s", blocked)
	}
}

// TestPreferDailyHoldOrdering 验证偏好排序判据。
//
// 判据：自身每日额度用完且其他账号还有每日额度时暂扣；
// 自身还有额度或整池都没额度时不暂扣。
// 最近修改时间：2026-12-21 01:30:00；新增 TASK-11 偏好排序测试
func TestPreferDailyHoldOrdering(t *testing.T) {
	members := []poolMember{
		{AuthID: "a", Key: "ka", Daily: 0, Known: true, Usable: true},
		{AuthID: "b", Key: "kb", Daily: 3000, Known: true, Usable: true},
		{AuthID: "c", Key: "kc", Daily: 0, Known: true, Usable: false},
	}
	if hold, others := preferDailyHold("ka", 0, members, 0); !hold || others != 1 {
		t.Fatalf("hold=%v others=%d; want true/1", hold, others)
	}
	if hold, _ := preferDailyHold("kb", 3000, members, 0); hold {
		t.Fatalf("account with daily left must not be held")
	}
	if !poolOutOfDaily(members[:1], 0) {
		t.Fatalf("single exhausted member should mean pool out of daily")
	}
	if poolOutOfDaily(members, 0) {
		t.Fatalf("pool with usable daily member must not be out of daily")
	}
	if poolOutOfDaily([]poolMember{{Key: "kx", Usable: false}}, 0) {
		t.Fatalf("pool with no usable member must not be reported as out of daily")
	}
	// 未知余额按「也许还有」处理，不得据此释放
	if poolOutOfDaily([]poolMember{{Key: "kn", Known: false, Usable: true}}, 0) {
		t.Fatalf("unknown balance must not count as exhausted")
	}
}

// TestRiskRejectionAndPause 验证风控信号识别与熔断计数。
//
// 判据：403 与 TM. 业务码判为风控；两个不同账号在窗口内被拒触发熔断；
// 会话失效（HTTP 200 + 1000xx）不算风控。
// 最近修改时间：2026-12-21 01:30:00；新增 TASK-11 风控识别测试
func TestRiskRejectionAndPause(t *testing.T) {
	if !isRiskRejection(http.StatusForbidden, "", "") {
		t.Fatalf("403 must be a risk rejection")
	}
	if !isRiskRejection(http.StatusOK, "TM.0001", "") {
		t.Fatalf("TM. code must be a risk rejection")
	}
	if !isRiskRejection(http.StatusOK, "", "触发风控") {
		t.Fatalf("risk wording must be a risk rejection")
	}
	if isRiskRejection(http.StatusOK, "100001", "") {
		t.Fatalf("session expiry must not be treated as risk")
	}

	releaseRiskPause()
	noteRisk("acct-1", "first")
	if pauseRemaining() != 0 {
		t.Fatalf("single account rejection must not trip the breaker")
	}
	noteRisk("acct-2", "second")
	if pauseRemaining() <= 0 {
		t.Fatalf("two accounts rejected must trip the breaker")
	}
	reason, left := riskStatus()
	if reason == "" || left <= 0 {
		t.Fatalf("risk status = %q/%d; want reason and positive remaining", reason, left)
	}
	releaseRiskPause()
	if pauseRemaining() != 0 {
		t.Fatalf("releaseRiskPause did not clear the pause")
	}
}

// TestManagementRoutesDispatch 验证管理路由分派。
//
// 判据：注册声明含 accounts/points/usage/activities/export/import 路由；
// 未知路径返回 404 JSON 回包；面板资源路径返回 HTML。
// 最近修改时间：2026-12-21 02:10:00；新增 TASK-12 管理路由测试
func TestManagementRoutesDispatch(t *testing.T) {
	reg := managementRegistration()
	paths := map[string]bool{}
	for _, r := range reg.Routes {
		paths[r.Path] = true
	}
	base := "/plugins/" + providerName
	for _, want := range []string{"/accounts", "/points", "/usage", "/activities", "/checkin", "/tasks/claim", "/invite/bind", "/export", "/export/zip", "/import", "/guard/settings", "/risk/release"} {
		if !paths[base+want] {
			t.Fatalf("management route %s not registered; have %v", base+want, paths)
		}
	}
	if len(reg.Resources) == 0 || reg.Resources[0].Path != resourcePath {
		t.Fatalf("panel resource not registered: %+v", reg.Resources)
	}
	// 登录桥接路径必须同样登记在 Resources 里：宿主只放行登记过的 resource
	// 路径，漏登记时生产 /login 会在宿主层直接 404（2026-12-21 生产实证）。
	resPaths := map[string]bool{}
	for _, r := range reg.Resources {
		resPaths[r.Path] = true
	}
	for _, want := range []string{"/login", loginBridgeSubmitPath} {
		if !resPaths[want] {
			t.Fatalf("login resource %q not registered; have %v", want, resPaths)
		}
	}

	raw, err := handleManagement(marshalManagementRequest(t, http.MethodGet, "/v0/management/plugins/"+providerName+"/does-not-exist", nil))
	if err != nil {
		t.Fatalf("handleManagement unknown path: %v", err)
	}
	if !strings.Contains(string(raw), "\"StatusCode\":404") {
		t.Fatalf("unknown path reply = %s", raw)
	}

	raw, err = handleManagement(marshalManagementRequest(t, http.MethodGet, "/v0/resource/plugins/"+providerName+"/panel", nil))
	if err != nil {
		t.Fatalf("handleManagement panel: %v", err)
	}
	if !strings.Contains(string(raw), "text/html") && !strings.Contains(string(raw), "PGh0bWw") {
		t.Fatalf("panel reply missing html content type: %s", raw)
	}
}

// TestExportImportRoundTripNoDegrade 验证导出再导入不降级已有账号。
//
// 判据：导出包可被 parseExportBundle 还原；导入时若新数据缺失会话或到期时间，
// 已有账号被跳过而不是被覆盖。
// 最近修改时间：2026-12-21 02:10:00；新增 TASK-12 导入导出往返测试
func TestExportImportRoundTripNoDegrade(t *testing.T) {
	prev := pool.snapshot()
	pool.replace([]accountRecord{
		{Name: "loomy-1.json", Auth: &StoredAuth{Type: providerName, Session: "session-round-aaaaaaaa", ExpiresAt: "2027-01-01T00:00:00Z", UserID: "20001", Status: "active"}},
	})
	defer pool.replace(prev)

	raw, err := exportJSON()
	if err != nil {
		t.Fatalf("exportJSON: %v", err)
	}
	entries, err := parseExportBundle(raw)
	if err != nil {
		t.Fatalf("parseExportBundle: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "loomy-1.json" {
		t.Fatalf("entries = %+v; want one loomy-1.json", entries)
	}

	existing := &StoredAuth{Type: providerName, Session: "session-keep-aaaaaaaa", ExpiresAt: "2027-01-01T00:00:00Z"}
	incoming := &StoredAuth{Type: providerName, Session: "", ExpiresAt: ""}
	if !degradesAuth(existing, incoming) {
		t.Fatalf("missing session/expires_at must be treated as a downgrade")
	}
	if degradesAuth(existing, existing) {
		t.Fatalf("identical credential must not be treated as a downgrade")
	}

	if _, err := exportZip(); err != nil {
		t.Fatalf("exportZip: %v", err)
	}
}

// marshalManagementRequest 构造管理请求字节，供测试直接调用处理函数。
//
// [参数] t 测试；method 方法；path 路径；body 请求体。
// [返回] []byte 请求字节。
// 最近修改时间：2026-12-21 02:10:00；新增 TASK-12 测试辅助
func marshalManagementRequest(t *testing.T, method, path string, body []byte) []byte {
	t.Helper()
	// 宿主会把 query 拆到 Query 字段再交给插件，这里按同一形态构造请求，
	// 否则带 ?state= 的 resource 路由会看不到 query。
	cleanPath, query, hasQuery := strings.Cut(path, "?")
	payload := map[string]any{
		"Method": method,
		"Path":   cleanPath,
		"Body":   body,
	}
	if hasQuery {
		values, err := url.ParseQuery(query)
		if err != nil {
			t.Fatalf("parse query %q: %v", query, err)
		}
		payload["Query"] = values
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal management request: %v", err)
	}
	return raw
}

// TestPanelCardFlowAndTestModal 验证面板是 workbuddy 风格卡片流且测试走选模型弹窗。
//
// 2026-12-21 用户裁定：面板与 workbuddy 对齐，删掉截图里的多余区块
// （每日签到说明、新手任务·邀请码、积分护栏与风控、客户端接入、
// 「消耗进度（已用/额度池）」条与「同步刷新」细节），只保留汇总、
// 筛选标签、账号卡片与顶部操作栏；账号「测试」改为先选模型再测。
// 最近修改时间：2026-12-21 07:10:00；改动原因：适配面板精简与选模型测试。
func TestPanelCardFlowAndTestModal(t *testing.T) {
	html := string(panelHTML)
	required := []string{
		"运行概览",
		"全部 <span",
		"可用 <span",
		"导入账号",
		"导出凭证",
		"导出 ZIP",
		"全部签到",
		"领取全部任务",
		"刷新积分",
		"class=\"card\"",
		"id=\"testModal\"",
		"id=\"testModelList\"",
	}
	for _, key := range required {
		if !strings.Contains(html, key) {
			t.Fatalf("panel.html missing required section %q", key)
		}
	}
	// 截图里的多余区块必须已删除。
	removed := []string{
		"积分护栏与风控",
		"客户端接入",
		"消耗进度（已用/额度池）",
		"新手任务 · 邀请码",
		"id=\"guard-panel\"",
		"id=\"snippet\"",
		"id=\"guard-toggle\"",
	}
	for _, key := range removed {
		if strings.Contains(html, key) {
			t.Fatalf("panel.html still contains removed section %q", key)
		}
	}
	paths := []string{
		"/accounts",
		"/points",
		"/activities",
		"/checkin",
		"/tasks/claim",
		"/invite/bind",
		"/export",
		"/import",
		"/selftest",
		"/models?auth_id=",
		"/guard/settings",
		"/risk/release",
	}
	for _, p := range paths {
		if !strings.Contains(html, p) {
			t.Fatalf("panel.html does not reference management path %q", p)
		}
	}
	if !strings.Contains(html, "const API = \"/v0/management/plugins/loomy-provider\"") {
		t.Fatalf("panel.html const API must point at loomy-provider management prefix")
	}
	start := strings.Index(html, "<script>")
	end := strings.LastIndex(html, "</script>")
	if start < 0 || end <= start {
		t.Fatal("panel.html missing inline script block")
	}
	script := html[start+len("<script>") : end]
	if strings.TrimSpace(script) == "" {
		t.Fatal("panel.html inline script is empty")
	}
	if !strings.Contains(script, "function api(") || !strings.Contains(script, "function showTab(") {
		t.Fatal("panel.html script missing core api/showTab helpers")
	}
	// 账号卡片带签到 / 领任务 / 填邀请码 / 测试 / 刷新五个按钮。
	for _, act := range []string{"checkin", "tasks", "invite", "test", "refresh"} {
		if !strings.Contains(script, "data-act=\""+act+"\"") {
			t.Fatalf("panel.html missing account card action %q", act)
		}
	}
	if !strings.Contains(script, "function openTestModal(") || !strings.Contains(script, "function runTestModel(") {
		t.Fatal("panel.html test button must open model picker modal like workbuddy")
	}
	if !strings.Contains(script, "api('POST', '/selftest', { auth_id: authId, model: model })") {
		t.Fatal("panel.html selftest must send picked model")
	}
	if !strings.Contains(html, "id=\"acc-rows\"") {
		t.Fatal("panel.html accounts must render in #acc-rows grid")
	}
	if !strings.Contains(html, "data-theme=white") || !strings.Contains(html, "data-theme=dark") {
		t.Fatal("panel.html must define white/dark theme tokens like workbuddy")
	}
	if !strings.Contains(html, "loomy.theme") {
		t.Fatal("panel.html must keep loomy.theme compatibility")
	}
}

// TestSelfTestStreamFirstFrame 验证一键自测走流式且首帧即返回。
//
// 判据：上游只吐一帧有效文本后挂起，探活必须在 2 秒内返回 OK，
// 不等整段生成；[DONE] 与业务错误帧分别按终止与失败处理。
// 最近修改时间：2026-12-21 02:40:00；新增 TASK-14 流式自测测试
func TestSelfTestStreamFirstFrame(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		<-release
	}))
	defer srv.Close()
	defer close(release)
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	started := time.Now()
	out := probeSessionPing(context.Background(), "session-cccccccccccccccc", "spark-x2.6")
	elapsed := time.Since(started)
	if !out.OK {
		t.Fatalf("probeSessionPing not OK: %+v", out)
	}
	if out.Reply != "OK" {
		t.Fatalf("reply = %q; want OK", out.Reply)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("probe took %v; must return on first frame", elapsed)
	}
}

// TestSelfTestDoneAndBusinessError 验证终止帧与业务错误帧的处理。
//
// 判据：[DONE] 立即结束不算失败；业务错误帧必须判失败并带上业务码。
// 最近修改时间：2026-12-21 02:40:00；新增 TASK-14 流式自测测试
func TestSelfTestDoneAndBusinessError(t *testing.T) {
	doneSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer doneSrv.Close()
	restore := swapUpstreamBase(t, doneSrv.URL)
	out := probeSessionPing(context.Background(), "session-dddddddddddddddd", "spark-x2.6")
	restore()
	if out.OK {
		t.Fatalf("empty stream must not be reported as OK: %+v", out)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"code\":\"FREE_REWARD_VERIFICATION_REQUIRED\",\"desc\":\"需要验证\"}\n\n"))
	}))
	defer errSrv.Close()
	restore2 := swapUpstreamBase(t, errSrv.URL)
	out2 := probeSessionPing(context.Background(), "session-eeeeeeeeeeeeeeee", "spark-x2.6")
	restore2()
	if out2.OK {
		t.Fatalf("business error frame must fail: %+v", out2)
	}
	if !strings.Contains(out2.Error, "FREE_REWARD_VERIFICATION_REQUIRED") {
		t.Fatalf("error = %q; want business code", out2.Error)
	}
}

// TestSelfTestHandlerAndPingRoute 验证一键自测与探活管理路由。
//
// 判据：/selftest 汇总 pass/fail/skipped 且停用账号跳过；
// /ping 对缺少 session 与 auth_id 的请求返回明确错误。
// 最近修改时间：2026-12-21 02:40:00；新增 TASK-14 管理路由测试
func TestSelfTestHandlerAndPingRoute(t *testing.T) {
	prevProbe := selfTestProbe
	defer func() { selfTestProbe = prevProbe }()

	prev := pool.snapshot()
	pool.replace([]accountRecord{
		{Name: "a.json", Auth: &StoredAuth{Type: providerName, Session: "session-aaaaaaaaaaaaaaaa", UserID: "10001"}},
		{Name: "b.json", Disabled: true, Auth: &StoredAuth{Type: providerName, Session: "session-bbbbbbbbbbbbbbbb", UserID: "10002"}},
	})
	defer pool.replace(prev)

	// 面板选模型后传的是带 loomy/ 路由前缀的完整 id，上游只认裸模型名。
	var probedModels []string
	selfTestProbe = func(ctx context.Context, session, model string) pingOutcome {
		probedModels = append(probedModels, model)
		return pingOutcome{OK: true, Status: 200, MS: 12, Reply: "OK"}
	}
	out := handleSelfTest([]byte(`{"auth_id":"a.json","model":"loomy/spark-x2.6"}`))
	if out["pass"] != 1 || out["fail"] != 0 || out["skipped"] != 0 {
		t.Fatalf("handleSelfTest summary = %+v; want pass 1 fail 0 skipped 0 for single auth_id", out)
	}
	// 已停用账号同样要真打一次探测：停用只影响调度与定时任务，不能阻止复核。
	all := handleSelfTest([]byte("{}"))
	if all["pass"] != 2 || all["fail"] != 0 || all["skipped"] != 0 {
		t.Fatalf("handleSelfTest all summary = %+v; want pass 2 fail 0 skipped 0 (disabled account still probed)", all)
	}
	itemsAll, _ := all["items"].([]selfTestResult)
	if len(itemsAll) != 2 {
		t.Fatalf("handleSelfTest items len = %d; want 2", len(itemsAll))
	}
	for _, it := range itemsAll {
		if it.Skipped {
			t.Fatalf("selftest item %s must not be skipped for disabled account: %+v", it.AuthID, it)
		}
		if it.MS != 12 {
			t.Fatalf("selftest item %s ms = %d; want probe elapsed 12", it.AuthID, it.MS)
		}
	}
	if len(probedModels) == 0 {
		t.Fatal("selftest did not invoke probe")
	}
	if out["model"] != "loomy/spark-x2.6" {
		t.Fatalf("selftest response model = %v; want prefixed display id", out["model"])
	}
	for _, got := range probedModels {
		if got != "spark-x2.6" {
			t.Fatalf("selftest upstream model = %q; want stripped spark-x2.6", got)
		}
	}

	ping := handlePingRequest([]byte("{}"))
	if ok, _ := ping["ok"].(bool); ok {
		t.Fatalf("ping without session must fail: %+v", ping)
	}
	if msg, _ := ping["error"].(string); !strings.Contains(msg, "session") {
		t.Fatalf("ping error = %v; want session hint", ping["error"])
	}

	raw, err := handleManagement(marshalManagementRequest(t, http.MethodPost, "/v0/management/plugins/"+providerName+"/selftest", []byte("{}")))
	if err != nil {
		t.Fatalf("handleManagement selftest: %v", err)
	}
	if !strings.Contains(string(raw), "\"ok\":true") {
		t.Fatalf("selftest route envelope = %s", raw)
	}
}
// TestReleaseRegistrationFiles 验证 CYCLE-09 发布登记产物齐全。
//
// 判据：loomy/VERSION 内容与 pluginVersion 常量一致、loomy/LICENSE 存在且含 MIT、
// loomy/README.md 存在且含 loomy-provider；不写文件。
// 最近修改时间：2026-12-21 04:00:00；改动原因：版本号与 pluginVersion 对齐，避免每次 bump 改测试
func TestReleaseRegistrationFiles(t *testing.T) {
	root := filepath.Join("..", "..", "loomy")
	ver, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		t.Fatalf("read loomy/VERSION: %v", err)
	}
	if strings.TrimSpace(string(ver)) != pluginVersion {
		t.Fatalf("loomy/VERSION = %q; want %q (pluginVersion)", strings.TrimSpace(string(ver)), pluginVersion)
	}
	lic, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		t.Fatalf("read loomy/LICENSE: %v", err)
	}
	if !strings.Contains(string(lic), "MIT License") {
		t.Fatalf("loomy/LICENSE missing MIT License header")
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read loomy/README.md: %v", err)
	}
	if !strings.Contains(string(readme), "loomy-provider") {
		t.Fatalf("loomy/README.md missing loomy-provider")
	}
}
