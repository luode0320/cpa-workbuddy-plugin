package plugin

import (
	"testing"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
)

// TestTerminalByProtocol 覆盖三种上游协议的终结事件与空 finish_reason 边界。
func TestTerminalByProtocol(t *testing.T) {
	for _, tc := range []struct {
		name    string
		route   catalog.Route
		payload string
		want    bool
	}{
		{"messages stop", catalog.RouteMessages, `{"type":"message_stop"}`, true},
		{"messages start", catalog.RouteMessages, `{"type":"message_start"}`, false},
		{"responses completed", catalog.RouteResponses, `{"type":"response.completed"}`, true},
		{"responses incomplete", catalog.RouteResponses, `{"type":"response.incomplete"}`, true},
		{"chat done", catalog.RouteChatCompletions, `[DONE]`, true},
		{"chat finish stop", catalog.RouteChatCompletions, `{"finish_reason":"stop"}`, true},
		{"chat finish empty", catalog.RouteChatCompletions, `{"finish_reason":""}`, false},
		{"chat content", catalog.RouteChatCompletions, `{"delta":{"content":"hi"}}`, false},
		{"unknown route", catalog.Route("other"), `{"type":"message_stop"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := terminalByProtocol([]byte(tc.payload), tc.route); got != tc.want {
				t.Fatalf("terminalByProtocol(%s, %s) = %t, want %t", tc.route, tc.payload, got, tc.want)
			}
		})
	}
}

// TestTerminalTapFlushUnterminatedLine 覆盖上游发出终结事件后直接关流、尾行无换行的场景。
func TestTerminalTapFlushUnterminatedLine(t *testing.T) {
	tap := newTerminalTap(catalog.RouteMessages, "openai")
	tap.observe([]byte(`data: {"type":"message_stop"}`))
	if tap.reached() {
		t.Fatal("reached before flush")
	}
	tap.flush()
	if !tap.reached() {
		t.Fatal("not reached after flush")
	}
}

// TestTerminalTapKnownRouteIsAuthoritative 覆盖已知上游协议是唯一判据：Messages 上游
// 正文里出现 [DONE] 不得被客户端输出协议兜底误判为终结。
func TestTerminalTapKnownRouteIsAuthoritative(t *testing.T) {
	tap := newTerminalTap(catalog.RouteMessages, "openai")
	tap.observe([]byte("data: [DONE]\n"))
	if tap.reached() {
		t.Fatal("known upstream route overridden by output fallback")
	}
}

// TestTerminalTapUnknownRouteUsesOutputFallback 覆盖上游协议未知时按输出协议兜底。
func TestTerminalTapUnknownRouteUsesOutputFallback(t *testing.T) {
	tap := newTerminalTap(catalog.Route(""), "claude")
	tap.observe([]byte("data: {\"type\":\"message_stop\"}\n"))
	if !tap.reached() {
		t.Fatal("output fallback did not match")
	}
}
