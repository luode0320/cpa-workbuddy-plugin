package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// 本文件实现豆包直连客户端：CLI 指纹 query、模型目录请求、/chat/completion
// 请求体与 SSE 增量解析，以及上游错误分类。
//
// 请求形态对齐官方豆包 CLI 2.42.1：不使用网页签名参数（msToken / a_bogus），
// 登录 Cookie 由账号文件提供，agent_mode 固定为 Chat 模式 2。

const (
	// directSiteBaseURL 是豆包主站基础地址。
	directSiteBaseURL = "https://www.doubao.com"
	// directPassportBaseURL 是豆包账号登录域名。
	directPassportBaseURL = "https://accounts.doubao.com"
	// directBotID 是豆包默认助手 ID。
	directBotID = "7338286299411103781"
	// directCLIAID 是官方豆包 CLI 的护照与业务接口 aid。
	directCLIAID = "1072024"
	// directCLIPCVersion 是官方 CLI 版本，同时写入 pc_version 与登录 version_code。
	directCLIPCVersion = "2.42.1"
	// directCLIRuntimeVersion 是官方 CLI 内嵌 web runtime 版本。
	directCLIRuntimeVersion = "3.51.0"
	// directCLIChromiumVersion 是官方 CLI 内嵌 Chromium 版本。
	directCLIChromiumVersion = "147.0.7727.149"
	// directCLIUserAgentLogin 是 passport 登录请求使用的客户端 UA。
	directCLIUserAgentLogin = "DoubaoCli/3.51.0"
	// directVersionCode 是官方 CLI 的客户端构建版本编码。
	directVersionCode = "20800"
	// directAgentMode 固定为 Chat 模式，避免服务端启用云沙箱工具循环。
	directAgentMode = "2"
	// directLoginTTL 是二维码登录会话兜底有效期。
	directLoginTTL = 5 * time.Minute
)

// directClient 封装一次直连调用所需的 HTTP 客户端、站点地址与时间源。
type directClient struct {
	httpClient      *http.Client
	siteBaseURL     string
	passportBaseURL string
	now             func() time.Time
}

// newDirectClient 创建生产用直连客户端。
// [参数] 无。
// [返回] 直连客户端。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连请求与登录共用传输层。
func newDirectClient() *directClient {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &directClient{
		httpClient:      &http.Client{Transport: transport},
		siteBaseURL:     directSiteBaseURL,
		passportBaseURL: directPassportBaseURL,
		now:             time.Now,
	}
}

// directAPIError 是直连上游错误，携带分类标记供宿主错误映射。
type directAPIError struct {
	Code             string
	Status           int
	LoginRequired    bool
	RiskControl      bool
	RateLimited      bool
	PermissionDenied bool
	RetryAfterMs     int
	message          string
}

