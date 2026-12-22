// auth_login.go 提供授权码登录、待授权会话管理与 IAM 确认处理。
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// loginWithCodePath 是一次性授权码兑换令牌端点。
	loginWithCodePath = "/api/web/auth/v1/login_with_authorization_code"
	// iamConfirmPath 是 IAM 令牌一次性确认端点。
	iamConfirmPath = "/api/web/auth/v1/iam/confirm"
	// userInfoPath 是登录后用户信息端点。
	userInfoPath = "/api/web/auth/v1/user_info"
	// bindDevicePath 是可信设备绑定端点。
	bindDevicePath = "/api/web/auth/v1/devices_current_bind"
	// authorizePagePath 是官方授权页路径。
	authorizePagePath = "/code/authorize"
	// authorizeAppName 是授权页 appname 参数取值。
	authorizeAppName = "办公小浣熊客户端"
	// loginPollInterval 是登录轮询建议间隔（5 秒常量）。
	loginPollInterval = 5 * time.Second
	// loginTTL 是单次登录会话有效期。
	loginTTL = 5 * time.Minute
	// loginCodeExpiredCode 是授权码已失效或被消费的业务码。
	loginCodeExpiredCode = 200035
	// iamConfirmRequiredCode 是 IAM 需要一次性确认的业务码。
	iamConfirmRequiredCode = 200901
	// loginStateBytes 是登录 state 的随机字节数（32 字节 → 64 位小写十六进制，满足官方授权页 loopback 校验）。
	loginStateBytes = 32
	// loopbackCallbackPath 是官方授权页 loopback 模式的回调路径（校验要求固定 /auth/callback）。
	loopbackCallbackPath = "/auth/callback"
	// loopbackPortBase 是派生本机回调端口的起始值（IANA 动态端口区间下界）。
	loopbackPortBase = 49152
	// loopbackPortSpan 是派生本机回调端口的取值个数（49152-65535 共 16384 个）。
	loopbackPortSpan = 16384
	// headerAuthorization 是鉴权请求头名。
	headerAuthorization = "Authorization"
	// headerOrgCode 是团队号组织标识请求头名。
	headerOrgCode = "X-Org-Code"
	// headerRaccoonLanguage 是上游语言请求头名。
	headerRaccoonLanguage = "X-Raccoon-Language"
	// headerContentType 是内容类型请求头名。
	headerContentType = "Content-Type"
	// headerAccept 是接受类型请求头名。
	headerAccept = "Accept"
	// headerUserAgent 是客户端标识请求头名。
	headerUserAgent = "User-Agent"
	// defaultLanguage 是语言请求头缺省值。
	defaultLanguage = "zh"
	// jsonContentType 是 JSON 请求内容类型值。
	jsonContentType = "application/json"
	// bindClientPlatform 是可信设备绑定请求的客户端平台值。
	bindClientPlatform = "desktop-windows"
	// bindPlatformOS 是可信设备绑定请求的系统标识值。
	bindPlatformOS = "windows"
	// bindApplication 是可信设备绑定请求的应用标识值。
	bindApplication = "desktop"
	// bindDeviceIDSource 是可信设备绑定请求的设备标识来源值。
	bindDeviceIDSource = "unknown"
	// bindPushPermission 是可信设备绑定请求的推送权限值。
	bindPushPermission = "unknown"
	// bindDeviceNamePrefix 是可信设备名称前缀。
	bindDeviceNamePrefix = "DESKTOP-"
	// anonDeviceUID 是 user_id 为空时派生设备标识使用的占位值。
	anonDeviceUID = "anon"
	// authMsgMaxRunes 是错误消息截断长度，避免回显过长上游文案。
	authMsgMaxRunes = 120
)

// errLoginStateMissing 表示轮询的登录 state 不存在。
var errLoginStateMissing = errors.New("login state not found")

