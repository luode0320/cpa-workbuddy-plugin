package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// decodeSchedulerPick 解包调度回包信封。
//
// [参数] t 测试上下文；raw 回包字节。
// [返回] pluginapi.SchedulerPickResponse 解包后的调度响应。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增调度回归测试助手。
func decodeSchedulerPick(t *testing.T, raw []byte) pluginapi.SchedulerPickResponse {
	t.Helper()
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode scheduler envelope: %v (%s)", err, raw)
	}
	if !env.OK {
		t.Fatalf("scheduler envelope not ok: %s", raw)
	}
	var out pluginapi.SchedulerPickResponse
	if err := json.Unmarshal(env.Result, &out); err != nil {
		t.Fatalf("decode scheduler result: %v (%s)", err, env.Result)
	}
	return out
}

// TestSchedulerPickSelectsEligibleCandidate 验证 scheduler.pick 只在合格候选内取号。
//
// 判据：其他 provider、disabled 状态、冷却中的候选都被跳过；命中本 provider
// 可用候选时返回 Handled:true 且 AuthID 逐字等于宿主候选 ID；连续调用轮转。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增 scheduler.pick 选号回归。
func TestSchedulerPickSelectsEligibleCandidate(t *testing.T) {
	prevIdx := schedulerIndex
	schedulerIndex = 0
	defer func() { schedulerIndex = prevIdx }()

	coolingID := "loomy-cool.json"
	clearFailures(coolingID)
	defer clearFailures(coolingID)
	if !recordFailureScoped(coolingID, "Hy4-Flash", failureScopeAuth) {
		t.Fatal("recordFailureScoped(cooling) = false; want true")
	}

	req := pluginapi.SchedulerPickRequest{
		Provider: providerName,
		Model:    modelPrefix + "Hy4-Flash",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "other-1.json", Provider: "workbuddy"},
			{ID: "loomy-disabled.json", Provider: providerName, Status: "disabled"},
			{ID: coolingID, Provider: providerName, Status: "active"},
			{ID: "loomy-a.json", Provider: providerName, Status: "active"},
			{ID: "loomy-b.json", Provider: providerName, Status: "active"},
		},
	}
	rawReq, _ := json.Marshal(req)

	// 路由已改为随机打散：多次取号必须都落在合格候选内，且两个账号都要被选到。
	picked := map[string]int{}
	for i := 0; i < 60; i++ {
		out := decodeSchedulerPick(t, mustHandle(t, pluginabi.MethodSchedulerPick, rawReq))
		if !out.Handled {
			t.Fatalf("Handled = false; want true (call %d)", i)
		}
		if out.AuthID != "loomy-a.json" && out.AuthID != "loomy-b.json" {
			t.Fatalf("AuthID = %q; want one of the two eligible candidates", out.AuthID)
		}
		picked[out.AuthID]++
	}
	if picked["loomy-a.json"] == 0 || picked["loomy-b.json"] == 0 {
		t.Fatalf("picks = %v; want both eligible candidates selected across randomized picks", picked)
	}
}

// TestSchedulerPickFallsBackWithoutError 验证无候选与畸形载荷都让位宿主且不报错。
//
// 判据：其他 provider 或无候选返回 Handled:false 的 ok 信封；畸形 JSON 同样
// 返回 Handled:false；handleMethod 不返回 Go error，避免宿主选号链路被中止。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增 scheduler.pick 兜底回归。
func TestSchedulerPickFallsBackWithoutError(t *testing.T) {
	emptyReq, _ := json.Marshal(pluginapi.SchedulerPickRequest{
		Provider:   providerName,
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "other.json", Provider: "workbuddy"}},
	})
	out := decodeSchedulerPick(t, mustHandle(t, pluginabi.MethodSchedulerPick, emptyReq))
	if out.Handled || out.AuthID != "" {
		t.Fatalf("no eligible candidate = %+v; want Handled:false", out)
	}
	malformed := decodeSchedulerPick(t, mustHandle(t, pluginabi.MethodSchedulerPick, []byte("{bad")))
	if malformed.Handled {
		t.Fatalf("malformed payload = %+v; want Handled:false", malformed)
	}
	// 空请求体同样走兜底。
	blank := decodeSchedulerPick(t, mustHandle(t, pluginabi.MethodSchedulerPick, nil))
	if blank.Handled {
		t.Fatalf("blank payload = %+v; want Handled:false", blank)
	}
}

// mustHandle 调用 handleMethod 并断言不返回错误。
//
// [参数] t 测试上下文；method 方法名；raw 请求字节。
// [返回] []byte 回包字节。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增调度测试助手。
func mustHandle(t *testing.T, method string, raw []byte) []byte {
	t.Helper()
	out, err := handleMethod(method, raw)
	if err != nil {
		t.Fatalf("handleMethod(%s) err = %v; want nil", method, err)
	}
	return out
}

// TestProbeAcceptsReasoningContent 验证思考模型只吐思维链时探活判成功。
//
// 判据：仅含 reasoning_content 的首帧算有效输出，探活 OK 且 Reply 非空；
// isQueued:true 的排队帧不算输出，流随后终止时探活必须失败。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增思考模型探活判据回归。
func TestProbeAcceptsReasoningContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n"))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	out := probeSessionPing(context.Background(), "session-think-0000000000", "spark-x2.6")
	if !out.OK {
		t.Fatalf("reasoning-only frame must be OK: %+v", out)
	}
	if strings.TrimSpace(out.Reply) == "" {
		t.Fatalf("Reply = %q; want reasoning content", out.Reply)
	}

	queuedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"isQueued\":true,\"choices\":[{\"delta\":{\"content\":\"wait\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer queuedSrv.Close()
	restore2 := swapUpstreamBase(t, queuedSrv.URL)
	defer restore2()
	queued := probeSessionPing(context.Background(), "session-queue-0000000000", "spark-x2.6")
	if queued.OK {
		t.Fatalf("queued frame must not be reported as OK: %+v", queued)
	}
}

