package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// xhxBuildTestJWT 构造仅用于本地断言的 JWT 字符串，不携带真实凭据。
// [参数] claims：载荷声明集合。
// [返回] string：三段式 JWT 字符串。
// 最近修改时间：2026-12-21；改动原因：TASK-02 新增 JWT 测试夹具构造函数。
func xhxBuildTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("序列化测试声明失败: %v", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadJSON)
	signature := base64.RawURLEncoding.EncodeToString([]byte("test-signature"))
	return header + "." + payload + "." + signature
}

// TestUpstreamEndpointConstants 断言两个端点常量与 errStreamDone 哨兵。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 端点常量断言。
func TestUpstreamEndpointConstants(t *testing.T) {
	if chatCompletionsPath != "/api/web/llm/v2/chat/completions" {
		t.Fatalf("chatCompletionsPath 不符合预期: %s", chatCompletionsPath)
	}
	if modelCatalogPath != "/api/web/llm/v2/model_catalog" {
		t.Fatalf("modelCatalogPath 不符合预期: %s", modelCatalogPath)
	}
	if errStreamDone == nil || errStreamDone.Error() != "stream done" {
		t.Fatalf("errStreamDone 哨兵不符合预期: %v", errStreamDone)
	}
}

// TestBuildChatRequest 断言请求体构造开启用量回传且 maxTokens 大于 0 时才写出。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖请求体构造断言。
func TestBuildChatRequest(t *testing.T) {
	messages := []chatMessage{{Role: "user", Content: "你好"}}
	req := buildChatRequest("raccoon-chat", messages, true, 0)
	if !req.Stream || !req.StreamOptions.IncludeUsage {
		t.Fatalf("流式与用量回传开关不符合预期: %+v", req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	if strings.Contains(string(raw), "max_tokens") {
		t.Fatalf("maxTokens 为 0 时不应写出 max_tokens: %s", string(raw))
	}
	_ = raw
	reqWithMax := buildChatRequest("raccoon-chat", messages, true, 64000)
	rawWithMax, err := json.Marshal(reqWithMax)
	if err != nil {
		t.Fatalf("序列化带 max_tokens 的请求体失败: %v", err)
	}
	if !strings.Contains(string(rawWithMax), `"max_tokens":64000`) {
		t.Fatalf("maxTokens 大于 0 时应写出 max_tokens: %s", string(rawWithMax))
	}
}

// TestUpstreamClientTimeoutAndJSON 断言默认超时常量、基础地址与 httptest JSON 读取。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 client.go 超时与请求断言。
func TestUpstreamClientTimeoutAndJSON(t *testing.T) {
	if upstreamTimeout != 120*time.Second {
		t.Fatalf("upstreamTimeout 期望 120s，实际 %v", upstreamTimeout)
	}
	if upstreamBaseURL != "https://xiaohuanxiong.com" {
		t.Fatalf("upstreamBaseURL 不符合预期: %s", upstreamBaseURL)
	}
	client := newUpstreamClient(0)
	if client.Timeout != upstreamTimeout {
		t.Fatalf("缺省超时期望 %v，实际 %v", upstreamTimeout, client.Timeout)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatCompletionsPath {
			t.Errorf("收到未预期路径: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"value":"json-test"}`))
	}))
	defer server.Close()
	req, err := http.NewRequest(http.MethodGet, server.URL+chatCompletionsPath, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	status, body, err := doUpstreamJSON(context.Background(), newUpstreamClient(5*time.Second), req)
	if err != nil {
		t.Fatalf("doUpstreamJSON 返回错误: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("状态码期望 200，实际 %d", status)
	}
	var decoded struct {
		OK    bool   `json:"ok"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("解析响应 JSON 失败: %v", err)
	}
	if !decoded.OK || decoded.Value != "json-test" {
		t.Fatalf("响应 JSON 内容不符合预期: %+v", decoded)
	}
}

// TestFingerprintHeaders 断言 10 个请求头名全部出现且取值来自 fingerprint 结构体。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 请求头断言。
func TestFingerprintHeaders(t *testing.T) {
	fp := fingerprint{
		ClientName:      "unit-client-name",
		ClientVersion:   "1.2.3-test",
		OSVersion:       "os-unit-9",
		DesktopPlatform: "unit-platform",
		Channel:         "unit-channel",
		DeviceIDPrefix:  "unit-device-prefix",
	}
	req, err := http.NewRequest(http.MethodPost, upstreamBaseURL+chatCompletionsPath, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	applyClientHeaders(req, fp, "")
	applySessionHeaders(req, "session-unit-1", "turn-unit-2", "unit demo title", "")
	wantHeaders := map[string]string{
		headerClientName:      fp.ClientName,
		headerClientPlatform:  fp.DesktopPlatform,
		headerClientVersion:   fp.ClientVersion,
		headerClientOSVersion: fp.OSVersion,
		headerClientChannel:   fp.Channel,
		headerClientDeviceID:  fp.DeviceIDPrefix,
		headerSessionID:       "session-unit-1",
		headerTurnID:          "turn-unit-2",
		headerTitle:           "unit demo title",
		headerCallKind:        defaultCallKind,
	}
	if len(wantHeaders) != 10 {
		t.Fatalf("请求头断言应为 10 个，实际 %d", len(wantHeaders))
	}
	for name, want := range wantHeaders {
		if got := req.Header.Get(name); got != want {
			t.Fatalf("请求头 %s 期望 %q，实际 %q", name, want, got)
		}
	}
	reqOverride, _ := http.NewRequest(http.MethodPost, upstreamBaseURL+chatCompletionsPath, nil)
	applyClientHeaders(reqOverride, fp, "derived-device-id")
	if got := reqOverride.Header.Get(headerClientDeviceID); got != "derived-device-id" {
		t.Fatalf("显式设备标识应覆盖前缀，实际 %q", got)
	}
	applySessionHeaders(reqOverride, "s", "t", "中文标题", "ping")
	if got := reqOverride.Header.Get(headerCallKind); got != "ping" {
		t.Fatalf("显式调用类型应生效，实际 %q", got)
	}
	if got := reqOverride.Header.Get(headerTitle); !strings.HasPrefix(got, "%E4%B8%AD") {
		t.Fatalf("非 ASCII 标题应百分号编码，实际 %q", got)
	}
	mapped := fingerprintFromConfig(pluginConfig{
		ClientName:      fp.ClientName,
		ClientVersion:   fp.ClientVersion,
		OSVersion:       fp.OSVersion,
		DesktopPlatform: fp.DesktopPlatform,
		Channel:         fp.Channel,
		DeviceIDPrefix:  fp.DeviceIDPrefix,
	})
	if mapped != fp {
		t.Fatalf("fingerprintFromConfig 转换结果不一致: %+v", mapped)
	}
	pluginConfigMu.Lock()
	before := pluginConfigNow
	pluginConfigNow = pluginConfig{ClientName: fp.ClientName, ClientVersion: fp.ClientVersion, OSVersion: fp.OSVersion, DesktopPlatform: fp.DesktopPlatform, Channel: fp.Channel, DeviceIDPrefix: fp.DeviceIDPrefix}
	pluginConfigMu.Unlock()
	defer func() {
		pluginConfigMu.Lock()
		pluginConfigNow = before
		pluginConfigMu.Unlock()
	}()
	if got := currentFingerprint(); got != fp {
		t.Fatalf("currentFingerprint 未读取已加载配置: %+v", got)
	}
}

// TestClassifyUpstreamError 断言各业务码与错误文案分类结果。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 业务码分类断言。
func TestClassifyUpstreamError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   int
		msg    string
		want   errClass
	}{
		{name: "全空", status: 0, code: 0, msg: "", want: errClassNone},
		{name: "内容策略码", status: http.StatusBadRequest, code: bizCodeContentPolicy, msg: "", want: errClassContentPolicy},
		{name: "内容策略备用码", status: http.StatusBadRequest, code: bizCodeContentPolicyAlt, msg: "", want: errClassContentPolicy},
		{name: "内容策略文案", status: http.StatusBadRequest, code: 0, msg: "Blocked by security policy", want: errClassContentPolicy},
		{name: "未授权渠道文案", status: http.StatusBadRequest, code: 0, msg: "unapproved channel", want: errClassContentPolicy},
		{name: "非法调用文案", status: http.StatusBadRequest, code: 0, msg: "illegal api invocation", want: errClassContentPolicy},
		{name: "积分不足码", status: http.StatusBadRequest, code: bizCodeInsufficientPoints, msg: "", want: errClassInsufficientPoints},
		{name: "积分不足文本码", status: 0, code: 0, msg: "insufficient_points", want: errClassInsufficientPoints},
		{name: "额度不足文本码", status: 0, code: 0, msg: "insufficient_quota", want: errClassInsufficientPoints},
		{name: "欠费文本码", status: 0, code: 0, msg: "arrearage", want: errClassInsufficientPoints},
		{name: "积分不足中文", status: 0, code: 0, msg: "积分不足", want: errClassInsufficientPoints},
		{name: "401", status: http.StatusUnauthorized, code: 0, msg: "", want: errClassAuth},
		{name: "令牌过期码", status: 0, code: bizCodeTokenExpired, msg: "", want: errClassAuth},
		{name: "令牌过期备用码", status: 0, code: bizCodeTokenExpiredAlt, msg: "", want: errClassAuth},
		{name: "账号异常码", status: 0, code: bizCodeAccountAbnormal, msg: "", want: errClassAuth},
		{name: "刷新冲突码", status: http.StatusBadRequest, code: bizCodeRefreshConflict, msg: "", want: errClassAuth},
		{name: "授权校验文本码", status: 0, code: 0, msg: "authorization_verify_error", want: errClassAuth},
		{name: "429", status: http.StatusTooManyRequests, code: 0, msg: "", want: errClassRateLimit},
		{name: "模型限流码", status: 0, code: bizCodeModelRateLimited, msg: "", want: errClassRateLimit},
		{name: "限流文本码", status: 0, code: 0, msg: "user_model_rate_limited", want: errClassRateLimit},
		{name: "500", status: http.StatusInternalServerError, code: 0, msg: "", want: errClassUpstream},
		{name: "403", status: http.StatusForbidden, code: 0, msg: "", want: errClassUpstream},
		{name: "实测码A", status: 0, code: bizCodeUpstreamUnknownA, msg: "", want: errClassUpstream},
		{name: "实测码B", status: 0, code: bizCodeUpstreamUnknownB, msg: "", want: errClassUpstream},
		{name: "实测码C", status: 0, code: bizCodeUpstreamUnknownC, msg: "", want: errClassUpstream},
		{name: "未知文案", status: 0, code: 0, msg: "some unknown failure", want: errClassUpstream},
		{name: "内容策略优先于401", status: http.StatusUnauthorized, code: 0, msg: "blocked by security policy", want: errClassContentPolicy},
	}
	for _, tc := range cases {
		if got := classifyUpstreamError(tc.status, tc.code, tc.msg); got != tc.want {
			t.Fatalf("%s: 分类期望 %s，实际 %s", tc.name, tc.want, got)
		}
	}
	if catalogVisibleKey != "visible" {
		t.Fatalf("catalogVisibleKey 期望 visible，实际 %s", catalogVisibleKey)
	}
	if bizCodeRefreshConflict != 200822 {
		t.Fatalf("bizCodeRefreshConflict 期望 200822，实际 %d", bizCodeRefreshConflict)
	}
	if errClassAuth.String() != "auth" || errClassUpstream.String() != "upstream" {
		t.Fatalf("errClass 名称不符合预期: %s / %s", errClassAuth.String(), errClassUpstream.String())
	}
}

// TestJWTClaimsParsing 断言 JWT 的 iss、aud、exp 与 iat 解析正确且过期判定准确。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 JWT 断言。
func TestJWTClaimsParsing(t *testing.T) {
	now := time.Now()
	exp := now.Add(time.Hour).Unix()
	iat := now.Add(-time.Minute).Unix()
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com/iam",
		"aud": "xiaohuanxiong-web",
		"exp": exp,
		"iat": iat,
		"sub": "unit-subject",
	})
	claims, err := parseJWTClaims(token)
	if err != nil {
		t.Fatalf("解析 JWT 失败: %v", err)
	}
	if jwtIssuer(claims) != "https://xiaohuanxiong.com/iam" {
		t.Fatalf("iss 解析不符合预期: %s", jwtIssuer(claims))
	}
	if claims.Aud != "xiaohuanxiong-web" {
		t.Fatalf("aud 解析不符合预期: %v", claims.Aud)
	}
	if claims.Exp != exp || claims.Iat != iat {
		t.Fatalf("exp/iat 解析不符合预期: exp=%d iat=%d", claims.Exp, claims.Iat)
	}
	if claims.Sub != "unit-subject" {
		t.Fatalf("sub 解析不符合预期: %s", claims.Sub)
	}
	if tokenExpired(claims, now, 0) {
		t.Fatalf("未过期令牌不应判定为过期")
	}
	if !tokenExpired(claims, now.Add(2*time.Hour), 0) {
		t.Fatalf("已过期令牌应判定为过期")
	}
	if !tokenExpired(claims, now, 2*time.Hour) {
		t.Fatalf("时钟偏移越过 exp 应判定为过期")
	}
	expiredToken := xhxBuildTestJWT(t, map[string]any{"exp": now.Add(-time.Hour).Unix()})
	expiredClaims, err := parseJWTClaims(expiredToken)
	if err != nil {
		t.Fatalf("解析过期 JWT 失败: %v", err)
	}
	if !tokenExpired(expiredClaims, now, 0) {
		t.Fatalf("过期令牌应判定为过期")
	}
	if _, err := parseJWTClaims("not-a-jwt"); err == nil {
		t.Fatalf("缺段令牌应解析失败")
	}
	if _, err := parseJWTClaims("onlyheader."); err == nil {
		t.Fatalf("载荷为空应解析失败")
	}
	if !tokenExpired(nil, now, 0) {
		t.Fatalf("空声明应判定为过期")
	}
}

// TestIsIamToken 断言签发者以 /iam 结尾的令牌为 true 且其他令牌为 false。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 IAM 判定断言。
func TestIsIamToken(t *testing.T) {
	iamToken := xhxBuildTestJWT(t, map[string]any{"iss": "https://xiaohuanxiong.com/iam"})
	if !isIamToken(iamToken) {
		t.Fatalf("iss 以 /iam 结尾的令牌应判定为 IAM 令牌")
	}
	spacedToken := xhxBuildTestJWT(t, map[string]any{"iss": " https://xiaohuanxiong.com/iam "})
	if !isIamToken(spacedToken) {
		t.Fatalf("iss 带空白时应修剪后判定为 IAM 令牌")
	}
	webToken := xhxBuildTestJWT(t, map[string]any{"iss": "https://xiaohuanxiong.com"})
	if isIamToken(webToken) {
		t.Fatalf("非 /iam 签发者不应判定为 IAM 令牌")
	}
	suffixToken := xhxBuildTestJWT(t, map[string]any{"iss": "https://xiaohuanxiong.com/iam/v2"})
	if isIamToken(suffixToken) {
		t.Fatalf("iss 末尾不是 /iam 时不应判定为 IAM 令牌")
	}
	if isIamToken("not-a-token") {
		t.Fatalf("非法令牌不应判定为 IAM 令牌")
	}
}

// TestNormalizeReasoning 断言三类模型家族的思考档位映射与未知档位不动。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 思考档位断言。
func TestNormalizeReasoning(t *testing.T) {
	// 1. deepseek 与 doubao 家族写 thinking 开关。
	for _, model := range []string{"deepseek-v3", "sn-deepseek-v3.1", "vendor/deepseek-r1", "doubao-pro", "sn-doubao-lite"} {
		got := normalizeReasoning(model, "off")
		if got.Thinking == nil || got.Thinking.Type != thinkingTypeDisabled || got.ReasoningEffort != "" {
			t.Fatalf("%s off 期望 thinking disabled，实际 %+v", model, got)
		}
		gotNone := normalizeReasoning(model, "none")
		if gotNone.Thinking == nil || gotNone.Thinking.Type != thinkingTypeDisabled {
			t.Fatalf("%s none 期望 thinking disabled，实际 %+v", model, gotNone)
		}
		gotOn := normalizeReasoning(model, "medium")
		if gotOn.Thinking == nil || gotOn.Thinking.Type != thinkingTypeEnabled || gotOn.ReasoningEffort != "" {
			t.Fatalf("%s medium 期望 thinking enabled，实际 %+v", model, gotOn)
		}
		if gotEmpty := normalizeReasoning(model, ""); gotEmpty.Thinking != nil || gotEmpty.ReasoningEffort != "" {
			t.Fatalf("%s 空档位不应写出字段，实际 %+v", model, gotEmpty)
		}
		if gotUnknown := normalizeReasoning(model, "turbo"); gotUnknown.Thinking != nil || gotUnknown.ReasoningEffort != "" {
			t.Fatalf("%s 未知档位不应写出字段，实际 %+v", model, gotUnknown)
		}
	}
	// 2. glm-5-3 与 kimi-k3 家族归一为 low 或 high。
	for _, model := range []string{"glm-5-3", "sn-glm-5-3-air", "kimi-k3", "sn-kimi-k3-preview"} {
		for _, level := range []string{"minimal", "low", "off"} {
			got := normalizeReasoning(model, level)
			if got.ReasoningEffort != effortLevelLow || got.Thinking != nil {
				t.Fatalf("%s %s 期望 reasoning_effort=low，实际 %+v", model, level, got)
			}
		}
		for _, level := range []string{"medium", "high", "max"} {
			got := normalizeReasoning(model, level)
			if got.ReasoningEffort != effortLevelHigh || got.Thinking != nil {
				t.Fatalf("%s %s 期望 reasoning_effort=high，实际 %+v", model, level, got)
			}
		}
		if gotEmpty := normalizeReasoning(model, ""); gotEmpty.ReasoningEffort != "" || gotEmpty.Thinking != nil {
			t.Fatalf("%s 空档位不应写出字段，实际 %+v", model, gotEmpty)
		}
	}
	// 3. sensenova 与 raccoon 家族归一为 low、medium、high。
	for _, model := range []string{"sn-sensenova-pro", "sn-sensenova-mini", "raccoon-chat", "raccoon-chat-ml"} {
		lowCases := []string{"minimal", "low"}
		for _, level := range lowCases {
			got := normalizeReasoning(model, level)
			if got.ReasoningEffort != effortLevelLow || got.Thinking != nil {
				t.Fatalf("%s %s 期望 reasoning_effort=low，实际 %+v", model, level, got)
			}
		}
		if gotMid := normalizeReasoning(model, "medium"); gotMid.ReasoningEffort != effortLevelMedium {
			t.Fatalf("%s medium 期望 reasoning_effort=medium，实际 %+v", model, gotMid)
		}
		for _, level := range []string{"high", "xhigh", "max"} {
			got := normalizeReasoning(model, level)
			if got.ReasoningEffort != effortLevelHigh {
				t.Fatalf("%s %s 期望 reasoning_effort=high，实际 %+v", model, level, got)
			}
		}
		if gotOff := normalizeReasoning(model, "off"); gotOff.ReasoningEffort != "" || gotOff.Thinking != nil {
			t.Fatalf("%s off 不应写出字段，实际 %+v", model, gotOff)
		}
	}
	if got := normalizeReasoning("gpt-4o", "high"); got.ReasoningEffort != "" || got.Thinking != nil {
		t.Fatalf("未知家族不应写出字段，实际 %+v", got)
	}
	// 4. 归一结果嵌入请求体后按扁平键展开。
	req := buildChatRequest("raccoon-chat", []chatMessage{{Role: "user", Content: "hi"}}, true, 1024)
	req.reasoningEffort = normalizeReasoning("deepseek-v3", "off")
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("序列化带思考字段的请求体失败: %v", err)
	}
	if !strings.Contains(string(raw), `"thinking":{"type":"disabled"}`) || strings.Contains(string(raw), "reasoning_effort") {
		t.Fatalf("thinking 字段未按预期扁平展开: %s", string(raw))
	}
}

// TestParseSSEStreamStopsAtDone 断言 SSE 遇 [DONE] 或 event: done 立即返回且不多读一帧。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 覆盖 TEST-02 SSE 终止断言。
func TestParseSSEStreamStopsAtDone(t *testing.T) {
	type parseResult struct {
		err    error
		events int
	}
	runWithOpenPipe := func(payload string) parseResult {
		pr, pw := io.Pipe()
		resultCh := make(chan parseResult, 1)
		events := 0
		go func() {
			err := parseSSEStream(pr, func(eventName string, data []byte) error {
				events++
				return nil
			})
			resultCh <- parseResult{err: err, events: events}
		}()
		go func() {
			_, _ = pw.Write([]byte(payload))
		}()
		select {
		case res := <-resultCh:
			_ = pw.Close()
			_ = pr.Close()
			return res
		case <-time.After(3 * time.Second):
			_ = pw.Close()
			_ = pr.Close()
			t.Fatalf("parseSSEStream 未在收到终止标记后立即返回（负载: %q）", payload)
			return parseResult{}
		}
	}
	// 1. data: [DONE] 且流未关闭：必须立即返回哨兵，不等待下一帧。
	res := runWithOpenPipe("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	if !errorsIs(res.err, errStreamDone) {
		t.Fatalf("[DONE] 期望返回 errStreamDone，实际: %v", res.err)
	}
	if res.events != 1 {
		t.Fatalf("[DONE] 前只应派发 1 个事件，实际 %d", res.events)
	}
	// 2. event: done 且流未关闭：同样立即返回哨兵。
	resEvent := runWithOpenPipe("event: done\n")
	if !errorsIs(resEvent.err, errStreamDone) {
		t.Fatalf("event: done 期望返回 errStreamDone，实际: %v", resEvent.err)
	}
	// 3. 终止标记后的帧不得被派发。
	resAfter := runWithOpenPipe("data: [DONE]\n\ndata: {\"after\":true}\n\n")
	if !errorsIs(resAfter.err, errStreamDone) || resAfter.events != 0 {
		t.Fatalf("终止标记后不应派发事件，实际 err=%v events=%d", resAfter.err, resAfter.events)
	}
	// 4. 正常 EOF 应派发收集到的事件并返回 nil。
	eventCount := 0
	var gotNames []string
	err := parseSSEStream(strings.NewReader("event: delta\ndata: {\"a\":1}\n\ndata: {\"b\":2}\n\n"), func(eventName string, data []byte) error {
		eventCount++
		gotNames = append(gotNames, eventName)
		return nil
	})
	if err != nil {
		t.Fatalf("正常 SSE 流应返回 nil，实际: %v", err)
	}
	if eventCount != 2 || gotNames[0] != "delta" || gotNames[1] != "" {
		t.Fatalf("事件派发不符合预期: count=%d names=%v", eventCount, gotNames)
	}
}

// errorsIs 是 errors.Is 的本地包装，避免测试文件额外导入别名混淆。
// [参数] err：待判定错误；target：目标哨兵。
// [返回] bool：是否为同一错误链上的目标错误。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供哨兵判定辅助。
func errorsIs(err, target error) bool {
	return err == target || (err != nil && target != nil && strings.Contains(err.Error(), target.Error()))
}
