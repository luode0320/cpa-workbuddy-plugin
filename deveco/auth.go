package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// storedAuth 是一个 DevEco 凭据在磁盘上的形态。
type storedAuth struct {
	Auth    storedTokens  `json:"auth"`
	Account storedAccount `json:"account"`
	// Note 是宿主渲染的凭据备注。
	Note string `json:"note,omitempty"`
}

// storedTokens 保存一个账号的令牌组。
type storedTokens struct {
	// AccessToken 调用 MaaS 推理与模型清单用的实际令牌。
	AccessToken string `json:"accessToken"`
	// JWTToken 是换 access token 用的长期 JWT，续期时复用。
	JWTToken string `json:"jwtToken"`
	// ExpiresAt 是 access token 的过期时间戳（秒），取自 JWT 的 exp 声明。
	ExpiresAt int64 `json:"expiresAt"`
}

// storedAccount 保存账号身份信息。
type storedAccount struct {
	UID      string `json:"uid"`
	Name     string `json:"name,omitempty"`
	Nickname string `json:"nickname,omitempty"`
}

// parseStored 解析凭据 JSON，兼容嵌套与扁平两种形态。
//
// [参数] raw 凭据 JSON 原文。
// [返回] *storedAuth 解析结果；error 解析失败原因。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增 DevEco 凭据数据模型。
func parseStored(raw []byte) (*storedAuth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	var sa storedAuth
	if _, nested := probe["auth"]; nested {
		if err := json.Unmarshal(raw, &sa); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
	} else {
		var flat struct {
			AccessToken string `json:"accessToken"`
			JWTToken    string `json:"jwtToken"`
			ExpiresAt   int64  `json:"expiresAt"`
			UID         string `json:"uid"`
			UserID      string `json:"userId"`
			Name        string `json:"name"`
			Nickname    string `json:"nickname"`
			Note        string `json:"note"`
		}
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		sa = storedAuth{
			Auth: storedTokens{
				AccessToken: flat.AccessToken,
				JWTToken:    flat.JWTToken,
				ExpiresAt:   flat.ExpiresAt,
			},
			Account: storedAccount{
				UID:      firstNonEmpty(flat.UID, flat.UserID),
				Name:     flat.Name,
				Nickname: flat.Nickname,
			},
			Note: flat.Note,
		}
	}
	if strings.TrimSpace(sa.Auth.AccessToken) == "" {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	if strings.TrimSpace(sa.Account.UID) == "" {
		sa.Account.UID = deriveUID(sa.Auth.AccessToken)
	}
	if sa.Auth.ExpiresAt <= 0 {
		sa.Auth.ExpiresAt = jwtExpiry(sa.Auth.JWTToken)
	}
	return &sa, nil
}

// deriveUID 在凭据没有账号标识时合成稳定的身份值。
// 该值不带 authFilePrefix，toAuthData 拼文件名时只加一次。
func deriveUID(accessToken string) string {
	sum := sha256Hex(accessToken)
	if len(sum) > 16 {
		sum = sum[:16]
	}
	return "anon-" + sum
}

// displayName 返回管理中心展示用的账号名。
func (sa *storedAuth) displayName() string {
	if sa == nil {
		return ""
	}
	if v := strings.TrimSpace(sa.Account.Nickname); v != "" {
		return v
	}
	if v := strings.TrimSpace(sa.Account.Name); v != "" {
		return v
	}
	if v := strings.TrimSpace(sa.Account.UID); v != "" {
		return v
	}
	return "DevEco"
}

// needsRefresh 判断 access token 是否在 within 之内过期。
func (sa *storedAuth) needsRefresh(within time.Duration) bool {
	if sa == nil {
		return true
	}
	if sa.Auth.ExpiresAt <= 0 {
		return false
	}
	return time.Now().Add(within).Unix() >= sa.Auth.ExpiresAt
}

// jwtExpiry 解析 JWT 的 exp 声明，不做签名校验。
//
// 实测 jwtToken 载荷含 exp（约 30 天）与 userId；
// accessToken 本身不是 JWT，其有效期只能由 jwtToken 的 exp 代表。
func jwtExpiry(token string) int64 {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return 0
	}
	return claims.Exp
}
