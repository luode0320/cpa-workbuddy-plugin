// checkin.go 实现shangtang每日签到的判定与领取：读取 setting_info 的 daily_point_claim 状态、
// 走 prepare 加 claim 两段式领取、一次性首登奖补偿领取、自动签到与手动签到入口及签到配置读写。
//
// 按 DEC-10：插件侧无法生成 captcha_param（客户端阿里云验证码 SDK 产出），
// 因此 captcha_param 为空时只回报 captcha_required，绝不伪造验证码。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// checkinDailyPreparePath 是每日签到两段式的第一段（空 body 取 claim_token 与 points）。
	checkinDailyPreparePath = "/api/web/points/v2/daily-claim/prepare"
	// checkinDailyClaimPath 是每日签到两段式的第二段（提交 claim_token 与 captcha_param）。
	checkinDailyClaimPath = "/api/web/points/v2/daily-claim"
	// checkinGrantDesktopPath 是一次性首登奖领取端点。
	checkinGrantDesktopPath = "/api/web/desktop/v1/login/points/grant"
	// checkinDateLayout 是签到日期键的布局（本地日期）。
	checkinDateLayout = "2006-01-02"
	// checkinTimeLayout 是签到配置时刻的布局（HH:MM）。
	checkinTimeLayout = "15:04"
	// checkinDefaultTime 是自动签到的缺省时刻。
	checkinDefaultTime = "08:00"
	// checkinStatusClaimed 表示今日已领取。
	checkinStatusClaimed = "claimed"
	// checkinStatusClaimable 表示今日待领取。
	checkinStatusClaimable = "claimable"
	// checkinStatusAlreadyClaimed 是手动签到响应里「今日已领取」的状态文案。
	checkinStatusAlreadyClaimed = "already_claimed"
	// checkinStatusCaptchaRequired 是缺 captcha_param 时的状态文案。
	checkinStatusCaptchaRequired = "captcha_required"
	// checkinStatusDone 是领取成功的状态文案。
	checkinStatusDone = "done"
	// checkinStatusFailed 是领取失败的状态文案。
	checkinStatusFailed = "failed"
	// checkinStatusSkipped 是自动签到跳过的状态文案。
	checkinStatusSkipped = "skipped"
	// checkinErrorCodeCaptchaRequired 是 captcha_param 为空时的错误码。
	checkinErrorCodeCaptchaRequired = "captcha_required"
	// checkinErrorCodeCaptchaInvalid 对应业务码 1000201（验证码无效）。
	checkinErrorCodeCaptchaInvalid = "captcha_invalid"
	// checkinErrorCodeCaptchaUnavailable 对应业务码 1000202（验证码服务不可用）。
	checkinErrorCodeCaptchaUnavailable = "captcha_unavailable"
	// checkinErrorCodeTokenExpired 对应业务码 1000203 与 1000207（令牌过期，清空 claim_token）。
	checkinErrorCodeTokenExpired = "claim_token_expired"
	// checkinErrorCodeAlreadyClaimed 对应业务码 1000204（今日已领取，清空 claim_token）。
	checkinErrorCodeAlreadyClaimed = "already_claimed"
	// checkinErrorCodeProcessing 对应业务码 1000205（处理中）。
	checkinErrorCodeProcessing = "claim_processing"
	// checkinErrorCodeClaimFailed 对应业务码 1000206（领取失败）。
	checkinErrorCodeClaimFailed = "claim_failed"
	// checkinErrorCodeClaimBusy 对应业务码 1000208（忙碌，冷却后不立即重试）。
	checkinErrorCodeClaimBusy = "claim_busy"
	// checkinErrorCodeRequestError 对应业务码 100000（请求体错误）。
	checkinErrorCodeRequestError = "request_body_error"
	// checkinGrantStoppedCredits 是首登奖端点 404 或 410 后记入的永久停试标记（-1）。
	checkinGrantStoppedCredits int64 = -1
	// checkinBusyCooldown 是 1000208 忙碌后的冷却时长。
	checkinBusyCooldown = 5 * time.Minute
)

// errCaptchaRequired 表示本次领取缺少 captcha_param，未向上游发出领取请求。
var errCaptchaRequired = errors.New(checkinErrorCodeCaptchaRequired)

