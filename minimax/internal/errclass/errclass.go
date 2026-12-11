// Package errclass implements FR-009 error classification and the
// resolved §7 retry semantics (07-open-questions.md).
package errclass

import (
	"regexp"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// Class is a stable error-category identifier (FR-009) used as the
// envelope error Code.
type Class string

const (
	ClassAuth         Class = "auth_failure"
	ClassInvalidModel Class = "invalid_model"
	ClassUnsupported  Class = "unsupported_protocol_or_parameter"
	ClassRateLimit    Class = "rate_limit"
	ClassQuota        Class = "quota_exhaustion"
	ClassBilling      Class = "billing"
	ClassUpstream     Class = "upstream_server_failure"
	ClassNetwork      Class = "timeout_or_network_failure"
	ClassTranslation  Class = "translation_failure"
)

// Error describes classified request errors and retryability for CPA execution.
type Error struct {
	Class      Class
	Message    string
	StatusCode int
	Retryable  bool
}

func (e *Error) Error() string {
	return string(e.Class) + ": " + e.Message
}

// FromStatus classifies an upstream HTTP status per resolved §7.
// Network/timeout failures (no status) use FromNetwork instead. A redacted
// message containing "quota" (case-insensitive) upgrades 429/402/403 to
// ClassQuota — a bounded heuristic given no documented upstream quota
// taxonomy.
func FromStatus(status int, message string) *Error {
	msg := Redact(message)
	lowerMsg := strings.ToLower(msg)
	quota := strings.Contains(lowerMsg, "quota")
	quotaClass := func(base Class) Class {
		if quota {
			return ClassQuota
		}
		return base
	}
	switch status {
	case 401:
		return &Error{Class: ClassAuth, Message: msg, StatusCode: status, Retryable: true}
	case 403:
		return &Error{Class: quotaClass(ClassAuth), Message: msg, StatusCode: status, Retryable: true}
	case 402:
		return &Error{Class: quotaClass(ClassBilling), Message: msg, StatusCode: status, Retryable: true}
	case 404:
		return &Error{Class: ClassInvalidModel, Message: msg, StatusCode: status}
	case 429:
		return &Error{Class: quotaClass(ClassRateLimit), Message: msg, StatusCode: status, Retryable: true}
	}
	if status >= 500 {
		return &Error{Class: ClassUpstream, Message: msg, StatusCode: status, Retryable: true}
	}
	return &Error{Class: ClassUnsupported, Message: msg, StatusCode: status}
}

// FromNetwork classifies a PRE-first-byte network/timeout failure; always
// retryable (§7). Failures observed after the first upstream byte must use
// PostFirstByteNetwork instead.
func FromNetwork(err error) *Error {
	msg := ""
	if err != nil {
		msg = Redact(err.Error())
	}
	return &Error{Class: ClassNetwork, Message: msg, Retryable: true}
}

// PostFirstByteNetwork classifies a network/timeout failure seen AFTER the
// first upstream byte was received: part of the response may already be
// delivered downstream, so a retry would risk duplicate delivery of a half
// stream — never retryable (§7).
func PostFirstByteNetwork(msg string) *Error {
	return &Error{Class: ClassNetwork, Message: Redact(msg), Retryable: false}
}

// Translation reports an FR-005/FR-006 translation failure; never retryable.
func Translation(msg string) *Error {
	return &Error{Class: ClassTranslation, Message: Redact(msg)}
}

// UpstreamFallback builds a ClassUpstream error for the adapter fallback
// sites (chunk/failure errors) that have no upstream status code. Resolved
// §7 makes upstream server failures retryable; the message is redacted at
// construction.
func UpstreamFallback(msg string) *Error {
	return &Error{Class: ClassUpstream, Message: Redact(msg), Retryable: true}
}

// terminalStateMarkers are the phrases apix uses when an upstream exchange
// ends without its terminal event ("Chat Completions stream ended before a
// terminal state", "Messages stream ended before a terminal state"). Matching
// them is only a narrowing test: the caller still decides the class from the
// stream's own outcome, so a wording change degrades to "no reclassification"
// rather than a wrong verdict.
var terminalStateMarkers = []string{"ended before a terminal state", "before a terminal state"}

// IsMissingTerminal reports whether an error only says the exchange stopped
// before its terminal event, i.e. a truncated stream rather than a protocol
// conversion fault.
//
// [参数] err：待判定的分类错误，允许为 nil。
// [返回] true 表示该错误属于「缺终结态」的断流类错误。
// 最近修改时间：2026-12-12；改动原因：区分短时断流与真实转换错误。
func IsMissingTerminal(err *Error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Message)
	for _, marker := range terminalStateMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// RetryableUpstreamStatus is the status code every transient, "try another
// credential" failure carries to CPA: 503 does not cool the credential down
// for long, while an absent status falls into CPA's default branch and parks
// it. Both paths below reuse it so one decision covers every transient class.
const RetryableUpstreamStatus = 503

// UpstreamOverload classifies a transient upstream short-fall that never
// returned an error status: the upstream accepted the request (HTTP 200) but
// ended the exchange before its terminal event, or otherwise answered with
// nothing the client can consume.
//
// [参数] msg：已脱敏的错误描述，只保留可读原因，不含上游原文回显。
// [返回] 归类为上游可重试的错误，StatusCode 固定 503，供 CPA 换号重试
//        而不是把账号冷却掉。
// 最近修改时间：2026-12-12；改动原因：上游限流/短时断流被放大成全 provider
// 不可用（8 次请求连锁冷却 4 个账号），需要与账号故障分开归类。
func UpstreamOverload(msg string) *Error {
	return &Error{Class: ClassUpstream, Message: Redact(msg), StatusCode: RetryableUpstreamStatus, Retryable: true}
}

// StreamTerminatedUpstream classifies a stream that the upstream closed
// before reaching its terminal event, decided WITHOUT matching apix wording.
//
// endsShort reports that the upstream closed inside the opening window, so
// even an error that looks like a credential fault is a transient overload
// signal rather than a verdict on the account; emitted reports whether any
// event already reached the client, which keeps a half-delivered stream from
// being retried (§7). An error without a status is always re-declared
// retryable: a 200 that carried no usable body says nothing about the
// credential, and leaving the 0 status in place parks the account.
//
// [参数] err：终结阶段产生的分类错误，可能来自转换器或上游读取。
// [参数] endsShort：本次流是否在上游开流窗口内被上游关掉。
// [参数] emitted：是否已有事件成功发往客户端。
// [返回] 重新归类后的错误；保留原 Class 与 Message，只纠正状态码与可重试语义。
// 最近修改时间：2026-12-12；改动原因：同 UpstreamOverload。
func StreamTerminatedUpstream(err *Error, endsShort, emitted bool) *Error {
	if err == nil {
		return UpstreamOverload("upstream stream ended before completion")
	}
	kept := *err
	if endsShort && !emitted {
		return UpstreamOverload(kept.Message)
	}
	if kept.StatusCode != 0 {
		return &kept
	}
	kept.StatusCode = RetryableUpstreamStatus
	kept.Retryable = true
	return &kept
}

// ToEnvelopeError converts to the shared SDK wire type with a redacted
// message. Re-redacting at the envelope edge is INTENTIONAL defense-in-depth:
// constructors already redact (so non-envelope consumers — logs, executor
// fail paths reading .Message directly) are safe, and Redact is idempotent.
func ToEnvelopeError(e *Error) pluginabi.Error {
	status := e.StatusCode
	if status == 0 {
		switch e.Class {
		case ClassUnsupported, ClassTranslation:
			status = 400
		}
	}
	return pluginabi.Error{
		Code:       string(e.Class),
		Message:    Redact(e.Message),
		Retryable:  e.Retryable,
		HTTPStatus: status,
	}
}

// bearerRe matches a bearer token (case-insensitive scheme, optional
// space/tab separator, token terminated by whitespace, comma, or quote).
// The separator is optional so a bare "bearer" word is redacted exactly as
// the previous hand-rolled scanner did. Redact is idempotent — applying it
// twice yields the same output — which is what makes edge re-redaction safe.
var bearerRe = regexp.MustCompile(`(?i)bearer[ \t]*[^\s,"]*`)

// apiKeyRe finds x-api-key header echoes (Messages-route auth, FR-007):
// case-insensitive name, then a run of quote/colon/equals/space separators,
// then the value run. The value class spans hex/base62 plus the base64
// alphabet ("+", "/", "="), matching bearerRe/queryKeyRe sibling classes.
// The candidate is only replaced when the value looks
// like a key (contains a digit) so ordinary prose after the header name —
// "x-api-key authentication failed" — passes untouched; every real key
// alphabet (hex, base64, base62) carries digits. Idempotent: "[redacted]"
// starts with '[' which is outside the value class, so it never re-matches.
var apiKeyRe = regexp.MustCompile(`(?i)x-api-key["':= ]*[A-Za-z0-9_\-.+/=]+`)

func redactAPIKey(match string) string {
	value := strings.TrimLeft(match[len("x-api-key"):], "\"':= ")
	hasDigit := false
	for _, r := range value {
		if r >= '0' && r <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit || len(value) < 8 {
		return match
	}
	return match[:len(match)-len(value)] + "[redacted]"
}

// queryKeyRe redacts secrets carried in URL query strings (FR-011): transport
// failures conventionally echo the full URL, so base-url/catalog-url keys
// passed as ?api_key=… / ?token=… must not survive into envelopes or logs.
// The value run stops at whitespace, '&', and quotes so consecutive params
// survive; the replacement keeps the parameter name. Idempotent: the
// redacted value "[redacted]" still matches the value class, so re-running
// yields the same text.
var queryKeyRe = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|key|access[_-]?token|token)=)[^\s&"']+`)

// Redact strips bearer tokens, x-api-key echoes, and query-string key
// parameters from a message so keys never reach logs or clients.
func Redact(msg string) string {
	msg = bearerRe.ReplaceAllString(msg, "Bearer [redacted]")
	msg = apiKeyRe.ReplaceAllStringFunc(msg, redactAPIKey)
	return queryKeyRe.ReplaceAllString(msg, "${1}[redacted]")
}
