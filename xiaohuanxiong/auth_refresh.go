// auth_refresh.go 提供非 IAM 令牌刷新、200822 冲突重读重试、auth 标识与解析处理。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// refreshPath 是旧令牌刷新端点。
	refreshPath = "/api/web/auth/v1/refresh"
	// refreshRetryOnConflict 是遇到 200822 刷新冲突时重读磁盘最新凭据后的重试次数。
	refreshRetryOnConflict = 1
	// refreshBodyParam 是刷新请求体的参数名。
	refreshBodyParam = "refresh_token"
)

var (
	// errReloginRequired 表示 IAM 令牌或缺少刷新令牌，无法刷新，需要用户重新登录。
	errReloginRequired = errors.New("relogin required: token cannot be refreshed")
	// errRefreshConflict 表示刷新时遇到 200822 并发刷新冲突。
	errRefreshConflict = errors.New("refresh token conflict: 200822")
)

// identifierResponse 是 auth.identifier 的响应形态，补充可选的 user_id 字段。
type identifierResponse struct {
	// Identifier 是宿主使用的 provider 标识。
	Identifier string `json:"identifier"`
	// UserID 是从请求令牌解析出的账号标识，请求未带令牌时为空。
	UserID string `json:"user_id,omitempty"`
}

// handleAuthIdentifier 响应 auth.identifier：请求带令牌时从 JWT 取 user_id，空请求返回 provider 标识。
// [参数] raw：宿主请求 JSON，可含 access_token、accessToken 或 token 字段。
// [返回] []byte：identifierResponse 响应信封；error：序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 实现 auth.identifier 并从 JWT 取 user_id。
func handleAuthIdentifier(raw []byte) ([]byte, error) {
	var probe struct {
		AccessToken  string `json:"access_token"`
		AccessToken2 string `json:"accessToken"`
		Token        string `json:"token"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &probe)
	}
	resp := identifierResponse{Identifier: providerName}
	token := firstNonEmptyString(probe.AccessToken, probe.AccessToken2, probe.Token)
	if claims, err := parseJWTClaims(token); err == nil {
		resp.UserID = accountUIDFromClaims(claims)
	}
	return okEnvelope(resp)
}

// probeAuthDocType 读取待解析文档声明的 type 或 provider。
// [参数] raw：待解析文档 JSON 字节。
// [返回] string：小写化的类型声明，缺失时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 判断 auth.parse 文档是否属于本插件。
func probeAuthDocType(raw []byte) string {
	var probe struct {
		Type     string `json:"type"`
		Provider string `json:"provider"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ""
	}
	declared := strings.ToLower(strings.TrimSpace(probe.Type))
	if declared == "" {
		declared = strings.ToLower(strings.TrimSpace(probe.Provider))
	}
	return declared
}

