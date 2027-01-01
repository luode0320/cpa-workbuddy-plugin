package errclass

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// RedactedSnippet bearer-redacts and truncates a payload snippet for error
// messages — never an upstream body echo (FR-011).
func RedactedSnippet(s string) string {
	s = Redact(s)
	if len(s) > 256 {
		cut := 256
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + "..."
	}
	return s
}

// snippetBound bounds redaction work: only the head of an oversized error
// body can reach the 256-char snippet, so every upstream >=400 site
// truncates to this size before scanning (FR-011).
const snippetBound = 4096

// extractErrorMessage attempts to extract a clean, human-readable error
// message from upstream JSON error bodies (e.g. OpenAI or Anthropic format).
func extractErrorMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var probe struct {
		Error    any       `json:"error"`
		Message  string    `json:"message"`
		Detail   string    `json:"detail"`
		BaseResp *baseResp `json:"base_resp"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return ""
	}
	switch v := probe.Error.(type) {
	case string:
		if v != "" {
			return strings.TrimSpace(v)
		}
	case map[string]any:
		if m, ok := v["message"].(string); ok && m != "" {
			return strings.TrimSpace(m)
		}
	}
	if probe.Message != "" {
		return strings.TrimSpace(probe.Message)
	}
	if probe.Detail != "" {
		return strings.TrimSpace(probe.Detail)
	}
	if probe.BaseResp != nil && probe.BaseResp.StatusMsg != "" {
		return fmt.Sprintf("%s (%d)", strings.TrimSpace(probe.BaseResp.StatusMsg), probe.BaseResp.StatusCode)
	}
	return ""
}

// miniMaxFeatureRestrictedMarker 是 MiniMax 账号网关对「账号级临时功能限制」
// 返回的固定文案片段。2027-01-01 本地探测实测：该错误以 HTTP 400 /
// invalid_request_error 返回，生产监控可见同一时段多个 OAuth 账号陆续 400
// 又自行恢复；若按普通 400 不可重试抛给客户端，客户端会持续重试并轮换账号，
// 把单个账号的临时限制放大成成片失败。
const miniMaxFeatureRestrictedMarker = "当前功能被限制"

// UpstreamStatusError classifies an upstream >=400 response body into one
// kernel used by every adapter and the executor: the body is truncated to
// its head, decoded for human-readable error messages if JSON, or fallen
// back to a redacted snippet. A known MiniMax error code decides the class;
// otherwise the HTTP status does via FromStatus.
// One kernel keeps bounding and redaction from diverging across call sites.
func UpstreamStatusError(status int, body []byte) *Error {
	if len(body) > snippetBound {
		body = body[:snippetBound]
	}
	msg := extractErrorMessage(body)
	if msg == "" {
		msg = string(body)
	}
	msg = RedactedSnippet(msg)
	if e, ok := FromMiniMaxCode(MiniMaxCode(body, msg), msg); ok {
		return e
	}
	if status == 400 && strings.Contains(msg, miniMaxFeatureRestrictedMarker) {
		// 账号级临时功能限制不是请求参数错误：按 429 可重试交给宿主冷却该账号
		// 并换号，而不是把 400 直接返回客户端触发反复重试风暴。
		return &Error{Class: ClassRateLimit, Message: msg, StatusCode: 429, Retryable: true}
	}
	if status == 529 {
		// Anthropic-compatible overload; retry on another credential.
		return &Error{Class: ClassUpstream, Message: msg, StatusCode: 503, Retryable: true}
	}
	return FromStatus(status, msg)
}
