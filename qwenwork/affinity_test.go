// affinity_test.go 锁定「亲和类客户端归因头」的正确语义。
//
// 演进（两轮生产取证）：
//   - 2026-11-28 0.2.25 认为应「会话级恒定」，理由是首字在 5.9s~23.2s 波动、
//     疑似每请求换实例导致 KV 搬移。
//   - 2026-11-29 该假设被数据否定，改回官方语义「每请求唯一」：
//     1) 缓存命中率与首字无关甚至反向（命中 ≥90% 时 >8s 占 33.0%，
//     命中 <50% 时仅 20.4%）—— 若真是 KV 未搬回本地，高命中应当更快；
//     2) 会话级恒定 trace 让上游把不同请求当成同一 turn：生产日志里单个
//     X-Mm-Trace-Id 被 86 条慢请求复用，上游对同 turn 并发请求串行排队，
//     这正是「缓存命中 99.7%、上游自报服务耗时 3.5s，而首字 32s」的差额来源；
//     3) 输入规模也不是主因（压到 50K token 内，>8s 仍占 12.4%）。
//
// 因此本文件锁定：request-id / trace-id **每请求唯一**，request-set 会话级恒定。
package main

import (
	"net/http"
	"strings"
	"testing"
)

// TestMaasAffinityHeaders_PerRequestTurnIdentity 锁定 request-id / trace-id 每请求唯一。
//
// 这是修「首字被上游串行排队推高」的核心契约：同一会话的两次调用必须拿到不同的
// turn 身份，否则上游按同 turn 串行处理并发请求。
func TestMaasAffinityHeaders_PerRequestTurnIdentity(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555555"
	a1 := maasAffinityHeaders(sid)
	a2 := maasAffinityHeaders(sid)

	if a1.requestID == a2.requestID {
		t.Fatalf("x-mm-client-request-id 必须每请求唯一，got %q 两次相同", a1.requestID)
	}
	if a1.traceID == a2.traceID {
		t.Fatalf("x-mm-client-trace-id 必须每请求唯一，got %q 两次相同", a1.traceID)
	}
	// request-set 是「同一对话的多轮」标识，必须恒定，且绑定上游会话。
	if a1.requestSet != a2.requestSet {
		t.Fatalf("x-mm-request-set 必须会话级恒定，got %q vs %q", a1.requestSet, a2.requestSet)
	}
	if a1.requestSet != sid {
		t.Fatalf("request-set 必须绑定上游会话标识，got %q want %q", a1.requestSet, sid)
	}
	if len(a1.traceID) != 32 {
		t.Fatalf("trace-id 必须是 32 位 hex，got %q", a1.traceID)
	}
	if len(a1.requestID) != 16 {
		t.Fatalf("request-id 必须是 16 位 hex，got %q", a1.requestID)
	}
}

// TestMaasAffinityHeaders_TraceReuseIsBounded 锁定「不会退化成复用同一 trace」。
//
// 直接针对生产故障形态：86 条慢请求共用 cf17ac81… 同一个 trace。
// 连续生成 200 次，trace 必须两两不同。
func TestMaasAffinityHeaders_TraceReuseIsBounded(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555555"
	seen := make(map[string]struct{}, 200)
	for i := 0; i < 200; i++ {
		a := maasAffinityHeaders(sid)
		if _, dup := seen[a.traceID]; dup {
			t.Fatalf("第 %d 次生成出现重复 trace-id %q（上游会判为同一 turn 并串行排队）", i, a.traceID)
		}
		seen[a.traceID] = struct{}{}
	}
}

// TestMaasAffinityHeaders_EmptySessionFallsBack 锁定无会话标识时仍发出归因头。
func TestMaasAffinityHeaders_EmptySessionFallsBack(t *testing.T) {
	a := maasAffinityHeaders("")
	if a.requestID == "" || a.traceID == "" {
		t.Fatalf("无会话标识时必须仍有可用取值，got %+v", a)
	}
	if a.requestSet != "" || a.traceparent != "" {
		t.Fatalf("无会话标识时不得伪造 request-set / traceparent，got %+v", a)
	}
	b := maasAffinityHeaders("")
	if a.requestID == b.requestID || a.traceID == b.traceID {
		t.Fatal("无会话标识时必须退回每请求随机")
	}
}

// TestApplyMaasHeaders_TurnHeadersVaryPerRequest 锁定出站请求头的真实行为。
func TestApplyMaasHeaders_TurnHeadersVaryPerRequest(t *testing.T) {
	const sid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	sess := &maasSession{AccessKey: "sk-mm-v1.test", SessionID: sid}

	newReq := func() *http.Request {
		req, err := http.NewRequest(http.MethodPost, "https://maas.example/v1/chat/completions", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		applyMaasHeaders(req, sess)
		return req
	}
	r1 := newReq()
	r2 := newReq()

	// turn 身份必须每请求变化。
	for _, h := range []string{"x-mm-client-request-id", "x-mm-client-trace-id"} {
		if r1.Header.Get(h) == r2.Header.Get(h) {
			t.Fatalf("%s 必须每请求唯一，两次都是 %q（会让上游串行排队）",
				h, r1.Header.Get(h))
		}
		if r1.Header.Get(h) == "" {
			t.Fatalf("%s 必须发出", h)
		}
	}
	// 会话身份必须恒定。
	for _, h := range []string{"x-mm-request-set", "x-session-id"} {
		if r1.Header.Get(h) != r2.Header.Get(h) {
			t.Fatalf("%s 必须会话级恒定，got %q vs %q", h, r1.Header.Get(h), r2.Header.Get(h))
		}
	}
	if r1.Header.Get("x-session-id") != sid {
		t.Fatalf("x-session-id 必须绑定票据的上游会话，got %q", r1.Header.Get("x-session-id"))
	}

	// traceparent：trace 段每请求唯一（与 x-mm-client-trace-id 同源），span 段亦唯一。
	tp1 := strings.Split(r1.Header.Get("traceparent"), "-")
	tp2 := strings.Split(r2.Header.Get("traceparent"), "-")
	if len(tp1) != 4 || len(tp2) != 4 {
		t.Fatalf("traceparent 必须是 OTel 四段格式，got %q / %q",
			r1.Header.Get("traceparent"), r2.Header.Get("traceparent"))
	}
	if tp1[1] != r1.Header.Get("x-mm-client-trace-id") {
		t.Fatalf("traceparent 的 trace 段必须与 x-mm-client-trace-id 一致，got %q vs %q",
			tp1[1], r1.Header.Get("x-mm-client-trace-id"))
	}
	if tp1[1] == tp2[1] {
		t.Fatal("traceparent 的 trace 段必须每请求唯一")
	}
	if tp1[2] == tp2[2] {
		t.Fatal("traceparent 的 span 段必须每请求唯一")
	}
}

// TestApplyMaasHeaders_NoSessionIDKeepsAttribution 锁定无会话标识时仍发归因头。
func TestApplyMaasHeaders_NoSessionIDKeepsAttribution(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://maas.example/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	applyMaasHeaders(req, &maasSession{AccessKey: "sk-mm-v1.test"})
	if req.Header.Get("x-session-id") != "" {
		t.Fatalf("无会话标识时不得伪造 x-session-id，got %q", req.Header.Get("x-session-id"))
	}
	if req.Header.Get("x-mm-client-request-id") == "" {
		t.Fatal("x-mm-client-request-id 必须发出")
	}
	if req.Header.Get("x-mm-client-trace-id") == "" {
		t.Fatal("x-mm-client-trace-id 必须发出")
	}
}
