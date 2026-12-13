package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// 本文件实现订阅额度查询。
//
// 额度端点属商务接口族，只吃会话 Cookie，不需要对话链路的风控签名：
// 2026-12-13 生产宿主实测，带真实 session 组直发即返回 code=0，
// 缺 Content-Type 会被 CDN 以 HTTP 403 拦下，缺 session 组回 710012001。

// quotaSummaryPath 是订阅额度汇总端点。
//
// 同一个端点同时给出剩余额度与额度窗口重置时间：额度取
// data.quota_remaining_amount，重置时间取
// data.window_limit_section.window_limit_groups[].window_limits[].end_time。
const quotaSummaryPath = "/alice/commerce/sale/subscription/quota/summary/"

// cardBalancePath 是重置卡余额端点。
//
// 只给可用张数，不含额度与重置时间；2026-12-13 生产实测无卡账号回 code=0、
// available_count=0，不是业务错误码，因此按「可用张数为 0」处理即可。
const cardBalancePath = "/alice/commerce/marketing/card/balance/"

// quotaRequestTimeout 是额度查询的默认超时。
const quotaRequestTimeout = 20 * time.Second

// quotaEndpointOverride 是额度端点的测试覆盖点；非空时优先使用。
//
// 生产路径下始终为空，端点由 doubaoSiteHost + 路径常量拼装。
var quotaEndpointOverride string

// swapQuotaEndpoint 临时覆盖额度端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的基址；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-13 02:50:00；改动原因：新增，让额度链路可在 httptest 下验证。
func swapQuotaEndpoint(endpoint string) func() {
	prev := quotaEndpointOverride
	quotaEndpointOverride = endpoint
	return func() { quotaEndpointOverride = prev }
}

// quotaSummary 是额度汇总端点的响应。
type quotaSummary struct {
	Code int              `json:"code"`
	Msg  string           `json:"msg"`
	Data quotaSummaryData `json:"data"`
}

// quotaSummaryData 是额度汇总的业务数据。
type quotaSummaryData struct {
	QuotaRemainingAmount string                  `json:"quota_remaining_amount"`
	QuotaBalanceUsage    []quotaBalanceUsage     `json:"quota_blance_usage"`
	WindowLimitSection   quotaWindowLimitSection `json:"window_limit_section"`
	CurrentSubscription  quotaSubscription       `json:"current_subscription"`
	MemberInfo           quotaMemberInfo         `json:"member_info"`
}

// quotaBalanceUsage 是套餐额度的总量与已用量。
//
// 字段名 upstream 拼写成 blance（balance 的笔误），解析时必须照抄。
type quotaBalanceUsage struct {
	Title       string `json:"title"`
	TotalAmount string `json:"total_amount"`
	UsedAmount  string `json:"used_amount"`
	UsedPercent int    `json:"used_percent"`
}

// quotaWindowLimitSection 是额度窗口分组。
type quotaWindowLimitSection struct {
	UsageExhausted    bool               `json:"usage_exhausted"`
	WindowLimitGroups []quotaWindowGroup `json:"window_limit_groups"`
}

// quotaWindowGroup 是一组额度窗口。
type quotaWindowGroup struct {
	FeatureGroup string             `json:"feature_group"`
	WindowLimits []quotaWindowLimit `json:"window_limits"`
}

// quotaWindowLimit 是一个额度窗口的边界与用量。
type quotaWindowLimit struct {
	EndTime            int64  `json:"end_time"`
	StartTime          int64  `json:"start_time"`
	TotalAmount        string `json:"total_amount"`
	UsedAmount         string `json:"used_amount"`
	UsedPercent        int    `json:"used_percent"`
	LessThanOnePercent bool   `json:"less_than_one_percent"`
	WindowType         int    `json:"window_type"`
}

// quotaSubscription 是当前订阅信息。
type quotaSubscription struct {
	EndTime   int64 `json:"end_time"`
	StartTime int64 `json:"start_time"`
	Display   struct {
		ProductName string `json:"product_name"`
		ShortName   string `json:"short_name"`
	} `json:"display"`
}

