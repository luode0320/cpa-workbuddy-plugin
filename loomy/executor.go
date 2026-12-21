package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// executorStreamResponse 是 executor.execute_stream 的同步回包形态。
//
// SDK 的 ExecutorStreamResponse.Chunks 是 channel，无法 JSON 序列化，
// 宿主在 ABI 侧消费的是分片列表（与 deveco / coze 一致）。
type executorStreamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executorStreamRequest 是 execute_stream 的请求体。
type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	StreamID string `json:"stream_id,omitempty"`
}

// pumpStreamParams 是流式转发所需的全部输入。
type pumpStreamParams struct {
	// Ctx 上下文。
	Ctx context.Context
	// Cancel 取消函数，泵结束时调用。
	Cancel context.CancelFunc
	// StreamID 宿主持有的流 id。
	StreamID string
	// Body 上游响应体。
	Body io.ReadCloser
	// Request 宿主下发的执行请求，用于记录模型级冷却结果。
	Request pluginapi.ExecutorRequest
}

// errEmptyRequestPayload 表示宿主没有给出可用请求体。
var errEmptyRequestPayload = errors.New("empty request payload")

// resolveRequestPayload 取出本次要转发的请求体。
//
// [参数] req 宿主执行请求。
// [返回] []byte 请求体；error 无可用请求体。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 执行器请求体解析。
func resolveRequestPayload(req pluginapi.ExecutorRequest) ([]byte, error) {
	if len(req.Payload) > 0 {
		return req.Payload, nil
	}
	if len(req.OriginalRequest) > 0 {
		return req.OriginalRequest, nil
	}
	return nil, errEmptyRequestPayload
}

// prepareChatBody 把宿主请求体改写成上游可接受的形式。
//
// 首版只做三件事：模型名去掉路由前缀、非 ASCII 全部转义、确保保留用户原样。
// [参数] payload 原始请求体；model 宿主下发的模型 id。
// [返回] []byte 改写后的请求体；error 解析失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 聊天请求体预处理。
func prepareChatBody(payload []byte, model string) ([]byte, error) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, fmt.Errorf("decode request body: %w", err)
	}
	if stripped := stripModelPrefix(model); stripped != "" {
		doc["model"] = stripped
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return escapeNonASCII(encoded), nil
}

// prepareExecution 校验并准备一次上游调用。
//
// [参数] req 宿主执行请求。
// [返回] *StoredAuth 凭据；[]byte 请求体；error 失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 执行器前置校验。
func prepareExecution(req pluginapi.ExecutorRequest) (*StoredAuth, []byte, error) {
	if modelExcluded(req.Model) {
		return nil, nil, fmt.Errorf("model_excluded: %s 已被插件配置排除，拒绝转发", req.Model)
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(sa.Session) == "" {
		return nil, nil, fmt.Errorf("selected auth has no session")
	}
	payload, err := resolveRequestPayload(req)
	if err != nil {
		return nil, nil, err
	}
	body, err := prepareChatBody(payload, req.Model)
	if err != nil {
		return nil, nil, err
	}
	return sa, body, nil
}

// postChat 向上游发出对话请求。
//
// [参数] ctx 上下文；client 上游客户端；session 凭据；body 请求体；stream 是否流式。
// [返回] *http.Response 上游响应；error 传输错误。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 聊天请求发送。
func postChat(ctx context.Context, client *http.Client, session string, body []byte, stream bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL(chatPath), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	setAuthHeaders(req, session)
	return client.Do(req)
}

// preflight 在执行前确认当前凭据可见该模型。
//
// [参数] ctx 上下文；sa 凭据；model 上游模型 id。
// [返回] error 不可用原因；nil 表示放行。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 执行前模型能力校验。
func preflight(ctx context.Context, sa *StoredAuth, model string) error {
	models, err := fetchModels(ctx, sa.Session, false)
	if err != nil {
		if upstream, ok := asCatalogError(err); ok && (upstream.status == http.StatusUnauthorized || upstream.status == http.StatusForbidden || upstream.status == http.StatusTooManyRequests) {
			return upstream
		}
		if union := cachedModelUnion(); len(union) > 0 {
			models = union
		} else {
			return &catalogRequestError{status: http.StatusBadGateway, message: "cannot verify selected account model catalogue"}
		}
	}
	for _, m := range models {
		if m.ID == model {
			return nil
		}
	}
	return &catalogRequestError{status: http.StatusNotFound, message: "selected account does not support this chat model"}
}

// recordExecutorOutcome 记录一次执行结果，供后续周期的冷却与统计使用。
//
// [参数] req 宿主请求；err 结果错误，nil 表示成功。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 执行结果钩子。
func recordExecutorOutcome(req pluginapi.ExecutorRequest, err error) {
	if err == nil {
		logWith("debug", "loomy executor ok", map[string]any{
			"model":   req.Model,
			"auth_id": req.AuthID,
		})
		return
	}
	logWarn("loomy executor failed", map[string]any{
		"model":   req.Model,
		"auth_id": req.AuthID,
		"error":   truncate(err.Error(), 200),
	})
}

// handleExecExecute 处理非流式执行。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 非流式推理代理。
func handleExecExecute(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, body, err := prepareExecution(req)
	if err != nil {
		return errorEnvelope("invalid_request", err.Error(), 400), nil
	}
	ctx, cancel := contextWithRequestTimeout(context.Background())
	defer cancel()
	if errPre := preflight(ctx, sa, stripModelPrefix(req.Model)); errPre != nil {
		recordExecutorOutcome(req, errPre)
		status := http.StatusBadGateway
		if upstream, ok := asCatalogError(errPre); ok {
			status = upstream.status
		}
		return errorEnvelope("model_not_available", errPre.Error(), status), nil
	}
	client := httpClient(0)
	upstreamModel := stripModelPrefix(req.Model)
	outcome := doWithFailover(ctx, upstreamModel, req.AuthID, func(session string) (*http.Response, error) {
		return postChat(ctx, client, session, body, false)
	})
	if outcome.Response == nil {
		recordExecutorOutcome(req, outcome.LastErr)
		return executorErrorEnvelope(outcome.LastErr), nil
	}
	resp := outcome.Response
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		httpErr := &httpStatusError{status: resp.StatusCode, body: msg}
		recordExecutorOutcome(req, httpErr)
		return upstreamHTTPError(resp.StatusCode, msg), nil
	}
	completion, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		recordExecutorOutcome(req, err)
		return errorEnvelope("read_error", err.Error(), http.StatusBadGateway), nil
	}
	if code, desc := appErr(firstJSON(completion)); code != "" {
		bizErr := &streamBusinessError{code: code, desc: desc}
		recordExecutorOutcome(req, bizErr)
		return businessError(code, desc), nil
	}
	recordExecutorOutcome(req, nil)
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: completion,
		Headers: jsonHeaders(),
	})
}

