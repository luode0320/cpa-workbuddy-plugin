package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件实现插件内置的豆包 Passport 扫码登录与账号身份探测。
//
// 协议对齐官方豆包 CLI 的 passport 参数：aid 固定为 1072024、桌面端平台、
// SDK 5.4.1 lite，请求签名由 aid-sign 与 Saix sign/qs 构成。登录二维码与轮询
// 不携带任何 Cookie，只有确认登录后才从回包与回调跳转中收集 sessionid 等 Cookie。

// directPassportAppKey 是豆包 passport SDK 的公开 appKey，用于计算 sign 与 aid-sign。
const directPassportAppKey = "2094abfcccefaeaffd24c622475fba10"

// directQRLoginPath 与 directQRPollPath 是扫码登录的两个 passport 路径。
const (
	directQRLoginPath = "/passport/web/get_qrcode/"
	directQRPollPath  = "/passport/web/check_qrconnect/"
)

// 直连协议错误与会话文案常量。
const (
	directLoginExpiredFormat     = "豆包直连登录已失效（%s）"
	directWaitingScanMessage     = "等待扫码…"
	directLoginSessionEmptyMsg   = "登录会话为空"
	directLoginSessionExpiredMsg = "登录会话已过期，请重新获取二维码"
	directInvalidCodeMsg         = "请输入正确的短信验证码"
)

// 扫码登录响应文案识别正则。
var (
	directQRExpiredPattern = regexp.MustCompile(`(?i)过期|expire`)
	directQRCancelPattern  = regexp.MustCompile(`(?i)取消|cancel`)
	directLoginCodePattern = regexp.MustCompile(`^\d{4,8}$`)
)

// directVerifyWayLabels 把身份验证方式映射成面板可展示的中文说明。
var directVerifyWayLabels = map[string]string{
	"mobile_sms_verify":    "短信验证码验证",
	"mobile_up_sms_verify": "上行短信验证",
	"pwd_verify":           "密码验证",
	"oauth_douyin_verify":  "抖音账号验证",
	"oauth_apple_verify":   "Apple ID 验证",
	"qr_code_verify":       "扫码验证",
	"push_verify":          "推送验证",
}

// directDevice 是一组与官方 CLI 对齐的设备参数。
type directDevice struct {
	// DeviceID 是 7 开头的 16 位数字设备号。
	DeviceID string `json:"device_id,omitempty"`
	// WebID 是 76 开头的 19 位数字设备标识。
	WebID string `json:"web_id,omitempty"`
	// FP 是请求 query 使用的设备指纹，取 verify_<DeviceID>。
	FP string `json:"fp,omitempty"`
	// IID 是 passport 登录请求使用的设备安装标识。
	IID string `json:"iid,omitempty"`
}

// directCookiePair 是 Cookie 罐里的一条 Cookie。
type directCookiePair struct {
	Name    string
	Value   string
	Expires time.Time
}

// directExpiryCookieNames 是用于展示授权过期时间的会话主 Cookie 名。
// sid_guard 通常远长于主会话，不参与展示，避免把辅助凭据到期时间误当成授权过期。
var directExpiryCookieNames = map[string]bool{"sessionid": true, "sessionid_ss": true, "sid_tt": true}

// directCookieJar 是按插入顺序保存 Cookie 的简单罐。
type directCookieJar struct {
	entries []directCookiePair
}

// isDirectSessionCookieName 判断 Cookie 是否属于会话主 Cookie。
// [参数] name: Cookie 名。
// [返回] 属于会话主组时返回 true。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，统一旧快照与登录 Cookie 的过期口径。
func isDirectSessionCookieName(name string) bool {
	return directExpiryCookieNames[strings.TrimSpace(name)]
}

// set 写入或更新一条 Cookie 及其过期时间。
// [参数] name: Cookie 名；value: Cookie 值；expires: 过期时间，零值表示会话 Cookie。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：记录 Set-Cookie 过期属性供授权过期展示。
func (j *directCookieJar) set(name, value string, expires time.Time) {
	for i := range j.entries {
		if j.entries[i].Name == name {
			j.entries[i].Value = value
			j.entries[i].Expires = expires
			return
		}
	}
	j.entries = append(j.entries, directCookiePair{Name: name, Value: value, Expires: expires})
}

// sessionExpiry 返回会话主 Cookie 的最晚过期时间。
// [参数] 无。
// [返回] 最晚非零过期时间；没有带过期时间的主会话 Cookie 时返回零值。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，供给账号授权过期时间落盘。
func (j *directCookieJar) sessionExpiry() time.Time {
	if j == nil {
		return time.Time{}
	}
	var latest time.Time
	for _, entry := range j.entries {
		if !isDirectSessionCookieName(entry.Name) || entry.Expires.IsZero() {
			continue
		}
		if latest.IsZero() || entry.Expires.After(latest) {
			latest = entry.Expires
		}
	}
	return latest
}

// directDelete 删除一条 Cookie。
// [参数] name: Cookie 名。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，Set-Cookie 空值表示删除。
func (j *directCookieJar) directDelete(name string) {
	for i := range j.entries {
		if j.entries[i].Name == name {
			j.entries = append(j.entries[:i], j.entries[i+1:]...)
			return
		}
	}
}

// String 把 Cookie 罐编码为请求头用的 Cookie 串。
// [参数] 无。
// [返回] name=value 以分号空格连接。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录 Cookie 输出。
func (j *directCookieJar) String() string {
	if j == nil || len(j.entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(j.entries))
	for _, entry := range j.entries {
		parts = append(parts, entry.Name+"="+entry.Value)
	}
	return strings.Join(parts, "; ")
}

