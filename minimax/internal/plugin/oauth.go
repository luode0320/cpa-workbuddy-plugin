package plugin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// 本文件实现 MiniMax Code 的 OAuth 设备码登录。
//
// 端点与参数取自 MiniMax Code 官方开源仓库（MiniMax-AI/MiniMax-Code）：
//   - packages/oauth-core/src/endpoint-config.ts：account.<region>/oauth2/{device/code,token,revoke}
//   - packages/oauth-core/src/contracts.ts：client_id=mcode-public / scopes=[agent.default] / audience=agent-backend
// 该客户端是公开客户端（mcode-public），设备码流程配合 PKCE（S256），无需 client_secret。
//
// 区域差异：国内站 account.minimax.cn、国际站 account.minimax.io，账号与站点不可混用。

const (
	// oauthClientID 是 MiniMax Code 公开客户端标识（官方常量，非机密）。
	oauthClientID = "mcode-public"
	// oauthScope 是申请的作用域。
	oauthScope = "agent.default"
	// oauthAudience 是资源受众。
	oauthAudience = "agent-backend"
	// oauthDeviceGrantType 是设备码换 token 的 grant_type。
	oauthDeviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

	// oauthAccountOriginCN / Global 是两个区域的账号站域名。
	oauthAccountOriginCN     = "https://account.minimax.cn"
	oauthAccountOriginGlobal = "https://account.minimax.io"

	// oauthLoginTTL 是一次登录会话的有效期上限，与上游 expires_in 对齐。
	oauthLoginTTL = 5 * time.Minute
	// oauthPollInterval 是设备码轮询的最小间隔兜底值。
	oauthPollInterval = 3 * time.Second
	// oauthRequestTimeout 限定单次 OAuth HTTP 请求。
	oauthRequestTimeout = 20 * time.Second
	// oauthSaveTimeout 是保存登录凭据时等待宿主写通道的上限。
	// 宿主写完要经文件监听器确认，最长会等到 request-timeout，这里给足余量。
	oauthSaveTimeout = 90 * time.Second
)

// oauthLoginSession 是一次设备码登录会话。
type oauthLoginSession struct {
	startedAt     time.Time
	region        string
	deviceCode    string
	codeVerifier  string
	userCode      string
	interval      time.Duration
	lastPoll      time.Time
	accessToken   string
	refreshToken  string
	expiresInSec  int64
	realUserID    string
	failedMessage string
}

// oauthLoginSessions 保存进行中的登录会话，键为 state。
var oauthLoginSessions = struct {
	mu       sync.Mutex
	sessions map[string]*oauthLoginSession
}{sessions: map[string]*oauthLoginSession{}}

// oauthAccountOrigin 返回区域对应的账号站地址。
// [参数] region：global 或 cn。
// [返回] 形如 https://account.minimax.cn 的基址。
func oauthAccountOrigin(region string) string {
	if region == config.RegionCN {
		return oauthAccountOriginCN
	}
	return oauthAccountOriginGlobal
}

// oauthDeviceCodeResponse 是 /oauth2/device/code 的响应。
type oauthDeviceCodeResponse struct {
	DeviceCode              string  `json:"device_code"`
	UserCode                string  `json:"user_code"`
	VerificationURI         string  `json:"verification_uri"`
	VerificationURIComplete string  `json:"verification_uri_complete"`
	ExpiresIn               float64 `json:"expires_in"`
	Interval                float64 `json:"interval"`
	Error                   string  `json:"error"`
	ErrorDescription        string  `json:"error_description"`
}

// oauthTokenResponse 是 /oauth2/token 的响应（成功或失败共用结构）。
type oauthTokenResponse struct {
	AccessToken      string  `json:"access_token"`
	RefreshToken     string  `json:"refresh_token"`
	TokenType        string  `json:"token_type"`
	ExpiresIn        float64 `json:"expires_in"`
	Scope            string  `json:"scope"`
	Error            string  `json:"error"`
	ErrorDescription string  `json:"error_description"`
}

