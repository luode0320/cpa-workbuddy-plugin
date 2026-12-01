// stream.go owns the upstream SSE data plane: emitting cleaned chunks back to
// the host stream (streamEmit/close), pumping the upstream SSE in a goroutine
// (pumpUpstreamStream), collecting it synchronously (collectUpstreamStream),
// and the SSE-frame helpers that re-frame, filter, and aggregate chunks.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// streamEmit pushes one chunk payload to the host stream. Returns an error if
// the host rejected it (e.g. the client already disconnected and the stream
// was closed), which the pump uses to stop reading a dead upstream.
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return fmt.Errorf("no stream id")
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	_, err := hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

// marshalStreamErrorEnvelope 构造带 "error" 字段的 stream.emit 信封（纯函数，便于回归测试）。
// 断流额外带上 http_status（见 envelopeHTTPStatusForError），供宿主识别为网关类失败；
// 宿主未读取该字段时会被忽略，行为与旧版一致。
// [参数] streamID：宿主流标识；message：终态错误文本。
// [返回] 序列化后的 emit 信封；序列化失败返回错误。
// 最近修改时间 2026-10-17 21:30:00 断流信封补 http_status。
func marshalStreamErrorEnvelope(streamID, message string) ([]byte, error) {
	body := map[string]any{"stream_id": streamID, "error": message}
	if status := envelopeHTTPStatusForError(message); status > 0 {
		body["http_status"] = status
	}
	// 流式错误通道只承载纯文本，宿主取不到 http_status；上游拦截必须改用
	// 标准 OpenAI 错误 JSON 承载，宿主才能判为请求级故障并停止换凭据。
	if isModelBlockedError(httpStatusBadRequest, message) {
		body["error"] = requestScopedErrorBody(message)
	}
	return json.Marshal(body)
}

// requestScopedErrorBody 把失败文本包装成宿主可识别的请求级错误 JSON。
//
// 宿主的请求级判定有两条通路：状态码通道（流式不可用）与错误文本本身是合法
// JSON 且 error.code 命中其内置白名单。这里走后者，code 取 invalid_request_error。
// [参数] message：已脱敏的失败文本。
// [返回] 标准 OpenAI 错误 JSON 字符串；序列化失败时原样返回 message。
// 最近修改时间：2026-11-08 15:35:00；改动原因：新增，流式路径缺少状态码通道。
func requestScopedErrorBody(message string) string {
	raw, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    "invalid_request_error",
			"type":    "invalid_request_error",
			"message": message,
		},
	})
	if err != nil {
		return message
	}
	return string(raw)
}

// emitStreamErrorEnvelope 通过 host.stream.emit 信封的 "error" 字段发送终态错误。
// 宿主把该字段映射为执行器流 chunk 的 Err：核心 conductor 只有收到真正的错误
// chunk 才会判定执行失败，进而轮换下一个凭据——包括另一平台（如 traework）的
// 账号。若把错误当 payload 数据帧发出，宿主会视为正常流内容，请求以"成功"告终，
// 跨平台失败切换永远不会触发。
func emitStreamErrorEnvelope(streamID, message string) error {
	body, err := marshalStreamErrorEnvelope(streamID, message)
	if err != nil {
		return err
	}
	_, err = hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

func streamEmitError(streamID, message string) {
	if streamID == "" {
		return
	}
	// A-37: never emit raw upstream bodies that may contain Bearer/JWT.
	_ = emitStreamErrorEnvelope(streamID, redactSecrets(message))
}

func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID})
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}

func streamHeaders() http.Header {
	h := http.Header{}
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	return h
}