// checkinState 是单个账号的签到状态。
type checkinState struct {
	// Status 是领取状态（claimed、claimable、unknown）。
	Status string
	// Points 是本次可领取或已领取的积分。
	Points int64
	// BusinessDate 是业务日期（上游时间戳换算后的本地日期，缺失时为空串）。
	BusinessDate string
	// LastCheckinDate 是最近一次领取成功的本地日期，缺失时为空串。
	LastCheckinDate string
	// Enabled 表示每日领取活动是否开启。
	Enabled bool
}

// checkinBizResult 是签到业务码映射结果：code 为错误码，message 为可读文案。
type checkinBizResult struct {
	Code    string
	Message string
}

// checkinClaimOutcome 是 performCheckinCall 的结果。
type checkinClaimOutcome struct {
	// Status 是结果状态（done、already_claimed、captcha_required、failed）。
	Status string
	// Code 是错误码，成功时为空。
	Code string
	// Message 是可读文案。
	Message string
	// ClaimToken 是 prepare 阶段拿到的令牌，成功或已领取时保留，失败时按业务码清空。
	ClaimToken string
	// GrantedPoints 是本次领取到的积分。
	GrantedPoints int64
	// AvailablePoints 是领取后的可用积分（上游响应给值时写入快照）。
	AvailablePoints *int64
}

// checkinConfig 是签到配置：只有自动开关与时刻，不保存验证码。
type checkinConfig struct {
	// Auto 是自动签到开关。
	Auto bool
	// Time 是自动签到时刻（HH:MM）。
	Time string
}

var (
	// checkinMu 保护下方签到状态、配置与令牌缓存。
	checkinMu sync.RWMutex
	// checkinConfigNow 是当前签到配置，缺省为自动开启与 08:00。
	checkinConfigNow = checkinConfig{Auto: true, Time: checkinDefaultTime}
	// checkinStates 记录各账号最近一次签到状态，键为账号索引。
	checkinStates = map[string]checkinState{}
	// checkinClaimTokens 记录各账号 prepare 阶段拿到的 claim_token。
	checkinClaimTokens = map[string]string{}
	// checkinBusyUntil 记录各账号 1000208 忙碌后的冷却截止时间。
	checkinBusyUntil = map[string]time.Time{}
	// checkinGrantStopped 记录首登奖端点 404 或 410 后永久停试的账号。
	checkinGrantStopped = map[string]bool{}
	// checkinNow 是签到时间来源，可在测试中替换。
	checkinNow = time.Now
)

// todayKey 返回给定时间在指定时区下的本地日期键（布局 checkinDateLayout）。
// [参数] now：当前时间；loc：目标时区，nil 时按本地时区。
// [返回] string：本地日期键（YYYY-MM-DD）。
// 最近修改时间：2026-12-21；改动原因：TASK-09 统一签到日期键口径。
func todayKey(now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return now.In(loc).Format(checkinDateLayout)
}

// checkinBizMap 把业务码映射为错误码与文案，业务码 1000201 至 1000208 逐个覆盖。
// [参数] bizCode：上游业务码。
// [返回] checkinBizResult：映射结果；未知业务码返回空 Code 与空 Message。
// 最近修改时间：2026-12-21；改动原因：TASK-09 按 DEC-10 映射签到业务码。
func checkinBizMap(bizCode int) checkinBizResult {
	switch bizCode {
	case 100000:
		return checkinBizResult{Code: checkinErrorCodeRequestError, Message: "request body error"}
	case 1000201:
		return checkinBizResult{Code: checkinErrorCodeCaptchaInvalid, Message: "captcha invalid"}
	case 1000202:
		return checkinBizResult{Code: checkinErrorCodeCaptchaUnavailable, Message: "captcha service unavailable"}
	case 1000203:
		return checkinBizResult{Code: checkinErrorCodeTokenExpired, Message: "claim token expired"}
	case 1000204:
		return checkinBizResult{Code: checkinErrorCodeAlreadyClaimed, Message: "already claimed today"}
	case 1000205:
		return checkinBizResult{Code: checkinErrorCodeProcessing, Message: "claim processing"}
	case 1000206:
		return checkinBizResult{Code: checkinErrorCodeClaimFailed, Message: "claim failed"}
	case 1000207:
		return checkinBizResult{Code: checkinErrorCodeTokenExpired, Message: "claim token expired"}
	case 1000208:
		return checkinBizResult{Code: checkinErrorCodeClaimBusy, Message: "claim busy"}
	default:
		return checkinBizResult{}
	}
}

