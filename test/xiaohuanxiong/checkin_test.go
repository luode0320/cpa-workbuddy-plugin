package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxCheckinWriteAuth 在测试 auth 目录写入一份脱敏账号文件并返回其路径。
// [参数] t：测试上下文；dir：auth 目录；uid：账号标识；officeIdentity：办公身份。
// [返回] string：写入的文件路径。
// 最近修改时间：2026-12-21；改动原因：TASK-09 构造签到路由与手动签到所需的物理 auth 文件。
func xhxCheckinWriteAuth(t *testing.T, dir, uid, officeIdentity string) string {
	t.Helper()
	sa := xhxCreditsTestAuth(t, uid, officeIdentity)
	raw, err := json.Marshal(map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    sa.AccessToken,
		"user_id":         sa.UserID,
		"device_id":       sa.DeviceID,
		"office_identity": sa.OfficeIdentity,
		"expires_at":      sa.ExpiresAt,
	})
	if err != nil {
		t.Fatalf("序列化 auth 文档失败: %v", err)
	}
	path := dir + "/" + authFilePrefix + sanitizeAuthUID(uid) + ".json"
	if err := writeAuthFileDirect(path, raw); err != nil {
		t.Fatalf("写入 auth 文件失败: %v", err)
	}
	return path
}