// directAbsorbResponseCookies 把响应 Set-Cookie 吸收进 Cookie 罐。
//
// passport_csrf_token 及其 default 副本必须跳过：扫码登录不走网页 CSRF 流程，
// 一旦被回传，passport 会以缺少配对 CSRF 头判 2035 非法请求。
// [参数] jar: 目标 Cookie 罐；resp: HTTP 响应。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：同时解析 Max-Age 与 Expires 记录会话过期时间。
func directAbsorbResponseCookies(jar *directCookieJar, resp *http.Response) {
	if jar == nil || resp == nil {
		return
	}
	now := time.Now()
	for _, cookie := range resp.Cookies() {
		if cookie == nil {
			continue
		}
		name := strings.TrimSpace(cookie.Name)
		value := strings.TrimSpace(cookie.Value)
		if name == "" {
			continue
		}
		if name == "passport_csrf_token" || name == "passport_csrf_token_default" {
			continue
		}
		if cookie.MaxAge < 0 {
			jar.directDelete(name)
			continue
		}
		if value == "" {
			jar.directDelete(name)
			continue
		}
		var expires time.Time
		switch {
		case cookie.MaxAge > 0:
			expires = now.Add(time.Duration(cookie.MaxAge) * time.Second)
		case !cookie.Expires.IsZero():
			expires = cookie.Expires
		}
		jar.set(name, value, expires)
	}
}

// directVerifyWay 是一种身份验证方式。
type directVerifyWay struct {
	// VerifyWay 是服务端验证方式标识。
	VerifyWay string
	// Label 是中文说明。
	Label string
	// Mobile 是脱敏手机号。
	Mobile string
	// ActType 是验证动作类型。
	ActType int
}

// directPassportVerification 是 2046 二次验证的会话内状态。
type directPassportVerification struct {
	EncryptUID   string
	VerifyWays   []directVerifyWay
	SMS          *directVerifyWay
	VerifyScene  string
	VerifyReason string
	BizParams    map[string]any
	Description  string
	CopyText     string
	MobileTicket string
	VerifyTicket string
}

// directPassportCall 是一次已签名的 passport 请求描述。
type directPassportCall struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    string
}

// directLoginSession 是一次扫码登录会话的协议状态。
type directLoginSession struct {
	ID              string
	Token           string
	Device          directDevice
	Next            string
	CSRF            string
	Jar             *directCookieJar
	ExpiresAt       time.Time
	Status          string
	Verification    *directPassportVerification
	LastPollRequest *directPassportCall
	Cookie          string
}

// directLoginPollResult 是一次二维码轮询结果。
type directLoginPollResult struct {
	Status       string
	Message      string
	ErrorCode    int64
	Description  string
	Verification *directPassportVerification
}

// directQRCode 是获取二维码的结果。
type directQRCode struct {
	DataURL   string
	Token     string
	ExpiresAt time.Time
}

// directAccountInfo 是账号身份探测结果。
type directAccountInfo struct {
	SecUserID  string
	UserID     int64
	ScreenName string
	Mobile     string
}

// directNow 返回当前时间，支持测试注入时间源。
// [参数] 无。
// [返回] 当前时间。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，统一时间源。
func (c *directClient) directNow() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// siteBase 返回豆包主站基础地址。
// [参数] 无。
// [返回] 去掉末尾斜杠的主站地址。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试可替换站点地址。
func (c *directClient) siteBase() string {
	if c != nil && strings.TrimSpace(c.siteBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.siteBaseURL), "/")
	}
	return directSiteBaseURL
}

// passportBase 返回豆包 passport 基础地址。
// [参数] 无。
// [返回] 去掉末尾斜杠的 passport 地址。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试可替换登录地址。
func (c *directClient) passportBase() string {
	if c != nil && strings.TrimSpace(c.passportBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.passportBaseURL), "/")
	}
	return directPassportBaseURL
}

// noRedirectHTTP 返回不自动跟随重定向的客户端，供 passport 手动采集回跳 Cookie。
// [参数] 无。
// [返回] 禁用自动重定向的 HTTP 客户端。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录回调需要逐跳收集 Set-Cookie。
func (c *directClient) noRedirectHTTP() *http.Client {
	var base *http.Client
	if c != nil {
		base = c.httpClient
	}
	if base == nil {
		base = directClientFactory().httpClient
	}
	return &http.Client{
		Transport: base.Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// directNormalizeCookie 规整 Cookie 串，去掉前缀、换行与多余空白。
// [参数] raw: 原始 Cookie 串。
// [返回] 规整后的 Cookie 串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，账号 Cookie 入口归一。
func directNormalizeCookie(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "cookie:") {
		trimmed = strings.TrimSpace(trimmed[len("cookie:"):])
	}
	trimmed = strings.ReplaceAll(trimmed, "\r\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\r", " ")
	parts := strings.Split(trimmed, ";")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, "; ")
}

// directCookieValue 从 Cookie 串中提取指定名称的值。
// [参数] header: Cookie 串；name: Cookie 名。
// [返回] Cookie 值；不存在时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，Cookie 字段读取。
func directCookieValue(header, name string) string {
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		index := strings.Index(part, "=")
		if index <= 0 {
			continue
		}
		if strings.TrimSpace(part[:index]) == name {
			return strings.TrimSpace(part[index+1:])
		}
	}
	return ""
}

// directCookieHasSessionID 判断 Cookie 串是否包含有效的 sessionid。
// [参数] cookie: Cookie 串。
// [返回] 存在非空 sessionid 时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录态有效性判据。
func directCookieHasSessionID(cookie string) bool {
	return directCookieValue(cookie, "sessionid") != ""
}

// directRandomInt 返回 [0,n) 的密码学随机整数；随机源失败时退回 0。
// [参数] n: 上界。
// [返回] 随机整数。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，设备号与指纹随机生成。
func directRandomInt(n int) int {
	if n <= 0 {
		return 0
	}
	value, errRead := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if errRead != nil || value == nil {
		return 0
	}
	return int(value.Int64())
}

