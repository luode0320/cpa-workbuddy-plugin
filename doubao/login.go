package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现插件内置的豆包 Passport 扫码登录、2046 短信二次验证与账号文件回写。
//
// 扫码登录不再依赖官方命令行程序：插件直接调用 passport get_qrcode /
// check_qrconnect 接口获取二维码并轮询，确认登录后收集回调 Cookie 写入账号文件。
// 宿主 auth.login.start / auth.login.poll 与面板登录页共用同一组会话。

// loginStateTTL 是一次扫码登录会话在内存中的保留时长。
const loginStateTTL = 15 * time.Minute

const (
	// directLoginQRTimeoutMsg 是获取登录二维码超时的统一文案。
	directLoginQRTimeoutMsg = "获取登录二维码超时，请重试"
	// directLoginSuccessMsg 是登录成功的统一文案。
	directLoginSuccessMsg = "豆包登录成功"
	// directLoginSuccessStatus 是登录成功状态的统一提示。
	directLoginSuccessStatus = directLoginSuccessLabel
	// directLoginScanPrompt 是等待扫码确认的统一提示。
	directLoginScanPrompt = "请使用豆包 App（或飞书 App）扫码并确认登录"
	// directLoginConfirmPrompt 是已扫码待手机确认的统一提示。
	directLoginConfirmPrompt = "已扫码，请在手机上确认登录"
	// directLoginVerificationPrompt 是二次验证的统一提示。
	directLoginVerificationPrompt = "为保证账号安全，请完成身份验证"
	// directLoginCodeInterval 是同一登录会话两次发送验证码的最短间隔。
	directLoginCodeInterval = 60 * time.Second
	// scanLoginQRWait 是获取二维码请求的超时时间。
	scanLoginQRWait = 20 * time.Second
	// scanLoginProbeWait 是单次轮询扫码状态的超时时间。
	scanLoginProbeWait = 20 * time.Second
	// directLoginSuccessLabel 是登录成功状态展示文案。
	directLoginSuccessLabel = "登录成功"
	// directLoginSessionMissingMsg 是扫码会话不存在或过期的统一文案。
	directLoginSessionMissingMsg = "登录会话不存在或已过期"
	// directQRExpiredMsg 是二维码过期的统一文案。
	directQRExpiredMsg = "二维码已过期，请重新获取"
	// directWriteAccountFailedPrefix 是写入登录账号失败的前缀。
	directWriteAccountFailedPrefix = "写入登录账号失败："
	// directMFANotRequiredMsg 是当前登录无需短信验证码的统一文案。
	directMFANotRequiredMsg = "当前登录不需要短信验证码"
	// directMarkInvalidLogFormat 是标记账号登录失效失败的日志格式。
	directMarkInvalidLogFormat = "[doubao] 标记账号 %s 登录失效失败：%v"
)

// scanLoginSession 是一次插件内置扫码登录会话。
type scanLoginSession struct {
	// mu 保护会话内协议状态与完成结果。
	mu sync.Mutex
	// startedAt 是会话开始时间。
	startedAt time.Time
	// expiresAt 是二维码过期时间。
	expiresAt time.Time
	// label 是用户为账号填写的备注名。
	label string
	// state 是会话标识。
	state string
	// client 是本会话使用的直连客户端。
	client *directClient
	// protocol 是 passport 扫码协议状态。
	protocol *directLoginSession
	// qrImage 是二维码 data URL。
	qrImage string
	// status 是最近一次轮询的状态文案。
	status string
	// message 是最近一次轮询的说明文案。
	message string
	// verification 是 2046 二次验证状态。
	verification *directPassportVerification
	// codeSentAt 是最近一次发送验证码时间。
	codeSentAt time.Time
	// completedAuth 是登录成功后返回宿主的账号数据。
	completedAuth *pluginapi.AuthData
	// importedAuthID 是写入的账号标识。
	importedAuthID string
	// lastError 是终止性错误说明。
	lastError string
}

var (
	scanLoginSessionsMu sync.Mutex
	scanLoginSessions   = make(map[string]*scanLoginSession)
)

// scanLoginStarted 是开始扫码登录的返回结果。
type scanLoginStarted struct {
	State     string
	URL       string
	QRImage   string
	ExpiresAt time.Time
}

