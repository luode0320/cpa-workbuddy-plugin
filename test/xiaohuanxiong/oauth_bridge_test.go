package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// TestOAuthCallbackFileOneShot 断言宿主回调文件的写入、一次性读取与 state 不一致拒绝。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：覆盖宿主 OAuth 回调文件消费与防串用。
func TestOAuthCallbackFileOneShot(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	state := "state-bridge-1"
	// 1. 未写入时返回缺失错误，且不生成文件。
	if _, err := readOAuthCallbackFile(dir, state); err != errOAuthCallbackFileMissing {
		t.Fatalf("未写入回调文件期望 errOAuthCallbackFileMissing，实际 %v", err)
	}
	// 2. 写入后可读取，内容与 state 一致。
	if err := writeOAuthCallbackFile(dir, state, "code-one-shot"); err != nil {
		t.Fatalf("写入回调文件失败: %v", err)
	}
	path := oauthCallbackFilePath(dir, state)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("回调文件期望存在于 %s: %v", path, err)
	}
	payload, err := readOAuthCallbackFile(dir, state)
	if err != nil {
		t.Fatalf("读取回调文件失败: %v", err)
	}
	if payload.Code != "code-one-shot" || payload.State != state {
		t.Fatalf("回调文件内容不符合预期: %+v", payload)
	}
	// 3. 读取即删除：第二次读取返回缺失，避免重复兑换同一授权码。
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("回调文件读取后应被删除，stat 错误: %v", err)
	}
	if _, err := readOAuthCallbackFile(dir, state); err != errOAuthCallbackFileMissing {
		t.Fatalf("回调文件二次读取期望 errOAuthCallbackFileMissing，实际 %v", err)
	}
	// 4. 文件内 state 与请求 state 不一致时拒绝（防伪造/串用），且文件同样被消费。
	if err := writeOAuthCallbackFile(dir, "other-state", "code-other"); err != nil {
		t.Fatalf("写入 other-state 回调文件失败: %v", err)
	}
	otherPath := oauthCallbackFilePath(dir, "other-state")
	raw, err := os.ReadFile(otherPath)
	if err != nil {
		t.Fatalf("读取 other-state 回调文件失败: %v", err)
	}
	// 把内容里的 state 改成不匹配值，模拟被篡改的文件。
	mismatch := strings.Replace(string(raw), "\"other-state\"", "\"tampered-state\"", 1)
	if err := os.WriteFile(otherPath, []byte(mismatch), 0o600); err != nil {
		t.Fatalf("改写回调文件失败: %v", err)
	}
	if _, err := readOAuthCallbackFile(dir, "other-state"); err == nil {
		t.Fatalf("state 不一致的回调文件期望报错，实际成功")
	}
	// 5. 空参数安全返回缺失错误。
	if _, err := readOAuthCallbackFile("", state); err != errOAuthCallbackFileMissing {
		t.Fatalf("空 authDir 期望 errOAuthCallbackFileMissing，实际 %v", err)
	}
	if _, err := readOAuthCallbackFile(dir, ""); err != errOAuthCallbackFileMissing {
		t.Fatalf("空 state 期望 errOAuthCallbackFileMissing，实际 %v", err)
	}
}