// directRandomDigits 生成指定长度的数字串。
// [参数] count: 数字个数。
// [返回] 数字串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，设备号生成。
func directRandomDigits(count int) string {
	var b strings.Builder
	for i := 0; i < count; i++ {
		b.WriteByte(byte('0' + directRandomInt(10)))
	}
	return b.String()
}

// directRandomAlphaNum 生成指定长度的字母数字串。
// [参数] count: 字符个数。
// [返回] 字母数字串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，设备指纹生成。
func directRandomAlphaNum(count int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for i := 0; i < count; i++ {
		b.WriteByte(alphabet[directRandomInt(len(alphabet))])
	}
	return b.String()
}

// directRandomHex 生成指定长度的十六进制串。
// [参数] length: 字符个数。
// [返回] 十六进制串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，passport trace-id 生成。
func directRandomHex(length int) string {
	const hexChars = "0123456789abcdef"
	var b strings.Builder
	for i := 0; i < length; i++ {
		b.WriteByte(hexChars[directRandomInt(len(hexChars))])
	}
	return b.String()
}

// directNewDevice 生成一组新的与官方 CLI 对齐的设备参数。
// [参数] 无。
// [返回] 设备参数。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，扫码登录与账号设备初始化。
func directNewDevice() directDevice {
	deviceID := "7" + directRandomDigits(15)
	webID := "76" + directRandomDigits(17)
	iid := "7" + directRandomDigits(15)
	return directDevice{DeviceID: deviceID, WebID: webID, FP: "verify_" + deviceID, IID: iid}
}

// directHMACSHA256 计算 HMAC-SHA256。
// [参数] key: 密钥；data: 数据。
// [返回] 32 字节摘要。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，passport 签名基础算法。
func directHMACSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

// directComputeAidSign 计算 passport 请求头 x-tt-passport-aid-sign。
// [参数] aid: passport aid；path: 请求路径；ts: 秒级时间戳文本。
// [返回] 64 位十六进制签名。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐官方 WebInterfaceSdk 签名。
func directComputeAidSign(aid, path, ts string) string {
	base := directHMACSHA256([]byte(ts), []byte(directPassportAppKey))
	var out []byte
	var prev []byte
	for block := 1; len(out) < 32; block++ {
		message := make([]byte, 0, len(prev)+1)
		message = append(message, prev...)
		message = append(message, byte(block))
		prev = directHMACSHA256(base, message)
		out = append(out, prev...)
	}
	return hex.EncodeToString(directHMACSHA256(out[:32], []byte(fmt.Sprintf("aid=%s&path=%s&ts=%s", aid, path, ts))))
}

// directSaixEncode 执行 passport SDK 的 XOR5-hex 编码。
// [参数] value: 原文。
// [返回] 十六进制编码串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，Saix 签名与验证码字段编码。
func directSaixEncode(value string) string {
	raw := []byte(value)
	var b strings.Builder
	b.Grow(len(raw) * 2)
	for _, item := range raw {
		fmt.Fprintf(&b, "%02x", item^5)
	}
	return b.String()
}

// directSignPassportRequest 计算 passport 请求的 sign 与 qs。
// [参数] params: query 参数；data: POST 表单参数。
// [返回] sign 与 qs。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，Saix 签名插件算法。
func directSignPassportRequest(params, data map[string]string) (string, string) {
	paramKeys := make([]string, 0, len(params))
	for key := range params {
		paramKeys = append(paramKeys, key)
	}
	sort.Strings(paramKeys)
	if len(paramKeys) > 10 {
		paramKeys = paramKeys[:10]
	}
	paramParts := make([]string, 0, len(paramKeys))
	for _, key := range paramKeys {
		paramParts = append(paramParts, key+"="+params[key])
	}
	dataKeys := make([]string, 0, len(data))
	for key := range data {
		dataKeys = append(dataKeys, key)
	}
	sort.Strings(dataKeys)
	dataParts := make([]string, 0, len(dataKeys))
	for _, key := range dataKeys {
		dataParts = append(dataParts, key+"="+data[key])
	}
	sum := sha256.Sum256([]byte(strings.Join(paramParts, "&") + "&" + strings.Join(dataParts, "&") + "&app_key=" + directPassportAppKey))
	return hex.EncodeToString(sum[:]), directSaixEncode(strings.Join(paramKeys, ","))
}

// buildDirectPassportCall 构造一次已签名的 passport 请求。
// [参数] method: 请求方法；path: 请求路径；device: 设备参数；next: 登录成功落地页；token: 二维码 token；csrf: CSRF 值；contentType: 表单类型；data: POST 表单参数。
// [返回] 已签名请求描述。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，统一 passport GET 与 POST 请求构造。
func (c *directClient) buildDirectPassportCall(method, path string, device directDevice, next, token, csrf, contentType string, data map[string]string) *directPassportCall {
	nowDate := c.directNow().UTC()
	ts := strconv.FormatInt(time.Date(nowDate.Year(), nowDate.Month(), nowDate.Day(), 12, 0, 0, 0, time.UTC).Unix(), 10)
	traceID := directRandomHex(8)
	did := strings.TrimSpace(device.DeviceID)
	iid := strings.TrimSpace(device.IID)
	if iid == "" {
		iid = did
	}
	params := map[string]string{
		"did":                    did,
		"device_id":              did,
		"iid":                    iid,
		"version_code":           directCLIPCVersion,
		"passport_jssdk_version": "5.4.1",
		"passport_jssdk_type":    "lite",
		"is_from_ttaccountsdk":   "1",
		"aid":                    directCLIAID,
		"language":               "zh",
		"account_app_language":   "zh-CN",
		"device_platform":        "desktop",
		"os_type":                "1",
		"ts":                     ts,
	}
	if next != "" {
		params["next"] = next
	}
	if token != "" {
		params["token"] = token
	}
	sign, qs := directSignPassportRequest(params, data)
	params["sign"] = sign
	params["qs"] = qs
	query := url.Values{}
	for key, value := range params {
		query.Set(key, value)
	}
	headers := map[string]string{
		"Accept":                 "application/json, text/plain, */*",
		"User-Agent":             directCLIUserAgentLogin,
		"Referer":                c.siteBase() + "/",
		"x-tt-passport-aid-sign": directComputeAidSign(directCLIAID, path, ts),
		"x-tt-passport-trace-id": traceID,
	}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	if csrf != "" {
		headers["x-tt-passport-csrf-token"] = csrf
	}
	body := ""
	if method == http.MethodPost {
		form := url.Values{}
		for key, value := range data {
			form.Set(key, value)
		}
		body = form.Encode()
	}
	return &directPassportCall{
		Method:  method,
		URL:     c.passportBase() + path + "?" + query.Encode(),
		Headers: headers,
		Body:    body,
	}
}