// Error 返回错误说明文本。
// [参数] 无。
// [返回] 错误文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连错误实现 error 接口。
func (e *directAPIError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

var (
	// directLoginExpiredPattern 识别登录失效文案。
	directLoginExpiredPattern = regexp.MustCompile(`(?i)登录.{0,4}(过期|失效|异常)|未登录|请重新登录|login[^a-z]*(invalid|expired|required)|not[^a-z]*login`)
	// directRiskControlPattern 识别风控验证文案。
	directRiskControlPattern = regexp.MustCompile(`(?i)验证码|风控|verify|captcha|too many|rate limit`)
	// directRateLimitPattern 识别服务端限流文案。
	directRateLimitPattern = regexp.MustCompile(`(?i)访问频繁|请求频繁|操作频繁|过于频繁|稍后重试|too many|rate[-\s]?limit`)
	// directGatewayErrorPattern 识别非 SSE 响应里的 gateway-error 事件。
	directGatewayErrorPattern = regexp.MustCompile(`(?m)^\s*event:\s*gateway-error`)
	// directSSEGapPattern 用于按空行切分非流式回包中的 SSE 块。
	directSSEGapPattern = regexp.MustCompile(`\r?\n\r?\n`)
)

var (
	// directLoginRequiredCodes 是上游判定登录失效的错误码集合。
	directLoginRequiredCodes = map[int64]struct{}{
		0x2a51ec61: {}, 0x2a51ec66: {}, 0x2a51ec74: {}, 0x2a7070e1: {}, 0x2a52137d: {}, 0x2a521386: {},
	}
	// directRateLimitCodes 是上游归类为容量不足或限流的错误码集合。
	directRateLimitCodes = map[int64]struct{}{
		0x2a521374: {}, 0x2a51ec67: {},
	}
	// directPermissionDeniedCodes 是上游归类为访问权限拒绝的错误码集合。
	directPermissionDeniedCodes = map[int64]struct{}{
		0x2a51ec60: {}, 0x2a520c05: {}, 0x2a51ec6c: {}, 0x2a521375: {}, 0x2a52137a: {},
		0x2a52137b: {}, 0x2a521380: {}, 0x2a521372: {}, 0x2a521381: {}, 0x2a521373: {},
		0x27fea5c7: {}, 0x2a51ec68: {}, 0x2a51ec69: {}, 0x2a51ec6a: {}, 0x2a51ec6b: {},
		0x2a51ec9c: {}, 0x2a51ec9d: {}, 0x2a51ec9e: {}, 0x2a706975: {}, 0x2a70b795: {},
		0x2a707530: {}, 0x2a70c350: {}, 0x2a70846a: {},
	}
)

// directPlatformInfo 返回与官方 CLI 查询参数一致的平台描述。
// [参数] 无。
// [返回] os 名、系统版本、os_arch 与 hostOs 文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，请求指纹按运行平台生成。
func directPlatformInfo() (string, string, string, string) {
	osName := "linux"
	hostOS := "Linux"
	osVersion := ""
	switch runtime.GOOS {
	case "darwin":
		osName = "mac"
		hostOS = "Mac"
		osVersion = "24.5.0"
	case "windows":
		osName = "windows"
		hostOS = "Windows"
		osVersion = "10.0.22631"
	default:
		if raw, errRead := os.ReadFile("/proc/sys/kernel/osrelease"); errRead == nil {
			osVersion = strings.TrimSpace(string(raw))
		}
	}
	osArch := runtime.GOARCH
	switch runtime.GOARCH {
	case "amd64":
		osArch = "x64"
	case "386":
		osArch = "x86"
	}
	return osName, osVersion, osArch, hostOS
}

// directCLIUserAgent 构造与官方 CLI 同模板的完整 User-Agent。
// [参数] 无。
// [返回] User-Agent 文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，业务接口与登录请求 UA 对齐。
func directCLIUserAgent() string {
	platformToken := "X11; Linux x86_64"
	switch runtime.GOOS {
	case "darwin":
		platformToken = "Macintosh; Intel Mac OS X 10_15_7"
	case "windows":
		platformToken = "Windows NT 10.0; Win64; x64"
	}
	major := strings.Split(directCLIChromiumVersion, ".")[0]
	if major == "" {
		major = "147"
	}
	return fmt.Sprintf("Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36 DoubaoCli/%s", platformToken, major, directCLIPCVersion)
}

// buildDirectCLIQuery 构造模型目录与对话接口共用的 CLI 指纹 query。
// [参数] device: 设备参数。
// [返回] query 参数集。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐官方 CLI 公共参数集。
func buildDirectCLIQuery(device directDevice) url.Values {
	osName, osVersion, osArch, _ := directPlatformInfo()
	deviceID := strings.TrimSpace(device.DeviceID)
	fp := strings.TrimSpace(device.FP)
	if deviceID != "" {
		fp = "verify_" + deviceID
	}
	query := url.Values{}
	query.Set("version_code", directVersionCode)
	query.Set("language", "zh")
	query.Set("device_platform", "web")
	query.Set("os", osName)
	if osVersion != "" {
		query.Set("os_version", osVersion)
	}
	if osArch != "" {
		query.Set("os_arch", osArch)
	}
	query.Set("doubao_device_platform", "desktop")
	query.Set("aid", directCLIAID)
	query.Set("real_aid", directCLIAID)
	query.Set("pkg_type", "inhouse_version")
	query.Set("device_id", deviceID)
	query.Set("pc_version", directCLIPCVersion)
	query.Set("doubao_pc_version", directCLIPCVersion)
	query.Set("region", "CN")
	query.Set("sys_region", "CN")
	query.Set("samantha_web", "1")
	query.Set("web_platform", "desktop")
	query.Set("use-olympus-account", "1")
	query.Set("runtime", "web")
	query.Set("runtime_version", directCLIRuntimeVersion)
	query.Set("client_platform", "pc_client")
	query.Set("chromium_version", directCLIChromiumVersion)
	if fp != "" {
		query.Set("fp", fp)
	}
	return query
}

// buildDirectQueryParams 构造模型目录 brief_list 的 query 参数。
// [参数] device: 设备参数。
// [返回] query 参数集。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模型目录请求参数。
func buildDirectQueryParams(device directDevice) url.Values {
	return buildDirectCLIQuery(device)
}

// buildDirectChatQueryParams 构造 /chat/completion 的 query 参数。
// [参数] device: 设备参数。
// [返回] 带 tz_name 的 query 参数集。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对话请求追加时区参数。
func buildDirectChatQueryParams(device directDevice) url.Values {
	query := buildDirectCLIQuery(device)
	query.Set("tz_name", "Asia/Shanghai")
	return query
}

// directJSONHeaders 构造模型目录 JSON 请求头。
// [参数] cookie: 登录 Cookie；accept: Accept 头。
// [返回] 请求头。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，brief_list 请求头对齐 CLI。
func directJSONHeaders(cookie, accept string) http.Header {
	headers := make(http.Header)
	headers.Set("Accept", accept)
	headers.Set("Accept-Language", "zh-CN,zh;q=0.9")
	headers.Set("Content-Type", "application/json; encoding=utf-8")
	headers.Set("Agw-Js-Conv", "str")
	csrf := directCookieValue(cookie, "passport_csrf_token")
	if csrf == "" {
		csrf = directCookieValue(cookie, "passport_csrf_token_default")
	}
	if csrf != "" {
		headers.Set("x-tt-passport-csrf-token", csrf)
	}
	headers.Set("User-Agent", directCLIUserAgent())
	headers.Set("Cookie", cookie)
	return headers
}

// directChatHeaders 构造 /chat/completion 流式请求头。
// [参数] cookie: 登录 Cookie。
// [返回] 请求头。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对话请求头对齐 CLI。
func directChatHeaders(cookie string) http.Header {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "text/event-stream")
	headers.Set("Agw-Js-Conv", "str")
	headers.Set("User-Agent", directCLIUserAgent())
	headers.Set("Cookie", cookie)
	return headers
}

