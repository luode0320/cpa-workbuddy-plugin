package plugin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖授权账号令牌被上游拒绝后的续期重试：401/403 先续期再重发一次，
// 续期拿不到新令牌时保留第一次的失败结果，不向上游重复发请求。

const oauthRejectedBody = `{"error":{"type":"authentication_error","message":"token expired"}}`

// oauthStorageWithID 用指定凭据 ID 构造宿主下发的凭据原文，便于隔离续期去重缓存。
// [参数] t：测试句柄；id：凭据 ID；token：访问令牌；region：区域。
// [返回] 凭据文件原文。
func oauthStorageWithID(t *testing.T, id, token, region string) []byte {
	t.Helper()
	raw, err := json.Marshal(authRecord{
		Type: ProviderID, ID: id, Label: "MiniMax Code",
		KeyType: "oauth", Region: region, AccessToken: token, RefreshToken: oauthTestRefresh,
		ExpiresAt: "2099-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	return raw
}

// oauthTokenStub 区分续期端点，其余请求交给 infer 按第几次推理返回。
// [参数] t：测试句柄；renew：续期端点的响应；infer：推理端点的响应编排。
// [返回] 越界时直接让测试失败。
func oauthTokenStub(t *testing.T, renew pluginapi.HTTPResponse, infer func(n int) pluginapi.HTTPResponse) func(hostHTTPReq) pluginapi.HTTPResponse {
	t.Helper()
	attempts := 0
	return func(wire hostHTTPReq) pluginapi.HTTPResponse {
		if wire.URL == oauthAccountOriginCN+"/oauth2/token" {
			return renew
		}
		n := attempts
		attempts++
		return infer(n)
	}
}

// TestExecuteOAuthRenewsRejectedToken 校验非流式路径在 403 后带新令牌重发一次并成功。
// [参数] t：测试句柄。
func TestExecuteOAuthRenewsRejectedToken(t *testing.T) {
	var sent []hostHTTPReq
	renewBody, _ := json.Marshal(oauthTokenResponse{AccessToken: oauthTestToken + "-renewed", RefreshToken: oauthTestRefresh, ExpiresIn: 3600})
	m, _ := newOAuthManager(t, func(wire hostHTTPReq) pluginapi.HTTPResponse {
		if wire.URL == oauthAccountOriginCN+"/oauth2/token" {
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}}, Body: renewBody}
		}
		sent = append(sent, wire)
		if len(sent) == 1 {
			return pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(oauthRejectedBody)}
		}
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(oauthClaudeBody)}
	})
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute, oauthExecReq("minimax/MiniMax-M3.1-Flash", "claude", claudeRequestBody, false, oauthStorage(oauthTestToken, "cn"))))
	if !env.OK {
		t.Fatalf("renewed execute failed: %+v", env.Error)
	}
	if len(sent) != 2 {
		t.Fatalf("upstream attempts = %d, want 2", len(sent))
	}
	if got := sent[1].Headers.Get("Authorization"); got != "Bearer "+oauthTestToken+"-renewed" {
		t.Fatalf("retry authorization = %q", got)
	}
}

// TestExecuteOAuthRenewFailureKeepsRejectedStatus 校验续期被拒时不重发，
// 直接把第一次的 401 交给宿主做熔断。
// [参数] t：测试句柄。
func TestExecuteOAuthRenewFailureKeepsRejectedStatus(t *testing.T) {
	// 每个用例用独立凭据 ID，避免命中上一条用例留下的续期去重缓存。
	storage := oauthStorageWithID(t, "minimax-oauth-renew-fail", oauthTestToken, "cn")
	var sent []hostHTTPReq
	m, _ := newOAuthManager(t, func(wire hostHTTPReq) pluginapi.HTTPResponse {
		if wire.URL == oauthAccountOriginCN+"/oauth2/token" {
			return pluginapi.HTTPResponse{StatusCode: http.StatusBadRequest, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"error":"invalid_grant"}`)}
		}
		sent = append(sent, wire)
		return pluginapi.HTTPResponse{StatusCode: http.StatusUnauthorized, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(oauthRejectedBody)}
	})
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute, oauthExecReq("minimax/MiniMax-M3.1-Flash", "claude", claudeRequestBody, false, storage)))
	if env.OK || env.Error == nil {
		t.Fatal("rejected token must fail")
	}
	// 续期被拒后不得再用同一令牌重发：只付一次 401 尝试，交给宿主熔断。
	if len(sent) != 1 {
		t.Fatalf("upstream attempts = %d, want 1 (no retry without renewed token)", len(sent))
	}
	if got := sent[0].Headers.Get("Authorization"); got != "Bearer "+oauthTestToken {
		t.Fatalf("first authorization = %q", got)
	}
}

// TestOAuthTokenStubSplitsRenewAndInference 校验桩本身把续期与推理请求分开，
// 避免续期请求被误计入推理次数导致上面的用例失真。
// [参数] t：测试句柄。
func TestOAuthTokenStubSplitsRenewAndInference(t *testing.T) {
	stub := oauthTokenStub(t, pluginapi.HTTPResponse{StatusCode: http.StatusOK}, func(int) pluginapi.HTTPResponse { return okJSON(oauthClaudeBody)(hostHTTPReq{}) })
	if got := stub(hostHTTPReq{URL: oauthAccountOriginCN + "/oauth2/token"}).StatusCode; got != http.StatusOK {
		t.Fatalf("renew status = %d", got)
	}
	if got := stub(hostHTTPReq{URL: "https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages"}).StatusCode; got != http.StatusOK {
		t.Fatalf("inference status = %d", got)
	}
}