// quotaMemberInfo 是会员状态。
type quotaMemberInfo struct {
	HasActiveSubscription bool `json:"hasActiveSubscription"`
}

// quotaCardBalance 是重置卡余额端点的响应。
type quotaCardBalance struct {
	Code int                  `json:"code"`
	Msg  string               `json:"msg"`
	Data quotaCardBalanceData `json:"data"`
}

// quotaCardBalanceData 是重置卡余额数据。
type quotaCardBalanceData struct {
	AvailableCount   int  `json:"available_count"`
	HasAvailableCard bool `json:"has_available_card"`
}

// quotaInfo 是面板展示用的额度视图。
type quotaInfo struct {
	AuthID             string `json:"auth_id"`
	Label              string `json:"label,omitempty"`
	ProductName        string `json:"product_name,omitempty"`
	ProductShortName   string `json:"product_short_name,omitempty"`
	RemainingAmount    string `json:"remaining_amount,omitempty"`
	TotalAmount        string `json:"total_amount,omitempty"`
	UsedAmount         string `json:"used_amount,omitempty"`
	UsedPercent        int    `json:"used_percent,omitempty"`
	LessThanOnePercent bool   `json:"less_than_one_percent,omitempty"`
	UsageExhausted     bool   `json:"usage_exhausted,omitempty"`
	HasSubscription    bool   `json:"has_subscription,omitempty"`
	ResetTime          int64  `json:"reset_time,omitempty"`
	ResetTimeText      string `json:"reset_time_text,omitempty"`
	ResetCardCount     int    `json:"reset_card_count,omitempty"`
	AuthInvalid        bool   `json:"auth_invalid,omitempty"`
	// FetchedAt 是本次额度成功抓取的时刻（RFC3339），供面板显示数据新鲜度。
	//
	// 快照回显时保留上一次成功抓取的时刻：回显的是旧数据，标新时刻会骗用户。
	FetchedAt string `json:"fetched_at,omitempty"`
	// Stale 表示当前内容是上次成功抓取的快照，本次刷新失败。
	//
	// 面板据此把该行标成「陈旧」而不是空白：空白会被读成「额度为零」。
	Stale bool `json:"stale,omitempty"`
	// Error 记录本次刷新失败原因；快照回显时非空，说明数据有多旧。
	Error string `json:"error,omitempty"`
}

// fetchQuota 查询单个账号的订阅额度与重置卡张数。
//
// 额度端点不受对话风控影响：2026-12-13 生产实测，账号处于人机验证冷却时
// 该端点仍返回 code=0，因此面板可以独立拉取，不用等账号恢复。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] 额度视图与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，订阅额度查询内核。
func fetchQuota(sa *StoredAuth, timeout time.Duration) (*quotaInfo, error) {
	if sa == nil {
		return nil, fmt.Errorf("账号为空")
	}
	if timeout <= 0 {
		timeout = quotaRequestTimeout
	}

	session, errSession := openQuotaSession(sa, timeout)
	if errSession != nil {
		return nil, errSession
	}
	defer session.release()

	summary, errSummary := requestQuotaSummary(session)
	if errSummary != nil {
		return nil, errSummary
	}

	info := &quotaInfo{
		AuthID:           sa.AuthID,
		Label:            sa.Label,
		ProductName:      summary.Data.CurrentSubscription.Display.ProductName,
		ProductShortName: summary.Data.CurrentSubscription.Display.ShortName,
		RemainingAmount:  strings.TrimSpace(summary.Data.QuotaRemainingAmount),
		UsageExhausted:   summary.Data.WindowLimitSection.UsageExhausted,
		HasSubscription:  summary.Data.MemberInfo.HasActiveSubscription,
		// 抓取时刻在这里落一次：下游的快照记录、面板新鲜度展示都以它为准。
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}

	// 1. 套餐级用量：取第一条，缺失时留空而不是补 0。
	if len(summary.Data.QuotaBalanceUsage) > 0 {
		usage := summary.Data.QuotaBalanceUsage[0]
		info.TotalAmount = strings.TrimSpace(usage.TotalAmount)
		info.UsedAmount = strings.TrimSpace(usage.UsedAmount)
	}

	// 2. 重置时间按 feature_group 递归取：数组顺序由上游决定，硬编码 [0] 会取错窗口。
	//
	// 百分比必须与 less_than_one_percent 取自同一条 window_limit：上游把百分比截断成
	// 整数，14/2142 会算成 0，只有 less_than_one_percent=true 才表示"不足 1%"。
	limit, ok := pickQuotaWindowLimit(summary.Data.WindowLimitSection.WindowLimitGroups)
	if ok {
		info.ResetTime = limit.EndTime
		info.ResetTimeText = formatQuotaResetTime(limit.EndTime)
		info.UsedPercent = limit.UsedPercent
		info.LessThanOnePercent = limit.LessThanOnePercent
		if info.TotalAmount == "" {
			info.TotalAmount = strings.TrimSpace(limit.TotalAmount)
		}
		if info.UsedAmount == "" {
			info.UsedAmount = strings.TrimSpace(limit.UsedAmount)
		}
	}

	// 3. 重置卡张数是可选项：拿不到不影响额度展示。
	if cards, errCards := requestQuotaCardBalance(session); errCards == nil {
		info.ResetCardCount = cards
	}

	return info, nil
}

