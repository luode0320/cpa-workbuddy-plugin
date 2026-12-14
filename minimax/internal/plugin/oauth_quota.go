package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// 本文件实现登录授权账号（key_type=oauth）的积分余额与 Token Plan 额度查询。
//
// 授权账号没有开放平台 API Key，因此不能复用按 API Key 鉴权的
// /v1/token_plan/remains 链路；可用的是 MiniMax Code 官方客户端自己走的
// 账号侧接口（MiniMax-AI/MiniMax-Code 开源仓库）：
//   - packages/tui/src/account/matrix-account-client.ts：
//     POST /matrix/api/v1/commerce/get_membership_info（网关 agent.minimaxi.com / agent.minimax.io）
//     GET  {open platform}/v1/api/openplatform/coding_plan/remains?business=Agent&device_platform=desktop
//     第二段必须带 X-Group-Id（即会员信息里的 op_group_id）。
//   - packages/tui/src/checkin/http-gateway.ts：GET /minimax-cloud/api/v1/signin/status
//
// 三者共用 Authorization: Bearer <access_token> 与同一套 yy / x-signature 归属头。
const (
	// oauthMatrixOriginCN / oauthMatrixOriginGlobal 是授权账号的账号侧网关。
	oauthMatrixOriginCN     = "https://agent.minimaxi.com"
	oauthMatrixOriginGlobal = "https://agent.minimax.io"
	// oauthOpenPlatformOriginCN / Global 是 Token Plan 剩余额度所在的开放平台站。
	oauthOpenPlatformOriginCN     = "https://www.minimaxi.com"
	oauthOpenPlatformOriginGlobal = "https://platform.minimax.io"
	// oauthMembershipPath 是会员与积分信息接口。
	oauthMembershipPath = "/matrix/api/v1/commerce/get_membership_info"
	// oauthRemainsPath 是 Token Plan 剩余额度接口。
	oauthRemainsPath = "/v1/api/openplatform/coding_plan/remains"
	// oauthQuotaTimeout 限定单次额度查询请求的等待上限。
	oauthQuotaTimeout = 20 * time.Second
)

// oauthMembership 是授权账号的会员与积分信息。
type oauthMembership struct {
	// HasTokenPlan 表示该账号是否开通 Token Plan 订阅。
	HasTokenPlan bool
	// OpGroupID 是开放平台账号组标识，查剩余额度时必须随请求带上。
	OpGroupID string
	// Tier 是套餐档位，例如 Go / Explore / Build。
	Tier string
	// ExpiresAt 是订阅到期时间，上游未返回时为空。
	ExpiresAt string
	// CreditBalance 是积分余额（op_credit_summary.total_remaining_amount）。
	CreditBalance string
}

// oauthOpenPlatformOrigin 返回区域对应的开放平台站基址。
// [参数] region：cn 或 global。
// [返回] 形如 https://www.minimaxi.com 的基址。
func oauthOpenPlatformOrigin(region string) string {
	if region == config.RegionCN {
		return oauthOpenPlatformOriginCN
	}
	return oauthOpenPlatformOriginGlobal
}