// pendingLogin 描述一次等待授权码的登录会话。
type pendingLogin struct {
	// State 是宿主轮询使用的登录会话标识。
	State string
	// CreatedAt 是会话创建时间。
	CreatedAt time.Time
	// ExpiresAt 是会话过期时间。
	ExpiresAt time.Time
}

// loginPendingStore 是进行中登录会话的进程内存储。
type loginPendingStore struct {
	// mu 保护 items 的并发访问。
	mu sync.Mutex
	// items 以 state 为键保存待授权会话。
	items map[string]*pendingLogin
}

// pendingLoginStore 是插件进程共享的待授权会话表。
var pendingLoginStore = &loginPendingStore{items: map[string]*pendingLogin{}}

// put 保存一个待授权会话。
// [参数] state：登录会话标识；createdAt：创建时间；expiresAt：过期时间。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立 pendingLoginStore 保存 state 与创建时间。
func (s *loginPendingStore) put(state string, createdAt, expiresAt time.Time) {
	if s == nil || state == "" {
		return
	}
	s.mu.Lock()
	if s.items == nil {
		s.items = map[string]*pendingLogin{}
	}
	s.items[state] = &pendingLogin{State: state, CreatedAt: createdAt, ExpiresAt: expiresAt}
	s.mu.Unlock()
}

// get 按 state 读取待授权会话。
// [参数] state：登录会话标识。
// [返回] *pendingLogin：会话指针；bool：是否存在。
// 最近修改时间：2026-12-21；改动原因：TASK-03 为轮询提供按 state 精确匹配。
func (s *loginPendingStore) get(state string) (*pendingLogin, bool) {
	if s == nil || state == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[state]
	return item, ok
}

// remove 删除指定 state 的待授权会话。
// [参数] state：登录会话标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 在授权成功或过期后清理会话。
func (s *loginPendingStore) remove(state string) {
	if s == nil || state == "" {
		return
	}
	s.mu.Lock()
	delete(s.items, state)
	s.mu.Unlock()
}

// prune 清理已过期的待授权会话。
// [参数] now：当前时间。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 避免过期会话长期滞留内存。
func (s *loginPendingStore) prune(now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	for key, item := range s.items {
		if item == nil || now.After(item.ExpiresAt) {
			delete(s.items, key)
		}
	}
	s.mu.Unlock()
}

// authEnvelope 是上游通用业务响应封包。
type authEnvelope struct {
	// Code 是业务码，0 与 200 均视为成功。
	Code int `json:"code"`
	// Msg 是业务提示文案。
	Msg string `json:"msg"`
	// Data 是业务数据。
	Data json.RawMessage `json:"data"`
}

// ok 判断业务码是否表示成功。
// [参数] 无。
// [返回] bool：业务码为 0 或 200 时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 Envelope.OK 判定。
func (e authEnvelope) ok() bool {
	return e.Code == 0 || e.Code == 200
}

// decodeAuthEnvelope 解析上游业务响应封包。
// [参数] raw：响应体字节。
// [返回] authEnvelope：解析结果；error：非 JSON 响应时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 统一登录与刷新响应解析。
func decodeAuthEnvelope(raw []byte) (authEnvelope, error) {
	var env authEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return env, err
	}
	return env, nil
}

// truncateAuthText 截断上游文案，避免错误信息过长或回显敏感内容。
// [参数] text：原始文案；maxRunes：最大字符数。
// [返回] string：截断后的文案。
// 最近修改时间：2026-12-21；改动原因：TASK-03 统一错误消息长度。
func truncateAuthText(text string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(text))
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "..."
}