// TestSSEEventErrorFrameRejected 验证 HTTP 200 下的 event: error 与 error 字段被拦截。
//
// 判据：event: error 帧让探活失败并带出错误码；data 帧顶层 error 对象被识别；
// scanSSE 遇到 event: error 返回 streamBusinessError 而不是把错误帧透传成成功。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增 HTTP 200 业务错误帧回归。
func TestSSEEventErrorFrameRejected(t *testing.T) {
	eventErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: error\ndata: {\"code\":\"4008\",\"message\":\"quota exhausted\"}\n\n"))
	}))
	defer eventErrSrv.Close()
	restore := swapUpstreamBase(t, eventErrSrv.URL)
	out := probeSessionPing(context.Background(), "session-evt-000000000000", "spark-x2.6")
	restore()
	if out.OK {
		t.Fatalf("event: error frame must fail: %+v", out)
	}
	if !strings.Contains(out.Error, "4008") {
		t.Fatalf("error = %q; want code 4008", out.Error)
	}

	jsonErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"sensitive content\"}}\n\n"))
	}))
	defer jsonErrSrv.Close()
	restore2 := swapUpstreamBase(t, jsonErrSrv.URL)
	out2 := probeSessionPing(context.Background(), "session-json-0000000000", "spark-x2.6")
	restore2()
	if out2.OK {
		t.Fatalf("data error field must fail: %+v", out2)
	}

	emitted := 0
	_, err := scanSSE(context.Background(), strings.NewReader("event: error\ndata: {\"code\":\"4008\",\"message\":\"quota\"}\n\n"), func([]byte) error {
		emitted++
		return nil
	})
	var biz *streamBusinessError
	if !errors.As(err, &biz) || biz.code != "4008" {
		t.Fatalf("scanSSE err = %v; want business error 4008", err)
	}
	if emitted != 0 {
		t.Fatalf("emitted = %d; want 0 (error frame must not be forwarded)", emitted)
	}
}

// TestGuardSettingsIncludesRiskState 验证护栏回包带出风控熔断状态。
//
// 判据：熔断触发后 paused 为 true、pause_reason 非空、paused_left 为正；
// 解除后 paused 为 false 且 paused_left 归零。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增风控状态字段回归。
func TestGuardSettingsIncludesRiskState(t *testing.T) {
	releaseRiskPause()
	defer releaseRiskPause()
	defer setGuardSettings(guardSettings{})

	noteRisk("acc-a", "risk")
	noteRisk("acc-b", "risk")
	out := handleGuardSettingsRequest(nil)
	if paused, _ := out["paused"].(bool); !paused {
		t.Fatalf("paused = %v; want true after two risk rejections (%+v)", out["paused"], out)
	}
	if reason, _ := out["pause_reason"].(string); strings.TrimSpace(reason) == "" {
		t.Fatalf("pause_reason = %v; want non-empty", out["pause_reason"])
	}
	if left, ok := out["paused_left"].(int64); !ok || left <= 0 {
		t.Fatalf("paused_left = %v; want positive int64", out["paused_left"])
	}

	releaseRiskPause()
	after := handleGuardSettingsRequest(nil)
	if paused, _ := after["paused"].(bool); paused {
		t.Fatalf("paused after release = true; want false (%+v)", after)
	}
	if left, _ := after["paused_left"].(int64); left != 0 {
		t.Fatalf("paused_left after release = %v; want 0", after["paused_left"])
	}
}

// TestEnsurePoolRefreshesEmptyPoolFromDisk 验证热重载后空池能按需补齐。
//
// 判据：进程内池为空且 authDir 指向含凭据的目录时，accountsResponse 触发
// ensurePool 后能列出账号；节流窗口内不重复读盘，复位后可再次刷新。
// 最近修改时间：2026-12-21 06:30:00；改动原因：新增 ensurePool 回归。
func TestEnsurePoolRefreshesEmptyPoolFromDisk(t *testing.T) {
	dir := t.TempDir()
	oldDir := authDir
	authDir = dir
	defer func() { authDir = oldDir }()
	prevPool := pool.snapshot()
	defer pool.replace(prevPool)
	defer resetPoolRefreshThrottle()

	sa := &StoredAuth{
		Session:   "session-ensure-00000000",
		UserID:    "20001",
		ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		Status:    "active",
	}
	raw, err := buildAuthFileJSON(sa, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, authFileName(sa.UserID)), raw, 0o600); err != nil {
		t.Fatalf("write credential: %v", err)
	}

	pool.replace(nil)
	resetPoolRefreshThrottle()
	resp := accountsResponse()
	if count, _ := resp["count"].(int); count != 1 {
		t.Fatalf("accounts count = %v; want 1 after ensurePool (%+v)", resp["count"], resp)
	}

	// 节流窗口内新落盘的凭据不会被立刻看到。
	sa2 := &StoredAuth{Session: "session-ensure-00000001", UserID: "20002", ExpiresAt: sa.ExpiresAt, Status: "active"}
	raw2, _ := buildAuthFileJSON(sa2, false)
	if err := os.WriteFile(filepath.Join(dir, authFileName(sa2.UserID)), raw2, 0o600); err != nil {
		t.Fatalf("write second credential: %v", err)
	}
	if count, _ := accountsResponse()["count"].(int); count != 1 {
		t.Fatalf("count within throttle window = %d; want 1", count)
	}
	resetPoolRefreshThrottle()
	if count, _ := accountsResponse()["count"].(int); count != 2 {
		t.Fatalf("count after throttle reset = %d; want 2", count)
	}
}
