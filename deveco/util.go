package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// defaultUserAgent 是出站 UA 形态。阶段一实测华为网关按浏览器 UA 放行。
const defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// sha256Hex 返回字符串的 sha256 十六进制摘要。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// fingerprint 返回凭据指纹（sha256 前 12 位）。
// 日志与错误信息只允许出现指纹，绝不出现凭据原值。
func fingerprint(secret string) string {
	if secret == "" {
		return "<empty>"
	}
	return sha256Hex(secret)[:12]
}

// truncate 截断长文本，避免把整段上游正文塞进日志。
func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[:n]
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// isEmptyValue 判定 JSON 值是否为空值。
func isEmptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// urlQueryEscape 按百分号编码转义 URL 查询串中的特殊字符。
func urlQueryEscape(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var out []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' || c == ':':
			out = append(out, c)
		default:
			out = append(out, '%', hexDigits[c>>4], hexDigits[c&0x0f])
		}
	}
	return string(out)
}

// htmlEscape 转义 HTML 特殊字符，供回调提示页使用。
func htmlEscape(s string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return replacer.Replace(s)
}
