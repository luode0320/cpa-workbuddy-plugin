package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestManagementRoutesExposeQuotaEndpoint 校验配额路由已注册到宿主。
//
// 路由没登记时面板会拿到 404，而面板是无从分辨「后端没这个能力」与「请求失败」的。
//
// 路由名必须是 /credits 而不是 /quota：宿主已注册 mgmt.GET("/plugins/:id/quota")，
// 插件同名路由会被宿主判定为冲突并跳过（生产实测返回 400 auth_index is required）。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，防止路由漂移导致面板 404。
func TestManagementRoutesExposeQuotaEndpoint(t *testing.T) {
	reg := managementRegistration()
	found := false
	for _, route := range reg.Routes {
		if route.Path == "/plugins/"+providerName+"/credits" {
			found = true
			if route.Method != http.MethodGet {
				t.Errorf("配额路由方法应为 GET，实际 %s", route.Method)
			}
		}
		if route.Path == "/plugins/"+providerName+"/quota" {
			t.Error("不应再注册 /quota 路由：宿主同名路由会抢占插件路由")
		}
	}
	if !found {
		t.Fatal("宿主注册表里应包含 /credits 配额路由")
	}
}

// TestHandleQuotaQueryRejectsUnknownAccount 校验查不存在的账号时明确报错。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，账号定位失败路径。
func TestHandleQuotaQueryRejectsUnknownAccount(t *testing.T) {
	isolateAccounts(t)

	res := handleQuotaQuery(pluginapi.ManagementRequest{
		Query: map[string][]string{"auth_index": {"doubao-quota-notexist"}},
	})
	if res["error"] == nil {
		t.Fatalf("账号不存在时应报错，实际 %+v", res)
	}
}

// TestHandleQuotaQueryReturnsEmptyListWhenNoAccounts 校验无账号时返回空列表而不是报错。
//
// 面板首次使用时账号目录是空的，这属于正常状态：返回空列表让前端显示
// 「暂无账号」，返回错误反而会弹一个误导性的失败提示。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，空账号列表路径。
func TestHandleQuotaQueryReturnsEmptyListWhenNoAccounts(t *testing.T) {
	isolateAccounts(t)

	res := handleQuotaQuery(pluginapi.ManagementRequest{})
	if res["error"] != nil {
		t.Fatalf("无账号时应返回空列表而非错误，实际 %+v", res)
	}
	quotas, _ := res["quotas"].([]*quotaInfo)
	if len(quotas) != 0 {
		t.Fatalf("无账号时额度列表应为空，实际 %d 条", len(quotas))
	}
}

// TestFetchQuotaForPanelDegradesOnError 校验单账号失败时降级为带 error 的视图。
//
// 面板要的是「每个账号一行额度」：一个账号查不到不能让整次查询失败，
// 否则其它账号的额度也一起看不到。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，失败降级路径。
func TestFetchQuotaForPanelDegradesOnError(t *testing.T) {
	isolateAccounts(t)
	// 放开账号闸门：默认最小间隔 2 秒会让每个用例白等一轮，与被测逻辑无关。
	defer swapThrottleSetting(throttleSetting{maxInflight: 4, minInterval: 0, backoff: time.Millisecond})()
	stub := quotaStubServer(t, `{"code":710012001,"msg":"未登录","data":{}}`)
	defer swapQuotaWarmUpBase(t, stub)()
	defer swapQuotaEndpoint(stub)()

	info := fetchQuotaForPanel(&StoredAuth{AuthID: "doubao-quota-degrade"}, quotaLookupTimeout)
	if info == nil {
		t.Fatal("失败时也应返回额度视图")
	}
	if info.Error == "" {
		t.Error("失败时应带 error 说明")
	}
	if info.AuthID != "doubao-quota-degrade" {
		t.Errorf("降级视图应保留账号标识，实际 %q", info.AuthID)
	}
}

// TestFetchQuotaForPanelHandlesNilAccount 校验空账号不被当成正常结果。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，空账号防护。
func TestFetchQuotaForPanelHandlesNilAccount(t *testing.T) {
	info := fetchQuotaForPanel(nil, quotaLookupTimeout)
	if info == nil {
		t.Fatal("空账号也应返回额度视图")
	}
	if info.Error == "" {
		t.Error("空账号应带 error 说明")
	}
}

