package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// tempTokenPath 是 tempToken 换 jwtToken 的端点。
const tempTokenPath = "/authrouter/auth/api/temptoken/check"

// jwtTokenPath 是 jwtToken 换 accessToken 与用户信息的端点。
const jwtTokenPath = "/authrouter/auth/api/jwToken/check"

// userInfoPayload 是 jwToken/check 响应里的用户信息。
//
// 实测（2026-12-13 真实账号）：身份标识字段是 userId，响应里没有 uid；
// realName 与 corpUser 是布尔值而不是姓名文本。
type userInfoPayload struct {
	AccessToken  string `json:"accessToken"`
	Name         string `json:"name"`
	NickName     string `json:"nickName"`
	RealName     bool   `json:"realName"`
	NationalCode string `json:"nationalCode"`
	UserID       string `json:"userId"`
}

// exchangeTempToken 用 tempToken 换 jwtToken。
//
// [参数] ctx 上下文；tempToken 华为门户下发的中间票据。
// [返回] string：jwtToken；error 失败原因。
// 最近修改时间：2026-12-15 00:10:00；改动原因：票据被拒（空体）与非 JWT 响应给出可定位原因。
//
// tempToken 会被服务端拼上 "&xxx" 后缀，只取第一段。
// 响应体本身就是 JWT 文本，不是 JSON。
// 华为对无效/非本中国站签发的票据返回 200 空体，需要和网络错误区分开。
func (c *client) exchangeTempToken(ctx context.Context, tempToken string) (string, error) {
	actual := strings.Split(strings.TrimSpace(tempToken), "&")[0]
	if actual == "" {
		return "", fmt.Errorf("tempToken is empty")
	}
	query := url.Values{}
	query.Set("tempToken", actual)
	query.Set("site", "CN")
	query.Set("version", "1.0.0")
	query.Set("appid", currentConfig().appID())
	raw, err := c.doJSON(ctx, jsonRequest{
		Method: http.MethodGet,
		URL:    c.baseURL + tempTokenPath + "?" + query.Encode(),
	})
	if err != nil {
		return "", err
	}
	jwt := strings.TrimSpace(string(raw))
	if jwt == "" {
		return "", fmt.Errorf("temptoken/check returned empty body: 票据无效、已被使用，或不是中国站签发的（例如 sg 国际站页面取得的票据），请在 cn.devecostudio.huawei.com 重新取票")
	}
	if strings.Count(jwt, ".") != 2 {
		return "", fmt.Errorf("temptoken/check returned a non-jwt payload (len=%d)", len(jwt))
	}
	return jwt, nil
}

// exchangeJWTToken 用 jwtToken 换 accessToken 与用户信息。
//
// [参数] ctx 上下文；jwtToken 长期 JWT；renew 是否为续期语义。
// [返回] *storedAuth 令牌与账号；error 失败原因。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增 DevEco 令牌换取链路。
//
// refresh 头区分两种语义：首次取用户信息必须用 false，
// true 是续期语义，用错会拿到不完整的响应。
//
// 实测续期确实返回新的 accessToken（与上一次指纹不同），
// 但 userInfo 里只有 userId 没有 uid，身份字段以 userId 为准。
func (c *client) exchangeJWTToken(ctx context.Context, jwtToken string, renew bool) (*storedAuth, error) {
	refresh := "false"
	if renew {
		refresh = "true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+jwtTokenPath, nil)
	if err != nil {
		return nil, err
	}
	c.baseHeaders(req)
	req.Header.Set("refresh", refresh)
	req.Header.Set("jwtToken", jwtToken)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := readLimited(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, &upstreamStatusError{Status: resp.StatusCode, Body: truncate(string(raw), 200)}
	}
	var payload struct {
		UserInfo userInfoPayload `json:"userInfo"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("jwToken/check parse: %w", err)
	}
	if strings.TrimSpace(payload.UserInfo.AccessToken) == "" {
		return nil, fmt.Errorf("jwToken/check returned no accessToken")
	}
	tokens := storedTokens{
		AccessToken: payload.UserInfo.AccessToken,
		JWTToken:    jwtToken,
		ExpiresAt:   jwtExpiry(jwtToken),
	}
	account := storedAccount{
		UID:      strings.TrimSpace(payload.UserInfo.UserID),
		Name:     payload.UserInfo.Name,
		Nickname: payload.UserInfo.NickName,
	}
	if account.UID == "" {
		account.UID = deriveUID(tokens.AccessToken)
	}
	return &storedAuth{Auth: tokens, Account: account}, nil
}

// exchangeCredentials 走完 tempToken → jwtToken → accessToken 三段换取。
//
// [参数] ctx 上下文；tempToken 华为门户下发的中间票据。
// [返回] *storedAuth 凭据；error 失败原因。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增 DevEco 令牌换取链路。
func (c *client) exchangeCredentials(ctx context.Context, tempToken string) (*storedAuth, error) {
	jwtToken, err := c.exchangeTempToken(ctx, tempToken)
	if err != nil {
		return nil, err
	}
	return c.exchangeJWTToken(ctx, jwtToken, false)
}

// refreshCredential 用已存的 jwtToken 续期 accessToken。
//
// [参数] ctx 上下文；sa 待续期的凭据。
// [返回] error 失败原因。
// 最近修改时间：2026-12-14 04:20:00；改动原因：续期成功后记录 refreshed_at，供主动续期判定记账。
//
// 续期走 refresh=true 语义。失败时保留原凭据不动，
// 绝不用空值覆盖已有的可用令牌。
//
// 只有换票成功才写 refreshedAt：失败时若照写，会把「上次成功续期时刻」
// 推到实际没成功的时刻，主动续期判定就永远不会再次触发。
func (c *client) refreshCredential(ctx context.Context, sa *storedAuth) error {
	if sa == nil {
		return fmt.Errorf("no credential")
	}
	if strings.TrimSpace(sa.Auth.JWTToken) == "" {
		return fmt.Errorf("credential has no jwtToken")
	}
	next, err := c.exchangeJWTToken(ctx, sa.Auth.JWTToken, true)
	if err != nil {
		return err
	}
	sa.Auth.AccessToken = next.Auth.AccessToken
	sa.Auth.ExpiresAt = next.Auth.ExpiresAt
	if next.Account.UID != "" {
		sa.Account.UID = next.Account.UID
	}
	sa.RefreshedAt = time.Now().Unix()
	return nil
}