// pruneScanLoginSessionsLocked 清理内存里过期的扫码登录会话。
// [参数] 无（调用方需持有 scanLoginSessionsMu）。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，扫码会话不再依赖子进程清理。
func pruneScanLoginSessionsLocked() {
	now := time.Now()
	for state, session := range scanLoginSessions {
		if session == nil || now.Sub(session.startedAt) > loginStateTTL {
			delete(scanLoginSessions, state)
		}
	}
}

// scanLoginTerminal 判断扫码会话是否已经进入终止状态。
// [参数] session: 登录会话。
// [返回] 终止时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，避免对已结束会话重复请求上游。
func scanLoginTerminal(session *scanLoginSession) bool {
	if session == nil {
		return true
	}
	switch session.status {
	case "confirmed", "error", "expired", "cancelled":
		return true
	}
	return false
}

// beginScanLogin 启动插件内置扫码登录并等待二维码生成。
// [参数] label: 账号备注名。
// [返回] 登录起点信息与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为插件直接请求 passport 获取二维码。
func beginScanLogin(label string) (*scanLoginStarted, error) {
	client := directClientFactory()
	device := directNewDevice()
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginQRWait)
	defer cancel()
	qr, errQR := client.fetchDirectQRCode(ctx, device)
	if errQR != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf(directLoginQRTimeoutMsg)
		}
		return nil, errQR
	}
	state := randomUUID()
	next := client.siteBase() + "/chat/"
	session := &scanLoginSession{
		startedAt: time.Now(),
		expiresAt: qr.ExpiresAt,
		label:     strings.TrimSpace(label),
		state:     state,
		client:    client,
		protocol: &directLoginSession{
			ID:        state,
			Token:     qr.Token,
			Device:    device,
			Next:      next,
			Jar:       &directCookieJar{},
			ExpiresAt: qr.ExpiresAt,
			Status:    "waiting_scan",
		},
		qrImage: qr.DataURL,
		status:  "waiting_scan",
		message: directLoginScanPrompt,
	}
	if session.expiresAt.IsZero() || session.expiresAt.Before(time.Now()) {
		session.expiresAt = time.Now().Add(directLoginTTL)
		session.protocol.ExpiresAt = session.expiresAt
	}
	scanLoginSessionsMu.Lock()
	pruneScanLoginSessionsLocked()
	scanLoginSessions[state] = session
	scanLoginSessionsMu.Unlock()

	bridgeURL := loginBridgeURL(state)
	absoluteURL := bridgeURL
	if origin := currentPublicOrigin(); origin != "" {
		absoluteURL = origin + bridgeURL
	}
	return &scanLoginStarted{
		State:     state,
		URL:       absoluteURL,
		QRImage:   qr.DataURL,
		ExpiresAt: session.expiresAt.UTC(),
	}, nil
}

