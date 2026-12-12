package plugin

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// oauthStreamExecReq 构造登录授权账号的流式执行请求：无 api_key 属性，
// 凭据只在 StorageJSON 里，输入/输出均为 openai（生产客户端的实际形状）。
func oauthStreamExecReq(model, format, body, downID string, storage []byte) []byte {
	req := executorRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		AuthProvider: ProviderID, AuthID: "minimax-oauth-test",
		AuthAttributes: map[string]string{"region": "cn", "key_type": "oauth"},
		Model:          model, SourceFormat: format, Payload: []byte(body), Stream: true,
		StorageJSON: storage,
	}, StreamID: downID}
	return mustJSON(req)
}

// newOAuthStreamManager 注册 keyless 插件（生产现场状态），按 script 提供流式宿主回调。
func newOAuthStreamManager(t *testing.T, script streamScript) (*Manager, *fakeCaller) {
	t.Helper()
	f := &fakeCaller{}
	f.responder = wrapWithCatalog(multiRouteCatalog, streamResponder(script))
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	if env := decodeEnv(t, mustHandle(t, m, "plugin.register", lifecycleRequestBody("api-keys: []"))); !env.OK {
		t.Fatalf("register: %+v", env.Error)
	}
	return m, f
}

// TestOAuthOpenAIStreamUsesMessagesProtocol 覆盖生产故障组合：oauth 账号 +
// openai 输入 + stream。授权账号上游只讲 Messages 协议，路由必须同步切到
// Messages，流式转换器与终结观测都按 Messages 判定；否则上游 Messages SSE
// 会被按 Chat Completions 解析，收尾追加
// "Chat Completions stream ended before a terminal state"。
//
// [参数] t：测试上下文。
// [返回] 无；断言失败时 Fatalf。
// 最近修改时间：2026-12-12；改动原因：修复 oauth 端点协议错配的生产回归。
func TestOAuthOpenAIStreamUsesMessagesProtocol(t *testing.T) {
	m, f := newOAuthStreamManager(t, streamScript{
		upstreamID: "up-oauth",
		frames:     []string{claudeFrames},
	})
	resp, err := m.HandleCall("executor.execute_stream",
		oauthStreamExecReq("minimax/MiniMax-M3.1-Flash", "openai", ccRequestBody, "down-oauth-stream", oauthStorage(oauthTestToken, "cn")))
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	if env := decodeEnv(t, resp); !env.OK {
		t.Fatalf("envelope = %+v", env.Error)
	}
	m.bridge.WaitForInFlight(5 * time.Second)

	// 1. 上游请求必须走账号网关的 Messages 路径，带 Bearer 与 anthropic-version。
	streams := f.callsOf(pluginabi.MethodHostHTTPDoStream)
	if len(streams) != 1 {
		t.Fatalf("do_stream calls = %d, want 1", len(streams))
	}
	var wire hostHTTPReq
	if err := json.Unmarshal(streams[0].payload, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.URL != "https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages" {
		t.Fatalf("url = %s", wire.URL)
	}
	if got := wire.Headers.Get("Authorization"); got != "Bearer "+oauthTestToken {
		t.Fatalf("authorization = %q", got)
	}
	if wire.Headers.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("anthropic-version missing: %v", wire.Headers)
	}

	// 2. 请求体必须已转成 Messages 形状：model 用目录里的上游 ID，而不是
	//    客户端原体的 "whatever"，证明确实走了 openai → Messages 转换。
	if !strings.Contains(string(wire.Body), "MiniMax-M3.1-Flash") {
		t.Fatalf("upstream body is not translated: %s", wire.Body)
	}

	// 3. 下游必须干净收口：Messages 上游的 message_stop 已完整收尾，
	//    转换器和观测器都按 Messages 判定后不能再追加流尾错误。
	closes := f.callsOf(pluginabi.MethodHostStreamClose)
	if len(closes) != 1 {
		t.Fatalf("downstream closes = %d, want 1", len(closes))
	}
	if strings.Contains(string(closes[0].payload), "\"error\"") {
		t.Fatalf("terminal openai stream closed with error: %s", closes[0].payload)
	}
}
