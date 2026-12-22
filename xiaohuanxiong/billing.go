// billing.go 实现shangtang积分的上游读取通道（setting_info v2/v3、balance）、
// 账单分页读取与总积分汇总。积分缺失或上游失败一律记 unknownCredits（-1），绝不按 0 解释。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	// billingSettingInfoV2Path 是个人号积分主通道（DEC-08）。
	billingSettingInfoV2Path = "/api/web/office/v2/setting_info"
	// billingSettingInfoV3Path 是 setting_info 的第二回退通道。
	billingSettingInfoV3Path = "/api/web/office/v3/setting_info"
	// billingOrgSettingInfoPath 是团队号专用通道，仅在带 X-Org-Code 时调用。
	billingOrgSettingInfoPath = "/api/web/org/user/office/v1/setting_info"
	// billingBalancePath 是积分余额末级回退通道。
	billingBalancePath = "/api/web/points/v1/balance"
	// billingBillsPath 是积分账单查询通道。
	billingBillsPath = "/api/web/points/v2/bills"
	// billingBillsLimit 是账单每页条数，实测 page 与 page_size 参数无效。
	billingBillsLimit = 20
	// billingBillsType 是账单类型参数，all 表示全部类型。
	billingBillsType = "all"
	// billingBillsLimitParam 是账单分页查询参数名。
	billingBillsLimitParam = "paging.limit"
	// billingBillsTypeParam 是账单类型查询参数名。
	billingBillsTypeParam = "type"
	// billingBillsCursorParam 是账单翻页游标查询参数名。
	billingBillsCursorParam = "cursor"
)

// dailyPointClaim 是 setting_info 响应里 daily_point_claim 对象的规范化结构。
type dailyPointClaim struct {
	// Enabled 表示每日领取活动是否开启。
	Enabled bool `json:"enabled"`
	// Status 是领取状态：claimable 待领取、claimed 已领取。
	Status string `json:"status"`
	// Points 是本次可领取或已领取的积分。
	Points int64 `json:"points"`
	// BusinessDateTimestamp 是业务日期时间戳（毫秒）。
	BusinessDateTimestamp int64 `json:"business_date_timestamp"`
}

// userResource 是一次积分读取通道返回的规范化结果。
type userResource struct {
	// AvailablePoints 是可用积分；nil 表示上游未给出该字段。
	AvailablePoints *int64
	// TotalChargeablePoints 是总可计费积分；nil 表示上游未给出该字段。
	TotalChargeablePoints *int64
	// RewardPoints 是奖励积分。
	RewardPoints *int64
	// TopupPoints 是充值积分。
	TopupPoints *int64
	// DailyPointClaim 是每日领取状态，balance 通道无此对象时为 nil。
	DailyPointClaim *dailyPointClaim
	// Channel 是本次命中的通道路径，供日志与测试断言。
	Channel string
}

// billItem 是积分账单条目的规范化结构。
type billItem struct {
	// BillID 是账单编号。
	BillID string `json:"bill_id"`
	// BillCount 是账单计数。
	BillCount int64 `json:"bill_count"`
	// BizID 是业务编号。
	BizID string `json:"biz_id"`
	// BizType 是业务类型（如 desktop）。
	BizType string `json:"biz_type"`
	// ClientType 是客户端类型。
	ClientType string `json:"client_type"`
	// ConsumeProductCode 是消耗产品码。
	ConsumeProductCode string `json:"consume_product_code"`
	// CreatedAt 是账单创建时间（上游原值）。
	CreatedAt string `json:"created_at"`
	// EventName 是事件名。
	EventName string `json:"event_name"`
	// GroupID 是分组编号。
	GroupID string `json:"group_id"`
	// Points 是积分变动值，消耗为负。
	Points int64 `json:"points"`
	// Subtitle 是账单副标题。
	Subtitle string `json:"subtitle"`
}

// billPage 是单页账单响应。
type billPage struct {
	// Items 是本页账单条目。
	Items []billItem `json:"items"`
	// HasMore 表示是否还有下一页。
	HasMore bool `json:"has_more"`
	// NextCursor 是下一页游标，空串表示没有下一页。
	NextCursor string `json:"next_cursor"`
}

// newBillingRequest 构造积分通道的 GET 请求，写入 web 请求头（个人号不带 X-Org-Code）。
// [参数] ctx：请求上下文；sa：账号凭据；path：上游路径（可带查询串）。
// [返回] *http.Request：可发送的上游请求；error：构造失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 按 DEC-08 统一积分通道请求头。
func newBillingRequest(ctx context.Context, sa *storedAuth, path string) (*http.Request, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil stored auth")
	}
	endpoint := strings.TrimRight(upstreamBaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	fp := currentFingerprint()
	deviceID := firstNonEmptyString(strings.TrimSpace(sa.DeviceID), deriveDeviceID(sa.UserID))
	applyWebHeaders(req, fp, deviceID, sa.OfficeIdentity, sa.AccessToken)
	return req, nil
}

