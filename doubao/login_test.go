package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// recordedPassportRequest 记录假 passport 服务收到的请求。
type recordedPassportRequest struct {
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     string
}

// fakePassportServer 模拟豆包 passport 登录与账号身份接口。
type fakePassportServer struct {
	mu             sync.Mutex
	requests       []recordedPassportRequest
	pollResponses  []string
	qrBody         string
	infoBody       string
	modelStatus    int
	redirectCookie string
	// redirectCookieMaxAge 是登录回调 sessionid Cookie 的 Max-Age 秒数，0 表示会话 Cookie。
	redirectCookieMaxAge int
}

// record 记录一次请求。
// [参数] r: 请求；body: 请求体文本。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录协议断言辅助。
func (f *fakePassportServer) record(r *http.Request, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, recordedPassportRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Header:   r.Header.Clone(),
		Body:     body,
	})
}

// lastRequestFor 返回指定路径最近一次记录的请求。
// [参数] path: 路径。
// [返回] 请求记录与是否存在。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，协议断言辅助。
func (f *fakePassportServer) lastRequestFor(path string) (recordedPassportRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Path == path {
			return f.requests[i], true
		}
	}
	return recordedPassportRequest{}, false
}

// requestsFor 返回指定路径的全部请求记录。
// [参数] path: 路径。
// [返回] 请求记录列表。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，协议断言辅助。
func (f *fakePassportServer) requestsFor(path string) []recordedPassportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedPassportRequest, 0)
	for _, item := range f.requests {
		if item.Path == path {
			out = append(out, item)
		}
	}
	return out
}

// setPolls 设置后续 check_qrconnect 响应队列。
// [参数] responses: 原始响应体列表。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，控制轮询状态序列。
func (f *fakePassportServer) setPolls(responses ...string) {
	f.mu.Lock()
	f.pollResponses = responses
	f.mu.Unlock()
}

// popPoll 取出下一个轮询响应。
// [参数] 无。
// [返回] 原始响应体。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，按序列返回轮询响应。
func (f *fakePassportServer) popPoll() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pollResponses) == 0 {
		return `{"data":{"status":"new"}}`
	}
	next := f.pollResponses[0]
	f.pollResponses = f.pollResponses[1:]
	return next
}

// setRedirectCookieMaxAge 设置登录回调 sessionid Cookie 的 Max-Age 秒数。
// [参数] seconds: Max-Age 秒数。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，测试登录落盘过期时间。
func (f *fakePassportServer) setRedirectCookieMaxAge(seconds int) {
	f.mu.Lock()
	f.redirectCookieMaxAge = seconds
	f.mu.Unlock()
}

// ServeHTTP 分发假 passport 接口请求。
// [参数] w: 响应写入器；r: 请求。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模拟二维码、轮询、身份探测与模型目录接口。
func (f *fakePassportServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body := ""
	if r.Body != nil {
		raw := make([]byte, 0)
		buf := make([]byte, 4096)
		for {
			n, errRead := r.Body.Read(buf)
			if n > 0 {
				raw = append(raw, buf[:n]...)
			}
			if errRead != nil {
				break
			}
		}
		body = string(raw)
	}
	f.record(r, body)
	switch r.URL.Path {
	case directQRLoginPath:
		_, _ = w.Write([]byte(f.qrBody))
	case directQRPollPath:
		_, _ = w.Write([]byte(f.popPoll()))
	case "/passport/web/send_code/":
		_, _ = w.Write([]byte(`{"data":{"mobile_ticket":"mobile-ticket-1"}}`))
	case "/passport/web/validate_code/":
		_, _ = w.Write([]byte(`{"data":{"ticket":"verify-ticket-1"}}`))
	case "/passport/account/info/v2/":
		_, _ = w.Write([]byte(f.infoBody))
	case "/chat/":
		if f.redirectCookie != "" {
			f.mu.Lock()
			maxAge := f.redirectCookieMaxAge
			f.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: f.redirectCookie, Path: "/", MaxAge: maxAge})
		}
		_, _ = w.Write([]byte("ok"))
	case "/alice/slot/action_bar_v3/brief_list":
		if f.modelStatus == http.StatusUnauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":710012001,"message":"登录已失效"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testBriefModelsBody))
	default:
		http.NotFound(w, r)
	}
}

