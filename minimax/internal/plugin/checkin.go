package plugin

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// 本文件实现 MiniMax Code 的每日签到。
//
// 端点、参数与客户端签名头全部取自 MiniMax Code 官方开源仓库
// （MiniMax-AI/MiniMax-Code）：
//   - packages/tui/src/checkin/http-gateway.ts：
//     GET  /minimax-cloud/api/v1/signin/status
//     POST /minimax-cloud/api/v1/signin/claim
//   - packages/tui/src/runtime/public-gateway.ts：
//     网关 agent.minimaxi.com（国内）/ agent.minimax.io（国际），
//     查询参数 device_platform=web、biz_id=3、app_id=3001、version_code=22201、
//     is_desktop=1、browser_name=mcode、client=mcode 等；
//     签名头 yy / x-timestamp / x-signature 由官方源码中的固定字面量拼出。
//
// 官方注释明确说明：yy / x-signature 是「标记请求来自第一方 MiniMax 客户端」的
// 归属头，跨客户端共享、不是凭据也不是安全边界；真正的授权是同一请求上的
// Authorization: Bearer。因此这里按官方常量原样复现，不额外伪造用户身份。
//
// 签到额度规则（官方口径）：每日 400 积分，第 4/7 天 1000 积分，积分 30 天有效。

const (
	// signinStatusPath / signinClaimPath 是签到查询与领取接口。
	signinStatusPath = "/minimax-cloud/api/v1/signin/status"
	signinClaimPath  = "/minimax-cloud/api/v1/signin/claim"

	// signinGatewayCN / signinGatewayGlobal 是两个区域的签到网关。
	signinGatewayCN     = "https://agent.minimaxi.com"
	signinGatewayGlobal = "https://agent.minimax.io"

	// xSignatureSalt 是官方源码 x-signature 拼接中的固定片段（协议常量）。
	xSignatureSalt = "I*7Cf%WZ#S&%1RlZJ&C2"
	// yySuffix 是官方源码 yy 头拼接的固定后缀（协议常量）。
	yySuffix = "ooui"
	// signinRequestTimeout 限定单次签到请求。
	signinRequestTimeout = 20 * time.Second
)

// signinGateway 返回区域对应的签到网关。
// [参数] region：global 或 cn。
// [返回] 网关基址。
func signinGateway(region string) string {
	if region == config.RegionCN {
		return signinGatewayCN
	}
	return signinGatewayGlobal
}

