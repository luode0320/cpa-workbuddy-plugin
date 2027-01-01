package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// isolateAccounts 把账号目录指向临时目录，并在测试结束后恢复。
// [参数] t: 测试上下文。
// [返回] 临时目录路径。
// 最近修改时间：2026-10-17；改动原因：新增，避免测试读写真实账号目录。
func isolateAccounts(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := getAccountsDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir(prev) })
	return dir
}

// resetLoginSessions 清空扫码与旧回调会话表并回收后台登录进程。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：登录改为命令行扫码会话，测试需同时清理扫码进程。
func resetLoginSessions() {
	scanLoginSessionsMu.Lock()
	sessions := make([]*scanLoginSession, 0, len(scanLoginSessions))
	for _, session := range scanLoginSessions {
		if session != nil {
			sessions = append(sessions, session)
		}
	}
	scanLoginSessions = make(map[string]*scanLoginSession)
	scanLoginSessionsMu.Unlock()
	for _, session := range sessions {
		stopScanLoginSession(session)
	}
}

// decodeEnvelopeResult 解析信封里的 result。
// [参数] t: 测试上下文；raw: 信封 JSON；dst: 目标结构。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，测试断言辅助。
func decodeEnvelopeResult(t *testing.T, raw []byte, dst any) {
	t.Helper()
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		t.Fatalf("信封解析失败：%v（原文 %s）", errUnmarshal, truncateText(string(raw), 200))
	}
	if !env.OK {
		t.Fatalf("信封 ok=false：%s", truncateText(string(raw), 200))
	}
	if errUnmarshal := json.Unmarshal(env.Result, dst); errUnmarshal != nil {
		t.Fatalf("result 解析失败：%v（原文 %s）", errUnmarshal, truncateText(string(env.Result), 200))
	}
}

// writeLoginCLIScript 写入一份可模拟扫码、状态探测与退出的测试命令行脚本。
// [参数] t: 测试上下文；body: 脚本正文。
// [返回] 脚本绝对路径。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，登录链路改用命令行夹具。
func writeLoginCLIScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "doubao")
	if errWrite := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); errWrite != nil {
		t.Fatalf("写入测试命令行脚本失败：%v", errWrite)
	}
	return path
}

// setLoginTestConfig 写入测试配置并在用例结束后恢复。
// [参数] t: 测试上下文；cfg: 测试配置。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，隔离命令行路径与登录超时配置。
func setLoginTestConfig(t *testing.T, cfg Config) {
	t.Helper()
	saved, _ := activeConfig.Load().(Config)
	activeConfig.Store(cfg)
	t.Cleanup(func() { activeConfig.Store(saved) })
}

// setupLoginCLIFixture 准备扫码登录测试的脚本、环境变量和账号目录。
// [参数] t: 测试上下文；authScript: auth 子命令状态脚本正文。
// [返回] 登录日志、二维码与登录成功标记路径。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，登录三态测试共用命令行夹具。
func setupLoginCLIFixture(t *testing.T, authScript string) (logPath, qrPath, markerPath string) {
	t.Helper()
	isolateAccounts(t)
	resetLoginSessions()
	t.Cleanup(resetLoginSessions)
	dir := t.TempDir()
	logPath = filepath.Join(dir, "login.log")
	qrPath = filepath.Join(dir, "qr.png")
	markerPath = filepath.Join(dir, "logged")
	t.Setenv("TEST_LOGIN_LOG", logPath)
	t.Setenv("TEST_LOGIN_QR", qrPath)
	t.Setenv("TEST_LOGIN_LOGGED", markerPath)
	scriptBody := `if [ "$1" = "login" ]; then
printf 'PNGDATA' > "$TEST_LOGIN_QR"
printf 'args=%s|empty=%s|env=%s\n' "$*" "$( [ -z "$(ls -A . 2>/dev/null)" ] && printf yes || printf no )" "$XDG_DATA_HOME" >> "$TEST_LOGIN_LOG"
printf 'QR_IMAGE=%s\n' "$TEST_LOGIN_QR"
sleep 5
exit 0
fi
if [ "$1" = "auth" ]; then
` + authScript + `
exit 4
fi
if [ "$1" = "logout" ]; then
exit 0
fi
exit 2`
	script := writeLoginCLIScript(t, scriptBody)
	cfg := defaultConfig()
	cfg.CLIPath = script
	setLoginTestConfig(t, cfg)
	return logPath, qrPath, markerPath
}