// newFakePassport 启动假 passport 测试服务并注入直连客户端工厂。
// [参数] t: 测试上下文。
// [返回] 假护照服务与注入客户端。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录与刷新测试共用夹具。
func newFakePassport(t *testing.T) (*fakePassportServer, *directClient) {
	t.Helper()
	isolateAccounts(t)
	resetLoginSessions()
	t.Cleanup(resetLoginSessions)
	expires := time.Now().Add(5 * time.Minute).Unix()
	fake := &fakePassportServer{
		qrBody:         fmt.Sprintf(`{"data":{"token":"qr-token-1","qrcode":"aGVsbG8=","expire_time":%d}}`, expires),
		infoBody:       `{"message":"success","data":{"sec_user_id":"MS4wLjABAAAA-test-sec-user","user_id":42424242,"screen_name":"测试豆包用户","mobile":"138****0000"}}`,
		redirectCookie: "direct-session-1",
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client := &directClient{
		httpClient:      srv.Client(),
		siteBaseURL:     srv.URL,
		passportBaseURL: srv.URL,
		now:             time.Now,
	}
	prevFactory := directClientFactory
	directClientFactory = func() *directClient { return client }
	t.Cleanup(func() { directClientFactory = prevFactory })
	resetDirectModelCache()
	t.Cleanup(resetDirectModelCache)
	prevCfg, _ := activeConfig.Load().(Config)
	activeConfig.Store(defaultConfig())
	t.Cleanup(func() { activeConfig.Store(prevCfg) })
	return fake, client
}

// TestLoginStartReturnsQRCode 校验插件直接请求 passport 并返回二维码与签名参数。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖扫码启动与 CLI 指纹参数断言。
func TestLoginStartReturnsQRCode(t *testing.T) {
	fake, _ := newFakePassport(t)
	started, errStart := beginScanLogin("测试账号")
	if errStart != nil {
		t.Fatalf("启动扫码登录失败：%v", errStart)
	}
	if started.State == "" || !strings.HasPrefix(started.QRImage, "data:image/png;base64,") {
		t.Fatalf("应返回二维码 data URL 与会话标识：%+v", started)
	}
	req, ok := fake.lastRequestFor(directQRLoginPath)
	if !ok {
		t.Fatal("应请求 passport get_qrcode 接口")
	}
	query, _ := url.ParseQuery(req.RawQuery)
	for key, want := range map[string]string{
		"aid":                    directCLIAID,
		"version_code":           directCLIPCVersion,
		"passport_jssdk_version": "5.4.1",
		"passport_jssdk_type":    "lite",
		"device_platform":        "desktop",
		"is_from_ttaccountsdk":   "1",
	} {
		if got := query.Get(key); got != want {
			t.Errorf("get_qrcode 参数 %s=%q，期望 %q", key, got, want)
		}
	}
	if query.Get("sign") == "" || query.Get("qs") == "" || query.Get("ts") == "" {
		t.Errorf("get_qrcode 缺少签名参数：%v", query)
	}
	if req.Header.Get("x-tt-passport-aid-sign") == "" || req.Header.Get("x-tt-passport-trace-id") == "" {
		t.Errorf("get_qrcode 缺少 passport 签名头：%+v", req.Header)
	}
	if req.Header.Get("User-Agent") != directCLIUserAgentLogin {
		t.Errorf("get_qrcode UA 应为 %s，实际 %q", directCLIUserAgentLogin, req.Header.Get("User-Agent"))
	}
	if req.Header.Get("Cookie") != "" {
		t.Errorf("获取二维码请求不得携带 Cookie：%q", req.Header.Get("Cookie"))
	}
	if !strings.Contains(started.URL, "/v0/resource/plugins/"+providerName+"/login?state=") {
		t.Errorf("登录页地址不符：%q", started.URL)
	}
}

// TestLoginPollPendingThenConfirmWritesAccount 校验轮询等待、扫码、确认并写账号文件。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖完整扫码登录三态与账号落盘。
func TestLoginPollPendingThenConfirmWritesAccount(t *testing.T) {
	fake, _ := newFakePassport(t)
	fake.setRedirectCookieMaxAge(3600)
	started, errStart := beginScanLogin("扫码测试账号")
	if errStart != nil {
		t.Fatalf("启动扫码登录失败：%v", errStart)
	}
	fake.setPolls(
		`{"data":{"status":"new"}}`,
		`{"data":{"status":"scanned"}}`,
		`{"data":{"status":"confirmed","redirect_url":"/chat/"}}`,
	)
	resp, extra := pollScanLogin(started.State)
	if resp.Status != pluginapi.AuthLoginStatusPending || extra.Status != "pending" {
		t.Fatalf("首次轮询应为等待扫码：resp=%+v extra=%+v", resp, extra)
	}
	resp, extra = pollScanLogin(started.State)
	if resp.Status != pluginapi.AuthLoginStatusPending || !strings.Contains(resp.Message, "确认") {
		t.Fatalf("第二次轮询应为已扫码待确认：resp=%+v extra=%+v", resp, extra)
	}
	resp, extra = pollScanLogin(started.State)
	if resp.Status != pluginapi.AuthLoginStatusSuccess || extra.Status != "success" {
		t.Fatalf("第三次轮询应登录成功：resp=%+v extra=%+v", resp, extra)
	}
	secUserID := "MS4wLjABAAAA-test-sec-user"
	digest := sha256.Sum256([]byte(secUserID))
	wantAuthID := doubaoAuthFilePrefix + hex.EncodeToString(digest[:8])
	if extra.AuthID != wantAuthID || resp.Auth.ID != authFileNameOf(wantAuthID) {
		t.Fatalf("账号标识应由 sec_user_id 哈希生成：extra=%q auth.id=%q want=%q", extra.AuthID, resp.Auth.ID, wantAuthID)
	}
	path := resolveAuthFilePath(wantAuthID, "")
	saved, errRead := readAuthFile(path)
	if errRead != nil {
		t.Fatalf("应写入账号文件：%v", errRead)
	}
	if !strings.Contains(saved.CookieHeader, "sessionid=direct-session-1") || strings.Contains(saved.CookieHeader, "passport_csrf_token") {
		t.Fatalf("账号 Cookie 应为回调收集的 sessionid 且不含 csrf：%q", saved.CookieHeader)
	}
	if saved.DeviceID == "" || saved.WebID == "" || saved.FP != "verify_"+saved.DeviceID || saved.IID == "" {
		t.Fatalf("账号应保存登录设备参数：%+v", saved)
	}
	if saved.SecUserID != secUserID || saved.UserID != 42424242 || saved.ScreenName != "测试豆包用户" || saved.Label != "扫码测试账号" {
		t.Fatalf("账号身份字段不符：%+v", saved)
	}
	if saved.AuthorizedAt == "" || saved.ExpiresAt == "" {
		t.Fatalf("登录应写入授权时间与授权过期时间：authorized=%q expires=%q", saved.AuthorizedAt, saved.ExpiresAt)
	}
	authorizedAt, errParseAuth := time.Parse(time.RFC3339, saved.AuthorizedAt)
	if errParseAuth != nil || time.Since(authorizedAt) > 2*time.Minute {
		t.Fatalf("授权时间应为本次登录时间：%q err=%v", saved.AuthorizedAt, errParseAuth)
	}
	expiresAt, errParseExpires := time.Parse(time.RFC3339, saved.ExpiresAt)
	if errParseExpires != nil || expiresAt.Before(time.Now().Add(30*time.Minute)) || expiresAt.After(time.Now().Add(90*time.Minute)) {
		t.Fatalf("授权过期时间应约为一小时后：%q err=%v", saved.ExpiresAt, errParseExpires)
	}
	pollCalls := fake.requestsFor(directQRPollPath)
	if len(pollCalls) != 3 {
		t.Fatalf("应发生 3 次 passport 轮询，实际 %d", len(pollCalls))
	}
	for _, call := range pollCalls {
		if call.Header.Get("Cookie") != "" {
			t.Errorf("轮询请求不得携带 Cookie：%q", call.Header.Get("Cookie"))
		}
		query, _ := url.ParseQuery(call.RawQuery)
		if query.Get("token") != "qr-token-1" {
			t.Errorf("轮询请求应携带二维码 token：%v", query)
		}
	}
	status := handleScanLoginStatus(pluginapi.ManagementRequest{Query: url.Values{"state": {started.State}}}, nil)
	if status.StatusCode != http.StatusOK || !strings.Contains(string(status.Body), `"status":"success"`) {
		t.Fatalf("登录状态接口应返回成功：%d %s", status.StatusCode, status.Body)
	}
}

// TestLoginPollExpiredAndErrorStates 校验二维码过期与上游错误状态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖登录失败态文案。
func TestLoginPollExpiredAndErrorStates(t *testing.T) {
	fake, _ := newFakePassport(t)
	started, errStart := beginScanLogin("")
	if errStart != nil {
		t.Fatalf("启动登录失败：%v", errStart)
	}
	fake.setPolls(`{"data":{"error_code":2035,"description":"二维码已过期，请重新获取"}}`)
	resp, extra := pollScanLogin(started.State)
	if resp.Status != pluginapi.AuthLoginStatusError || extra.Status != "error" || !strings.Contains(resp.Message, "过期") {
		t.Fatalf("过期响应应返回错误状态：resp=%+v extra=%+v", resp, extra)
	}

	started2, errStart := beginScanLogin("")
	if errStart != nil {
		t.Fatalf("启动登录失败：%v", errStart)
	}
	fake.setPolls(`{"data":{"error_code":9999,"description":"服务端拒绝登录"}}`)
	resp, extra = pollScanLogin(started2.State)
	if resp.Status != pluginapi.AuthLoginStatusError || !strings.Contains(resp.Message, "9999") {
		t.Fatalf("上游错误应保留错误码：resp=%+v extra=%+v", resp, extra)
	}
}

// TestLoginMFASendAndVerify 校验 2046 二次验证短信发送、限频与校验后完成登录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖二次验证完整链路。
func TestLoginMFASendAndVerify(t *testing.T) {
	fake, _ := newFakePassport(t)
	started, errStart := beginScanLogin("二次验证账号")
	if errStart != nil {
		t.Fatalf("启动登录失败：%v", errStart)
	}
	verification := `{"data":{"error_code":2046,"description":"请完成身份验证","encrypt_uid":"enc-uid-1","verify_ways":[{"verify_way":"mobile_sms_verify","mobile":"138****0000","act_type":22}],"common_params":{"copywriting":"为保证账号安全，请完成身份验证"}}}`
	fake.setPolls(verification, `{"data":{"status":"confirmed","redirect_url":"/chat/"}}`)

	resp, extra := pollScanLogin(started.State)
	if resp.Status != pluginapi.AuthLoginStatusPending || extra.Status != "verification_required" {
		t.Fatalf("2046 响应应进入二次验证：resp=%+v extra=%+v", resp, extra)
	}
	if extra.Verification == nil || extra.Verification["mobile"] != "138****0000" || extra.Verification["sms_available"] != true {
		t.Fatalf("前端验证信息不符：%+v", extra.Verification)
	}
	if _, ok := extra.Verification["encrypt_uid"]; ok {
		t.Fatal("返回前端的验证信息不得包含 encrypt_uid")
	}

	sendRaw, errSend := handleScanLoginSendCodeRoute(pluginapi.ManagementRequest{Body: mustJSON(t, map[string]string{"state": started.State})})
	if errSend != nil {
		t.Fatalf("发送验证码路由失败：%v", errSend)
	}
	_, sendBody := decodeManagementBody(t, sendRaw)
	if sendBody["ok"] != true || sendBody["mobile"] != "138****0000" {
		t.Fatalf("发送验证码结果不符：%+v", sendBody)
	}
	sendCall, ok := fake.lastRequestFor("/passport/web/send_code/")
	if !ok {
		t.Fatal("应请求 passport 发送验证码接口")
	}
	if !strings.Contains(sendCall.Body, "type=3737") || !strings.Contains(sendCall.Body, "encrypt_uid=enc-uid-1") {
		t.Fatalf("发送验证码表单不符：%q", sendCall.Body)
	}

	throttleRaw, _ := handleScanLoginSendCodeRoute(pluginapi.ManagementRequest{Body: mustJSON(t, map[string]string{"state": started.State})})
	respThrottle, throttleBody := decodeManagementBody(t, throttleRaw)
	if respThrottle.StatusCode != http.StatusTooManyRequests || !strings.Contains(directString(throttleBody["error"]), "频繁") {
		t.Fatalf("短时间重复发送验证码应提示频繁：%d %+v", respThrottle.StatusCode, throttleBody)
	}

	verifyRaw, errVerify := handleScanLoginVerifyCodeRoute(pluginapi.ManagementRequest{Body: mustJSON(t, map[string]string{"state": started.State, "code": "123456"})})
	if errVerify != nil {
		t.Fatalf("校验验证码路由失败：%v", errVerify)
	}
	_, verifyBody := decodeManagementBody(t, verifyRaw)
	if verifyBody["status"] != "success" || verifyBody["auth_id"] == "" {
		t.Fatalf("验证码校验后应登录成功：%+v", verifyBody)
	}
	validateCall, ok := fake.lastRequestFor("/passport/web/validate_code/")
	if !ok {
		t.Fatal("应请求 passport 校验验证码接口")
	}
	if !strings.Contains(validateCall.Body, "code=") || strings.Contains(validateCall.Body, "code=123456") {
		t.Fatalf("验证码字段应经过 XOR5 编码：%q", validateCall.Body)
	}
	pollCalls := fake.requestsFor(directQRPollPath)
	if len(pollCalls) != 2 {
		t.Fatalf("验证码校验后应复用参数重发一次轮询，实际轮询 %d 次", len(pollCalls))
	}
	if pollCalls[0].RawQuery != pollCalls[1].RawQuery {
		t.Fatalf("二次验证后的轮询应复用已签名参数：first=%s second=%s", pollCalls[0].RawQuery, pollCalls[1].RawQuery)
	}
}

// TestLoginParseAndRefreshDirect 校验直连账号解析、刷新成功与失效标记。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连账号解析与刷新链路。
func TestLoginParseAndRefreshDirect(t *testing.T) {
	fake, _ := newFakePassport(t)
	accountPath := writeTestDirectAccount(t, "doubao-refreshtest01", "刷新测试账号")

	rawJSON, _ := json.Marshal(&StoredAuth{AuthID: "doubao-parseok", CookieHeader: testDirectCookie})
	parseRaw, errParse := handleParseAuth(mustJSON(t, pluginapi.AuthParseRequest{FileName: "doubao-parseok.json", RawJSON: rawJSON}))
	if errParse != nil {
		t.Fatalf("auth.parse 失败：%v", errParse)
	}
	var parseResp pluginapi.AuthParseResponse
	decodeEnvelopeResult(t, parseRaw, &parseResp)
	if !parseResp.Handled || parseResp.Auth.ID != "doubao-parseok.json" {
		t.Fatalf("含有效 Cookie 的豆包账号应被认领：%+v", parseResp)
	}
	noCookieJSON, _ := json.Marshal(&StoredAuth{AuthID: "doubao-nocookie"})
	parseRaw, _ = handleParseAuth(mustJSON(t, pluginapi.AuthParseRequest{FileName: "doubao-nocookie.json", RawJSON: noCookieJSON}))
	var parseResp2 pluginapi.AuthParseResponse
	decodeEnvelopeResult(t, parseRaw, &parseResp2)
	if parseResp2.Handled {
		t.Fatalf("缺少 sessionid 的账号不应被认领：%+v", parseResp2)
	}

	sa, errRead := readAuthFile(accountPath)
	if errRead != nil {
		t.Fatalf("读取测试账号失败：%v", errRead)
	}
	refreshReq, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: sa.AuthID, StorageJSON: mustJSON(t, sa)})
	refreshRaw, errRefresh := handleRefreshAuth(refreshReq)
	if errRefresh != nil {
		t.Fatalf("auth.refresh 失败：%v", errRefresh)
	}
	var refreshResp pluginapi.AuthRefreshResponse
	decodeEnvelopeResult(t, refreshRaw, &refreshResp)
	var updated StoredAuth
	if errUnmarshal := json.Unmarshal(refreshResp.Auth.StorageJSON, &updated); errUnmarshal != nil {
		t.Fatalf("刷新结果解析失败：%v", errUnmarshal)
	}
	if updated.SecUserID != "MS4wLjABAAAA-test-sec-user" || updated.ScreenName != "测试豆包用户" || updated.AuthInvalid {
		t.Fatalf("刷新应更新身份并清除失效标记：%+v", updated)
	}

	fake.mu.Lock()
	fake.modelStatus = http.StatusUnauthorized
	fake.mu.Unlock()
	_, errExpired := handleRefreshAuth(refreshReq)
	if errExpired == nil {
		t.Fatal("上游 401 时刷新应失败")
	}
	mapped := mapDirectError(errExpired)
	var abiErr *pluginabi.Error
	if !errors.As(mapped, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("刷新失效应映射 401：%v", mapped)
	}
	reloaded, errReload := readAuthFile(accountPath)
	if errReload != nil {
		t.Fatalf("重读账号失败：%v", errReload)
	}
	if !reloaded.AuthInvalid {
		t.Fatalf("刷新判定登录失效后应落盘标记：%+v", reloaded)
	}
}