// newLoginState 生成随机登录会话 state。
// [参数] 无。
// [返回] string：十六进制 state；error：随机源失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 为每次登录生成独立 state。
func newLoginState() (string, error) {
	buf := make([]byte, loginStateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// loginBridgeURLForState 返回宿主登录流程使用的桥接引导页相对地址。
// [参数] state：登录会话 state。
// [返回] string：相对路径（宿主管理页按同源解析）。
// 最近修改时间：2026-12-22；改动原因：官方授权页只唤起客户端，宿主弹窗需改为打开引导页承接回调。
func loginBridgeURLForState(state string) string {
	return loginBridgeFullPath + "?state=" + url.QueryEscape(strings.TrimSpace(state))
}

// authorizeURL 返回带 state 的官方桌面授权页地址（desktop_callback=loopback 模式）。
// 官方授权页在 loopback 模式下会把授权码回调到本机 127.0.0.1:<端口>/auth/callback，
// 浏览器地址栏会保留含 code 的完整地址供用户复制，替代原先只唤起客户端深链、不回传网页的方式。
// [参数] state：登录会话 state（需为 64 位小写十六进制）。
// [返回] string：授权页完整 URL。
// 最近修改时间：2026-12-22；改动原因：改用官方支持的 loopback 回调模式解决授权成功后无深链可复制的问题。
func authorizeURL(state string) string {
	state = strings.TrimSpace(state)
	return strings.TrimRight(upstreamBaseURL, "/") + authorizePagePath +
		"?login_source=desktop&appname=" + url.QueryEscape(authorizeAppName) +
		"&desktop_callback=loopback&redirect=" + url.QueryEscape(loopbackRedirectURL(state)) +
		"&state=" + url.QueryEscape(state)
}

// loopbackCallbackPort 由 state 确定性派生一个 49152-65535 的本机回调端口。
// 官方授权页要求 loopback 回调地址为 http://127.0.0.1:<port>/auth/callback 且端口在 1024-65535；
// 本机无需监听该端口，浏览器会停在无法访问提示页但地址栏保留含 code 的完整回调地址。
// [参数] state：登录会话 state。
// [返回] int：派生的端口号。
// 最近修改时间：2026-12-22；改动原因：loopback 模式需要合法的本机回调地址，按 state 确定性派生避免额外存储。
func loopbackCallbackPort(state string) int {
	sum := sha256.Sum256([]byte(strings.TrimSpace(state)))
	n := uint32(sum[0])<<24 | uint32(sum[1])<<16 | uint32(sum[2])<<8 | uint32(sum[3])
	return loopbackPortBase + int(n%loopbackPortSpan)
}

// loopbackRedirectURL 返回指定 state 对应的 loopback 回调地址。
// [参数] state：登录会话 state。
// [返回] string：形如 http://127.0.0.1:<port>/auth/callback 的回调地址。
// 最近修改时间：2026-12-22；改动原因：供授权页 redirect 参数与桥接页提示使用。
func loopbackRedirectURL(state string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", loopbackCallbackPort(state), loopbackCallbackPath)
}

// extractAuthorizationCode 从完整深链、含 code 的地址或裸授权码中提取 code。
// [参数] input：用户粘贴的授权页地址、回调深链或裸授权码。
// [返回] string：提取出的授权码，无法提取时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 ExtractCode 提取规则。
func extractAuthorizationCode(input string) string {
	s := strings.TrimSpace(input)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") || strings.Contains(s, "?") {
		if u, err := url.Parse(s); err == nil {
			q := u.Query()
			for _, key := range []string{"code", "authCode", "authorization_code"} {
				if v := strings.TrimSpace(q.Get(key)); v != "" {
					return v
				}
			}
		}
	}
	for _, key := range []string{"code=", "authCode=", "authorization_code="} {
		if i := strings.Index(s, key); i >= 0 {
			rest := s[i+len(key):]
			if j := strings.IndexAny(rest, "&# \n\r\t"); j >= 0 {
				rest = rest[:j]
			}
			rest = strings.TrimSpace(rest)
			if rest != "" {
				return rest
			}
		}
	}
	if !strings.ContainsAny(s, " /\\:?#&") {
		return s
	}
	return ""
}

// extractLoginCode 从轮询请求的元数据里提取授权码输入。
// [参数] metadata：轮询请求附带元数据。
// [返回] string：提取出的授权码输入，未提供时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 支持面板在轮询时提交授权码或深链。
func extractLoginCode(metadata map[string]any) string {
	if len(metadata) == 0 {
		return ""
	}
	for _, key := range []string{"code", "auth_code", "authorization_code", "input", "callback"} {
		value, ok := metadata[key]
		if !ok {
			continue
		}
		if text, okText := value.(string); okText && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// handleLoginStart 发起授权码登录，生成 state 并返回官方授权页 URL。
// [参数] raw：宿主 AuthLoginStartRequest JSON。
// [返回] []byte：含 URL、State 与轮询间隔的响应信封；error：请求解析或随机源失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 实现宿主 auth.login.start 处理。
func handleLoginStart(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginStartRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	setAuthDir(req.Host.AuthDir)
	state, err := newLoginState()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	expires := now.Add(loginTTL)
	pendingLoginStore.prune(now)
	pendingLoginStore.put(state, now, expires)
	// 宿主管理端「账号登录」弹窗打开这里返回的 URL：指向桥接引导页，
	// 由引导页承接官方授权页只唤起客户端、不回传网页回调的问题。
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       loginBridgeURLForState(state),
		State:     state,
		ExpiresAt: expires.UTC(),
		Metadata: map[string]any{
			"poll_interval_seconds": int(loginPollInterval / time.Second),
			"login_source":          "desktop",
			"appname":               authorizeAppName,
			"flow":                  "authorization_code",
			"logo":                  pluginLogoURL,
			"bridge_url":            loginBridgeURLForState(state),
			"authorize_url":         authorizeURL(state),
		},
	})
}

// handleLoginPoll 按本次 pending state 对应的授权结果推进登录，未提交授权码时返回 pending。
// [参数] raw：宿主 AuthLoginPollRequest JSON（State 与 Metadata）。
// [返回] []byte：AuthLoginPollResponse 响应信封；error：state 缺失、不存在或请求解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 实现宿主 auth.login.poll，不按 CreatedAt 扫描宿主账号。
func handleLoginPoll(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	setAuthDir(req.Host.AuthDir)
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf("poll: empty state")
	}
	now := time.Now()
	pendingLoginStore.prune(now)
	item, ok := pendingLoginStore.get(state)
	if !ok {
		return nil, errLoginStateMissing
	}
	if now.After(item.ExpiresAt) {
		pendingLoginStore.remove(state)
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: "login session expired, please restart login",
		})
	}
	codeInput := extractLoginCode(req.Metadata)
	if codeInput == "" {
		// 宿主把回调文件写在 AuthDir 下，这里按 state 读取并一次性消费：
		// 桥接页提交或宿主 PostOAuthCallback 落盘后，轮询即能兑换令牌。
		callback, errCallback := readOAuthCallbackFile(req.Host.AuthDir, state)
		if errCallback == nil {
			if msg := strings.TrimSpace(callback.Error); msg != "" {
				pendingLoginStore.remove(state)
				return okEnvelope(pluginapi.AuthLoginPollResponse{
					Status:  pluginapi.AuthLoginStatusError,
					Message: truncateAuthText(msg, authMsgMaxRunes),
				})
			}
			codeInput = strings.TrimSpace(callback.Code)
		}
	}
	if codeInput == "" {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: "waiting for authorization code",
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	sa, err := loginWithAuthorizationCode(ctx, codeInput)
	if err != nil {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: truncateAuthText(err.Error(), authMsgMaxRunes),
		})
	}
	storage, err := buildAuthDoc(sa)
	if err != nil {
		return nil, err
	}
	authData := toAuthData(sa, storage)
	pendingLoginStore.remove(state)
	return okEnvelope(pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: "login successful",
		Auth:    authData,
	})
}