// fetchOAuthQuota 查询一个授权账号的积分余额与 Token Plan 剩余额度。
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 面板额度快照；账号缺少 access_token 或上游全部不可用时返回错误。
// 最近修改时间：2026-12-14 00:30:00；改动原因：签到积分拆为独立字段不再写入余额，
// 并修正「无可用额度数据」判定一并看签到字段。
func (m *Manager) fetchOAuthQuota(ctx context.Context, record authRecord) (*quotaSnapshot, error) {
	// 1. 令牌临近到期或距上次续期满一天时先续期。
	record = m.ensureOAuthToken(ctx, record)
	token := strings.TrimSpace(record.AccessToken)
	if token == "" {
		return nil, errors.New("该账号没有 access_token，请重新登录授权")
	}
	do := m.hostDoFunc()
	if do == nil {
		return nil, errors.New("宿主 HTTP 通道不可用")
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	region := orDefaultRegion(record.Region, cfg.Region)
	now := time.Now()

	snapshot := &quotaSnapshot{FetchedAt: now.UTC().Format(time.RFC3339)}
	member, memberErr := m.fetchOAuthMembership(ctx, do, region, record, token)
	if memberErr != nil {
		// 会员信息失败不直接放弃：签到状态接口同样能证明凭据有效并给出积分。
		debugTrace("oauth quota membership failed region=%s err=%v", region, memberErr)
	} else {
		snapshot.Credit = member.CreditBalance
		snapshot.Plan = orDefaultStr(member.Tier, "MiniMax Code 授权账号")
		snapshot.TierName = regionName(region)
		if member.ExpiresAt != "" {
			snapshot.ExpiresAt = member.ExpiresAt
		}
	}
	if memberErr == nil && member.OpGroupID != "" {
		groups, remainsErr := m.fetchOAuthRemains(ctx, do, region, member.OpGroupID, record, cfg.Quota.UsageCount, now)
		if remainsErr != nil {
			debugTrace("oauth quota remains failed region=%s err=%v", region, remainsErr)
		} else {
			snapshot.Groups = groups
		}
	}
	if snapshot.Credit == "" {
		// 会员信息没给积分时，用签到状态补齐，避免面板只剩一个「未查询」。
		//
		// 口径（2026-12-13 生产实测）：签到积分与会员余额是同一个池子——
		// 对一个已停用账号执行一次签到领取，free_remaining_amount 由 0 变成 1000，
		// total_remaining_amount 同步变成 1000。
		//
		// 但「今日可领积分」是尚未入账的额度，不能当成余额写进 Credit：
		// 写进去会让禁用判据读到虚高读数，402 停用的账号下一轮就被判定为
		// 「已回升」而恢复，滞回线因此失效。所以这里只填面板展示用的独立字段。
		if signin, signinErr := m.fetchSignin(ctx, record, false); signinErr == nil && signin.Points > 0 {
			snapshot.SigninPoints = signin.Points
			snapshot.SigninClaimable = signin.Claimable
			snapshot.SigninClaimedToday = signin.ClaimedToday
			snapshot.CreditNote = "待领签到积分"
		}
	}
	// 「无可用额度数据」的判定要一并看签到字段：签到兜底命中时余额为空是
	// 口径使然（待领积分不入账），但面板已经有可展示的信息，不该被判成
	// 「什么都没查到」而丢弃整份快照。
	if snapshot.Credit == "" && len(snapshot.Groups) == 0 && snapshot.SigninPoints == 0 {
		if memberErr != nil {
			return nil, memberErr
		}
		return nil, errors.New("上游没有返回可用的额度数据")
	}
	return snapshot, nil
}

// fetchOAuthMembership 读取授权账号的会员与积分信息。
// [参数] ctx：调用上下文；do：宿主 HTTP 通道；region：账号区域；record：凭据；token：access_token。
// [返回] 会员信息；上游拒绝或响应异常时返回错误。
// 最近修改时间：2026-12-11 16:30:00；改动原因：401/403 时先续期并重试一次。
func (m *Manager) fetchOAuthMembership(ctx context.Context, do func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error), region string, record authRecord, token string) (oauthMembership, error) {
	now := time.Now()
	full := signinURL(region, oauthMembershipPath, record.RealUserID, now)
	parsed, err := url.Parse(full)
	if err != nil {
		return oauthMembership{}, errors.New("会员信息地址构造失败")
	}
	body := "{}"
	// 1. 同一请求可按不同令牌重发，供续期后重试一次。
	send := func(accessToken string) (pluginapi.HTTPResponse, error) {
		reqCtx, cancel := context.WithTimeout(ctx, oauthQuotaTimeout)
		defer cancel()
		return do(reqCtx, pluginapi.HTTPRequest{
			Method:  http.MethodPost,
			URL:     full,
			Headers: signinHeaders(parsed.RequestURI(), body, accessToken, now),
			Body:    []byte(body),
		})
	}
	resp, err := send(token)
	if err != nil {
		return oauthMembership{}, errors.New("会员信息请求失败：无法连接网关")
	}
	// 2. 上游拒绝令牌时续期一次并重试，续期失败才提示重新授权。
	if isOAuthRejected(resp.StatusCode) {
		refreshed, ok := m.renewOAuthTokenForRetry(ctx, record)
		if !ok {
			return oauthMembership{}, errOAuthExpired
		}
		resp, err = send(refreshed.AccessToken)
		if err != nil {
			return oauthMembership{}, errors.New("会员信息请求失败：无法连接网关")
		}
	}
	if isOAuthRejected(resp.StatusCode) {
		return oauthMembership{}, errOAuthExpired
	}
	if resp.StatusCode >= 400 {
		return oauthMembership{}, fmt.Errorf("会员信息请求失败（http %d）", resp.StatusCode)
	}
	return parseOAuthMembership(resp.Body), nil
}