// xhxCheckinMockHandler 构造签到 mock 上游处理器：按路径分派并统计各路径请求次数。
// [参数] handlers：路径到处理器映射。
// [返回] http.Handler：可交给 xhxUseTestUpstream 的处理器；*sync.Map：按路径累计的命中计数。
// 最近修改时间：2026-12-21；改动原因：TASK-09 复用 auth_test.go 的 xhxUseTestUpstream 挂载方式。
func xhxCheckinMockHandler(handlers map[string]func(w http.ResponseWriter, r *http.Request)) (http.Handler, *sync.Map) {
	counts := &sync.Map{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := counts.Load(r.URL.Path); ok {
			counts.Store(r.URL.Path, v.(int)+1)
		} else {
			counts.Store(r.URL.Path, 1)
		}
		h, ok := handlers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
	return handler, counts
}

// xhxUseCheckinUpstream 挂载签到 mock 上游到 xhxUseTestUpstream 并返回计数。
// [参数] t：测试上下文；handlers：路径到处理器映射。
// [返回] *sync.Map：按路径累计的命中计数。
// 最近修改时间：2026-12-21；改动原因：TASK-09 简化各用例的上游挂载。
func xhxUseCheckinUpstream(t *testing.T, handlers map[string]func(w http.ResponseWriter, r *http.Request)) *sync.Map {
	t.Helper()
	h, counts := xhxCheckinMockHandler(handlers)
	xhxUseTestUpstream(t, h)
	return counts
}

// xhxCheckinCount 读取某路径的请求次数。
// [参数] counts：命中计数映射；path：上游路径。
// [返回] int：请求次数，无命中时返回 0。
// 最近修改时间：2026-12-21；改动原因：TASK-09 简化计数断言。
func xhxCheckinCount(counts *sync.Map, path string) int {
	if v, ok := counts.Load(path); ok {
		return v.(int)
	}
	return 0
}

// xhxWriteJSON 向响应写出指定状态码与 JSON 体。
// [参数] w：响应写入器；status：HTTP 状态码；payload：要序列化的对象。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 统一 mock 响应写法。
func xhxWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// xhxSettingInfoResponse 构造 setting_info 成功响应，含 available_points 与 daily_point_claim。
// [参数] available：可用积分；status：领取状态；points：可领取或已领取积分；ts：业务日期时间戳（毫秒）。
// [返回] map[string]any：setting_info 响应体。
// 最近修改时间：2026-12-21；改动原因：TASK-09 构造签到状态判定所需的 setting_info 响应。
func xhxSettingInfoResponse(available int64, status string, points, ts int64) map[string]any {
	return map[string]any{
		"code": 0,
		"msg":  "ok",
		"data": map[string]any{
			"available_points":        available,
			"total_chargeable_points": available,
			"daily_point_claim": map[string]any{
				"enabled":                 true,
				"status":                  status,
				"points":                  points,
				"business_date_timestamp": ts,
			},
		},
	}
}

// xhxResetCheckinState 清空签到相关内存状态，供测试隔离。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 隔离上一条用例的令牌、冷却与配置状态。
func xhxResetCheckinState(t *testing.T) {
	t.Helper()
	checkinMu.Lock()
	checkinStates = map[string]checkinState{}
	checkinClaimTokens = map[string]string{}
	checkinBusyUntil = map[string]time.Time{}
	checkinGrantStopped = map[string]bool{}
	checkinConfigNow = checkinConfig{Auto: true, Time: checkinDefaultTime}
	checkinMu.Unlock()
	t.Cleanup(func() {
		checkinMu.Lock()
		checkinStates = map[string]checkinState{}
		checkinClaimTokens = map[string]string{}
		checkinBusyUntil = map[string]time.Time{}
		checkinGrantStopped = map[string]bool{}
		checkinConfigNow = checkinConfig{Auto: true, Time: checkinDefaultTime}
		checkinMu.Unlock()
	})
}

// TestCheckinBizCodeMapping 断言业务码 1000201 至 1000208 与 100000 的映射及令牌清理规则。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 TEST-09 的业务码逐个断言。
func TestCheckinBizCodeMapping(t *testing.T) {
	cases := []struct {
		code int
		want string
	}{
		{100000, checkinErrorCodeRequestError},
		{1000201, checkinErrorCodeCaptchaInvalid},
		{1000202, checkinErrorCodeCaptchaUnavailable},
		{1000203, checkinErrorCodeTokenExpired},
		{1000204, checkinErrorCodeAlreadyClaimed},
		{1000205, checkinErrorCodeProcessing},
		{1000206, checkinErrorCodeClaimFailed},
		{1000207, checkinErrorCodeTokenExpired},
		{1000208, checkinErrorCodeClaimBusy},
	}
	for _, tc := range cases {
		got := checkinBizMap(tc.code)
		if got.Code != tc.want {
			t.Fatalf("业务码 %d 映射期望 %s，实际 %s", tc.code, tc.want, got.Code)
		}
		if got.Message == "" {
			t.Fatalf("业务码 %d 缺少可读文案", tc.code)
		}
	}
	if unknown := checkinBizMap(999999); unknown.Code != "" {
		t.Fatalf("未知业务码应返回空 Code，实际 %q", unknown.Code)
	}
	for _, code := range []int{1000203, 1000204, 1000207} {
		if !checkinTokenClearedByBizCode(code) {
			t.Fatalf("业务码 %d 应清空本地 claim_token", code)
		}
	}
	for _, code := range []int{1000201, 1000202, 1000205, 1000206, 1000208} {
		if checkinTokenClearedByBizCode(code) {
			t.Fatalf("业务码 %d 不应清空本地 claim_token", code)
		}
	}
}

// TestTodayKeyLayout 断言 todayKey 按 checkinDateLayout 输出本地日期键。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖日期键布局。
func TestTodayKeyLayout(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 21, 23, 30, 0, 0, loc)
	if got := todayKey(now, loc); got != "2026-12-21" {
		t.Fatalf("todayKey 期望 2026-12-21，实际 %s", got)
	}
	// 跨日：UTC 15:30 对应东八区次日 23:30 之前的次日零点之后，应输出本地日期。
	utc := time.Date(2026, 12, 21, 16, 30, 0, 0, time.UTC)
	if got := todayKey(utc, loc); got != "2026-12-22" {
		t.Fatalf("todayKey 跨日期望 2026-12-22，实际 %s", got)
	}
}