// pumpUpstreamStream reads the upstream SSE response in the background and
// emits each cleaned chunk to the host stream. It closes the stream when done.
// An emit failure (client disconnected → host closed the stream) aborts the
// pump so we stop reading a dead upstream. cancel is invoked on every exit so
// the underlying http request context is released promptly.
//
// v0.7.0: requests now route via host.http.do_stream so request-log captures
// the outbound call and host transport policy applies. The host bridge emits
// arbitrary 32KB chunks, so we adapt to io.Reader and keep the bufio.Scanner
// SSE line framing unchanged.
func pumpUpstreamStream(httpReq *http.Request, cancel context.CancelFunc, streamID string, sseFramed bool, requestedModel, upstreamModel, authUID string, started time.Time, authID, reasoningEffort, accountLabel, sessionKey, hostCallbackID string) {
	// Always close the host stream exactly once on every exit path.
	closed := false
	closeOnce := func() {
		if closed {
			return
		}
		closed = true
		streamClose(streamID)
	}
	defer closeOnce()
	if cancel != nil {
		defer cancel()
	}

	// Per-request account-failover budget. 0 means no retry (kill switch
	// via `retry_on_4xx: 0` in plugin.yaml). Hot path is unchanged when
	// the budget is 0 — we still go through one attempt and propagate.
	budget := loadedRetryOn4xx()
	curReq := httpReq
	curAuthID := authID
	curAuthUID := authUID
	curAccountLabel := accountLabel

	// 前置冷却拦截：如果宿主分配的初始账号当前正在冷却中（如上一请求刚失败 403），
	// 绝对不要对它发起自杀式的上游调用！在 attempt=0 之前立即换号到可用的健康候选。
	// 慢速冷却同样走这条拦截：宿主的会话亲和命中时不会看插件状态，但请求进入插件后
	// 由这里主动换号，已绑定会话也能切走。
	earlyNow := time.Now()
	if isAuthModelCoolingDown(curAuthID, upstreamModel) || isAuthModelCoolingDown(curAuthUID, upstreamModel) ||
		slowCoolingDown(curAuthID, upstreamModel, earlyNow) || slowCoolingDown(curAuthUID, upstreamModel, earlyNow) {
		if nextID, nextSA, hasNext := pickNextAuthForModel(curAuthID, upstreamModel); hasNext && nextSA != nil {
			if nextReq, rebErr := rebuildRequestWithSA(curReq, nextSA); rebErr == nil {
				curReq = nextReq
				curAuthID = nextID
				curAuthUID = nextSA.Account.UID
				curAccountLabel = strings.TrimSpace(nextSA.Account.Nickname)
				if curAccountLabel == "" {
					curAccountLabel = curAuthUID
				}
			}
		}
	}

	// 模型级拦截不再有独立的全局闸门：被拦截的账号×模型已写入冷却，
	// 路由层 isAuthModelCoolingDown 会跳过它们，本请求若仍落到这里说明上游
	// 刚恢复或该组合尚未被标记，按正常流程发起即可。

	var attemptStarted time.Time
	for attempt := 0; attempt <= budget; attempt++ {
		// 每次换号尝试单独计时：请求级 started 早于当前 attempt，直接用它算 TTFT
		// 会把上一个账号的失败耗时算进当前账号。
		attemptStarted = time.Now()
		stream, statusCode, _, err := hostHTTPDoStream(curReq, hostCallbackID)
		if err != nil {
			publishUsage(requestedModel, upstreamModel, curAuthUID, started, usage.Detail{}, true, 0, err.Error(), reasoningEffort, 0, curAccountLabel, sessionKey)
			noteAccountFailureForModel(curAuthID, upstreamModel, 0, err.Error())
			streamEmitError(streamID, fmt.Sprintf("http_error: %v", err))
			return
		}
		if statusCode >= 400 {
			// Drain the error body via the same bridge so the message is complete.
			errPayload := readAllUpstreamErr(newHostStreamReader(stream))
			stream.Close()
			publishUsage(requestedModel, upstreamModel, curAuthUID, started, usage.Detail{}, true, statusCode, errPayload, reasoningEffort, 0, curAccountLabel, sessionKey)
			if curAuthUID != "" {
				go reconcileByUIDForModel(curAuthUID, upstreamModel, statusCode, errPayload)
			}
			noteAccountFailureForModel(curAuthID, upstreamModel, statusCode, errPayload)

			// Retry policy（2026-10-31 起 5xx 纳入同请求换号）：
			//   account-level 4xx (401/403/404/405)、429 soft rate limit 与 5xx
			//   都在同一请求内换号续试，共用 retry_on_4xx 预算。
			//   5xx 过去只在跨请求冷却层级处理，高峰期意味着用户在第一个
			//   5xx 就直接看到失败——而上游过载往往只影响部分后端，换号
			//   有真实成功机会。
			//   Business 400 是请求形状问题，换号必然同样失败，立即透传。
			//
			// 6021 渠道满载是唯一例外：换任何账号都会撞同一堵墙，换号只会
			// 放大请求量，因此不换号、直接透传拥堵提示。
			//
			// 11128「请求被拦截」：双写记账后直接返回。
			// 该状态码是 400，本就不会进入换号分支（isAccountLevel4xx 不含
			// 400），因此这里只需负责记账——noteUpstreamBlockHit 会按正文区分：
			// 账号×模型拦截写入该模型的冷却并禁用该账号；渠道级拦截
			// （unapproved channel）不罚任何账号。
			if isModelBlockedError(statusCode, errPayload) {
				noteUpstreamBlockHit(curAuthID, upstreamModel, statusCode, errPayload)
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s", statusCode, truncateRedacted(errPayload, 200)))
				return
			}
			// 渠道级容量满载：上游推理集群排队打满，不是账号问题。
			// 不换号、不罚号（记账侧已由 failureScopeUpstreamBusy 免罚），
			// 直接把可读原因交给客户端。
			if isQueueFullBody(errPayload) {
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s%s", statusCode, truncateRedacted(errPayload, 200), upstreamBusyHint))
				return
			}
			if !shouldRotateOnStatus(statusCode) {
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s", statusCode, truncateRedacted(errPayload, 200)))
				return
			}
			if attempt >= budget {
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s", statusCode, truncateRedacted(errPayload, 200)))
				return
			}
			// Pick the next account and rebuild the request against
			// its endpoint + auth headers. If nothing else is
			// usable, surface the original error.
			nextID, nextSA, hasNext := pickNextAuthForModel(curAuthID, upstreamModel)
			if !hasNext || nextSA == nil {
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s", statusCode, truncateRedacted(errPayload, 200)))
				return
			}
			nextReq, rebErr := rebuildRequestWithSA(curReq, nextSA)
			if rebErr != nil {
				streamEmitError(streamID, fmt.Sprintf("upstream %d: %s (retry rebuild failed: %v)", statusCode, truncateRedacted(errPayload, 200), rebErr))
				return
			}
			curReq = nextReq
			curAuthID = nextID
			curAuthUID = nextSA.Account.UID
			curAccountLabel = strings.TrimSpace(nextSA.Account.Nickname)
			if curAccountLabel == "" {
				curAccountLabel = curAuthUID
			}
			continue
		}
		// Success — pump chunks to the host stream. From here on this
		// attempt owns the response stream and must close it before
		// returning. An in-stream error frame ({"error": ...} on a 200
		// body) is a business failure: with zero chunks emitted it can
		// still rotate accounts on the SAME request; once anything has
		// reached the client the error is surfaced instead.
		collector := &sseUsageCollector{}
		// 把计时基准钉在本次尝试的发出时刻，而不是请求起点。
		collector.markAttemptStart(attemptStarted)
		scanner := bufio.NewScanner(newHostStreamReader(stream))
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var sseErr string
		emitted := false
		contentEmitted := false
		for scanner.Scan() {
			content := stripDataPrefix(scanner.Text())
			if content == "" || content == "[DONE]" {
				continue
			}
			collector.feed(content)
			if msg := sseErrorFrame(content); msg != "" {
				sseErr = fmt.Sprintf("upstream %d: %s", statusCode, truncateRedacted(msg, 200))
				break
			}
			cleaned := cleanChunkJSON(content, requestedModel)
			if cleaned == "" {
				continue
			}
			if streamChunkHasContent(content) {
				contentEmitted = true
			}
			// 内容审核终止分片：finish_reason=content_filter 是正常终止，不是错误帧，
			// sseErrorFrame 捕获不到，必须在此显式记一次模型维度冷却，让持续被审的
			// 模型能退出路由。分片照常 emit（客户端需要终止信号）；同时把
			// contentEmitted 置 true —— 审核发生在正文产出之后，重试会产生两份
			// 语义冲突的回答（与 streamReadErrorLeakedMarker 同一取舍）。
			// 最近修改时间：2026-11-12；改动原因：content_filter 未进入失败分类。
			if isContentModerationFailure(content) {
				noteSSEErrorFailure(curAuthID, upstreamModel, content)
				contentEmitted = true
			}
			if sseFramed {
				cleaned = "data: " + cleaned
			}
			if err := streamEmit(streamID, []byte(cleaned)); err != nil {
				// Client disconnected / host closed stream — abort; do not report success.
				stream.Close()
				publishUsage(requestedModel, upstreamModel, curAuthUID, started, collector.detail(), true, 0, "stream_emit: "+err.Error(), reasoningEffort, collector.ttftNS(started), curAccountLabel, sessionKey)
				return
			}
			emitted = true
		}
		// 断流失败：正文零泄漏时换号续试，已出正文时透传错误。
		stream.Close()
		if err := scanner.Err(); err != nil {
			readErrMsg := fmt.Sprintf("upstream stream read error: %v", err)
			// 已泄漏正文分片时打标记，抑制换号与信封状态码；仅思考分片单独标记，仍可换号
			if contentEmitted {
				readErrMsg = fmt.Sprintf("upstream stream read error: %v (%s)", err, streamReadErrorLeakedMarker)
			} else if emitted {
				readErrMsg = fmt.Sprintf("upstream stream read error: %v (%s)", err, streamReadErrorReasoningOnlyMarker)
			}
			// 1. 记录本次尝试失败（用量统计），但不对账号记账：
			// 断流是上游网络/服务抖动（connection reset by peer），与账号凭据健康度无关；
			// 记账会让健康账号被阶梯冷却，故障时段过后仍无法承载流量（2026-10-18 实证：
			// 48h 内 2 次断流均来自同一上游 IP，账号本身全程正常）。
			publishUsage(requestedModel, upstreamModel, curAuthUID, started, collector.detail(), true, 0, err.Error(), reasoningEffort, collector.ttftNS(started), curAccountLabel, sessionKey)
			// 2. 正文零泄漏且预算允许时换号重建请求
			if !contentEmitted && attempt < budget && curReq.GetBody != nil {
				evictSessionBindingsForAuth(curAuthID)
				nextID, nextSA, hasNext := pickNextAuthForModel(curAuthID, upstreamModel)
				if shouldRotateOnStreamReadError(emitted, contentEmitted, attempt, budget, curReq.GetBody != nil, hasNext && nextSA != nil) {
					nextReq, rebErr := rebuildRequestWithSA(curReq, nextSA)
					if rebErr != nil {
						streamEmitError(streamID, fmt.Sprintf("%s (retry rebuild failed: %v)", readErrMsg, rebErr))
						return
					}
					curReq = nextReq
					curAuthID = nextID
					curAuthUID = nextSA.Account.UID
					curAccountLabel = strings.TrimSpace(nextSA.Account.Nickname)
					if curAccountLabel == "" {
						curAccountLabel = curAuthUID
					}
					continue
				}
			}
			// 3. 不满足换号条件时收尾：正文已泄漏时合成 length 终止分片，
			// 让下游转译出 response.incomplete（客户端保留已生成内容，new-api
			// 可凭终态事件与已收正文计费）；零泄漏/无候选仍透传错误。
			if contentEmitted {
				if termRaw, termErr := buildStreamTerminalChunk(requestedModel, streamTruncatedFinishReason); termErr == nil {
					if sseFramed {
						termRaw = append([]byte("data: "), termRaw...)
					}
					if emitErr := streamEmit(streamID, termRaw); emitErr == nil {
						return
					}
				}
			}
			streamEmitError(streamID, readErrMsg)
			return
		}
		if sseErr != "" {
			// SSE error frame on HTTP 200 must enter failover cooldown
			// regardless of whether we rotate or surface the error. Remap
			// to 403 so isAccountFailure classifies it as account-level
			// and the account gets its laddered cooldown.
			noteSSEErrorFailure(curAuthID, upstreamModel, sseErr)
			publishUsage(requestedModel, upstreamModel, curAuthUID, started, collector.detail(), true, statusCode, sseErr, reasoningEffort, collector.ttftNS(started), curAccountLabel, sessionKey)
			// 200 内业务错误帧与 HTTP 4xx 同责：零泄漏（emitted=false）且账号级
			// 分类命中且预算允许时换号续试；已泄漏分片时换号会造成输出重复或
			// 拼接错乱，只能透传错误收尾。
			if emitted || !shouldRotateOnUpstreamErr(statusCode, sseErr) || attempt >= budget {
				streamEmitError(streamID, sseErr)
				return
			}
			evictSessionBindingsForAuth(curAuthID)
			nextID, nextSA, hasNext := pickNextAuthForModel(curAuthID, upstreamModel)
			if !hasNext || nextSA == nil {
				streamEmitError(streamID, sseErr)
				return
			}
			nextReq, rebErr := rebuildRequestWithSA(curReq, nextSA)
			if rebErr != nil {
				streamEmitError(streamID, fmt.Sprintf("%s (retry rebuild failed: %v)", sseErr, rebErr))
				return
			}
			curReq = nextReq
			curAuthID = nextID
			curAuthUID = nextSA.Account.UID
			curAccountLabel = strings.TrimSpace(nextSA.Account.Nickname)
			if curAccountLabel == "" {
				curAccountLabel = curAuthUID
			}
			continue
		}
		if !emitted {
			// Upstream zero-byte stream: the gateway accepted the connection
			// and closed it before the first payload (the host judges this
			// empty_stream / Retryable and retries across accounts). Keep the
			// stream close behavior unchanged — only fix the accounting: the
			// attempt is a TRANSIENT-THROTTLE failure that goes through
			// noteAccountFailure onto the shared laddered cooldown (soft
			// failures count toward the ladder too; no freeze), not a success.
			const emptyStreamErr = "upstream stream closed before first payload"
			publishUsage(requestedModel, upstreamModel, curAuthUID, started, collector.detail(), true, statusCode, emptyStreamErr, reasoningEffort, collector.ttftNS(started), curAccountLabel, sessionKey)
			noteAccountFailureForModel(curAuthID, upstreamModel, statusCode, emptyStreamErr)
			return
		}
		publishUsage(requestedModel, upstreamModel, curAuthUID, started, collector.detail(), false, 0, "", reasoningEffort, collector.ttftNS(started), curAccountLabel, sessionKey)
		invalidateAccountCredits(curAuthID, curAuthUID)
		resetAccountFailover(curAuthID)
		// 异步流式是生产主路径，轮换计时必须在这里推进，否则长流量的账号
		// 永远不会被判定为「连续使用满 N 分钟」。
		noteRotationUsage(curAuthID)
		// 慢速观测：只记成功请求的首字延迟，样本达标时判定该账号在该模型上
		// 是否显著慢于同池水平。与轮换并列，两者互不影响。
		noteSlowObservation(curAuthID, upstreamModel, collector.ttftNS(started))
		// 一次真实成功即证明该模型已恢复，清掉该模型上残留的冷却，
		// 避免其它账号的旧记录让已恢复的模型继续被跳过。
		resetModelBlockedState(upstreamModel)
		return
	}
}

