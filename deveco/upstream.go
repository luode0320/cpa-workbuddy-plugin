package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// upstreamStatusError 承载上游的非 2xx HTTP 状态。
type upstreamStatusError struct {
	Status int
	Body   string
}

// Error 返回可直接阅读的错误文本。正文已在构造时截断，不含凭据。
func (e *upstreamStatusError) Error() string {
	return fmt.Sprintf("upstream http %d: %s", e.Status, e.Body)
}

// client 封装全部华为网关调用。凭据随调用参数传递，客户端本身无状态。
type client struct {
	http    *http.Client
	baseURL string
	ua      string
}

// jsonRequest 描述一次 JSON 上游调用。
type jsonRequest struct {
	Method string
	URL    string
	// Auth 为 nil 表示免鉴权调用（tempToken 换取阶段）。
	Auth *storedAuth
	Body []byte
}

// newClient 按当前配置构造上游客户端。
//
// [参数] cfg 配置快照。
// [返回] *client：上游客户端。
// 最近修改时间：2026-12-14 02:30:00；改动原因：响应头超时改为可配置，默认 180 秒。
//
// http.Client.Timeout 会覆盖整个响应体读取周期：流式推理的时长由客户端决定，
// 用客户端级超时会连带把 SSE 响应体一起砍断。非流式调用的超时改由各调用点的
// context 承担，transport 侧只保留连接级超时。
//
// 响应头超时原先硬编码 60 秒，而上游在慢请求上恰恰需要更久：
// 生产实测长上下文请求首帧常在 60~220 秒，60 秒会把它们掐成超时失败。
func newClient(cfg featureConfig) *client {
	transport := &http.Transport{
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	// 响应头超时取配置值：长上下文 + 思考推理的首帧常在 60~220 秒，
	// 60 秒硬编码会在拿到响应之前掐断请求，把慢请求变成超时失败。
	transport.ResponseHeaderTimeout = cfg.responseHeaderTimeout()
	if raw := cfg.proxyURL(); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		} else {
			logWarn("invalid proxy_url ignored", map[string]any{"proxy_url": raw})
		}
	}
	return &client{
		http:    &http.Client{Transport: transport},
		baseURL: cfg.upstreamBase(),
		ua:      cfg.userAgent(),
	}
}

// baseHeaders 注入所有上游调用共用的头。
//
// [参数] req 目标请求。
// [返回] 无。
// 最近修改时间：2026-12-13 03:20:00；改动原因：抽出公共请求头，供鉴权与免鉴权路径共用。
func (c *client) baseHeaders(req *http.Request) {
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("accept-language", "zh-CN")
}

// doJSON 发起一次 JSON 请求并返回响应正文。
//
// [参数] ctx 上下文；spec 请求描述。
// [返回] []byte 响应正文；error 失败原因（非 2xx 转成 upstreamStatusError）。
// 最近修改时间：2026-12-13 03:20:00；改动原因：参数收进 jsonRequest，满足参数上限基线。
//
// 免鉴权与鉴权共用同一条普通请求路径；推理类端点需要额外头，
// 由 chatRequest 走独立函数注入，避免普通调用混入会话头。
func (c *client) doJSON(ctx context.Context, spec jsonRequest) ([]byte, error) {
	var reader io.Reader
	if len(spec.Body) > 0 {
		reader = bytes.NewReader(spec.Body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.Method, spec.URL, reader)
	if err != nil {
		return nil, err
	}
	c.baseHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	if spec.Auth != nil {
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+spec.Auth.Auth.AccessToken)
	} else {
		req.Header.Set("Accept", "application/json, text/plain, */*")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := readLimited(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, &upstreamStatusError{Status: resp.StatusCode, Body: truncate(string(raw), 200)}
	}
	return raw, nil
}

// decodeUpstreamError 尽力把上游业务错误码提炼成可读文本。
//
// [参数] raw 上游响应正文。
// [返回] string：业务错误摘要；无业务错误时返回空串。
// 最近修改时间：2026-12-13 03:20:00；改动原因：区分 HTTP 状态与上游业务码，便于面板定位。
func decodeUpstreamError(raw []byte) string {
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	if payload.Code == 0 && strings.TrimSpace(payload.Message) == "" {
		return ""
	}
	return truncate(fmt.Sprintf("code=%d message=%s", payload.Code, payload.Message), 200)
}