// directPreviewText 把文本按字符数截断为单行预览。
// [参数] text: 原文；limit: 最大字符数。
// [返回] 截断后的预览文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，错误详情不返回超长响应体。
func directPreviewText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// parseDirectSharkVerify 解析服务端 extra.decision 是否为风控验证。
// [参数] extra: 错误对象附加字段。
// [返回] 验证子类型；不是风控验证时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，区分风控验证与普通限流。
func parseDirectSharkVerify(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	raw, _ := extra["decision"].(string)
	if raw == "" {
		if nested := directAsMap(extra["extra"]); nested != nil {
			raw, _ = nested["decision"].(string)
		}
	}
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	if decision, ok := decodeDirectJSONMap([]byte(raw)); ok {
		from := directString(decision["from"])
		decisionType := directString(decision["type"])
		subtype := directString(decision["subtype"])
		if from == "shark_admin" && (decisionType == "verify" || subtype != "") {
			if subtype != "" {
				return subtype
			}
			return "verify"
		}
		if decisionType == "verify" {
			if subtype != "" {
				return subtype
			}
			return "verify"
		}
	}
	if strings.Contains(raw, "shark_admin") && strings.Contains(raw, "verify") {
		return "verify"
	}
	return ""
}

// directIsLoginRequiredCode 判断业务码或文案是否表示登录失效。
// [参数] codeText: 错误码文本；message: 错误文案。
// [返回] 属于登录失效时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，集中登录失效判据。
func directIsLoginRequiredCode(codeText, message string) bool {
	if numeric, ok := directCodeInt(codeText); ok {
		if _, exists := directLoginRequiredCodes[numeric]; exists {
			return true
		}
	}
	return message != "" && directLoginExpiredPattern.MatchString(message)
}