// pickQuotaWindowLimit 从额度窗口分组里挑出要展示的那一个。
//
// 优先 monthly_quota：它是本账号的月度额度组，其余分组（如 general）没有重置语义。
// [参数] groups: 额度窗口分组。
// [返回] 选中的窗口与是否找到。
// 最近修改时间：2026-12-13 00:40:00；改动原因：新增，按 feature_group 选额度窗口。
func pickQuotaWindowLimit(groups []quotaWindowGroup) (quotaWindowLimit, bool) {
	var fallback quotaWindowLimit
	var found bool
	for _, group := range groups {
		for _, limit := range group.WindowLimits {
			if limit.EndTime <= 0 {
				continue
			}
			if group.FeatureGroup == "monthly_quota" {
				return limit, true
			}
			if !found {
				fallback = limit
				found = true
			}
		}
	}
	return fallback, found
}

// formatQuotaResetTime 把毫秒时间戳换算成东八区展示文本。
//
// 上游时间戳是标准 UTC epoch 毫秒（2026-12-13 用 service_current_time 与宿主
// UTC 时钟对时确认，偏差 -112ms），当前订阅的 timezone 字段是 -480 分钟即 UTC+8。
// [参数] millis: 毫秒时间戳；0 表示没有重置时间。
// [返回] 展示文本；无时间时返回空串。
// 最近修改时间：2026-12-13 00:40:00；改动原因：新增，额度重置时间换算。
func formatQuotaResetTime(millis int64) string {
	if millis <= 0 {
		return ""
	}
	loc := time.FixedZone("CST", 8*3600)
	return time.UnixMilli(millis).In(loc).Format("2006-01-02 15:04:05")
}

// quotaSession 是已持有账号闸门许可的额度查询会话。
//
// 额度与重置卡两个端点共用一次取槽：账号闸门默认在途上限为 1、最小间隔 2 秒，
// 分两次取槽会让面板刷新多等一轮间隔，并两次占用该账号唯一的在途位，
// 把用户正在等结果的真实对话请求挤到后面。
type quotaSession struct {
	// ctx 是本次查询的超时上下文。
	ctx context.Context
	// client 是带上该账号 Cookie 的上游客户端。
	client *http.Client
	// jar 是持久化 Cookie 罐，请求结束后需要写回账号文件。
	jar *durableJar
	// ticket 是账号闸门票据。
	ticket *upstreamTicket
	// gateErr 记录本次查询的错误，供归还闸门时判定是否需要软退避。
	gateErr error
	// cancel 释放超时上下文。
	cancel context.CancelFunc
	// auth 指向本次查询的账号，用于归还 Cookie。
	auth *StoredAuth
}

