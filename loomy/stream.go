package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// streamTimeout 是一次流式请求的整体上限。
//
// 流式时长由客户端决定，不能用普通 request_timeout 一刀切；
// 但也不能无限等，否则下游断开后上游连接会一直挂着。
const streamTimeout = 30 * time.Minute

// streamIdleTimeout 是上游「有连接但不再吐字节」的空闲上限。
const streamIdleTimeout = 90 * time.Second

// streamEmit 把一帧载荷推给宿主持有的流。
//
// [参数] streamID 宿主流 id；payload 帧字节。
// [返回] error 推送失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式推送通道。
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return errNoStreamID
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	if err != nil {
		return err
	}
	_, err = hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

// streamEmitError 把错误推给下游。
//
// [参数] streamID 宿主流 id；message 错误正文。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式错误通道。
func streamEmitError(streamID, message string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "error": message})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamEmit, body)
}

// streamClose 关闭宿主持有的流。
//
// [参数] streamID 宿主流 id。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式关闭通道。
func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}

// errNoStreamID 表示宿主未下发流 id。
var errNoStreamID = errors.New("stream id is empty")

// isDoneEvent 判定一帧是否已经是终止帧。
//
// 终止帧出现必须立刻停止读取并关流：继续等 Keep-Alive 空闲连接会让
// 面板与客户端干等到超时。
//
// [参数] ev 一帧 SSE 文本。
// [返回] bool 是否为终止帧。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 终止帧判定。
func isDoneEvent(ev []byte) bool {
	text := string(sseData(ev))
	if strings.TrimSpace(text) == "[DONE]" {
		return true
	}
	for _, line := range strings.Split(string(ev), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(line, "event:") {
			name := strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			if name == "done" || name == "message_stop" {
				return true
			}
		}
	}
	return false
}

// sseEventName 取出一帧 SSE 的 event 名。
//
// [参数] ev 一帧 SSE 文本。
// [返回] string 事件名（已去空白）；没有 event 行时返回空串。
// 最近修改时间：2026-12-21 06:05:00；改动原因：新增 Loomy SSE 事件名提取。
func sseEventName(ev []byte) string {
	for _, line := range strings.Split(string(ev), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(line, "event:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
	}
	return ""
}

// sseFrameErr 判定一帧 SSE 是否为业务错误帧并提取错误码与描述。
//
// 覆盖两种形态：data 载荷里的业务错误（顶层 code 或 error 字段），以及
// event: error 错误事件（部分上游 HTTP 200 下用它拒绝请求，只检查 HTTP
// 状态码会把死号误判成活跃成功）。event: error 的载荷没有业务码时用
// event_error 兜底，描述取 message/desc/error 文本。
//
// [参数] ev 一帧 SSE 文本。
// [返回] string 业务错误码，空串表示不是错误帧；string 错误描述。
// 最近修改时间：2026-12-21 06:05:00；改动原因：新增 event: error 与业务错误帧统一识别。
func sseFrameErr(ev []byte) (string, string) {
	data := sseData(ev)
	if code, desc := appErr(data); code != "" {
		return code, desc
	}
	if !strings.EqualFold(sseEventName(ev), "error") {
		return "", ""
	}
	trimmed := bytes.TrimSpace(data)
	var probe struct {
		Code    string `json:"code"`
		Desc    string `json:"desc"`
		Msg     string `json:"message"`
		Message string `json:"msg"`
	}
	desc := ""
	if len(trimmed) > 0 && json.Unmarshal(trimmed, &probe) == nil {
		desc = probe.Desc
		if desc == "" {
			desc = probe.Msg
		}
		if desc == "" {
			desc = probe.Message
		}
		if strings.TrimSpace(probe.Code) != "" && strings.TrimSpace(probe.Code) != "0" {
			return strings.TrimSpace(probe.Code), desc
		}
	}
	if desc == "" {
		desc = string(trimmed)
	}
	return "event_error", desc
}

// readSSEEvent 读取一个以空行结尾的 SSE 事件，容忍 \r\n。
//
// [参数] r 带缓冲的上游读取器。
// [返回] []byte 归一化后的事件字节（带结尾空行）；error 读失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy SSE 事件读取。
func readSSEEvent(r *bufio.Reader) ([]byte, error) {
	var buf bytes.Buffer
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(trimmed) == 0 {
				if buf.Len() > 0 {
					buf.WriteByte('\n')
					return buf.Bytes(), nil
				}
			} else {
				buf.Write(trimmed)
				buf.WriteByte('\n')
			}
		}
		if err != nil {
			if buf.Len() > 0 {
				buf.WriteByte('\n')
			}
			return buf.Bytes(), err
		}
	}
}

