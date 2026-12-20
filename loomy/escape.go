package main

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// escapeNonASCII 把正文里的非 ASCII 字符改写为 \uXXXX 转义。
//
// Loomy 网关对原始多字节字符的 JSON 正文会返回 400「请求参数错误」；
// 非 ASCII 字节在合法 JSON 里只可能出现在字符串内部，因此整体转义是安全的。
//
// [参数] in 原始 JSON 字节。
// [返回] []byte 转义后的 JSON 字节；纯 ASCII 时原样返回。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 请求体非 ASCII 转义。
func escapeNonASCII(in []byte) []byte {
	ascii := true
	for _, b := range in {
		if b >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return in
	}
	var out bytes.Buffer
	out.Grow(len(in) * 2)
	for i := 0; i < len(in); {
		if in[i] < 0x80 {
			out.WriteByte(in[i])
			i++
			continue
		}
		r, size := utf8.DecodeRune(in[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			out.WriteString(`\ufffd`)
			continue
		}
		if r > 0xFFFF {
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", hi, lo)
		} else {
			fmt.Fprintf(&out, "\\u%04x", r)
		}
	}
	return out.Bytes()
}

// errorTextForClient 把上游错误正文清洗成可安全下发的短文本。
//
// 上游可能把整段 HTML 或超长堆栈塞进错误体，这里截断并去掉换行，
// 避免把大段内容带进宿主日志与客户端响应。
//
// [参数] raw 上游错误原始字节。
// [返回] string 清洗后的错误文本。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 错误文案清洗。
func errorTextForClient(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "\n", " ")
	if code, desc := appErr(raw); code != "" {
		if desc != "" {
			text = code + " " + desc
		} else {
			text = code
		}
	}
	return truncate(text, 300)
}

// upstreamHTTPError 把上游 HTTP 失败包装成宿主错误回包。
//
// [参数] status 上游状态码；msg 上游错误体。
// [返回] []byte 错误回包字节。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 上游 HTTP 错误回包。
func upstreamHTTPError(status int, msg []byte) []byte {
	return errorEnvelope("upstream_error", errorTextForClient(msg), status)
}

// contentType 取响应的内容类型，缺省按 JSON 处理。
//
// [参数] resp 上游响应。
// [返回] string 内容类型。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 响应内容类型读取。
func contentType(resp *http.Response) string {
	if resp == nil {
		return "application/json"
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return "application/json"
}
