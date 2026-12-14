package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 宿主续期入口的回归测试（2026-12-14）。
//
// 核心判据：宿主入口必须真的打上游换票，不能因为「还没到续期时间」而跳过。
//
// 为什么这是硬要求：宿主有三条路径会调到插件的 RefreshAuth——
// 定时调度、401 应急续期、管理端手动强制刷新。
// 三条路径在插件侧收到的请求完全一样，插件没有标志可以区分。
// 一旦入口按「未到期」跳过，宿主 401 应急续期就废了：
// access token 已经失效、宿主正在救急，插件却回一句「还没到期」。

// parseRefreshEnvelope 解析宿主续期入口的回包。
//
// 插件回包走统一信封（{ok,result}），result 才是 AuthRefreshResponse。
// 直接按 {auth:...} 解析会得到空 metadata，断言全部落空。
//
// [参数] raw 回包字节。
// [返回] pluginapi.AuthRefreshResponse：解析结果；error 解析失败原因。
// 最近修改时间：2026-12-14 03:25:00；改动原因：新增，回包解析辅助。
func parseRefreshEnvelope(raw []byte) (pluginapi.AuthRefreshResponse, error) {
	var env struct {
		OK     bool                      `json:"ok"`
		Result pluginapi.AuthRefreshResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return pluginapi.AuthRefreshResponse{}, err
	}
	if !env.OK {
		return pluginapi.AuthRefreshResponse{}, fmt.Errorf("refresh envelope reports failure")
	}
	return env.Result, nil
}

// renewTestServer 起一个本地换票服务器，返回一个固定的新 accessToken。
//
// [参数] t 测试句柄；calls 计数器（记录上游被调了几次）。
// [返回] *httptest.Server 本地服务器；string 新 accessToken。
// 最近修改时间：2026-12-14 06:20:00；改动原因：新增，换票端到端测试夹具。
func renewTestServer(t *testing.T, calls *int) (*httptest.Server, string) {
	t.Helper()
	const newToken = "renewed-access-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"userInfo": map[string]any{
				"accessToken": newToken,
				"userId":      "20086000984966463",
				"nickName":    "hid511",
			},
		}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	return server, newToken
}

// TestHandleRefreshAuthAlwaysExchangesToken 验证宿主入口无条件换票。
//
// 这是 401 应急续期能不能生效的关键：凭据「刚换过票、远未到期」时，
// 宿主仍然会调这个入口，插件必须真去上游换一张新票，
// 不能回一句「还没到期」把救急挡掉。
func TestHandleRefreshAuthAlwaysExchangesToken(t *testing.T) {
	calls := 0
	server, newToken := renewTestServer(t, &calls)
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	defer resetConfigForTest()

	// 凭据「1 分钟前刚换过票」，距到期 30 天：主动续期与临期兜底都不该命中。
	now := time.Now()
	sa := keepaliveCredential(now.Add(-time.Minute).Unix(), now.Add(30*24*time.Hour).Unix())
	sa.Auth.AccessToken = "stale-access-token"
	if keepaliveDue(sa, now) {
		t.Fatal("the fixture must not be due; this case targets the host entry path")
	}

	storage, err := json.Marshal(sa)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := pluginapi.AuthRefreshRequest{
		AuthID:      "deveco-20086000984966463.json",
		AuthProvider: providerName,
		StorageJSON: storage,
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	raw, err := handleRefreshAuth(body)
	if err != nil {
		t.Fatalf("handleRefreshAuth: %v", err)
	}
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1; the host entry must always exchange the token", calls)
	}

	resp, err := parseRefreshEnvelope(raw)
	if err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if resp.Auth.Metadata["access_token"] != newToken {
		t.Fatalf("access_token = %v, want %s", resp.Auth.Metadata["access_token"], newToken)
	}
}

// TestHandleRefreshAuthRecordsRefreshedAt 验证换票成功后写入 refreshed_at。
//
// refreshed_at 是主动续期判定的基准，不落盘就等于每轮都判成「从未续期过」。
func TestHandleRefreshAuthRecordsRefreshedAt(t *testing.T) {
	calls := 0
	server, _ := renewTestServer(t, &calls)
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	defer resetConfigForTest()

	now := time.Now()
	sa := keepaliveCredential(0, now.Add(30*24*time.Hour).Unix())
	storage, err := json.Marshal(sa)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := pluginapi.AuthRefreshRequest{
		AuthID:      "deveco-20086000984966463.json",
		AuthProvider: providerName,
		StorageJSON: storage,
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	raw, err := handleRefreshAuth(body)
	if err != nil {
		t.Fatalf("handleRefreshAuth: %v", err)
	}

	resp, err := parseRefreshEnvelope(raw)
	if err != nil {
		t.Fatalf("parse response: %v", err)
	}
	// metadata 走 JSON 往返后数值统一是 float64，断言按实际流转的类型写。
	refreshedAt, ok := resp.Auth.Metadata["refreshed_at"].(float64)
	if !ok {
		t.Fatalf("metadata refreshed_at = %v, want a number", resp.Auth.Metadata["refreshed_at"])
	}
	if refreshedAt <= 0 {
		t.Fatalf("refreshed_at = %v, want a positive timestamp", refreshedAt)
	}
}

