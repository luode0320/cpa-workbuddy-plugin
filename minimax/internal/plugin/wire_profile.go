package plugin

import (
	"net/url"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 上游账号网关在一次连接级复位里会连带打掉同一条 HTTP/2 连接上的全部并发流。
// 2026-12-13 生产实证：agent.minimaxi.com 的两条 HTTP/2 连接（源端口 36746 与
// 37412）先后被对端 RST，单次各打掉 3 条与 6 条并发 minimax-oauth 流，其中包含
// 跨账号的请求；上游 ALPN 协商结果为 h2，且 2026-12-12 另有一次
// "http2: server sent GOAWAY and closed the connection; LastStreamID=1999"。
//
// 结论：多流连坐来自 HTTP/2 多路复用，不是单个账号或单条请求的问题。把这些请求
// 固定在 HTTP/1.1 上之后，一条连接只承载一条流，对端复位最多影响一次请求，
// 不会再把同一账号池里的其它并发会话一起打断。
//
// 隔离范围只覆盖账号网关（agent.minimaxi.com / agent.minimax.io）：那是本次事故
// 的连接复用方。开放平台的 api.minimax.io 不在范围内，保持宿主默认传输行为，
// 避免给无关链路引入行为变化。
const (
	// oauthGatewayHostCN / oauthGatewayHostGlobal 是账号网关主机名。
	oauthGatewayHostCN     = "agent.minimaxi.com"
	oauthGatewayHostGlobal = "agent.minimax.io"
)

// oauthGatewayHosts 是账号网关主机名集合，用于判断请求是否走账号网关。
var oauthGatewayHosts = map[string]bool{
	oauthGatewayHostCN:     true,
	oauthGatewayHostGlobal: true,
}

// http1WireProfile 是强制 HTTP/1.1 的传输层线格式。
//
// 宿主要求 HTTP/1.1 时会关闭 HTTP/2 协商并禁用连接复用（DisableKeepAlives），
// 因此每条流独占一条 TCP 连接，连接级复位的影响被限制在单次请求内。
var http1WireProfile = &pluginapi.HTTPWireProfile{HTTP1Only: true}

// upstreamWireProfile 返回该上游请求应使用的传输层线格式。
//
// [参数] rawURL：本次请求的完整上游地址。
// [返回] 账号网关请求返回 HTTP/1.1 线格式，其余返回 nil 表示沿用宿主默认。
// 最近修改时间：2026-12-13 23:05:00；改动原因：隔离 HTTP/2 连接级复位，避免并发流连坐。
func upstreamWireProfile(rawURL string) *pluginapi.HTTPWireProfile {
	if isOAuthGatewayURL(rawURL) {
		return http1WireProfile
	}
	return nil
}

// isOAuthGatewayURL 判断请求地址是否指向 MiniMax 账号网关。
//
// [参数] rawURL：本次请求的完整上游地址。
// [返回] true 表示该地址走账号网关。
// 最近修改时间：2026-12-13 23:05:00；改动原因：新增，账号网关是连接复用与复位事故的来源。
func isOAuthGatewayURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return oauthGatewayHosts[strings.ToLower(parsed.Hostname())]
}