// directToAPIError 把上游业务码与文案归类为直连错误。
// [参数] code: 业务错误码；message: 错误文案；status: HTTP 状态码；extra: 附加字段。
// [返回] 分类后的直连错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐官方 CLI 错误分类。
func directToAPIError(code any, message string, status int, extra map[string]any) *directAPIError {
	codeText := strings.TrimSpace(directCodeText(code))
	text := strings.TrimSpace(message)
	raw := text
	if raw == "" && codeText != "" {
		raw = "code " + codeText
	}
	if raw == "" {
		raw = "未知错误"
	}
	if directIsLoginRequiredCode(codeText, text) {
		codeOut := codeText
		if codeOut == "" {
			codeOut = "DIRECT_LOGIN_REQUIRED"
		}
		return &directAPIError{
			Code:          codeOut,
			Status:        status,
			LoginRequired: true,
			message:       fmt.Sprintf(directLoginExpiredFormat, raw),
		}
	}
	if sharkVerify := parseDirectSharkVerify(extra); sharkVerify != "" {
		codeOut := codeText
		if codeOut == "" {
			codeOut = "DIRECT_VERIFY_REQUIRED"
		}
		return &directAPIError{
			Code:        codeOut,
			Status:      status,
			RiskControl: true,
			message:     fmt.Sprintf("豆包直连触发服务端风控验证（shark_admin / %s）", sharkVerify),
		}
	}
	riskControl := directRiskControlPattern.MatchString(text)
	numeric, hasNumeric := directCodeInt(codeText)
	_, isRateLimitCode := directRateLimitCodes[numeric]
	rateLimited := status == http.StatusTooManyRequests ||
		(hasNumeric && isRateLimitCode) ||
		directRateLimitPattern.MatchString(text)
	if rateLimited {
		codeOut := codeText
		if codeOut == "" {
			codeOut = "RATE_LIMITED"
		}
		return &directAPIError{
			Code:        codeOut,
			Status:      status,
			RiskControl: riskControl,
			RateLimited: true,
			message:     fmt.Sprintf("豆包直连接口限流（%s）", raw),
		}
	}
	permissionDenied := status == http.StatusForbidden
	if !permissionDenied && hasNumeric {
		_, permissionDenied = directPermissionDeniedCodes[numeric]
	}
	if permissionDenied {
		codeOut := codeText
		if codeOut == "" {
			codeOut = "PERMISSION_DENIED"
		}
		return &directAPIError{
			Code:             codeOut,
			Status:           status,
			RiskControl:      riskControl,
			PermissionDenied: true,
			message:          fmt.Sprintf("豆包直连接口拒绝访问（%s）", raw),
		}
	}
	return &directAPIError{Code: codeText, Status: status, RiskControl: riskControl, message: raw}
}

// directParseRetryAfterMs 解析 Retry-After 头为毫秒数（上限 60 秒）。
// [参数] raw: 响应头值；now: 当前时间。
// [返回] 等待毫秒数；无效时返回 0。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，限流重试时长解析。
func directParseRetryAfterMs(raw string, now time.Time) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, errParse := strconv.ParseFloat(raw, 64); errParse == nil {
		ms := int(seconds * 1000)
		if ms < 0 {
			return 0
		}
		if ms > 60000 {
			return 60000
		}
		return ms
	}
	if parsed, errTime := http.ParseTime(raw); errTime == nil {
		ms := int(parsed.Sub(now).Milliseconds())
		if ms < 0 {
			return 0
		}
		if ms > 60000 {
			return 60000
		}
		return ms
	}
	return 0
}

// directLoginExpiredHeader 判断响应头是否标记登录已失效。
// [参数] resp: HTTP 响应。
// [返回] 命中登录失效标记时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 CLI 响应头登录判定。
func directLoginExpiredHeader(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	if values, exists := resp.Header["X-Tt-Flow-Login"]; exists {
		if len(values) > 0 {
			return strings.TrimSpace(values[0]) == "0"
		}
		return false
	}
	if values, exists := resp.Header["X-Tt-Agw-Login"]; exists {
		if len(values) > 0 {
			return strings.TrimSpace(values[0]) == "0"
		}
	}
	return false
}

