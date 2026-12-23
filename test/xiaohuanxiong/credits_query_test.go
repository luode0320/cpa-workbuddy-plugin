package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// xhxCreditsTestAuth 构造测试用脱敏账号凭据。
// [参数] uid：账号标识；officeIdentity：办公身份（personal 或团队码）。
// [返回] *storedAuth：带有效访问令牌的测试凭据。
// 最近修改时间：2026-12-21；改动原因：TASK-07 简化积分通道测试账号构造。
func xhxCreditsTestAuth(t *testing.T, uid, officeIdentity string) *storedAuth {
	t.Helper()
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": uid,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	return &storedAuth{
		Type:           providerName,
		Provider:       providerName,
		AccessToken:    token,
		UserID:         uid,
		DeviceID:       deriveDeviceID(uid),
		OfficeIdentity: officeIdentity,
		ExpiresAt:      time.Now().Add(time.Hour).Unix(),
	}
}

// xhxCreditsMockServer 构造积分通道 mock 上游，记录请求路径与查询串并按 path 返回预设响应。
// [参数] t：测试上下文；routes：路径到处理器映射（键为不带查询串的路径）。
// [返回] *httptest.Server：本地服务；*[]string：按序记录的请求路径（含查询串）；*sync.Map：按路径累计的命中计数映射。
// 最近修改时间：2026-12-21；改动原因：TASK-07 统计各通道命中次数与顺序。
func xhxCreditsMockServer(t *testing.T, handlers map[string]func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]string, *sync.Map, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var hits []string
	counts := &sync.Map{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if v, ok := counts.Load(r.URL.Path); ok {
			counts.Store(r.URL.Path, v.(int)+1)
		} else {
			counts.Store(r.URL.Path, 1)
		}
		handler, ok := handlers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits, counts, &mu
}

