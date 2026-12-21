// classify.go 定义上游业务码与错误文案的错误分类规则。
package main

import (
	"net/http"
	"strings"
)

// errClass 是上游失败的归类结果，供执行器决定是否换号与冷却。
type errClass int

const (
	// errClassNone 表示没有可识别的错误。
	errClassNone errClass = iota
	// errClassContentPolicy 表示命中平台内容策略，不换号不冷却。
	errClassContentPolicy
	// errClassInsufficientPoints 表示账号积分不足。
	errClassInsufficientPoints
	// errClassAuth 表示认证失效或账号异常。
	errClassAuth
	// errClassRateLimit 表示触发限流。
	errClassRateLimit
	// errClassUpstream 表示上游服务端异常或未知兜底。
	errClassUpstream
)

// String 返回错误分类的稳定英文名称，便于日志与测试断言。
// [参数] 无。
// [返回] string：分类名称。
// 最近修改时间：2026-12-21；改动原因：TASK-02 新增错误分类枚举与名称。
func (c errClass) String() string {
	switch c {
	case errClassNone:
		return "none"
	case errClassContentPolicy:
		return "content_policy"
	case errClassInsufficientPoints:
		return "insufficient_points"
	case errClassAuth:
		return "auth"
	case errClassRateLimit:
		return "rate_limit"
	case errClassUpstream:
		return "upstream"
	default:
		return "unknown"
	}
}

const (
	// bizCodeInsufficientPoints 是上游积分不足业务码。
	bizCodeInsufficientPoints = 1000007
	// bizCodeContentPolicy 是内容策略拒绝业务码。
	bizCodeContentPolicy = 100041
	// bizCodeContentPolicyAlt 是内容策略拒绝的备用业务码。
	bizCodeContentPolicyAlt = 100042
	// bizCodeTokenExpired 是令牌过期业务码。
	bizCodeTokenExpired = 200003
	// bizCodeTokenExpiredAlt 是令牌过期的备用业务码。
	bizCodeTokenExpiredAlt = 200009
	// bizCodeAccountAbnormal 是账号异常业务码。
	bizCodeAccountAbnormal = 200108
	// bizCodeRefreshConflict 是刷新令牌并发冲突业务码。
	bizCodeRefreshConflict = 200822
	// bizCodeModelRateLimited 是模型限流业务码。
	bizCodeModelRateLimited = 6004
	// bizCodeUpstreamUnknownA 是真号实测业务码，归入上游错误不换号不冷却。
	bizCodeUpstreamUnknownA = 200020
	// bizCodeUpstreamUnknownB 是真号实测业务码，归入上游错误不换号不冷却。
	bizCodeUpstreamUnknownB = 100000
	// bizCodeUpstreamUnknownC 是真号实测业务码，归入上游错误不换号不冷却。
	bizCodeUpstreamUnknownC = 100002
)

// catalogVisibleKey 是模型目录中标识模型可见性的键名。
const catalogVisibleKey = "visible"

const (
	// codeAuthVerifyErrorName 是授权校验失败的文本码。
	codeAuthVerifyErrorName = "authorization_verify_error"
	// codeInsufficientPointsName 是积分不足的文本码。
	codeInsufficientPointsName = "insufficient_points"
	// codeInsufficientQuotaName 是额度不足的文本码。
	codeInsufficientQuotaName = "insufficient_quota"
	// codeArrearageName 是欠费的文本码。
	codeArrearageName = "arrearage"
	// codeRateLimitName 是限流的文本码。
	codeRateLimitName = "rate_limit"
	// codeRateLimitExceededName 是限流超限的文本码。
	codeRateLimitExceededName = "rate_limit_exceeded"
	// codeUserModelRateLimitedName 是用户模型限流的文本码。
	codeUserModelRateLimitedName = "user_model_rate_limited"
	// textBlockedBySecurityPolicy 是内容策略拒绝文案。
	textBlockedBySecurityPolicy = "blocked by security policy"
	// textUnapprovedChannel 是未授权渠道文案。
	textUnapprovedChannel = "unapproved channel"
	// textIllegalAPIInvocation 是非法接口调用文案。
	textIllegalAPIInvocation = "illegal api invocation"
	// textInsufficientPointsZH 是积分不足中文文案。
	textInsufficientPointsZH = "积分不足"
	// textInsufficientBalanceZH 是余额不足中文文案。
	textInsufficientBalanceZH = "余额不足"
)

// containsAny 判断文本是否包含任一子串。
// [参数] text：已转小写的文本；needles：待匹配子串列表。
// [返回] bool：命中任一子串时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供错误文案匹配辅助。
func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// classifyUpstreamError 按固定顺序把 HTTP 状态码、业务码与错误文案映射为错误分类。
// [参数] httpStatus：HTTP 状态码；bizCode：业务码，未知传 0；message：错误文案或文本码。
// [返回] errClass：错误分类结果，顺序为内容策略、积分不足、认证、限流、上游兜底。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现上游错误分类与真号实测业务码归类。
func classifyUpstreamError(httpStatus, bizCode int, message string) errClass {
	text := strings.ToLower(strings.TrimSpace(message))
	if httpStatus <= 0 && bizCode == 0 && text == "" {
		return errClassNone
	}
	// 1. 内容策略优先判定，命中即不换号不冷却。
	if bizCode == bizCodeContentPolicy || bizCode == bizCodeContentPolicyAlt ||
		strings.Contains(text, textBlockedBySecurityPolicy) ||
		strings.Contains(text, textUnapprovedChannel) ||
		strings.Contains(text, textIllegalAPIInvocation) {
		return errClassContentPolicy
	}
	// 2. 积分不足。
	if bizCode == bizCodeInsufficientPoints || containsAny(text,
		codeInsufficientPointsName, codeInsufficientQuotaName, codeArrearageName,
		textInsufficientPointsZH, textInsufficientBalanceZH) {
		return errClassInsufficientPoints
	}
	// 3. 认证失效与账号异常（含刷新冲突与令牌过期业务码）。
	if httpStatus == http.StatusUnauthorized ||
		bizCode == bizCodeTokenExpired || bizCode == bizCodeTokenExpiredAlt ||
		bizCode == bizCodeAccountAbnormal || bizCode == bizCodeRefreshConflict ||
		strings.Contains(text, codeAuthVerifyErrorName) {
		return errClassAuth
	}
	// 4. 限流。
	if httpStatus == http.StatusTooManyRequests || bizCode == bizCodeModelRateLimited || containsAny(text,
		codeRateLimitName, codeRateLimitExceededName, codeUserModelRateLimitedName) {
		return errClassRateLimit
	}
	// 5. 其余（含 5xx、403 与真号实测业务码 200020、100000、100002）归上游错误。
	return errClassUpstream
}