// loginWithAuthorizationCode 用一次性授权码兑换令牌并组装 storedAuth，含 IAM 确认与设备绑定。
// [参数] ctx：请求上下文；code：授权码或含授权码的回调深链。
// [返回] *storedAuth：授权成功后的凭据文档；error：授权码无效或上游失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 ExchangeAuthCode、UserInfo 与 BindDevice 流程。
func loginWithAuthorizationCode(ctx context.Context, code string) (*storedAuth, error) {
	code = extractAuthorizationCode(code)
	if code == "" {
		return nil, fmt.Errorf("无法从输入中提取授权码，请粘贴授权回调完整地址或授权码")
	}
	client := newUpstreamClient(0)
	fp := currentFingerprint()
	body, err := json.Marshal(map[string]string{"authorization_code": code})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(upstreamBaseURL, "/")+loginWithCodePath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	applyLoginHeaders(req, fp)
	status, rawBody, err := doUpstreamJSON(ctx, client, req)
	if err != nil {
		return nil, fmt.Errorf("login exchange: %w", err)
	}
	env, err := decodeAuthEnvelope(rawBody)
	if err != nil {
		return nil, fmt.Errorf("login exchange: bad response: %w", err)
	}
	if status == http.StatusOK && env.Code == loginCodeExpiredCode {
		return nil, fmt.Errorf("授权码已失效或已被消费（一次性），请重新登录获取新码")
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		AccessToken2 string `json:"accessToken"`
		RefreshToken string `json:"refresh_token"`
		Refresh2     string `json:"refreshToken"`
		OfficeID     string `json:"office_identity"`
	}
	_ = json.Unmarshal(env.Data, &payload)
	token := firstNonEmptyString(payload.AccessToken, payload.AccessToken2)
	if status < 200 || status >= 300 || !env.ok() || token == "" {
		return nil, fmt.Errorf("login exchange failed: status=%d code=%d msg=%s", status, env.Code, truncateAuthText(env.Msg, authMsgMaxRunes))
	}
	claims, err := parseJWTClaims(token)
	if err != nil {
		return nil, fmt.Errorf("login exchange: token invalid: %w", err)
	}
	userID := accountUIDFromClaims(claims)
	if userID == "" {
		return nil, fmt.Errorf("授权码已兑换但令牌解不出账号 user_id")
	}
	deviceID := deriveDeviceID(userID)
	officeIdentity := strings.TrimSpace(payload.OfficeID)
	if errConfirm := confirmIamIfRequired(ctx, client, token, deviceID, officeIdentity); errConfirm != nil {
		// IAM 确认失败不阻断授权，下一次用户信息查询会再次触发确认。
		_ = errConfirm
	}
	_ = bindTrustedDevice(ctx, client, token, deviceID)
	sa := &storedAuth{
		Type:           providerName,
		Provider:       providerName,
		AccessToken:    token,
		RefreshToken:   firstNonEmptyString(payload.RefreshToken, payload.Refresh2),
		UserID:         userID,
		DeviceID:       deviceID,
		ExpiresAt:      claims.Exp,
		OfficeIdentity: officeIdentity,
	}
	normalizeStoredAuth(sa)
	return sa, nil
}