// checkinTokenClearedByBizCode 判断该业务码是否应清空本地 claim_token。
// [参数] bizCode：上游业务码。
// [返回] bool：1000203、1000204、1000207 返回 true。
// 最近修改时间：2026-12-21；改动原因：TASK-09 按 DEC-10 在令牌过期与已领取时清空本地令牌。
func checkinTokenClearedByBizCode(bizCode int) bool {
	return bizCode == 1000203 || bizCode == 1000204 || bizCode == 1000207
}

// fetchCheckinStatus 从 setting_info 读出 daily_point_claim 状态。
// [参数] ctx：请求上下文；auth：账号凭据。
// [返回] checkinState：签到状态；error：积分通道全部失败或响应缺少 daily_point_claim 时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 读取每日领取状态供自动与手动签到判定。
func fetchCheckinStatus(ctx context.Context, auth *storedAuth) (checkinState, error) {
	res, err := fetchUserResource(ctx, auth)
	if err != nil {
		return checkinState{}, err
	}
	if res == nil || res.DailyPointClaim == nil {
		return checkinState{}, fmt.Errorf("checkin status missing daily_point_claim")
	}
	claim := res.DailyPointClaim
	state := checkinState{
		Status:  strings.TrimSpace(claim.Status),
		Points:  claim.Points,
		Enabled: claim.Enabled,
	}
	if claim.BusinessDateTimestamp > 0 {
		state.BusinessDate = todayKey(time.UnixMilli(claim.BusinessDateTimestamp), time.Local)
	}
	if state.Status == checkinStatusClaimed && state.BusinessDate != "" {
		state.LastCheckinDate = state.BusinessDate
	}
	return state, nil
}

// checkinAuthKey 返回账号在签到状态表里的键：优先 user_id，其次文件名主体。
// [参数] sa：账号凭据。
// [返回] string：账号键。
// 最近修改时间：2026-12-21；改动原因：TASK-09 统一签到状态与令牌缓存的键。
func checkinAuthKey(sa *storedAuth) string {
	if sa == nil {
		return ""
	}
	if uid := strings.TrimSpace(sa.UserID); uid != "" {
		return uid
	}
	return strings.TrimSuffix(authFileNameFor(sa), ".json")
}

// storeCheckinState 记录账号最近一次签到状态。
// [参数] key：账号键；state：签到状态。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 供自动签到与手动签到回填状态。
func storeCheckinState(key string, state checkinState) {
	if key == "" {
		return
	}
	checkinMu.Lock()
	checkinStates[key] = state
	checkinMu.Unlock()
}

// checkinStateOf 读取账号最近一次签到状态。
// [参数] key：账号键。
// [返回] checkinState：状态；bool：是否存在。
// 最近修改时间：2026-12-21；改动原因：TASK-09 供状态查询与测试断言。
func checkinStateOf(key string) (checkinState, bool) {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	state, ok := checkinStates[key]
	return state, ok
}

// cachedClaimToken 读取账号缓存的 claim_token。
// [参数] key：账号键。
// [返回] string：缓存的令牌，空串表示没有。
// 最近修改时间：2026-12-21；改动原因：TASK-09 让 prepare 拿到的令牌可跨调用复用。
func cachedClaimToken(key string) string {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	return checkinClaimTokens[key]
}

// setCachedClaimToken 写入或清空账号的 claim_token 缓存。
// [参数] key：账号键；token：令牌，空串表示清空。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 按业务码清空令牌。
func setCachedClaimToken(key, token string) {
	if key == "" {
		return
	}
	checkinMu.Lock()
	if token == "" {
		delete(checkinClaimTokens, key)
	} else {
		checkinClaimTokens[key] = token
	}
	checkinMu.Unlock()
}

// checkinBusyActive 判断账号是否处于 1000208 忙碌冷却期内。
// [参数] key：账号键；now：当前时间。
// [返回] bool：冷却未到期返回 true。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现忙碌冷却、不立即重试。
func checkinBusyActive(key string, now time.Time) bool {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	until, ok := checkinBusyUntil[key]
	return ok && now.Before(until)
}

