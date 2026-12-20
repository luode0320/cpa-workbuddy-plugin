package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// sessionTTL 是 model-session 的默认有效期（14 天），上游不发 refresh token。
const sessionTTL = 14 * 24 * time.Hour

// workspaceSessionResponse 是 /api/workspace/auth/model-session 的响应体。
//
// ExpiresAt 用 flexString 承接：上游真实返回是毫秒时间戳数字（如
// 1798962717796），历史实现按 string 声明会让 json.Unmarshal 直接报
// "cannot unmarshal number into ... of type string"，换票永远失败
// （2026-12-20 实测确认）；但测试与旧版本又要兼容 RFC3339 字符串，
// 因此用 flexString 同时接受数字与字符串。
type workspaceSessionResponse struct {
	Success bool `json:"success"`
	Data    struct {
		UserID    string     `json:"userId"`
		Session   string     `json:"session"`
		ExpiresAt flexString `json:"expiresAt"`
		DeviceID  string     `json:"deviceId"`
		BaseURL   string     `json:"baseUrl"`
	} `json:"data"`
	Code    string `json:"code"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

// flexString 是同时接受 JSON 数字与字符串的文本类型。
//
// 上游 expiresAt 是毫秒数字，旧测试与旧响应是 RFC3339 字符串；两者都要能
// 正常 Unmarshal，因此把原始 JSON 字节直接收下来，再由 normalizeExpiresAt 归一。
type flexString string

// UnmarshalJSON 接受 JSON 字符串或数字，统一存为文本。
//
// [参数] data 原始 JSON 字节。
// [返回] error 仅真实类型不支持（对象/数组）时返回。
// 最近修改时间：2026-12-21 00:30:00；改动原因：兼容 expiresAt 数字与字符串两种形态。
func (f *flexString) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		*f = ""
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(raw)
	return nil
}

// normalizeExpiresAt 把上游返回的 expiresAt 归一成 RFC3339 文本。
//
// 上游真实返回是毫秒时间戳数字（如 1798962717796）；历史实现按 string 声明，
// 导致 json.Unmarshal 直接失败。这里同时兼容数字时间戳与 RFC3339 字符串：
// 纯数字且大于 0 的按毫秒转 RFC3339；其余原样返回（空串交给调用方走默认 TTL）。
//
// [参数] raw expiresAt 原始文本。
// [返回] string RFC3339 文本；无法识别时返回原始文本。
// 最近修改时间：2026-12-20 23:55:00；改动原因：修复 expiresAt 数字解析导致换票必败。
func normalizeExpiresAt(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		return time.UnixMilli(ms).UTC().Format(time.RFC3339)
	}
	return raw
}

// sessionExchange 用 workspace cookie 换 model-session。
//
// [参数] accountBase 工作区账号服务基址；cookie 请求头携带的 cookie 串；client HTTP 客户端。
// [返回] *StoredAuth 换到的凭据；error 换票失败原因。
// 最近修改时间：2026-12-20 21:40:00；改动原因：新增 Loomy cookie 换票。
func sessionExchange(accountBase, cookie string, client *http.Client) (*StoredAuth, error) {
	base := strings.TrimRight(strings.TrimSpace(accountBase), "/")
	if base == "" {
		base = defaultAccountBase
	}
	if strings.TrimSpace(cookie) == "" {
		return nil, fmt.Errorf("empty workspace cookie")
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequest(http.MethodPost, base+"/api/workspace/auth/model-session", bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model-session status %d", resp.StatusCode)
	}
	var parsed workspaceSessionResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode model-session: %w", err)
	}
	if !parsed.Success {
		msg := parsed.Error
		if msg == "" {
			msg = parsed.Message
		}
		if msg == "" {
			msg = parsed.Code
		}
		return nil, fmt.Errorf("model-session failed: %s", msg)
	}
	session := strings.TrimSpace(parsed.Data.Session)
	if session == "" || len(session) > 16384 || strings.ContainsAny(session, "\r\n\x00") {
		return nil, fmt.Errorf("model-session returned invalid session")
	}
	expiresAt := normalizeExpiresAt(string(parsed.Data.ExpiresAt))
	if expiresAt == "" {
		expiresAt = time.Now().UTC().Add(sessionTTL).Format(time.RFC3339)
	}
	return &StoredAuth{
		Type:         providerName,
		AuthProtocol: "workspace",
		Session:      session,
		UserID:       strings.TrimSpace(parsed.Data.UserID),
		DeviceID:     strings.TrimSpace(parsed.Data.DeviceID),
		ExpiresAt:    expiresAt,
		CreatedAt:    timeNowRFC3339(),
		Status:       "active",
	}, nil
}
