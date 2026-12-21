package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// activePingTimeout 是探活请求的整体超时。
const activePingTimeout = 60 * time.Second

// activePingInterval 是定时探活的默认间隔。
const activePingInterval = 30 * time.Minute

// pingOutcome 是一次探活的结果。
type pingOutcome struct {
	OK      bool
	Status  int
	MS      int64
	Reply   string
	Error   string
	Skipped bool
}

// pingProbe 是探活执行函数，测试可替换为假实现。
type pingProbe func(ctx context.Context, session, model string) pingOutcome

// timeNow 返回当前时间，供计时使用。
//
// [参数] 无。
// [返回] time.Time 当前时间。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活计时辅助。
func timeNow() time.Time { return time.Now() }

// sinceMS 返回距 started 的毫秒数。
//
// [参数] started 起始时间。
// [返回] int64 毫秒数。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活耗时计算。
func sinceMS(started time.Time) int64 { return time.Since(started).Milliseconds() }

// contextWithSelfTestTimeout 返回带探活超时的上下文。
//
// [参数] 无。
// [返回] context.Context 带超时的上下文；context.CancelFunc 取消函数。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活上下文构造。
func contextWithSelfTestTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), selfTestTimeout)
}

// selfTestErrorStatus 把探活错误映射成 HTTP 状态码。
//
// [参数] err 错误。
// [返回] int 状态码。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活错误状态映射。
func selfTestErrorStatus(err error) int {
	if err == nil {
		return 200
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.status
	}
	return 502
}

// newSSEReader 构造 SSE 读取器。
//
// [参数] body 上游响应体。
// [返回] *bufio.Reader 读取器。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy SSE 读取器构造。
func newSSEReader(body io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(body, 64*1024)
}

// sseOutputText 从一帧 SSE 数据里提取首个输出文本。
//
// 正文 content 与思考内容 reasoning_content 都算有效输出：思考模型在
// max_tokens:1 下只吐思维链，若只认 content 会把可用账号误判成没有输出。
// 正文优先于思考内容；排队帧（isQueued:true）不算输出，避免把排队当成功。
//
// [参数] data 帧数据。
// [返回] string 输出文本；没有则返回空串。
// 最近修改时间：2026-12-21 05:50:00；改动原因：探活判据兼容 reasoning_content 并排除排队帧。
func sseOutputText(data []byte) string {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "[DONE]" {
		return ""
	}
	var frame struct {
		IsQueued bool `json:"isQueued"`
		Choices  []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(trimmed), &frame); err != nil || len(frame.Choices) == 0 || frame.IsQueued {
		return ""
	}
	msg := frame.Choices[0].Message
	delta := frame.Choices[0].Delta
	for _, text := range []string{msg.Content, delta.Content} {
		if strings.TrimSpace(text) != "" {
			return text
		}
	}
	for _, text := range []string{msg.ReasoningContent, delta.ReasoningContent} {
		if strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

// probeSessionPing 用流式请求探测一个会话是否可用。
//
// [参数] ctx 上下文；session 会话；model 上游模型 id。
// [返回] pingOutcome 探活结果。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 会话探活。
func probeSessionPing(ctx context.Context, session, model string) pingOutcome {
	started := time.Now()
	res := pingOutcome{}
	reqCtx, cancel := context.WithTimeout(ctx, activePingTimeout)
	defer cancel()
	resp, err := postChat(reqCtx, httpClient(0), session, selfTestBody(model), true)
	if err != nil {
		res.Status, res.Error, res.MS = 502, err.Error(), sinceMS(started)
		return res
	}
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		res.Status = resp.StatusCode
		res.Error = errorTextForClient(msg)
		res.MS = sinceMS(started)
		return res
	}
	first, errFirst := readFirstOutput(resp.Body)
	go func() { _ = resp.Body.Close() }()
	res.MS = sinceMS(started)
	if errFirst != nil {
		res.Status, res.Error = selfTestErrorStatus(errFirst), errFirst.Error()
		return res
	}
	if strings.TrimSpace(first) == "" {
		res.Status = http.StatusBadGateway
		res.Error = "上游流没有输出内容"
		return res
	}
	res.OK = true
	res.Status = 200
	res.Reply = first
	return res
}

// activePingIntervalOf 返回定时探活间隔。
//
// [参数] 无。
// [返回] time.Duration 间隔。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活间隔读取。
func activePingIntervalOf() time.Duration { return activePingInterval }

// handlePingRequest 处理面板探活请求。
//
// [参数] body 请求正文，可含 session 或 auth_id / model。
// [返回] map[string]any 探活结果。
// 最近修改时间：2026-12-21 05:55:00；改动原因：探活前按需刷新账号池。
func handlePingRequest(body []byte) map[string]any {
	var payload struct {
		Session string `json:"session"`
		AuthID  string `json:"auth_id"`
		Model   string `json:"model"`
	}
	_ = json.Unmarshal(body, &payload)
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		model = selfTestDefaultModel
	}
	session := strings.TrimSpace(payload.Session)
	authID := strings.TrimSpace(payload.AuthID)
	if session == "" && authID != "" {
		ensurePool()
		if rec := pool.find(authID); rec != nil && rec.Auth != nil {
			session = rec.Auth.Session
		}
	}
	if session == "" {
		return map[string]any{"ok": false, "error": "missing session or auth_id"}
	}
	out := probeSessionPing(context.Background(), session, model)
	return map[string]any{
		"ok":     out.OK,
		"status": out.Status,
		"ms":     out.MS,
		"reply":  out.Reply,
		"error":  out.Error,
		"model":  modelPrefix + model,
	}
}
