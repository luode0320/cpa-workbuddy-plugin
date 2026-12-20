package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// StoredAuth 是 loomy 凭据文件的类型化视图。
//
// 未知字段（note、priority、disabled 等宿主追加的键）在重写时保留，
// 不让一次签名落盘抹掉宿主自己的元数据。
type StoredAuth struct {
	Type         string `json:"type"`
	AuthProtocol string `json:"auth_protocol,omitempty"`
	Session      string `json:"session"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	DeviceID     string `json:"device_id,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	Note         string `json:"note,omitempty"`
	// Status 是账号状态标记：active / auth_invalid。
	Status string `json:"status,omitempty"`
}

// parseStored 解析一份 loomy 凭据正文。
//
// 接受的形态：完整的 JSON 对象（带 session），或裸 session 字符串。
//
// [参数] raw 凭据文件正文。
// [返回] *StoredAuth：类型化凭据；error 解析失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据解析。
func parseStored(raw []byte) (*StoredAuth, error) {
	var auth StoredAuth
	if err := json.Unmarshal(raw, &auth); err == nil && auth.Session != "" {
		if auth.Type != "" && !strings.EqualFold(auth.Type, providerName) {
			return nil, fmt.Errorf("not a loomy credential")
		}
		auth.Type = providerName
		return &auth, nil
	}
	s := strings.Trim(strings.TrimSpace(string(raw)), "\"")
	if len(s) >= 16 && len(s) <= 256 && !strings.ContainsAny(s, "{}\n :") {
		return &StoredAuth{Type: providerName, Session: s}, nil
	}
	return nil, fmt.Errorf("no session")
}

// mergeAuthDoc 把类型化字段写回原始文档，保留本插件不拥有的字段。
//
// [参数] original 原始凭据正文；auth 类型化凭据。
// [返回] []byte 合并后的 JSON 正文。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据合并。
func mergeAuthDoc(original []byte, auth *StoredAuth) []byte {
	doc := map[string]any{}
	_ = json.Unmarshal(original, &doc)
	if doc == nil {
		doc = map[string]any{}
	}
	typed, _ := json.Marshal(auth)
	var fields map[string]any
	_ = json.Unmarshal(typed, &fields)
	for k, v := range fields {
		doc[k] = v
	}
	doc["type"] = providerName
	out, _ := json.Marshal(doc)
	return out
}

// authLabel 返回账号在宿主与面板里的展示名。
//
// [参数] auth 类型化凭据。
// [返回] string 展示名。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 账号展示名。
func authLabel(auth *StoredAuth) string {
	if auth.UserID != "" {
		return "Loomy (" + maskID(auth.UserID) + ")"
	}
	return "Loomy"
}

// maskID 把账号标识脱敏成前 4 位加掩码。
//
// [参数] id 原始标识。
// [返回] string 脱敏后的标识。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增账号标识脱敏。
func maskID(id string) string {
	if len(id) <= 4 {
		return "****"
	}
	return id[:4] + "****"
}

// sessionDaysLeft 返回会话剩余天数与是否精确。
//
// [参数] auth 类型化凭据。
// [返回] float64 剩余天数（负数表示已过期）；bool 是否来自 expires_at。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 会话剩余天数计算。
func sessionDaysLeft(auth *StoredAuth) (float64, bool) {
	if auth.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, auth.ExpiresAt); err == nil {
			return time.Until(t).Hours() / 24, true
		}
	}
	return -1, false
}

// authTokenExpired 判断会话是否已到期。
//
// [参数] auth 类型化凭据。
// [返回] bool 是否已过期；无法解析 expires_at 时视为未过期。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 会话到期判断。
func authTokenExpired(auth *StoredAuth) bool {
	if auth == nil || auth.ExpiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, auth.ExpiresAt)
	if err != nil {
		return false
	}
	return time.Now().After(t)
}

// decodeJWTAuthTime 从 JWT 载荷里提取 auth_time 声明。
//
// 宿主的 CreatedAt 会被文件监听在每次重扫时重写，不能用来显示账号创建时间；
// auth_time 只在登录时盖章一次，是本地唯一可靠的创建时间来源。
// 签名刻意不校验：令牌是已信任的本地状态，宿主 RPC 也没有可验证的密钥材料。
//
// [参数] token 令牌字符串。
// [返回] time.Time 创建时间；bool 是否解析成功。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 JWT 创建时间提取。
func decodeJWTAuthTime(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		AuthTime int64 `json:"auth_time"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, false
	}
	if claims.AuthTime <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.AuthTime, 0).UTC(), true
}