// completeDirectScanLogin 把登录成功的 Cookie 与设备参数写入账号文件。
// [参数] ctx: 上下文；session: 登录会话；cookie: 登录后的 Cookie 串；device: 登录使用的设备参数。
// [返回] 写入的账号结构或错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连扫码账号落盘与旧账号标识对齐。
func completeDirectScanLogin(ctx context.Context, session *scanLoginSession, cookie string, device directDevice) (*StoredAuth, error) {
	if session == nil {
		return nil, fmt.Errorf("登录会话为空")
	}
	cookie = directNormalizeCookie(cookie)
	if !directCookieHasSessionID(cookie) {
		return nil, fmt.Errorf(errMsgCookieMissing)
	}
	info := session.client.probeDirectAccountInfo(ctx, cookie)
	secUserID := ""
	if info != nil {
		secUserID = info.SecUserID
	}
	authID := directAuthIDForIdentity(secUserID, cookie)
	if authID == "" {
		return nil, fmt.Errorf("无法生成账号标识")
	}
	now := time.Now().Format(time.RFC3339)
	expiresAt := ""
	if session.protocol != nil {
		if expires := session.protocol.Jar.sessionExpiry(); !expires.IsZero() {
			expiresAt = expires.Format(time.RFC3339)
		}
	}
	sa := &StoredAuth{
		Type:          providerName,
		Provider:      providerName,
		AuthID:        authID,
		CookieHeader:  cookie,
		SecUserID:     secUserID,
		FlowSecUserID: secUserID,
		DeviceID:      device.DeviceID,
		WebID:         device.WebID,
		FP:            device.FP,
		IID:           device.IID,
		BotID:         directBotID,
		Label:         strings.TrimSpace(session.label),
		CreatedAt:     now,
		AuthorizedAt:  now,
		ExpiresAt:     expiresAt,
		UpdatedAt:     now,
	}
	if info != nil {
		sa.UserID = info.UserID
		sa.ScreenName = info.ScreenName
		sa.Mobile = info.Mobile
		if sa.Label == "" && sa.ScreenName != "" {
			sa.Label = sa.ScreenName
		}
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
	if sa.Label == "" {
		sa.Label = "豆包账号 " + maskIdentifier(sa.AuthID)
	}
	if errValidate := validateDirectAccount(sa); errValidate != nil {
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

// scanLoginPollExtra 是轮询结果的附加展示字段。
type scanLoginPollExtra struct {
	Status       string
	Message      string
	QRImage      string
	Verification map[string]any
	AuthID       string
	Label        string
}

// pollScanLogin 执行一次扫码登录轮询并在成功后写出账号文件。
// [参数] state: 登录会话标识。
// [返回] 宿主登录轮询响应与附加展示字段。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为 passport 轮询并支持 2046 二次验证状态。
func pollScanLogin(state string) (pluginapi.AuthLoginPollResponse, scanLoginPollExtra) {
	scanLoginSessionsMu.Lock()
	session := scanLoginSessions[state]
	if session != nil && time.Since(session.startedAt) > loginStateTTL {
		delete(scanLoginSessions, state)
		session = nil
	}
	scanLoginSessionsMu.Unlock()
	if session == nil {
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: directLoginSessionMissingMsg + "，请回到管理页重新发起",
		}, scanLoginPollExtra{Status: "error", Message: directLoginSessionMissingMsg}
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.completedAuth != nil {
		extra := scanLoginPollExtra{
			Status:  "success",
			Message: directLoginSuccessStatus,
			AuthID:  session.importedAuthID,
			Label:   session.completedAuth.Label,
		}
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusSuccess,
			Message: directLoginSuccessMsg,
			Auth:    *session.completedAuth,
		}, extra
	}
	if session.lastError != "" {
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: session.lastError,
		}, scanLoginPollExtra{Status: "error", Message: session.lastError}
	}
	if session.status == "verification_required" {
		message := session.message
		if message == "" {
			message = directLoginVerificationPrompt
		}
		extra := scanLoginPollExtra{
			Status:       "verification_required",
			Message:      message,
			QRImage:      session.qrImage,
			Verification: publicDirectVerification(session.verification),
		}
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: message,
		}, extra
	}
	if scanLoginTerminal(session) {
		message := session.message
		if message == "" {
			message = "登录会话已结束，请重新发起"
		}
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: message,
		}, scanLoginPollExtra{Status: "error", Message: message}
	}
	if time.Now().After(session.expiresAt) {
		session.status = "expired"
		session.message = directQRExpiredMsg
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: session.message,
		}, scanLoginPollExtra{Status: "error", Message: session.message}
	}

	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	result := session.client.pollDirectLogin(ctx, session.protocol)
	session.status = result.Status
	session.message = result.Message
	if result.Verification != nil {
		session.verification = result.Verification
	}
	switch result.Status {
	case "confirmed":
		cookie := session.protocol.Cookie
		if cookie == "" {
			cookie = session.protocol.Jar.String()
		}
		sa, errWrite := completeDirectScanLogin(ctx, session, cookie, session.protocol.Device)
		if errWrite != nil {
			message := directWriteAccountFailedPrefix + errWrite.Error()
			session.lastError = message
			return pluginapi.AuthLoginPollResponse{
				Status:  pluginapi.AuthLoginStatusError,
				Message: message,
			}, scanLoginPollExtra{Status: "error", Message: message}
		}
		authData := authDataForLogin(sa)
		session.importedAuthID = sa.AuthID
		session.completedAuth = &authData
		session.lastError = ""
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusSuccess,
			Message: directLoginSuccessMsg,
			Auth:    authData,
		}, scanLoginPollExtra{
			Status:  "success",
			Message: directLoginSuccessStatus,
			AuthID:  sa.AuthID,
			Label:   authData.Label,
		}
	case "verification_required":
		extra := scanLoginPollExtra{
			Status:       "verification_required",
			Message:      result.Message,
			QRImage:      session.qrImage,
			Verification: publicDirectVerification(session.verification),
		}
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: result.Message,
		}, extra
	case "waiting_scan", "scanned":
		message := result.Message
		if result.Status == "scanned" && message == "" {
			message = directLoginConfirmPrompt
		}
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: message,
		}, scanLoginPollExtra{Status: "pending", Message: message, QRImage: session.qrImage}
	case "expired", "cancelled", "error":
		if result.Message == "" {
			session.message = "扫码登录失败"
		}
		session.lastError = session.message
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: session.lastError,
		}, scanLoginPollExtra{Status: "error", Message: session.lastError}
	default:
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: directLoginScanPrompt,
		}, scanLoginPollExtra{Status: "pending", Message: directLoginScanPrompt, QRImage: session.qrImage}
	}
}

