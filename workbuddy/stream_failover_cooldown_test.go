// stream_failover_cooldown_test.go 锁定「流式路径前置冷却拦截」的两条行为契约。
//
// 背景（2026-12-13 退役写盘禁用与禁用探活）：宿主选择器看不见插件内存冷却。
// 退役前这条链路靠「写盘 disabled:true」兜底——宿主把账号从路由里摘掉，插件
// 根本收不到该号的请求。退役写盘禁用后宿主仍会把请求派给刚失败的账号，
// 插件必须在发起上游调用前主动换号，否则每次都会白打一次上游往返。
//
// 两个用例分别锁定：
//  1. TestStreamPathSkipsCoolingAccount：初始账号处于账号×模型级冷却 → 必须
//     换号，上游只应看到健康候选的凭据；
//  2. TestStreamPathFallsBackWhenNoAlternative：全池冷却 → 仍要发起请求并如实
//     记账，绝不静默挂起（用户宁可看到上游错误，也好过请求无声消失）。
//
// 断言口径：只断言上游侧收到的请求次数与凭据头，不断言 streamEmit 结果——
// 单测环境没有宿主 RPC，streamEmit 必然失败，那不是被测行为。
//
// 最近修改时间：2026-12-13；改动原因：新增，覆盖退役写盘禁用后的必补缺口。
package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// upstreamCall 记录一次被上游真实收到的请求。
// 断言只看这两个头：Authorization 区分账号，X-User-Id 区分账号键口径。
type upstreamCall struct {
	authorization string
	userID        string
}

// streamUpstreamRecorder 是可记录请求的本地假上游。
type streamUpstreamRecorder struct {
	mu    sync.Mutex
	calls []upstreamCall
}

// newStreamUpstreamRecorder 启动本地假上游：每次请求记录凭据头，并返回一条
// 真实的 SSE 内容分片。
//
// 必须返回真实分片：200 + 空 body 会让 pump 走「上游零字节断流」分支，
// 那条分支会给承载的账号记失败冷却，污染被测账号的状态。
//
// [参数] t：测试上下文。
// [返回] 记录器与本地假上游。
// 最近修改时间：2026-12-13；改动原因：新增。
func newStreamUpstreamRecorder(t *testing.T) (*streamUpstreamRecorder, *httptest.Server) {
	t.Helper()
	rec := &streamUpstreamRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.calls = append(rec.calls, upstreamCall{
			authorization: r.Header.Get("Authorization"),
			userID:        r.Header.Get("X-User-Id"),
		})
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return rec, srv
}

// recorded 返回已记录请求的副本。
// [参数] 无。
// [返回] 请求记录切片。
// 最近修改时间：2026-12-13；改动原因：新增。
func (r *streamUpstreamRecorder) recorded() []upstreamCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]upstreamCall, len(r.calls))
	copy(out, r.calls)
	return out
}

// useStreamUpstreamEndpoint 把聊天端点接到本地假上游，测试结束时还原。
//
// 接缝落在 endpointChatFor 内部：rebuildRequestWithSA 同样走这里，因此换号后
// 重建的请求也会指向假上游，不会打到真实上游。
//
// [参数] t：测试上下文；srvURL：本地假上游地址。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func useStreamUpstreamEndpoint(t *testing.T, srvURL string) {
	t.Helper()
	orig := endpointChatResolveFn
	endpointChatResolveFn = func(*storedAuth) string {
		return srvURL + "/v2/chat/completions"
	}
	t.Cleanup(func() {
		endpointChatResolveFn = orig
	})
}

// setFakeHostProductionIDs 把假宿主账号列表的 f.ID 改成生产形态。
//
// 生产里 f.ID 是 "workbuddy-<uid>.json"，路由判据读它、失败记账写 UID，两者
// 只有归一化后才同键。若假宿主直接用裸 UID，这个用例就测不到「归一化后同键」
// 这条真实契约，换号过滤会在别的用例里被动放过。
//
// [参数] h：假宿主。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func setFakeHostProductionIDs(h *failoverFakeHost) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for idx, id := range h.ids {
		h.ids[idx] = "workbuddy-" + id + ".json"
	}
}