// markCheckinBusy 记录账号 1000208 忙碌后的冷却截止时间。
// [参数] key：账号键；now：当前时间。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现忙碌冷却。
func markCheckinBusy(key string, now time.Time) {
	if key == "" {
		return
	}
	checkinMu.Lock()
	checkinBusyUntil[key] = now.Add(checkinBusyCooldown)
	checkinMu.Unlock()
}

// clearCheckinBusy 清除账号的忙碌冷却。
// [参数] key：账号键。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 成功领取后解除冷却。
func clearCheckinBusy(key string) {
	if key == "" {
		return
	}
	checkinMu.Lock()
	delete(checkinBusyUntil, key)
	checkinMu.Unlock()
}

// checkinGrantStoppedFor 判断账号是否已对首登奖端点永久停试。
// [参数] key：账号键。
// [返回] bool：停试返回 true。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现首登奖 404 或 410 后永久停试。
func checkinGrantStoppedFor(key string) bool {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	return checkinGrantStopped[key]
}

// markCheckinGrantStopped 记录账号首登奖端点已停试。
// [参数] key：账号键。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现首登奖 404 或 410 后永久停试。
func markCheckinGrantStopped(key string) {
	if key == "" {
		return
	}
	checkinMu.Lock()
	checkinGrantStopped[key] = true
	checkinMu.Unlock()
}