// collectUpstreamStream is the synchronous fallback (no async stream id): drain
// the upstream, clean each chunk, return them as a slice. The collector, when
// non-nil, observes raw upstream chunks for usage extraction. statusCode is the
// upstream HTTP status (0 for transport-level failures).
//
// On an account-level 4xx (401/403/404/405) or 429 soft rate limit the
// request body is fine — only the chosen credential is broken for this
// endpoint (or the account's quota is exhausted). We try a configured-budget
// number of alternate accounts before giving up. Failures found by
// isAccountFailure (5xx, 0, 402) are still surfaced as errors but do NOT
// trigger a same-request account rotation; the failover-cooldown layer
// handles those across requests. 429 is included here so the next attempt
// can route around a per-account rate limit without waiting for the laddered
// cooldown to expire; cross-request cooldown continues to apply
// via isAccountFailure / recordAccountFailure on the failing account.
// [参数] body：上游请求体；sa：初始账号凭据；sseFramed：是否需自带 SSE 帧前缀；
// collector：用量采集器；model：已归一化的上游模型名，用于模型级熔断判定。
// 最近修改时间：2026-10-18 23:40:00；改动原因：新增 model 参数以支持模型级风控熔断。
func collectUpstreamStream(body []byte, sa *storedAuth, sseFramed bool, collector *sseUsageCollector, requestedModel, model, hostCallbackID string) ([]pluginapi.ExecutorStreamChunk, int, string, error) {
	budget := loadedRetryOn4xx()
	curSA := sa
	var lastStatus int
	var lastErr error

	// 前置冷却拦截：如果初始账号处于冷却中，直接换号到健康候选。
	// 轮换冷却与失败冷却共用这条拦截，因为两者都表示「该号当前不应承流」。
	if curSA != nil {
		currentID := strings.TrimSpace(curSA.Auth.AccessToken)
		if currentID == "" {
			currentID = strings.TrimSpace(curSA.Account.UID)
		}
		rotationNow := time.Now()
		if isAuthModelCoolingDown(currentID, model) ||
			(curSA.Account.UID != "" && isAuthModelCoolingDown(curSA.Account.UID, model)) ||
			rotationCoolingDown(currentID, rotationNow) ||
			(curSA.Account.UID != "" && rotationCoolingDown(curSA.Account.UID, rotationNow)) ||
			slowCoolingDown(currentID, model, rotationNow) ||
			(curSA.Account.UID != "" && slowCoolingDown(curSA.Account.UID, model, rotationNow)) {
			if _, nextSA, hasNext := pickNextAuthForModel(currentID, model); hasNext && nextSA != nil {
				curSA = nextSA
			}
		}
	}

	// usedID 是最后一次尝试实际使用的账号标识，随返回值上抛：
	// 换号后调用方必须用它做成功打点，否则慢速样本会记到初始账号头上。
	usedID := storedAuthID(curSA)

	for attempt := 0; attempt <= budget; attempt++ {
		// 同异步路径：每次换号尝试重置 TTFT 计时基准，避免前一账号的失败耗时
		// 叠加到当前账号的首字延迟上。
		collector.markAttemptStart(time.Now())
		chunks, statusCode, errOnce := collectUpstreamStreamOnce(body, curSA, sseFramed, collector, requestedModel, model, hostCallbackID)
		usedID = storedAuthID(curSA)
		if errOnce == nil {
			// 真实成功即证明模型已恢复，清掉该模型上残留的冷却。
			resetModelBlockedState(model)
			return chunks, statusCode, usedID, nil
		}
		lastStatus = statusCode
		lastErr = errOnce

		// 11128：双写记账（模型冷却 + 账号禁用写盘）后直接返回。
		// 禁用探活会把这个模型排在回放序列最前，探通才解除禁用。
		// 渠道级拦截（unapproved channel）不罚号，由 noteUpstreamBlockHit 分流。
		if isModelBlockedError(statusCode, errOnce.Error()) {
			if curSA != nil {
				currentID := strings.TrimSpace(curSA.Auth.AccessToken)
				if currentID == "" {
					currentID = strings.TrimSpace(curSA.Account.UID)
				}
				noteUpstreamBlockHit(currentID, model, statusCode, errOnce.Error())
			}
			return chunks, statusCode, usedID, fmt.Errorf("upstream %d: %s", statusCode, truncateRedacted(errOnce.Error(), 200))
		}

		// 1. 已收集分片即视为已下发；其中是否含正文由 streamChunksHaveContent 判定
		if isStreamReadError(errOnce.Error()) {
			emitted := len(chunks) > 0
			contentEmitted := streamChunksHaveContent(chunks)
			// 2. 正文零泄漏且预算允许时换号重试（仅思考分片允许重放）
			if !contentEmitted && attempt < budget && curSA != nil {
				currentID := strings.TrimSpace(curSA.Auth.AccessToken)
				if currentID == "" {
					currentID = strings.TrimSpace(curSA.Account.UID)
				}
				if currentID != "" {
					evictSessionBindingsForAuth(currentID)
					_, nextSA, hasNext := pickNextAuthForModel(currentID, model)
					if shouldRotateOnStreamReadError(emitted, contentEmitted, attempt, budget, true, hasNext && nextSA != nil) {
						curSA = nextSA
						continue
					}
				}
			}
			// 3. 不满足换号条件时透传错误
			return chunks, statusCode, usedID, errOnce
		}

		// Same retry policy as pumpUpstreamStream: account-level 4xx and
		// (new) account-classified 200 in-stream error frames warrant a
		// same-request account rotation; 5xx/0/402 stay cooldown-only.
		if !shouldRotateOnUpstreamErr(statusCode, errOnce.Error()) {
			return chunks, statusCode, usedID, errOnce
		}
		if attempt >= budget {
			return chunks, statusCode, usedID, errOnce
		}
		// curSA.Account.UID is the host auth id; for pickNextAuth we
		// key on the same scheduler-level ID that noteAccountFailure
		// uses, which is sa.Auth.AccessToken-derived. If we don't
		// have an auth-id-shaped handle, skip the swap (the original
		// error propagates).
		currentID := strings.TrimSpace(curSA.Auth.AccessToken)
		if currentID == "" {
			currentID = strings.TrimSpace(curSA.Account.UID)
		}
		if currentID == "" {
			return chunks, statusCode, usedID, errOnce
		}
		_, nextSA, hasNext := pickNextAuthForModel(currentID, model)
		if !hasNext || nextSA == nil {
			return chunks, statusCode, usedID, errOnce
		}
		curSA = nextSA
	}
	return nil, lastStatus, usedID, lastErr
}