// xhxCreditsWriteAuthFile 在测试 auth 目录写入一份脱敏账号文件并返回其路径。
// [参数] t：测试上下文；dir：auth 目录；uid：账号标识；officeIdentity：办公身份。
// [返回] string：写入的文件路径。
// 最近修改时间：2026-12-21；改动原因：TASK-07 构造 /credits 遍历所需的物理 auth 文件。
func xhxCreditsWriteAuthFile(t *testing.T, dir, uid, officeIdentity string) string {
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

// TestFetchUserResourceChannelOrder 断言 DEC-08 通道回退顺序：v2 → v3 → balance，个人号不带 X-Org-Code。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 覆盖 AC-07-3 的通道回退与请求头断言。
func TestFetchUserResourceChannelOrder(t *testing.T) {
	// 1. v2 成功时只命中 v2，且个人号请求不带 X-Org-Code。
	var v2Hits int32
	var orgHeaderOnV2 string
	server, hits, _, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&v2Hits, 1)
			orgHeaderOnV2 = r.Header.Get(headerOrgCode)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{
				"code": 0,
				"data": map[string]any{
					"available_points": 5226,
					"daily_point_claim": map[string]any{
						"enabled":                 true,
						"status":                  "claimable",
						"points":                  300,
						"business_date_timestamp": int64(1797782400000),
					},
				},
			}))
		},
	})
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() { upstreamBaseURL = before })
	auth := xhxCreditsTestAuth(t, "uid-order-v2", "personal")
	res, err := fetchUserResource(context.Background(), auth)
	if err != nil {
		t.Fatalf("v2 通道应成功: %v", err)
	}
	if v2Hits != 1 || res.Channel != billingSettingInfoV2Path {
		t.Fatalf("v2 通道命中不符合预期: hits=%d channel=%q", v2Hits, res.Channel)
	}
	if orgHeaderOnV2 != "" {
		t.Fatalf("个人号不应带 X-Org-Code，实际 %q", orgHeaderOnV2)
	}
	if res.AvailablePoints == nil || *res.AvailablePoints != 5226 {
		t.Fatalf("available_points 解析不符合预期: %+v", res.AvailablePoints)
	}
	if res.DailyPointClaim == nil || res.DailyPointClaim.Status != "claimable" || res.DailyPointClaim.Points != 300 {
		t.Fatalf("daily_point_claim 解析不符合预期: %+v", res.DailyPointClaim)
	}
	if len(*hits) != 1 {
		t.Fatalf("v2 成功时不应命中其他通道: %v", *hits)
	}
	// 2. v2 失败回退 v3：v3 成功时命中顺序为 v2、v3。
	server2, hits2, _, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":500,"msg":"boom"}`))
		},
		billingSettingInfoV3Path: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{"code": 0, "data": map[string]any{"available_points": 4000}}))
		},
	})
	upstreamBaseURL = server2.URL
	res3, err := fetchUserResource(context.Background(), auth)
	if err != nil {
		t.Fatalf("v3 回退应成功: %v", err)
	}
	if res3.Channel != billingSettingInfoV3Path || *res3.AvailablePoints != 4000 {
		t.Fatalf("v3 回退结果不符合预期: %+v", res3)
	}
	if len(*hits2) != 2 || !strings.HasPrefix((*hits2)[0], billingSettingInfoV2Path) || !strings.HasPrefix((*hits2)[1], billingSettingInfoV3Path) {
		t.Fatalf("v2→v3 回退顺序不符合预期: %v", *hits2)
	}
	// 3. v2 与 v3 均失败回退 balance：命中顺序为 v2、v3、balance。
	server3, hits3, _, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		billingSettingInfoV3Path: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		},
		billingBalancePath: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{"code": 0, "data": map[string]any{
				"available_points":        5226,
				"total_chargeable_points": 5300,
				"reward_points":           5226,
				"topup_points":            0,
			}}))
		},
	})
	upstreamBaseURL = server3.URL
	resBal, err := fetchUserResource(context.Background(), auth)
	if err != nil {
		t.Fatalf("balance 回退应成功: %v", err)
	}
	if resBal.Channel != billingBalancePath || *resBal.TotalChargeablePoints != 5300 {
		t.Fatalf("balance 回退结果不符合预期: %+v", resBal)
	}
	if len(*hits3) != 3 || !strings.HasPrefix((*hits3)[0], billingSettingInfoV2Path) ||
		!strings.HasPrefix((*hits3)[1], billingSettingInfoV3Path) || !strings.HasPrefix((*hits3)[2], billingBalancePath) {
		t.Fatalf("v2→v3→balance 回退顺序不符合预期: %v", *hits3)
	}
	// 4. 团队号先带 X-Org-Code 调 org 通道，成功时不再走 v2。
	var teamOrgHeader string
	teamServer, teamHits, _, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingOrgSettingInfoPath: func(w http.ResponseWriter, r *http.Request) {
			teamOrgHeader = r.Header.Get(headerOrgCode)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{"code": 0, "data": map[string]any{"available_points": 777}}))
		},
	})
	upstreamBaseURL = teamServer.URL
	teamAuth := &storedAuth{
		AccessToken:    auth.AccessToken,
		UserID:         "uid-order-team",
		DeviceID:       deriveDeviceID("uid-order-team"),
		OfficeIdentity: "org-code-123",
	}
	teamRes, err := fetchUserResource(context.Background(), teamAuth)
	if err != nil {
		t.Fatalf("团队号 org 通道应成功: %v", err)
	}
	if teamOrgHeader != "org-code-123" {
		t.Fatalf("团队号应带 X-Org-Code，实际 %q", teamOrgHeader)
	}
	if teamRes.Channel != billingOrgSettingInfoPath || len(*teamHits) != 1 {
		t.Fatalf("团队号 org 通道命中不符合预期: hits=%v channel=%q", *teamHits, teamRes.Channel)
	}
}