// confirmIamIfRequired 调用户信息接口探测 IAM 一次性确认，命中业务码 200901 时调用 iam/confirm 并复读资料。
// [参数] ctx：请求上下文；client：上游 HTTP 客户端；token：访问令牌；deviceID：设备标识；officeIdentity：办公身份。
// [返回] error：确认流程失败时的错误（调用方按不阻断处理）。
// 最近修改时间：2026-12-21；改动原因：TASK-03 处理 /api/web/auth/v1/iam/confirm 一次性确认。
func confirmIamIfRequired(ctx context.Context, client *http.Client, token, deviceID, officeIdentity string) error {
	base := strings.TrimRight(upstreamBaseURL, "/")
	fp := currentFingerprint()
	fetchUserInfo := func() (int, authEnvelope, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+userInfoPath, nil)
		if err != nil {
			return 0, authEnvelope{}, err
		}
		applyWebHeaders(req, fp, deviceID, officeIdentity, token)
		status, rawBody, err := doUpstreamJSON(ctx, client, req)
		if err != nil {
			return status, authEnvelope{}, err
		}
		env, err := decodeAuthEnvelope(rawBody)
		return status, env, err
	}
	status, env, err := fetchUserInfo()
	if err != nil {
		return err
	}
	if env.Code != iamConfirmRequiredCode {
		if status < 200 || status >= 300 {
			return fmt.Errorf("user_info status=%d", status)
		}
		return nil
	}
	confirmReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+iamConfirmPath, bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	applyWebHeaders(confirmReq, fp, deviceID, officeIdentity, token)
	confirmStatus, confirmRaw, err := doUpstreamJSON(ctx, client, confirmReq)
	if err != nil {
		return err
	}
	confirmEnv, err := decodeAuthEnvelope(confirmRaw)
	if err != nil {
		return err
	}
	if confirmStatus < 200 || confirmStatus >= 300 || !confirmEnv.ok() {
		return fmt.Errorf("iam confirm failed: status=%d code=%d", confirmStatus, confirmEnv.Code)
	}
	// 确认成功后复读一次用户资料，失败不阻断。
	_, _, _ = fetchUserInfo()
	return nil
}