// handleScanLoginSendCodeRoute 处理二次验证短信验证码发送请求。
// [参数] req: 宿主管理请求（body 含 state）。
// [返回] 管理响应。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，面板与登录页发起短信验证码。
func handleScanLoginSendCodeRoute(req pluginapi.ManagementRequest) ([]byte, error) {
	state := strings.TrimSpace(gjsonString(req.Body, "state"))
	if state == "" {
		state = strings.TrimSpace(req.Query.Get("state"))
	}
	if state == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(fmt.Sprintf(`{"error":%q}`, errMsgMissingLoginState)))
	}
	session := lookupScanLoginSession(state)
	if session == nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(`{"error":directLoginSessionMissingMsg}`))
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.status != "verification_required" || session.verification == nil || session.verification.SMS == nil {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":directMFANotRequiredMsg}`))
	}
	if !session.codeSentAt.IsZero() && time.Since(session.codeSentAt) < directLoginCodeInterval {
		return makeHTTPResponse(http.StatusTooManyRequests, []byte(`{"error":"验证码发送过于频繁，请稍后再试"}`))
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	mobile, errSend := session.client.sendDirectLoginCode(ctx, session.protocol)
	if errSend != nil {
		return makeJSONResponse(map[string]any{"ok": false, "error": errSend.Error()})
	}
	session.codeSentAt = time.Now()
	return makeJSONResponse(map[string]any{
		"ok":      true,
		"mobile":  mobile,
		"message": "验证码已发送至 " + mobile,
	})
}

// handleScanLoginVerifyCodeRoute 处理二次验证短信验证码提交请求。
// [参数] req: 宿主管理请求（body 含 state 与 code）。
// [返回] 管理响应。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，校验验证码后重发扫码轮询并完成登录。
func handleScanLoginVerifyCodeRoute(req pluginapi.ManagementRequest) ([]byte, error) {
	state := strings.TrimSpace(gjsonString(req.Body, "state"))
	if state == "" {
		state = strings.TrimSpace(req.Query.Get("state"))
	}
	code := strings.TrimSpace(gjsonString(req.Body, "code"))
	if state == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(fmt.Sprintf(`{"error":%q}`, errMsgMissingLoginState)))
	}
	if code == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"请输入短信验证码"}`))
	}
	session := lookupScanLoginSession(state)
	if session == nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(`{"error":directLoginSessionMissingMsg}`))
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.status != "verification_required" || session.verification == nil || session.verification.SMS == nil {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":directMFANotRequiredMsg}`))
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	result, errVerify := session.client.verifyDirectLoginCode(ctx, session.protocol, code)
	if errVerify != nil {
		return makeJSONResponse(map[string]any{"ok": false, "error": errVerify.Error()})
	}
	session.status = result.Status
	session.message = result.Message
	if result.Status == "confirmed" {
		cookie := session.protocol.Cookie
		if cookie == "" {
			cookie = session.protocol.Jar.String()
		}
		sa, errWrite := completeDirectScanLogin(ctx, session, cookie, session.protocol.Device)
		if errWrite != nil {
			session.lastError = directWriteAccountFailedPrefix + errWrite.Error()
			return makeJSONResponse(map[string]any{"ok": false, "error": session.lastError})
		}
		authData := authDataForLogin(sa)
		session.importedAuthID = sa.AuthID
		session.completedAuth = &authData
		return makeJSONResponse(map[string]any{
			"ok":      true,
			"status":  "success",
			"message": directLoginSuccessMsg,
			"auth_id": sa.AuthID,
			"label":   authData.Label,
		})
	}
	if result.Status == "verification_required" {
		return makeJSONResponse(map[string]any{
			"ok":           false,
			"status":       "verification_required",
			"message":      result.Message,
			"verification": publicDirectVerification(session.verification),
		})
	}
	if result.Status == "expired" || result.Status == "cancelled" || result.Status == "error" {
		session.lastError = result.Message
		return makeJSONResponse(map[string]any{"ok": false, "status": "error", "message": result.Message})
	}
	return makeJSONResponse(map[string]any{
		"ok":      true,
		"status":  "pending",
		"message": result.Message,
	})
}