// parseOAuthMembership 解析会员信息响应。
// [参数] raw：上游响应体。
// [返回] 归一化后的会员信息；字段缺失时保持零值。
func parseOAuthMembership(raw []byte) oauthMembership {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return oauthMembership{}
	}
	data := mapField(root, "data")
	member := oauthMembership{
		HasTokenPlan:  boolField(root, "has_token_plan") || boolField(data, "has_token_plan"),
		OpGroupID:     strField(root, "op_group_id"),
		Tier:          strField(root, "token_plan_tier"),
		CreditBalance: strOrNumField(mapField(root, "op_credit_summary"), "total_remaining_amount"),
	}
	if member.OpGroupID == "" {
		member.OpGroupID = strField(data, "op_group_id")
	}
	if member.Tier == "" {
		member.Tier = strField(data, "token_plan_tier")
	}
	if member.CreditBalance == "" {
		member.CreditBalance = strOrNumField(mapField(data, "op_credit_summary"), "total_remaining_amount")
	}
	if member.CreditBalance == "" {
		member.CreditBalance = strField(root, "opcredit_balance")
	}
	if expires := numField(root, "token_plan_expires_at"); expires > 0 {
		member.ExpiresAt = time.UnixMilli(int64(expires)).UTC().Format(time.RFC3339)
	} else if expires := numField(data, "token_plan_expires_at"); expires > 0 {
		member.ExpiresAt = time.UnixMilli(int64(expires)).UTC().Format(time.RFC3339)
	}
	return member
}

// fetchOAuthRemains 读取授权账号的 Token Plan 剩余额度窗口。
// [参数] ctx：调用上下文；do：宿主 HTTP 通道；region：账号区域；groupID：op_group_id；
// token：access_token；usageCount：上游计数字段口径；now：请求时间。
// [返回] 面板额度分组；上游拒绝或无可读窗口时返回错误。
// 最近修改时间：2026-12-11 16:30:00；改动原因：改收凭据以便 401/403 时续期重试。
func (m *Manager) fetchOAuthRemains(ctx context.Context, do func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error), region, groupID string, record authRecord, usageCount string, now time.Time) ([]quotaGroupView, error) {
	query := url.Values{}
	query.Set("business", "Agent")
	query.Set("device_platform", "desktop")
	full := oauthOpenPlatformOrigin(region) + oauthRemainsPath + "?" + query.Encode()
	token := strings.TrimSpace(record.AccessToken)
	// 1. 同一请求可按不同令牌重发，供续期后重试一次。
	send := func(accessToken string) (pluginapi.HTTPResponse, error) {
		reqCtx, cancel := context.WithTimeout(ctx, oauthQuotaTimeout)
		defer cancel()
		return do(reqCtx, pluginapi.HTTPRequest{
			Method: http.MethodGet,
			URL:    full,
			Headers: http.Header{
				"Accept":        {"application/json"},
				"Authorization": {"Bearer " + accessToken},
				"X-Group-Id":    {groupID},
			},
		})
	}
	resp, err := send(token)
	if err != nil {
		return nil, errors.New("额度请求失败：无法连接开放平台")
	}
	// 2. 上游拒绝令牌时续期一次并重试，续期失败才提示重新授权。
	if isOAuthRejected(resp.StatusCode) {
		refreshed, ok := m.renewOAuthTokenForRetry(ctx, record)
		if !ok {
			return nil, errOAuthExpired
		}
		resp, err = send(refreshed.AccessToken)
		if err != nil {
			return nil, errors.New("额度请求失败：无法连接开放平台")
		}
	}
	if isOAuthRejected(resp.StatusCode) {
		return nil, errOAuthExpired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("额度请求失败（http %d）", resp.StatusCode)
	}
	quota, err := normalizeQuota(resp.Body, region, usageCount, now)
	if err != nil {
		return nil, err
	}
	groups := make([]quotaGroupView, 0, len(quota.Groups))
	for _, group := range quota.Groups {
		view := quotaGroupView{Model: group.DisplayName}
		for _, bucket := range group.Buckets {
			view.Buckets = append(view.Buckets, panelBucket{
				Window:    bucket.Window,
				Remaining: bucket.RemainingFraction,
				ResetTime: bucket.ResetTime,
				Text:      bucket.Description,
			})
		}
		groups = append(groups, view)
	}
	return groups, nil
}