const loginTestAuthScript = `if [ -f "$TEST_LOGIN_LOGGED" ]; then
printf '登录成功，账号已通过验证\n用户 ID：42424242\n'
exit 0
fi
echo 'login_required: 当前未登录' >&2
exit 4`

// decodeManagementBody 解析管理响应信封并取出管理响应体 JSON。
// [参数] t: 测试上下文；raw: 响应信封。
// [返回] 管理响应与响应体对象。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，管理路由断言辅助。
func decodeManagementBody(t *testing.T, raw []byte) (pluginapi.ManagementResponse, map[string]any) {
	t.Helper()
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		t.Fatalf("管理信封异常：err=%v raw=%s", errUnmarshal, truncateText(string(raw), 300))
	}
	var resp pluginapi.ManagementResponse
	if errUnmarshal := json.Unmarshal(env.Result, &resp); errUnmarshal != nil {
		t.Fatalf("管理响应解析失败：%v", errUnmarshal)
	}
	var body map[string]any
	if len(resp.Body) > 0 {
		_ = json.Unmarshal(resp.Body, &body)
	}
	return resp, body
}

// TestLoginStartReturnsQRCode 校验启动命令行扫码登录、读取二维码与账号目录隔离。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖 AC-10 扫码启动与二维码展示。
func TestLoginStartReturnsQRCode(t *testing.T) {
	logPath, qrPath, _ := setupLoginCLIFixture(t, loginTestAuthScript)
	raw, errStart := handleStartLogin([]byte(`{"metadata":{"label":"测试扫码号"}}`))
	if errStart != nil {
		t.Fatalf("登录起点不应失败：%v", errStart)
	}
	var start pluginapi.AuthLoginStartResponse
	decodeEnvelopeResult(t, raw, &start)
	if strings.TrimSpace(start.State) == "" || !strings.Contains(start.URL, "/login?state=") {
		t.Fatalf("登录响应缺少 state 或登录页地址：%+v", start)
	}
	if !start.ExpiresAt.After(time.Now()) {
		t.Fatalf("登录会话过期时间应晚于当前时间：%v", start.ExpiresAt)
	}
	qrImage, _ := start.Metadata["qr_image"].(string)
	if !strings.HasPrefix(qrImage, "data:image/png;base64,") {
		t.Fatalf("应返回二维码图片数据地址：%q", qrImage)
	}
	if _, errStat := os.Stat(qrPath); errStat != nil {
		t.Fatalf("二维码文件应已输出：%v", errStat)
	}
	logRaw, errRead := os.ReadFile(logPath)
	if errRead != nil {
		t.Fatalf("读取登录调用日志失败：%v", errRead)
	}
	logText := string(logRaw)
	for _, want := range []string{"args=login --qr=png", "empty=yes", "env=" + getAccountsDir() + "/profiles/pending-"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("登录命令日志缺少 %q：%s", want, logText)
		}
	}
}

