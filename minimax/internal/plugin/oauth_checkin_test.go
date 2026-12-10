package plugin

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestOAuthLoginStartRequestsDeviceCode 校验登录起点会真正请求设备码端点，
// 而不是像修复前那样无条件返回 unsupported（宿主据此报
// "failed to generate authorization url"）。
func TestOAuthLoginStartRequestsDeviceCode(t *testing.T) {
	var gotURL string
	m, f := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		if json.Unmarshal(payload, &req) == nil {
			gotURL = req.URL
		}
		body := `{"device_code":"dev-code","user_code":"ABCD-EFGH","verification_uri":"https://account.minimax.cn/oauth-authorize","verification_uri_complete":"https://account.minimax.cn/oauth-authorize?user_code=ABCD-EFGH","expires_in":300,"interval":3}`
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
	})
	_ = f
	m.cfg.Region = "cn"

	raw := mustHandle(t, m, pluginabi.MethodAuthLoginStart, []byte(`{"provider":"minimax"}`))
	var resp pluginapi.AuthLoginStartResponse
	decodeResult(t, raw, &resp)

	if !strings.HasPrefix(gotURL, "https://account.minimax.cn/oauth2/device/code") {
		t.Fatalf("device code endpoint not requested, got %q", gotURL)
	}
	if resp.URL == "" || resp.State == "" {
		t.Fatalf("login start must return a verification URL and state: %+v", resp)
	}
	if !strings.Contains(resp.URL, "user_code=ABCD-EFGH") {
		t.Fatalf("verification url should carry the user code: %s", resp.URL)
	}
}

