// client.go 提供上游 HTTP 客户端构造、基础地址与 JSON 响应读取辅助。
package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"time"
)

const (
	// upstreamTimeout 是上游请求默认超时时间（取自 EXT-01 的 120 秒上游超时描述）。
	upstreamTimeout = 120 * time.Second
	// upstreamMaxBodyBytes 是单次响应体读取上限，避免异常大包占满内存。
	upstreamMaxBodyBytes = 8 << 20
	// upstreamDialTimeout 是建立 TCP 连接的超时。
	upstreamDialTimeout = 10 * time.Second
	// upstreamKeepAlive 是 TCP 保活间隔。
	upstreamKeepAlive = 30 * time.Second
	// upstreamTLSHandshakeTimeout 是 TLS 握手超时。
	upstreamTLSHandshakeTimeout = 10 * time.Second
	// upstreamIdleConnTimeout 是空闲连接保留时间。
	upstreamIdleConnTimeout = 90 * time.Second
	// upstreamExpectContinueTimeout 是 Expect: 100-continue 的等待超时。
	upstreamExpectContinueTimeout = 1 * time.Second
	// upstreamMaxIdleConns 是连接池空闲连接上限。
	upstreamMaxIdleConns = 32
)

// upstreamBaseURL 是上游站点基础地址，变量形式便于测试注入本地服务。
var upstreamBaseURL = "https://xiaohuanxiong.com"

// newUpstreamClient 构造带上游超时与连接池参数的 HTTP 客户端。
// [参数] timeout：请求总超时，不大于 0 时使用 upstreamTimeout。
// [返回] *http.Client：可复用的客户端实例。
// 最近修改时间：2026-12-21；改动原因：TASK-02 建立上游 HTTP 客户端与 120 秒超时常量。
func newUpstreamClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = upstreamTimeout
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   upstreamDialTimeout,
			KeepAlive: upstreamKeepAlive,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          upstreamMaxIdleConns,
		IdleConnTimeout:       upstreamIdleConnTimeout,
		TLSHandshakeTimeout:   upstreamTLSHandshakeTimeout,
		ExpectContinueTimeout: upstreamExpectContinueTimeout,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

// doUpstreamJSON 发送上游请求并读取有限长度的响应体，返回状态码与响应体。
// [参数] ctx：请求上下文；client：HTTP 客户端，为空时新建默认客户端；req：已构造的请求。
// [返回] int：HTTP 状态码；[]byte：响应体；error：发送或读取失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供上游 JSON 响应读取辅助。
func doUpstreamJSON(ctx context.Context, client *http.Client, req *http.Request) (int, []byte, error) {
	if client == nil {
		client = newUpstreamClient(upstreamTimeout)
	}
	if ctx != nil && req != nil {
		req = req.WithContext(ctx)
	}
	if req == nil {
		return 0, nil, http.ErrNotSupported
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, upstreamMaxBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
