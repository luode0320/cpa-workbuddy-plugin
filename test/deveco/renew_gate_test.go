package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 续期退避闸门的端到端用例（2026-12-13）。
//
// 判据：宿主在退避窗口内再次要求续期时，插件必须一个上游请求都不发；
// 窗口过后才允许真正换票；成功一次即解除闸门。

// renewGateServer 起一个只响应换票接口的测试服务器。
//
// 目的：退避闸门要证明的是「窗口内不打上游」，
// 所以必须能统计真正到达上游的请求次数。
//
// [参数] t 测试句柄；hits 命中计数。
// [返回] *httptest.Server 与关闭函数。
func renewGateServer(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"userInfo": map[string]any{
				"accessToken": "new-access-token",
				"userId":      "30086000635529508",
			},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

// renewGatePayload 构造一份可续期的凭据原文。
//
// StorageJSON 在宿主请求里是 base64 编码的 []byte，
// 所以这里返回编码后的字符串。
func renewGatePayload(uid string) string {
	payload := map[string]any{
		"auth": map[string]any{
			"accessToken": "old-access-token",
			"jwtToken":    "jwt-token",
		},
		"account": map[string]any{
			"uid": uid,
		},
	}
	raw, _ := json.Marshal(payload)
	return base64.StdEncoding.EncodeToString(raw)
}

// TestHandleRefreshAuthSkipsUpstreamInsideBackoffWindow 验证退避窗口内不打上游。
func TestHandleRefreshAuthSkipsUpstreamInsideBackoffWindow(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()

	var hits int32
	server := renewGateServer(t, &hits)
	setConfigForTest(featureConfig{UpstreamBase: server.URL})

	const authID = "deveco-30086000635529508.json"
	recordRenewFailure(authID)
	markRenewAttempt(authID)

	req := map[string]any{
		"AuthID":      authID,
		"StorageJSON": string(renewGatePayload("30086000635529508")),
	}
	raw, _ := json.Marshal(req)
	if _, err := handleRefreshAuth(raw); err == nil {
		t.Fatal("the refresh must be refused inside the backoff window")
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("upstream hits = %d, want 0 inside the backoff window", got)
	}
}

// TestHandleRefreshAuthHitsUpstreamAfterBackoffWindow 验证窗口过后才打上游。
func TestHandleRefreshAuthHitsUpstreamAfterBackoffWindow(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()

	var hits int32
	server := renewGateServer(t, &hits)
	setConfigForTest(featureConfig{UpstreamBase: server.URL})

	const authID = "deveco-30086000635529508.json"
	recordRenewFailure(authID)
	renewBackoffMu.Lock()
	renewBackoffAttempts[authID] = time.Now().Add(-renewBackoffBase - time.Second)
	renewBackoffMu.Unlock()

	req := map[string]any{
		"AuthID":      authID,
		"StorageJSON": string(renewGatePayload("30086000635529508")),
	}
	raw, _ := json.Marshal(req)
	if _, err := handleRefreshAuth(raw); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("upstream hits = %d, want 1 after the backoff window", got)
	}
}

// TestHandleRefreshAuthClearsGateAfterSuccess 验证成功后闸门解除。
func TestHandleRefreshAuthClearsGateAfterSuccess(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetRenewBackoff()
	defer resetRenewBackoff()

	var hits int32
	server := renewGateServer(t, &hits)
	setConfigForTest(featureConfig{UpstreamBase: server.URL})

	const authID = "deveco-30086000635529508.json"
	req := map[string]any{
		"AuthID":      authID,
		"StorageJSON": string(renewGatePayload("30086000635529508")),
	}
	raw, _ := json.Marshal(req)
	if _, err := handleRefreshAuth(raw); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("upstream hits = %d, want 1", got)
	}
	if got := renewBackoffStrikes(authID); got != 0 {
		t.Errorf("strikes = %d, want 0 after a successful refresh", got)
	}
	allowed, _ := renewAttemptGate(authID)
	if !allowed {
		t.Error("a successful refresh must release the gate")
	}
}