// TestLoginPollPendingThenSuccess 校验扫码轮询从 pending 到 success 并写账号文件。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖 AC-10 登录三态成功闭环。
func TestLoginPollPendingThenSuccess(t *testing.T) {
	_, _, markerPath := setupLoginCLIFixture(t, loginTestAuthScript)
	startRaw, errStart := handleStartLogin([]byte(`{"metadata":{"label":"测试扫码号"}}`))
	if errStart != nil {
		t.Fatalf("启动扫码失败：%v", errStart)
	}
	var start pluginapi.AuthLoginStartResponse
	decodeEnvelopeResult(t, startRaw, &start)
	pollBody, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: start.State})

	pendingRaw, errPoll := handlePollLogin(pollBody)
	if errPoll != nil {
		t.Fatalf("pending 轮询不应报错：%v", errPoll)
	}
	var pending pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, pendingRaw, &pending)
	if pending.Status != pluginapi.AuthLoginStatusPending || !strings.Contains(pending.Message, "扫码") {
		t.Fatalf("未扫码时应为 pending：%+v", pending)
	}

	if errWrite := os.WriteFile(markerPath, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入登录成功标记失败：%v", errWrite)
	}
	successRaw, errPoll := handlePollLogin(pollBody)
	if errPoll != nil {
		t.Fatalf("success 轮询不应报错：%v", errPoll)
	}
	var success pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, successRaw, &success)
	expectedAuthID := cliAuthIDForUser("42424242")
	if success.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("扫码确认后应为 success：%+v", success)
	}
	if success.Auth.ID != expectedAuthID+".json" || success.Auth.Provider != providerName {
		t.Fatalf("账号标识或 provider 不符：%+v", success.Auth)
	}
	var account StoredAuth
	if errUnmarshal := json.Unmarshal(success.Auth.StorageJSON, &account); errUnmarshal != nil {
		t.Fatalf("账号 StorageJSON 解析失败：%v", errUnmarshal)
	}
	if account.AuthID != expectedAuthID || account.ProfileDir == "" || account.UserID != 42424242 {
		t.Fatalf("账号字段不符：%+v", account)
	}
	if account.Label != "测试扫码号" {
		t.Fatalf("账号标签不符：%+v", account)
	}
	if rawAccount, _ := json.Marshal(account); strings.Contains(string(rawAccount), legacyCredentialKey()) || strings.Contains(string(rawAccount), `"cookies"`) {
		t.Fatalf("账号文件不应携带旧 Cookie 字段：%s", string(rawAccount))
	}
	if _, errStat := os.Stat(filepath.Join(getAccountsDir(), expectedAuthID+".json")); errStat != nil {
		t.Fatalf("账号文件应已落盘：%v", errStat)
	}
	againRaw, _ := handlePollLogin(pollBody)
	var again pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, againRaw, &again)
	if again.Status != pluginapi.AuthLoginStatusSuccess || again.Auth.ID != success.Auth.ID {
		t.Fatalf("已完成的扫码会话应保持成功状态：%+v", again)
	}
}

// TestLoginPollExpiredAndProbeFailure 校验过期会话与状态探测失败返回明确错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖登录过期与探测失败。
func TestLoginPollExpiredAndProbeFailure(t *testing.T) {
	setupLoginCLIFixture(t, loginTestAuthScript)
	startRaw, _ := handleStartLogin(nil)
	var start pluginapi.AuthLoginStartResponse
	decodeEnvelopeResult(t, startRaw, &start)
	pollBody, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: start.State})

	scanLoginSessionsMu.Lock()
	scanLoginSessions[start.State].startedAt = time.Now().Add(-loginStateTTL - time.Second)
	scanLoginSessionsMu.Unlock()
	expiredRaw, _ := handlePollLogin(pollBody)
	var expired pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, expiredRaw, &expired)
	if expired.Status != pluginapi.AuthLoginStatusError || (!strings.Contains(expired.Message, "过期") && !strings.Contains(expired.Message, "不存在")) {
		t.Fatalf("过期会话应返回明确错误：%+v", expired)
	}

	isolateAccounts(t)
	resetLoginSessions()
	t.Cleanup(resetLoginSessions)
	dir := t.TempDir()
	qrPath := filepath.Join(dir, "qr.png")
	t.Setenv("TEST_LOGIN_QR", qrPath)
	script := writeLoginCLIScript(t, `if [ "$1" = "login" ]; then
printf 'PNGDATA' > "$TEST_LOGIN_QR"
printf 'QR_IMAGE=%s\n' "$TEST_LOGIN_QR"
sleep 3
fi
if [ "$1" = "auth" ]; then
exec sleep 2
fi
exit 2`)
	cfg := defaultConfig()
	cfg.CLIPath = script
	setLoginTestConfig(t, cfg)
	oldProbeWait := scanLoginProbeWait
	scanLoginProbeWait = 60 * time.Millisecond
	t.Cleanup(func() { scanLoginProbeWait = oldProbeWait })

	startRaw2, errStart2 := handleStartLogin(nil)
	if errStart2 != nil {
		t.Fatalf("第二个扫码会话启动失败：%v", errStart2)
	}
	var start2 pluginapi.AuthLoginStartResponse
	decodeEnvelopeResult(t, startRaw2, &start2)
	pollBody2, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: start2.State})
	failedRaw, _ := handlePollLogin(pollBody2)
	var failed pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, failedRaw, &failed)
	if failed.Status != pluginapi.AuthLoginStatusError || !strings.Contains(failed.Message, "探测登录状态失败") {
		t.Fatalf("状态探测失败应返回 error：%+v", failed)
	}
}