// lookupScanLoginSession 按 state 取出未过期的扫码会话。
// [参数] state: 登录会话标识。
// [返回] 会话指针；不存在或已过期时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，统一会话查询与过期清理。
func lookupScanLoginSession(state string) *scanLoginSession {
	state = strings.TrimSpace(state)
	if state == "" {
		return nil
	}
	scanLoginSessionsMu.Lock()
	defer scanLoginSessionsMu.Unlock()
	session := scanLoginSessions[state]
	if session != nil && time.Since(session.startedAt) > loginStateTTL {
		delete(scanLoginSessions, state)
		return nil
	}
	return session
}

// handleScanLoginStatus 返回扫码登录状态，供二维码页面轮询。
// [参数] req: 宿主透传请求；urlQuery: 路径解析出的查询参数。
// [返回] 管理响应（JSON）。
// 最近修改时间：2027-01-03 10:00:00；改动原因：状态映射支持二次验证状态与直连会话。
func handleScanLoginStatus(req pluginapi.ManagementRequest, urlQuery url.Values) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state == "" && urlQuery != nil {
		state = strings.TrimSpace(urlQuery.Get("state"))
	}
	session := lookupScanLoginSession(state)
	if session == nil {
		return jsonManagementResponse(http.StatusOK, map[string]any{"status": "error", "message": directLoginSessionMissingMsg})
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	var payload map[string]any
	switch {
	case session.completedAuth != nil:
		label := session.completedAuth.Label
		if label == "" {
			label = session.completedAuth.ID
		}
		payload = map[string]any{"status": "success", "message": directLoginSuccessStatus, "auth_id": session.importedAuthID, "label": label}
	case session.lastError != "":
		payload = map[string]any{"status": "error", "message": session.lastError}
	case session.status == "verification_required":
		message := session.message
		if message == "" {
			message = directLoginVerificationPrompt
		}
		payload = map[string]any{"status": "verification_required", "message": message, "verification": publicDirectVerification(session.verification)}
	case scanLoginTerminal(session):
		payload = map[string]any{"status": "error", "message": session.message}
	default:
		message := session.message
		if message == "" {
			message = directLoginScanPrompt
		}
		status := "pending"
		if session.status == "scanned" {
			status = "scanned"
			message = directLoginConfirmPrompt
		}
		payload = map[string]any{"status": status, "message": message, "qr_image": session.qrImage}
	}
	return jsonManagementResponse(http.StatusOK, payload)
}

// handleScanLoginStartRoute 处理面板发起的扫码登录启动请求。
// [参数] req: 宿主管理请求。
// [返回] 管理响应。
// 最近修改时间：2027-01-03 10:00:00；改动原因：启动插件内置扫码登录。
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
		"message":    directLoginScanPrompt,
	})
}

