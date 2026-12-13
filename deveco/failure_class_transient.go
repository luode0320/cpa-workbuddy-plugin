package main

import (
	"errors"
	"net"
	"strings"
)

// 上游瞬时故障的判定结果。
const (
	// failureClassTransient 表示上游瞬时故障：网关 5xx、连接层超时、
	// 上游主动切断连接。
	//
	// 这类失败既不是凭据问题也不是模型不可用，而是上游当时扛不住：
	// 生产实测华为网关在慢请求上会于 61 秒起返回 502（HTML 错误页），
	// 同一账号随后重试仍可能成功。不把它归入模型级，就会出现
	// 「同一个号同一个模型被反复打、每次都等满一轮超时」的放大。
	failureClassTransient = "transient"
)

// 上游瞬时故障的响应体特征。
//
// 502 的正文是 nginx 生成的 HTML 错误页，不含任何业务语义关键词，
// 因此必须按状态码判定，不能靠关键词匹配。
var transientBodyKeywords = []string{
	"502 bad gateway",
	"503 service unavailable",
	"504 gateway timeout",
	"bad gateway",
	"gateway timeout",
	"service unavailable",
}

// 网络层瞬时故障的错误特征。
//
// net/http 的超时与连接复位错误都带这些词，判定它们为瞬时故障，
// 让同账号同模型短暂歇脚而不是立刻再打一轮。
var transientErrorKeywords = []string{
	"timeout awaiting response headers",
	"tls handshake timeout",
	"use of closed network connection",
	"connection reset by peer",
	"connection reset",
	"connection refused",
	"unexpected eof",
	"broken pipe",
	"i/o timeout",
	"context deadline exceeded",
}

// isTransientStatusCode 判断状态码是否属于上游瞬时故障。
//
// 5xx 一律视为瞬时：上游网关在慢请求、超时、连接耗尽时都会走 5xx，
// 这类状态不指向凭据或模型，不该把账号或模型判死。
// 429 单独处理：限流是账号级信号，交由 classifyMessage 继续判定。
//
// [参数] status HTTP 状态码。
// [返回] bool：是否属于瞬时故障。
// 最近修改时间：2026-12-14 02:20:00；改动原因：新增，修复 502 不进冷却。
func isTransientStatusCode(status int) bool {
	return status >= 500 && status <= 599
}

// isTransientMessage 判断错误文本是否属于上游瞬时故障。
//
// [参数] message 响应体或错误文本。
// [返回] bool：是否属于瞬时故障。
// 最近修改时间：2026-12-14 02:20:00；改动原因：新增，修复超时类失败不进冷却。
func isTransientMessage(message string) bool {
	lowered := strings.ToLower(strings.TrimSpace(message))
	if lowered == "" {
		return false
	}
	if containsAny(lowered, transientBodyKeywords) {
		return true
	}
	return containsAny(lowered, transientErrorKeywords)
}

// isTransientNetworkError 判断错误是否来自连接层瞬时故障。
//
// [参数] err 上游返回的错误。
// [返回] bool：是否属于瞬时故障。
// 最近修改时间：2026-12-14 02:20:00；改动原因：新增，修复网络抖动不进冷却。
func isTransientNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return isTransientMessage(err.Error())
}