// storedAuthID 返回凭据对应的调度层账号标识：优先取 Auth.AccessToken，
// 缺失时回退 Account.UID。调度、失败记账与慢速观测必须共用同一口径，
// 否则同一账号会在不同状态表里落到不同键上。
// [参数] sa：凭据；允许为 nil。
// [返回] 账号标识；无法确定时返回空串。
// 最近修改时间：2026-10-25；改动原因：新增，收敛三处重复的标识提取逻辑。
func storedAuthID(sa *storedAuth) string {
	if sa == nil {
		return ""
	}
	if id := strings.TrimSpace(sa.Auth.AccessToken); id != "" {
		return id
	}
	return strings.TrimSpace(sa.Account.UID)
}

// collectUpstreamStreamOnce performs exactly one synchronous upstream call
// against sa: build the request, route via host.http.do_stream, decide
// success vs 4xx/5xx. Pulled out of collectUpstreamStream so the retry
// loop can rebuild the request against a different account on failure.
func collectUpstreamStreamOnce(body []byte, sa *storedAuth, sseFramed bool, collector *sseUsageCollector, requestedModel, model, hostCallbackID string) ([]pluginapi.ExecutorStreamChunk, int, error) {
	httpReq, err := http.NewRequest(http.MethodPost, endpointChatFor(sa), bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	backendHeaders(httpReq, sa)
	// Compliance: route via host.http.do_stream so request-log captures the call.
	stream, statusCode, _, err := hostHTTPDoStream(httpReq, hostCallbackID)
	if err != nil {
		return nil, 0, fmt.Errorf("http_error: %w", err)
	}
	defer stream.Close()
	reader := newHostStreamReader(stream)
	if statusCode >= 400 {
		errPayload, _ := io.ReadAll(reader)
		if sa != nil && sa.Account.UID != "" {
			go reconcileByUIDForModel(sa.Account.UID, model, statusCode, string(errPayload))
		}
		return nil, statusCode, fmt.Errorf("upstream %d: %s", statusCode, truncateRedacted(string(errPayload), 200))
	}
	chunks, errAgg := aggregateSSEWithCollector(reader, statusCode, sseFramed, collector, requestedModel)
	if errAgg != nil {
		return chunks, statusCode, errAgg
	}
	return chunks, statusCode, nil
}

// doExecuteOnce performs exactly one synchronous execute against sa: build
// the request, route via host.http.do_stream, fold SSE into a chat.completion
// payload. Pulled out of handleExecExecute so the retry loop can rebuild the
// request against a different account on failure. Returns a non-nil error
// in the canonical "upstream N: ..." or "http_error: ..." shape that
// parseUpstreamStatusFromErr understands.
//
// ttftNS 是本次尝试的首字延迟（纳秒），0 表示未观察到首帧或该次尝试失败。
// 计时基准取本次尝试发出请求的时刻，失败后换号不会把耗时算到下一个账号。
// [参数] body：上游请求体；sa：本次尝试使用的凭据；
//
//	requestedModel / upstreamModel：请求模型名与归一化后的上游模型名。
//
// [返回] 聚合后的 completion、首字延迟纳秒值、错误。
// 最近修改时间：2026-10-25；改动原因：上抛首字延迟，补齐非流式路径 TTFT 采集。
func doExecuteOnce(body []byte, sa *storedAuth, requestedModel, upstreamModel, hostCallbackID string) ([]byte, uint64, error) {
	attemptStarted := time.Now()
	httpReq, err := http.NewRequest(http.MethodPost, endpointChatFor(sa), bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	backendHeaders(httpReq, sa)
	stream, statusCode, _, err := hostHTTPDoStream(httpReq, hostCallbackID)
	if err != nil {
		return nil, 0, fmt.Errorf("http_error: %w", err)
	}
	defer stream.Close()
	reader := newHostStreamReader(stream)
	if statusCode >= 400 {
		payload, _ := io.ReadAll(reader)
		if sa != nil && sa.Account.UID != "" {
			go reconcileByUIDForModel(sa.Account.UID, upstreamModel, statusCode, string(payload))
		}
		return nil, 0, fmt.Errorf("upstream %d: %s", statusCode, truncateRedacted(string(payload), 200))
	}
	var firstByteAt time.Time
	completion, err := aggregateCompletion(reader, requestedModel, statusCode, &firstByteAt)
	if err != nil {
		return nil, 0, err
	}
	// 非流式路径的审核终止：finish_reason=content_filter 是正常终止分片，
	// 不带错误，聚合完成后在此补记一次模型维度冷却，让持续被审的模型能退出路由。
	// 不返回错误：正文已完整折叠，返回错误会让宿主丢弃整份结果。
	// 最近修改时间：2026-11-12；改动原因：content_filter 未进入失败分类。
	if sa != nil && isContentModerationFailure(string(completion)) {
		noteSSEErrorFailure(sa.Account.UID, upstreamModel, "finish_reason: content_filter")
	}
	return completion, ttftSince(attemptStarted, firstByteAt), nil
}

// ttftSince 计算首字延迟纳秒值，未观察到首帧或时钟异常时返回 0。
// [参数] started：本次尝试发出请求的时刻；firstByteAt：首个数据帧到达时刻。
// [返回] 首字延迟纳秒值；无法计算时为 0。
// 最近修改时间：2026-10-25；改动原因：新增，非流式与流式共用的 TTFT 计算口径。
func ttftSince(started, firstByteAt time.Time) uint64 {
	if started.IsZero() || firstByteAt.IsZero() {
		return 0
	}
	d := firstByteAt.Sub(started)
	if d <= 0 {
		return 0
	}
	return uint64(d)
}

// streamChunksHaveContent 判定已收集分片里是否含正文或工具调用。
//
// 同步路径只拿到清理后的分片切片，无法回看原始 JSON，故按同样的 delta 结构判定。
// [参数] chunks：已收集的宿主分片。
// [返回] 任一分片含非空 content / refusal 或 tool_calls 时返回 true。
// 最近修改时间 2026-10-18 03:20:00 新增，用于区分思考泄漏与正文泄漏。
func streamChunksHaveContent(chunks []pluginapi.ExecutorStreamChunk) bool {
	for _, chunk := range chunks {
		if streamChunkHasContent(string(chunk.Payload)) {
			return true
		}
	}
	return false
}

// parseUpstreamStatusFromErr recovers the upstream HTTP status code from a
// "upstream N: ..." sentinel error (or returns 0 for any other shape /
// transport-level errors like http_error / http_error: ...). Used by the
// execute-retry loop in handleExecExecute to decide whether to switch
// accounts.
func parseUpstreamStatusFromErr(err error) int {
	if err == nil {
		return 0
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "upstream ") {
		return 0
	}
	rest := strings.TrimPrefix(msg, "upstream ")
	idx := strings.Index(rest, ":")
	if idx <= 0 {
		return 0
	}
	n, perr := strconv.Atoi(strings.TrimSpace(rest[:idx]))
	if perr != nil {
		return 0
	}
	return n
}

// clientNeedsSSEFrame reports whether chunk payloads must carry their own
// "data: " SSE framing. CPA's chat-completions passthrough adds the prefix
// itself, but every cross-format response translator (claude/gemini/codex/...)
// only consumes payloads already framed as "data: " lines. The host hands the
// plugin the inbound request path in Metadata, so we frame chunks ourselves for
// any entry path other than the native OpenAI chat-completions one.
func clientNeedsSSEFrame(metadata map[string]any) bool {
	path, _ := metadata["request_path"].(string)
	switch strings.ToLower(strings.TrimSpace(path)) {
	case "/v1/chat/completions", "/v1/completions":
		return false
	default:
		return true
	}
}

// aggregateSSEWithCollector reads an upstream SSE stream and emits one chunk
// per data event. Empty tool-call shells are stripped and the trailing [DONE]
// is dropped (the host appends its own stream terminator). When sseFramed is
// true each payload is emitted as a "data: " line for cross-format
// translators; otherwise the payload is the raw JSON object and the host
// chat-completions writer adds the framing itself. A mid-stream read error
// aborts collection and is returned so the caller records the attempt as
// failed. An in-stream error frame ({"error": ...} on a 200 body) aborts
// collection with the canonical "upstream N:" error so the caller's account
// rotation can classify it; chunks collected before the frame are returned
// alongside the error and discarded by every caller on err != nil.
// The collector, when non-nil, observes raw upstream chunks for usage
// extraction.
// 最近修改时间：2026-09-06 17:00:00；改动原因：同步 traework 的 200 SSE 业务错误换号修复。
func aggregateSSEWithCollector(r io.Reader, statusCode int, sseFramed bool, collector *sseUsageCollector, requestedModel string) ([]pluginapi.ExecutorStreamChunk, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var chunks []pluginapi.ExecutorStreamChunk
	for scanner.Scan() {
		content := stripDataPrefix(scanner.Text())
		if content == "" || content == "[DONE]" {
			continue
		}
		if collector != nil {
			collector.feed(content)
		}
		if msg := sseErrorFrame(content); msg != "" {
			return chunks, fmt.Errorf("upstream %d: %s", statusCode, truncateRedacted(msg, 200))
		}
		cleaned := cleanChunkJSON(content, requestedModel)
		if cleaned == "" {
			continue
		}
		if sseFramed {
			cleaned = "data: " + cleaned
		}
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: []byte(cleaned)})
	}
	if err := scanner.Err(); err != nil {
		return chunks, fmt.Errorf("upstream stream read error: %w", err)
	}
	return chunks, nil
}