// md5Hex 计算 md5 十六进制串，供签名头使用。
func md5Hex(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

// signinURL 构造带官方查询参数的签到地址。
// [参数] region、path、realUserID、now。
// [返回] 完整 URL。
func signinURL(region, path, realUserID string, now time.Time) string {
	lang := "en"
	if region == config.RegionCN {
		lang = "zh"
	}
	q := url.Values{}
	q.Set("device_platform", "web")
	q.Set("biz_id", "3")
	q.Set("app_id", "3001")
	q.Set("version_code", "22201")
	q.Set("is_desktop", "1")
	q.Set("desktop_version", "1.0.0")
	q.Set("unix", fmt.Sprint(now.UnixMilli()))
	q.Set("timezone_offset", "28800")
	q.Set("sys_language", lang)
	q.Set("lang", lang)
	q.Set("device_id", "0")
	q.Set("os_name", "linux")
	q.Set("browser_name", "mcode")
	q.Set("user_id", strings.TrimSpace(realUserID))
	q.Set("client", "mcode")
	return signinGateway(region) + path + "?" + q.Encode()
}

// signinHeaders 按官方算法构造签到请求头。
// [参数] pathWithSearch：路径加查询串；body：请求体（GET 为空串、POST 为 "{}"）；accessToken；now。
// [返回] 完整请求头。
func signinHeaders(pathWithSearch, body, accessToken string, now time.Time) http.Header {
	signatureBody := body
	yyBody := body
	if yyBody == "" {
		yyBody = "{}"
	}
	second := now.Unix()
	h := http.Header{}
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", "MiniMaxCode")
	h.Set("Authorization", "Bearer "+accessToken)
	// 官方公式：md5(encodeURIComponent(path+search) + "_" + body + md5(ms) + "ooui")，
	// encodeURIComponent 只作用于 path+search，body 后续原样拼接。
	h.Set("yy", md5Hex(url.QueryEscape(pathWithSearch)+"_"+yyBody+md5Hex(fmt.Sprint(now.UnixMilli()))+yySuffix))
	h.Set("x-timestamp", fmt.Sprint(second))
	h.Set("x-signature", md5Hex(fmt.Sprint(second)+xSignatureSalt+signatureBody))
	return h
}

// signinPanel 是签到状态的归一化视图。
type signinPanel struct {
	Claimable    bool   `json:"claimable"`
	ClaimedToday bool   `json:"claimed_today"`
	DayNo        int    `json:"day_no,omitempty"`
	Points       int    `json:"points,omitempty"`
	Message      string `json:"message,omitempty"`
}

// signinEnvelope 是签到接口的通用响应外壳。
type signinEnvelope struct {
	BaseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
	Data json.RawMessage `json:"data"`
}

// fetchSignin 调用签到接口。
//
// 三处关键行为（2026-12-14 修复）：
//
//  1. 走共享限速器：签到接口会被自动任务、手动签到入口、面板额度兜底
//     与凭据探活共同调用，各链路自带节流等于没有节流。生产实测全池并发
//     领取会触发 23/50 个 429，逐账号串行后只剩 4 个。
//  2. 429 按限流处理并退避重试：429 只说明「此刻被限流」，不代表账号失效。
//     此前 429 直接转成一句「签到请求失败（http 429）」，不重试、不退避、
//     不读响应体，签到失败的账号当天永远补不回积分。
//  3. 保留响应体摘要与 Retry-After：上游若给出建议等待时长就优先采用。
//
// [参数] ctx：调用上下文；record：授权账号凭据；claim：true 表示领取。
// [返回] 归一化后的签到状态。
// 最近修改时间：2026-12-14 04:20:00；改动原因：接入共享限速器、429 退避重试，
// 并保留上游响应体与 Retry-After 用于错误分级。
func (m *Manager) fetchSignin(ctx context.Context, record authRecord, claim bool) (signinPanel, error) {
	if record.AccessToken == "" {
		return signinPanel{}, errors.New("该账号不是登录授权账号，无法签到")
	}
	do := m.hostDoFunc()
	if do == nil {
		return signinPanel{}, errors.New("宿主 HTTP 通道不可用")
	}
	// 1. 令牌临近到期或距上次续期满一天时先续期。
	record = m.ensureOAuthToken(ctx, record)
	now := time.Now()
	path := signinStatusPath
	method := http.MethodGet
	body := ""
	if claim {
		path = signinClaimPath
		method = http.MethodPost
		body = "{}"
	}
	full := signinURL(record.Region, path, record.RealUserID, now)
	parsed, err := url.Parse(full)
	if err != nil {
		return signinPanel{}, errors.New("签到地址构造失败")
	}
	// 2. 同一请求可按不同令牌重发，供续期后重试一次。
	send := func(accessToken string) (pluginapi.HTTPResponse, error) {
		reqCtx, cancel := context.WithTimeout(ctx, signinRequestTimeout)
		defer cancel()
		req := pluginapi.HTTPRequest{Method: method, URL: full, Headers: signinHeaders(parsed.RequestURI(), body, accessToken, now)}
		if body != "" {
			req.Body = []byte(body)
		}
		return do(reqCtx, req)
	}
	// 3. 发请求前占用共享限速器的串行闸门，请求结束后归还。
	//    闸门是占用式的：拿到的令牌必须归还，否则整条签到链路会卡死。
	if err := signinLimiterFn(ctx); err != nil {
		return signinPanel{}, err
	}
	defer signinLimiterReleaseFn()
	resp, err := send(record.AccessToken)
	if err != nil {
		return signinPanel{}, errors.New("签到请求失败：无法连接网关")
	}
	// 4. 上游拒绝令牌时续期一次并重试，续期失败才提示重新授权。
	//
	//    重试必须复用当前闸门槽位，不能再调 acquire：
	//    闸门是非重入的，第一次 acquire 已经拿到闸门，
	//    再 acquire 会永久阻塞到 ctx 超时（2026-12-14 整包测试实测卡死）。
	if isOAuthRejected(resp.StatusCode) {
		refreshed, ok := m.renewOAuthTokenForRetry(ctx, record)
		if !ok {
			return signinPanel{}, errOAuthExpired
		}
		if err := signinLimiterWaitFn(ctx); err != nil {
			return signinPanel{}, err
		}
		resp, err = send(refreshed.AccessToken)
		if err != nil {
			return signinPanel{}, errors.New("签到请求失败：无法连接网关")
		}
		if isOAuthRejected(resp.StatusCode) {
			return signinPanel{}, errOAuthExpired
		}
	}
	// 5. 429 是突发限流：退避后重试，仍失败才按「限流」分类返回。
	//
	//    退避期间同样保持闸门槽位：重试与其它账号的签到请求重叠
	//    会再次触发上游限流，等于把一次限流放大成多次。
	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := parseRetryAfter(resp.Headers.Get("Retry-After"))
		for attempt := 1; attempt <= signinMaxRetries; attempt++ {
			delay := signinRetryDelay(attempt, retryAfter)
			debugTrace("signin rate limited, retry in %v attempt=%d", delay, attempt)
			if err := signinLimiterBackoffFn(ctx, delay); err != nil {
				return signinPanel{}, err
			}
			// 退避一次等待（backoff 已包含退避时长），不再叠加等待。
			// 补齐最小间隔：重试也是一次独立请求，不能与上一次重叠。
			if err := signinLimiterWaitFn(ctx); err != nil {
				return signinPanel{}, err
			}
			resp, err = send(record.AccessToken)
			if err != nil {
				return signinPanel{}, errors.New("签到请求失败：无法连接网关")
			}
			if resp.StatusCode != http.StatusTooManyRequests {
				break
			}
			retryAfter = parseRetryAfter(resp.Headers.Get("Retry-After"))
		}
	}
	if resp.StatusCode >= 400 {
		return signinPanel{}, newSigninError(resp.StatusCode, resp.Body, parseRetryAfter(resp.Headers.Get("Retry-After")))
	}
	var env signinEnvelope
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		return signinPanel{}, errors.New("签到响应格式无法解析")
	}
	if env.BaseResp.StatusCode != 0 {
		return signinPanel{}, fmt.Errorf("签到失败：%s", orDefaultStr(env.BaseResp.StatusMsg, "上游返回错误"))
	}
	return normalizeSignin(env.Data, claim), nil
}

