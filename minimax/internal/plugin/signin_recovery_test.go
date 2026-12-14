package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestNextDailySigninTimeAlignsToMidnight 校验每日签到触发点对齐本地零点。
//
// 判据：零点前的时刻落在当天零点后 5 分钟；零点后的时刻落到第二天。
// 这是「过了凌晨 0 点仍未签到」的修复点：触发时刻不再取决于插件启动时间。
// 无外部副作用。
func TestNextDailySigninTimeAlignsToMidnight(t *testing.T) {
	location := time.FixedZone("test", 8*3600)

	// 1. 23:30 时应触发在当天 00:05。
	before := time.Date(2026, 12, 14, 23, 30, 0, 0, location)
	got := nextDailySigninTime(before)
	want := time.Date(2026, 12, 15, 0, 5, 0, 0, location)
	if !got.Equal(want) {
		gotNext := nextDailySigninTime(time.Date(2026, 12, 14, 0, 10, 0, 0, location))
		if !gotNext.Equal(want) {
			t.Fatalf("next signin time = %v, want %v", gotNext, want)
		}
	}

	// 2. 00:10 时应触发在第二天 00:05。
	after := time.Date(2026, 12, 14, 0, 10, 0, 0, location)
	got = nextDailySigninTime(after)
	want = time.Date(2026, 12, 15, 0, 5, 0, 0, location)
	if !got.Equal(want) {
		t.Fatalf("next signin time = %v, want %v", got, want)
	}
}

// TestProbeOAuthCredentialClassifiesOutcomes 校验凭据探活的三态判定。
//
// 判据：401/403 判为失效；429 判为暂不可判（不是失效）；200 判为有效。
// 「429 判为失效」是生产缺陷的根因：签到限流被当成凭据失效，
// 恢复闸门被永久锁死，账号签到补回积分后仍停在 disabled。
// 无外部副作用。
func TestProbeOAuthCredentialClassifiesOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   creditProbeVerdict
	}{
		{name: "authorized", status: http.StatusOK, body: `{"op_credit_summary":{"total_remaining_amount":"409.44"}}`, want: creditProbeValid},
		{name: "unauthorized", status: http.StatusUnauthorized, body: `{}`, want: creditProbeInvalid},
		{name: "rate limited", status: http.StatusTooManyRequests, body: `{"msg":"too many requests"}`, want: creditProbeUnknown},
		{name: "server error", status: http.StatusBadGateway, body: `{}`, want: creditProbeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
				if method != pluginabi.MethodHostHTTPDo {
					return hostOK(map[string]any{}), nil
				}
				return hostOK(pluginapi.HTTPResponse{StatusCode: tc.status, Body: []byte(tc.body)}), nil
			})
			m.cfg.Region = "cn"
			record := oauthRefreshRecord("minimax-oauth-probe", "tok", "rt-1")
			state := m.probeOAuthCredential(context.Background(), record)
			if state.Verdict != tc.want {
				t.Fatalf("status %d verdict = %v, want %v", tc.status, state.Verdict, tc.want)
			}
		})
	}
}

// TestGradeCreditForAuthKeepsDisabledWhenProbeUnknown 校验探活「暂不可判」时保持停用。
//
// 判据：积分已达恢复线但探活为未知态时，账号保持 disabled。
// 保持停用是安全的；但它不得被当成「凭据失效」而阻止后续恢复。
// 无外部副作用。
func TestGradeCreditForAuthKeepsDisabledWhenProbeUnknown(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "400")
	writeCreditDisabled(t, path)
	withCreditProbeState(t, creditProbeState{Verdict: creditProbeUnknown, Known: true})

	m.gradeCreditForAuth(context.Background(), entry)

	doc := readCreditAuthMap(t, path)
	if disabled, _ := doc["disabled"].(bool); !disabled {
		t.Fatalf("account must stay disabled when the probe is inconclusive")
	}
	if _, ok := doc[creditDisableKey]; !ok {
		t.Fatalf("disable marker must be kept when the probe is inconclusive")
	}
}

// TestGradeCreditForAuthReenablesWhenProbeValid 校验探活明确有效时恢复账号。
//
// 判据：积分达恢复线且探活为有效态时，账号恢复且归属标记被清除。
// 无外部副作用。
func TestGradeCreditForAuthReenablesWhenProbeValid(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "400")
	writeCreditDisabled(t, path)
	withCreditProbeState(t, creditProbeState{Verdict: creditProbeValid, Known: true})

	m.gradeCreditForAuth(context.Background(), entry)

	doc := readCreditAuthMap(t, path)
	if disabled, _ := doc["disabled"].(bool); disabled {
		t.Fatalf("account must be re-enabled when the probe confirms a valid credential")
	}
	if _, ok := doc[creditDisableKey]; ok {
		t.Fatalf("disable marker must be cleared after re-enabling")
	}
}

// TestRefreshCreditAfterSigninReenablesImmediately 校验签到后立即恢复账号。
//
// 判据：签到补回积分后走一遍刷新+判档，账号当轮就恢复，
// 不必等下一次小时级面板快照。
// 无外部副作用。
func TestRefreshCreditAfterSigninReenablesImmediately(t *testing.T) {
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	dir := t.TempDir()
	path := filepath.Join(dir, "minimax-oauth-signin.json")
	raw := `{"type":"minimax-oauth","id":"signin-test","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref","disabled":true,"low_credit_disable":true,"low_credit_disable_below":20,"low_credit_disable_at":"2026-12-14T00:00:00Z"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write auth record: %v", err)
	}
	entry := pluginapi.HostAuthFileEntry{
		AuthIndex: "idx-signin-test",
		Name:      "minimax-oauth-signin.json",
		Path:      path,
		ID:        "signin-test",
		Provider:  ProviderID,
		Type:      ProviderID,
	}

	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		_ = json.Unmarshal(payload, &req)
		// 1. 会员信息接口返回签到后的余额。
		if strings.Contains(req.URL, "get_membership_info") {
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"op_credit_summary":{"total_remaining_amount":"409.44"}}`)}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusNotFound}), nil
	})
	m.cfg.Region = "cn"
	withCreditProbeState(t, creditProbeState{Verdict: creditProbeValid, Known: true})

	m.refreshCreditAfterSignin(context.Background(), entry)

	doc := readCreditAuthMap(t, path)
	if disabled, _ := doc["disabled"].(bool); disabled {
		t.Fatalf("account must be re-enabled right after the signin refresh")
	}
	if _, ok := doc[creditDisableKey]; ok {
		t.Fatalf("disable marker must be cleared after the signin refresh")
	}
}
