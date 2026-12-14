package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestKeepAliveOAuthRecordRefreshesToken 验证保活只做令牌续期、不再领取签到积分。
//
// 2026-12-14 语义变更：签到领取已移交每日零点对齐任务（runDailySigninTask），
// 保活任务只负责令牌续期。两者并存时保活会在任意时刻打一批签到请求，
// 与每日签到叠加制造上游限流（生产实测全池并发领取触发 23/50 个 429）。
//
// 判据：过期令牌被续期并写回；签到接口一次都不被调用。
// 无外部副作用。
func TestKeepAliveOAuthRecordRefreshesToken(t *testing.T) {
	var signinMethod, signinAuth string
	fx := &oauthRefreshFixture{
		tokenStatus: http.StatusOK,
		tokenBody:   `{"access_token":"fresh-token","expires_in":43200}`,
	}
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPDo:
			var req pluginapi.HTTPRequest
			if json.Unmarshal(payload, &req) != nil {
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusNotFound}), nil
			}
			switch {
			case strings.Contains(req.URL, "/oauth2/token"):
				fx.tokenCalls++
				return hostOK(pluginapi.HTTPResponse{StatusCode: fx.tokenStatus, Body: []byte(fx.tokenBody)}), nil
			case strings.Contains(req.URL, "/minimax-cloud/api/v1/signin/"):
				fx.signinCalls++
				signinMethod = req.Method
				signinAuth = req.Headers.Get("Authorization")
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"base_resp":{"status_code":0},"data":{"claimable":true,"points":400}}`)}), nil
			}
		case pluginabi.MethodHostAuthSave:
			var saved pluginapi.HostAuthSaveRequest
			_ = json.Unmarshal(payload, &saved)
			fx.saved = append(fx.saved, saved)
			return hostOK(map[string]any{}), nil
		}
		return hostOK(map[string]any{}), nil
	})
	m.cfg.Region = "cn"
	record := oauthRefreshRecord("minimax-oauth-keepalive", "old-token", "rt-1")
	record.ExpiresAt = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)

	refreshed, err := m.keepAliveOAuthRecord(context.Background(), record)
	if err != nil {
		t.Fatalf("keepAliveOAuthRecord returned error: %v", err)
	}
	if refreshed.AccessToken != "fresh-token" {
		t.Fatalf("returned access token = %q, want the refreshed token", refreshed.AccessToken)
	}
	if fx.tokenCalls != 1 {
		t.Fatalf("refresh attempts = %d, want 1 for expired token", fx.tokenCalls)
	}
	// 1. 保活不再领取签到：签到接口一次都不该被打到。
	if fx.signinCalls != 0 {
		t.Fatalf("signin attempts = %d, want 0 because claiming moved to the daily signin task", fx.signinCalls)
	}
	if signinMethod != "" || signinAuth != "" {
		t.Fatalf("signin request leaked from keepalive: method=%q auth=%q", signinMethod, signinAuth)
	}
}