// randomState 返回一个不可猜测的会话标识。
func randomState() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// pkcePair 生成 PKCE 的 verifier 与 S256 challenge。
// [返回] verifier 与 challenge；随机源失败时返回错误。
func pkcePair() (string, string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", errors.New("随机数生成失败")
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	digest := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// startDeviceLogin 向后端申请设备码，登记一个登录会话。
// [参数] region：账号所属区域；doer：宿主 HTTP 通道。
// [返回] 宿主可展示的登录起点响应。
func (m *Manager) startDeviceLogin(ctx context.Context, region string, do func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)) (pluginapi.AuthLoginStartResponse, error) {
	if do == nil {
		return pluginapi.AuthLoginStartResponse{}, errors.New("宿主 HTTP 通道不可用")
	}
	// 未指定时跟随显式配置的区域；未显式配置时默认国内版（用户客户端为国内版）。
	if strings.TrimSpace(region) == "" {
		m.mu.RLock()
		region = m.cfg.LoginRegion()
		m.mu.RUnlock()
	}
	normalized, ok := config.NormalizeRegion(orDefaultStr(region, config.RegionCN))
	if !ok {
		normalized = config.RegionCN
	}
	region = normalized
	verifier, challenge, err := pkcePair()
	if err != nil {
		return pluginapi.AuthLoginStartResponse{}, err
	}
	payload, err := json.Marshal(map[string]string{
		"client_id":             oauthClientID,
		"scope":                 oauthScope,
		"audience":              oauthAudience,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
	})
	if err != nil {
		return pluginapi.AuthLoginStartResponse{}, errors.New("构造设备码请求失败")
	}
	reqCtx, cancel := context.WithTimeout(ctx, oauthRequestTimeout)
	defer cancel()
	resp, err := do(reqCtx, pluginapi.HTTPRequest{
		Method:  http.MethodPost,
		URL:     oauthAccountOrigin(region) + "/oauth2/device/code",
		Headers: http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}},
		Body:    payload,
	})
	if err != nil {
		return pluginapi.AuthLoginStartResponse{}, errors.New("申请设备码失败：无法连接账号站")
	}
	if resp.StatusCode >= 400 {
		return pluginapi.AuthLoginStartResponse{}, fmt.Errorf("申请设备码失败（http %d）", resp.StatusCode)
	}
	var decoded oauthDeviceCodeResponse
	if err := json.Unmarshal(resp.Body, &decoded); err != nil {
		return pluginapi.AuthLoginStartResponse{}, errors.New("设备码响应格式无法解析")
	}
	if decoded.Error != "" {
		return pluginapi.AuthLoginStartResponse{}, fmt.Errorf("申请设备码被拒绝：%s", orDefaultStr(decoded.ErrorDescription, decoded.Error))
	}
	if strings.TrimSpace(decoded.DeviceCode) == "" || strings.TrimSpace(decoded.VerificationURI) == "" {
		return pluginapi.AuthLoginStartResponse{}, errors.New("设备码响应缺少必要字段")
	}

	interval := time.Duration(decoded.Interval) * time.Second
	if interval < oauthPollInterval {
		interval = oauthPollInterval
	}
	ttl := time.Duration(decoded.ExpiresIn) * time.Second
	if ttl <= 0 || ttl > oauthLoginTTL {
		ttl = oauthLoginTTL
	}

	state := randomState()
	oauthLoginSessions.mu.Lock()
	pruneExpiredLoginsLocked()
	oauthLoginSessions.sessions[state] = &oauthLoginSession{
		startedAt:    time.Now(),
		region:       region,
		deviceCode:   decoded.DeviceCode,
		codeVerifier: verifier,
		userCode:     decoded.UserCode,
		interval:     interval,
	}
	oauthLoginSessions.mu.Unlock()

	verificationURL := orDefaultStr(decoded.VerificationURIComplete, decoded.VerificationURI)
	return pluginapi.AuthLoginStartResponse{
		Provider:  ProviderID,
		URL:       verificationURL,
		State:     state,
		ExpiresAt: time.Now().Add(ttl).UTC(),
		Metadata: map[string]any{
			"logo":       pluginLogoURL,
			"user_code":  decoded.UserCode,
			"region":     regionName(region),
			"prompt":     "在打开的 MiniMax 授权页确认登录，完成后本窗口会自动继续。",
		},
	}, nil
}