// quotaStubServer 起一个返回固定响应体的桩服务，并把额度端点指过去。
//
// 配额链路必须能在 httptest 下验证：真连上游既慢又不稳定，CI 环境更没有
// 稳定外网，依赖真实网络的用例会变成随机失败。
// [参数] t: 测试上下文；body: 固定响应体。
// [返回] 桩服务基址（已注册清理）。
// 最近修改时间：2026-12-13 02:50:00；改动原因：新增，额度链路桩服务。
func quotaStubServer(t *testing.T, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// swapQuotaWarmUpBase 把站点预热基址指向桩服务。
//
// newUpstreamClient 会先预热一次站点首页补齐替代会话 Cookie，那次请求打的是
// 真实站点：单测里既慢又不稳定，CI 环境更会直接失败，因此必须一并指向桩。
// [参数] t: 测试上下文；base: 桩服务基址。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-13 03:05:00；改动原因：新增，配额单测脱离真实网络。
func swapQuotaWarmUpBase(t *testing.T, base string) func() {
	t.Helper()
	prev := siteWarmUpOverride
	siteWarmUpOverride = base
	return func() { siteWarmUpOverride = prev }
}

// TestFetchQuotaForPanelFlagsInvalidAuth 校验登录态失效被单独标记。
//
// 登录态失效对应的处置是重新授权，与「额度暂时查不到」不是一回事，
// 面板要靠这个标记给出不同的提示文案。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，登录态失效标记。
func TestFetchQuotaForPanelFlagsInvalidAuth(t *testing.T) {
	isolateAccounts(t)
	defer swapThrottleSetting(throttleSetting{maxInflight: 4, minInterval: 0, backoff: time.Millisecond})()
	stub := quotaStubServer(t, `{"code":710012001,"msg":"未登录","data":{}}`)
	defer swapQuotaWarmUpBase(t, stub)()
	defer swapQuotaEndpoint(stub)()

	info := fetchQuotaForPanel(&StoredAuth{AuthID: "doubao-quota-invalid"}, quotaLookupTimeout)
	if info == nil {
		t.Fatal("应返回额度视图")
	}
	if !info.AuthInvalid {
		t.Error("上游回 710012001 时应标记登录态失效")
	}
}

// TestMarshalQuotaResponseEncodesJSON 校验额度响应编码为 JSON 信封。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，响应编码回归。
func TestMarshalQuotaResponseEncodesJSON(t *testing.T) {
	raw, err := makeJSONResponse(map[string]any{
		"count":  1,
		"quotas": []*quotaInfo{{AuthID: "doubao-quota-json", RemainingAmount: "2,128"}},
	})
	if err != nil {
		t.Fatalf("编码额度响应失败：%v", err)
	}
	if len(raw) == 0 {
		t.Fatal("额度响应不应为空")
	}

	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			StatusCode int    `json:"StatusCode"`
			Body       string `json:"Body"`
		} `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		t.Fatalf("解析管理响应信封失败：%v", errUnmarshal)
	}
	if !env.OK {
		t.Error("管理响应信封的 ok 字段应为 true")
	}
	if env.Result.StatusCode != http.StatusOK {
		t.Errorf("额度响应状态码应为 200，实际 %d", env.Result.StatusCode)
	}

	body, errDecode := base64.StdEncoding.DecodeString(env.Result.Body)
	if errDecode != nil {
		t.Fatalf("解码响应体失败：%v", errDecode)
	}
	var decoded map[string]any
	if errUnmarshal := json.Unmarshal(body, &decoded); errUnmarshal != nil {
		t.Fatalf("解析额度响应正文失败：%v", errUnmarshal)
	}
	quotas, _ := decoded["quotas"].([]any)
	if len(quotas) != 1 {
		t.Fatalf("额度列表应有 1 条，实际 %d 条", len(quotas))
	}
	first, _ := quotas[0].(map[string]any)
	if first["auth_id"] != "doubao-quota-json" {
		t.Errorf("额度条目应带账号标识，实际 %v", first["auth_id"])
	}
	if first["remaining_amount"] != "2,128" {
		t.Errorf("额度条目应带剩余额度，实际 %v", first["remaining_amount"])
	}
}

// TestQuotaInfoCarriesPanelContract 校验额度视图字段与面板契约一致。
//
// 面板按 remaining_amount / reset_time_text / reset_card_count 三个字段渲染，
// 少一个对应的那行就不显示。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，面板字段契约回归。
func TestQuotaInfoCarriesPanelContract(t *testing.T) {
	info := &quotaInfo{
		AuthID:          "doubao-quota-contract",
		RemainingAmount: "2,128",
		TotalAmount:     "2,142",
		UsedAmount:      "14",
		ResetTime:       1797254460185,
		ResetTimeText:   "2026-12-14 21:21:00",
		ResetCardCount:  2,
	}

	if info.RemainingAmount == "" || info.ResetTimeText == "" {
		t.Error("额度视图必须带剩余额度与重置时间")
	}
	if info.ResetCardCount != 2 {
		t.Errorf("额度视图应带重置卡张数，实际 %d", info.ResetCardCount)
	}
	if info.ResetTime == 0 {
		t.Error("额度视图应带原始重置时间戳")
	}
}

// TestUpstreamErrorUnwrapKeepsAuthFailure 校验包装后的错误仍能被识别为登录态失效。
//
// fetchQuota 的错误经过 fmt.Errorf 包装后，调用方仍要能把它取回上游错误，
// 否则面板分不出「重新授权」与「查询失败」。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增，错误链路回归。
func TestUpstreamErrorUnwrapKeepsAuthFailure(t *testing.T) {
	wrapped := fmt.Errorf("额度汇总解析失败：%w", &upstreamError{Code: 710012001, Message: "未登录"})

	var upErr *upstreamError
	if !errors.As(wrapped, &upErr) {
		t.Fatal("包装后的错误仍应能取回 upstreamError")
	}
	if !upErr.isAuthFailure() {
		t.Error("包装后的 710012001 仍应被识别为登录态失效")
	}
}