// performDirectPassportCall 执行已签名 passport 请求并读取响应正文。
// [参数] ctx: 上下文；call: 请求描述。
// [返回] HTTP 响应、正文与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，passport 请求执行入口。
func (c *directClient) performDirectPassportCall(ctx context.Context, call *directPassportCall) (*http.Response, string, error) {
	if call == nil {
		return nil, "", fmt.Errorf("passport 请求为空")
	}
	var reader io.Reader
	if call.Method == http.MethodPost {
		reader = strings.NewReader(call.Body)
	}
	req, errReq := http.NewRequestWithContext(ctx, call.Method, call.URL, reader)
	if errReq != nil {
		return nil, "", fmt.Errorf("构造 passport 请求失败：%w", errReq)
	}
	for key, value := range call.Headers {
		req.Header.Set(key, value)
	}
	resp, errDo := c.noRedirectHTTP().Do(req)
	if errDo != nil {
		return nil, "", fmt.Errorf("passport 请求失败：%w", errDo)
	}
	defer resp.Body.Close()
	raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if errRead != nil {
		return resp, "", fmt.Errorf("读取 passport 响应失败：%w", errRead)
	}
	return resp, string(raw), nil
}

// decodeDirectJSON 按 json.Number 解码 JSON 文本。
// [参数] raw: JSON 字节。
// [返回] 解码结果与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，保留大整数错误码精度。
func decodeDirectJSON(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if errDecode := decoder.Decode(&value); errDecode != nil {
		return nil, errDecode
	}
	return value, nil
}

// decodeDirectJSONMap 把 JSON 对象解码为 map，失败时返回 nil。
// [参数] raw: JSON 字节。
// [返回] JSON 对象与是否成功。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，响应解析辅助。
func decodeDirectJSONMap(raw []byte) (map[string]any, bool) {
	value, errDecode := decodeDirectJSON(raw)
	if errDecode != nil {
		return nil, false
	}
	obj, ok := value.(map[string]any)
	return obj, ok
}

// directAsMap 把任意 JSON 值转成对象。
// [参数] value: JSON 值。
// [返回] map 对象；不是对象时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，响应字段解析辅助。
func directAsMap(value any) map[string]any {
	obj, _ := value.(map[string]any)
	return obj
}

// directAsSlice 把任意 JSON 值转成数组。
// [参数] value: JSON 值。
// [返回] 数组；不是数组时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，响应字段解析辅助。
func directAsSlice(value any) []any {
	items, _ := value.([]any)
	return items
}

// directString 把 JSON 值转成字符串。
// [参数] value: JSON 值。
// [返回] 字符串；非字符串类型返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，响应字段解析辅助。
func directString(value any) string {
	text, _ := value.(string)
	return text
}

// directCodeText 把错误码值转成展示用文本。
// [参数] value: JSON 值。
// [返回] 错误码文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容字符串与数字错误码。
func directCodeText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return fmt.Sprint(typed)
	}
}

// directCodeInt 把错误码值解析为整数。
// [参数] value: JSON 值。
// [返回] 整数值与是否解析成功。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，业务错误码比较。
func directCodeInt(value any) (int64, bool) {
	text := strings.TrimSpace(directCodeText(value))
	if text == "" {
		return 0, false
	}
	if parsed, errParse := strconv.ParseInt(text, 10, 64); errParse == nil {
		return parsed, true
	}
	if parsedFloat, errParse := strconv.ParseFloat(text, 64); errParse == nil {
		return int64(parsedFloat), true
	}
	return 0, false
}

// directFirstField 返回 map 中第一个非空字段的字符串值。
// [参数] obj: JSON 对象；keys: 候选字段名。
// [返回] 字段文本；均缺失时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容上游字段别名。
func directFirstField(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if obj == nil {
			break
		}
		if value := strings.TrimSpace(directString(obj[key])); value != "" {
			return value
		}
	}
	return ""
}

// directFirstCode 返回 map 中第一个存在的错误码字段的文本。
// [参数] obj: JSON 对象；keys: 候选字段名。
// [返回] 错误码文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容 error_code 与 code。
func directFirstCode(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if obj == nil {
			break
		}
		if value, exists := obj[key]; exists && value != nil {
			if text := strings.TrimSpace(directCodeText(value)); text != "" {
				return text
			}
		}
	}
	return ""
}