// pollDeviceLogin 轮询一次登录结果。
// [参数] state：会话标识；do：宿主 HTTP 通道。
// [返回] 轮询响应；成功时带 Auth 记录，失败时带可读原因。
func (m *Manager) pollDeviceLogin(ctx context.Context, state string, do func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)) (pluginapi.AuthLoginPollResponse, error) {
	state = strings.TrimSpace(state)
	if state == "" {
		return pluginapi.AuthLoginPollResponse{}, errors.New("缺少登录会话标识")
	}
	oauthLoginSessions.mu.Lock()
	session, ok := oauthLoginSessions.sessions[state]
	if ok && time.Since(session.startedAt) > oauthLoginTTL {
		delete(oauthLoginSessions.sessions, state)
		ok = false
	}
	if !ok {
		oauthLoginSessions.mu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "登录会话已过期，请重新开始"}, nil
	}
	// 同一会话的并发轮询用最小间隔节流，避免打爆上游限流。
	if time.Since(session.lastPoll) < session.interval {
		region, userCode := session.region, session.userCode
		oauthLoginSessions.mu.Unlock()
		return pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: fmt.Sprintf("%s 授权中，授权码 %s", regionName(region), userCode),
		}, nil
	}
	session.lastPoll = time.Now()
	forcedError := session.failedMessage
	deviceCode, verifier, region := session.deviceCode, session.codeVerifier, session.region
	oauthLoginSessions.mu.Unlock()

	if forcedError != "" {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: forcedError}, nil
	}
	if do == nil {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "宿主 HTTP 通道不可用"}, nil
	}

	payload, err := json.Marshal(map[string]string{
		"client_id":     oauthClientID,
		"grant_type":    oauthDeviceGrantType,
		"device_code":   deviceCode,
		"code_verifier": verifier,
	})
	if err != nil {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "构造轮询请求失败"}, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, oauthRequestTimeout)
	defer cancel()
	resp, err := do(reqCtx, pluginapi.HTTPRequest{
		Method:  http.MethodPost,
		URL:     oauthAccountOrigin(region) + "/oauth2/token",
		Headers: http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}},
		Body:    payload,
	})
	if err != nil {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: "等待授权中"}, nil
	}
	var token oauthTokenResponse
	_ = json.Unmarshal(resp.Body, &token)
	switch {
	case token.AccessToken != "":
		return m.completeDeviceLogin(state, region, token), nil
	case token.Error == "authorization_pending", token.Error == "slow_down":
		if token.Error == "slow_down" {
			oauthLoginSessions.mu.Lock()
			if cur, ok := oauthLoginSessions.sessions[state]; ok {
				cur.interval += 2 * time.Second
			}
			oauthLoginSessions.mu.Unlock()
		}
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: "等待授权中"}, nil
	case token.Error == "expired_token":
		oauthLoginSessions.mu.Lock()
		delete(oauthLoginSessions.sessions, state)
		oauthLoginSessions.mu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "授权码已过期，请重新开始"}, nil
	case token.Error != "":
		oauthLoginSessions.mu.Lock()
		delete(oauthLoginSessions.sessions, state)
		oauthLoginSessions.mu.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: orDefaultStr(token.ErrorDescription, token.Error)}, nil
	case resp.StatusCode >= 400:
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: fmt.Sprintf("授权失败（http %d）", resp.StatusCode)}, nil
	}
	return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: "等待授权中"}, nil
}

