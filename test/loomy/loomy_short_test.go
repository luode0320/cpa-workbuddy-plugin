package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCooldownShortCircuitSingleAccount 验证单账号冷却时不再打上游。
//
// 判据：账号处于冷却窗口内时，doWithFailover 返回 *allCoolingDownError、
// send 回调调用 0 次；executorErrorEnvelope 把该错误映射成 429 本地信封。
// 只用内存状态与假发送回调，不触碰真实网关。
// 最近修改时间：2026-12-21 17:05:00；改动原因：补冷却短路回归测试。
func TestCooldownShortCircuitSingleAccount(t *testing.T) {
	only := "loomy-short-a.json"
	pool.replace([]accountRecord{{Name: only, Auth: &StoredAuth{Type: providerName, Session: "sess-short-a"}}})
	defer pool.replace(nil)
	clearFailures(only)
	defer clearFailures(only)

	if !recordFailureScoped(only, "model-a", failureScopeAuth) {
		t.Fatal("recordFailureScoped = false; want true")
	}
	calls := 0
	outcome := doWithFailover(context.Background(), "model-a", only, func(string) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	if calls != 0 {
		t.Fatalf("send calls = %d; want 0 (account cooling must short-circuit)", calls)
	}
	if outcome.Response != nil {
		t.Fatalf("outcome.Response = %+v; want nil", outcome.Response)
	}
	var cooling *allCoolingDownError
	if !errors.As(outcome.LastErr, &cooling) {
		t.Fatalf("LastErr = %T %v; want *allCoolingDownError", outcome.LastErr, outcome.LastErr)
	}
	if cooling.RetryAfterSeconds <= 0 {
		t.Fatalf("RetryAfterSeconds = %d; want > 0", cooling.RetryAfterSeconds)
	}

	raw := executorErrorEnvelope(outcome.LastErr)
	var env struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			HTTPStatus int    `json:"http_status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v (%s)", err, raw)
	}
	if env.OK {
		t.Fatalf("envelope ok = true; want false: %s", raw)
	}
	if env.Error == nil || env.Error.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("envelope = %s; want http_status 429", raw)
	}
	if env.Error.Code != "all_accounts_cooling" {
		t.Fatalf("code = %q; want all_accounts_cooling", env.Error.Code)
	}
}

// TestCooldownSkipsCoolingPreferredAccount 验证首选账号冷却时跳过它落到下一个。
//
// 判据：首选账号冷却中时，doWithFailover 不再先试首选，直接落到第二个账号并成功。
// 只用内存状态与假发送回调，不触碰真实网关。
// 最近修改时间：2026-12-21 17:05:00；改动原因：补首选账号冷却短路回归测试。
func TestCooldownSkipsCoolingPreferredAccount(t *testing.T) {
	first := "loomy-short-first.json"
	second := "loomy-short-second.json"
	pool.replace([]accountRecord{
		{Name: first, Auth: &StoredAuth{Type: providerName, Session: "sess-short-first"}},
		{Name: second, Auth: &StoredAuth{Type: providerName, Session: "sess-short-second"}},
	})
	defer pool.replace(nil)
	clearFailures(first)
	clearFailures(second)
	defer clearFailures(first)
	defer clearFailures(second)

	if !recordFailureScoped(first, "model-a", failureScopeAuth) {
		t.Fatal("recordFailureScoped = false; want true")
	}
	var used []string
	outcome := doWithFailover(context.Background(), "model-a", first, func(session string) (*http.Response, error) {
		used = append(used, session)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	if outcome.Response == nil || outcome.Response.StatusCode != http.StatusOK {
		t.Fatalf("outcome = %+v; want 200 response", outcome)
	}
	if len(used) != 1 || used[0] != "sess-short-second" {
		t.Fatalf("used sessions = %v; want [sess-short-second]", used)
	}
}

// TestAllAccountsCoolingReturns429 验证全池冷却时返回 429 而不是继续打上游。
//
// 判据：两个账号都冷却时 doWithFailover 不调用 send，LastErr 是 *allCoolingDownError；
// 冷却剩余秒数取最早解除者；池为空时回落通用错误。
// 只用内存状态与假发送回调，不触碰真实网关。
// 最近修改时间：2026-12-21 17:05:00；改动原因：补全池冷却短路回归测试。
func TestAllAccountsCoolingReturns429(t *testing.T) {
	a := "loomy-short-all-a.json"
	b := "loomy-short-all-b.json"
	pool.replace([]accountRecord{
		{Name: a, Auth: &StoredAuth{Type: providerName, Session: "sess-all-a"}},
		{Name: b, Auth: &StoredAuth{Type: providerName, Session: "sess-all-b"}},
	})
	defer pool.replace(nil)
	clearFailures(a)
	clearFailures(b)
	defer clearFailures(a)
	defer clearFailures(b)

	recordFailureScoped(a, "model-a", failureScopeAuth)
	recordFailureScoped(b, "model-a", failureScopeAuth)
	calls := 0
	outcome := doWithFailover(context.Background(), "model-a", a, func(string) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	if calls != 0 {
		t.Fatalf("send calls = %d; want 0 (all cooling must short-circuit)", calls)
	}
	var cooling *allCoolingDownError
	if !errors.As(outcome.LastErr, &cooling) {
		t.Fatalf("LastErr = %T %v; want *allCoolingDownError", outcome.LastErr, outcome.LastErr)
	}
	if cooling.RetryAfterSeconds < 1 || cooling.RetryAfterSeconds > 60 {
		t.Fatalf("RetryAfterSeconds = %d; want 1..60", cooling.RetryAfterSeconds)
	}

	pool.replace(nil)
	if err := allAccountsCoolingDownErr("model-a"); err == nil || strings.Contains(err.Error(), "所有") {
		t.Fatalf("empty pool err = %v; want generic no-available-account error", err)
	}
}

// TestStreamCooldownBlockAndFailureRecording 验证流式路径的冷却短路与 429 记账。
//
// 判据：冷却中的账号调用 handleExecStream 直接返回 429 信封且不请求上游；
// 未冷却账号遇到上游 429 时，流式路径会把失败写进冷却表。
// 用 httptest 假网关，不触碰真实账号。
// 最近修改时间：2026-12-21 17:05:00；改动原因：补流式冷却短路与记账回归测试。
func TestStreamCooldownBlockAndFailureRecording(t *testing.T) {
	hits := 0
	chatHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"loomy-chat-1","type":"chat"}]}`))
			return
		}
		hits++
		if r.URL.Path == chatPath {
			chatHits++
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"模型服务当前繁忙，请稍候","type":"rate_limit_error"}}`))
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	name := "loomy-short-stream.json"
	pool.replace([]accountRecord{{Name: name, Auth: &StoredAuth{Type: providerName, Session: "sess-short-stream"}}})
	defer pool.replace(nil)
	clearFailures(name)
	defer clearFailures(name)

	storage, _ := json.Marshal(&StoredAuth{Type: providerName, Session: "sess-short-stream"})
	payload, _ := json.Marshal(map[string]any{"model": "loomy/loomy-chat-1", "messages": []any{}})
	reqBody, _ := json.Marshal(map[string]any{
		"model":        "loomy/loomy-chat-1",
		"auth_id":      name,
		"StorageJSON":  storage,
		"Payload":      payload,
	})
	_ = base64.StdEncoding

	// 1. 账号冷却时：直接本地 429，上游请求次数为 0。
	recordFailureScoped(name, "loomy-chat-1", failureScopeAuth)
	blocked, err := handleExecStream(reqBody)
	if err != nil {
		t.Fatalf("handleExecStream (cooling): %v", err)
	}
	var env struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code       string `json:"code"`
			HTTPStatus int    `json:"http_status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(blocked, &env); err != nil {
		t.Fatalf("decode cooling envelope: %v (%s)", err, blocked)
	}
	if env.OK || env.Error == nil || env.Error.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("cooling envelope = %s; want 429 error envelope", blocked)
	}
	// 单账号池时全池冷却与账号冷却等价，两种冷却错误码都算短路命中。
	if env.Error.Code != "account_cooling" && env.Error.Code != "all_accounts_cooling" {
		t.Fatalf("cooling code = %q; want account_cooling or all_accounts_cooling", env.Error.Code)
	}
	if hits != 0 {
		t.Fatalf("upstream hits = %d; want 0 while account cooling", hits)
	}

	// 2. 清掉冷却后走上游：上游 429 必须被记进冷却表。
	clearFailures(name)
	if _, err := handleExecStream(reqBody); err != nil {
		t.Fatalf("handleExecStream (upstream 429): %v", err)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d; want 1 after clearing cooldown", hits)
	}
	if !isModelCoolingDown(name, "loomy-chat-1") && !isAccountCoolingDown(name) {
		t.Fatal("upstream 429 on stream path must record cooldown")
	}
}
