package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖登录授权账号（没有 API Key、只有 access_token）的推理路径：
// 凭据只能从宿主下发的 StorageJSON 里取，端点固定在账号网关的 mavis 路径。

const (
	oauthTestToken   = "oauth-access-token-for-test"
	oauthTestRefresh = "oauth-refresh-token-for-test"
	oauthClaudeBody  = `{"id":"msg_1","model":"MiniMax-M3.1-Flash","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`
)

// oauthStorage 构造宿主下发的凭据原文（凭据文件形状）。
func oauthStorage(token, region string) []byte {
	raw, _ := json.Marshal(authRecord{
		Type: ProviderID, ID: "minimax-oauth-test", Label: "MiniMax Code",
		KeyType: "oauth", Region: region, AccessToken: token, RefreshToken: oauthTestRefresh,
		ExpiresAt: "2099-01-01T00:00:00Z",
	})
	return raw
}

// oauthExecReq 构造一个只有凭据原文、没有 api_key 属性的执行请求。
func oauthExecReq(model, format, body string, stream bool, storage []byte) []byte {
	req := executorRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		AuthProvider: ProviderID, AuthID: "minimax-oauth-test", AuthAttributes: map[string]string{"region": "cn", "key_type": "oauth"},
		Model: model, SourceFormat: format, Payload: []byte(body), Stream: stream, StorageJSON: storage,
	}, StreamID: "down-oauth"}
	return mustJSON(req)
}

// newOAuthManager 注册一个 keyless 插件（生产现场即为此状态），目录交给 respond。
func newOAuthManager(t *testing.T, respond func(hostHTTPReq) pluginapi.HTTPResponse) (*Manager, *fakeCaller) {
	t.Helper()
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var wire hostHTTPReq
		_ = json.Unmarshal(payload, &wire)
		return hostOK(respond(wire)), nil
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	if env := decodeEnv(t, mustHandle(t, m, "plugin.register", lifecycleRequestBody("api-keys: []") )); !env.OK {
		t.Fatalf("register: %+v", env.Error)
	}
	return m, f
}

// TestOAuthAuthRecordFromStorage 校验只有 access_token 的凭据能被认出来。
func TestOAuthAuthRecordFromStorage(t *testing.T) {
	if _, token, ok := oauthRecordFromStorage(oauthStorage(oauthTestToken, "cn")); !ok || token != oauthTestToken {
		t.Fatalf("oauth record not recognized: ok=%t token_len=%d", ok, len(token))
	}
	cases := map[string][]byte{
		"empty":        nil,
		"invalid json": []byte("{"),
		"api key only": mustJSON(authRecord{Type: ProviderID, APIKey: testKey}),
		"no token":     mustJSON(authRecord{Type: ProviderID, KeyType: "oauth"}),
	}
	for name, raw := range cases {
		if _, _, ok := oauthRecordFromStorage(raw); ok {
			t.Fatalf("%s must not be recognized as an oauth record", name)
		}
	}
}

// TestExecuteOAuthRecordUsesAccountGateway 校验授权账号在没有 API Key 时
// 仍能真实推理：走账号网关的 mavis Messages 端点，Bearer 用 access_token。
func TestExecuteOAuthRecordUsesAccountGateway(t *testing.T) {
	m, f := newOAuthManager(t, func(hostHTTPReq) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(oauthClaudeBody)}
	})
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute, oauthExecReq("minimax/MiniMax-M3.1-Flash", "claude", claudeRequestBody, false, oauthStorage(oauthTestToken, "cn"))))
	if !env.OK {
		t.Fatalf("oauth execute failed: %+v", env.Error)
	}
	wire := lastHTTPRequest(t, f, pluginabi.MethodHostHTTPDo)
	if wire.URL != "https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages" {
		t.Fatalf("url = %s", wire.URL)
	}
	if got := wire.Headers.Get("Authorization"); got != "Bearer "+oauthTestToken {
		t.Fatalf("authorization = %q", got)
	}
	if wire.Headers.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("anthropic-version missing: %v", wire.Headers)
	}
}

