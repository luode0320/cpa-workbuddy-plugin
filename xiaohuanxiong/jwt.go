// jwt.go 提供上游 JWT 声明解析、签发者判定与过期判定辅助。
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// errInvalidJWT 表示令牌分段缺失或载荷无法解码。
var errInvalidJWT = errors.New("invalid jwt token")

// jwtClaims 是从上游 JWT 载荷中解析出的声明集合。
type jwtClaims struct {
	// Sub 是主体标识。
	Sub string `json:"sub"`
	// UID 是用户标识。
	UID string `json:"uid"`
	// ID 是兼容字段中的标识。
	ID string `json:"id"`
	// Iss 是签发者。
	Iss string `json:"iss"`
	// SID 是会话标识。
	SID string `json:"sid"`
	// Aud 是受众，字符串或数组均可。
	Aud any `json:"aud"`
	// Exp 是过期时间（Unix 秒）。
	Exp int64 `json:"exp"`
	// Iat 是签发时间（Unix 秒）。
	Iat int64 `json:"iat"`
}

// decodeJWTSegment 使用 base64url 解码 JWT 分段，RawURLEncoding 失败时回退 URLEncoding。
// [参数] segment：JWT 的分段字符串。
// [返回] []byte：解码后的字节；error：两种编码均失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-02 对齐 EXT-01 的 JWT 分段解码回退行为。
func decodeJWTSegment(segment string) ([]byte, error) {
	if data, err := base64.RawURLEncoding.DecodeString(segment); err == nil {
		return data, nil
	}
	if data, err := base64.URLEncoding.DecodeString(segment); err == nil {
		return data, nil
	}
	return nil, errInvalidJWT
}

// parseJWTClaims 解析 JWT 载荷段并返回声明；缺少分段或解码失败时返回错误。
// [参数] token：JWT 字符串（可带 Bearer 前缀）。
// [返回] *jwtClaims：解析后的声明；error：令牌非法时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现 JWT iss、aud、exp 与 iat 解析。
func parseJWTClaims(token string) (*jwtClaims, error) {
	trimmed := strings.TrimSpace(token)
	trimmed = strings.TrimPrefix(trimmed, "Bearer ")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return nil, errInvalidJWT
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 || parts[1] == "" {
		return nil, errInvalidJWT
	}
	payload, err := decodeJWTSegment(parts[1])
	if err != nil {
		return nil, err
	}
	var claims jwtClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return &claims, nil
}

// jwtIssuer 返回 JWT 声明中的签发者（去除首尾空白）。
// [参数] claims：JWT 声明。
// [返回] string：签发者字符串，声明为空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供签发者读取入口。
func jwtIssuer(claims *jwtClaims) string {
	if claims == nil {
		return ""
	}
	return strings.TrimSpace(claims.Iss)
}

// isIamToken 判断令牌签发者是否以 /iam 结尾（IAM 令牌无法用 refresh_token 刷新）。
// [参数] token：JWT 字符串。
// [返回] bool：签发者以 /iam 结尾时为 true，解析失败或其他签发者为 false。
// 最近修改时间：2026-12-21；改动原因：TASK-02 对齐方案 DEC-09 的 IAM 令牌判定。
func isIamToken(token string) bool {
	claims, err := parseJWTClaims(token)
	if err != nil {
		return false
	}
	return strings.HasSuffix(jwtIssuer(claims), "/iam")
}

// tokenExpired 判断令牌在给定时间加时钟偏移后是否已过期；Exp 不大于 0 时视为不过期。
// [参数] claims：JWT 声明；now：当前时间；skew：提前量（正值表示提前判定过期）。
// [返回] bool：声明为空或已过期时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供令牌过期判定。
func tokenExpired(claims *jwtClaims, now time.Time, skew time.Duration) bool {
	if claims == nil {
		return true
	}
	if claims.Exp <= 0 {
		return false
	}
	return now.Add(skew).Unix() >= claims.Exp
}
