package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestFetchOAuthQuotaKeepsSigninPointsOutOfBalance 验证签到积分不写进余额口径。
//
// 场景：会员信息接口失败（上游异常），只有签到接口可用——上游签到日历里有
// 今日可领的 1000 积分。
//
// 为什么余额必须留空：
//   - 签到积分尚未入账，不是可用余额；
//   - 写进 Credit 会让禁用判据读到虚高读数，402 停用的账号下一轮就被
//     判为「已回升」而恢复，恢复滞回线因此完全失效；
//   - 生产实测签到积分与会员余额同池（领取后 free_remaining_amount 由 0
//     变 1000），但那是「领取之后」，领取之前不算余额。
//
// 因此余额字段必须为空，签到积分只落在独立字段上。
// [参数] t：测试句柄。
// [返回] 无。
func TestFetchOAuthQuotaKeepsSigninPointsOutOfBalance(t *testing.T) {
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		if json.Unmarshal(payload, &req) == nil {
			if strings.Contains(req.URL, "/minimax-cloud/api/v1/signin/status") {
				// 上游真实结构：scene + days 日历，今日可领 1000 积分。
				body := `{"base_resp":{"status_code":0,"status_msg":""},"data":{"scene":2,"days":[{"day_no":2,"points":1000,"status":2,"is_today":true}]}}`
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
			}
		}
		// 会员信息接口正常返回，但没有积分余额字段（上游异常或该账号无余额口径）。
		// 这是签到兜底的真实触发路径：会员成功但 Credit 为空。
		body := `{"data":{"has_token_plan":true,"op_group_id":"310001","token_plan_tier":"Build"}}`
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
	})
	m.cfg.Region = "cn"

	snapshot, err := m.fetchOAuthQuota(context.Background(), authRecord{
		Type: ProviderID, Region: "cn", KeyType: "oauth", AccessToken: "token-abc", RealUserID: "42",
	})
	if err != nil {
		t.Fatalf("fetchOAuthQuota returned error: %v", err)
	}
	// 关键断言：余额字段必须为空。
	if snapshot.Credit != "" {
		t.Fatalf("credit balance = %q, want empty (signin points must not enter the balance)", snapshot.Credit)
	}
	if snapshot.SigninPoints != 1000 {
		t.Fatalf("signin points = %d, want 1000", snapshot.SigninPoints)
	}
	if !snapshot.SigninClaimable {
		t.Fatal("signin claimable must be reported")
	}
	if snapshot.CreditNote == "" {
		t.Fatal("credit note must explain the reading")
	}
}