// openQuotaSession 取一次账号闸门许可并返回额度查询会话。
//
// 固定走 upstreamKindProbe：配额查询是后台观测类请求，不该按对话链路的标准
// 间隔排队；但仍受在途上限约束，否则面板刷新会挤占用户真实请求的位置。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] 额度会话与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，两个额度端点合并取槽。
func openQuotaSession(sa *StoredAuth, timeout time.Duration) (*quotaSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)

	client, jar := newUpstreamClient(sa, timeout)
	ticket, errTicket := acquireUpstream(ctx, sa.AuthID, upstreamKindProbe)
	if errTicket != nil {
		cancel()
		return nil, errTicket
	}
	return &quotaSession{
		ctx:    ctx,
		client: client,
		jar:    jar,
		ticket: ticket,
		cancel: cancel,
		auth:   sa,
	}, nil
}

// release 归还闸门许可并把最新 Cookie 写回账号文件。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，会话释放。
func (s *quotaSession) release() {
	if s == nil {
		return
	}
	releaseUpstream(s.ticket, s.gateErr)
	if s.jar != nil && s.auth != nil {
		_ = s.jar.persist(s.auth)
	}
	s.cancel()
}

// post 向商务端点发一次 POST 并返回响应体。
//
// 固定用 contentTypeJSON：缺 Content-Type 会被上游 CDN 以 HTTP 403 拦下，
// 那是代码缺陷不是账号问题，必须与「登录态失效」区分开。
// [参数] path: 端点路径。
// [返回] 响应体与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，会话内请求封装。
func (s *quotaSession) post(path string) ([]byte, error) {
	endpoint := quotaEndpointOverride
	if endpoint == "" {
		endpoint = endpointURL(s.auth, path, nil)
	} else {
		endpoint = endpoint + path
	}
	req, errReq := http.NewRequestWithContext(s.ctx, http.MethodPost, endpoint, strings.NewReader("{}"))
	if errReq != nil {
		return nil, fmt.Errorf("构造额度请求失败：%w", errReq)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Accept", "application/json")
	applyUpstreamHeaders(req)

	resp, errDo := s.client.Do(req)
	if errDo != nil {
		s.gateErr = errDo
		return nil, fmt.Errorf("请求额度端点失败：%w", errDo)
	}
	defer resp.Body.Close()

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if errRead != nil {
		s.gateErr = errRead
		return nil, fmt.Errorf("读取额度端点响应失败：%w", errRead)
	}
	if resp.StatusCode != http.StatusOK {
		s.gateErr = &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("额度端点返回 HTTP %d", resp.StatusCode),
		}
		return nil, s.gateErr
	}
	return body, nil
}

// requestQuotaSummary 请求额度汇总端点。
// [参数] session: 额度查询会话。
// [返回] 额度汇总与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，额度汇总请求。
func requestQuotaSummary(session *quotaSession) (*quotaSummary, error) {
	body, errDo := session.post(quotaSummaryPath)
	if errDo != nil {
		return nil, errDo
	}
	var out quotaSummary
	if errUnmarshal := json.Unmarshal(body, &out); errUnmarshal != nil {
		return nil, fmt.Errorf("额度汇总解析失败：%w", errUnmarshal)
	}
	if out.Code != 0 {
		errCode := &upstreamError{
			Code:    out.Code,
			Message: fmt.Sprintf("额度端点返回业务错误 %d：%s", out.Code, strings.TrimSpace(out.Msg)),
		}
		session.gateErr = errCode
		return nil, errCode
	}
	return &out, nil
}

// requestQuotaCardBalance 请求重置卡余额端点。
// [参数] session: 额度查询会话。
// [返回] 可用重置卡张数与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：新增，重置卡余额查询。
func requestQuotaCardBalance(session *quotaSession) (int, error) {
	body, errDo := session.post(cardBalancePath)
	if errDo != nil {
		return 0, errDo
	}
	var out quotaCardBalance
	if errUnmarshal := json.Unmarshal(body, &out); errUnmarshal != nil {
		return 0, fmt.Errorf("重置卡余额解析失败：%w", errUnmarshal)
	}
	if out.Code != 0 {
		errCode := &upstreamError{
			Code:    out.Code,
			Message: fmt.Sprintf("重置卡端点返回业务错误 %d：%s", out.Code, strings.TrimSpace(out.Msg)),
		}
		session.gateErr = errCode
		return 0, errCode
	}
	return out.Data.AvailableCount, nil
}