// fetchDirectModels 拉取账号可用的模型目录。
// [参数] ctx: 上下文；cookie: 登录 Cookie；device: 设备参数。
// [返回] 解析后的模型条目与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连模型目录接口。
func (c *directClient) fetchDirectModels(ctx context.Context, cookie string, device directDevice) ([]directModel, error) {
	cookie = directNormalizeCookie(cookie)
	if cookie == "" {
		return nil, &directAPIError{Code: "DIRECT_LOGIN_REQUIRED", LoginRequired: true, message: "豆包直连尚未登录：请先在面板扫码登录"}
	}
	endpoint := c.siteBase() + "/alice/slot/action_bar_v3/brief_list?" + buildDirectQueryParams(device).Encode()
	bodyBytes, _ := json.Marshal(map[string]any{"bot_id": directBotID, "language_code": "en"})
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if errReq != nil {
		return nil, fmt.Errorf("构造模型目录请求失败：%w", errReq)
	}
	client := c.httpClientOrDefault()
	req.Header = directJSONHeaders(cookie, "application/json, text/plain, */*")
	resp, errDo := client.Do(req)
	if errDo != nil {
		return nil, fmt.Errorf("拉取直连模型目录失败：%w", errDo)
	}
	defer resp.Body.Close()
	raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if errRead != nil {
		return nil, fmt.Errorf("读取模型目录响应失败：%w", errRead)
	}
	if directLoginExpiredHeader(resp) || resp.StatusCode == http.StatusUnauthorized {
		reason := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if directLoginExpiredHeader(resp) {
			reason = "服务端响应头标记登录已失效"
		}
		return nil, &directAPIError{
			Code:          "DIRECT_LOGIN_REQUIRED",
			Status:        resp.StatusCode,
			LoginRequired: true,
			message:       fmt.Sprintf(directLoginExpiredFormat, reason),
		}
	}
	payload, okPayload := decodeDirectJSONMap(raw)
	if !okPayload {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, directToAPIError("", fmt.Sprintf("拉取直连模型目录失败：HTTP %d", resp.StatusCode), resp.StatusCode, nil)
		}
		return nil, fmt.Errorf("拉取直连模型目录失败：接口返回了非 JSON 内容")
	}
	errorText := directFirstCode(payload, "code", "error_code")
	if errorText == "" {
		if errorObj := directAsMap(payload["error"]); errorObj != nil {
			errorText = directFirstCode(errorObj, "code")
		}
	}
	if code, hasCode := directCodeInt(errorText); hasCode && code != 0 {
		message := directFirstField(payload, "msg", "message")
		if message == "" {
			if errorObj := directAsMap(payload["error"]); errorObj != nil {
				message = directFirstField(errorObj, "message", "msg")
			}
		}
		return nil, directToAPIError(errorText, message, resp.StatusCode, directAsMap(payload["extra"]))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, directToAPIError("", fmt.Sprintf("拉取直连模型目录失败：HTTP %d", resp.StatusCode), resp.StatusCode, nil)
	}
	models := parseDirectActionBarModels(payload)
	if len(models) == 0 {
		return nil, fmt.Errorf("豆包网页接口没有返回可用模型（可能接口结构已变化）")
	}
	return models, nil
}

// directChatOptions 是一次直连流式对话的入参。
type directChatOptions struct {
	Cookie     string
	Device     directDevice
	Model      directModel
	Effort     string
	Prompt     string
	MaxBytes   int
	OnText     func(string)
	OnThought  func(string)
	OnProgress func(string)
}

// directChatResult 是一次直连对话的汇总结果。
type directChatResult struct {
	Text           string
	Thinking       string
	ConversationID string
}

// directSSEParser 是 /chat/completion 的 SSE 增量解析状态机。
type directSSEParser struct {
	thinkingCount  int
	inThinking     bool
	conversationID string
	onText         func(string)
	onThought      func(string)
	onProgress     func(string)
}

// newDirectSSEParser 创建 SSE 解析器。
// [参数] onText: 正文回调；onThought: 思考回调；onProgress: 过程提示回调。
// [返回] 解析器。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，封装思考与正文分流。
func newDirectSSEParser(onText, onThought, onProgress func(string)) *directSSEParser {
	return &directSSEParser{onText: onText, onThought: onThought, onProgress: onProgress}
}

// emit 按当前思考状态分发增量。
// [参数] delta: 文本增量。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，思考块切换后的增量分流。
func (p *directSSEParser) emit(delta string) {
	if delta == "" {
		return
	}
	if p.inThinking {
		if p.onThought != nil {
			p.onThought(delta)
		}
		return
	}
	if p.onText != nil {
		p.onText(delta)
	}
}

// reportProgress 上报过程提示。
// [参数] text: 提示文本。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，加载或工具过程提示。
func (p *directSSEParser) reportProgress(text string) {
	if text != "" && p.onProgress != nil {
		p.onProgress(text)
	}
}

// handleContentBlock 处理一个内容块。
// [参数] block: 内容块对象。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 block_type 10000/10040 与过程块解析。
func (p *directSSEParser) handleContentBlock(block map[string]any) {
	if block == nil {
		return
	}
	blockType, _ := directCodeInt(block["block_type"])
	content := directAsMap(block["content"])
	switch blockType {
	case 10040:
		p.thinkingCount++
		p.inThinking = p.thinkingCount == 1
	case 10000:
		if textBlock := directAsMap(content["text_block"]); textBlock != nil {
			p.emit(directString(textBlock["text"]))
		}
	case 10101:
		if loading := directAsMap(content["loading_block"]); loading != nil {
			if textLoading := directAsMap(loading["text_loading"]); textLoading != nil {
				p.reportProgress(directString(textLoading["text"]))
			}
		}
	case 10024:
		if toolBlock := directAsMap(content["generic_tool_block"]); toolBlock != nil {
			if title := directString(toolBlock["title"]); title != "" {
				p.reportProgress("[工具] " + title)
			}
		}
	case 10025:
		if searchBlock := directAsMap(content["search_query_result_block"]); searchBlock != nil {
			if summary := directString(searchBlock["summary"]); summary != "" {
				p.reportProgress("[搜索] " + summary)
			}
		}
	}
}