// TestFetchBillsQueryStringAndPaging 断言账单请求查询串含 paging.limit=20 与 type=all，且翻页追加 cursor。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 覆盖 TEST-07 的 bills 查询串与翻页断言。
func TestFetchBillsQueryStringAndPaging(t *testing.T) {
	if limit := billingBillsLimitParam + "=20"; !strings.Contains(buildBillsPath(""), limit) {
		t.Fatalf("bills 路径缺少 %s: %s", limit, buildBillsPath(""))
	}
	if typ := billingBillsTypeParam + "=all"; !strings.Contains(buildBillsPath(""), typ) {
		t.Fatalf("bills 路径缺少 %s: %s", typ, buildBillsPath(""))
	}
	if strings.Contains(buildBillsPath(""), "page=") || strings.Contains(buildBillsPath(""), "page_size=") {
		t.Fatalf("bills 路径不应使用 page 或 page_size: %s", buildBillsPath(""))
	}
	if cursor := buildBillsPath("cursor-2"); !strings.Contains(cursor, billingBillsCursorParam+"=cursor-2") {
		t.Fatalf("bills 翻页路径缺少 cursor: %s", cursor)
	}
	// 1. 第一页：解析 data.items 全部字段与 has_more、next_cursor。
	server, hits, _, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingBillsPath: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{
				"code": 0,
				"data": map[string]any{
					"has_more":    true,
					"next_cursor": "cursor-2",
					"items": []map[string]any{
						{
							"bill_id":              "bill-1",
							"bill_count":           1,
							"biz_id":               "biz-1",
							"biz_type":             "desktop",
							"client_type":          "desktop",
							"consume_product_code": "chat",
							"created_at":           "2026-12-21 10:00:00",
							"event_name":           "consume",
							"group_id":             "g-1",
							"points":               -50,
							"subtitle":             "对话消耗",
						},
						{
							"bill_id":    "bill-2",
							"biz_type":   "desktop",
							"event_name": "reward_grant",
							"points":     3000,
							"subtitle":   "登录奖励",
						},
					},
				},
			}))
		},
	})
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() { upstreamBaseURL = before })
	auth := xhxCreditsTestAuth(t, "uid-bills", "personal")
	page, err := fetchBills(context.Background(), auth, "")
	if err != nil {
		t.Fatalf("fetchBills 失败: %v", err)
	}
	if !page.HasMore || page.NextCursor != "cursor-2" {
		t.Fatalf("账单分页字段不符合预期: %+v", page)
	}
	if len(page.Items) != 2 {
		t.Fatalf("账单条目数期望 2，实际 %d", len(page.Items))
	}
	first := page.Items[0]
	if first.BillID != "bill-1" || first.BillCount != 1 || first.BizID != "biz-1" || first.BizType != "desktop" ||
		first.ClientType != "desktop" || first.ConsumeProductCode != "chat" || first.CreatedAt != "2026-12-21 10:00:00" ||
		first.EventName != "consume" || first.GroupID != "g-1" || first.Points != -50 || first.Subtitle != "对话消耗" {
		t.Fatalf("账单条目字段不符合预期: %+v", first)
	}
	if len(*hits) != 1 || !strings.Contains((*hits)[0], "paging.limit=20") || !strings.Contains((*hits)[0], "type=all") {
		t.Fatalf("bills 请求查询串不符合预期: %v", *hits)
	}
	// 2. 翻页请求带 cursor 参数。
	_, err = fetchBills(context.Background(), auth, "cursor-2")
	if err != nil {
		t.Fatalf("fetchBills 翻页失败: %v", err)
	}
	if len(*hits) != 2 || !strings.Contains((*hits)[1], "cursor=cursor-2") {
		t.Fatalf("翻页请求应带 cursor 参数: %v", *hits)
	}
}