// TestStreamPathSkipsCoolingAccount 锁定流式前置冷却拦截的换号行为。
//
// 变异方向：删掉 stream.go 中 pumpUpstreamStream 的前置冷却拦截块，本用例
// 立即失败——上游会收到初始账号（冷却中）的凭据。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestStreamPathSkipsCoolingAccount(t *testing.T) {
	resetFailover(t)
	clearCountersForTest()
	clearSessionBindings()

	h := newFailoverFakeHost(t)
	h.addAccount("strm-a", "idx-strm-a", nil)
	h.addAccount("strm-b", "idx-strm-b", nil)
	setFakeHostProductionIDs(h)

	rec, srv := newStreamUpstreamRecorder(t)
	useStreamUpstreamEndpoint(t, srv.URL)

	// 1. 初始账号处于账号×模型级冷却：正是「上一请求刚失败」的典型形态。
	const model = "glm-4.6"
	if !noteAccountFailureForModel("strm-a", model, http.StatusTooManyRequests, "upstream 429: rate limit") {
		t.Fatalf("expected model-scope cooldown to be recorded for strm-a")
	}
	if !isAuthModelCoolingDown("workbuddy-strm-a.json", model) {
		t.Fatalf("expected workbuddy-strm-a.json to be cooling down on %s", model)
	}

	// 2. 用初始账号构造请求，走流式 pump。
	saA := &storedAuth{
		Auth:    storedTokens{AccessToken: "fake-token-strm-a"},
		Account: storedAccount{UID: "strm-a"},
	}
	body := []byte(`{"model":"glm-4.6","messages":[{"role":"user","content":"hi"}]}`)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpointChatFor(saA), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	backendHeaders(req, saA)

	pumpUpstreamStream(req, nil, "", false, "glm-4.6", model, "strm-a", time.Now(), "strm-a", "", "strm-a", "", "")

	// 3. 上游只应看到健康候选的凭据，且只被调用一次。
	calls := rec.recorded()
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 upstream call, got %d (%+v)", len(calls), calls)
	}
	if calls[0].authorization != "Bearer fake-token-strm-b" {
		t.Fatalf("expected request served by strm-b, got Authorization=%q", calls[0].authorization)
	}
	if calls[0].userID != "strm-b" {
		t.Fatalf("expected X-User-Id=strm-b, got %q", calls[0].userID)
	}
}

// TestStreamPathFallsBackWhenNoAlternative 锁定「全池冷却时仍发请求」的口径。
//
// 全池都在冷却时没有候选可换。此时不能静默放弃——上游错误必须如实透出，
// 否则用户看到的是请求无响应，而不是可诊断的失败。
//
// 变异方向：把前置冷却拦截改成「无候选就不发请求」，本用例立即失败。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestStreamPathFallsBackWhenNoAlternative(t *testing.T) {
	resetFailover(t)
	clearCountersForTest()
	clearSessionBindings()

	h := newFailoverFakeHost(t)
	h.addAccount("strm-solo", "idx-strm-solo", nil)
	setFakeHostProductionIDs(h)

	rec, srv := newStreamUpstreamRecorder(t)
	useStreamUpstreamEndpoint(t, srv.URL)

	// 1. 唯一账号进入冷却：换号链路没有候选。
	const model = "glm-4.6"
	noteAccountFailureForModel("strm-solo", model, http.StatusTooManyRequests, "upstream 429: rate limit")

	// 2. 仍要用初始账号把请求发出去。
	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "fake-token-strm-solo"},
		Account: storedAccount{UID: "strm-solo"},
	}
	body := []byte(`{"model":"glm-4.6","messages":[{"role":"user","content":"hi"}]}`)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpointChatFor(sa), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	backendHeaders(req, sa)

	pumpUpstreamStream(req, nil, "", false, "glm-4.6", model, "strm-solo", time.Now(), "strm-solo", "", "strm-solo", "", "")

	// 3. 请求必须已经发出（不静默挂起），且仍用初始账号的凭据。
	calls := rec.recorded()
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 upstream call, got %d (%+v)", len(calls), calls)
	}
	if calls[0].authorization != "Bearer fake-token-strm-solo" {
		t.Fatalf("expected fallback to strm-solo, got Authorization=%q", calls[0].authorization)
	}
}