// processBlocks 从事件对象里提取所有内容块并处理。
// [参数] obj: 事件对象。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容 patch_op 与旧 content_block 形态。
func (p *directSSEParser) processBlocks(obj map[string]any) {
	handleList := func(raw any) {
		for _, item := range directAsSlice(raw) {
			p.handleContentBlock(directAsMap(item))
		}
	}
	for _, patchItem := range directAsSlice(obj["patch_op"]) {
		patch := directAsMap(patchItem)
		if patch == nil {
			continue
		}
		if patchValue := directAsMap(patch["patch_value"]); patchValue != nil {
			handleList(patchValue["content_block"])
		}
	}
	if content := directAsMap(obj["content"]); content != nil {
		handleList(content["content_block"])
	}
	handleList(obj["content_block"])
	handleList(obj["blocks"])
}

// directNestedErrorText 取出事件对象里的错误码文本。
// [参数] obj: 事件对象。
// [返回] 错误码文本与是否存在。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容 error_code 与 error.code。
func directNestedErrorText(obj map[string]any) (string, bool) {
	if raw, exists := obj["error_code"]; exists && raw != nil {
		if text := strings.TrimSpace(directCodeText(raw)); text != "" {
			return text, true
		}
	}
	if errorObj := directAsMap(obj["error"]); errorObj != nil {
		if raw, exists := errorObj["code"]; exists && raw != nil {
			if text := strings.TrimSpace(directCodeText(raw)); text != "" {
				return text, true
			}
		}
	}
	return "", false
}

// directNestedErrorMessage 取出事件对象里的错误文案。
// [参数] obj: 事件对象。
// [返回] 错误文案。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容多种错误文案字段。
func directNestedErrorMessage(obj map[string]any) string {
	if message := directFirstField(obj, "error_msg", "error_message", "msg", "message"); message != "" {
		return message
	}
	if errorObj := directAsMap(obj["error"]); errorObj != nil {
		if message := directFirstField(errorObj, "message", "msg"); message != "" {
			return message
		}
	}
	return ""
}

// handleObject 处理一条已解码的 SSE 事件对象。
// [参数] obj: 事件对象；eventName: 事件名。
// [返回] 上游错误或 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，SSE 事件解析核心。
func (p *directSSEParser) handleObject(obj map[string]any, eventName string) error {
	if obj == nil {
		return nil
	}
	if eventName == "gateway-error" {
		code := obj["code"]
		if code == nil {
			code = obj["error_code"]
		}
		message := directFirstField(obj, "message", "msg")
		if message == "" {
			raw, _ := json.Marshal(obj)
			message = directPreviewText(string(raw), 200)
		}
		extra := directAsMap(obj["extra"])
		if extra == nil {
			extra = obj
		}
		return directToAPIError(code, "gateway-error: "+message, 0, extra)
	}
	if eventName == "SSE_ACK" {
		if ack := directAsMap(obj["ack_client_meta"]); ack != nil {
			conversationID := directString(ack["conversation_id"])
			if conversationID != "" && conversationID != "0" {
				p.conversationID = conversationID
			}
		}
		return nil
	}
	errorText, hasErrorCode := directNestedErrorText(obj)
	errorCode, _ := directCodeInt(errorText)
	if eventName == "STREAM_ERROR" || (hasErrorCode && errorCode != 0) {
		message := directNestedErrorMessage(obj)
		if eventName == "STREAM_ERROR" && message == "" {
			message = "流式响应返回错误"
		}
		extra := directAsMap(obj["extra"])
		if extra == nil {
			extra = obj
		}
		return directToAPIError(errorText, message, 0, extra)
	}
	if text := directString(obj["text"]); text != "" {
		p.emit(text)
		return nil
	}
	p.processBlocks(obj)
	for _, patchItem := range directAsSlice(obj["patch_op"]) {
		patch := directAsMap(patchItem)
		if patch == nil {
			continue
		}
		patchValue := directAsMap(patch["patch_value"])
		if patchValue == nil {
			continue
		}
		contentText := directString(patchValue["content"])
		if contentText == "" {
			continue
		}
		if parsed, ok := decodeDirectJSONMap([]byte(contentText)); ok {
			if text := directString(parsed["text"]); text != "" {
				p.emit(text)
			}
		}
	}
	return nil
}