// TestLoginStartFailureAndTimeout 校验缺少命令行、登录命令失败与二维码超时的明确错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖启动失败与超时。
func TestLoginStartFailureAndTimeout(t *testing.T) {
	t.Run("缺少命令行", func(t *testing.T) {
		isolateAccounts(t)
		resetLoginSessions()
		cfg := defaultConfig()
		cfg.CLIPath = filepath.Join(t.TempDir(), "missing-doubao")
		setLoginTestConfig(t, cfg)
		if _, errStart := handleStartLogin(nil); errStart == nil || !strings.Contains(errStart.Error(), "cli_path") {
			t.Fatalf("缺少命令行应返回带路径的明确错误：%v", errStart)
		}
	})

	t.Run("登录命令失败", func(t *testing.T) {
		isolateAccounts(t)
		resetLoginSessions()
		script := writeLoginCLIScript(t, "if [ \"$1\" = \"login\" ]; then echo boom >&2; exit 2; fi\nexit 2")
		cfg := defaultConfig()
		cfg.CLIPath = script
		setLoginTestConfig(t, cfg)
		if _, errStart := handleStartLogin(nil); errStart == nil || !strings.Contains(errStart.Error(), "boom") {
			t.Fatalf("登录命令失败应返回明确错误：%v", errStart)
		}
	})

	t.Run("二维码超时", func(t *testing.T) {
		isolateAccounts(t)
		resetLoginSessions()
		t.Cleanup(resetLoginSessions)
		script := writeLoginCLIScript(t, "if [ \"$1\" = \"login\" ]; then sleep 5; fi\nexit 2")
		cfg := defaultConfig()
		cfg.CLIPath = script
		setLoginTestConfig(t, cfg)
		oldWait := scanLoginQRWait
		scanLoginQRWait = 80 * time.Millisecond
		t.Cleanup(func() { scanLoginQRWait = oldWait })
		if _, errStart := handleStartLogin(nil); errStart == nil || !strings.Contains(errStart.Error(), "超时") {
			t.Fatalf("二维码超时应返回明确错误：%v", errStart)
		}
	})
}

// TestLoginParseAuthCLI 校验新结构账号认领与旧 Cookie 文件拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖新账号文件认领边界。
func TestLoginParseAuthCLI(t *testing.T) {
	valid := StoredAuth{Type: providerName, Provider: providerName, AuthID: "doubao-cli0001", ProfileDir: t.TempDir(), Label: "命令行测试号", UserID: 123456789}
	rawValid, _ := json.Marshal(valid)
	req, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: "doubao-cli0001.json", RawJSON: rawValid})
	respRaw, errParse := handleParseAuth(req)
	if errParse != nil {
		t.Fatalf("解析不应报错：%v", errParse)
	}
	var resp pluginapi.AuthParseResponse
	decodeEnvelopeResult(t, respRaw, &resp)
	if !resp.Handled || resp.Auth.ID != "doubao-cli0001.json" {
		t.Fatalf("新结构命令行账号应被认领：%+v", resp)
	}
	var stored StoredAuth
	if errUnmarshal := json.Unmarshal(resp.Auth.StorageJSON, &stored); errUnmarshal != nil || stored.ProfileDir != valid.ProfileDir {
		t.Fatalf("认领结果应保留 profile_dir：err=%v stored=%+v", errUnmarshal, stored)
	}

	oldCookie, _ := json.Marshal(map[string]any{"type": providerName, "auth_id": "doubao-old0001", legacyCredentialKey(): "sessionid=test"})
	reqOld, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: "doubao-old0001.json", RawJSON: oldCookie})
	oldRaw, _ := handleParseAuth(reqOld)
	var oldResp pluginapi.AuthParseResponse
	decodeEnvelopeResult(t, oldRaw, &oldResp)
	if oldResp.Handled {
		t.Fatal("旧 Cookie 账号文件不应被认领")
	}

	mixed, _ := json.Marshal(map[string]any{"type": providerName, "auth_id": "doubao-mix0001", "profile_dir": t.TempDir(), legacyCredentialKey(): "sessionid=test"})
	reqMix, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: "doubao-mix0001.json", RawJSON: mixed})
	mixRaw, _ := handleParseAuth(reqMix)
	var mixResp pluginapi.AuthParseResponse
	decodeEnvelopeResult(t, mixRaw, &mixResp)
	if mixResp.Handled {
		t.Fatal("同时带旧 Cookie 与 profile_dir 的文件不应被认领")
	}
}