// handleAuthParse 解析宿主提交的 auth 文档并回传完整 storedAuth 文档。
// [参数] raw：宿主 AuthParseRequest JSON。
// [返回] []byte：AuthParseResponse 响应信封；error：请求解析或合并失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 实现 auth.parse，合并 raw JSON 并写入 office_identity 与 expires_at。
func handleAuthParse(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	setAuthDir(req.Host.AuthDir)
	declared := probeAuthDocType(req.RawJSON)
	if declared != "" && declared != providerName {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if declared == "" {
		fileName := strings.ToLower(strings.TrimSpace(req.FileName))
		routed := strings.EqualFold(strings.TrimSpace(req.Provider), providerName)
		prefixed := strings.HasPrefix(fileName, authFilePrefix) || fileName == authFileName
		if !routed && !prefixed {
			return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
		}
	}
	sa, err := parseStoredAuth(req.RawJSON)
	if err != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if claims, errClaims := parseJWTClaims(sa.AccessToken); errClaims == nil && sa.ExpiresAt == 0 {
		sa.ExpiresAt = claims.Exp
	}
	storage, err := mergeAuthDoc(req.RawJSON, sa)
	if err != nil {
		return nil, err
	}
	authData := toAuthData(sa, storage)
	authData.Disabled = parseDisabledFromAuthDoc(req.RawJSON)
	authData.ID = ""
	if fileName := strings.TrimSpace(req.FileName); fileName != "" {
		authData.FileName = fileName
	}
	return okEnvelope(pluginapi.AuthParseResponse{
		Handled: true,
		Auth:    authData,
	})
}

// refreshAuthToken 刷新非 IAM 令牌；IAM 令牌或缺少 refresh_token 时直接返回 errReloginRequired 且不发网络请求。
// [参数] ctx：请求上下文；a：待刷新的凭据文档。
// [返回] *storedAuth：刷新后的凭据文档；error：需重登、200822 二次冲突或其他上游失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 实现 DEC-09 的 IAM 跳过刷新与 200822 重读磁盘重试一次。
func refreshAuthToken(ctx context.Context, a *storedAuth) (*storedAuth, error) {
	if a == nil || strings.TrimSpace(a.AccessToken) == "" {
		return nil, fmt.Errorf("refresh: missing access_token")
	}
	if isIamToken(a.AccessToken) {
		return nil, errReloginRequired
	}
	if strings.TrimSpace(a.RefreshToken) == "" {
		return nil, errReloginRequired
	}
	client := newUpstreamClient(0)
	working := *a
	normalizeStoredAuth(&working)
	usedRefresh := working.RefreshToken
	attempt := 0
	for {
		next, err := requestRefreshToken(ctx, client, &working, usedRefresh)
		if err == nil {
			return next, nil
		}
		if !errors.Is(err, errRefreshConflict) || attempt >= refreshRetryOnConflict {
			return nil, err
		}
		attempt++
		latest := reloadLatestAuth(&working)
		if latest != nil {
			working = *latest
			normalizeStoredAuth(&working)
		}
		usedRefresh = working.RefreshToken
	}
}

// requestRefreshToken 向 /api/web/auth/v1/refresh 发送一次刷新请求并解析新令牌。
// [参数] ctx：请求上下文；client：上游 HTTP 客户端；a：当前凭据文档；refreshToken：本次使用的刷新令牌。
// [返回] *storedAuth：刷新后的凭据文档；error：401 需重登、200822 冲突或其他上游错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 Refresh 的请求体、401 与 200822 语义。
func requestRefreshToken(ctx context.Context, client *http.Client, a *storedAuth, refreshToken string) (*storedAuth, error) {
	if a == nil {
		return nil, fmt.Errorf("refresh: nil auth")
	}
	body, err := json.Marshal(map[string]string{refreshBodyParam: refreshToken})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(upstreamBaseURL, "/")+refreshPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	applyRefreshHeaders(req, currentFingerprint(), a.DeviceID, a.OfficeIdentity)
	status, rawBody, err := doUpstreamJSON(ctx, client, req)
	if err != nil {
		return nil, fmt.Errorf("refresh request: %w", err)
	}
	env, err := decodeAuthEnvelope(rawBody)
	if err != nil {
		return nil, fmt.Errorf("refresh: bad response: %w", err)
	}
	if status == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: refresh unauthorized", errReloginRequired)
	}
	if env.Code == bizCodeRefreshConflict {
		return nil, errRefreshConflict
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		AccessToken2 string `json:"accessToken"`
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
		Refresh2     string `json:"refreshToken"`
		OfficeID     string `json:"office_identity"`
	}
	_ = json.Unmarshal(env.Data, &payload)
	token := firstNonEmptyString(payload.AccessToken, payload.AccessToken2, payload.Token)
	if status < 200 || status >= 300 || !env.ok() || token == "" {
		return nil, fmt.Errorf("refresh failed: status=%d code=%d msg=%s", status, env.Code, truncateAuthText(env.Msg, authMsgMaxRunes))
	}
	next := *a
	next.AccessToken = token
	if nextRefresh := firstNonEmptyString(payload.RefreshToken, payload.Refresh2); nextRefresh != "" {
		next.RefreshToken = nextRefresh
	}
	if officeID := strings.TrimSpace(payload.OfficeID); officeID != "" {
		next.OfficeIdentity = officeID
	}
	if claims, errClaims := parseJWTClaims(token); errClaims == nil {
		if claims.Exp > 0 {
			next.ExpiresAt = claims.Exp
		}
		if strings.TrimSpace(next.UserID) == "" {
			next.UserID = accountUIDFromClaims(claims)
		}
	}
	normalizeStoredAuth(&next)
	return &next, nil
}

// reloadLatestAuth 在 200822 冲突后重读磁盘上的最新凭据文档。
// [参数] a：当前凭据文档，优先使用其 FilePath，否则按当前 auth 目录与 user_id 推导路径。
// [返回] *storedAuth：磁盘最新凭据，读取失败或文档无效时返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 relay 的 200822 重读磁盘逻辑。
func reloadLatestAuth(a *storedAuth) *storedAuth {
	if a == nil {
		return nil
	}
	path := strings.TrimSpace(a.FilePath)
	if path == "" {
		dir := currentAuthDir()
		if dir == "" {
			return nil
		}
		path = filepath.Join(dir, authFileNameFor(a))
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	latest, err := loadAuthFile(path)
	if err != nil {
		return nil
	}
	return latest
}

// applyRefreshHeaders 写入刷新请求的请求头；只带 refresh_token，不携带旧 access 令牌。
// [参数] req：目标请求；fp：指纹结构；deviceID：设备标识；officeIdentity：办公身份。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-01 refreshHeaders 头集与团队号 X-Org-Code 规则。
func applyRefreshHeaders(req *http.Request, fp fingerprint, deviceID, officeIdentity string) {
	setBaseJSONHeaders(req, fp, deviceID)
	if req == nil {
		return
	}
	if isTeam(officeIdentity) {
		req.Header.Set(headerOrgCode, strings.TrimSpace(officeIdentity))
	}
}