// bindTrustedDevice 注册可信设备，失败不阻断登录。
// [参数] ctx：请求上下文；client：上游 HTTP 客户端；token：访问令牌；deviceID：设备标识。
// [返回] error：绑定失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 BindDevice 行为。
func bindTrustedDevice(ctx context.Context, client *http.Client, token, deviceID string) error {
	token = strings.TrimSpace(token)
	deviceID = strings.TrimSpace(deviceID)
	if token == "" || deviceID == "" {
		return nil
	}
	fp := currentFingerprint()
	seed := sha256.Sum256([]byte(deviceID))
	deviceName := bindDeviceNamePrefix + strings.ToUpper(sanitizeAlnum(hex.EncodeToString(seed[:])[:7]))
	payload := map[string]any{
		"client_device_id_source": bindDeviceIDSource,
		"client_device_id":        deviceID,
		"client_platform":         bindClientPlatform,
		"client_version":          fp.ClientVersion,
		"device_name":             deviceName,
		"os":                      bindPlatformOS,
		"os_version":              fp.OSVersion,
		"application":             bindApplication,
		"push_permission":         bindPushPermission,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(upstreamBaseURL, "/")+bindDevicePath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	applyBindHeaders(req, fp, token, deviceID)
	status, rawBody, err := doUpstreamJSON(ctx, client, req)
	if err != nil {
		return err
	}
	env, err := decodeAuthEnvelope(rawBody)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 || !env.ok() {
		return fmt.Errorf("bind device failed: status=%d code=%d", status, env.Code)
	}
	return nil
}

// deriveDeviceID 按身份命名空间从 user_id 派生稳定设备标识（8-4-4-4-12 形态）。
// [参数] uid：账号 user_id。
// [返回] string：稳定设备标识。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 DeriveDeviceID 算法。
func deriveDeviceID(uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		uid = anonDeviceUID
	}
	sum := sha256.Sum256([]byte(agentHubIdentity + ":" + uid))
	seed := hex.EncodeToString(sum[:])
	return seed[0:8] + "-" + seed[8:12] + "-4" + seed[13:16] + "-a" + seed[17:20] + "-" + seed[20:32]
}

// accountUIDFromClaims 从 JWT 声明中按 sub、uid、id 的优先顺序取账号标识。
// [参数] claims：JWT 声明。
// [返回] string：账号标识，全部为空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 统一定义 user_id 提取顺序。
func accountUIDFromClaims(claims *jwtClaims) string {
	if claims == nil {
		return ""
	}
	return firstNonEmptyString(claims.Sub, claims.UID, claims.ID)
}

// sanitizeAlnum 把字符串中非字母数字字符替换为 X，用于设备名称片段。
// [参数] s：原始字符串。
// [返回] string：只含大写字母与数字的字符串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的设备名生成。
func sanitizeAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('X')
	}
	return b.String()
}