// postCheckinJSON 向签到相关端点发送 POST JSON 请求，返回 HTTP 状态码、业务码、文案与 data 对象。
// [参数] ctx：请求上下文；sa：账号凭据；path：上游路径；payload：请求体（nil 时发送空 body）。
// [返回] int：HTTP 状态码；int：业务码（无则 0）；string：响应文案；map[string]any：data 对象；error：网络或解析错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 统一签到端点的 POST 与业务码解析。
func postCheckinJSON(ctx context.Context, sa *storedAuth, path string, payload any) (int, int, string, map[string]any, error) {
	if sa == nil {
		return 0, 0, "", nil, fmt.Errorf("nil stored auth")
	}
	var bodyReader io.Reader = http.NoBody
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, 0, "", nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	endpoint := strings.TrimRight(upstreamBaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bodyReader)
	if err != nil {
		return 0, 0, "", nil, err
	}
	fp := currentFingerprint()
	deviceID := firstNonEmptyString(strings.TrimSpace(sa.DeviceID), deriveDeviceID(sa.UserID))
	applyWebHeaders(req, fp, deviceID, sa.OfficeIdentity, sa.AccessToken)
	req.Header.Set(headerContentType, jsonContentType)
	req.Header.Set(headerAccept, jsonContentType)
	status, raw, err := doUpstreamJSON(ctx, newUpstreamClient(upstreamTimeout), req)
	if err != nil {
		return status, 0, "", nil, err
	}
	var env struct {
		Code    any            `json:"code"`
		Msg     any            `json:"msg"`
		Message any            `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return status, 0, "", nil, fmt.Errorf("checkin %s decode: %w", path, err)
	}
	bizCode := 0
	if code, ok := jsonIntValue(env.Code); ok {
		bizCode = int(code)
	}
	text := firstNonEmptyString(jsonStringValue(env.Msg), jsonStringValue(env.Message))
	return status, bizCode, text, env.Data, nil
}

// performCheckinCall 执行每日签到两段式领取（prepare 加 claim）。
//
// captchaParam 为空时直接返回 errCaptchaRequired 且不发任何上游请求（DEC-10）。
// 非空时先调 prepare 取 claim_token 与 points，再调 claim 提交 claim_token 与 captcha_param；
// 成功判据为 data.status 等于 claimed 且 data.granted_points 与 data.available_points 为数字。
// [参数] ctx：请求上下文；auth：账号凭据；captchaParam：客户端一次性透传的验证码参数。
// [返回] checkinClaimOutcome：领取结果；error：缺少验证码、网络失败或响应缺字段时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现 DEC-10 的两段式签到领取与业务码映射。
func performCheckinCall(ctx context.Context, auth *storedAuth, captchaParam string) (checkinClaimOutcome, error) {
	captchaParam = strings.TrimSpace(captchaParam)
	if captchaParam == "" {
		return checkinClaimOutcome{Status: checkinStatusCaptchaRequired, Code: checkinErrorCodeCaptchaRequired, Message: "captcha_param is required"}, errCaptchaRequired
	}
	key := checkinAuthKey(auth)
	// 1. 忙碌冷却期内不立即重试。
	if checkinBusyActive(key, checkinNow()) {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimBusy, Message: "claim busy"}, nil
	}
	// 2. 第一段 prepare：空 body 取 claim_token 与 points。
	token := cachedClaimToken(key)
	var preparedPoints int64
	if token == "" {
		status, bizCode, text, data, err := postCheckinJSON(ctx, auth, checkinDailyPreparePath, nil)
		if err != nil {
			return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: redactErrorMessage(err.Error())}, err
		}
		if status != http.StatusOK || bizCode != 0 {
			mapped := checkinBizMap(bizCode)
			if mapped.Code == "" {
				mapped = checkinBizResult{Code: checkinErrorCodeClaimFailed, Message: firstNonEmptyString(text, fmt.Sprintf("http %d", status))}
			}
			if bizCode == 1000208 {
				markCheckinBusy(key, checkinNow())
			}
			return checkinClaimOutcome{Status: checkinStatusFailed, Code: mapped.Code, Message: mapped.Message}, nil
		}
		token = jsonStringValue(data["claim_token"])
		if strings.TrimSpace(token) == "" {
			return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: "prepare missing claim_token"}, fmt.Errorf("checkin prepare missing claim_token")
		}
		if points := jsonInt64Ptr(data, "points"); points != nil {
			preparedPoints = *points
		}
		setCachedClaimToken(key, token)
	}
	// 3. 第二段 claim：提交 claim_token 与 captcha_param。
	payload := map[string]any{
		"claim_token":   token,
		"captcha_param": captchaParam,
	}
	status, bizCode, text, data, err := postCheckinJSON(ctx, auth, checkinDailyClaimPath, payload)
	if err != nil {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: redactErrorMessage(err.Error())}, err
	}
	if bizCode != 0 {
		mapped := checkinBizMap(bizCode)
		if mapped.Code == "" {
			mapped = checkinBizResult{Code: checkinErrorCodeClaimFailed, Message: firstNonEmptyString(text, fmt.Sprintf("http %d", status))}
		}
		if checkinTokenClearedByBizCode(bizCode) {
			setCachedClaimToken(key, "")
		}
		if bizCode == 1000208 {
			markCheckinBusy(key, checkinNow())
		}
		out := checkinClaimOutcome{Status: checkinStatusFailed, Code: mapped.Code, Message: mapped.Message, ClaimToken: token}
		if bizCode == 1000204 {
			out.Status = checkinStatusAlreadyClaimed
			out.ClaimToken = ""
		}
		return out, nil
	}
	if status != http.StatusOK {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: firstNonEmptyString(text, fmt.Sprintf("http %d", status))}, nil
	}
	// 4. 成功判据：data.status 等于 claimed 且 granted_points 与 available_points 为数字。
	if strings.TrimSpace(jsonStringValue(data["status"])) != checkinStatusClaimed {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: "claim status not claimed"}, nil
	}
	granted := jsonInt64Ptr(data, "granted_points")
	available := jsonInt64Ptr(data, "available_points")
	if granted == nil || available == nil {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: "claim missing points fields"}, nil
	}
	clearCheckinBusy(key)
	out := checkinClaimOutcome{
		Status:          checkinStatusDone,
		ClaimToken:      token,
		GrantedPoints:   *granted,
		AvailablePoints: available,
	}
	if out.GrantedPoints == 0 && preparedPoints > 0 {
		out.GrantedPoints = preparedPoints
	}
	return out, nil
}

// claimLoginGrantResult 是一次性首登奖领取结果。
type claimLoginGrantResult struct {
	// Granted 表示上游是否确认已发放。
	Granted bool
	// Points 是发放的积分。
	Points int64
	// Popup 是上游返回的提示文案。
	Popup string
	// Stopped 表示端点返回 404 或 410，已记 -1 并永久停试。
	Stopped bool
	// Message 是可读说明。
	Message string
}

// claimLoginGrantOnce 执行一次性首登奖补偿领取（POST /api/web/desktop/v1/login/points/grant）。
//
// 响应 404 或 410 时记为 -1 并永久停试（DEC-10）；已领取时上游返回 granted 为 false。
// [参数] ctx：请求上下文；auth：账号凭据。
// [返回] claimLoginGrantResult：领取结果；error：网络或解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现一次性首登奖补偿领取与 404/410 停试。
func claimLoginGrantOnce(ctx context.Context, auth *storedAuth) (claimLoginGrantResult, error) {
	key := checkinAuthKey(auth)
	if checkinGrantStoppedFor(key) {
		return claimLoginGrantResult{Stopped: true, Points: checkinGrantStoppedCredits, Message: "login grant disabled for account"}, nil
	}
	status, bizCode, text, data, err := postCheckinJSON(ctx, auth, checkinGrantDesktopPath, nil)
	if err != nil {
		return claimLoginGrantResult{Message: redactErrorMessage(err.Error())}, err
	}
	if status == http.StatusNotFound || status == http.StatusGone {
		markCheckinGrantStopped(key)
		return claimLoginGrantResult{Stopped: true, Points: checkinGrantStoppedCredits, Message: "login grant endpoint unavailable"}, nil
	}
	if status != http.StatusOK || bizCode != 0 {
		return claimLoginGrantResult{Message: firstNonEmptyString(text, fmt.Sprintf("http %d", status))}, nil
	}
	out := claimLoginGrantResult{
		Granted: jsonBoolValue(data["granted"]),
	}
	if popup, ok := data["popup"].(map[string]any); ok && popup != nil {
		if points := jsonInt64Ptr(popup, "points"); points != nil {
			out.Points = *points
		}
		out.Popup = jsonStringValue(popup["title"])
	}
	if out.Granted {
		out.Message = "login grant claimed"
	}
	return out, nil
}

// refreshSnapshotAfterCheckin 在领取成功后刷新积分快照并双落盘。
// [参数] ctx：请求上下文；auth：账号凭据；availableFromClaim：领取响应给出的 available_points，可为 nil。
// [返回] creditSnapshot：刷新后的快照；error：上游读取失败且无响应值时返回错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 签到成功后刷新积分快照（复用 TASK-06 的落盘链路）。
func refreshSnapshotAfterCheckin(ctx context.Context, auth *storedAuth, availableFromClaim *int64) (creditSnapshot, error) {
	key := checkinAuthKey(auth)
	if res, err := fetchUserResource(ctx, auth); err == nil && res != nil {
		snap := creditsSnapshotFromResource(res)
		recordCreditSnapshot(key, snap)
		markCreditSnapshotDirty(key, snap)
		flushCreditsSnapshots()
		return snap, nil
	}
	// 上游积分通道失败时，用领取响应里的 available_points 兜底回填快照。
	if availableFromClaim != nil {
		snap := creditSnapshotFromPoints(availableFromClaim, nil)
		recordCreditSnapshot(key, snap)
		markCreditSnapshotDirty(key, snap)
		flushCreditsSnapshots()
		return snap, nil
	}
	return creditSnapshot{}, fmt.Errorf("checkin snapshot refresh failed")
}

// runAutoCheckin 执行单个账号的自动签到：先查状态，claimed 跳过，claimable 且带 captcha_param 才领取。
// [参数] ctx：请求上下文；auth：账号凭据；captchaParam：客户端透传的验证码参数，空时只回报 captcha_required。
// [返回] checkinClaimOutcome：本次结果；error：查询状态失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现自动签到判定与领取。
func runAutoCheckin(ctx context.Context, auth *storedAuth, captchaParam string) (checkinClaimOutcome, error) {
	key := checkinAuthKey(auth)
	state, err := fetchCheckinStatus(ctx, auth)
	if err != nil {
		return checkinClaimOutcome{Status: checkinStatusFailed, Code: checkinErrorCodeClaimFailed, Message: redactErrorMessage(err.Error())}, err
	}
	storeCheckinState(key, state)
	if state.Status == checkinStatusClaimed {
		return checkinClaimOutcome{Status: checkinStatusSkipped, Message: "already claimed today"}, nil
	}
	if state.Status != checkinStatusClaimable {
		return checkinClaimOutcome{Status: checkinStatusSkipped, Message: "not claimable"}, nil
	}
	if strings.TrimSpace(captchaParam) == "" {
		return checkinClaimOutcome{Status: checkinStatusCaptchaRequired, Code: checkinErrorCodeCaptchaRequired, Message: "captcha_param is required"}, errCaptchaRequired
	}
	outcome, callErr := performCheckinCall(ctx, auth, captchaParam)
	if callErr != nil {
		return outcome, callErr
	}
	if outcome.Status == checkinStatusDone {
		if _, snapErr := refreshSnapshotAfterCheckin(ctx, auth, outcome.AvailablePoints); snapErr == nil {
			state.Status = checkinStatusClaimed
			state.LastCheckinDate = todayKey(checkinNow(), time.Local)
			state.Points = outcome.GrantedPoints
			storeCheckinState(key, state)
		}
	}
	return outcome, nil
}

// handleManualCheckin 处理管理接口 POST /checkin：从请求体读取 auth_index 与一次性 captcha_param。
//
// captcha_param 只透传给上游，不写入配置、不写日志；响应区分 done、already_claimed、captcha_required 与错误码。
// [参数] req：管理请求，Body 可带 auth_index 与 captcha_param。
// [返回] map[string]any：签到结果；缺少 auth_index 或凭据不存在时返回 error 键。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现手动签到入口（对照 workbuddy-ai/checkin.go:207）。
func handleManualCheckin(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex    string `json:"auth_index"`
		CaptchaParam string `json:"captcha_param"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"error": fmt.Sprintf("account not found: %s", authIndex)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	outcome, callErr := performCheckinCall(ctx, sa, body.CaptchaParam)
	if callErr != nil && !errors.Is(callErr, errCaptchaRequired) {
		return map[string]any{
			"auth_index": authIndex,
			"status":     checkinStatusFailed,
			"error":      outcome.Message,
		}
	}
	result := map[string]any{
		"auth_index": authIndex,
		"status":     outcome.Status,
	}
	if outcome.Code != "" {
		result["code"] = outcome.Code
	}
	if outcome.Message != "" {
		result["message"] = outcome.Message
	}
	if outcome.Status == checkinStatusDone {
		result["granted_points"] = outcome.GrantedPoints
		if snap, snapErr := refreshSnapshotAfterCheckin(ctx, sa, outcome.AvailablePoints); snapErr == nil {
			result["credits"] = snap
			state, _ := checkinStateOf(checkinAuthKey(sa))
			state.Status = checkinStatusClaimed
			state.LastCheckinDate = todayKey(checkinNow(), time.Local)
			state.Points = outcome.GrantedPoints
			storeCheckinState(checkinAuthKey(sa), state)
		}
	}
	return result
}

// handleCheckinConfig 处理管理接口 /checkin/config：读写签到配置（只有 checkin_auto 与 checkin_time）。
//
// 配置只保存自动开关与 HH:MM 时刻，不保存验证码；GET 返回当前配置，POST 或 PUT 写入并回读。
// [参数] req：管理请求，Body 可带 checkin_auto 与 checkin_time。
// [返回] map[string]any：写入或读取后的配置与 persistent 标记。
// 最近修改时间：2026-12-21；改动原因：TASK-09 实现签到配置读写（对照 workbuddy-ai/credits_handler.go:140）。
func handleCheckinConfig(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		CheckinAuto *bool  `json:"checkin_auto"`
		CheckinTime string `json:"checkin_time"`
	}
	if len(bytes.TrimSpace(req.Body)) > 0 {
		_ = json.Unmarshal(req.Body, &body)
	}
	checkinMu.Lock()
	if body.CheckinAuto != nil {
		checkinConfigNow.Auto = *body.CheckinAuto
	}
	if trimmed := strings.TrimSpace(body.CheckinTime); trimmed != "" {
		if _, err := time.Parse(checkinTimeLayout, trimmed); err == nil {
			checkinConfigNow.Time = trimmed
		}
	}
	cur := checkinConfigNow
	checkinMu.Unlock()
	return map[string]any{
		"checkin_auto": cur.Auto,
		"checkin_time": cur.Time,
		"persistent":   false,
	}
}

// checkinAutoEnabled 返回自动签到开关。
// [参数] 无。
// [返回] bool：开启返回 true。
// 最近修改时间：2026-12-21；改动原因：TASK-09 供自动签到入口读取开关。
func checkinAutoEnabled() bool {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	return checkinConfigNow.Auto
}

// checkinConfiguredTime 返回自动签到时刻（HH:MM）。
// [参数] 无。
// [返回] string：时刻文本。
// 最近修改时间：2026-12-21；改动原因：TASK-09 供调度读取签到时刻。
func checkinConfiguredTime() string {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	return checkinConfigNow.Time
}