// completeDeviceLogin 把 token 转成宿主账号记录并清理会话。
// [参数] state：会话标识；region：账号区域；token：上游返回的令牌。
// [返回] status=success 的轮询响应。
// 最近修改时间：2026-12-11 16:26:00；改动原因：登录成功同时记录续期基准时间。
func (m *Manager) completeDeviceLogin(state, region string, token oauthTokenResponse) pluginapi.AuthLoginPollResponse {
	oauthLoginSessions.mu.Lock()
	delete(oauthLoginSessions.sessions, state)
	oauthLoginSessions.mu.Unlock()

	now := time.Now().UTC()
	realUserID := sessionRealUserID(token.AccessToken)
	record := authRecord{
		Type:         ProviderID,
		ID:           oauthCredentialID(realUserID, token.AccessToken),
		Label:        oauthAccountLabel(region, realUserID),
		Region:       region,
		KeyType:      "oauth",
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresAt:    now.Add(time.Duration(token.ExpiresIn) * time.Second).Format(time.RFC3339),
		RefreshedAt:  now.Format(time.RFC3339),
		RealUserID:   realUserID,
	}
	name := record.ID + ".json"
	raw, err := json.Marshal(record)
	if err != nil {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "凭据序列化失败"}
	}
	if m.bridge != nil {
		// 宿主写凭据要排队等文件监听器就绪；registerRefreshTimeout(10s) 对
		// 这次交互式登录偏短，超时后会被误报成「保存登录凭据失败」。
		saveCtx, cancel := context.WithTimeout(m.workContext(), oauthSaveTimeout)
		defer cancel()
		if err := m.bridge.AuthSave(saveCtx, pluginapi.HostAuthSaveRequest{Name: name, JSON: raw}); err != nil {
			debugTrace("oauth save failed: %v", err)
			return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "保存登录凭据失败：" + sanitizeAuthSaveError(err)}
		}
	}
	return pluginapi.AuthLoginPollResponse{
		Status: pluginapi.AuthLoginStatusSuccess,
		Message: fmt.Sprintf("%s 账号已登录：%s", regionName(region), record.Label),
		Auth: pluginapi.AuthData{
			Provider:    ProviderID,
			ID:          record.ID,
			FileName:    name,
			Label:       record.Label,
			StorageJSON: raw,
			Attributes: map[string]string{
				"region":       region,
				"key_type":     "oauth",
				"access_token": token.AccessToken,
				"expires_at":   record.ExpiresAt,
			},
		},
	}
}

// sessionRealUserID 从 access token 里解析 realUserID（JWT 的 sub/uid 声明）。
// [参数] token：access token。
// [返回] 用户标识；无法解析时返回空串。
func sessionRealUserID(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	for _, key := range []string{"real_user_id", "user_id", "sub", "uid"} {
		if v, ok := claims[key]; ok {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

// oauthCredentialID 生成授权账号的稳定标识：优先用用户标识，退化为令牌摘要。
func oauthCredentialID(realUserID, token string) string {
	identity := strings.TrimSpace(realUserID)
	if identity == "" {
		identity = token
	}
	digest := sha256.Sum256([]byte("oauth:" + identity))
	return "minimax-oauth-" + base64.RawURLEncoding.EncodeToString(digest[:12])
}

// oauthAccountLabel 生成授权账号的展示名。
func oauthAccountLabel(region, realUserID string) string {
	suffix := "MiniMax Code"
	if region == config.RegionCN {
		suffix += " CN"
	}
	if uid := strings.TrimSpace(realUserID); uid != "" && len(uid) <= 12 {
		return suffix + " " + uid
	}
	return suffix
}

// pruneExpiredLoginsLocked 清理过期会话，调用方必须持有锁。
func pruneExpiredLoginsLocked() {
	for state, session := range oauthLoginSessions.sessions {
		if time.Since(session.startedAt) > oauthLoginTTL {
			delete(oauthLoginSessions.sessions, state)
		}
	}
}

// hostDoFunc 把宿主桥适配成简单的请求函数，供 OAuth 流程复用。
// [返回] 可直接调用的函数；宿主桥为空时返回 nil。
func (m *Manager) hostDoFunc() func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	if m.bridge == nil {
		return nil
	}
	return m.bridge.Do
}


// sanitizeAuthSaveError 把宿主返回的保存错误转成可读原因。
// 宿主错误文本可能回显凭据内容，因此只保留类别，不透传原文。
// [参数] err：AuthSave 返回的错误。
// [返回] 已脱敏的原因描述。
func sanitizeAuthSaveError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "timed out"):
		return "等待宿主写通道超时"
	case strings.Contains(msg, "still pending"):
		return "宿主写通道繁忙"
	case strings.Contains(msg, "unavailable"):
		return "宿主写通道不可用"
	case strings.Contains(msg, "undecodable") || strings.Contains(msg, "decode"):
		return "宿主响应无法解析"
	}
	return "宿主拒绝了该凭据"
}