// TestExecuteOAuthRecordWithoutStorageFails 校验没有密钥也没有令牌时仍按
// 授权失败返回，且不触达上游。
func TestExecuteOAuthRecordWithoutStorageFails(t *testing.T) {
	m, f := newOAuthManager(t, func(hostHTTPReq) pluginapi.HTTPResponse {
		t.Fatal("no upstream call expected")
		return pluginapi.HTTPResponse{}
	})
	before := len(f.callsOf(pluginabi.MethodHostHTTPDo))
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute, oauthExecReq("minimax/MiniMax-M3.1-Flash", "claude", claudeRequestBody, false, nil)))
	if env.OK || env.Error == nil || !strings.Contains(env.Error.Message, "no api key") {
		t.Fatalf("envelope = %+v", env.Error)
	}
	if got := len(f.callsOf(pluginabi.MethodHostHTTPDo)); got != before {
		t.Fatal("failed resolution reached upstream")
	}
}

// TestOAuthRecordCarriesDerivedBaseURL 校验登录授权账号的材料化属性一定带
// base_url：宿主在执行时按 executor 键路由，不带 base_url 的凭据一旦遇上同名
// 原生 OpenAI-compat executor 就会恒报 401「missing provider baseURL」并冻结整池
// （2026-12-12 生产实证）。
func TestOAuthRecordCarriesDerivedBaseURL(t *testing.T) {
	m, _ := newOAuthManager(t, func(hostHTTPReq) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(oauthClaudeBody)}
	})
	resp, errParse := (authProvider{cfg: m.cfg}).ParseAuth(context.Background(), pluginapi.AuthParseRequest{
		Provider: ProviderID, FileName: "minimax-oauth-test.json", RawJSON: oauthStorage(oauthTestToken, "cn"),
	})
	if errParse != nil || !resp.Handled {
		t.Fatalf("parse auth: handled=%t err=%v", resp.Handled, errParse)
	}
	if got := resp.Auth.Attributes["base_url"]; got != "https://agent.minimaxi.com" {
		t.Fatalf("oauth credential base_url = %q, want the account gateway origin", got)
	}
}

// TestRefreshAuthBackfillsDerivedBaseURL 校验存量 OAuth 凭据在续期时补齐 base_url：
// 属性里没有 base_url 的账号（0.2.17 及更早版本材料化的凭据）经续期后必须带上区域
// 账号网关，否则热重载新版本也无法让存量凭据生效（2026-12-12 生产实证：0.2.18 上线后
// 属性仍为空，宿主继续把凭据路由给 compat executor 并恒报 401）。
func TestRefreshAuthBackfillsDerivedBaseURL(t *testing.T) {
	p := authProvider{}
	refreshed, err := p.RefreshAuth(context.Background(), pluginapi.AuthRefreshRequest{
		AuthID: "legacy-oauth", AuthProvider: ProviderID,
		Attributes: map[string]string{"region": "cn", "key_type": "oauth"},
	})
	if err != nil {
		t.Fatalf("refresh auth: %v", err)
	}
	if got := refreshed.Auth.Attributes["base_url"]; got != "https://agent.minimaxi.com" {
		t.Fatalf("legacy oauth credential base_url = %q, want the account gateway origin", got)
	}
	if refreshed.Auth.Attributes["region"] != "cn" || refreshed.Auth.Attributes["key_type"] != "oauth" {
		t.Fatalf("refresh must keep existing attributes, got %#v", refreshed.Auth.Attributes)
	}
	// 已带 base_url 的凭据不得被改写。
	kept, err := p.RefreshAuth(context.Background(), pluginapi.AuthRefreshRequest{
		AuthID: "api-key", AuthProvider: ProviderID,
		Attributes: map[string]string{"api_key": "sk-1", "base_url": "https://api.minimax.io/v1"},
	})
	if err != nil {
		t.Fatalf("refresh api key auth: %v", err)
	}
	if got := kept.Auth.Attributes["base_url"]; got != "https://api.minimax.io/v1" {
		t.Fatalf("api key base_url = %q, want it untouched", got)
	}
}