// handleData 处理一条 SSE data 载荷。
// [参数] rawData: data 文本；eventName: 事件名。
// [返回] 上游错误或 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，支持数组与对象载荷。
func (p *directSSEParser) handleData(rawData, eventName string) error {
	text := strings.TrimSpace(rawData)
	if text == "" || text == "[DONE]" {
		return nil
	}
	value, errDecode := decodeDirectJSON([]byte(text))
	if errDecode != nil {
		return nil
	}
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if errHandle := p.handleObject(directAsMap(item), eventName); errHandle != nil {
				return errHandle
			}
		}
	case map[string]any:
		return p.handleObject(typed, eventName)
	}
	return nil
}

// directParseSSEBlock 解析一个以空行分隔的 SSE 事件块。
// [参数] block: 事件块文本。
// [返回] 事件名、data 文本与是否有效。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，SSE 分块解析。
func directParseSSEBlock(block string) (string, string, bool) {
	event := ""
	var dataLines []string
	normalized := strings.ReplaceAll(block, "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		index := strings.Index(line, ":")
		field := line
		value := ""
		if index >= 0 {
			field = line[:index]
			value = line[index+1:]
		}
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			event = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}
	if len(dataLines) == 0 {
		return "", "", false
	}
	return event, strings.Join(dataLines, "\n"), true
}

// handleBlock 解析并处理一个 SSE 事件块。
// [参数] block: 事件块文本。
// [返回] 上游错误或 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，SSE 块入口。
func (p *directSSEParser) handleBlock(block string) error {
	event, data, ok := directParseSSEBlock(block)
	if !ok {
		return nil
	}
	return p.handleData(data, event)
}

// readDirectSSEBlocks 按空行切分并从流里读取 SSE 事件块。
// [参数] reader: 响应体读入器；maxBytes: 最大读取字节数；handle: 事件块处理回调。
// [返回] 读取或处理错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，流式响应逐块读取与字节上限保护。
func readDirectSSEBlocks(reader io.Reader, maxBytes int, handle func(string) error) error {
	if reader == nil {
		return fmt.Errorf("响应流为空")
	}
	buffered := bufio.NewReaderSize(reader, 64*1024)
	var block strings.Builder
	total := 0
	for {
		line, errRead := buffered.ReadString('\n')
		if len(line) > 0 {
			total += len(line)
			if maxBytes > 0 && total > maxBytes {
				return fmt.Errorf("direct_output_limit: 上游响应超过上限 %d 字节", maxBytes)
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if block.Len() > 0 {
					if errHandle := handle(block.String()); errHandle != nil {
						return errHandle
					}
					block.Reset()
				}
			} else {
				if block.Len() > 0 {
					block.WriteByte('\n')
				}
				block.WriteString(trimmed)
			}
		}
		if errRead == io.EOF {
			break
		}
		if errRead != nil {
			return fmt.Errorf("读取流式响应失败：%w", errRead)
		}
	}
	if block.Len() > 0 {
		return handle(block.String())
	}
	return nil
}

