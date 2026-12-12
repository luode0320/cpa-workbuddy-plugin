package plugin

import (
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 授权账号的真实上游形状：Anthropic Messages 流，依次下发 message_start、
// 内容增量、message_delta(stop_reason=end_turn) 与 message_stop，随后直接关闭
// 连接，不发 [DONE]。客户端要的 claude 协议在 message_stop 就已完整收尾，插件
// 不能在这个之后再追加一条上游错误。
const claudeFrames = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}" +
	"\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}" +
	"\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi there\"}}" +
	"\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}" +
	"\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}" +
	"\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}" +
	"\n\n"

// 上游已经发出客户端协议的终结事件后直接关流时，下游必须干净收口：不能再追加
// 一条上游错误，否则客户端在完整答案之后还会看到报错、账号也被连带冷却。
func TestExecuteStreamTerminalEventClosesCleanWithoutDone(t *testing.T) {
	m, f := newStreamManager(t, streamScript{upstreamID: "up-claude", frames: []string{claudeFrames}})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/messages-alt", "claude", []byte(ccRequestBody), "down-claude"))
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
	if strings.Contains(string(closes[0].payload), "\"error\"") {
		t.Fatalf("terminal event stream closed with error: %s", closes[0].payload)
	}
}

// 上游只吐了内容却始终没有终结事件时，仍然必须按上游故障收口——终结观测不能
// 把真实断流洗成成功。
func TestExecuteStreamTerminalMissingStillFails(t *testing.T) {
	m, f := newStreamManager(t, streamScript{
		upstreamID: "up-truncated",
		frames: []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n",
		},
	})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/messages-alt", "claude", []byte(ccRequestBody), "down-trunc"))
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	if env := decodeEnv(t, resp); !env.OK {
		t.Fatalf("envelope = %+v", env.Error)
	}
	m.bridge.WaitForInFlight(5 * time.Second)
	closes := f.callsOf(pluginabi.MethodHostStreamClose)
	if len(closes) != 1 || !strings.Contains(string(closes[0].payload), "\"error\"") {
		t.Fatalf("truncated stream closed clean: %+v", closes)
	}
}

// TestMessagesUpstreamTerminalAcrossOutputFormats 覆盖同一 Messages 上游用 message_stop 收尾时，
// 转换到 openai / claude / openai-response 三种客户端协议都必须干净收口。
// messages-alt 只声明 Messages 上游，claudeFrames 以 message_stop 收尾且不带 [DONE]，
// 正是卡要求的上游协议与输出协议错配场景。
func TestMessagesUpstreamTerminalAcrossOutputFormats(t *testing.T) {
	const responsesRequestBody = `{"model":"x","input":"hi","stream":true}`
	for _, tc := range []struct {
		name, format, body string
	}{
		{"openai", "openai", ccRequestBody},
		{"claude", "claude", ccRequestBody},
		{"openai-response", "openai-response", responsesRequestBody},
		{"openai no trailing newline", "openai", ccRequestBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := claudeFrames
			if strings.Contains(tc.name, "no trailing newline") {
				frames = strings.TrimSuffix(claudeFrames, "\n\n")
			}
			m, f := newStreamManager(t, streamScript{
				upstreamID: "up-" + tc.format,
				frames:     []string{frames},
			})
			resp, err := m.HandleCall("executor.execute_stream",
				execStreamReqBody("minimax/messages-alt", tc.format, []byte(tc.body), "down-"+tc.format))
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
			if strings.Contains(string(closes[0].payload), "\"error\"") {
				t.Fatalf("%s output closed with error: %s", tc.format, closes[0].payload)
			}
		})
	}
}