// cleanChunkJSON strips only the known-problematic empty tool-call shells
// from choice deltas: a null/empty function_call and an empty tool_calls array
// (CodeBuddy emits these on the terminal chunk, and strict clients interpret
// them as a truncated tool call). Other empty-but-legal values are preserved:
// content:"" is a valid delta (pure tool-call chunk) and the role-only first
// chunk must survive so clients can establish the message role.
func cleanChunkJSON(s string, requestedModel string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) != nil {
		return s
	}
	changed := false
	// 2026-11-29：流式 chunk 的顶层 model 回显请求名，理由同
	// aggregateCompletion 里的同名字段——上游填的是自己的注册 ID
	// （hy4-flash-free），宿主按 req.Model（hy4flash-free）比对会刷
	// "upstream served model ... for requested model ..." 告警。
	// 只在 chunk 确实带 model 时替换：不凭空补字段，保持"上游没说就不说"。
	if want := strings.TrimSpace(requestedModel); want != "" {
		if model, present := obj["model"].(string); present && model != "" && model != want {
			obj["model"] = want
			changed = true
		}
	}
	if choices, ok := obj["choices"].([]any); ok {
		for _, c := range choices {
			choice, ok := c.(map[string]any)
			if !ok {
				continue
			}
			delta, ok := choice["delta"].(map[string]any)
			if !ok {
				continue
			}
			if v, present := delta["function_call"]; present && isEmptyValue(v) {
				delete(delta, "function_call")
				changed = true
			}
			if v, present := delta["tool_calls"]; present {
				if arr, isArr := v.([]any); isArr && len(arr) == 0 {
					delete(delta, "tool_calls")
					changed = true
				}
			}
			// Upstream often pads terminal/noop deltas with empty noise fields
			// that clients ignore but pollute wire size / some parsers.
			for _, noise := range []string{"extra_fields", "refusal", "reasoning_content"} {
				if v, present := delta[noise]; present && isEmptyValue(v) {
					delete(delta, noise)
					changed = true
				}
			}
			// Drop a fully-empty delta ONLY when the choice carries no other
			// signal (no finish_reason): e.g. {"delta":{"function_call":null}}
			// reduced to {}. A delta with role/content:"" is meaningful and
			// never reaches this branch (those fields are preserved above).
			if len(delta) == 0 {
				if fr, _ := choice["finish_reason"].(string); fr == "" {
					// 顶层 usage 是终止计费帧的唯一载体：上游把它挂在
					// delta 为空的 chunk 上（无 finish_reason）。整帧丢弃会让
					// 下游（new-api 等）拿不到 token 数，全部记 $0。
					if _, hasUsage := obj["usage"]; hasUsage {
						continue
					}
					return ""
				}
			}
		}
	}
	if !changed {
		return s
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return s
	}
	return string(out)
}