// TestLoginBridgePageAndSubmit 断言桥接页渲染官方授权链接与粘贴框，提交回调深链后写入宿主回调文件。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：覆盖宿主登录入口桥接页与授权码提交闭环。
func TestLoginBridgePageAndSubmit(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	state := strings.Repeat("b", 64)
	pendingLoginStore.put(state, time.Now(), time.Now().Add(loginTTL))
	t.Cleanup(func() { pendingLoginStore.remove(state) })

	// 1. 首次打开：渲染引导页，含官方授权链接、粘贴框与「完成登录」按钮，且不回显脚本错误。
	env := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, map[string][]string{"state": {state}}, nil)
	resp := xhxDecodeManagementResponse(t, env)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("桥接页状态码期望 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Headers.Get(headerContentType); !strings.Contains(got, "text/html") {
		t.Fatalf("桥接页 Content-Type 期望 text/html，实际 %q", got)
	}
	page := string(resp.Body)
	if !strings.Contains(page, loginBridgePageTitle) || !strings.Contains(page, htmlEscape(authorizeURL(state))) {
		t.Fatalf("桥接页应包含标题与官方授权链接，实际正文: %s", page)
	}
	if !strings.Contains(page, htmlEscape(loginBridgePastePlaceholder)) || !strings.Contains(page, "完成登录") {
		t.Fatalf("桥接页应包含粘贴框与提交按钮，实际正文: %s", page)
	}
	if _, err := os.Stat(oauthCallbackFilePath(dir, state)); !os.IsNotExist(err) {
		t.Fatalf("未提交前不应生成回调文件，stat 错误: %v", err)
	}
	// 2. 提交非法粘贴内容（含空格或缺少 code 的链接）：提示无法解析，不写回调文件。
	for _, badInput := range []string{"not a callback url", "https://xiaohuanxiong.com/code/authorize"} {
		badEnv := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, map[string][]string{
			"state": {state},
			"url":   {badInput},
		}, nil)
		badPage := string(xhxDecodeManagementResponse(t, badEnv).Body)
		if !strings.Contains(badPage, "未能从粘贴的地址中解析出授权码") {
			t.Fatalf("非法粘贴内容 %q 应提示解析失败，实际正文: %s", badInput, badPage)
		}
		if _, err := os.Stat(oauthCallbackFilePath(dir, state)); !os.IsNotExist(err) {
			t.Fatalf("非法粘贴 %q 不应生成回调文件，stat 错误: %v", badInput, err)
		}
	}
	// 3. 提交客户端深链：写入宿主格式回调文件，页面提示已提交。
	deepLink := "office-raccoon://auth/callback?code=code-from-bridge&state="
	okEnv := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, map[string][]string{
		"state": {state},
		"url":   {deepLink},
	}, nil)
	okPage := string(xhxDecodeManagementResponse(t, okEnv).Body)
	if !strings.Contains(okPage, "授权码已提交") {
		t.Fatalf("提交成功应显示已提交提示，实际正文: %s", okPage)
	}
	raw, err := os.ReadFile(oauthCallbackFilePath(dir, state))
	if err != nil {
		t.Fatalf("提交后应生成回调文件: %v", err)
	}
	var payload oauthCallbackFilePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("回调文件不是合法 JSON: %v，原文: %s", err, string(raw))
	}
	if payload.Code != "code-from-bridge" || payload.State != state {
		t.Fatalf("回调文件内容不符合预期: %+v", payload)
	}
	// 3.1 提交 loopback 回调地址（授权页新回调形态）：同样写入宿主格式回调文件。
	loopbackURL := loopbackRedirectURL(state) + "?code=code-from-loopback&state=" + state
	loopbackEnv := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, map[string][]string{
		"state": {state},
		"url":   {loopbackURL},
	}, nil)
	loopbackPage := string(xhxDecodeManagementResponse(t, loopbackEnv).Body)
	if !strings.Contains(loopbackPage, "授权码已提交") {
		t.Fatalf("提交 loopback 回调地址应显示已提交提示，实际正文: %s", loopbackPage)
	}
	rawLoopback, errLoopback := os.ReadFile(oauthCallbackFilePath(dir, state))
	if errLoopback != nil {
		t.Fatalf("提交 loopback 回调地址后应生成回调文件: %v", errLoopback)
	}
	var payloadLoopback oauthCallbackFilePayload
	if err := json.Unmarshal(rawLoopback, &payloadLoopback); err != nil {
		t.Fatalf("loopback 回调文件不是合法 JSON: %v，原文: %s", err, string(rawLoopback))
	}
	if payloadLoopback.Code != "code-from-loopback" || payloadLoopback.State != state {
		t.Fatalf("loopback 回调文件内容不符合预期: %+v", payloadLoopback)
	}
	// 4. 未知 state 与缺少 state：提示会话不存在/缺少参数，不写文件。
	unknownEnv := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, map[string][]string{
		"state": {"no-such-bridge-state"},
		"url":   {deepLink},
	}, nil)
	unknownPage := string(xhxDecodeManagementResponse(t, unknownEnv).Body)
	if !strings.Contains(unknownPage, "授权会话不存在或已完成") {
		t.Fatalf("未知 state 应提示会话不存在，实际正文: %s", unknownPage)
	}
	missingEnv := xhxManagementCall(t, http.MethodGet, loginBridgeFullPath, nil, nil)
	missingPage := string(xhxDecodeManagementResponse(t, missingEnv).Body)
	if !strings.Contains(missingPage, "缺少 state 参数") {
		t.Fatalf("缺少 state 应提示参数缺失，实际正文: %s", missingPage)
	}
	// 5. 资源表登记 /login/bridge，且路径与资源前缀一致。
	reg := managementRegistration()
	foundBridge := false
	for _, resource := range reg.Resources {
		if resource.Path == loginBridgePath {
			foundBridge = true
		}
	}
	if !foundBridge {
		t.Fatalf("管理资源表缺少 %s 条目: %+v", loginBridgePath, reg.Resources)
	}
	if loginBridgeFullPath != resourceBase+loginBridgePath {
		t.Fatalf("桥接页完整路径期望 %s%s，实际 %s", resourceBase, loginBridgePath, loginBridgeFullPath)
	}
}