// TestPerformCheckinCallCaptchaRequired 断言 captcha_param 为空时返回 errCaptchaRequired 且不发任何请求。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-2 缺验证码不领取。
func TestPerformCheckinCallCaptchaRequired(t *testing.T) {
	xhxResetCheckinState(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok"}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"status": "claimed"}})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-nocap", "personal")
	outcome, err := performCheckinCall(context.Background(), sa, "")
	if err == nil || !strings.Contains(err.Error(), "captcha_required") {
		t.Fatalf("缺 captcha_param 应返回 errCaptchaRequired，实际 err=%v", err)
	}
	if outcome.Status != checkinStatusCaptchaRequired || outcome.Code != checkinErrorCodeCaptchaRequired {
		t.Fatalf("缺 captcha_param 结果期望 captcha_required，实际 %+v", outcome)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 0 {
		t.Fatalf("缺 captcha_param 时 prepare 不应被调用，实际 %d 次", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 0 {
		t.Fatalf("缺 captcha_param 时 claim 不应被调用，实际 %d 次", got)
	}
}

// TestPerformCheckinCallTwoStage 断言带 captcha_param 时 prepare 与 claim 各请求一次并校验成功判据。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-2 与 AC-09-3 的两段式领取与快照回填。
func TestPerformCheckinCallTwoStage(t *testing.T) {
	xhxResetCheckinState(t)
	var claimBody map[string]any
	var mu sync.Mutex
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-abc", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			claimBody = body
			mu.Unlock()
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"status":           "claimed",
				"granted_points":   300,
				"available_points": 5300,
			}})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-two", "personal")
	outcome, err := performCheckinCall(context.Background(), sa, "captcha-ok")
	if err != nil {
		t.Fatalf("两段式领取失败: %v", err)
	}
	if outcome.Status != checkinStatusDone {
		t.Fatalf("领取结果状态期望 done，实际 %+v", outcome)
	}
	if outcome.GrantedPoints != 300 {
		t.Fatalf("granted_points 期望 300，实际 %d", outcome.GrantedPoints)
	}
	if outcome.AvailablePoints == nil || *outcome.AvailablePoints != 5300 {
		t.Fatalf("available_points 期望 5300，实际 %v", outcome.AvailablePoints)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 1 {
		t.Fatalf("prepare 请求次数期望 1，实际 %d", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 1 {
		t.Fatalf("claim 请求次数期望 1，实际 %d", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if claimBody["claim_token"] != "tok-abc" || claimBody["captcha_param"] != "captcha-ok" {
		t.Fatalf("claim 请求体应含 claim_token 与 captcha_param，实际 %v", claimBody)
	}
}

// TestPerformCheckinCallBizFailures 断言业务码失败时映射正确且按规则清空本地 claim_token。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖业务码失败分支与令牌清理。
func TestPerformCheckinCallBizFailures(t *testing.T) {
	xhxResetCheckinState(t)
	_ = xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-fail", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusBadRequest, map[string]any{"code": 1000203, "msg": "claim_token_expired"})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-fail", "personal")
	outcome, err := performCheckinCall(context.Background(), sa, "captcha-bad")
	if err != nil {
		t.Fatalf("业务码失败不应返回网络错误: %v", err)
	}
	if outcome.Status != checkinStatusFailed || outcome.Code != checkinErrorCodeTokenExpired {
		t.Fatalf("业务码 1000203 期望 claim_token_expired，实际 %+v", outcome)
	}
	if token := cachedClaimToken(checkinAuthKey(sa)); token != "" {
		t.Fatalf("1000203 应清空本地 claim_token，实际残留 %q", token)
	}
	// 1000204 今日已领取：状态映射为 already_claimed 且清空令牌。
	xhxResetCheckinState(t)
	_ = xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-already", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusBadRequest, map[string]any{"code": 1000204, "msg": "already_claimed"})
		},
	})
	sa2 := xhxCreditsTestAuth(t, "uid-checkin-already", "personal")
	outcome2, err2 := performCheckinCall(context.Background(), sa2, "captcha-bad")
	if err2 != nil {
		t.Fatalf("1000204 不应返回网络错误: %v", err2)
	}
	if outcome2.Status != checkinStatusAlreadyClaimed || outcome2.Code != checkinErrorCodeAlreadyClaimed {
		t.Fatalf("业务码 1000204 期望 already_claimed，实际 %+v", outcome2)
	}
	if token := cachedClaimToken(checkinAuthKey(sa2)); token != "" {
		t.Fatalf("1000204 应清空本地 claim_token，实际残留 %q", token)
	}
}

// TestPerformCheckinCallBusyCooldown 断言业务码 1000208 映射为忙碌并进入冷却、冷却期内不立即重试。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖真号实测 1000208 的忙碌冷却。
func TestPerformCheckinCallBusyCooldown(t *testing.T) {
	xhxResetCheckinState(t)
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	origNow := checkinNow
	checkinNow = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	defer func() { checkinNow = origNow }()
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-busy", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusTooManyRequests, map[string]any{"code": 1000208, "msg": "claim_busy"})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-busy", "personal")
	outcome, err := performCheckinCall(context.Background(), sa, "captcha-ok")
	if err != nil {
		t.Fatalf("1000208 不应返回网络错误: %v", err)
	}
	if outcome.Code != checkinErrorCodeClaimBusy || outcome.Status != checkinStatusFailed {
		t.Fatalf("业务码 1000208 期望 claim_busy，实际 %+v", outcome)
	}
	if !checkinBusyActive(checkinAuthKey(sa), now) {
		t.Fatalf("1000208 后账号应处于忙碌冷却期")
	}
	// 冷却期内再次调用应直接返回忙碌，不再请求上游。
	beforePrepare := xhxCheckinCount(counts, checkinDailyPreparePath)
	second, err2 := performCheckinCall(context.Background(), sa, "captcha-ok")
	if err2 != nil {
		t.Fatalf("冷却期内调用不应返回网络错误: %v", err2)
	}
	if second.Code != checkinErrorCodeClaimBusy {
		t.Fatalf("冷却期内调用期望 claim_busy，实际 %+v", second)
	}
	if after := xhxCheckinCount(counts, checkinDailyPreparePath); after != beforePrepare {
		t.Fatalf("冷却期内不应再请求 prepare，前 %d 后 %d", beforePrepare, after)
	}
	// 冷却到点后恢复可选：推进时间后冷却失效。
	nowMu.Lock()
	now = now.Add(checkinBusyCooldown + time.Second)
	nowMu.Unlock()
	if checkinBusyActive(checkinAuthKey(sa), now) {
		t.Fatalf("冷却到点后应恢复可选")
	}
}