// fetchDirectQRCode 向 passport 请求登录二维码。
// [参数] ctx: 上下文；device: 登录设备参数。
// [返回] 二维码数据地址、token 与过期时间。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，插件内置扫码登录起点。
func (c *directClient) fetchDirectQRCode(ctx context.Context, device directDevice) (*directQRCode, error) {
	call := c.buildDirectPassportCall(http.MethodGet, directQRLoginPath, device, c.siteBase()+"/chat/", "", "", "", nil)
	resp, text, errCall := c.performDirectPassportCall(ctx, call)
	if errCall != nil {
		return nil, errCall
	}
	body, okBody := decodeDirectJSONMap([]byte(text))
	if !okBody {
		return nil, fmt.Errorf("获取登录二维码失败：接口返回了非 JSON 内容（HTTP %d）", resp.StatusCode)
	}
	data := directAsMap(body["data"])
	if data == nil {
		data = map[string]any{}
	}
	errorText := directFirstCode(data, "error_code")
	if errorText == "" {
		errorText = directFirstCode(body, "code")
	}
	code, hasCode := directCodeInt(errorText)
	token := directString(data["token"])
	if (hasCode && code != 0) && token == "" {
		reason := directFirstField(data, "description", "desc")
		if reason == "" {
			reason = directFirstField(body, "msg", "message")
		}
		if reason == "" {
			reason = "code " + errorText
		}
		return nil, fmt.Errorf("获取登录二维码失败：%s", reason)
	}
	qr := directFirstField(data, "qrcode", "qrcode_url", "qrcode_url_base64")
	if qr == "" {
		return nil, fmt.Errorf("豆包登录接口没有返回二维码内容")
	}
	if !strings.HasPrefix(qr, "data:") && !strings.HasPrefix(qr, "http://") && !strings.HasPrefix(qr, "https://") {
		qr = "data:image/png;base64," + qr
	}
	if token == "" {
		return nil, fmt.Errorf("豆包登录接口没有返回二维码 token")
	}
	expireAt := c.directNow().Add(directLoginTTL)
	if expireSeconds, okExpire := directCodeInt(data["expire_time"]); okExpire && expireSeconds > 0 {
		expireAt = time.Unix(expireSeconds, 0)
	}
	return &directQRCode{DataURL: qr, Token: token, ExpiresAt: expireAt}, nil
}

// requestDirectCheckQR 构造扫码状态轮询请求，reuse 为真时复用首次 2046 的已签名参数。
// [参数] session: 登录会话；reuse: 是否复用上次轮询请求。
// [返回] 已签名请求描述。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，轮询请求构造与 MFA 后重发复用。
func (c *directClient) requestDirectCheckQR(session *directLoginSession, reuse bool) *directPassportCall {
	if reuse && session.LastPollRequest != nil {
		return session.LastPollRequest
	}
	call := c.buildDirectPassportCall(http.MethodGet, directQRPollPath, session.Device, session.Next, session.Token, session.CSRF, "", nil)
	session.LastPollRequest = call
	return call
}

// buildDirectVerification 解析 2046 二次验证信息。
// [参数] data: 响应 data 对象。
// [返回] 验证状态；没有验证方式时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，MFA 身份验证信息解析。
func buildDirectVerification(data map[string]any) *directPassportVerification {
	if data == nil {
		return nil
	}
	ways := make([]directVerifyWay, 0)
	for _, item := range directAsSlice(data["verify_ways"]) {
		obj := directAsMap(item)
		way := strings.TrimSpace(directString(obj["verify_way"]))
		if way == "" {
			continue
		}
		label := directVerifyWayLabels[way]
		if label == "" {
			label = way
		}
		actType := 22
		if parsed, ok := directCodeInt(obj["act_type"]); ok && parsed > 0 {
			actType = int(parsed)
		}
		ways = append(ways, directVerifyWay{
			VerifyWay: way,
			Label:     label,
			Mobile:    directString(obj["mobile"]),
			ActType:   actType,
		})
	}
	if len(ways) == 0 {
		return nil
	}
	verification := &directPassportVerification{
		EncryptUID:  directString(data["encrypt_uid"]),
		VerifyWays:  ways,
		VerifyScene: directFirstField(data, "passport_scene"),
		BizParams:   directAsMap(data["biz_params"]),
		Description: directFirstField(data, "description", "desc"),
	}
	if eventParams := directAsMap(data["event_params"]); eventParams != nil {
		if verification.VerifyScene == "" {
			verification.VerifyScene = directString(eventParams["verify_scene"])
		}
		verification.VerifyReason = directString(eventParams["verify_reason"])
	}
	for i := range ways {
		if ways[i].VerifyWay == "mobile_sms_verify" {
			sms := ways[i]
			verification.SMS = &sms
			break
		}
	}
	if common := directAsMap(data["common_params"]); common != nil {
		switch copyText := common["copywriting"].(type) {
		case string:
			verification.CopyText = copyText
		case map[string]any:
			verification.CopyText = directFirstField(copyText, "title", "desc", "sub_title")
		}
	}
	return verification
}

// publicDirectVerification 构造返回给前端的验证信息（不暴露内部加密字段）。
// [参数] verification: 验证状态。
// [返回] 前端可见验证信息；无验证时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，面板安全展示验证方式。
func publicDirectVerification(verification *directPassportVerification) map[string]any {
	if verification == nil {
		return nil
	}
	ways := make([]map[string]any, 0, len(verification.VerifyWays))
	for _, way := range verification.VerifyWays {
		ways = append(ways, map[string]any{"way": way.VerifyWay, "label": way.Label})
	}
	mobile := ""
	if verification.SMS != nil {
		mobile = verification.SMS.Mobile
	}
	return map[string]any{
		"mobile":        mobile,
		"sms_available": verification.SMS != nil,
		"ways":          ways,
	}
}

