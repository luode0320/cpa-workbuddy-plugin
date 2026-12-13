package plugin

import (
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 上游只吐到 message_delta(stop_reason) 就关流：停在了「已经知道怎么结束、
// 但上游自己的终结事件没到」的中间态。这正是 2026-12-13 生产事故在流式链路上的
// 形态——连接被掐断后 apix 会自行合成一条成功终结帧，客户端以为推理正常结束，
// 插件日志却一条错误都没有。
const truncatedMessagesFrames = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"

// emittedBlob 把下游收到的全部事件按顺序拼成一个文本，便于断言事件序列。
func emittedBlob(t *testing.T, f *fakeCaller) string {
	t.Helper()
	var blob strings.Builder
	for _, e := range f.callsOf(pluginabi.MethodHostStreamEmit) {
		blob.Write(wireBody(t, decodePayload(t, e), "payload"))
	}
	return blob.String()
}

// TestExecuteStreamTruncatedAfterStopReasonFailsClosed 覆盖「上游有 stop_reason、
// 无原生 message_stop」的截断：三种输出协议都必须按上游故障收口，不得把转换器
// 合成的成功终结帧当成上游事实发给客户端。
//
// 这条用例是本次修复的反证锚点：把收尾逻辑退回「先发 Finish 事件、再看错误」，
// openai-response 分支会重新收到 response.completed，且下游会干净关闭。
func TestExecuteStreamTruncatedAfterStopReasonFailsClosed(t *testing.T) {
	const responsesRequestBody = `{"model":"x","input":"hi","stream":true}`
	for _, tc := range []struct {
		name, format, body string
	}{
		{"claude", "claude", ccRequestBody},
		{"openai", "openai", ccRequestBody},
		{"openai-response", "openai-response", responsesRequestBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f := newStreamManager(t, streamScript{
				upstreamID: "up-trunc-" + tc.name,
				frames:     []string{truncatedMessagesFrames},
			})
			resp, err := m.HandleCall("executor.execute_stream",
				execStreamReqBody("minimax/messages-alt", tc.format, []byte(tc.body), "down-trunc-"+tc.name))
			if err != nil {
				t.Fatalf("execute_stream: %v", err)
			}
			if env := decodeEnv(t, resp); !env.OK {
				t.Fatalf("envelope = %+v", env.Error)
			}
			m.bridge.WaitForInFlight(5 * time.Second)

			// 1. 下游必须带错误关闭：截断不能被洗成正常收尾。
			closes := f.callsOf(pluginabi.MethodHostStreamClose)
			if len(closes) != 1 {
				t.Fatalf("downstream closes = %d, want 1", len(closes))
			}
			if !strings.Contains(string(closes[0].payload), "upstream stream ended before its terminal event") {
				t.Fatalf("downstream close must report the truncation: %s", closes[0].payload)
			}
			// 2. 上游流句柄同样必须释放。
			if got := len(f.callsOf(pluginabi.MethodHostHTTPStreamClose)); got != 1 {
				t.Fatalf("upstream closes = %d, want 1", got)
			}
			// 3. 已经发出去的内容不得丢弃：客户端仍能看到推理正文。
			blob := emittedBlob(t, f)
			if !strings.Contains(blob, "hello world") {
				t.Fatalf("delivered content lost after truncation:\n%s", blob)
			}
			// 4. 转换器合成的成功终结帧不得发往客户端：它不是上游事实。
			if strings.Contains(blob, "response.completed") {
				t.Fatalf("synthesized success terminal leaked to the client:\n%s", blob)
			}
		})
	}
}

// TestExecuteStreamTerminalJSONWhitespaceStillClosesClean 覆盖合法 JSON 的空白
// 差异：上游的 finish_reason 写成 "finish_reason": "stop"（冒号后带空格）时，
// 按字节匹配会把它判成「没有终结事件」，一次完整收尾的流就会被误判成断流。
//
// 这条用例是 JSON 解析改动的反证锚点：把判定退回字节匹配后，本用例会看到
// 下游带错误关闭而不是干净收口。
func TestExecuteStreamTerminalJSONWhitespaceStillClosesClean(t *testing.T) {
	m, f := newStreamManager(t, streamScript{
		upstreamID: "up-space",
		frames: []string{
			`data: {"id":"c7","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}` + "\n\n",
			`data: {"id":"c7","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason": "stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}` + "\n\n",
		},
	})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/chat-model", "claude", []byte(ccRequestBody), "down-space"))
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
		t.Fatalf("complete stream closed with error: %s", closes[0].payload)
	}
	blob := emittedBlob(t, f)
	if !strings.Contains(blob, "message_delta") || !strings.Contains(blob, "message_stop") {
		t.Fatalf("terminal events missing after close-without-DONE:\n%s", blob)
	}
}