// chatStream 发起一次 /chat/completion 请求并按 SSE 增量回调。
// [参数] ctx: 上下文；opts: 对话参数与回调。
// [返回] 聚合结果与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连对话执行入口。
func (c *directClient) chatStream(ctx context.Context, opts directChatOptions) (directChatResult, error) {
	cookie := directNormalizeCookie(opts.Cookie)
	if cookie == "" {
		return directChatResult{}, &directAPIError{Code: "DIRECT_LOGIN_REQUIRED", LoginRequired: true, message: "豆包直连尚未登录"}
	}
	endpoint := c.siteBase() + "/chat/completion?" + buildDirectChatQueryParams(opts.Device).Encode()
	payload := buildDirectCompletionPayload(opts.Prompt, opts.Model, opts.Effort, opts.Device, c.directNow())
	bodyBytes, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return directChatResult{}, fmt.Errorf("序列化对话请求失败：%w", errMarshal)
	}
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if errReq != nil {
		return directChatResult{}, fmt.Errorf("构造对话请求失败：%w", errReq)
	}
	req.Header = directChatHeaders(cookie)
	resp, errDo := c.httpClientOrDefault().Do(req)
	if errDo != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return directChatResult{}, ctxErr
		}
		return directChatResult{}, fmt.Errorf("豆包直连接口请求失败：%w", errDo)
	}
	defer resp.Body.Close()
	retryAfterMs := directParseRetryAfterMs(resp.Header.Get("Retry-After"), c.directNow())
	if directLoginExpiredHeader(resp) {
		return directChatResult{}, &directAPIError{
			Code:          "DIRECT_LOGIN_REQUIRED",
			Status:        resp.StatusCode,
			LoginRequired: true,
			message:       "豆包直连登录已失效（服务端响应头 x-tt-flow-login / x-tt-agw-login 为 0）",
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		detail := fmt.Sprintf("豆包直连接口 HTTP %d", resp.StatusCode)
		if preview := directPreviewText(string(raw), 200); preview != "" {
			detail += "：" + preview
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return directChatResult{}, &directAPIError{
				Code:          "DIRECT_LOGIN_REQUIRED",
				Status:        resp.StatusCode,
				LoginRequired: true,
				message:       "豆包直连登录已失效（" + detail + "）",
			}
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return directChatResult{}, &directAPIError{
				Code:         "RATE_LIMITED",
				Status:       resp.StatusCode,
				RateLimited:  true,
				RetryAfterMs: retryAfterMs,
				message:      "豆包直连接口限流（" + detail + "）",
			}
		}
		return directChatResult{}, &directAPIError{Status: resp.StatusCode, message: detail}
	}
	enrichRateLimit := func(err error) error {
		if apiErr, ok := err.(*directAPIError); ok && apiErr.RateLimited && apiErr.RetryAfterMs == 0 && retryAfterMs > 0 {
			apiErr.RetryAfterMs = retryAfterMs
		}
		return err
	}
	var textBuilder strings.Builder
	var thinkingBuilder strings.Builder
	parser := newDirectSSEParser(func(delta string) {
		textBuilder.WriteString(delta)
		if opts.OnText != nil {
			opts.OnText(delta)
		}
	}, func(delta string) {
		thinkingBuilder.WriteString(delta)
		if opts.OnThought != nil {
			opts.OnThought(delta)
		}
	}, opts.OnProgress)
	handleBlock := func(block string) error {
		if errHandle := parser.handleBlock(block); errHandle != nil {
			return enrichRateLimit(errHandle)
		}
		return nil
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "text/event-stream") {
		raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if errRead != nil {
			return directChatResult{}, fmt.Errorf("读取对话响应失败：%w", errRead)
		}
		bodyText := string(raw)
		if payloadObj, okPayload := decodeDirectJSONMap(raw); okPayload {
			codeText := directFirstCode(payloadObj, "code", "error_code")
			message := directFirstField(payloadObj, "msg", "message", "error_msg")
			if code, hasCode := directCodeInt(codeText); hasCode && code != 0 {
				return directChatResult{}, enrichRateLimit(directToAPIError(codeText, message, resp.StatusCode, directAsMap(payloadObj["extra"])))
			}
			hasErrorField := false
			if _, exists := payloadObj["error"]; exists {
				hasErrorField = true
			}
			if _, exists := payloadObj["error_code"]; exists {
				hasErrorField = true
			}
			if _, exists := payloadObj["error_msg"]; exists {
				hasErrorField = true
			}
			if hasErrorField {
				if message == "" {
					message = "豆包直连接口返回错误"
				}
				return directChatResult{}, enrichRateLimit(directToAPIError(codeText, message, resp.StatusCode, directAsMap(payloadObj["extra"])))
			}
		}
		if directGatewayErrorPattern.MatchString(bodyText) {
			for _, block := range directSSEGapPattern.Split(bodyText, -1) {
				if strings.TrimSpace(block) != "" {
					if errHandle := handleBlock(block); errHandle != nil {
						return directChatResult{}, errHandle
					}
				}
			}
		}
		preview := directPreviewText(bodyText, 200)
		return directChatResult{}, &directAPIError{
			Status:  resp.StatusCode,
			message: fmt.Sprintf("豆包直连接口返回了非流式响应（%s）：%s", contentType, preview),
		}
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxOutputBytes
	}
	if errRead := readDirectSSEBlocks(resp.Body, maxBytes, handleBlock); errRead != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return directChatResult{}, ctxErr
		}
		return directChatResult{}, errRead
	}
	return directChatResult{
		Text:           textBuilder.String(),
		Thinking:       thinkingBuilder.String(),
		ConversationID: parser.conversationID,
	}, nil
}