// TestLoginRefreshCLI 校验命令行账号刷新探测、失效报错与旧 Cookie 拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖命令行账号刷新。
func TestLoginRefreshCLI(t *testing.T) {
	_, _, markerPath := setupLoginCLIFixture(t, loginTestAuthScript)
	sa := StoredAuth{Type: providerName, Provider: providerName, AuthID: "doubao-cli0001", ProfileDir: t.TempDir(), Label: "命令行测试号"}
	storage, _ := json.Marshal(sa)
	req, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: sa.AuthID, StorageJSON: storage})

	if errWrite := os.WriteFile(markerPath, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入登录标记失败：%v", errWrite)
	}
	raw, errRefresh := handleRefreshAuth(req)
	if errRefresh != nil {
		t.Fatalf("有效命令行账号刷新不应失败：%v", errRefresh)
	}
	var resp pluginapi.AuthRefreshResponse
	decodeEnvelopeResult(t, raw, &resp)
	if resp.Auth.ID != authFileNameOf(sa.AuthID) || !resp.NextRefreshAfter.After(time.Now()) {
		t.Fatalf("刷新结果不符：%+v", resp)
	}
	var updated StoredAuth
	if errUnmarshal := json.Unmarshal(resp.Auth.StorageJSON, &updated); errUnmarshal != nil || updated.UserID != 42424242 {
		t.Fatalf("刷新应带回最新用户标识：err=%v updated=%+v", errUnmarshal, updated)
	}

	if errRemove := os.Remove(markerPath); errRemove != nil {
		t.Fatalf("移除登录标记失败：%v", errRemove)
	}
	if _, errInvalid := handleRefreshAuth(req); errInvalid == nil || !strings.Contains(errInvalid.Error(), "失效") {
		t.Fatalf("未登录命令行账号刷新应返回失效错误：%v", errInvalid)
	}

	oldStorage, _ := json.Marshal(map[string]any{"type": providerName, "auth_id": "doubao-old0001", legacyCredentialKey(): "sessionid=test"})
	oldReq, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: "doubao-old0001", StorageJSON: oldStorage})
	if _, errOld := handleRefreshAuth(oldReq); errOld == nil {
		t.Fatal("旧 Cookie 账号刷新必须被拒绝")
	}
	emptyReq, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: "doubao-none"})
	if _, errEmpty := handleRefreshAuth(emptyReq); errEmpty == nil {
		t.Fatal("空凭据刷新必须被拒绝")
	}
}

