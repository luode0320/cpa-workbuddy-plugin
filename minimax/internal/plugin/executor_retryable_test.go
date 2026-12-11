package plugin

import (
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 上游 200 却在开流窗口内断流（没有任何事件发出去）时，下游收口的错误必须
// 判为「上游过载 / 可重试」，否则宿主会把一个其实健康的账号冷却掉。
func TestExecuteStreamShortDropClosesAsOverload(t *testing.T) {
	m, f := newStreamManager(t, streamScript{upstreamID: "up-short"})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/chat-model", "openai", []byte(ccRequestBody), "down-short"))
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	if env := decodeEnv(t, resp); !env.OK {
		t.Fatalf("envelope = %+v", env.Error)
	}
	m.bridge.WaitForInFlight(5 * time.Second)
	closes := f.callsOf(pluginabi.MethodHostStreamClose)
	if len(closes) != 1 {
		t.Fatalf("downstream closes = %d, want 1", len(closes))
	}
	if !strings.Contains(string(closes[0].payload), "\"error\"") {
		t.Fatalf("short drop closed clean: %s", closes[0].payload)
	}
	if got := len(f.callsOf(pluginabi.MethodHostHTTPStreamClose)); got != 1 {
		t.Fatalf("upstream closes = %d, want 1", got)
	}
}

// 带终结事件的完整流不能被误判成上游过载，必须干净关闭。
func TestExecuteStreamCompleteClosesClean(t *testing.T) {
	m, f := newStreamManager(t, streamScript{
		upstreamID: "up-clean",
		frames: []string{
			"data: {\"id\":\"c9\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"}}]}\n\n",
			"data: {\"id\":\"c9\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n",
		},
	})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/chat-model", "openai", []byte(ccRequestBody), "down-clean"))
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	if env := decodeEnv(t, resp); !env.OK {
		t.Fatalf("envelope = %+v", env.Error)
	}
	m.bridge.WaitForInFlight(5 * time.Second)
	closes := f.callsOf(pluginabi.MethodHostStreamClose)
	if len(closes) != 1 || strings.Contains(string(closes[0].payload), "\"error\"") {
		t.Fatalf("clean stream closed with error: %v", closes)
	}
}