// aggregateCompletion folds an upstream SSE stream into one chat.completion
// payload. statusCode is the upstream HTTP status, used only to label an
// in-stream error frame ({"error": ...} on a 200 body) with the canonical
// "upstream N:" prefix so executor rotation can classify it.
// 最近修改时间：2026-09-06 17:00:00；改动原因：同步 traework 的 200 SSE 业务错误换号修复。
func aggregateCompletion(r io.Reader, model string, statusCode int, firstByteAt *time.Time) ([]byte, error) {
	var content, reasoning, role, respModel, respID, finish string
	var created int64
	var usage map[string]any
	// tool_calls arrive as streaming deltas: each chunk carries an index plus a
	// partial call (id/type/function.name on the first delta, argument text
	// fragments afterwards). Merge by index instead of appending raw fragments
	// so the folded completion holds whole calls.
	toolCalls := map[int]map[string]any{}
	var toolOrder []int
	var scanErr error

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		data := stripDataPrefix(scanner.Text())
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if msg := sseErrorFrame(data); msg != "" {
			return nil, fmt.Errorf("upstream %d: %s", statusCode, truncateRedacted(msg, 200))
		}
		if firstByteAt != nil && firstByteAt.IsZero() {
			*firstByteAt = time.Now()
		}
		if v, ok := chunk["id"].(string); ok && v != "" {
			respID = v
		}
		if v, ok := chunk["model"].(string); ok && v != "" {
			respModel = v
		}
		if v, ok := chunk["created"].(float64); ok {
			created = int64(v)
		}
		if v, ok := chunk["usage"].(map[string]any); ok {
			usage = v
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			choice, _ := c.(map[string]any)
			if delta, ok := choice["delta"].(map[string]any); ok {
				if v, ok := delta["role"].(string); ok && v != "" {
					role = v
				}
				if v, ok := delta["content"].(string); ok {
					content += v
				}
				if v, ok := delta["reasoning_content"].(string); ok {
					reasoning += v
				}
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for _, tc := range tcs {
						call, ok := tc.(map[string]any)
						if !ok {
							continue
						}
						idx := 0
						if v, ok := call["index"].(float64); ok {
							idx = int(v)
						}
						merged, seen := toolCalls[idx]
						if !seen {
							merged = map[string]any{"index": idx}
							toolCalls[idx] = merged
							toolOrder = append(toolOrder, idx)
						}
						mergeToolCallDelta(merged, call)
					}
				}
			}
			if v, ok := choice["finish_reason"].(string); ok && v != "" {
				finish = v
			}
		}
	}
	if err := scanner.Err(); err != nil {
		scanErr = err
	}
	// A mid-stream read failure means the folded completion is truncated. The
	// host discards the payload entirely when the plugin returns an error
	// (sdk/api/handlers executeWithPluginExecutor), so fail fast here instead
	// of assembling a partial completion nobody can safely consume.
	if scanErr != nil {
		return nil, fmt.Errorf("upstream stream read error: %w", scanErr)
	}

	message := map[string]any{"role": firstNonEmpty(role, "assistant"), "content": content}
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	if len(toolOrder) > 0 {
		sort.Ints(toolOrder)
		calls := make([]map[string]any, 0, len(toolOrder))
		for _, idx := range toolOrder {
			calls = append(calls, toolCalls[idx])
		}
		message["tool_calls"] = calls
	}
	if created == 0 {
		created = time.Now().Unix()
	}
	result := map[string]any{
		"id":     firstNonEmpty(respID, "chatcmpl-workbuddy"),
		"object": "chat.completion",
		// 2026-11-29：优先回显调用方请求的模型名，而不是上游自报的注册 ID。
		// 两者可以不同（config.yaml 别名 hy4flash-free vs 上游 hy4-flash-free），
		// 宿主拿响应 model 与 req.Model 逐字比对，不一致就持续刷
		// "upstream served model ... for requested model ..." 告警，并让
		// token-usage 面板的 model 列与别名列对不上。上游 ID 是实现细节，
		// 响应应回显调用方所请求的名字。respModel 仅作兜底：requested 为空时
		// （历史调用点/测试）仍用上游自报值，保持行为可预期。
		"created": created,
		"model":   firstNonEmpty(model, respModel),
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": firstNonEmpty(finish, "stop"),
		}},
	}
	if usage != nil {
		result["usage"] = usage
	}
	out, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// mergeToolCallDelta folds one streaming tool_call fragment into the merged
