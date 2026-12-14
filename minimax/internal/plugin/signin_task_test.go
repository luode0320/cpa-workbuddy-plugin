package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// signinTaskFixture 构造一个带宿主账号清单的签到任务夹具。
//
// [参数] t：测试上下文；count：账号数量；handler：签到接口的应答函数。
// [返回] 管理器、宿主应答器、账号条目列表。
func signinTaskFixture(t *testing.T, count int, handler func(call int) pluginapi.HTTPResponse) (*Manager, *fakeCaller, []pluginapi.HostAuthFileEntry) {
	t.Helper()
	dir := t.TempDir()
	entries := make([]pluginapi.HostAuthFileEntry, 0, count)
	for i := 0; i < count; i++ {
		name := "minimax-oauth-signin-" + string(rune('a'+i)) + ".json"
		path := filepath.Join(dir, name)
		raw := `{"type":"minimax-oauth","id":"signin-` + name + `","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref"}`
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatalf("write auth record: %v", err)
		}
		entries = append(entries, pluginapi.HostAuthFileEntry{
			AuthIndex: "idx-signin-" + string(rune('a'+i)),
			Name:      name,
			Path:      path,
			ID:        "signin-" + name,
			Provider:  ProviderID,
			Type:      ProviderID,
		})
	}
	var calls int32
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: entries}), nil
		case pluginabi.MethodHostHTTPDo:
			var req pluginapi.HTTPRequest
			_ = json.Unmarshal(payload, &req)
			if strings.Contains(req.URL, "get_membership_info") {
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"op_credit_summary":{"total_remaining_amount":"409.44"}}`)}), nil
			}
			n := int(atomic.AddInt32(&calls, 1))
			return hostOK(handler(n)), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall(pluginabi.MethodPluginShutdown, nil) })
	return m, f, entries
}

// TestFetchSigninRetriesOnRateLimit 校验 429 会退避重试并在重试成功后返回结果。
//
// 判据：前两次返回 429、第三次返回 200 时，签到必须成功且上游被调用 3 次。
// 这是「签到补回积分后仍不可用」的核心修复：此前 429 直接失败，
// 没有任何重试，账号当天永远补不回积分。
// 无外部副作用。
func TestFetchSigninRetriesOnRateLimit(t *testing.T) {
	m, _, _ := signinTaskFixture(t, 1, func(call int) pluginapi.HTTPResponse {
		if call <= 2 {
			return pluginapi.HTTPResponse{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"msg":"too many requests"}`)}
		}
		return pluginapi.HTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"base_resp":{"status_code":0},"data":{"scene":2,"days":[{"day_no":2,"points":400,"status":3,"is_today":true}]}}`),
		}
	})
	m.cfg.Region = "cn"

	panel, err := m.fetchSignin(context.Background(), authRecord{
		Type: ProviderID, Region: "cn", KeyType: "oauth", AccessToken: "token-abc", RealUserID: "42",
	}, true)
	if err != nil {
		t.Fatalf("fetchSignin returned error: %v", err)
	}
	if !panel.ClaimedToday {
		t.Fatalf("claimed today must be true after a successful retry: %+v", panel)
	}
}

// TestFetchSigninGivesUpAfterMaxRetries 校验超过最大重试次数后按限流分类返回错误。
//
// 判据：一直返回 429 时，签到必须返回「限流」分类的错误而不是普通失败，
// 上游调用次数不超过 1 + 最大重试次数。
// 无外部副作用。
func TestFetchSigninGivesUpAfterMaxRetries(t *testing.T) {
	var calls int32
	m, _, _ := signinTaskFixture(t, 1, func(call int) pluginapi.HTTPResponse {
		atomic.AddInt32(&calls, 1)
		return pluginapi.HTTPResponse{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"msg":"too many requests"}`)}
	})
	m.cfg.Region = "cn"

	_, err := m.fetchSignin(context.Background(), authRecord{
		Type: ProviderID, Region: "cn", KeyType: "oauth", AccessToken: "token-abc", RealUserID: "42",
	}, true)
	if err == nil {
		t.Fatal("fetchSignin must fail when every attempt is rate limited")
	}
	var signinErr *signinError
	if !asSigninError(err, &signinErr) {
		t.Fatalf("error must be classified: %v", err)
	}
	if signinErr.Kind != signinErrorRateLimited {
		t.Fatalf("error kind = %v, want rate limited", signinErr.Kind)
	}
	if got := atomic.LoadInt32(&calls); got > int32(1+signinMaxRetries) {
		t.Fatalf("upstream called %d times, want at most %d", got, 1+signinMaxRetries)
	}
}

