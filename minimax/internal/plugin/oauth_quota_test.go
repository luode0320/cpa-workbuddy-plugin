package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// oauthQuotaFixture 构造一个授权账号额度用例的宿主通道：
// 会员信息与剩余额度分别返回固定响应，并把请求 URL 与 X-Group-Id 记下来。
// [参数] t：测试上下文；captured：请求捕获结构。
// [返回] 已注册的 Manager。
func oauthQuotaFixture(t *testing.T, captured *oauthQuotaCapture) *Manager {
	t.Helper()
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		if json.Unmarshal(payload, &req) == nil {
			switch {
			case strings.Contains(req.URL, "/matrix/api/v1/commerce/get_membership_info"):
				captured.memberURL = req.URL
				captured.authorization = req.Headers.Get("Authorization")
				captured.signature = req.Headers.Get("x-signature")
				body := `{"data":{"has_token_plan":true,"op_group_id":"310001","token_plan_tier":"Build","op_credit_summary":{"total_remaining_amount":"1200"},"token_plan_expires_at":1767225600000}}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			case strings.Contains(req.URL, "/v1/api/openplatform/coding_plan/remains"):
				captured.remainsURL = req.URL
				captured.groupID = req.Headers.Get("X-Group-Id")
				body := `{"model_remains":[{"model_name":"MiniMax-M3.1","current_interval_remaining_percent":88,"current_weekly_remaining_percent":64}]}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			case strings.Contains(req.URL, "/minimax-cloud/api/v1/signin/status"):
				captured.signinURL = req.URL
				body := `{"base_resp":{"status_code":0,"status_msg":""},"data":{"claimable":true,"day_no":3,"points":400}}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			}
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusNotFound}), nil
	})
	m.cfg.Region = "cn"
	return m
}

// oauthQuotaCapture 记录授权账号额度用例里观察到的请求。
type oauthQuotaCapture struct {
	memberURL     string
	remainsURL    string
	signinURL     string
	authorization string
	signature     string
	groupID       string
}

// TestFetchOAuthQuotaUsesAccountSideEndpoints 校验授权账号的积分与额度走官方账号侧链路：
// 先取会员信息拿 op_group_id，再带 X-Group-Id 查 Token Plan 剩余额度。
func TestFetchOAuthQuotaUsesAccountSideEndpoints(t *testing.T) {
	captured := &oauthQuotaCapture{}
	m := oauthQuotaFixture(t, captured)

	snapshot, err := m.fetchOAuthQuota(context.Background(), authRecord{
		Type: ProviderID, Region: "cn", KeyType: "oauth", AccessToken: "token-abc", RealUserID: "42",
	})
	if err != nil {
		t.Fatalf("fetchOAuthQuota returned error: %v", err)
	}
	if want := "https://agent.minimaxi.com/matrix/api/v1/commerce/get_membership_info"; !strings.HasPrefix(captured.memberURL, want) {
		t.Fatalf("membership url = %q, want prefix %q", captured.memberURL, want)
	}
	if captured.authorization != "Bearer token-abc" {
		t.Fatalf("membership authorization = %q", captured.authorization)
	}
	if captured.signature == "" {
		t.Fatal("membership request must carry the official x-signature header")
	}
	if want := "https://www.minimaxi.com/v1/api/openplatform/coding_plan/remains?business=Agent&device_platform=desktop"; captured.remainsURL != want {
		t.Fatalf("remains url = %q, want %q", captured.remainsURL, want)
	}
	if captured.groupID != "310001" {
		t.Fatalf("remains X-Group-Id = %q, want 310001", captured.groupID)
	}
	if snapshot.Credit != "1200" {
		t.Fatalf("credit balance = %q, want 1200", snapshot.Credit)
	}
	if snapshot.Plan != "Build" {
		t.Fatalf("plan = %q, want Build", snapshot.Plan)
	}
	if snapshot.ExpiresAt == "" {
		t.Fatal("subscription expiry must be projected from token_plan_expires_at")
	}
	if len(snapshot.Groups) != 1 || len(snapshot.Groups[0].Buckets) != 2 {
		t.Fatalf("quota groups = %+v, want one group with two windows", snapshot.Groups)
	}
}

// TestProbeOAuthAccountUsesSigninStatus 校验授权账号的「检查授权」以签到状态接口为判据，
// 而不是按 API Key 发推理请求。
func TestProbeOAuthAccountUsesSigninStatus(t *testing.T) {
	captured := &oauthQuotaCapture{}
	m := oauthQuotaFixture(t, captured)

	result := m.probeOAuthAccount(authRecord{Type: ProviderID, Region: "cn", KeyType: "oauth", AccessToken: "token-abc"})
	if !result.OK {
		t.Fatalf("oauth account check failed: %+v", result)
	}
	if captured.signinURL == "" {
		t.Fatal("oauth account check must call the signin status endpoint")
	}
	if !strings.Contains(result.Message, "可签到") {
		t.Fatalf("check message = %q, want it to report the signin state", result.Message)
	}
}

// TestRefreshQuotaAcceptsOAuthRecordWithoutApiKey 校验带 access_token 的凭据
// 不会再被「凭据文件不可读」挡住，而是写入额度缓存。
func TestRefreshQuotaAcceptsOAuthRecordWithoutApiKey(t *testing.T) {
	captured := &oauthQuotaCapture{}
	m := oauthQuotaFixture(t, captured)

	dir := t.TempDir()
	path := filepath.Join(dir, "minimax-oauth-sample.json")
	raw, err := json.Marshal(authRecord{
		Type: ProviderID, ID: "minimax-oauth-sample", Label: "MiniMax Code CN",
		Region: "cn", KeyType: "oauth", AccessToken: "token-abc", RealUserID: "42",
	})
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}

	if err := m.refreshQuota(context.Background(), pluginapi.HostAuthFileEntry{AuthIndex: "idx-oauth", Name: "minimax-oauth-sample.json", Path: path}); err != nil {
		t.Fatalf("refreshQuota rejected an oauth record: %v", err)
	}
	panelCache.mu.Lock()
	snapshot := panelCache.quota["idx-oauth"]
	panelCache.mu.Unlock()
	if snapshot == nil || snapshot.Credit != "1200" {
		t.Fatalf("quota cache not filled for the oauth account: %+v", snapshot)
	}
}
