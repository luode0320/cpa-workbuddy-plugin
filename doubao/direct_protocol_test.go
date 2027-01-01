package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestDirectSignatureVectors 校验 passport 签名算法与固定向量一致。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，锁定 aid-sign 与 Saix 签名算法。
func TestDirectSignatureVectors(t *testing.T) {
	if got := directComputeAidSign("1072024", "/passport/web/get_qrcode/", "1767252000"); got != "99a76ee7cefd09da4b1b0634b29aa7a6836169da35c30fd91714e99a25a27ddb" {
		t.Errorf("aid-sign 向量不符：%q", got)
	}
	if got := directSaixEncode("1072024"); got != "34353237353731" {
		t.Errorf("Saix 编码向量不符：%q", got)
	}
	sign, qs := directSignPassportRequest(map[string]string{
		"aid": directCLIAID,
		"did": "7123456789012345",
		"ts":  "1767252000",
	}, nil)
	if sign != "1c7d77851c512f76dba9ca53c727c41d1d522a59c58c9cc54fa05401d4b925ad" {
		t.Errorf("passport sign 向量不符：%q", sign)
	}
	if qs != "646c6129616c61297176" {
		t.Errorf("passport qs 向量不符：%q", qs)
	}
}

// TestDirectSSEParserTextAndThinking 校验 SSE 解析器区分思考与正文并记录会话 ID。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 10040 思考切换与 10000 正文增量。
func TestDirectSSEParserTextAndThinking(t *testing.T) {
	parser := newDirectSSEParser(nil, nil, nil)
	var text, thought strings.Builder
	parser.onText = func(delta string) { text.WriteString(delta) }
	parser.onThought = func(delta string) { thought.WriteString(delta) }
	if errRead := readDirectSSEBlocks(strings.NewReader(testDirectTextSSE), 1<<20, func(block string) error {
		return parser.handleBlock(block)
	}); errRead != nil {
		t.Fatalf("解析 SSE 失败：%v", errRead)
	}
	if text.String() != "你好，世界" || thought.String() != "先思考" {
		t.Fatalf("正文或思考内容不符：text=%q thought=%q", text.String(), thought.String())
	}
	if parser.conversationID != "conv-123" {
		t.Fatalf("应记录 conversation_id，实际 %q", parser.conversationID)
	}
}

// TestDirectSSEParserErrors 校验网关错误、流式错误与风控分类。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 SSE 错误分类。
func TestDirectSSEParserErrors(t *testing.T) {
	parser := newDirectSSEParser(nil, nil, nil)
	errGateway := parser.handleBlock("event: gateway-error\ndata: {\"code\":\"710022004\",\"message\":\"Too many requests\"}")
	apiErr := errToDirectAPI(t, errGateway)
	if !apiErr.RateLimited {
		t.Fatalf("gateway-error 710022004 应归类限流：%+v", apiErr)
	}

	parser = newDirectSSEParser(nil, nil, nil)
	errLogin := parser.handleBlock("event: STREAM_ERROR\ndata: {\"error_code\":710012001,\"error_msg\":\"会话已失效\"}")
	apiErr = errToDirectAPI(t, errLogin)
	if !apiErr.LoginRequired {
		t.Fatalf("STREAM_ERROR 710012001 应归类登录失效：%+v", apiErr)
	}

	parser = newDirectSSEParser(nil, nil, nil)
	errRisk := parser.handleBlock("event: STREAM_ERROR\ndata: {\"error_code\":710022004,\"error_msg\":\"请完成验证\",\"extra\":{\"decision\":\"{\\\"from\\\":\\\"shark_admin\\\",\\\"type\\\":\\\"verify\\\",\\\"subtype\\\":\\\"semantic_reasoning\\\"}\"}}")
	apiErr = errToDirectAPI(t, errRisk)
	if !apiErr.RiskControl || apiErr.RateLimited {
		t.Fatalf("shark_admin 风控验证应归类风控而非普通限流：%+v", apiErr)
	}
}

// errToDirectAPI 断言错误为直连错误并返回该对象。
// [参数] t: 测试上下文；err: 错误。
// [返回] 直连错误对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，错误断言辅助。
func errToDirectAPI(t *testing.T, err error) *directAPIError {
	t.Helper()
	if err == nil {
		t.Fatal("预期返回直连错误，实际 nil")
	}
	apiErr, ok := err.(*directAPIError)
	if !ok || apiErr == nil {
		t.Fatalf("应为直连错误类型：%v", err)
	}
	return apiErr
}

// TestDirectErrorClassification 校验业务码、文案与 HTTP 状态分类。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 710022004 限流与权限码。
func TestDirectErrorClassification(t *testing.T) {
	if err := directToAPIError("710022004", "Too many requests. Please try again later.", 200, nil); !err.RateLimited {
		t.Fatalf("710022004 应为限流：%+v", err)
	}
	if err := directToAPIError("710012007", "The service is busy.", 200, nil); !err.RateLimited {
		t.Fatalf("710012007 应为限流：%+v", err)
	}
	if err := directToAPIError("710012001", "未登录", 0, nil); !err.LoginRequired {
		t.Fatalf("710012001 应为登录失效：%+v", err)
	}
	if err := directToAPIError("710012e3", "permission denied", 0, nil); !err.PermissionDenied {
		t.Fatalf("710012e3 应为权限拒绝：%+v", err)
	}
	if err := directToAPIError("", "访问频繁，请稍后重试", 200, nil); !err.RateLimited {
		t.Fatalf("限流文案应归类限流：%+v", err)
	}
	if ms := directParseRetryAfterMs("7", time.Now()); ms != 7000 {
		t.Fatalf("Retry-After 秒数解析不符：%d", ms)
	}
}