// handleDirectPollResponse 处理一次二维码轮询响应。
// [参数] session: 登录会话；resp: HTTP 响应；text: 响应正文。
// [返回] 轮询结果；确认登录时会填充 session.Cookie。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，轮询状态机与 Cookie 收集。
func (c *directClient) handleDirectPollResponse(ctx context.Context, session *directLoginSession, resp *http.Response, text string) directLoginPollResult {
	body, okBody := decodeDirectJSONMap([]byte(text))
	if !okBody {
		return directLoginPollResult{
			Status:  session.Status,
			Message: fmt.Sprintf("查询扫码状态失败（HTTP %d）", resp.StatusCode),
		}
	}
	data := directAsMap(body["data"])
	if data == nil {
		data = map[string]any{}
	}
	errorText := directFirstCode(data, "error_code")
	if errorText == "" {
		errorText = directFirstCode(body, "code")
	}
	description := directFirstField(data, "description", "desc")
	if description == "" {
		description = directFirstField(body, "msg", "message")
	}
	if code, hasCode := directCodeInt(errorText); hasCode && code != 0 {
		reason := description
		if reason != "" && !strings.Contains(reason, errorText) {
			statusText := directFirstField(data, "status")
			if statusText != "" {
				reason = fmt.Sprintf("%s（错误码 %d，status=%s）", reason, code, statusText)
			} else {
				reason = fmt.Sprintf("%s（错误码 %d）", reason, code)
			}
		} else if reason == "" {
			reason = fmt.Sprintf("扫码登录失败（错误码 %d）", code)
		}
		if directQRExpiredPattern.MatchString(description) {
			session.Status = "expired"
			return directLoginPollResult{Status: "expired", Message: directQRExpiredMsg, ErrorCode: code, Description: description}
		}
		if directQRCancelPattern.MatchString(description) {
			session.Status = "cancelled"
			return directLoginPollResult{Status: "cancelled", Message: "已取消登录", ErrorCode: code, Description: description}
		}
		if code == 2046 {
			if verification := buildDirectVerification(data); verification != nil {
				session.Verification = verification
				session.Status = "verification_required"
				hint := description
				if hint == "" {
					hint = verification.CopyText
				}
				if hint == "" {
					hint = directLoginVerificationPrompt
				}
				return directLoginPollResult{
					Status:       "verification_required",
					Message:      hint,
					ErrorCode:    code,
					Description:  description,
					Verification: verification,
				}
			}
		}
		session.Status = "error"
		return directLoginPollResult{Status: "error", Message: reason, ErrorCode: code, Description: description}
	}
	qrStatus := directString(data["status"])
	switch qrStatus {
	case "new":
		session.Status = "waiting_scan"
		return directLoginPollResult{Status: "waiting_scan", Message: directWaitingScanMessage}
	case "scanned":
		session.Status = "scanned"
		return directLoginPollResult{Status: "scanned", Message: directLoginConfirmPrompt}
	case "expired":
		session.Status = "expired"
		return directLoginPollResult{Status: "expired", Message: directQRExpiredMsg}
	case "confirmed":
		directAbsorbResponseCookies(session.Jar, resp)
		redirectURL := directString(data["redirect_url"])
		if redirectURL != "" {
			target := redirectURL
			if base, errBase := url.Parse(c.siteBase() + "/chat/"); errBase == nil {
				if ref, errRef := url.Parse(redirectURL); errRef == nil {
					target = base.ResolveReference(ref).String()
				}
			}
			_ = c.followDirectLoginRedirects(ctx, session.Jar, target, session.CSRF)
		}
		cookie := session.Jar.String()
		if !directCookieHasSessionID(cookie) {
			session.Status = "error"
			return directLoginPollResult{Status: "error", Message: "登录已确认，但没有拿到 sessionid Cookie，请重试"}
		}
		session.Cookie = cookie
		session.Status = "confirmed"
		return directLoginPollResult{Status: "confirmed", Message: directLoginSuccessLabel}
	default:
		if msg := description; msg != "" {
			return directLoginPollResult{Status: session.Status, Message: msg}
		}
		return directLoginPollResult{Status: session.Status, Message: directWaitingScanMessage}
	}
}

// pollDirectLogin 执行一次扫码状态轮询。
// [参数] ctx: 上下文；session: 登录会话。
// [返回] 轮询结果与请求错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，扫码轮询入口。
func (c *directClient) pollDirectLogin(ctx context.Context, session *directLoginSession) directLoginPollResult {
	if session == nil {
		return directLoginPollResult{Status: "error", Message: directLoginSessionEmptyMsg}
	}
	if c.directNow().After(session.ExpiresAt) {
		session.Status = "expired"
		return directLoginPollResult{Status: "expired", Message: directQRExpiredMsg}
	}
	call := c.requestDirectCheckQR(session, false)
	resp, text, errCall := c.performDirectPassportCall(ctx, call)
	if errCall != nil {
		return directLoginPollResult{Status: session.Status, Message: "查询扫码状态失败：" + errCall.Error()}
	}
	return c.handleDirectPollResponse(ctx, session, resp, text)
}

// followDirectLoginRedirects 跟随登录回调跳转并收集 Set-Cookie。
// [参数] ctx: 上下文；jar: Cookie 罐；startURL: 起始回调地址；csrf: CSRF 值。
// [返回] 跟随过程的错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录确认后的 Cookie 采集。
func (c *directClient) followDirectLoginRedirects(ctx context.Context, jar *directCookieJar, startURL, csrf string) error {
	current := startURL
	client := c.noRedirectHTTP()
	for hop := 0; hop < 10; hop++ {
		req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, current, nil)
		if errReq != nil {
			return fmt.Errorf("构造登录回调请求失败：%w", errReq)
		}
		req.Header.Set("Accept", "*/*")
		req.Header.Set("User-Agent", directCLIUserAgentLogin)
		req.Header.Set("Referer", c.siteBase()+"/")
		if cookie := jar.String(); cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if csrf != "" {
			req.Header.Set("x-tt-passport-csrf-token", csrf)
		}
		resp, errDo := client.Do(req)
		if errDo != nil {
			return fmt.Errorf("跟随登录回调失败：%w", errDo)
		}
		directAbsorbResponseCookies(jar, resp)
		location := strings.TrimSpace(resp.Header.Get("Location"))
		status := resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if status >= 300 && status < 400 && location != "" {
			if base, errBase := url.Parse(current); errBase == nil {
				if ref, errRef := url.Parse(location); errRef == nil {
					current = base.ResolveReference(ref).String()
					continue
				}
			}
		}
		break
	}
	return nil
}