// TestLoginPollConsumesCallbackFile 断言宿主轮询在 metadata 无授权码时消费回调文件并完成登录。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：覆盖「授权成功没有回调」修复的宿主轮询主链路。
func TestLoginPollConsumesCallbackFile(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	exp := time.Now().Add(time.Hour).Unix()
	loginToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uidcallback",
		"exp": exp,
	})
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, jsonContentType)
		switch r.URL.Path {
		case loginWithCodePath:
			var body struct {
				AuthorizationCode string `json:"authorization_code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.AuthorizationCode != "code-file-1" {
				t.Errorf("授权码兑换请求体期望 code-file-1，实际 %q", body.AuthorizationCode)
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"` + loginToken + `","refresh_token":"rt-file","office_identity":"personal"}}`))
		case userInfoPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"user_id":"uidcallback"}}`))
		case iamConfirmPath, bindDevicePath:
			_, _ = w.Write([]byte(`{"code":0}`))
		default:
			t.Errorf("收到未预期上游路径: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	// 1. 发起登录，得到桥接页 state。
	startEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginStart, []byte(`{}`))
	var startRes pluginapi.AuthLoginStartResponse
	xhxDecodeResult(t, startEnv, &startRes)
	state := startRes.State
	if state == "" {
		t.Fatalf("登录 state 为空: %+v", startRes)
	}
	// 2. 模拟桥接页提交：写入宿主回调文件。
	if err := writeOAuthCallbackFile(dir, state, "code-file-1"); err != nil {
		t.Fatalf("写入回调文件失败: %v", err)
	}
	// 3. 宿主轮询（metadata 为空）读取回调文件并兑换成功。
	pollEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginPoll, xhxMustJSON(t, pluginapi.AuthLoginPollRequest{
		Provider: providerName,
		State:    state,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	}))
	var pollRes pluginapi.AuthLoginPollResponse
	xhxDecodeResult(t, pollEnv, &pollRes)
	if pollRes.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("回调文件提交后轮询期望 success，实际 %s（%s）", pollRes.Status, pollRes.Message)
	}
	if pollRes.Auth.ID != "uidcallback" || pollRes.Auth.Provider != providerName {
		t.Fatalf("登录成功 AuthData 不符合预期: %+v", pollRes.Auth)
	}
	// 4. 回调文件已被消费：不应残留。
	if _, err := os.Stat(oauthCallbackFilePath(dir, state)); !os.IsNotExist(err) {
		t.Fatalf("轮询成功后回调文件应被删除，stat 错误: %v", err)
	}
	// 5. 回调文件携带 error 时返回 error 并清理会话。
	state2 := "state-callback-error"
	pendingLoginStore.put(state2, time.Now(), time.Now().Add(loginTTL))
	if err := writeOAuthCallbackFile(dir, state2, ""); err != nil {
		t.Fatalf("写入错误回调文件失败: %v", err)
	}
	errPayload := oauthCallbackFilePayload{State: state2, Error: "user denied"}
	errRaw, _ := json.Marshal(errPayload)
	if err := os.WriteFile(oauthCallbackFilePath(dir, state2), errRaw, 0o600); err != nil {
		t.Fatalf("写入错误回调内容失败: %v", err)
	}
	errEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginPoll, xhxMustJSON(t, pluginapi.AuthLoginPollRequest{
		Provider: providerName,
		State:    state2,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	}))
	var errRes pluginapi.AuthLoginPollResponse
	xhxDecodeResult(t, errEnv, &errRes)
	if errRes.Status != pluginapi.AuthLoginStatusError || !strings.Contains(errRes.Message, "user denied") {
		t.Fatalf("错误回调期望 error 且透传原因，实际 %s（%s）", errRes.Status, errRes.Message)
	}
	if _, ok := pendingLoginStore.get(state2); ok {
		t.Fatalf("错误回调后应清理 pending 会话")
	}
}

// TestLoginBridgeURLForStateEscapesState 断言桥接页 URL 对 state 做查询转义。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：覆盖 state 含特殊字符时的 URL 构造。
func TestLoginBridgeURLForStateEscapesState(t *testing.T) {
	got := loginBridgeURLForState("a b&c")
	want := loginBridgeFullPath + "?state=" + url.QueryEscape("a b&c")
	if got != want {
		t.Fatalf("桥接页 URL 期望 %s，实际 %s", want, got)
	}
	if !strings.HasPrefix(loginBridgeFullPath, resourceBase) {
		t.Fatalf("桥接页路径应以资源前缀 %s 开头，实际 %s", resourceBase, loginBridgeFullPath)
	}
}