// TestLoginManagementRoutes 校验扫码启动、登录页、状态、轮询与退出管理路由。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，覆盖面板扫码登录路由闭环。
func TestLoginManagementRoutes(t *testing.T) {
	_, _, markerPath := setupLoginCLIFixture(t, loginTestAuthScript)
	startPayload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/login/start",
		Body:   []byte(`{"label":"面板扫码号"}`),
	})
	startRaw, errStart := handleManagement(startPayload)
	if errStart != nil {
		t.Fatalf("扫码启动路由不应报错：%v", errStart)
	}
	startResp, startBody := decodeManagementBody(t, startRaw)
	if startResp.StatusCode != http.StatusOK || startBody["ok"] != true {
		t.Fatalf("扫码启动响应不符：%+v body=%+v", startResp, startBody)
	}
	state, _ := startBody["state"].(string)
	qrImage, _ := startBody["qr_image"].(string)
	if state == "" || !strings.HasPrefix(qrImage, "data:image/png;base64,") {
		t.Fatalf("扫码启动应返回 state 与二维码图片：%+v", startBody)
	}

	pagePayload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/" + providerName + "/login?state=" + url.QueryEscape(state),
		Query:  url.Values{"state": []string{state}},
	})
	pageRaw, errPage := handleManagement(pagePayload)
	if errPage != nil {
		t.Fatalf("扫码登录页路由不应报错：%v", errPage)
	}
	var pageEnv pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(pageRaw, &pageEnv); errUnmarshal != nil || !pageEnv.OK {
		t.Fatalf("登录页信封异常：err=%v raw=%s", errUnmarshal, truncateText(string(pageRaw), 200))
	}
	var pageResp pluginapi.ManagementResponse
	if errUnmarshal := json.Unmarshal(pageEnv.Result, &pageResp); errUnmarshal != nil || !strings.Contains(string(pageResp.Body), "data:image/png;base64,") {
		t.Fatalf("登录页应展示二维码图片：err=%v body=%s", errUnmarshal, truncateText(string(pageResp.Body), 200))
	}

	statusPayload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/" + providerName + "/login/status?state=" + url.QueryEscape(state),
		Query:  url.Values{"state": []string{state}},
	})
	statusRaw, errStatus := handleManagement(statusPayload)
	if errStatus != nil {
		t.Fatalf("扫码状态路由不应报错：%v", errStatus)
	}
	_, statusBody := decodeManagementBody(t, statusRaw)
	if statusBody["status"] != "pending" || !strings.Contains(statusBody["message"].(string), "扫码") {
		t.Fatalf("扫码前状态应为 pending：%+v", statusBody)
	}

	pollPayload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/" + providerName + "/login/poll?state=" + url.QueryEscape(state),
		Query:  url.Values{"state": []string{state}},
	})
	pollRaw, errPoll := handleManagement(pollPayload)
	if errPoll != nil {
		t.Fatalf("面板轮询路由不应报错：%v", errPoll)
	}
	_, pollBody := decodeManagementBody(t, pollRaw)
	if pollBody["status"] != "pending" {
		t.Fatalf("面板轮询未扫码应为 pending：%+v", pollBody)
	}
	if errWrite := os.WriteFile(markerPath, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入登录标记失败：%v", errWrite)
	}
	pollRaw2, _ := handleManagement(pollPayload)
	_, pollBody2 := decodeManagementBody(t, pollRaw2)
	if pollBody2["status"] != "success" {
		t.Fatalf("面板轮询扫码后应为 success：%+v", pollBody2)
	}
	authID, _ := pollBody2["auth_id"].(string)
	if authID == "" {
		t.Fatalf("轮询成功后应返回 auth_id：%+v", pollBody2)
	}

	logoutPayload, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + providerName + "/logout",
		Body:   []byte(`{"auth_id":"` + authID + `"}`),
	})
	logoutRaw, errLogout := handleManagement(logoutPayload)
	if errLogout != nil {
		t.Fatalf("退出登录路由不应报错：%v", errLogout)
	}
	logoutResp, logoutBody := decodeManagementBody(t, logoutRaw)
	if logoutResp.StatusCode != http.StatusOK || logoutBody["ok"] != true {
		t.Fatalf("退出登录响应不符：%+v body=%+v", logoutResp, logoutBody)
	}
	if _, errStat := os.Stat(filepath.Join(getAccountsDir(), authID)); !os.IsNotExist(errStat) {
		t.Fatalf("退出登录后账号文件应被删除：%v", errStat)
	}
}