// ensureDirectPassportSuccess 校验 passport POST 响应是否成功。
// [参数] action: 操作名；body: 响应对象。
// [返回] data 对象与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，验证码发送与校验响应检查。
func ensureDirectPassportSuccess(action string, body map[string]any) (map[string]any, error) {
	if body == nil {
		return nil, fmt.Errorf("%s失败：接口返回了非 JSON 内容", action)
	}
	data := directAsMap(body["data"])
	if data == nil {
		data = body
	}
	codeText := directFirstCode(data, "error_code")
	if codeText == "" {
		codeText = directFirstCode(body, "error_code")
	}
	if codeText == "" {
		codeText = directFirstCode(body, "code")
	}
	code, hasCode := directCodeInt(codeText)
	message := directFirstField(body, "message", "msg")
	description := directFirstField(data, "description", "desc")
	if description == "" {
		description = directFirstField(body, "description", "msg", "message")
	}
	failed := (hasCode && code != 0) || (message != "" && message != "success" && message != "ok")
	if failed {
		detail := description
		if detail == "" {
			detail = message
		}
		if detail == "" {
			detail = "服务端返回错误"
		}
		if hasCode && code != 0 {
			return nil, fmt.Errorf("%s失败：%s（错误码 %d）", action, detail, code)
		}
		return nil, fmt.Errorf("%s失败：%s", action, detail)
	}
	return data, nil
}

// postDirectPassport 发送 passport 表单请求并解析响应。
// [参数] ctx: 上下文；session: 登录会话；path: 请求路径；data: 表单数据。
// [返回] 响应 HTTP 状态、响应对象与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，MFA 短信接口请求辅助。
func (c *directClient) postDirectPassport(ctx context.Context, session *directLoginSession, path string, data map[string]string) (int, map[string]any, error) {
	call := c.buildDirectPassportCall(http.MethodPost, path, session.Device, "", "", session.CSRF, "application/x-www-form-urlencoded", data)
	resp, text, errCall := c.performDirectPassportCall(ctx, call)
	if errCall != nil {
		return 0, nil, errCall
	}
	body, okBody := decodeDirectJSONMap([]byte(text))
	if !okBody {
		return resp.StatusCode, nil, fmt.Errorf("接口返回了非 JSON 内容（HTTP %d）", resp.StatusCode)
	}
	return resp.StatusCode, body, nil
}

// sendDirectLoginCode 向绑定手机号发送二次验证短信验证码。
// [参数] ctx: 上下文；session: 登录会话。
// [返回] 发送结果手机号与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，2046 二次验证短信发送。
func (c *directClient) sendDirectLoginCode(ctx context.Context, session *directLoginSession) (string, error) {
	if session == nil {
		return "", fmt.Errorf(directLoginSessionEmptyMsg)
	}
	if c.directNow().After(session.ExpiresAt) {
		session.Status = "expired"
		return "", fmt.Errorf(directLoginSessionExpiredMsg)
	}
	if session.Status != "verification_required" || session.Verification == nil || session.Verification.SMS == nil {
		return "", fmt.Errorf(directMFANotRequiredMsg)
	}
	verification := session.Verification
	data := map[string]string{
		"mix_mode":       "1",
		"type":           directSaixEncode(strconv.Itoa(verification.SMS.ActType)),
		"encrypt_uid":    verification.EncryptUID,
		"is6Digits":      "1",
		"fixed_mix_mode": "1",
	}
	_, body, errPost := c.postDirectPassport(ctx, session, "/passport/web/send_code/", data)
	if errPost != nil {
		return "", errPost
	}
	result, errEnsure := ensureDirectPassportSuccess("发送验证码", body)
	if errEnsure != nil {
		return "", errEnsure
	}
	verification.MobileTicket = directString(result["mobile_ticket"])
	return verification.SMS.Mobile, nil
}

// verifyDirectLoginCode 校验短信验证码并重新查询登录状态。
// [参数] ctx: 上下文；session: 登录会话；code: 用户输入的验证码。
// [返回] 校验后的轮询结果与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，2046 二次验证完成流程。
func (c *directClient) verifyDirectLoginCode(ctx context.Context, session *directLoginSession, code string) (directLoginPollResult, error) {
	if session == nil {
		return directLoginPollResult{Status: "error", Message: directLoginSessionEmptyMsg}, fmt.Errorf(directLoginSessionEmptyMsg)
	}
	if c.directNow().After(session.ExpiresAt) {
		session.Status = "expired"
		return directLoginPollResult{Status: "expired", Message: directLoginSessionExpiredMsg}, fmt.Errorf(directLoginSessionExpiredMsg)
	}
	if session.Status != "verification_required" || session.Verification == nil || session.Verification.SMS == nil {
		return directLoginPollResult{Status: session.Status, Message: directMFANotRequiredMsg}, fmt.Errorf(directMFANotRequiredMsg)
	}
	verification := session.Verification
	verifyCode := strings.Join(strings.Fields(code), "")
	if !directLoginCodePattern.MatchString(verifyCode) {
		return directLoginPollResult{Status: "verification_required", Message: directInvalidCodeMsg}, fmt.Errorf(directInvalidCodeMsg)
	}
	data := map[string]string{
		"code":           directSaixEncode(verifyCode),
		"type":           directSaixEncode(strconv.Itoa(verification.SMS.ActType)),
		"encrypt_uid":    verification.EncryptUID,
		"mix_mode":       "1",
		"fixed_mix_mode": "1",
	}
	_, body, errPost := c.postDirectPassport(ctx, session, "/passport/web/validate_code/", data)
	if errPost != nil {
		return directLoginPollResult{Status: "verification_required", Message: "校验验证码失败：" + errPost.Error()}, errPost
	}
	validateData, errEnsure := ensureDirectPassportSuccess("校验验证码", body)
	if errEnsure != nil {
		return directLoginPollResult{Status: "verification_required", Message: errEnsure.Error()}, errEnsure
	}
	verification.VerifyTicket = directFirstField(validateData, "ticket", "verify_ticket")
	call := c.requestDirectCheckQR(session, true)
	resp, text, errCall := c.performDirectPassportCall(ctx, call)
	if errCall != nil {
		return directLoginPollResult{Status: "verification_required", Message: "验证码校验成功，但查询登录状态失败：" + errCall.Error()}, nil
	}
	return c.handleDirectPollResponse(ctx, session, resp, text), nil
}