// sseData 取出一帧里的 data: 载荷。
//
// [参数] ev 一帧文本。
// [返回] []byte 纯载荷；若整帧本身就是裸 JSON 则原样返回。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy SSE 载荷提取。
func sseData(ev []byte) []byte {
	t := bytes.TrimSpace(ev)
	if len(t) > 0 && t[0] == '{' {
		return t
	}
	var out [][]byte
	for _, line := range bytes.Split(ev, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("data:")) {
			out = append(out, bytes.TrimSpace(line[5:]))
		}
	}
	return bytes.Join(out, []byte("\n"))
}

// splitSSE 把整段 SSE 正文切成离散事件。
//
// [参数] raw 上游 SSE 正文。
// [返回] [][]byte 事件列表。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy SSE 分帧。
func splitSSE(raw []byte) [][]byte {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	parts := bytes.Split(raw, []byte("\n\n"))
	out := make([][]byte, 0, len(parts))
	for _, part := range parts {
		if len(bytes.TrimSpace(part)) == 0 {
			continue
		}
		out = append(out, append(append([]byte{}, part...), '\n', '\n'))
	}
	if len(out) == 0 && len(bytes.TrimSpace(raw)) > 0 {
		out = append(out, raw)
	}
	return out
}

// scanSSE 逐帧扫描上游 SSE 并把每一帧交给 emit 回调。
//
// 关键约束（首版不可退回）：遇到 [DONE] 或 event: done 立即 break 并返回，
// 不允许 continue 死等；回调返回 false 视为下游已断开，立刻停止读上游。
//
// [参数] ctx 上下文；reader 上游响应体；emit 帧回调。
// [返回] int 已推送帧数；error 读失败或下游断开原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy SSE 扫描与立即关流。
func scanSSE(ctx context.Context, reader io.Reader, emit func([]byte) error) (int, error) {
	br := bufio.NewReaderSize(reader, 64*1024)
	emitted := 0
	for {
		if err := ctx.Err(); err != nil {
			return emitted, err
		}
		ev, err := readSSEEvent(br)
		if len(bytes.TrimSpace(ev)) > 0 {
			if code, desc := sseFrameErr(ev); code != "" {
				return emitted, &streamBusinessError{code: code, desc: desc}
			}
			if errEmit := emit(ev); errEmit != nil {
				return emitted, &streamClientGoneError{err: errEmit}
			}
			emitted++
			if isDoneEvent(ev) {
				return emitted, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return emitted, nil
			}
			return emitted, err
		}
	}
}

// streamBusinessError 表示上游在流里返回了业务错误帧。
type streamBusinessError struct {
	code string
	desc string
}

// Error 返回错误描述。
func (e *streamBusinessError) Error() string { return e.code + " " + e.desc }

// streamClientGoneError 表示下游已断开。
type streamClientGoneError struct{ err error }

// Error 返回错误描述。
func (e *streamClientGoneError) Error() string { return "client closed: " + e.err.Error() }

// Unwrap 返回底层错误。
func (e *streamClientGoneError) Unwrap() error { return e.err }

// idleWatch 在上游停止吐字节时中止读取。
//
// 它让 streamTimeout 可以给得很宽：死连接仍在 streamIdleTimeout 内断开，
// 只有持续产出 token 的请求才可能用满整体上限。
type idleWatch struct {
	timer *time.Timer
	d     time.Duration
	hit   atomic.Bool
}

// newIdleWatch 创建一个空闲看门狗。
//
// [参数] d 空闲上限；abort 超时回调。
// [返回] *idleWatch 看门狗。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式空闲看门狗。
func newIdleWatch(d time.Duration, abort func()) *idleWatch {
	w := &idleWatch{d: d}
	w.timer = time.AfterFunc(d, func() {
		w.hit.Store(true)
		abort()
	})
	return w
}

