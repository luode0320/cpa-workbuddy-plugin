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

// TestKeepAliveOAuthRecordRefreshesThenClaims 验证保活会先续期到期令牌再签到领取；
// 判据防止用过期令牌签到或漏掉领取动作；无外部副作用。
func TestKeepAliveOAuthRecordRefreshesThenClaims(t *testing.T) {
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
	if fx.signinCalls != 1 {
		t.Fatalf("signin attempts = %d, want 1", fx.signinCalls)
	}
	if signinMethod != http.MethodPost {
		t.Fatalf("signin method = %q, want POST for claim", signinMethod)
	}
	if signinAuth != "Bearer fresh-token" {
		t.Fatalf("signin authorization = %q, want the refreshed token", signinAuth)
	}
}