// directAuthIDForIdentity 按账号身份生成稳定的账号标识。
//
// sec_user_id 优先并沿用旧版网页账号的哈希口径，使同一豆包账号重新扫码登录时
// 能更新原有账号文件而不是产生重复账号；没有 sec_user_id 时退回 sessionid 哈希。
// [参数] secUserID: 账号 sec_user_id；cookie: 登录 Cookie。
// [返回] 形如 doubao-<hash8> 的账号标识；无法生成时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，账号标识派生与旧账号兼容。
func directAuthIDForIdentity(secUserID, cookie string) string {
	key := strings.TrimSpace(secUserID)
	if key != "" {
		digest := sha256.Sum256([]byte(key))
		return doubaoAuthFilePrefix + hex.EncodeToString(digest[:8])
	}
	sessionID := directCookieValue(cookie, "sessionid")
	if sessionID == "" {
		return ""
	}
	digest := sha256.Sum256([]byte("doubao-direct-session:" + sessionID))
	return doubaoAuthFilePrefix + hex.EncodeToString(digest[:8])
}

// directDeviceForAccount 从账号读取设备参数；旧账号缺失时按 Cookie 稳定派生。
// [参数] sa: 账号结构。
// [返回] 可直接用于请求 query 的设备参数。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容旧 Cookie 账号设备字段。
func directDeviceForAccount(sa *StoredAuth) directDevice {
	if sa == nil {
		device := directNewDevice()
		return device
	}
	deviceID := strings.TrimSpace(sa.DeviceID)
	if deviceID == "" {
		sum := sha256.Sum256([]byte(directNormalizeCookie(sa.CookieHeader) + sa.AuthID))
		var b strings.Builder
		b.WriteString("73")
		for _, item := range sum[:16] {
			b.WriteByte(byte('0' + int(item%10)))
		}
		deviceID = b.String()
	}
	webID := strings.TrimSpace(sa.WebID)
	if webID == "" {
		webID = deviceID
	}
	fp := strings.TrimSpace(sa.FP)
	if fp == "" {
		fp = "verify_" + deviceID
	}
	iid := strings.TrimSpace(sa.IID)
	if iid == "" {
		iid = deviceID
	}
	return directDevice{DeviceID: deviceID, WebID: webID, FP: fp, IID: iid}
}

// probeDirectAccountInfo 尽力通过 passport 账号信息接口补充用户身份。
//
// 该接口只用于账号标识与面板展示，失败不影响扫码登录结果；Cookie 不写入日志。
// [参数] ctx: 上下文；cookie: 登录 Cookie。
// [返回] 账号信息；接口不可用或身份缺失时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，登录后补充用户身份与旧账号标识对齐。
func (c *directClient) probeDirectAccountInfo(ctx context.Context, cookie string) *directAccountInfo {
	cookie = directNormalizeCookie(cookie)
	if cookie == "" {
		return nil
	}
	query := url.Values{}
	query.Set("pc_version", directCLIPCVersion)
	query.Set("version_code", directVersionCode)
	query.Set("language", "zh")
	query.Set("device_platform", "web")
	query.Set("aid", directCLIAID)
	query.Set("real_aid", directCLIAID)
	query.Set("pkg_type", "release_version")
	query.Set("use-olympus-account", "1")
	query.Set("region", "CN")
	query.Set("sys_region", "CN")
	query.Set("account_sdk_source", "web")
	query.Set("sdk_version", "2.2.11-doubao.0")
	query.Set("doubao_from", "inject_html")
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, c.passportBase()+"/passport/account/info/v2/?"+query.Encode(), nil)
	if errReq != nil {
		return nil
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", directCLIUserAgentLogin)
	req.Header.Set("Referer", c.siteBase()+"/")
	resp, errDo := c.httpClientOrDefault().Do(req)
	if errDo != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if errRead != nil {
		return nil
	}
	body, okBody := decodeDirectJSONMap(raw)
	if !okBody {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(directString(body["message"])), "success") {
		return nil
	}
	data := directAsMap(body["data"])
	if data == nil {
		return nil
	}
	secUserID := strings.TrimSpace(directString(data["sec_user_id"]))
	if secUserID == "" {
		return nil
	}
	info := &directAccountInfo{
		SecUserID:  secUserID,
		ScreenName: strings.TrimSpace(directString(data["screen_name"])),
		Mobile:     strings.TrimSpace(directString(data["mobile"])),
	}
	if userID, ok := directCodeInt(data["user_id"]); ok {
		info.UserID = userID
	}
	return info
}

// httpClientOrDefault 返回可用的 HTTP 客户端。
// [参数] 无。
// [返回] 注入的客户端或默认客户端。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，客户端空值保护。
func (c *directClient) httpClientOrDefault() *http.Client {
	if c != nil && c.httpClient != nil {
		return c.httpClient
	}
	return directClientFactory().httpClient
}
