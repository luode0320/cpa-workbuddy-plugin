package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
)

// publicOrigin 记录最近一次管理请求观测到的外部访问域名。
var (
	publicOriginMu sync.RWMutex
	publicOrigin   string
)

// rememberPublicOrigin 从请求头记录用户实际访问的 origin。
//
// 只有公网地址才记录：回环地址是容器内自测与健康检查来源，
// 记录下来会让宿主弹窗返回用户打不开的地址。
//
// [参数] h 请求头。
// [返回] 无。
// 最近修改时间：2026-12-13 14:20:00；改动原因：新增，为宿主弹窗拼可点击的绝对地址。
func rememberPublicOrigin(h http.Header) {
	if h == nil {
		return
	}
	host := firstHeaderValue(h.Get("X-Forwarded-Host"))
	if host == "" {
		host = firstHeaderValue(h.Get("Host"))
	}
	if host == "" || isLoopbackHost(host) {
		return
	}
	scheme := firstHeaderValue(h.Get("X-Forwarded-Proto"))
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}
	publicOriginMu.Lock()
	publicOrigin = scheme + "://" + host
	publicOriginMu.Unlock()
}

// currentPublicOrigin 返回观测到的外部 origin，未观测到时为空串。
//
// [参数] 无。
// [返回] string origin。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增绝对地址生成。
func currentPublicOrigin() string {
	publicOriginMu.RLock()
	defer publicOriginMu.RUnlock()
	return publicOrigin
}

// isLoopbackHost 判断主机名是否为回环或通配地址。
//
// [参数] host 可能带端口的主机名。
// [返回] bool 是否回环地址。
// 最近修改时间：2026-12-13 14:20:00；改动原因：扩展到整个 127.0.0.0/8 网段，
// 防止同网段的其它本机地址被当成用户可访问入口。
func isLoopbackHost(host string) bool {
	name := host
	// IPv6 字面量（如 ::1 或 [::1]:8080）只在带方括号时才切端口，
	// 否则 LastIndex(':') 会把 ::1 本身截断。
	if strings.HasPrefix(name, "[") {
		if idx := strings.Index(name, "]"); idx > 0 {
			name = name[1:idx]
		}
	} else if idx := strings.LastIndex(name, ":"); idx > 0 && strings.Count(name, ":") == 1 {
		name = name[:idx]
	}
	if name == "localhost" {
		return true
	}
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

// firstHeaderValue 取多级代理头里的第一个值。
//
// [参数] raw 原始头值。
// [返回] string 去空白后的首段。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增，兼容逗号分隔的转发头。
func firstHeaderValue(raw string) string {
	if raw == "" {
		return ""
	}
	if idx := strings.Index(raw, ","); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}