// TestTotalCreditsAndCreditsResponse 断言 total 等于非 -1 快照之和，unknown_count 等于 -1 条数。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 覆盖 AC-07-2 的总积分汇总断言。
func TestTotalCreditsAndCreditsResponse(t *testing.T) {
	snaps := []creditSnapshot{
		{Total: 5300, Available: 5226, Used: 74},
		{Total: 100, Available: 80, Used: 20},
		{Total: unknownCredits, Available: unknownCredits, Used: unknownCredits},
		{Total: 200, Available: unknownCredits, Used: unknownCredits},
	}
	if got := totalCredits(snaps); got != 5306 {
		t.Fatalf("总积分应跳过 -1 只求和非负快照，期望 5306，实际 %d", got)
	}
	// 1. 响应 JSON 字段带 JSON 标签且数值与构造数据一致。
	resp := creditsResponse{
		Items: []creditsItem{
			{AuthIndex: "uid-a", ExpiresAt: "2027-01-01T00:00:00Z", Credits: snaps[0]},
			{AuthIndex: "uid-b", Credits: snaps[1]},
			{AuthIndex: "uid-c", Credits: snaps[2]},
		},
		Total:        totalCredits([]creditSnapshot{snaps[0], snaps[1], snaps[2]}),
		UnknownCount: 1,
	}
	raw := xhxMustJSON(t, resp)
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("序列化 creditsResponse 失败: %v", err)
	}
	if decoded["total"] == nil || decoded["unknown_count"] == nil || decoded["items"] == nil {
		t.Fatalf("creditsResponse 缺少带 JSON 标签的字段: %s", string(raw))
	}
	if decoded["total"].(float64) != 5306 || decoded["unknown_count"].(float64) != 1 {
		t.Fatalf("creditsResponse 汇总数值不符合预期: %s", string(raw))
	}
	items, _ := decoded["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("creditsResponse items 缺失: %s", string(raw))
	}
	firstItem, _ := items[0].(map[string]any)
	if firstItem["expires_at"] != "2027-01-01T00:00:00Z" {
		t.Fatalf("creditsItem 缺少带 JSON 标签的 expires_at 字段: %s", string(raw))
	}
	if strings.Contains(string(raw), "access_token") || strings.Contains(string(raw), "Bearer ") {
		t.Fatalf("creditsResponse 不应包含令牌: %s", string(raw))
	}
}

// TestAuthExpiresAtRFC3339 断言授权到期时间按 RFC3339 UTC 输出，未知凭据返回空串不展示。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-24；改动原因：覆盖面板账号卡「授权到期」展示的后端字段。
func TestAuthExpiresAtRFC3339(t *testing.T) {
	if got := authExpiresAtRFC3339(nil); got != "" {
		t.Fatalf("nil 凭据应返回空串，实际 %q", got)
	}
	if got := authExpiresAtRFC3339(&storedAuth{}); got != "" {
		t.Fatalf("expires_at 为 0 应返回空串，实际 %q", got)
	}
	const expires = int64(1800548591)
	want := time.Unix(expires, 0).UTC().Format(time.RFC3339)
	if got := authExpiresAtRFC3339(&storedAuth{ExpiresAt: expires}); got != want {
		t.Fatalf("到期时间期望 %q，实际 %q", want, got)
	}
}

