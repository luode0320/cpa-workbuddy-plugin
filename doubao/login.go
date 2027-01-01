package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现官方命令行扫码登录、宿主登录三态协议与账号文件回写。
//
// 宿主通过 auth.login.start 启动隔离数据目录的 doubao login --qr=png 子进程，
// 读取二维码图片并返回登录页地址；auth.login.poll 通过 auth status --verify
// 探测登录态，成功后写入每账号独立 profile_dir 的账号文件。

// loginStateTTL 是一次扫码登录会话的有效期。
const loginStateTTL = 15 * time.Minute

// scanLoginSession 是一次官方命令行扫码登录会话。
type scanLoginSession struct {
	startedAt      time.Time
	label          string
	profileDir     string
	workDir        string
	command        *exec.Cmd
	canceled       bool
	done           chan struct{}
	qrReady        chan struct{}
	qrImage        string
	lastError      string
	importedAuthID string
	completedAuth  *pluginapi.AuthData
}

var (
	scanLoginSessionsMu sync.Mutex
	scanLoginSessions   = make(map[string]*scanLoginSession)
	scanLoginQRWait     = 20 * time.Second
	scanLoginProbeWait  = 30 * time.Second
)

const (
	// scanLoginQRTimeoutMsg 是二维码生成超时的统一文案。
	scanLoginQRTimeoutMsg = "生成登录二维码超时，请重试"
	// cliLoginSuccessMsg 是命令行登录成功的统一文案。
	cliLoginSuccessMsg = "豆包命令行登录成功"
	// cliLoginSuccessStatus 是登录成功状态的统一提示。
	cliLoginSuccessStatus = "登录成功"
	// cliLoginScanPrompt 是等待扫码确认的统一提示。
	cliLoginScanPrompt = "请使用豆包移动端扫码并确认登录"
)

// cliAuthIDForUser 按稳定用户标识生成账号文件名标识。
func cliAuthIDForUser(userID string) string {
	digest := sha256.Sum256([]byte("doubao-cli:" + strings.TrimSpace(userID)))
	return doubaoAuthFilePrefix + fmt.Sprintf("%x", digest[:8])
}

// readQRImageDataURL 读取二维码 PNG 并编码为页面可展示的数据地址。
func readQRImageDataURL(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("二维码图片路径为空")
	}
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return "", fmt.Errorf("读取二维码图片失败：%w", errRead)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("二维码图片为空")
	}
	if len(data) > 2*1024*1024 {
		return "", fmt.Errorf("二维码图片过大")
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data), nil
}

// startScanLoginCommand 启动隔离数据目录的命令行扫码登录。
func startScanLoginCommand(session *scanLoginSession, binaryPath string) error {
	if session == nil || strings.TrimSpace(binaryPath) == "" {
		return errEmptyCLIBinaryPath
	}
	cmd := exec.Command(binaryPath, "login", "--qr=png")
	cmd.Dir = session.workDir
	cmd.Env = applyProfileEnv(os.Environ(), session.profileDir)
	cmd.Stdin = strings.NewReader("")
	stdout, errPipe := cmd.StdoutPipe()
	if errPipe != nil {
		return fmt.Errorf("创建登录命令输出管道失败：%w", errPipe)
	}
	var stderr cappedBuffer
	stderr.max = 64 * 1024
	cmd.Stderr = &stderr
	setCommandProcessGroup(cmd)
	if errStart := cmd.Start(); errStart != nil {
		return fmt.Errorf("启动命令行登录失败：%w", errStart)
	}
	session.command = cmd
	go func() {
		defer close(session.done)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var output strings.Builder
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			if output.Len() < 4096 {
				output.WriteString(line)
				output.WriteByte('\n')
			}
			if strings.HasPrefix(line, "QR_IMAGE=") {
				qrPath := strings.TrimSpace(strings.TrimPrefix(line, "QR_IMAGE="))
				dataURL, errRead := readQRImageDataURL(qrPath)
				scanLoginSessionsMu.Lock()
				if errRead != nil {
					session.lastError = errRead.Error()
				} else {
					session.qrImage = dataURL
				}
				scanLoginSessionsMu.Unlock()
				select {
				case session.qrReady <- struct{}{}:
				default:
				}
			}
		}
		errWait := cmd.Wait()
		outText := strings.TrimSpace(output.String() + "\n" + stderr.String())
		scanLoginSessionsMu.Lock()
		if errWait != nil && !session.canceled {
			session.lastError = fmt.Sprintf("命令行登录失败：%s", outText)
		}
		scanLoginSessionsMu.Unlock()
	}()
	return nil
}