// TestAuthDataIDMatchesHostFileName 校验登录回传的注册 ID 与宿主文件名同形。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:35:00；改动原因：账号夹具改为命令行结构。
func TestAuthDataIDMatchesHostFileName(t *testing.T) {
	sa := &StoredAuth{Type: providerName, Provider: providerName, AuthID: "doubao-idform0001", ProfileDir: t.TempDir(), Label: "ID 形态测试"}
	auth := authDataForLogin(sa)
	if auth.ID != auth.FileName || auth.ID != "doubao-idform0001.json" {
		t.Fatalf("注册 ID 必须与文件名一致，实际 ID=%q FileName=%q", auth.ID, auth.FileName)
	}
	again := authDataForLogin(&StoredAuth{AuthID: "doubao-idform0002.json", ProfileDir: t.TempDir()})
	if again.ID != "doubao-idform0002.json" {
		t.Fatalf("重复后缀应被归一，实际 %q", again.ID)
	}
}

// TestListAllAuthFilesDedupesByAuthID 校验同一账号的多种 ID 形态只保留一条。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，列表去重回归。
func TestListAllAuthFilesDedupesByAuthID(t *testing.T) {
	first := &StoredAuth{AuthID: "doubao-dedupe0001", Label: "先出现的"}
	duplicate := &StoredAuth{AuthID: "doubao-dedupe0001", Label: "重复的"}
	other := &StoredAuth{AuthID: "doubao-dedupe0002", Label: "另一个号"}
	out := dedupeAuthByID([]*StoredAuth{first, duplicate, nil, other})
	if len(out) != 2 {
		t.Fatalf("应保留 2 个不同账号，实际 %d", len(out))
	}
}

// TestLoginPollTreatsSwitchConflictAsPending 校验登录进程持锁探测冲突保持等待态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:45:00；改动原因：新增，锁定真实扫码登录期间状态探测冲突不误报失败。
func TestLoginPollTreatsSwitchConflictAsPending(t *testing.T) {
	authScript := `if [ -f "$TEST_LOGIN_CONFLICT" ]; then
echo 'conflict: 正在切换账号，请稍后重试' >&2
exit 7
fi
if [ -f "$TEST_LOGIN_LOGGED" ]; then
printf '登录成功，账号已通过验证\n用户 ID：42424242\n'
exit 0
fi
echo 'login_required: 当前未登录' >&2
exit 4`
	_, _, markerPath := setupLoginCLIFixture(t, authScript)
	conflictPath := filepath.Join(t.TempDir(), "switch-conflict")
	t.Setenv("TEST_LOGIN_CONFLICT", conflictPath)
	if errWrite := os.WriteFile(conflictPath, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入冲突标记失败：%v", errWrite)
	}
	startRaw, errStart := handleStartLogin(nil)
	if errStart != nil {
		t.Fatalf("启动扫码失败：%v", errStart)
	}
	var start pluginapi.AuthLoginStartResponse
	decodeEnvelopeResult(t, startRaw, &start)
	pollBody, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: start.State})
	pendingRaw, errPending := handlePollLogin(pollBody)
	if errPending != nil {
		t.Fatalf("冲突期轮询不应报错：%v", errPending)
	}
	var pending pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, pendingRaw, &pending)
	if pending.Status != pluginapi.AuthLoginStatusPending || !strings.Contains(pending.Message, "扫码") {
		t.Fatalf("登录进程持锁冲突应保持 pending：%+v", pending)
	}
	if errRemove := os.Remove(conflictPath); errRemove != nil {
		t.Fatalf("移除冲突标记失败：%v", errRemove)
	}
	if errWrite := os.WriteFile(markerPath, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入登录标记失败：%v", errWrite)
	}
	successRaw, errSuccess := handlePollLogin(pollBody)
	if errSuccess != nil {
		t.Fatalf("登录完成后轮询不应报错：%v", errSuccess)
	}
	var success pluginapi.AuthLoginPollResponse
	decodeEnvelopeResult(t, successRaw, &success)
	if success.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("冲突解除并登录完成后应为 success：%+v", success)
	}
}