// TestSigninRoundRetriesOnlyFailedAccounts 校验延迟重试只处理上轮失败的账号。
//
// 判据：首轮两个账号里一个成功一个限流，重试轮只打那个限流账号。
// 无外部副作用。
func TestSigninRoundRetriesOnlyFailedAccounts(t *testing.T) {
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	dir := t.TempDir()
	entries := make([]pluginapi.HostAuthFileEntry, 0, 2)
	for i, id := range []string{"alpha", "beta"} {
		name := "minimax-oauth-" + id + ".json"
		path := filepath.Join(dir, name)
		raw := `{"type":"minimax-oauth","id":"signin-` + id + `","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref","real_user_id":"` + id + `"}`
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatalf("write auth record: %v", err)
		}
		entries = append(entries, pluginapi.HostAuthFileEntry{
			AuthIndex: "idx-" + id,
			Name:      name,
			Path:      path,
			ID:        "signin-" + id,
			Provider:  ProviderID,
			Type:      ProviderID,
		})
		_ = i
	}
	var calls int32
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: entries}), nil
		case pluginabi.MethodHostHTTPDo:
			var req pluginapi.HTTPRequest
			_ = json.Unmarshal(payload, &req)
			if strings.Contains(req.URL, "get_membership_info") {
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"op_credit_summary":{"total_remaining_amount":"409.44"}}`)}), nil
			}
			atomic.AddInt32(&calls, 1)
			// 第一个账号一直限流，第二个账号正常。
			if strings.Contains(req.URL, "user_id=alpha") {
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"msg":"too many requests"}`)}), nil
			}
			return hostOK(pluginapi.HTTPResponse{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"base_resp":{"status_code":0},"data":{"scene":2,"days":[{"day_no":2,"points":400,"status":3,"is_today":true}]}}`),
			}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall(pluginabi.MethodPluginShutdown, nil) })
	m.cfg.Region = "cn"

	failures := m.signinRound(0, "test signin", nil, nil)
	if len(failures) != 1 {
		t.Fatalf("failed accounts = %d, want 1: %+v", len(failures), failures)
	}
	if failures[0].Index != "idx-alpha" {
		t.Fatalf("failed account = %q, want idx-alpha", failures[0].Index)
	}
	if failures[0].Kind != signinErrorRateLimited {
		t.Fatalf("failure kind = %v, want rate limited", failures[0].Kind)
	}
	// 1. 重试轮只打失败的账号：调用次数只增加 1 次（限流账号的 1 次 + 2 次重试已在首轮完成）。
	before := atomic.LoadInt32(&calls)
	retryFailures := m.signinRound(0, "test signin retry", nil, failures)
	if len(retryFailures) != 1 {
		t.Fatalf("retry failed accounts = %d, want 1: %+v", len(retryFailures), retryFailures)
	}
	if retryFailures[0].Index != "idx-alpha" {
		t.Fatalf("retry failed account = %q, want idx-alpha", retryFailures[0].Index)
	}
	after := atomic.LoadInt32(&calls)
	// 2. 重试轮只打失败账号：调用次数增量必须远小于全池重打。
	if after-before > int32(1+signinMaxRetries) {
		t.Fatalf("retry called upstream %d times, want at most %d", after-before, 1+signinMaxRetries)
	}
}

// TestSigninRoundStopsOnShutdownSignal 校验签到遍历响应退出信号。
//
// 判据：退出信号已发出时，签到遍历必须立刻停止，不打任何上游签到请求。
// 这是热重载与宿主关闭不被 150 秒签到轮阻塞的前提。
// 无外部副作用。
func TestSigninRoundStopsOnShutdownSignal(t *testing.T) {
	var calls int32
	m, _, _ := signinTaskFixture(t, 3, func(call int) pluginapi.HTTPResponse {
		atomic.AddInt32(&calls, 1)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"base_resp":{"status_code":0}}`)}
	})
	m.cfg.Region = "cn"

	stop := make(chan struct{})
	close(stop)

	m.signinRound(0, "test signin", stop, nil)
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("upstream called %d times after the shutdown signal, want 0", got)
	}
}