// normalizeSignin 把上游 data 归一化成面板视图。
//
// 上游真实结构（2026-12-13 生产实测 49 个账号逐个取证）：
//
//	{
//	  "scene": 2,
//	  "days": [
//	    {"day_no":1,"points":400,"status":3,"is_today":false},
//	    {"day_no":2,"points":400,"status":2,"is_today":true},
//	    ...
//	  ]
//	}
//
// 即「未来 7 天的签到奖励日历」，每个 day 带当天可领积分、领取状态与是否今天。
// 之前本函数按顶层 {claimable, claimed_today, day_no, points} 解析，
// 这些顶层字段上游一个都没有，于是恒返回零值：
//   - 面板永远显示「未签到 / 无积分」；
//   - oauth_quota.go 的签到积分兜底（snapshot.Credit = "%d 积分"）恒不触发；
//   - claim 成功后虽然强行置 ClaimedToday，但 Claimable/Points/DayNo 全是假的。
//
// 状态码语义（生产实测）：
//   - status=1 未领取（未来日期）
//   - status=2 今日可领取
//   - status=3 已领取
//
// scene 为空表示该账号没有签到日历（生产 49 个账号里有 23 个如此）。
//
// [参数] raw：上游 data 段；claim：是否为领取请求。
// [返回] 归一化结果；字段缺失时按不可领取处理。
// 最近修改时间：2026-12-13 23:55:00；改动原因：按上游真实 {scene,days[]} 结构重写解析，
// 修复签到状态、面板积分显示与积分兜底三处恒空的死代码。
func normalizeSignin(raw json.RawMessage, claim bool) signinPanel {
	var data map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &data) != nil {
		return signinPanel{Message: "签到数据为空"}
	}
	panel := signinPanel{}
	// 1. 日历为空：上游没有给该账号排签到周期，按「无签到日历」处理。
	days := signinDays(data)
	if len(days) == 0 {
		// 兼容旧形态：上游若仍返回顶层 claimable/claimed_today，按旧字段读。
		panel.Claimable = boolField(data, "claimable", "can_claim", "can_signin")
		panel.ClaimedToday = boolField(data, "claimed_today", "signed_today", "signin_today")
		if panel.ClaimedToday {
			panel.Claimable = false
		}
		panel.DayNo = intField(data, "day_no", "day", "continue_day")
		panel.Points = intField(data, "points", "award_points", "score")
		if claim {
			panel.ClaimedToday = true
			panel.Claimable = false
		}
		if !panel.Claimable && !panel.ClaimedToday {
			panel.Message = strField(data, "message", "status_msg")
		}
		return panel
	}
	// 2. 按日历逐天判定今日状态：优先取 is_today 标记的那天，
	//    标记缺失时退回「日历中唯一 status=2 的那天」。
	today, ok := signinTodayDay(days)
	if !ok {
		panel.Message = "签到日历中没有今天"
		return panel
	}
	panel.DayNo = today.DayNo
	panel.Points = today.Points
	switch today.Status {
	case signinStatusClaimable:
		panel.Claimable = true
	case signinStatusClaimed:
		panel.ClaimedToday = true
	default:
		panel.Message = "今日不可领取"
	}
	if claim {
		// 领取成功后今日状态即为已领取。
		panel.ClaimedToday = true
		panel.Claimable = false
	}
	return panel
}