// stopScanLoginSession 结束登录命令并清理工作目录，保留账号数据目录。
func stopScanLoginSession(session *scanLoginSession) {
	if session == nil {
		return
	}
	scanLoginSessionsMu.Lock()
	session.canceled = true
	cmd := session.command
	workDir := session.workDir
	scanLoginSessionsMu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = killProcessTree(cmd)
	}
	select {
	case <-session.done:
	case <-time.After(2 * time.Second):
	}
	if strings.TrimSpace(workDir) != "" {
		_ = os.RemoveAll(workDir)
	}
}

// takeScanLoginSession 从会话表移除并返回指定会话。
func takeScanLoginSession(state string) *scanLoginSession {
	scanLoginSessionsMu.Lock()
	defer scanLoginSessionsMu.Unlock()
	session := scanLoginSessions[state]
	delete(scanLoginSessions, state)
	return session
}

// pruneScanLoginSessionsLocked 清理过期扫码登录会话。
func pruneScanLoginSessionsLocked() {
	for state, session := range scanLoginSessions {
		if session == nil || time.Since(session.startedAt) > loginStateTTL {
			delete(scanLoginSessions, state)
			go stopScanLoginSession(session)
		}
	}
}

// beginScanLogin 启动扫码登录并等待二维码生成。
type scanLoginStarted struct {
	State     string
	URL       string
	QRImage   string
	ExpiresAt time.Time
}

func beginScanLogin(label string) (*scanLoginStarted, error) {
	cfg := currentConfig()
	binaryPath, errBin := locateCLIBinary(cfg)
	if errBin != nil {
		return nil, errBin
	}
	state := randomUUID()
	profileDir, errProfile := profileDirForAuthID("pending-" + state)
	if errProfile != nil {
		return nil, errProfile
	}
	workDir := filepath.Join(getAccountsDir(), "login-work", state)
	if errMkdir := os.MkdirAll(workDir, 0o700); errMkdir != nil {
		return nil, fmt.Errorf("创建登录工作目录失败：%w", errMkdir)
	}
	session := &scanLoginSession{
		startedAt:  time.Now(),
		label:      strings.TrimSpace(label),
		profileDir: profileDir,
		workDir:    workDir,
		done:       make(chan struct{}),
		qrReady:    make(chan struct{}, 1),
	}
	if errStart := startScanLoginCommand(session, binaryPath); errStart != nil {
		_ = os.RemoveAll(workDir)
		_ = os.RemoveAll(profileDir)
		return nil, errStart
	}
	scanLoginSessionsMu.Lock()
	pruneScanLoginSessionsLocked()
	scanLoginSessions[state] = session
	scanLoginSessionsMu.Unlock()

	select {
	case <-session.qrReady:
	case <-session.done:
		scanLoginSessionsMu.Lock()
		hasQR := session.qrImage != ""
		errMsg := session.lastError
		scanLoginSessionsMu.Unlock()
		if hasQR && errMsg == "" {
			break
		}
		takeScanLoginSession(state)
		stopScanLoginSession(session)
		_ = os.RemoveAll(profileDir)
		if errMsg == "" {
			errMsg = "命令行登录命令提前退出"
		}
		return nil, fmt.Errorf("%s", errMsg)
	case <-time.After(scanLoginQRWait):
		takeScanLoginSession(state)
		scanLoginSessionsMu.Lock()
		session.lastError = scanLoginQRTimeoutMsg
		scanLoginSessionsMu.Unlock()
		stopScanLoginSession(session)
		_ = os.RemoveAll(profileDir)
		return nil, fmt.Errorf("%s", scanLoginQRTimeoutMsg)
	}

	scanLoginSessionsMu.Lock()
	qrImage := session.qrImage
	lastError := session.lastError
	scanLoginSessionsMu.Unlock()
	if lastError != "" {
		takeScanLoginSession(state)
		stopScanLoginSession(session)
		_ = os.RemoveAll(profileDir)
		return nil, fmt.Errorf("%s", lastError)
	}
	if qrImage == "" {
		takeScanLoginSession(state)
		stopScanLoginSession(session)
		_ = os.RemoveAll(profileDir)
		return nil, fmt.Errorf("命令行登录未输出可用二维码")
	}
	bridgeURL := loginBridgeURL(state)
	absoluteURL := bridgeURL
	if origin := currentPublicOrigin(); origin != "" {
		absoluteURL = origin + bridgeURL
	}
	return &scanLoginStarted{
		State:     state,
		URL:       absoluteURL,
		QRImage:   qrImage,
		ExpiresAt: session.startedAt.Add(loginStateTTL).UTC(),
	}, nil
}

