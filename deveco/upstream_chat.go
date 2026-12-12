package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
)

const (
	// streamChatPath 是流式推理端点。
	streamChatPath = "/sse/codeGenie/maas/v2/chat/completions"
	// nonStreamChatPath 是非流式推理端点。
	//
	// 实测该端点直接返回普通 chat.completion JSON，不需要自己聚合 SSE，
	// 因此非流式请求按普通 JSON 读取即可。
	nonStreamChatPath = "/sse/codeGenie/maas/v2/no-stream/chat/completions"
	// exitSessionPath 释放上游会话槽位。
	exitSessionPath = "/sse/codeGenie/exitSessionQueue"
	// maxSessionIDLen 是上游对 Session-Id 的长度上限。
	maxSessionIDLen = 32
)

var (
	// errEmptyUpstreamBody 表示上游返回了空正文。
	errEmptyUpstreamBody = errors.New("empty upstream body")
	// errEmptyRequestPayload 表示宿主没有下发请求体。
	errEmptyRequestPayload = errors.New("empty request payload")
	// errEmptyChoices 表示上游响应里没有 choices。
	errEmptyChoices = errors.New("upstream returned no choices")
)

// chatHeaders 注入推理端点要求的会话头。
//
// [参数] req 目标请求；sa 凭据；sessionID 会话标识。
// [返回] 无。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增推理必需会话头。
//
// 实测缺少 Chat-Id 或 x-deveco-task 时上游一律 400，
// x-deveco-client 区分 acp / cli 两种客户端形态，这里按 CLI 上报。
func (c *client) chatHeaders(req *http.Request, sa *storedAuth, sessionID string) {
	req.Header.Set("Authorization", "Bearer "+sa.Auth.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("lang", "en")
	req.Header.Set("Chat-Id", sessionID)
	req.Header.Set("x-deveco-session", sessionID)
	req.Header.Set("x-deveco-task", sessionID)
	req.Header.Set("x-deveco-client", "cli")
	req.Header.Set("X-DevEco-Improvement-Enabled", "true")
	req.Header.Set("Session-Id", clipSessionID(sessionID))
}

// clipSessionID 把会话标识裁剪到上游允许的长度。
//
// [参数] id 原始标识。
// [返回] string：不超过上限的标识。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增会话标识长度裁剪。
func clipSessionID(id string) string {
	if len(id) <= maxSessionIDLen {
		return id
	}
	return id[:maxSessionIDLen]
}

// openUpstream 发起一次需要会话头的上游调用并把响应体交回调用方。
//
// [参数] ctx 上下文；spec 请求描述，URL 必须是完整地址。
// [返回] io.ReadCloser 响应体；error 失败原因。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增推理类上游调用。
//
// 流式响应的整体时长由客户端决定，调用方需为流式场景设置更长的超时。
func (c *client) openUpstream(ctx context.Context, spec jsonRequest) (io.ReadCloser, error) {
	var reader io.Reader
	if len(spec.Body) > 0 {
		reader = bytes.NewReader(spec.Body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.Method, spec.URL, reader)
	if err != nil {
		return nil, err
	}
	c.baseHeaders(req)
	c.chatHeaders(req, spec.Auth, randomHex(8))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		raw, _ := readLimited(resp.Body)
		_ = resp.Body.Close()
		return nil, &upstreamStatusError{Status: resp.StatusCode, Body: truncate(string(raw), 200)}
	}
	return resp.Body, nil
}

// postChatJSON 发起一次需要会话头的上游 JSON 调用。
//
// [参数] ctx 上下文；sa 凭据；path 端点路径；body 请求体。
// [返回] []byte 响应正文；error 失败原因。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增推理类上游调用。
func (c *client) postChatJSON(ctx context.Context, sa *storedAuth, path string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		body = []byte("{}")
	}
	stream, err := c.openUpstream(ctx, jsonRequest{
		Method: http.MethodPost,
		URL:    c.baseURL + path,
		Auth:   sa,
		Body:   body,
	})
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	raw, _ := readLimited(stream)
	if len(raw) == 0 {
		return nil, errEmptyUpstreamBody
	}
	return raw, nil
}

// postChatStream 发起一次流式推理调用。
//
// [参数] ctx 上下文；sa 凭据；body 请求体。
// [返回] io.ReadCloser 流；error 失败原因。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增流式推理调用。
func (c *client) postChatStream(ctx context.Context, sa *storedAuth, body []byte) (io.ReadCloser, error) {
	if len(body) == 0 {
		body = []byte("{}")
	}
	return c.openUpstream(ctx, jsonRequest{
		Method: http.MethodPost,
		URL:    c.baseURL + streamChatPath,
		Auth:   sa,
		Body:   body,
	})
}

// releaseSession 释放上游会话槽位。
//
// [参数] ctx 上下文；sa 凭据；model 模型 id。
// [返回] error 失败原因。
// 最近修改时间：2026-12-13 04:50:00；改动原因：新增会话槽位释放。
//
// 失败不阻断请求结果：槽位泄漏只影响上游并发容量，不影响本次输出。
func (c *client) releaseSession(ctx context.Context, sa *storedAuth, model string) error {
	query := url.Values{}
	query.Set("modelId", model)
	_, err := c.postChatJSON(ctx, sa, exitSessionPath+"?"+query.Encode(), []byte("{}"))
	return err
}