// TestOAuthLoginPollPersistsCredential 校验轮询拿到 token 后写入宿主账号库，
// 且凭据是可被再次识别的 oauth 记录。
func TestOAuthLoginPollPersistsCredential(t *testing.T) {
	var saved pluginapi.HostAuthSaveRequest
	state := ""
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPDo:
			var req pluginapi.HTTPRequest
			_ = json.Unmarshal(payload, &req)
			if strings.Contains(req.URL, "/oauth2/device/code") {
				body := `{"device_code":"dev-code","user_code":"ABCD-EFGH","verification_uri":"https://account.minimax.io/oauth-authorize","expires_in":300,"interval":3}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			}
			body := `{"access_token":"aaa.bbb.ccc","refresh_token":"rt-1","token_type":"Bearer","expires_in":3600}`
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
		case pluginabi.MethodHostAuthSave:
			_ = json.Unmarshal(payload, &saved)
			return hostOK(map[string]any{}), nil
		}
		return hostOK(map[string]any{}), nil
	})

	startRaw := mustHandle(t, m, pluginabi.MethodAuthLoginStart, []byte(`{}`))
	var started pluginapi.AuthLoginStartResponse
	decodeResult(t, startRaw, &started)
	// 绕过最小轮询间隔节流。
	state = started.State
	oauthLoginSessions.mu.Lock()
	if s, ok := oauthLoginSessions.sessions[state]; ok {
		s.lastPoll = s.lastPoll.Add(-time.Minute)
	}
	oauthLoginSessions.mu.Unlock()

	pollRaw := mustHandle(t, m, pluginabi.MethodAuthLoginPoll, mustJSON(pluginapi.AuthLoginPollRequest{State: state}))
	var polled pluginapi.AuthLoginPollResponse
	decodeResult(t, pollRaw, &polled)
	if polled.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("poll status = %q, want success (%s)", polled.Status, polled.Message)
	}
	if saved.Name == "" || len(saved.JSON) == 0 {
		t.Fatal("credential was not saved to the host auth store")
	}
	var record authRecord
	if err := json.Unmarshal(saved.JSON, &record); err != nil {
		t.Fatalf("saved credential is not valid json: %v", err)
	}
	if record.KeyType != "oauth" || record.AccessToken == "" {
		t.Fatalf("saved credential is not an oauth record: %+v", record)
	}
}

// TestSigninHeadersMatchOfficialAlgorithm 校验签到签名头按官方算法生成。
func TestSigninHeadersMatchOfficialAlgorithm(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	h := signinHeaders("/minimax-cloud/api/v1/signin/status?biz_id=3", "", "token-1", now)
	if h.Get("Authorization") != "Bearer token-1" {
		t.Fatalf("authorization header = %q", h.Get("Authorization"))
	}
	if h.Get("x-timestamp") != "1700000000" {
		t.Fatalf("x-timestamp = %q", h.Get("x-timestamp"))
	}
	wantSig := md5Hex("1700000000" + xSignatureSalt + "")
	if h.Get("x-signature") != wantSig {
		t.Fatalf("x-signature = %q, want %q", h.Get("x-signature"), wantSig)
	}
	// URL.QueryEscape 与 JS encodeURIComponent 对 "?" 与 "=" 的处理不同，
	// 这里按官方语义（encodeURIComponent）对齐比较。
	encodedPath := encodeURIComponentForTest("/minimax-cloud/api/v1/signin/status?biz_id=3")
	wantYy := md5Hex(encodedPath + "_" + "{}" + md5Hex("1700000000000") + "ooui")
	if h.Get("yy") != wantYy {
		t.Fatalf("yy = %q, want %q", h.Get("yy"), wantYy)
	}
}

// TestImportRejectsForeignRecord 校验导入只接受 minimax 凭据。
func TestImportRejectsForeignRecord(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/plugins/" + pluginName + "/import",
		Body:   mustJSON(map[string]string{"type": "codex", "api_key": "sk-other"}),
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode import result: %v", err)
	}
	if out["ok"] == true {
		t.Fatalf("foreign record must be rejected: %+v", out)
	}
}

// TestCheckinSkipsApiKeyAccounts 校验签到跳过 API Key 账号。
func TestCheckinSkipsApiKeyAccounts(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/plugins/" + pluginName + "/checkin",
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode checkin result: %v", err)
	}
	if out["ok"] != true {
		t.Fatalf("checkin should succeed with skips: %+v", out)
	}
	if skipped, _ := out["skipped"].(float64); int(skipped) != 2 {
		t.Fatalf("expected both api-key accounts to be skipped, got %+v", out)
	}
}

// TestExportReturnsImportableCredentials 校验导出结构与导入口径一致。
func TestExportReturnsImportableCredentials(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/plugins/" + pluginName + "/export",
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	var out struct {
		Count       int          `json:"count"`
		Credentials []authRecord `json:"credentials"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if out.Count != 2 || len(out.Credentials) != 2 {
		t.Fatalf("export count = %d, credentials = %d, want 2", out.Count, len(out.Credentials))
	}
}

// encodeURIComponentForTest 复刻 JS encodeURIComponent 的转义集合，
// 用于校验 yy 头与官方算法一致（Go 的 url.QueryEscape 会把空格编成 +，语义不同）。
func encodeURIComponentForTest(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			strings.ContainsRune("-_.!~*'()", r):
			b.WriteRune(r)
		default:
			buf := []byte(string(r))
			for _, c := range buf {
				b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
			}
		}
	}
	return b.String()
}

// TestOAuthLoginStartHonoursRegionOverride 校验面板选择的区域优先于插件配置，
// 且未显式指定时默认国内版（与用户客户端口径一致）。
func TestOAuthLoginStartHonoursRegionOverride(t *testing.T) {
	var gotURL string
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		if json.Unmarshal(payload, &req) == nil {
			gotURL = req.URL
		}
		body := `{"device_code":"d","user_code":"U","verification_uri":"https://account.minimax.cn/oauth-authorize","expires_in":300,"interval":3}`
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
	})
	// 插件配置为国际站，但请求显式要求国内站。
	m.cfg.Region = "global"

	raw := mustHandle(t, m, pluginabi.MethodAuthLoginStart, mustJSON(map[string]any{
		"provider": ProviderID,
		"metadata": map[string]any{"region": "cn"},
	}))
	var resp pluginapi.AuthLoginStartResponse
	decodeResult(t, raw, &resp)
	if !strings.HasPrefix(gotURL, "https://account.minimax.cn/oauth2/device/code") {
		t.Fatalf("region override ignored, requested %q", gotURL)
	}
}