// completeScanLogin 把登录成功的数据目录写入命令行账号文件。
func completeScanLogin(session *scanLoginSession, status cliAuthStatus) (*StoredAuth, error) {
	if session == nil {
		return nil, fmt.Errorf("登录会话为空")
	}
	if strings.TrimSpace(status.UserID) == "" {
		return nil, fmt.Errorf("命令行登录成功但未返回用户标识")
	}
	userID, errParse := strconv.ParseInt(strings.TrimSpace(status.UserID), 10, 64)
	if errParse != nil {
		return nil, fmt.Errorf("解析用户标识失败：%w", errParse)
	}
	authID := cliAuthIDForUser(status.UserID)
	now := time.Now().Format(time.RFC3339)
	sa := &StoredAuth{
		Type:       providerName,
		Provider:   providerName,
		AuthID:     authID,
		ProfileDir: session.profileDir,
		UserID:     userID,
		Label:      strings.TrimSpace(session.label),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if sa.Label == "" {
		sa.Label = "豆包账号 " + maskIdentifier(status.UserID)
	}
	targetPath := ""
	if accounts, errList := listAllAuthFiles(); errList == nil {
		if existing := findAccountByID(accounts, authID); existing != nil {
			if existing.CreatedAt != "" {
				sa.CreatedAt = existing.CreatedAt
			}
			if strings.TrimSpace(session.label) == "" && strings.TrimSpace(existing.Label) != "" {
				sa.Label = existing.Label
			}
			sa.Disabled = existing.Disabled
			targetPath = existing.PhysicalPath
		}
	}
	if errValidate := validateCLIAccount(sa); errValidate != nil {
		return nil, errValidate
	}
	if targetPath == "" {
		targetPath = resolveAuthFilePath(authID, "")
	}
	if errWrite := writeAuthFileDirect(targetPath, sa); errWrite != nil {
		return nil, errWrite
	}
	return sa, nil
}

// isLoginSwitchPendingError 判断状态探测错误是否表示命令行登录进程正在切换账号。
// [参数] err: 状态探测返回的错误。
// [返回] 属于登录过渡期冲突时返回 true。
// 最近修改时间：2027-01-02 00:45:00；改动原因：真实扫码登录进程持锁期间状态探测会返回 conflict，应视为等待态。
func isLoginSwitchPendingError(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	lower := strings.ToLower(text)
	return strings.Contains(lower, "conflict") || strings.Contains(text, "正在切换账号")
}

// pollScanLogin 执行一次扫码登录轮询并在成功后写出账号文件。
func pollScanLogin(state string) (pluginapi.AuthLoginPollResponse, string) {
	scanLoginSessionsMu.Lock()
	session, ok := scanLoginSessions[state]
	if ok && time.Since(session.startedAt) > loginStateTTL {
		delete(scanLoginSessions, state)
		go stopScanLoginSession(session)
		ok = false
	}
	if !ok || session == nil {
		scanLoginSessionsMu.Unlock()
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: "登录会话不存在或已过期，请回到管理页重新发起",
		}, ""
	}
	completed := session.completedAuth
	qrImage := session.qrImage
	lastError := session.lastError
	if completed != nil {
		scanLoginSessionsMu.Unlock()
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusSuccess,
			Message: cliLoginSuccessMsg,
			Auth:    *completed,
		}, ""
	}
	if lastError != "" {
		scanLoginSessionsMu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: lastError}, ""
	}
	profileDir := session.profileDir
	scanLoginSessionsMu.Unlock()

	binaryPath, errBin := locateCLIBinary(currentConfig())
	if errBin != nil {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: errBin.Error()}, qrImage
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	status, errProbe := probeAuthStatus(ctx, binaryPath, profileDir)
	if errProbe != nil {
		if isLoginSwitchPendingError(errProbe) {
			return pluginapi.AuthLoginPollResponse{
				Status:  pluginapi.AuthLoginStatusPending,
				Message: cliLoginScanPrompt,
			}, qrImage
		}
		message := "探测登录状态失败：" + errProbe.Error()
		scanLoginSessionsMu.Lock()
		session.lastError = message
		scanLoginSessionsMu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: message}, qrImage
	}
	if !status.LoggedIn {
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: cliLoginScanPrompt,
		}, qrImage
	}
	sa, errWrite := completeScanLogin(session, status)
	if errWrite != nil {
		message := "写入登录账号失败：" + errWrite.Error()
		scanLoginSessionsMu.Lock()
		session.lastError = message
		scanLoginSessionsMu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: message}, qrImage
	}
	authData := authDataForLogin(sa)
	scanLoginSessionsMu.Lock()
	session.importedAuthID = sa.AuthID
	session.completedAuth = &authData
	session.lastError = ""
	scanLoginSessionsMu.Unlock()
	go stopScanLoginSession(session)
	return pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: cliLoginSuccessMsg,
		Auth:    authData,
	}, ""
}