// platformNoArch 去掉平台标识中的架构后缀。
// [参数] platform：桌面平台标识。
// [返回] string：去掉 -x64 或 -arm64 后的平台标识。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 PlatformNoArch 口径。
func platformNoArch(platform string) string {
	trimmed := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(platform), "-x64"), "-arm64")
	return trimmed
}

// isTeam 判断办公身份是否为团队号。
// [参数] officeIdentity：账号办公身份。
// [返回] bool：非空且不等于 personal 时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 isTeam 判定，个人号不带 X-Org-Code。
func isTeam(officeIdentity string) bool {
	oi := strings.TrimSpace(officeIdentity)
	return oi != "" && oi != "personal"
}

// userAgentValue 构造显式 User-Agent，避免 Go 默认 UA 暴露客户端身份异常。
// [参数] fp：指纹结构。
// [返回] string：User-Agent 取值。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 显式下发 User-Agent 的要求。
func userAgentValue(fp fingerprint) string {
	name := strings.TrimSpace(fp.ClientName)
	version := strings.TrimSpace(fp.ClientVersion)
	if name == "" {
		name = providerName
	}
	if version == "" {
		return name
	}
	return name + "/" + version
}

// setBaseJSONHeaders 写入 JSON 请求的通用头与客户端基础头。
// [参数] req：目标请求；fp：指纹结构；deviceID：设备标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 为登录、用户信息、刷新与绑定复用基础请求头。
func setBaseJSONHeaders(req *http.Request, fp fingerprint, deviceID string) {
	if req == nil {
		return
	}
	if strings.TrimSpace(deviceID) == "" {
		deviceID = strings.TrimSpace(fp.DeviceIDPrefix)
	}
	req.Header.Set(headerContentType, jsonContentType)
	req.Header.Set(headerAccept, jsonContentType)
	req.Header.Set(headerUserAgent, userAgentValue(fp))
	req.Header.Set(headerClientPlatform, platformNoArch(fp.DesktopPlatform))
	req.Header.Set(headerClientVersion, fp.ClientVersion)
	if deviceID != "" {
		req.Header.Set(headerClientDeviceID, deviceID)
	}
}

// applyLoginHeaders 写入授权码兑换请求的请求头。
// [参数] req：目标请求；fp：指纹结构。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的授权码兑换请求头。
func applyLoginHeaders(req *http.Request, fp fingerprint) {
	setBaseJSONHeaders(req, fp, "")
}

// applyWebHeaders 写入用户信息与 IAM 确认请求的渲染层请求头，团队号才带 X-Org-Code。
// [参数] req：目标请求；fp：指纹结构；deviceID：设备标识；officeIdentity：办公身份；token：访问令牌。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 webHeaders 头集。
func applyWebHeaders(req *http.Request, fp fingerprint, deviceID, officeIdentity, token string) {
	setBaseJSONHeaders(req, fp, deviceID)
	if req == nil {
		return
	}
	req.Header.Set(headerRaccoonLanguage, defaultLanguage)
	if strings.TrimSpace(token) != "" {
		req.Header.Set(headerAuthorization, "Bearer "+strings.TrimSpace(token))
	}
	if isTeam(officeIdentity) {
		req.Header.Set(headerOrgCode, strings.TrimSpace(officeIdentity))
	}
}

// applyBindHeaders 写入可信设备绑定请求的请求头。
// [参数] req：目标请求；fp：指纹结构；token：访问令牌；deviceID：设备标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 的 bindHeaders 头集。
func applyBindHeaders(req *http.Request, fp fingerprint, token, deviceID string) {
	setBaseJSONHeaders(req, fp, deviceID)
	if req == nil {
		return
	}
	req.Header.Set(headerClientPlatform, bindClientPlatform)
	if strings.TrimSpace(token) != "" {
		req.Header.Set(headerAuthorization, "Bearer "+strings.TrimSpace(token))
	}
}
