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

// oauthRefreshFixture 记录一次续期用例里观察到的请求与写回。
type oauthRefreshFixture struct {
	signinStatuses []int
	tokenStatus    int
	tokenBody      string
	signinCalls    int
	tokenCalls     int
	lastSigninAuth string
	saved          []pluginapi.HostAuthSaveRequest
}

// oauthRefreshManager 构造按固定响应回放的宿主通道。
// [参数] t：测试上下文；fx：响应与捕获结构。
// [返回] 区域固定为 cn 的 Manager。
func oauthRefreshManager(t *testing.T, fx *oauthRefreshFixture) *Manager {
	t.Helper()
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
				fx.lastSigninAuth = req.Headers.Get("Authorization")
				status := http.StatusOK
				if fx.signinCalls <= len(fx.signinStatuses) {
					status = fx.signinStatuses[fx.signinCalls-1]
				}
				if status != http.StatusOK {
					return hostOK(pluginapi.HTTPResponse{StatusCode: status}), nil
				}
				body := `{"base_resp":{"status_code":0},"data":{"claimable":true,"day_no":3,"points":400}}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			}
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusNotFound}), nil
		case pluginabi.MethodHostAuthSave:
			var saved pluginapi.HostAuthSaveRequest
			_ = json.Unmarshal(payload, &saved)
			fx.saved = append(fx.saved, saved)
			return hostOK(map[string]any{}), nil
		}
		return hostOK(map[string]any{}), nil
	})
	m.cfg.Region = "cn"
	return m
}

// oauthRefreshRecord 构造一条处于可用期的授权账号凭据。
// [参数] id：凭据标识；accessToken：当前令牌；refreshToken：续期令牌。
// [返回] 到期时间与续期基准都在一小时内刷新的记录。
func oauthRefreshRecord(id, accessToken, refreshToken string) authRecord {
	now := time.Now().UTC()
	return authRecord{
		Type: ProviderID, ID: id, Region: "cn", KeyType: "oauth",
		AccessToken: accessToken, RefreshToken: refreshToken,
		ExpiresAt:   now.Add(2 * time.Hour).Format(time.RFC3339),
		RefreshedAt: now.Add(-time.Hour).Format(time.RFC3339),
	}
}

// TestOAuthRefreshWritesBackAndRetriesOnce 验证签到被 401 拒绝后会续期一次、
// 写回新凭据并用新令牌重试同一请求；判据防止续期成功却不落盘或重复重试；无外部副作用。
func TestOAuthRefreshWritesBackAndRetriesOnce(t *testing.T) {
	fx := &oauthRefreshFixture{
		signinStatuses: []int{http.StatusUnauthorized, http.StatusOK},
		tokenStatus:    http.StatusOK,
		tokenBody:      `{"access_token":"new-token","refresh_token":"rt-2","token_type":"Bearer","expires_in":3600}`,
	}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-ok", "old-token", "rt-1")

	panel, err := m.fetchSignin(context.Background(), record, false)
	if err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if !panel.Claimable || panel.Points != 400 {
		t.Fatalf("signin panel = %+v, want claimable with 400 points", panel)
	}
	if fx.tokenCalls != 1 || fx.signinCalls != 2 {
		t.Fatalf("calls token=%d signin=%d, want 1 refresh and 2 signin attempts", fx.tokenCalls, fx.signinCalls)
	}
	if fx.lastSigninAuth != "Bearer new-token" {
		t.Fatalf("retry authorization = %q, want the refreshed token", fx.lastSigninAuth)
	}
	if len(fx.saved) != 1 {
		t.Fatalf("saved credentials = %d, want 1 write-back", len(fx.saved))
	}
	if want := record.ID + ".json"; fx.saved[0].Name != want {
		t.Fatalf("saved name = %q, want %q", fx.saved[0].Name, want)
	}
	var saved authRecord
	if err := json.Unmarshal(fx.saved[0].JSON, &saved); err != nil {
		t.Fatalf("saved credential is not valid json: %v", err)
	}
	if saved.AccessToken != "new-token" || saved.RefreshToken != "rt-2" {
		t.Fatalf("saved token fields were not refreshed: access=%t refresh=%t", saved.AccessToken == "new-token", saved.RefreshToken == "rt-2")
	}
	if saved.ExpiresAt == record.ExpiresAt {
		t.Fatalf("saved expires_at = %q, want it recomputed from expires_in", saved.ExpiresAt)
	}
	if saved.RefreshedAt == "" {
		t.Fatal("saved credential must record the refresh baseline")
	}
}

// TestOAuthRefreshFailureKeepsExpiredMessage 验证续期被拒时保留原文案且只尝试一次；
// 判据防止续期失败后仍重试上游或泄露上游错误细节；无外部副作用。
func TestOAuthRefreshFailureKeepsExpiredMessage(t *testing.T) {
	fx := &oauthRefreshFixture{
		signinStatuses: []int{http.StatusUnauthorized},
		tokenStatus:    http.StatusBadRequest,
		tokenBody:      `{"error":"invalid_grant","error_description":"refresh token revoked"}`,
	}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-fail", "old-token", "rt-bad")

	_, err := m.fetchSignin(context.Background(), record, false)
	if err == nil || err.Error() != "登录已过期，请重新授权" {
		t.Fatalf("error = %v, want the expired-authorization message", err)
	}
	if fx.tokenCalls != 1 {
		t.Fatalf("refresh attempts = %d, want exactly 1", fx.tokenCalls)
	}
	if fx.signinCalls != 1 {
		t.Fatalf("signin attempts = %d, want 1 (no retry after a failed refresh)", fx.signinCalls)
	}
	if len(fx.saved) != 0 {
		t.Fatalf("saved credentials = %d, want none when refresh fails", len(fx.saved))
	}
}

// TestOAuthRefreshSkippedWithoutRefreshToken 验证缺少 refresh_token 时不发起续期；
// 判据防止对不可续期凭据空打令牌端点；无外部副作用。
func TestOAuthRefreshSkippedWithoutRefreshToken(t *testing.T) {
	fx := &oauthRefreshFixture{signinStatuses: []int{http.StatusUnauthorized}}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-missing", "old-token", "")

	_, err := m.fetchSignin(context.Background(), record, false)
	if err == nil || err.Error() != "登录已过期，请重新授权" {
		t.Fatalf("error = %v, want the expired-authorization message", err)
	}
	if fx.tokenCalls != 0 {
		t.Fatalf("refresh attempts = %d, want none without a refresh_token", fx.tokenCalls)
	}
	if fx.signinCalls != 1 {
		t.Fatalf("signin attempts = %d, want 1", fx.signinCalls)
	}
}

// TestOAuthRefreshBeforeExpiry 验证令牌进入到期前窗口时会先续期再发请求；
// 判据防止等到 401 才续期；无外部副作用。
func TestOAuthRefreshBeforeExpiry(t *testing.T) {
	fx := &oauthRefreshFixture{
		signinStatuses: []int{http.StatusOK},
		tokenStatus:    http.StatusOK,
		tokenBody:      `{"access_token":"fresh-token","refresh_token":"rt-3","expires_in":3600}`,
	}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-skew", "old-token", "rt-1")
	record.ExpiresAt = time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339)

	if _, err := m.fetchSignin(context.Background(), record, false); err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if fx.tokenCalls != 1 {
		t.Fatalf("refresh attempts = %d, want 1 before expiry", fx.tokenCalls)
	}
	if fx.lastSigninAuth != "Bearer fresh-token" {
		t.Fatalf("signin authorization = %q, want the pre-refreshed token", fx.lastSigninAuth)
	}
}

// TestOAuthRefreshDailyBaseline 验证距上次续期满 24 小时会主动续期一次；
// 判据防止长期持有的令牌从不续期；无外部副作用。
func TestOAuthRefreshDailyBaseline(t *testing.T) {
	fx := &oauthRefreshFixture{
		signinStatuses: []int{http.StatusOK},
		tokenStatus:    http.StatusOK,
		tokenBody:      `{"access_token":"daily-token","expires_in":3600}`,
	}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-daily", "old-token", "rt-1")
	record.ExpiresAt = time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	record.RefreshedAt = time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)

	if _, err := m.fetchSignin(context.Background(), record, false); err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if fx.tokenCalls != 1 {
		t.Fatalf("refresh attempts = %d, want the daily refresh", fx.tokenCalls)
	}
	if len(fx.saved) != 1 {
		t.Fatalf("saved credentials = %d, want the daily refresh written back", len(fx.saved))
	}
}

// TestOAuthRefreshEightHourBaseline 验证距上次续期满 8 小时即主动续期；
// 判据防止保底周期改小后仍按 24 小时才续期导致令牌过期；无外部副作用。
func TestOAuthRefreshEightHourBaseline(t *testing.T) {
	fx := &oauthRefreshFixture{
		signinStatuses: []int{http.StatusOK},
		tokenStatus:    http.StatusOK,
		tokenBody:      `{"access_token":"eight-hour-token","expires_in":43200}`,
	}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-8h", "old-token", "rt-1")
	record.ExpiresAt = time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	record.RefreshedAt = time.Now().UTC().Add(-9 * time.Hour).Format(time.RFC3339)

	if _, err := m.fetchSignin(context.Background(), record, false); err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if fx.tokenCalls != 1 {
		t.Fatalf("refresh attempts = %d, want the 8-hour refresh", fx.tokenCalls)
	}
}

// TestOAuthRefreshSkippedWhenFresh 验证未到续期条件时不做多余请求；
// 判据防止每次面板操作都换令牌；无外部副作用。
func TestOAuthRefreshSkippedWhenFresh(t *testing.T) {
	fx := &oauthRefreshFixture{signinStatuses: []int{http.StatusOK}}
	m := oauthRefreshManager(t, fx)
	record := oauthRefreshRecord("minimax-oauth-refresh-fresh", "old-token", "rt-1")

	if _, err := m.fetchSignin(context.Background(), record, false); err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if fx.tokenCalls != 0 {
		t.Fatalf("refresh attempts = %d, want none while the token is fresh", fx.tokenCalls)
	}
	if fx.lastSigninAuth != "Bearer old-token" {
		t.Fatalf("signin authorization = %q, want the existing token", fx.lastSigninAuth)
	}
}