// handleScanLoginStatus 返回扫码登录状态，供二维码页面轮询。
// [参数] req: 宿主透传请求；urlQuery: 路径解析出的查询参数。
// [返回] 管理响应（JSON）。
// 最近修改时间：2027-01-01 19:35:00；改动原因：新增，登录页状态查询读取扫码会话。
func handleScanLoginStatus(req pluginapi.ManagementRequest, urlQuery url.Values) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state == "" && urlQuery != nil {
		state = strings.TrimSpace(urlQuery.Get("state"))
	}
	scanLoginSessionsMu.Lock()
	session, ok := scanLoginSessions[state]
	if ok && time.Since(session.startedAt) > loginStateTTL {
		delete(scanLoginSessions, state)
		go stopScanLoginSession(session)
		ok = false
	}
	var payload map[string]any
	if !ok || session == nil {
		payload = map[string]any{"status": "error", "message": "登录会话不存在或已过期"}
	} else if session.completedAuth != nil {
		label := session.completedAuth.Label
		if label == "" {
			label = session.completedAuth.ID
		}
		payload = map[string]any{"status": "success", "message": cliLoginSuccessStatus, "auth_id": session.importedAuthID, "label": label}
	} else if session.lastError != "" {
		payload = map[string]any{"status": "error", "message": session.lastError}
	} else if session.importedAuthID != "" && session.completedAuth == nil {
		payload = map[string]any{"status": "pending", "message": "正在写入账号文件…"}
	} else {
		payload = map[string]any{"status": "pending", "message": cliLoginScanPrompt, "qr_image": session.qrImage}
	}
	scanLoginSessionsMu.Unlock()
	return jsonManagementResponse(http.StatusOK, payload)
}

// handleScanLoginStartRoute 处理面板发起的扫码登录启动请求。
func handleScanLoginStartRoute(req pluginapi.ManagementRequest) ([]byte, error) {
	label := ""
	if len(req.Body) > 0 {
		var body struct {
			Label    string         `json:"label"`
			Metadata map[string]any `json:"metadata"`
		}
		if json.Unmarshal(req.Body, &body) == nil {
			label = strings.TrimSpace(body.Label)
			if label == "" && body.Metadata != nil {
				if v, ok := body.Metadata["label"].(string); ok {
					label = strings.TrimSpace(v)
				}
			}
		}
	}
	started, errStart := beginScanLogin(label)
	if errStart != nil {
		return makeHTTPResponse(http.StatusBadRequest, []byte(fmt.Sprintf(`{"error":%q}`, errStart.Error())))
	}
	return makeJSONResponse(map[string]any{
		"ok":         true,
		"state":      started.State,
		"url":        started.URL,
		"qr_image":   started.QRImage,
		"expires_at": started.ExpiresAt.Format(time.RFC3339),
		"message":    "使用豆包移动端扫描二维码并确认登录",
	})
}