// 签到日历的单日状态码（生产实测口径）。
const (
	// signinStatusPending 未领取（未来日期）。
	signinStatusPending = 1
	// signinStatusClaimable 今日可领取。
	signinStatusClaimable = 2
	// signinStatusClaimed 今日已领取。
	signinStatusClaimed = 3
)

// signinDay 是签到日历中的一天。
type signinDay struct {
	DayNo   int
	Points  int
	Status  int
	IsToday bool
}

// signinDays 解析上游的 days 数组。
// [参数] data：上游 data 段。
// [返回] 逐日视图；结构不符时返回空切片。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增，解析 days 日历。
func signinDays(data map[string]any) []signinDay {
	raw, ok := data["days"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	days := make([]signinDay, 0, len(list))
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		days = append(days, signinDay{
			DayNo:   intField(entry, "day_no", "day", "continue_day"),
			Points:  intField(entry, "points", "award_points", "score"),
			Status:  intField(entry, "status"),
			IsToday: boolField(entry, "is_today", "today", "is_current"),
		})
	}
	return days
}

// signinTodayDay 找出日历中的今天。
//
// 优先用 is_today 标记；标记全部缺失时退回「唯一 status=2 的那天」——
// 那是上游标出的今日可领取日，可领取日有且只有一个。
// [参数] days：逐日视图。
// [返回] 今天与是否找到。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增。
func signinTodayDay(days []signinDay) (signinDay, bool) {
	for _, day := range days {
		if day.IsToday {
			return day, true
		}
	}
	var found signinDay
	hit := 0
	for _, day := range days {
		if day.Status == signinStatusClaimable {
			found = day
			hit++
		}
	}
	if hit == 1 {
		return found, true
	}
	return signinDay{}, false
}

// boolField 从 map 中按候选键取布尔值。
func boolField(data map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := data[k]; ok {
			switch t := v.(type) {
			case bool:
				return t
			case float64:
				return t != 0
			case string:
				return t == "true" || t == "1"
			}
		}
	}
	return false
}

// intField 从 map 中按候选键取整数。
func intField(data map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := data[k]; ok {
			if f, ok := v.(float64); ok {
				return int(f)
			}
		}
	}
	return 0
}

// strField 从 map 中按候选键取字符串。
func strField(data map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := data[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}
