package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// sessionTTL 是 model-session 的默认有效期（14 天），上游不发 refresh token。
const sessionTTL = 14 * 24 * time.Hour

// workspaceSessionResponse 是 /api/workspace/auth/model-session 的响应体。
type workspaceSessionResponse struct {
	Success bool `json:"success"`
	Data    struct {
		UserID    string `json:"userId"`
		Session   string `json:"session"`
		ExpiresAt string `json:"expiresAt"`
		DeviceID  string `json:"deviceId"`
		BaseURL   string `json:"baseUrl"`
	} `json:"data"`
	Code    string `json:"code"`
	Error   string `json:"error"`
	Message string `json:"message"`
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
	expiresAt := strings.TrimSpace(parsed.Data.ExpiresAt)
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