// TestLoginManagementRoutes 校验管理路由与登录桥接页行为。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖面板登录与删除路由。
func TestLoginManagementRoutes(t *testing.T) {
	_, _ = newFakePassport(t)
	writeTestDirectAccount(t, "doubao-routetest01", "路由测试账号")

	startRaw, errStart := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/login/start",
		Body:   mustJSON(t, map[string]string{"label": "面板账号"}),
	}))
	if errStart != nil {
		t.Fatalf("login/start 路由失败：%v", errStart)
	}
	_, startBody := decodeManagementBody(t, startRaw)
	state, _ := startBody["state"].(string)
	if startBody["ok"] != true || state == "" || !strings.HasPrefix(directString(startBody["qr_image"]), "data:image/png;base64,") {
		t.Fatalf("login/start 返回不符：%+v", startBody)
	}

	pollRaw, errPoll := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/login/poll?state=" + url.QueryEscape(state),
		Query:  url.Values{"state": {state}},
	}))
	if errPoll != nil {
		t.Fatalf("login/poll 路由失败：%v", errPoll)
	}
	_, pollBody := decodeManagementBody(t, pollRaw)
	if pollBody["status"] != "pending" {
		t.Fatalf("login/poll 首次应等待扫码：%+v", pollBody)
	}

	page := handleLoginBridge(state, "")
	pageText := string(page.Body)
	for _, marker := range []string{"豆包扫码登录", `id="mfa"`, "login/send-code", "login/verify-code"} {
		if !strings.Contains(pageText, marker) {
			t.Errorf("登录桥接页缺少 %q", marker)
		}
	}

	logoutRaw, errLogout := handleManagement(mustJSON(t, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/logout",
		Body:   mustJSON(t, map[string]string{"auth_id": "doubao-routetest01"}),
	}))
	if errLogout != nil {
		t.Fatalf("logout 路由失败：%v", errLogout)
	}
	_, logoutBody := decodeManagementBody(t, logoutRaw)
	if logoutBody["ok"] != true {
		t.Fatalf("logout 应成功：%+v", logoutBody)
	}
	if _, errStat := os.Stat(resolveAuthFilePath("doubao-routetest01", "")); !os.IsNotExist(errStat) {
		t.Fatalf("logout 后账号文件应被删除：%v", errStat)
	}
}

// TestAuthDataIDMatchesHostFileName 校验登录返回的 AuthData.ID 与账号文件名一致。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用宿主导入去重约定测试。
func TestAuthDataIDMatchesHostFileName(t *testing.T) {
	sa := &StoredAuth{AuthID: "doubao-abc12345", Label: "测试"}
	auth := authDataForLogin(sa)
	if auth.ID != "doubao-abc12345.json" || auth.FileName != "doubao-abc12345.json" {
		t.Fatalf("AuthData.ID 应为带 .json 的文件名：%+v", auth)
	}
}

// TestListAllAuthFilesDedupesByAuthID 校验账号列表按 AuthID 去重。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用重复注册收敛测试。
func TestListAllAuthFilesDedupesByAuthID(t *testing.T) {
	list := dedupeAuthByID([]*StoredAuth{
		{AuthID: "doubao-a"},
		nil,
		{AuthID: "doubao-a"},
		{AuthID: "doubao-b"},
	})
	if len(list) != 2 {
		t.Fatalf("应按 AuthID 去重为 2 条：%+v", list)
	}
}