// mapField 取 map 中的对象字段，缺失或类型不符时返回空 map。
// [参数] source：源 map；key：字段名。
// [返回] 对象字段；不存在时返回 nil map。
func mapField(source map[string]any, key string) map[string]any {
	if source == nil {
		return nil
	}
	if value, ok := source[key].(map[string]any); ok {
		return value
	}
	return nil
}

// numField 取 map 中的数值字段，缺失或类型不符时返回 0。
// [参数] source：源 map；key：字段名。
// [返回] 数值；不存在时返回 0。
func numField(source map[string]any, key string) float64 {
	if source == nil {
		return 0
	}
	if value, ok := source[key].(float64); ok {
		return value
	}
	return 0
}

// strOrNumField 从 map 中取字符串或数值字段并归一为字符串。
// 积分余额上游既可能给字符串形态（"1200"），也可能给 JSON 数字（0）；
// strField 只认字符串，数字 0 会被判成未知导致耗尽账号永不禁用。
// [参数] source：源 map；key：字段名。
// [返回] 归一后的字符串；字段不存在或形态不符时返回空串。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，兼容数字形态积分。
func strOrNumField(source map[string]any, key string) string {
	if value := strField(source, key); value != "" {
		return value
	}
	if value, ok := source[key]; ok {
		if number, ok := value.(float64); ok {
			return strconv.FormatFloat(number, 'f', -1, 64)
		}
	}
	return ""
}

// probeOAuthAccount 检查一个授权账号的登录是否仍然有效。
//
// 授权账号不走开放平台推理，这里以签到状态接口作为凭据有效性的判据。
//
// 2026-12-14 变更：限流不再被报成「授权失效」。
// 上游签到接口限流（429）只说明此刻拿不到签到状态，不代表凭据坏了；
// 面板若把它显示成失败，运维会误判账号失效并手工处置。
//
// [参数] record：授权账号凭据。
// [返回] 面板账号检查结果。
// 最近修改时间：2026-12-14 04:25:00；改动原因：限流不再报「授权有效」，避免面板误导运维。
func (m *Manager) probeOAuthAccount(record authRecord) testResult {
	started := time.Now().UTC()
	signin, err := m.fetchSignin(context.Background(), record, false)
	if err != nil {
		// 1. 限流单独成话：这是暂不可判，不是凭据失效。
		//
		// 不能报 OK：面板把 ok=true 渲染成「授权有效」，会让运维误以为
		// 凭据已被确认。「暂不可判」必须返回失败状态，由面板的
		// 诊断文案区分「暂不可判」与「授权失效」。
		var signinErr *signinError
		if errors.As(err, &signinErr) && signinErr.Kind == signinErrorRateLimited {
			return testResult{OK: false, At: started.Format(time.RFC3339), LatencyMs: time.Since(started).Milliseconds(), Message: "上游限流，暂不可判定授权状态"}
		}
		return testResult{OK: false, At: started.Format(time.RFC3339), Message: err.Error()}
	}
	message := "授权有效"
	switch {
	case signin.ClaimedToday:
		message = "授权有效 · 今日已签到"
	case signin.Claimable:
		message = "授权有效 · 今日可签到"
	case signin.Message != "":
		message = "授权有效 · " + signin.Message
	}
	return testResult{
		OK:        true,
		At:        started.Format(time.RFC3339),
		LatencyMs: time.Since(started).Milliseconds(),
		Message:   message,
	}
}