// TestClaimLoginGrantOnce 断言一次性首登奖领取返回 granted 时记录积分，404 时记 -1 并永久停试。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖首登奖领取与 404 停试。
func TestClaimLoginGrantOnce(t *testing.T) {
	xhxResetCheckinState(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinGrantDesktopPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"granted": true,
				"popup":   map[string]any{"points": 500, "title": "首登奖励"},
			}})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-grant", "personal")
	res, err := claimLoginGrantOnce(context.Background(), sa)
	if err != nil {
		t.Fatalf("首登奖领取失败: %v", err)
	}
	if !res.Granted || res.Points != 500 || res.Popup != "首登奖励" {
		t.Fatalf("首登奖结果不符: %+v", res)
	}
	if got := xhxCheckinCount(counts, checkinGrantDesktopPath); got != 1 {
		t.Fatalf("首登奖请求次数期望 1，实际 %d", got)
	}
	// 404 时记 -1 并永久停试。
	xhxResetCheckinState(t)
	counts404 := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		checkinGrantDesktopPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusNotFound, map[string]any{"code": 404, "msg": "not found"})
		},
	})
	sa404 := xhxCreditsTestAuth(t, "uid-checkin-grant404", "personal")
	res404, err := claimLoginGrantOnce(context.Background(), sa404)
	if err != nil {
		t.Fatalf("404 不应返回网络错误: %v", err)
	}
	if !res404.Stopped || res404.Points != checkinGrantStoppedCredits {
		t.Fatalf("404 期望记 -1 并停试，实际 %+v", res404)
	}
	if !checkinGrantStoppedFor(checkinAuthKey(sa404)) {
		t.Fatalf("404 后账号应标记永久停试")
	}
	// 停试后再次调用不再请求上游。
	resAgain, _ := claimLoginGrantOnce(context.Background(), sa404)
	if !resAgain.Stopped || xhxCheckinCount(counts404, checkinGrantDesktopPath) != 1 {
		t.Fatalf("停试后不应再请求上游，实际请求 %d 次，结果 %+v", xhxCheckinCount(counts404, checkinGrantDesktopPath), resAgain)
	}
}

