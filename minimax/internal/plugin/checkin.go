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
	Claimable   bool    `json:"claimable"`
	ClaimedToday bool   `json:"claimed_today"`
	DayNo       int     `json:"day_no,omitempty"`
	Points      int     `json:"points,omitempty"`
	Message     string  `json:"message,omitempty"`
}

// signinEnvelope 是签到接口的通用响应外壳。
type signinEnvelope struct {
	BaseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
	Data json.RawMessage `json:"data"`
}

// fetchSignin 调用一次签到接口。
// [参数] ctx：调用上下文；record：授权账号凭据；claim：true 表示领取。
// [返回] 归一化后的签到状态。
// 最近修改时间：2026-12-11 16:28:00；改动原因：401/403 时先续期并重试一次。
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
	resp, err := send(record.AccessToken)
	if err != nil {
		return signinPanel{}, errors.New("签到请求失败：无法连接网关")
	}
	// 3. 上游拒绝令牌时续期一次并重试，续期失败才提示重新授权。
	if isOAuthRejected(resp.StatusCode) {
		refreshed, ok := m.renewOAuthTokenForRetry(ctx, record)
		if !ok {
			return signinPanel{}, errOAuthExpired
		}
		resp, err = send(refreshed.AccessToken)
		if err != nil {
			return signinPanel{}, errors.New("签到请求失败：无法连接网关")
		}
		if isOAuthRejected(resp.StatusCode) {
			return signinPanel{}, errOAuthExpired
		}
	}
	if resp.StatusCode >= 400 {
		return signinPanel{}, fmt.Errorf("签到请求失败（http %d）", resp.StatusCode)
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
// [参数] raw：上游 data 段；claim：是否为领取请求。
// [返回] 归一化结果；字段缺失时按不可领取处理。
func normalizeSignin(raw json.RawMessage, claim bool) signinPanel {
	var data map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &data) != nil {
		return signinPanel{Message: "签到数据为空"}
	}
	panel := signinPanel{}
	// 上游字段命名可能为 claimable / can_claim / claimed_today 等，逐一兼容。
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