// handleScanLoginPollRoute 处理面板扫码登录轮询请求。
// [参数] req: 宿主管理请求；urlQuery: 路径解析出的查询参数。
// [返回] 管理响应。
// 最近修改时间：2027-01-03 10:00:00；改动原因：返回二次验证信息与二维码状态。
func handleScanLoginPollRoute(req pluginapi.ManagementRequest, urlQuery url.Values) ([]byte, error) {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state == "" && urlQuery != nil {
		state = strings.TrimSpace(urlQuery.Get("state"))
	}
	if state == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"`+errMsgMissingLoginState+`"}`))
	}
	resp, extra := pollScanLogin(state)
	payload := map[string]any{
		"status":  extra.Status,
		"message": resp.Message,
	}
	if resp.Status == pluginapi.AuthLoginStatusSuccess {
		payload["auth_id"] = extra.AuthID
		payload["label"] = extra.Label
		payload["code"] = extra.AuthID
	}
	if extra.QRImage != "" && extra.Status == "pending" {
		payload["qr_image"] = extra.QRImage
	}
	if extra.Verification != nil {
		payload["verification"] = extra.Verification
	}
	return makeJSONResponse(payload)
}

// handleLogoutAccount 删除本地账号文件。
// [参数] req: 宿主管理请求（body 含 auth_id）。
// [返回] 管理响应（JSON）。
// 最近修改时间：2027-01-03 10:00:00；改动原因：直连模式不再调用命令行退出登录，只删除本地账号文件。
func handleLogoutAccount(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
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
	if errDelete := deleteAuthFileDirect(sa.AuthID); errDelete != nil {
		return jsonManagementResponse(http.StatusNotFound, map[string]any{"error": errDelete.Error()})
	}
	return jsonManagementResponse(http.StatusOK, map[string]any{"ok": true, "auth_id": sa.AuthID, "message": "已删除账号文件"})
}

// beginScanLoginFromHost 响应宿主登录入口并保持宿主三态协议。
// [参数] raw: 宿主登录起点请求载荷。
// [返回] 登录起点响应信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：包装插件内置扫码会话为宿主协议。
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
			"prompt":     "请打开登录页，用豆包 App（或飞书 App）扫描二维码并确认登录。",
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为插件内置扫码登录并返回二维码登录页。
func handleStartLogin(raw []byte) ([]byte, error) {
	return beginScanLoginFromHost(raw)
}

// handlePollLogin 响应宿主 auth.login.poll。
// [参数] raw: 宿主登录轮询请求载荷。
// [返回] 轮询结果信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为直连护照轮询会话。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：保留账号路径标识约定，移除命令行字段展示。
func authDataForLogin(sa *StoredAuth) pluginapi.AuthData {
	storage, _ := json.Marshal(sa)
	fileName := authFileNameOf(sa.AuthID)
	metadata := map[string]any{
		"type":  providerName,
		"label": sa.Label,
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：支持含有效登录 Cookie 的直连账号文件。
func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	fileName := strings.TrimSpace(req.FileName)
	if !isDoubaoAuthFileName(fileName) {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	var sa StoredAuth
	if errUnmarshal := json.Unmarshal(req.RawJSON, &sa); errUnmarshal != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if strings.TrimSpace(sa.AuthID) == "" {
		sa.AuthID = strings.TrimSuffix(fileName, ".json")
	}
	if errValidate := validateDirectAccount(&sa); errValidate != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	auth := authDataForLogin(&sa)
	auth.ID = fileName
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: auth})
}

// handleRefreshAuth 响应宿主 auth.refresh。
// [参数] raw: 宿主刷新请求载荷。
// [返回] 刷新响应信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：改为直连模型目录探测登录态并更新身份信息。
func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	var sa StoredAuth
	if len(req.StorageJSON) > 0 {
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal != nil {
			return nil, fmt.Errorf("解析账号凭据失败：%w", errUnmarshal)
		}
	}
	if sa.AuthID == "" {
		sa.AuthID = strings.TrimSpace(strings.TrimSuffix(req.AuthID, ".json"))
	}
	if errValidate := validateDirectAccount(&sa); errValidate != nil {
		return nil, fmt.Errorf("账号凭据无效：%w", errValidate)
	}
	client := directClientFactory()
	ctx, cancel := context.WithTimeout(context.Background(), scanLoginProbeWait)
	defer cancel()
	_, errModels := client.fetchDirectModels(ctx, sa.CookieHeader, directDeviceForAccount(&sa))
	if errModels != nil {
		if markErr := markAccountAuthInvalidOnLoginResult(&sa, errModels); markErr != nil {
			log.Printf(directMarkInvalidLogFormat, sa.AuthID, markErr)
		}
		return nil, mapDirectError(errModels)
	}
	if info := client.probeDirectAccountInfo(ctx, sa.CookieHeader); info != nil {
		if info.SecUserID != "" {
			sa.SecUserID = info.SecUserID
			sa.FlowSecUserID = info.SecUserID
		}
		if info.UserID != 0 {
			sa.UserID = info.UserID
		}
		if info.ScreenName != "" {
			sa.ScreenName = info.ScreenName
		}
		if info.Mobile != "" {
			sa.Mobile = info.Mobile
		}
	}
	sa.AuthInvalid = false
	sa.UpdatedAt = time.Now().Format(time.RFC3339)
	path := strings.TrimSpace(sa.PhysicalPath)
	if path == "" {
		path = resolveAuthFilePath(sa.AuthID, "")
	}
	if path != "" {
		if errWrite := writeAuthFileDirect(path, &sa); errWrite != nil {
			log.Printf("[doubao] 刷新账号 %s 落盘失败：%v", sa.AuthID, errWrite)
		}
	}
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             authDataForLogin(&sa),
		NextRefreshAfter: time.Now().Add(24 * time.Hour).UTC(),
	})
}

// markAccountAuthInvalidOnLoginResult 在错误属于登录失效时标记账号并返回标记错误。
// [参数] sa: 账号；err: 刷新错误。
// [返回] 标记落盘错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，账号刷新失效标记。
func markAccountAuthInvalidOnLoginResult(sa *StoredAuth, err error) error {
	if sa == nil || err == nil {
		return nil
	}
	var apiErr *directAPIError
	if !errors.As(err, &apiErr) || apiErr == nil || !apiErr.LoginRequired {
		return nil
	}
	return markAccountAuthInvalidByID(sa.AuthID, true)
}

// handleLoginBridge 渲染扫码登录引导页。
// [参数] state: 登录会话标识；rawQuery: 原始查询串。
// [返回] 管理响应（HTML）。
// 最近修改时间：2027-01-03 10:00:00；改动原因：登录页改为展示插件内置二维码并支持短信二次验证。
func handleLoginBridge(state, rawQuery string) pluginapi.ManagementResponse {
	state = strings.TrimSpace(state)
	if state == "" && rawQuery != "" {
		if parsed, errParse := url.ParseQuery(strings.TrimPrefix(rawQuery, "?")); errParse == nil {
			state = strings.TrimSpace(parsed.Get("state"))
		}
	}
	if state == "" {
		return loginBridgePage("", directLoginSessionMissingMsg+"，请回到管理页重新发起")
	}
	session := lookupScanLoginSession(state)
	if session == nil {
		return loginBridgePage("", "登录会话不存在或已过期（15 分钟有效）。请回到管理页重新发起。")
	}
	session.mu.Lock()
	lastError := session.lastError
	session.mu.Unlock()
	return loginBridgePage(state, lastError)
}

// loginBridgePage 渲染扫码登录页 HTML。detail 非空时为错误页。
//
// 逐段 WriteString 拼接而非原生字符串：页面里需要写 JS，反引号会截断 Go 的
// 原始字符串字面量（与 copilot / coze 桥接页同一处理）。
// [参数] state: 登录会话标识；detail: 错误说明。
// [返回] 管理响应（HTML）。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增二次验证表单与直连提示文案。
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
	b.WriteString(".mfa{display:none;margin-top:14px;border-top:1px solid #e3e1db;padding-top:14px}")
	b.WriteString(".mfa input{width:100%;box-sizing:border-box;padding:9px 12px;border:1px solid #d8d5ce;border-radius:8px;margin:8px 0;font-size:14px}")
	b.WriteString(".mfa button{padding:9px 14px;border-radius:8px;border:1px solid #d8d5ce;background:#fff;cursor:pointer;margin-right:8px}")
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
	b.WriteString("<p>使用豆包 App（或飞书 App）扫描下方二维码并确认登录。二维码由插件内置直连登录流程生成，登录态只写入本账号文件。</p>")
	if qrImage != "" {
		b.WriteString("<img id=\"qr\" alt=\"豆包登录二维码\" src=\"" + htmlEscape(qrImage) + "\">")
	} else {
		b.WriteString("<div id=\"qr\" class=\"note\">二维码尚未生成</div>")
	}
	b.WriteString("<div id=\"status\" class=\"note\">等待扫码确认…</div>")
	b.WriteString("<div id=\"mfa\" class=\"mfa\">")
	b.WriteString("<div id=\"mfaHint\" class=\"note\"></div>")
	b.WriteString("<p id=\"mfaMobile\"></p>")
	b.WriteString("<button id=\"sendCode\" type=\"button\">发送短信验证码</button>")
	b.WriteString("<input id=\"code\" placeholder=\"请输入短信验证码\" autocomplete=\"one-time-code\">")
	b.WriteString("<button id=\"verifyCode\" type=\"button\">提交验证</button>")
	b.WriteString("</div>")
	b.WriteString("<script>")
	b.WriteString("var STATE=" + jsLiteral(state) + ";")
	b.WriteString("var BASE='/v0/resource/plugins/" + providerName + "/';")
	b.WriteString("var POLL=BASE+'login/status?state='+encodeURIComponent(STATE);")
	b.WriteString("var SEND=BASE+'login/send-code';")
	b.WriteString("var VERIFY=BASE+'login/verify-code';")
	b.WriteString("var box=document.getElementById('status');")
	b.WriteString("var mfa=document.getElementById('mfa');")
	b.WriteString("function show(text,cls){box.className=cls;box.textContent=text}")
	b.WriteString("function post(url,body){return fetch(url,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}).then(function(r){return r.json()})}")
	b.WriteString("function showMfa(v){if(!v)return;mfa.style.display='block';document.getElementById('mfaHint').textContent='为保证账号安全，请完成身份验证';document.getElementById('mfaMobile').textContent=v.mobile?('已绑定手机：'+v.mobile):''}")
	b.WriteString("document.getElementById('sendCode').onclick=function(){post(SEND,{state:STATE}).then(function(d){if(d&&d.error){show(d.error,'err')}else if(d&&d.ok){show(d.message||'验证码已发送','ok')}}).catch(function(){show('发送验证码失败','err')})};")
	b.WriteString("document.getElementById('verifyCode').onclick=function(){var c=document.getElementById('code').value.trim();if(!c){show('请输入短信验证码','err');return}post(VERIFY,{state:STATE,code:c}).then(function(d){if(d&&d.ok&&d.status==='success'){show('登录完成','ok');window.close();return}if(d&&d.status==='verification_required'){show(d.message||'请完成身份验证','note');return}if(d&&d.error){show(d.error,'err');return}show((d&&d.message)||'处理中…','note')}).catch(function(){show('提交验证码失败','err')})};")
	b.WriteString("var timer=setInterval(function(){")
	b.WriteString("  fetch(POLL,{cache:'no-store'}).then(function(r){return r.json()}).then(function(d){")
	b.WriteString("    if(!d)return;")
	b.WriteString("    if(d.status==='success'){clearInterval(timer);show('登录成功：'+(d.label||''),'ok');window.close()}")
	b.WriteString("    else if(d.status==='verification_required'){show(d.message||'请完成身份验证','note');showMfa(d.verification)}")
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

// jsonManagementResponse 把结果编码为 JSON 管理响应。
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

// gjsonString 从请求体 JSON 读取字符串字段。
// [参数] body: 请求体字节；key: 字段名。
// [返回] 去空白后的字段值；缺失或类型不符时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，管理请求体字符串提取。
func gjsonString(body []byte, key string) string {
	if len(body) == 0 || strings.TrimSpace(key) == "" {
		return ""
	}
	var payload map[string]any
	if errUnmarshal := json.Unmarshal(body, &payload); errUnmarshal != nil {
		return ""
	}
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}