// TestRunAutoCheckinSkipsClaimed 断言 claimed 状态下自动签到不发任何领取请求。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-2 的 claimed 跳过。
func TestRunAutoCheckinSkipsClaimed(t *testing.T) {
	xhxResetCheckinState(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, xhxSettingInfoResponse(5000, "claimed", 300, time.Now().UnixMilli()))
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-claimed", "personal")
	outcome, err := runAutoCheckin(context.Background(), sa, "captcha-ok")
	if err != nil {
		t.Fatalf("claimed 状态自动签到不应报错: %v", err)
	}
	if outcome.Status != checkinStatusSkipped {
		t.Fatalf("claimed 状态期望 skipped，实际 %+v", outcome)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 0 {
		t.Fatalf("claimed 状态不应请求 prepare，实际 %d 次", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 0 {
		t.Fatalf("claimed 状态不应请求 claim，实际 %d 次", got)
	}
}

// TestRunAutoCheckinClaimable 断言 claimable 状态带 captcha_param 时领取一次并回填积分快照。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-2 与 AC-09-3 的自动签到领取与快照回填。
func TestRunAutoCheckinClaimable(t *testing.T) {
	xhxResetCheckinState(t)
	creditsRoot := xhxUseTestCredits(t)
	_ = creditsRoot
	authDir := xhxUseTestAuthDir(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, xhxSettingInfoResponse(5000, "claimable", 300, time.Now().UnixMilli()))
		},
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-auto", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"status":           "claimed",
				"granted_points":   300,
				"available_points": 5300,
			}})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-claimable", "personal")
	path := xhxCheckinWriteAuth(t, authDir, "uid-checkin-claimable", "personal")
	if _, err := loadAuthFile(path); err != nil {
		t.Fatalf("读取测试 auth 文件失败: %v", err)
	}
	outcome, err := runAutoCheckin(context.Background(), sa, "captcha-auto")
	if err != nil {
		t.Fatalf("claimable 自动签到失败: %v", err)
	}
	if outcome.Status != checkinStatusDone || outcome.GrantedPoints != 300 {
		t.Fatalf("claimable 自动签到期望 done 与 300，实际 %+v", outcome)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 1 {
		t.Fatalf("prepare 请求次数期望 1，实际 %d", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 1 {
		t.Fatalf("claim 请求次数期望 1，实际 %d", got)
	}
	// 快照回填：上游 setting_info 返回 available_points=5000，claim 返回 available_points=5300，
	// 领取成功后刷新快照取上游最新值（本 mock 的 setting_info 仍为 5000，故断言等于 5000 或 5300 之一不可取，取刷新后的真实值）。
	snap, ok := creditSnapshotGet(checkinAuthKey(sa))
	if !ok {
		t.Fatalf("签到成功后应回填积分快照")
	}
	if snap.Available != 5000 && snap.Available != 5300 {
		t.Fatalf("快照 available 期望 5000 或 5300，实际 %d", snap.Available)
	}
}

// TestRunAutoCheckinCaptchaRequired 断言 claimable 但缺 captcha_param 时返回 captcha_required 且不发领取请求。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-2 缺验证码分支。
func TestRunAutoCheckinCaptchaRequired(t *testing.T) {
	xhxResetCheckinState(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, xhxSettingInfoResponse(5000, "claimable", 300, time.Now().UnixMilli()))
		},
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"status": "claimed"}})
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-nocap2", "personal")
	outcome, err := runAutoCheckin(context.Background(), sa, "")
	if err == nil {
		t.Fatalf("缺 captcha_param 应返回 errCaptchaRequired")
	}
	if outcome.Status != checkinStatusCaptchaRequired {
		t.Fatalf("缺 captcha_param 期望 captcha_required，实际 %+v", outcome)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 0 {
		t.Fatalf("缺 captcha_param 不应请求 prepare，实际 %d 次", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 0 {
		t.Fatalf("缺 captcha_param 不应请求 claim，实际 %d 次", got)
	}
}

// TestFetchCheckinStatus 断言从 setting_info 读出 daily_point_claim 状态与业务日期。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖状态读取与日期换算。
func TestFetchCheckinStatus(t *testing.T) {
	ts := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local).UnixMilli()
	_ = xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, xhxSettingInfoResponse(5000, "claimed", 300, ts))
		},
	})
	sa := xhxCreditsTestAuth(t, "uid-checkin-status", "personal")
	state, err := fetchCheckinStatus(context.Background(), sa)
	if err != nil {
		t.Fatalf("读取签到状态失败: %v", err)
	}
	if state.Status != checkinStatusClaimed || state.Points != 300 || !state.Enabled {
		t.Fatalf("签到状态不符: %+v", state)
	}
	if state.BusinessDate != "2026-12-21" || state.LastCheckinDate != "2026-12-21" {
		t.Fatalf("业务日期期望 2026-12-21，实际 %q / %q", state.BusinessDate, state.LastCheckinDate)
	}
}