// touch 重置空闲计时。
func (w *idleWatch) touch() { w.timer.Reset(w.d) }

// stop 停止看门狗。
func (w *idleWatch) stop() { w.timer.Stop() }

// fired 返回看门狗是否已触发。
func (w *idleWatch) fired() bool { return w.hit.Load() }

// progressReader 在真的读到字节时刷新空闲看门狗。
type progressReader struct {
	r io.Reader
	w *idleWatch
}

// Read 读取并刷新看门狗。
func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 && p.w != nil {
		p.w.touch()
	}
	return n, err
}

// pumpStream 把上游 SSE 逐帧推给宿主的流。
//
// [参数] params 流式转发的全部输入。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式泵。
func pumpStream(params pumpStreamParams) {
	streamID := params.StreamID
	defer params.Cancel()
	defer params.Body.Close()
	idle := newIdleWatch(streamIdleTimeout, func() { params.Body.Close() })
	defer idle.stop()

	emitted, readErr := scanSSE(params.Ctx, progressReader{r: params.Body, w: idle}, func(ev []byte) error {
		return streamEmit(streamID, ev)
	})
	if readErr != nil {
		var gone *streamClientGoneError
		var biz *streamBusinessError
		switch {
		case errors.As(readErr, &gone):
			// 下游已断开：不是上游的错，只关流不记失败。
			streamClose(streamID)
			return
		case errors.As(readErr, &biz):
			recordExecutorOutcome(params.Request, readErr)
			streamEmitError(streamID, readErr.Error())
			streamClose(streamID)
			return
		default:
			msg := readErr.Error()
			if idle.fired() {
				msg = "upstream stream idle: no bytes within " + streamIdleTimeout.String()
			}
			logWarn("upstream stream read failed", map[string]any{"error": truncate(msg, 200)})
			recordExecutorOutcome(params.Request, readErr)
			streamEmitError(streamID, msg)
			streamClose(streamID)
			return
		}
	}
	if emitted == 0 {
		logWarn("upstream stream produced no output", map[string]any{"error": "empty stream"})
		recordExecutorOutcome(params.Request, errUpstreamEmptyStream)
		streamClose(streamID)
		return
	}
	recordExecutorOutcome(params.Request, nil)
	streamClose(streamID)
}

// errUpstreamEmptyStream 表示上游零产出关闭了流。
var errUpstreamEmptyStream = errors.New("upstream stream produced no output")

// collectStream 把上游 SSE 收成离散分片，用于宿主未下发流 id 的同步路径。
//
// [参数] ctx 上下文；client 上游客户端；session 凭据；body 请求体。
// [返回] []pluginapi.ExecutorStreamChunk 分片列表；error 失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 同步流收集。
func collectStream(ctx context.Context, client *http.Client, session string, body []byte) ([]pluginapi.ExecutorStreamChunk, error) {
	resp, err := postChat(ctx, client, session, body, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, &httpStatusError{status: resp.StatusCode, body: msg}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if code, desc := appErr(firstJSON(raw)); code != "" {
		return nil, &streamBusinessError{code: code, desc: desc}
	}
	chunks := make([]pluginapi.ExecutorStreamChunk, 0, 16)
	for _, part := range splitSSE(raw) {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: part})
	}
	return chunks, nil
}

// httpStatusError 表示上游返回了非 2xx 状态。
type httpStatusError struct {
	status int
	body   []byte
}

// Error 返回错误描述。
func (e *httpStatusError) Error() string {
	return "upstream http " + strconv.Itoa(e.status) + ": " + errorTextForClient(e.body)
}

// firstJSON 取出响应里第一段 JSON 正文。
//
// [参数] raw 响应体。
// [返回] []byte 第一段 JSON；没有则返回 nil。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 响应首段 JSON 提取。
func firstJSON(raw []byte) []byte {
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && t[0] == '{' {
		return t
	}
	parts := splitSSE(raw)
	if len(parts) > 0 {
		return sseData(parts[0])
	}
	return nil
}