// TestHandleCreditsQueryAndRoute 断言 /credits 经 handleManagement 可达且逐账号结果与汇总正确。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 覆盖 AC-07-2 与 AC-07-4 的端到端断言。
func TestHandleCreditsQueryAndRoute(t *testing.T) {
	_ = xhxUseTestCredits(t)
	authDir := xhxUseTestAuthDir(t)
	xhxCreditsWriteAuthFile(t, authDir, "uid-credits-ok", "personal")
	xhxCreditsWriteAuthFile(t, authDir, "uid-credits-fail", "personal")
	server, _, counts, _ := xhxCreditsMockServer(t, map[string]func(w http.ResponseWriter, r *http.Request){
		billingSettingInfoV2Path: func(w http.ResponseWriter, r *http.Request) {
			// 按设备头区分账号：失败账号返回 500 使三通道全部失败。
			if r.Header.Get(headerClientDeviceID) == deriveDeviceID("uid-credits-fail") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{
				"code": 0,
				"data": map[string]any{
					"available_points":  5451,
					"daily_point_claim": map[string]any{"enabled": true, "status": "claimed", "points": 300},
				},
			}))
		},
	})
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() { upstreamBaseURL = before })
	// 1. 路由表包含 Path 为 /credits 的条目。
	reg := managementRegistration()
	found := false
	for _, route := range reg.Routes {
		if route.Path == managementBase+"/credits" {
			found = true
			if route.Method != http.MethodGet {
				t.Fatalf("/credits 路由方法期望 GET，实际 %s", route.Method)
			}
		}
	}
	if !found {
		t.Fatalf("managementRegistration() 缺少 /credits 路由条目: %+v", reg.Routes)
	}
	// 2. 经 handleManagement 调用 /credits 可达。
	reqRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   managementBase + "/credits",
	})
	rawResp, err := handleManagement(reqRaw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("解析 /credits 响应失败: %v", err)
	}
	if !env.OK {
		t.Fatalf("/credits 响应期望 ok=true，实际: %+v", env.Error)
	}
	var resp creditsResponse
	xhxDecodeManagementResult(t, env, &resp)
	if len(resp.Items) != 2 {
		t.Fatalf("条目数期望 2，实际 %d: %+v", len(resp.Items), resp.Items)
	}
	if resp.Total != 5451 || resp.UnknownCount != 1 {
		t.Fatalf("汇总不符合预期: total=%d unknown=%d", resp.Total, resp.UnknownCount)
	}
	var okItem, failItem *creditsItem
	for i := range resp.Items {
		switch resp.Items[i].AuthIndex {
		case "uid-credits-ok":
			okItem = &resp.Items[i]
		case "uid-credits-fail":
			failItem = &resp.Items[i]
		}
	}
	if okItem == nil || failItem == nil {
		t.Fatalf("缺少预期账号条目: %+v", resp.Items)
	}
	if okItem.Credits.Available != 5451 || okItem.Credits.Total != 5451 || okItem.Credits.Used != 0 {
		t.Fatalf("成功账号快照不符合预期: %+v", okItem.Credits)
	}
	if okItem.Channel != billingSettingInfoV2Path || okItem.Error != "" {
		t.Fatalf("成功账号通道或错误字段不符合预期: %+v", okItem)
	}
	if failItem.Credits.Available != unknownCredits || failItem.Credits.Total != unknownCredits {
		t.Fatalf("失败账号应记 -1: %+v", failItem.Credits)
	}
	if failItem.Error == "" {
		t.Fatalf("失败账号应带 error 文本")
	}
	if v, ok := counts.Load(billingSettingInfoV2Path); !ok || v.(int) != 2 {
		t.Fatalf("v2 通道应被两个账号各命中一次，实际 %v", v)
	}
	// 3. 按 auth_index 单账号查询只返回匹配账号。
	singleRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   managementBase + "/credits",
		"query":  map[string][]string{creditsQueryAuthIndexKey: {"uid-credits-ok"}},
	})
	singleResp, err := handleManagement(singleRaw)
	if err != nil {
		t.Fatalf("单账号 /credits 返回错误: %v", err)
	}
	var singleEnv envelope
	if err := json.Unmarshal(singleResp, &singleEnv); err != nil {
		t.Fatalf("解析单账号 /credits 响应失败: %v", err)
	}
	if !singleEnv.OK {
		t.Fatalf("单账号 /credits 期望 ok=true，实际: %+v", singleEnv.Error)
	}
	var single creditsResponse
	xhxDecodeManagementResult(t, singleEnv, &single)
	if len(single.Items) != 1 || single.Items[0].AuthIndex != "uid-credits-ok" || single.Total != 5451 || single.UnknownCount != 0 {
		t.Fatalf("单账号查询结果不符合预期: %+v", single)
	}
}

// TestHandleManagementUnknownRoute 断言未知管理路由返回明确错误而非静默成功。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-07 覆盖管理路由分派的错误路径断言。
func TestHandleManagementUnknownRoute(t *testing.T) {
	reqRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   managementBase + "/not-exist",
	})
	rawResp, err := handleManagement(reqRaw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if env.OK || env.Error == nil || env.Error.Code != "management_not_found" {
		t.Fatalf("未知路由应返回 management_not_found，实际: %s", string(rawResp))
	}
}