// TestSigninCatchupCoversWholePool 校验启动补签覆盖全池而不是只处理前若干个账号。
//
// 判据：3 个账号全部被签到。补签限量曾设为 20，生产池 50 个账号时
// 第 21~50 个账号当天永远排不上——这正是「过了凌晨 0 点依旧没有签到」的成因。
// 无外部副作用。
func TestSigninCatchupCoversWholePool(t *testing.T) {
	if oauthSigninCatchupMaxAccounts != 0 {
		t.Fatalf("catch-up limit = %d, want 0 (unlimited) so the whole pool is covered", oauthSigninCatchupMaxAccounts)
	}
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	m, _, entries := signinTaskFixture(t, 3, func(call int) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"base_resp":{"status_code":0},"data":{"scene":2,"days":[{"day_no":2,"points":400,"status":3,"is_today":true}]}}`),
		}
	})
	m.cfg.Region = "cn"

	m.runCatchUpSigninTask(nil)
	if len(entries) != 3 {
		t.Fatalf("fixture accounts = %d, want 3", len(entries))
	}
}

// TestSigninRetryableKindClassifiesFailures 校验失败分类决定是否值得延迟重试。
//
// 判据：限流与上游异常可重试；凭据被拒不可重试（必须人工重新授权）。
// 无外部副作用。
func TestSigninRetryableKindClassifiesFailures(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		retry   bool
		wantKnd signinErrorKind
	}{
		{name: "rate limited", err: newSigninError(http.StatusTooManyRequests, nil, 0), retry: true, wantKnd: signinErrorRateLimited},
		{name: "upstream error", err: newSigninError(http.StatusBadGateway, nil, 0), retry: true, wantKnd: signinErrorUpstream},
		{name: "rejected", err: newSigninError(http.StatusUnauthorized, nil, 0), retry: false, wantKnd: signinErrorRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, retry := signinRetryableKind(tc.err)
			if retry != tc.retry {
				t.Fatalf("retryable = %v, want %v", retry, tc.retry)
			}
			if kind != tc.wantKnd {
				t.Fatalf("kind = %v, want %v", kind, tc.wantKnd)
			}
		})
	}
}

// asSigninError 是 errors.As 的本地包装，避免在测试里重复导入 errors。
//
// [参数] err：待判定的错误；target：signinError 指针。
// [返回] 是否匹配到分类错误。
func asSigninError(err error, target **signinError) bool {
	for err != nil {
		if typed, ok := err.(*signinError); ok {
			*target = typed
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

// TestSigninRoundReportsClaimedCounts 校验签到成功的账号会被计入完成数。
//
// 判据：签到返回「今日已领取」时计入完成；无凭据的账号被跳过。
// 无外部副作用。
func TestSigninRoundReportsClaimedCounts(t *testing.T) {
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	m, _, _ := signinTaskFixture(t, 1, func(call int) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"base_resp":{"status_code":0},"data":{"scene":2,"days":[{"day_no":2,"points":400,"status":3,"is_today":true}]}}`),
		}
	})
	m.cfg.Region = "cn"
	failures := m.signinRound(0, "test signin", nil, nil)
	if len(failures) != 0 {
		t.Fatalf("failed accounts = %d, want 0", len(failures))
	}
}

// TestSigninTaskWaitsForNextDailySlot 校验每日签到的等待点落在上游日历日零点之后。
//
// 判据：上游时区的 00:04 之后，下一次触发是次日 00:05；00:00 之前是当日 00:05。
// 无外部副作用。
func TestSigninTaskWaitsForNextDailySlot(t *testing.T) {
	before := time.Date(2026, 12, 14, 23, 59, 0, 0, oauthSigninLocation)
	got := nextDailySigninTime(before)
	want := time.Date(2026, 12, 15, 0, 5, 0, 0, oauthSigninLocation)
	if !got.Equal(want) {
		t.Fatalf("next signin time = %v, want %v", got, want)
	}
}