// handleExecStream 处理流式执行。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 流式推理代理。
func handleExecStream(raw []byte) ([]byte, error) {
	var req executorStreamRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, body, err := prepareExecution(req.ExecutorRequest)
	if err != nil {
		return errorEnvelope("invalid_request", err.Error(), 400), nil
	}
	upstreamModel := stripModelPrefix(req.Model)
	// 冷却短路：宿主指定的账号还在冷却窗口内时直接本地返回 429，
	// 不再打上游把限流打穿。无流 id 的同步路径与主路径共用同一道闸。
	if blocked := streamCooldownBlock(req.AuthID, upstreamModel); blocked != nil {
		recordExecutorOutcome(req.ExecutorRequest, &allCoolingDownError{Message: "account cooling down"})
		return blocked, nil
	}
	if req.StreamID == "" {
		// 宿主未下发流 id：退回同步收集分片，保证兼容旧路径。
		// 该路径同样走换号与记冷却，否则 429 永远不会进入冷却表。
		ctx, cancel := context.WithTimeout(context.Background(), streamTimeout)
		defer cancel()
		if preErr := preflight(ctx, sa, upstreamModel); preErr != nil {
			recordExecutorOutcome(req.ExecutorRequest, preErr)
			return executorErrorEnvelope(preErr), nil
		}
		chunks, errSync := collectStreamWithFailover(ctx, upstreamModel, req.AuthID, body)
		if errSync != nil {
			recordExecutorOutcome(req.ExecutorRequest, errSync)
			return executorErrorEnvelope(errSync), nil
		}
		recordExecutorOutcome(req.ExecutorRequest, nil)
		return okEnvelope(executorStreamResponse{
			Headers: http.Header{"Content-Type": {"text/event-stream"}},
			Chunks:  chunks,
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), streamTimeout)
	// 冷却短路：所有候选账号都处于冷却窗口时，直接本地返回 429 并给出
	// 最早解除时间，不再打上游把限流打穿。
	if coolingErr := allAccountsCoolingDownErr(upstreamModel); coolingErr != nil {
		if _, ok := coolingErr.(*allCoolingDownError); ok {
			cancel()
			recordExecutorOutcome(req.ExecutorRequest, coolingErr)
			return executorErrorEnvelope(coolingErr), nil
		}
	}
	if preErr := preflight(ctx, sa, upstreamModel); preErr != nil {
		cancel()
		recordExecutorOutcome(req.ExecutorRequest, preErr)
		return executorErrorEnvelope(preErr), nil
	}
	client := httpClient(0)
	// 流式主路径接入换号与冷却：429/5xx/账号级 4xx 换下一个账号重试，
	// 每次失败按分类写冷却，成功清零。旧实现直接 postChat 且只打日志，
	// 导致 429 从不写冷却表。
	resp, usedAuthID, failErr := openStreamWithFailover(ctx, upstreamModel, req.AuthID, client, body)
	if failErr != nil {
		cancel()
		recordExecutorOutcome(req.ExecutorRequest, failErr)
		return executorErrorEnvelope(failErr), nil
	}
	// 同步窥探首帧：业务错误帧同样按分类记冷却（旧实现只打日志），
	// 并把首帧错映射成正确的 HTTP 状态码。
	wrapper := newFirstEventReader(resp.Body)
	if errFirst := wrapper.peekFirst(ctx); errFirst != nil {
		resp.Body.Close()
		cancel()
		recordFailureScoped(usedAuthID, upstreamModel, failureScopeFor(errFirst))
		recordExecutorOutcome(req.ExecutorRequest, errFirst)
		return executorErrorEnvelope(errFirst), nil
	}
	reqForPump := req.ExecutorRequest
	reqForPump.AuthID = usedAuthID
	go pumpStream(pumpStreamParams{
		Ctx:      ctx,
		Cancel:   cancel,
		StreamID: req.StreamID,
		Body:     wrapper,
		Request:  reqForPump,
	})
	return okEnvelope(executorStreamResponse{
		Headers: http.Header{"Content-Type": {"text/event-stream"}},
	})
}

// executorErrorEnvelope 把执行错误映射成宿主错误回包。
//
// [参数] err 错误。
// [返回] []byte 错误回包字节。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 执行错误回包映射。
func executorErrorEnvelope(err error) []byte {
	if err == nil {
		return errorEnvelope("internal_error", "unknown error", http.StatusInternalServerError)
	}
	var upstream *catalogRequestError
	if errors.As(err, &upstream) {
		return errorEnvelope("model_not_available", upstream.message, upstream.status)
	}
	var biz *streamBusinessError
	if errors.As(err, &biz) {
		return businessError(biz.code, biz.desc)
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return upstreamHTTPError(httpErr.status, httpErr.body)
	}
	var cooling *allCoolingDownError
	if errors.As(err, &cooling) {
		return rateLimitedEnvelope("all_accounts_cooling", cooling.Message, cooling.RetryAfterSeconds)
	}
	return errorEnvelope("upstream_error", err.Error(), http.StatusBadGateway)
}

// jsonHeaders 返回普通 JSON 回包头。
//
// [参数] 无。
// [返回] http.Header 响应头。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 响应头构造。
func jsonHeaders() http.Header {
	return http.Header{"Content-Type": {"application/json"}}
}

// firstEventReader 在交给后台泵之前先同步窥探首帧。
//
// 窥探过程只读一个 SSE 事件，读到的字节缓存在首帧字段里，
// 后台泵的第一帧必须直接从缓存取，不能再去上游读一遍。
type firstEventReader struct {
	body  io.ReadCloser
	buf   *bytes.Buffer
	peek  bool
	first []byte
}

// newFirstEventReader 包装上游响应体。
//
// [参数] body 上游响应体。
// [返回] *firstEventReader 包装后的读取器。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 首帧窥探读取器。
func newFirstEventReader(body io.ReadCloser) *firstEventReader {
	return &firstEventReader{body: body}
}

// peekFirst 同步读出一帧并做业务错误判定。
//
// [参数] ctx 上下文。
// [返回] error 读失败或业务错误原因；nil 表示首帧正常。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 首帧窥探。
func (f *firstEventReader) peekFirst(ctx context.Context) error {
	type readResult struct {
		ev  []byte
		err error
	}
	ch := make(chan readResult, 1)
	go func() {
		ev, err := readSSEEvent(bufio.NewReaderSize(f.body, 64*1024))
		ch <- readResult{ev: ev, err: err}
	}()
	select {
	case res := <-ch:
		if len(bytes.TrimSpace(res.ev)) == 0 {
			if res.err != nil {
				return res.err
			}
			return errUpstreamEmptyStream
		}
		if code, desc := sseFrameErr(res.ev); code != "" {
			return &streamBusinessError{code: code, desc: desc}
		}
		f.first = res.ev
		f.buf = bytes.NewBuffer(append([]byte{}, res.ev...))
		f.peek = true
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Read 先吐出窥探过的首帧，再直通上游响应体。
func (f *firstEventReader) Read(p []byte) (int, error) {
	if f.buf != nil && f.buf.Len() > 0 {
		return f.buf.Read(p)
	}
	return f.body.Read(p)
}

// Close 关闭上游响应体。
func (f *firstEventReader) Close() error { return f.body.Close() }