// doBillingGET 发送积分通道 GET 请求并解析 data 对象与业务码。
// [参数] ctx：请求上下文；sa：账号凭据；path：上游路径（可带查询串）。
// [返回] map[string]any：响应 data 对象；error：网络失败、非 200 或业务码非 0 时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 统一积分通道的响应校验。
func doBillingGET(ctx context.Context, sa *storedAuth, path string) (map[string]any, error) {
	req, err := newBillingRequest(ctx, sa, path)
	if err != nil {
		return nil, err
	}
	status, body, err := doUpstreamJSON(ctx, newUpstreamClient(upstreamTimeout), req)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("billing %s http %d: %s", path, status, redactErrorMessage(upstreamErrorMessage(status, body)))
	}
	var env struct {
		Code    any            `json:"code"`
		Msg     any            `json:"msg"`
		Message any            `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("billing %s decode: %w", path, err)
	}
	if code, ok := jsonIntValue(env.Code); ok && code != 0 {
		return nil, fmt.Errorf("billing %s code=%d %s", path, code, redactErrorMessage(firstNonEmptyString(jsonStringValue(env.Msg), jsonStringValue(env.Message))))
	}
	if env.Data == nil {
		return nil, fmt.Errorf("billing %s missing data", path)
	}
	return env.Data, nil
}

// jsonInt64Ptr 读取 JSON 数值字段为 int64 指针，字段缺失或非整数时返回 nil。
// [参数] data：JSON 对象；key：字段名。
// [返回] *int64：字段值指针；缺失或非法时为 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-07 区分「字段缺失」与「值为 0」。
func jsonInt64Ptr(data map[string]any, key string) *int64 {
	v, ok := data[key]
	if !ok || v == nil {
		return nil
	}
	switch n := v.(type) {
	case float64:
		if n != float64(int64(n)) {
			return nil
		}
		out := int64(n)
		return &out
	case int:
		out := int64(n)
		return &out
	case int64:
		out := n
		return &out
	case json.Number:
		if parsed, err := n.Int64(); err == nil {
			return &parsed
		}
	}
	return nil
}

// parseSettingInfo 把 setting_info 的 data 对象解析为 userResource。
// [参数] data：setting_info 响应 data；channel：命中的通道路径。
// [返回] *userResource：解析结果；error：缺少 available_points 键时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 按 DEC-08 读取 available_points 与 daily_point_claim。
func parseSettingInfo(data map[string]any, channel string) (*userResource, error) {
	available := jsonInt64Ptr(data, "available_points")
	if available == nil {
		return nil, fmt.Errorf("billing %s missing available_points", channel)
	}
	res := &userResource{
		AvailablePoints: available,
		Channel:         channel,
	}
	if claim, ok := data["daily_point_claim"].(map[string]any); ok && claim != nil {
		res.DailyPointClaim = parseDailyPointClaim(claim)
	}
	return res, nil
}

// parseDailyPointClaim 把 daily_point_claim 对象解析为规范化结构。
// [参数] claim：daily_point_claim JSON 对象。
// [返回] *dailyPointClaim：解析后的每日领取状态。
// 最近修改时间：2026-12-21；改动原因：TASK-07 读取每日领取状态，供 TASK-09 复用。
func parseDailyPointClaim(claim map[string]any) *dailyPointClaim {
	out := &dailyPointClaim{
		Enabled: jsonBoolValue(claim["enabled"]),
		Status:  jsonStringValue(claim["status"]),
	}
	if points := jsonInt64Ptr(claim, "points"); points != nil {
		out.Points = *points
	}
	if ts := jsonInt64Ptr(claim, "business_date_timestamp"); ts != nil {
		out.BusinessDateTimestamp = *ts
	}
	return out
}

// jsonBoolValue 读取 JSON 布尔字段，兼容字符串 "true" 形态。
// [参数] v：JSON 值。
// [返回] bool：布尔取值，无法识别时为 false。
// 最近修改时间：2026-12-21；改动原因：TASK-07 解析 enabled 等布尔字段。
func jsonBoolValue(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return strings.EqualFold(strings.TrimSpace(val), "true")
	default:
		return false
	}
}

// parseBalance 把 balance 响应 data 解析为 userResource。
// [参数] data：balance 响应 data。
// [返回] *userResource：解析结果；error：缺少 available_points 键时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 按 DEC-08 读取 balance 通道字段。
func parseBalance(data map[string]any) (*userResource, error) {
	available := jsonInt64Ptr(data, "available_points")
	if available == nil {
		return nil, fmt.Errorf("billing %s missing available_points", billingBalancePath)
	}
	return &userResource{
		AvailablePoints:       available,
		TotalChargeablePoints: jsonInt64Ptr(data, "total_chargeable_points"),
		RewardPoints:          jsonInt64Ptr(data, "reward_points"),
		TopupPoints:           jsonInt64Ptr(data, "topup_points"),
		Channel:               billingBalancePath,
	}, nil
}

// fetchUserResource 按 DEC-08 的通道顺序读取账号积分：setting_info v2 → v3 → balance。
//
// 个人号只走个人通道（不带 X-Org-Code）；团队号先带 X-Org-Code 调 org 通道，
// 失败再回退个人通道序列。任何通道成功即返回，全部失败时返回最后一个错误。
// [参数] ctx：请求上下文；auth：账号凭据。
// [返回] *userResource：规范化积分结果；error：全部通道失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 实现 DEC-08 的积分通道回退顺序。
func fetchUserResource(ctx context.Context, auth *storedAuth) (*userResource, error) {
	if auth == nil {
		return nil, fmt.Errorf("nil stored auth")
	}
	channels := make([]string, 0, 4)
	if isTeam(auth.OfficeIdentity) {
		channels = append(channels, billingOrgSettingInfoPath)
	}
	channels = append(channels, billingSettingInfoV2Path, billingSettingInfoV3Path, billingBalancePath)
	var lastErr error
	for _, path := range channels {
		data, err := doBillingGET(ctx, auth, path)
		if err != nil {
			lastErr = err
			continue
		}
		// 1. balance 通道字段口径与他人不同，走独立解析。
		if path == billingBalancePath {
			res, parseErr := parseBalance(data)
			if parseErr != nil {
				lastErr = parseErr
				continue
			}
			return res, nil
		}
		// 2. setting_info 通道（v2、v3 与 org 通道）解析 available_points 与 daily_point_claim。
		res, parseErr := parseSettingInfo(data, path)
		if parseErr != nil {
			lastErr = parseErr
			continue
		}
		return res, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("billing: no channel available")
	}
	return nil, lastErr
}

// buildBillsPath 拼装账单查询路径与查询串：paging.limit、type 与可选 cursor。
// [参数] cursor：翻页游标，空串时不追加。
// [返回] string：带查询串的上游路径。
// 最近修改时间：2026-12-21；改动原因：TASK-07 对齐实测查询串（page 与 page_size 无效）。
func buildBillsPath(cursor string) string {
	query := url.Values{}
	query.Set(billingBillsLimitParam, fmt.Sprintf("%d", billingBillsLimit))
	query.Set(billingBillsTypeParam, billingBillsType)
	if strings.TrimSpace(cursor) != "" {
		query.Set(billingBillsCursorParam, strings.TrimSpace(cursor))
	}
	return billingBillsPath + "?" + query.Encode()
}

// fetchBills 请求积分账单一页，解析 data.items 与 data.has_more、data.next_cursor。
// [参数] ctx：请求上下文；auth：账号凭据；cursor：翻页游标，空串表示第一页。
// [返回] billPage：本页账单；error：请求或解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-07 实现积分账单读取。
func fetchBills(ctx context.Context, auth *storedAuth, cursor string) (billPage, error) {
	path := buildBillsPath(cursor)
	data, err := doBillingGET(ctx, auth, path)
	if err != nil {
		return billPage{}, err
	}
	page := billPage{
		HasMore:    jsonBoolValue(data["has_more"]),
		NextCursor: jsonStringValue(data["next_cursor"]),
	}
	rawItems, ok := data["items"].([]any)
	if !ok {
		return page, nil
	}
	page.Items = make([]billItem, 0, len(rawItems))
	for _, raw := range rawItems {
		obj, ok := raw.(map[string]any)
		if !ok || obj == nil {
			continue
		}
		item := billItem{
			BillID:             jsonStringValue(obj["bill_id"]),
			BizID:              jsonStringValue(obj["biz_id"]),
			BizType:            jsonStringValue(obj["biz_type"]),
			ClientType:         jsonStringValue(obj["client_type"]),
			ConsumeProductCode: jsonStringValue(obj["consume_product_code"]),
			CreatedAt:          jsonStringValue(obj["created_at"]),
			EventName:          jsonStringValue(obj["event_name"]),
			GroupID:            jsonStringValue(obj["group_id"]),
			Subtitle:           jsonStringValue(obj["subtitle"]),
		}
		if count := jsonInt64Ptr(obj, "bill_count"); count != nil {
			item.BillCount = *count
		}
		if points := jsonInt64Ptr(obj, "points"); points != nil {
			item.Points = *points
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

// totalCredits 把多份积分快照求和：跳过任意字段为 unknownCredits 的快照。
// [参数] snaps：按账号顺序排列的积分快照列表。
// [返回] int64：可统计快照的可用积分之和。
// 最近修改时间：2026-12-21；改动原因：TASK-07 在服务端统一总积分口径，未知 -1 不参与求和。
func totalCredits(snaps []creditSnapshot) int64 {
	var sum int64
	for _, snap := range snaps {
		if snap.Available < 0 || snap.Total < 0 || snap.Used < 0 {
			continue
		}
		sum += snap.Available
	}
	return sum
}