// call: scalar fields (id/type) are taken when first seen, function.name is
// concatenated (upstream may split it), and function.arguments text fragments
// are appended in arrival order.
func mergeToolCallDelta(merged, delta map[string]any) {
	for _, k := range []string{"id", "type"} {
		if _, present := merged[k]; !present {
			if v, ok := delta[k].(string); ok && v != "" {
				merged[k] = v
			}
		}
	}
	dfn, _ := delta["function"].(map[string]any)
	if dfn == nil {
		return
	}
	mfn, _ := merged["function"].(map[string]any)
	if mfn == nil {
		mfn = map[string]any{}
		merged["function"] = mfn
	}
	if v, ok := dfn["name"].(string); ok && v != "" {
		cur, _ := mfn["name"].(string)
		mfn["name"] = cur + v
	}
	if v, ok := dfn["arguments"].(string); ok && v != "" {
		cur, _ := mfn["arguments"].(string)
		mfn["arguments"] = cur + v
	}
}

// sseErrorFrame extracts the message from an OpenAI-convention in-stream
// error frame: data: {"error": {...}} or data: {"error": "..."}. The HTTP
// status of such a stream is 200 — the business failure rides inside the
// SSE body (production evidence: the Trae upstream carries quota/rate-limit
// failures this way; see traework stream 389/391). Returns "" for any
// non-error chunk so the hot path stays a single map lookup.
//
// 另识别上游顶层业务错误帧 `{"code":6004,"message":"..."}`。WorkBuddy 的
// 模型级限流与渠道满载在流式路径上以这种无 error 包裹的形态下发；不识别会
// 被 cleanChunkJSON 当作正常分片透传给客户端，既不记账也不换号。
// 最近修改时间：2026-09-06 17:00:00；改动原因：同步 traework 的 200 SSE 业务错误换号修复。
// 最近修改时间：2026-10-31；改动原因：补顶层业务码帧识别，避免拥堵帧被当正文透传。
func sseErrorFrame(content string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(content), &obj) != nil {
		return ""
	}
	v, present := obj["error"]
	if !present || v == nil {
		// 顶层业务码帧：没有 error 包裹，但对端已明确给出非零 code。
		// 只取 code 与 message，不递归展开嵌套 JSON —— workbuddy 侧暂无
		// 嵌套 message 的观测证据，引入展开会增加热路径开销。
		code := topLevelCodeText(obj)
		if code == "" || code == "0" {
			return ""
		}
		msg, _ := obj["message"].(string)
		if msg == "" {
			msg, _ = obj["msg"].(string)
		}
		if strings.TrimSpace(msg) == "" {
			return code
		}
		return code + ": " + msg
	}
	switch t := v.(type) {
	case map[string]any:
		msg, _ := t["message"].(string)
		if msg == "" {
			return ""
		}
		if code, _ := t["code"].(string); code != "" {
			return code + ": " + msg
		}
		return msg
	case string:
		return t
	}
	return ""
}

// topLevelCodeText 取出帧顶层 code 的文本形态。
//
// 上游同一业务码可能写成数字（6004 / 6004.0）或字符串（"6004"），统一归一为
// 去掉小数尾巴的字符串，供上层按业务码判定。缺省或非法时返回空串。
// [参数] obj：已解析的帧对象。
// [返回] 归一化后的 code 文本；不存在时为空串。
// 最近修改时间：2026-10-31；改动原因：新增，兼容 code 的数字/字符串两种书写。
func topLevelCodeText(obj map[string]any) string {
	switch v := obj["code"].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		// JSON 数字一律解成 float64：6004 会变成 6004.0，需去掉小数部分，
		// 否则后续按 "6004" 匹配全部落空。
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func stripDataPrefix(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "data:") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "data:"))
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