// TestNonemptyFinishReasonJSONShapes 钉住 Chat Completions 终结判据的 JSON 语义：
// finish_reason 挂在 choices 数组的每一项上，不在顶层；空串表示还没给出终结状态。
func TestNonemptyFinishReasonJSONShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    bool
	}{
		{"choices stop", `{"id":"c1","choices":[{"index":0,"finish_reason":"stop"}]}`, true},
		{"choices stop with space", `{"id":"c1","choices":[{"index":0,"finish_reason": "stop"}]}`, true},
		{"top level stop", `{"finish_reason":"stop"}`, true},
		{"top level stop with space", `{"finish_reason": "stop"}`, true},
		{"choices empty", `{"id":"c1","choices":[{"index":0,"finish_reason":""}]}`, false},
		{"no finish reason", `{"id":"c1","choices":[{"index":0,"delta":{"content":"hi"}}]}`, false},
		{"not json", `{"finish_reason"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nonemptyFinishReason([]byte(tc.payload)); got != tc.want {
				t.Fatalf("nonemptyFinishReason(%s) = %t, want %t", tc.payload, got, tc.want)
			}
		})
	}
}

// TestPayloadHasTypeJSONShapes 钉住 Messages / Responses 终结判据的 JSON 语义：
// type 字段的空白与键序不固定，按字节匹配会把合法 JSON 判成非终结事件。
func TestPayloadHasTypeJSONShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    bool
	}{
		{"compact", `{"type":"message_stop"}`, true},
		{"spaced", `{"type": "message_stop"}`, true},
		{"reordered", `{"usage":{"output_tokens":1},"type":"message_stop"}`, true},
		{"other type", `{"type":"message_delta"}`, false},
		{"not json", `{"type"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := payloadHasType([]byte(tc.payload), "message_stop"); got != tc.want {
				t.Fatalf("payloadHasType(%s) = %t, want %t", tc.payload, got, tc.want)
			}
		})
	}
}

// upstreamTerminalWithoutStopReasonFrames 是「上游发了原生 message_stop，但没给
// stop_reason」的帧：data 行带 type=message_stop，terminalTap 因此判定终结事件
// 已到；apix 侧则因为 stopReason 为空而在 Finish() 阶段报「缺终结态」。
//
// 这两套判据的差异是真实的：terminalTap 看 data 行的 JSON type，apix 看事件
// 序列里是否累积到 stop_reason。两者不一致时，收尾阶段必须把转换器的错误
// 如实上报，不能因为「上游看起来已终结」就把错误静默吞掉。
const upstreamTerminalWithoutStopReasonFrames = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_stop\"}\n\n"

// TestExecuteStreamTerminalSeenButFinishErrorIsReported 覆盖「上游已发原生终结
// 事件、转换器却在收尾时报错」的组合。
//
// 判据：下游必须带错误关闭。终结事件已到只说明上游事实完整，不代表转换器
// 成功补齐了收尾形状；把转换器的错误吞掉会让客户端收到一个既没有成功终结
// 帧、又没有错误说明的半截流。
func TestExecuteStreamTerminalSeenButFinishErrorIsReported(t *testing.T) {
	m, f := newStreamManager(t, streamScript{
		upstreamID: "up-terminal-no-stopreason",
		frames:     []string{upstreamTerminalWithoutStopReasonFrames},
	})
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/messages-alt", "claude", []byte(ccRequestBody), "down-terminal-err"))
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
	if !strings.Contains(string(closes[0].payload), "ended before a terminal state") {
		t.Fatalf("downstream close must report the converter error: %s", closes[0].payload)
	}
}