// TestFetchDirectModelsLoginExpiredHeader 校验响应头登录失效判定。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 x-tt-flow-login 登录失效判定。
func TestFetchDirectModelsLoginExpiredHeader(t *testing.T) {
	client := useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tt-Flow-Login", "0")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	_, errModels := client.fetchDirectModels(context.Background(), "sessionid=abc", directDevice{DeviceID: "7123456789012345"})
	apiErr := errToDirectAPI(t, errModels)
	if !apiErr.LoginRequired {
		t.Fatalf("x-tt-flow-login=0 应归类登录失效：%+v", apiErr)
	}
}

// TestChatStreamHTTPErrors 校验非 200 响应与 Retry-After 头映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖 HTTP 429 重试时长透传。
func TestChatStreamHTTPErrors(t *testing.T) {
	client := useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("rate limited"))
	})
	_, errRun := client.chatStream(context.Background(), directChatOptions{
		Cookie: "sessionid=abc",
		Device: directDevice{DeviceID: "7123456789012345"},
		Model:  directModel{ID: "9"},
		Prompt: "你好",
	})
	apiErr := errToDirectAPI(t, errRun)
	if !apiErr.RateLimited || apiErr.RetryAfterMs != 9000 {
		t.Fatalf("HTTP 429 应带 9 秒重试时长：%+v", apiErr)
	}
}

// TestDirectChatRequestQueryAndHeaders 校验对话请求指纹 query 与请求头。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，锁定 CLI 指纹参数集合。
func TestDirectChatRequestQueryAndHeaders(t *testing.T) {
	query := buildDirectChatQueryParams(directDevice{DeviceID: "7123456789012345", FP: "verify_7123456789012345"}).Encode()
	for _, marker := range []string{
		"aid=1072024", "real_aid=1072024", "pc_version=2.42.1",
		"runtime_version=3.51.0", "device_platform=web", "doubao_device_platform=desktop",
		"pkg_type=inhouse_version", "fp=verify_7123456789012345", "tz_name=Asia%2FShanghai",
	} {
		if !strings.Contains(query, marker) {
			t.Errorf("对话 query 缺少 %q：%s", marker, query)
		}
	}
	headers := directChatHeaders("sessionid=abc; passport_csrf_token=csrf1")
	if headers.Get("Agw-Js-Conv") != "str" || headers.Get("Accept") != "text/event-stream" {
		t.Errorf("对话请求头不符：%+v", headers)
	}
	if headers.Get("Cookie") != "sessionid=abc; passport_csrf_token=csrf1" {
		t.Errorf("Cookie 应原样携带：%q", headers.Get("Cookie"))
	}
}

// TestDirectAbsorbCookiesSkipsCSRF 校验登录 Cookie 罐跳过 passport_csrf_token 并处理删除。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，覆盖 Cookie 收集与过期时间解析规则。
func TestDirectAbsorbCookiesSkipsCSRF(t *testing.T) {
	jar := &directCookieJar{}
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Add("Set-Cookie", "sessionid=abc; Path=/; HttpOnly; Max-Age=3600")
	resp.Header.Add("Set-Cookie", "passport_csrf_token=csrf; Path=/")
	resp.Header.Add("Set-Cookie", "ttwid=tt1; Path=/")
	directAbsorbResponseCookies(jar, resp)
	if jar.String() != "sessionid=abc; ttwid=tt1" {
		t.Fatalf("Cookie 罐内容不符：%q", jar.String())
	}
	expires := jar.sessionExpiry()
	if !expires.After(time.Now().Add(30*time.Minute)) || expires.After(time.Now().Add(90*time.Minute)) {
		t.Fatalf("会话主 Cookie 过期时间应约为一小时后：%v", expires)
	}
	resp2 := &http.Response{Header: http.Header{}}
	resp2.Header.Add("Set-Cookie", "ttwid=; Path=/")
	directAbsorbResponseCookies(jar, resp2)
	if jar.String() != "sessionid=abc" {
		t.Fatalf("空值 Set-Cookie 应删除 Cookie：%q", jar.String())
	}
	resp3 := &http.Response{Header: http.Header{}}
	resp3.Header.Add("Set-Cookie", "sessionid_ss=ss2; Path=/; Expires=Wed, 21 Oct 2027 07:28:00 GMT")
	directAbsorbResponseCookies(jar, resp3)
	want, errParse := http.ParseTime("Wed, 21 Oct 2027 07:28:00 GMT")
	if errParse != nil {
		t.Fatalf("解析测试时间失败：%v", errParse)
	}
	if got := jar.sessionExpiry(); !got.Equal(want) {
		t.Fatalf("Expires 过期时间解析不符：got=%v want=%v", got, want)
	}
}

// TestDirectPayloadJSONMarshal 校验请求体可序列化为合法 JSON。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，避免嵌套字段序列化失败。
func TestDirectPayloadJSONMarshal(t *testing.T) {
	body := buildDirectCompletionPayload("你好", directModel{ID: "9", ItemID: "9"}, "medium", directDevice{DeviceID: "7123456789012345"}, time.Now())
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		t.Fatalf("请求体序列化失败：%v", errMarshal)
	}
	var decoded map[string]any
	if errUnmarshal := json.Unmarshal(raw, &decoded); errUnmarshal != nil {
		t.Fatalf("请求体反序列化失败：%v", errUnmarshal)
	}
	if decoded["option"] == nil || decoded["ext"] == nil || decoded["client_meta"] == nil {
		t.Fatalf("请求体缺少关键字段：%s", truncateText(string(raw), 300))
	}
}