// handleScanLoginPollRoute 处理面板扫码登录轮询请求。
func handleScanLoginPollRoute(req pluginapi.ManagementRequest, urlQuery url.Values) ([]byte, error) {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state == "" && urlQuery != nil {
		state = strings.TrimSpace(urlQuery.Get("state"))
	}
	if state == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"`+errMsgMissingLoginState+`"}`))
	}
	resp, qrImage := pollScanLogin(state)
	payload := map[string]any{
		"status":  string(resp.Status),
		"message": resp.Message,
	}
	if resp.Status == pluginapi.AuthLoginStatusSuccess {
		payload["auth_id"] = resp.Auth.ID
		payload["label"] = resp.Auth.Label
		payload["code"] = resp.Auth.ID
	}
	if qrImage != "" && resp.Status == pluginapi.AuthLoginStatusPending {
		payload["qr_image"] = qrImage
	}
	return makeJSONResponse(payload)
}

// handleLogoutCLI 执行命令行退出登录并删除本地账号文件。
// [参数] req: 宿主管理请求（body 含 auth_id）。
// [返回] 管理响应（JSON）。
// 最近修改时间：2027-01-01 19:30:00；改动原因：新增，面板退出登录先退出 CLI 登录态再删除账号文件。
func handleLogoutCLI(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	authID := extractAuthID(req.Body)
	if authID == "" {
		return jsonManagementResponse(http.StatusBadRequest, map[string]any{"error": errMsgAuthIDRequired})
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]any{"error": errList.Error()})
	}
	sa := findAccountByID(accounts, strings.TrimSuffix(strings.TrimSpace(authID), ".json"))
	if sa == nil {
		sa = findAccountByID(accounts, strings.TrimSpace(authID))
	}
	if sa == nil {
		return jsonManagementResponse(http.StatusNotFound, map[string]any{"error": errMsgAccountNotFound})
	}
	if strings.TrimSpace(sa.ProfileDir) != "" {
		binaryPath, errBin := locateCLIBinary(currentConfig())
		if errBin != nil {
			return jsonManagementResponse(http.StatusInternalServerError, map[string]any{"error": errBin.Error()})
		}
		workDir := filepath.Join(getAccountsDir(), "login-work", "logout-"+sa.AuthID)
		if errMkdir := os.MkdirAll(workDir, 0o700); errMkdir != nil {
			return jsonManagementResponse(http.StatusInternalServerError, map[string]any{"error": errMkdir.Error()})
		}
		defer os.RemoveAll(workDir)
		ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
		defer cancel()
		cmd := exec.CommandContext(ctx, binaryPath, "logout")
		cmd.Dir = workDir
		cmd.Env = applyProfileEnv(os.Environ(), sa.ProfileDir)
		output, errRun := cmd.CombinedOutput()
		if errRun != nil {
			log.Printf("[doubao] 命令行退出登录失败（%s）：%v；输出：%s", sa.AuthID, errRun, strings.TrimSpace(string(output)))
		}
	}
	if errDelete := deleteAuthFileDirect(sa.AuthID); errDelete != nil {
		return jsonManagementResponse(http.StatusNotFound, map[string]any{"error": errDelete.Error()})
	}
	return jsonManagementResponse(http.StatusOK, map[string]any{"ok": true, "auth_id": sa.AuthID, "message": "已退出登录并删除账号文件"})
}

// beginScanLoginFromHost 响应宿主登录入口并保持宿主三态协议。
// [参数] raw: 宿主登录起点请求载荷。
// [返回] 登录起点响应信封与错误。
// 最近修改时间：2027-01-01 19:30:00；改动原因：新增，包装扫码登录会话为宿主协议。
func beginScanLoginFromHost(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginStartRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	label := ""
	if req.Metadata != nil {
		if v, ok := req.Metadata["label"].(string); ok {
			label = strings.TrimSpace(v)
		}
	}
	started, errStart := beginScanLogin(label)
	if errStart != nil {
		return nil, errStart
	}
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       started.URL,
		State:     started.State,
		ExpiresAt: started.ExpiresAt,
		Metadata: map[string]any{
			"logo":       pluginLogoURL,
			"bridge_url": started.URL,
			"prompt":     "请打开登录页，用豆包移动端扫描二维码并确认登录。",
			"qr_image":   started.QRImage,
		},
	})
}

// loginBridgeURL 构造桥接页的相对 URL。
//
// 必须是相对路径：宿主 UI 从管理域 origin 用 window.open 打开它，相对路径
// 在本地与远程部署下都能解析到正确的服务地址（与 copilot / traework 同约定）。
// [参数] state: 登录会话标识。
// [返回] 桥接页相对 URL。
// 最近修改时间：2026-10-17；改动原因：新增，宿主 OAuth 弹窗落地页。
func loginBridgeURL(state string) string {
	return "/v0/resource/plugins/" + providerName + "/login?state=" + url.QueryEscape(state)
}

// handleStartLogin 响应宿主 auth.login.start。
// [参数] raw: 宿主登录起点请求载荷。
// [返回] 登录起点响应信封与错误。
// 最近修改时间：2027-01-01 19:30:00；改动原因：改为启动命令行扫码登录并返回二维码登录页。
func handleStartLogin(raw []byte) ([]byte, error) {
	return beginScanLoginFromHost(raw)
}

// handlePollLogin 响应宿主 auth.login.poll。
// [参数] raw: 宿主登录轮询请求载荷。
// [返回] 轮询结果信封与错误。
// 最近修改时间：2027-01-01 20:25:00；改动原因：移除旧回调会话分支，只处理命令行扫码会话。
func handlePollLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return nil, fmt.Errorf("解析轮询请求失败：%w", errUnmarshal)
		}
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf(errMsgMissingLoginState)
	}
	resp, _ := pollScanLogin(state)
	return okEnvelope(resp)
}

// findAccountByID 按账号标识查找账号。
// [参数] accounts: 账号列表；authID: 账号标识。
// [返回] 命中的账号；没有时返回 nil。
// 最近修改时间：2026-10-17；改动原因：新增，轮询结果定位。
func findAccountByID(accounts []*StoredAuth, authID string) *StoredAuth {
	for _, sa := range accounts {
		if sa != nil && sa.AuthID == authID {
			return sa
		}
	}
	return nil
}

// authDataForLogin 把账号转成宿主可直接落盘的 AuthData。
//
// StorageJSON 用账号文件的完整 JSON：宿主会原样写回 auth 目录，字段与插件
// 自己落盘的一致（含 device_id 等业务 query 需要的标识）。
//
// ID 必须与宿主文件扫描派生的 ID 同形（相对 auth 目录的文件名，含 .json）：
// 宿主有两条注册路径——host.auth.save 走 authIDForPath（含扩展名），
// 登录结果走 AuthData.ID（原样使用）。两者不一致时同一个物理文件会被注册成
// 两个 auth 记录，管理页与插件面板都会出现两条一模一样的账号。
// [参数] sa: 账号。
// [返回] AuthData。
// 最近修改时间：2026-10-17；改动原因：ID 改为带 .json 的文件名形态，消除重复注册。
func authDataForLogin(sa *StoredAuth) pluginapi.AuthData {
	storage, _ := json.Marshal(sa)
	fileName := authFileNameOf(sa.AuthID)
	metadata := map[string]any{
		"type":  providerName,
		"label": sa.Label,
	}
	if strings.TrimSpace(sa.ProfileDir) != "" {
		metadata["profile_dir"] = sa.ProfileDir
	}
	if sa.UserID != 0 {
		metadata["user_id"] = sa.UserID
	}
	return pluginapi.AuthData{
		Provider:    providerName,
		ID:          fileName,
		FileName:    fileName,
		Label:       sa.Label,
		Disabled:    sa.Disabled,
		StorageJSON: storage,
		Metadata:    metadata,
	}
}

// authFileNameOf 把账号标识规范成宿主 auth 目录下的文件名。
// [参数] authID: 账号标识（可带或不带 .json 后缀）。
// [返回] 形如 doubao-<hash>.json 的文件名。
// 最近修改时间：2026-10-17；改动原因：新增，宿主注册 ID 与文件名统一口径。
func authFileNameOf(authID string) string {
	authID = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(authID), ".json"))
	return authID + ".json"
}

// handleParseAuth 响应宿主 auth.parse。
// [参数] raw: 宿主解析请求载荷。
// [返回] 解析响应信封与错误。
// 最近修改时间：2027-01-01 19:30:00；改动原因：只认领带 profile_dir 的新结构账号，旧 Cookie 文件不认领。
func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	fileName := strings.TrimSpace(req.FileName)
	if !isDoubaoAuthFileName(fileName) {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if containsLegacyCredentialFields(req.RawJSON) {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	var sa StoredAuth
	if errUnmarshal := json.Unmarshal(req.RawJSON, &sa); errUnmarshal != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if strings.TrimSpace(sa.ProfileDir) == "" {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if sa.AuthID == "" {
		sa.AuthID = strings.TrimSuffix(fileName, ".json")
	}
	if errValidate := validateCLIAccount(&sa); errValidate != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	auth := authDataForLogin(&sa)
	auth.ID = fileName
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: auth})
}

// handleRefreshAuth 响应宿主 auth.refresh。
// [参数] raw: 宿主刷新请求载荷。
// [返回] 刷新响应信封与错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：登录失效错误映射为 401 宿主契约错误。
func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	if containsLegacyCredentialFields(req.StorageJSON) {
		return nil, fmt.Errorf(errMsgLegacyCredential)
	}
	var sa StoredAuth
	if len(req.StorageJSON) > 0 {
		_ = json.Unmarshal(req.StorageJSON, &sa)
	}
	if sa.AuthID == "" {
		sa.AuthID = strings.TrimSpace(strings.TrimSuffix(req.AuthID, ".json"))
	}
	if errValidate := validateCLIAccount(&sa); errValidate != nil {
		return nil, fmt.Errorf("账号凭据无效：%w", errValidate)
	}
	binaryPath, errBin := locateCLIBinary(currentConfig())
	if errBin != nil {
		return nil, errBin
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	status, errProbe := probeAuthStatus(ctx, binaryPath, sa.ProfileDir)
	if errProbe != nil {
		return nil, fmt.Errorf("刷新账号状态失败：%w", errProbe)
	}
	if !status.LoggedIn {
		return nil, mapCLIError(fmt.Errorf("命令行登录态已失效，请重新扫码登录"))
	}
	if strings.TrimSpace(status.UserID) != "" {
		if userID, errParse := strconv.ParseInt(strings.TrimSpace(status.UserID), 10, 64); errParse == nil {
			sa.UserID = userID
		}
	}
	sa.UpdatedAt = time.Now().Format(time.RFC3339)
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             authDataForLogin(&sa),
		NextRefreshAfter: time.Now().Add(24 * time.Hour).UTC(),
	})
}

// handleLoginBridge 渲染扫码登录引导页。
// [参数] state: 登录会话标识；rawQuery: 原始查询串。
// [返回] 管理响应（HTML）。
// 最近修改时间：2027-01-01 19:30:00；改动原因：登录页改为展示命令行二维码。
func handleLoginBridge(state, rawQuery string) pluginapi.ManagementResponse {
	state = strings.TrimSpace(state)
	if state == "" && rawQuery != "" {
		if parsed, errParse := url.ParseQuery(strings.TrimPrefix(rawQuery, "?")); errParse == nil {
			state = strings.TrimSpace(parsed.Get("state"))
		}
	}
	if state == "" {
		return loginBridgePage("", "登录会话不存在或已过期，请回到管理页重新发起")
	}
	scanLoginSessionsMu.Lock()
	session, ok := scanLoginSessions[state]
	if ok && time.Since(session.startedAt) > loginStateTTL {
		delete(scanLoginSessions, state)
		go stopScanLoginSession(session)
		ok = false
	}
	var lastError string
	if ok && session != nil {
		lastError = session.lastError
	}
	scanLoginSessionsMu.Unlock()
	if !ok {
		return loginBridgePage("", "登录会话不存在或已过期（5 分钟有效）。请回到管理页重新发起。")
	}
	return loginBridgePage(state, lastError)
}

// loginBridgePage 渲染扫码登录页 HTML。detail 非空时为错误页。
//
// 逐段 WriteString 拼接而非原生字符串：页面里需要写 JS，反引号会截断 Go 的
// 原始字符串字面量（与 copilot / coze 桥接页同一处理）。
// [参数] state: 登录会话标识；detail: 错误说明。
// [返回] 管理响应（HTML）。
// 最近修改时间：2026-11-14；改动原因：改为书签一键授权的引导正文。
func loginBridgePage(state, detail string) pluginapi.ManagementResponse {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	b.WriteString("<title>豆包扫码登录</title>")
	b.WriteString("<style>")
	b.WriteString("body{font-family:-apple-system,'Segoe UI','Microsoft YaHei',sans-serif;background:#faf9f5;color:#2d2a26;margin:0;padding:32px 16px;display:flex;justify-content:center}")
	b.WriteString(".card{background:#fff;border:1px solid #e3e1db;border-radius:14px;max-width:520px;width:100%;padding:26px 28px}")
	b.WriteString("h1{font-size:19px;margin:0 0 10px}p{line-height:1.7;margin:8px 0;font-size:14px;color:#6d6760}")
	b.WriteString(".err{background:#fdf1ef;border:1px solid #e8b9b1;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:14px;color:#a8452f}")
	b.WriteString(".ok{background:#eaf8f2;border:1px solid #a8dcc7;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:14px;color:#0d7a55}")
	b.WriteString(".note{background:#fdf7e6;border:1px solid #edd9a3;border-radius:8px;padding:10px 14px;margin-top:14px;font-size:13px;color:#8a6a10}")
	b.WriteString("#qr{display:block;width:240px;height:240px;object-fit:contain;border:1px solid #e3e1db;border-radius:10px;background:#fff;margin:14px auto;padding:8px}")
	b.WriteString("</style></head><body><div class=\"card\">")
	if detail != "" {
		b.WriteString("<h1>无法继续</h1><div class=\"err\">" + htmlEscape(detail) + "</div></div></body></html>")
		return htmlManagementResponse(b.String())
	}
	qrImage := ""
	scanLoginSessionsMu.Lock()
	if session := scanLoginSessions[state]; session != nil {
		qrImage = session.qrImage
	}
	scanLoginSessionsMu.Unlock()
	b.WriteString("<h1>豆包扫码登录</h1>")
	b.WriteString("<p>使用豆包移动端扫描下方二维码并确认登录。二维码由本机官方命令行程序生成，登录态只写入本账号独立数据目录。</p>")
	if qrImage != "" {
		b.WriteString("<img id=\"qr\" alt=\"豆包登录二维码\" src=\"" + htmlEscape(qrImage) + "\">")
	} else {
		b.WriteString("<div id=\"qr\" class=\"note\">二维码尚未生成</div>")
	}
	b.WriteString("<div id=\"status\" class=\"note\">等待扫码确认…</div>")
	b.WriteString("<script>")
	b.WriteString("var STATE=" + jsLiteral(state) + ";")
	b.WriteString("var POLL='/v0/resource/plugins/" + providerName + "/login/status?state='+encodeURIComponent(STATE);")
	b.WriteString("var box=document.getElementById('status');")
	b.WriteString("function show(text,cls){box.className=cls;box.textContent=text}")
	b.WriteString("var timer=setInterval(function(){")
	b.WriteString("  fetch(POLL,{cache:'no-store'}).then(function(r){return r.json()}).then(function(d){")
	b.WriteString("    if(!d)return;")
	b.WriteString("    if(d.status==='success'){clearInterval(timer);show('登录成功：'+(d.label||''),'ok');window.close()}")
	b.WriteString("    else if(d.status==='error'){clearInterval(timer);show(d.message||'登录失败','err')}")
	b.WriteString("    else if(d.message){show(d.message,'note')}")
	b.WriteString("  }).catch(function(){})")
	b.WriteString("},1500);")
	b.WriteString("</script>")
	b.WriteString("</div></body></html>")
	return htmlManagementResponse(b.String())
}

// publicOrigin 缓存最近一次请求观测到的外部访问 origin。
//
// 插件跑在容器里，永远不知道用户实际用的域名；但每个管理 / 资源请求都带着
// Host 与 X-Forwarded-* 头，取一次就能拼出用户可复制的绝对地址，供宿主登录
// 弹窗里的入口 URL 使用。
var (
	publicOriginMu sync.RWMutex
	publicOrigin   string
)

// rememberPublicOrigin 从请求头记录外部 origin（取不到 Host 时保持原值）。
// [参数] h: 请求头。
// [返回] 无。
// 最近修改时间：2026-11-14；改动原因：新增，为授权入口拼绝对 URL。
func rememberPublicOrigin(h http.Header) {
	if h == nil {
		return
	}
	host := firstHeaderValue(h.Get("X-Forwarded-Host"))
	if host == "" {
		host = firstHeaderValue(h.Get("Host"))
	}
	if host == "" {
		return
	}
	scheme := firstHeaderValue(h.Get("X-Forwarded-Proto"))
	if scheme == "" {
		scheme = "https"
	}
	publicOriginMu.Lock()
	// 回环地址（容器内自测、健康检查、本地 curl）不能覆盖用户真实访问的域名，
	// 否则宿主弹窗里的授权入口会变成 https://127.0.0.1:8317/...；
	// 只有在还没有任何观测值时，才允许用它兜底。
	if publicOrigin == "" || !isLoopbackHost(host) {
		publicOrigin = scheme + "://" + host
	}
	publicOriginMu.Unlock()
}

// isLoopbackHost 判断主机名是否为回环 / 通配地址。
// [参数] host: 可能带端口的 Host 值。
// [返回] 属于回环地址时为 true。
// 最近修改时间：2026-11-14；改动原因：新增，防止容器内自测污染外部 origin。
func isLoopbackHost(host string) bool {
	name := host
	if idx := strings.LastIndex(name, ":"); idx > 0 {
		name = name[:idx]
	}
	name = strings.Trim(name, "[]")
	switch name {
	case "127.0.0.1", "localhost", "::1", "0.0.0.0":
		return true
	}
	return false
}

// currentPublicOrigin 返回最近记录的 origin，未观测到时返回空串。
// [参数] 无。
// [返回] 形如 https://cpa.example.com 的 origin。
// 最近修改时间：2026-11-14；改动原因：新增，绝对 URL 生成。
func currentPublicOrigin() string {
	publicOriginMu.RLock()
	defer publicOriginMu.RUnlock()
	return publicOrigin
}

// firstHeaderValue 取多级代理头里的第一个值。
// [参数] raw: 原始头值。
// [返回] 去空白后的首段；空值时返回空串。
// 最近修改时间：2026-11-14；改动原因：新增，兼容逗号分隔的转发头。
func firstHeaderValue(raw string) string {
	if raw == "" {
		return ""
	}
	if idx := strings.Index(raw, ","); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

// jsLiteral 把脚本编码成可安全嵌入 <script> 的 JSON 字符串字面量。
//
// 直接拼接会被脚本里的引号、反斜杠破坏；JSON 编码保证转义正确，再把 "</"
// 替换成 "<\/"，避免提前闭合 <script> 标签。
// [参数] s: 原始脚本文本。
// [返回] 带引号的 JSON 字面量。
// 最近修改时间：2026-11-14；改动原因：新增，书签脚本安全注入。
func jsLiteral(s string) string {
	raw, errMarshal := json.Marshal(s)
	if errMarshal != nil {
		return "\"\""
	}
	return strings.ReplaceAll(string(raw), "</", "<\\/")
}

// htmlManagementResponse 把 HTML 文本包装成管理响应。
// [参数] page: 完整 HTML。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，HTML 响应构造。
func htmlManagementResponse(page string) pluginapi.ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: []byte(page)}
}

// jsonManagementResponse 把结果编码成 JSON 管理响应。
// [参数] status: HTTP 状态码；payload: 结果对象。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，桥接页提交结果回写。
func jsonManagementResponse(status int, payload map[string]any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(payload)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: status, Headers: h, Body: body}
}

// htmlEscape 转义 HTML 关键字符。
// [参数] s: 原始字符串。
// [返回] 转义后的字符串。
// 最近修改时间：2026-10-17；改动原因：新增，错误说明渲染。
func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")
	return r.Replace(s)
}