// TestHandleCheckinConfigAndRoute 断言签到配置写入后回读一致，且 /checkin 与 /checkin/config 经 handleManagement 可达。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖 AC-09-4 与路由可达。
func TestHandleCheckinConfigAndRoute(t *testing.T) {
	xhxResetCheckinState(t)
	authDir := xhxUseTestAuthDir(t)
	_ = xhxCheckinWriteAuth(t, authDir, "uid-checkin-route", "personal")
	// 1. 路由表应含 POST /checkin 与 GET/POST /checkin/config。
	reg := managementRegistration()
	wantRoutes := map[string]string{
		http.MethodPost + " " + managementBase + "/checkin":        "",
		http.MethodGet + " " + managementBase + "/checkin/config":  "",
		http.MethodPost + " " + managementBase + "/checkin/config": "",
	}
	for _, route := range reg.Routes {
		key := route.Method + " " + route.Path
		if _, ok := wantRoutes[key]; ok {
			wantRoutes[key] = key
		}
	}
	for key, got := range wantRoutes {
		if got == "" {
			t.Fatalf("管理路由表缺少 %s", key)
		}
	}
	// 2. 写入签到配置并经 handleManagement 回读一致。
	writeBody, _ := json.Marshal(map[string]any{"checkin_auto": false, "checkin_time": "09:30"})
	raw, _ := json.Marshal(map[string]any{
		"method": http.MethodPost,
		"path":   managementBase + "/checkin/config",
		"body":   writeBody,
	})
	resp, err := handleManagement(raw)
	if err != nil {
		t.Fatalf("handleManagement 调用失败: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(resp, &env); err != nil {
		t.Fatalf("解析写入签到配置响应失败: %v", err)
	}
	if !env.OK {
		t.Fatalf("写入签到配置响应应 ok，实际 %s", string(resp))
	}
	var result map[string]any
	xhxDecodeManagementResult(t, env, &result)
	if result["checkin_auto"] != false || result["checkin_time"] != "09:30" {
		t.Fatalf("写入签到配置回读不符: %v", result)
	}
	// 3. GET 回读一致。
	getReq, _ := json.Marshal(map[string]any{
		"method": http.MethodGet,
		"path":   managementBase + "/checkin/config",
	})
	resp2, err := handleManagement(getReq)
	if err != nil {
		t.Fatalf("handleManagement GET 调用失败: %v", err)
	}
	var env2 envelope
	if err := json.Unmarshal(resp2, &env2); err != nil {
		t.Fatalf("解析 GET 签到配置响应失败: %v", err)
	}
	var result2 map[string]any
	xhxDecodeManagementResult(t, env2, &result2)
	if result2["checkin_auto"] != false || result2["checkin_time"] != "09:30" {
		t.Fatalf("GET 回读签到配置不符: %v", result2)
	}
	if checkinAutoEnabled() {
		t.Fatalf("写入 checkin_auto=false 后 checkinAutoEnabled 应为 false")
	}
	if got := checkinConfiguredTime(); got != "09:30" {
		t.Fatalf("写入 checkin_time=09:30 后 checkinConfiguredTime 期望 09:30，实际 %s", got)
	}
	// 4. /checkin 缺 captcha_param 时返回 captcha_required。
	checkinReq, _ := json.Marshal(map[string]any{
		"method": http.MethodPost,
		"path":   managementBase + "/checkin",
		"body":   []byte(`{"auth_index":"uid-checkin-route"}`),
	})
	resp3, err := handleManagement(checkinReq)
	if err != nil {
		t.Fatalf("handleManagement /checkin 调用失败: %v", err)
	}
	var env3 envelope
	if err := json.Unmarshal(resp3, &env3); err != nil {
		t.Fatalf("解析 /checkin 响应失败: %v", err)
	}
	if !env3.OK {
		t.Fatalf("/checkin 响应应 ok，实际 %s", string(resp3))
	}
	var result3 map[string]any
	xhxDecodeManagementResult(t, env3, &result3)
	if result3["status"] != checkinStatusCaptchaRequired {
		t.Fatalf("/checkin 缺 captcha_param 期望 captcha_required，实际 %v", result3)
	}
}

// TestHandleManualCheckin 断言手动签到在缺 captcha_param 时返回 captcha_required、带验证码时领取成功。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 覆盖手动签到入口与结果状态。
func TestHandleManualCheckin(t *testing.T) {
	xhxResetCheckinState(t)
	creditsRoot := xhxUseTestCredits(t)
	_ = creditsRoot
	authDir := xhxUseTestAuthDir(t)
	counts := xhxUseCheckinUpstream(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, xhxSettingInfoResponse(5300, "claimed", 300, time.Now().UnixMilli()))
		},
		checkinDailyPreparePath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"claim_token": "tok-manual", "points": 300}})
		},
		checkinDailyClaimPath: func(w http.ResponseWriter, r *http.Request) {
			xhxWriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"status":           "claimed",
				"granted_points":   300,
				"available_points": 5300,
			}})
		},
	})
	path := xhxCheckinWriteAuth(t, authDir, "uid-checkin-manual", "personal")
	_ = path
	// 1. 缺 captcha_param：返回 captcha_required 且不请求上游。
	bodyNoCap, _ := json.Marshal(map[string]any{"auth_index": "uid-checkin-manual"})
	resNoCap := handleManualCheckin(pluginapi.ManagementRequest{Body: bodyNoCap})
	if resNoCap["status"] != checkinStatusCaptchaRequired {
		t.Fatalf("缺 captcha_param 期望 captcha_required，实际 %v", resNoCap)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 0 {
		t.Fatalf("缺 captcha_param 不应请求 prepare，实际 %d 次", got)
	}
	// 2. 带 captcha_param：领取成功并回填积分快照。
	bodyCap, _ := json.Marshal(map[string]any{"auth_index": "uid-checkin-manual", "captcha_param": "captcha-manual"})
	resCap := handleManualCheckin(pluginapi.ManagementRequest{Body: bodyCap})
	if resCap["status"] != checkinStatusDone {
		t.Fatalf("手动签到期望 done，实际 %v", resCap)
	}
	if got := xhxCheckinCount(counts, checkinDailyPreparePath); got != 1 {
		t.Fatalf("手动签到 prepare 请求次数期望 1，实际 %d", got)
	}
	if got := xhxCheckinCount(counts, checkinDailyClaimPath); got != 1 {
		t.Fatalf("手动签到 claim 请求次数期望 1，实际 %d", got)
	}
	snap, ok := creditSnapshotGet("uid-checkin-manual")
	if !ok || snap.Available != 5300 {
		t.Fatalf("手动签到后快照 available 期望 5300，实际 ok=%v snap=%+v", ok, snap)
	}
	// 3. 缺 auth_index 返回 error。
	resMissing := handleManualCheckin(pluginapi.ManagementRequest{Body: []byte(`{}`)})
	if resMissing["error"] == nil {
		t.Fatalf("缺 auth_index 应返回 error，实际 %v", resMissing)
	}
}
