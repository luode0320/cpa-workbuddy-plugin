package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// streamTimeout 是流式请求的整体上限。
//
// 流式响应的时长由客户端决定，不能用普通请求的 request_timeout 一刀切；
// 但也不能无限等待，否则下游断开后上游连接会一直挂着。
const streamTimeout = 30 * time.Minute

// pumpStreamParams 是流式转发所需的全部输入。
type pumpStreamParams struct {
	// StreamID 是宿主持有的流 id。
	StreamID string
	// Auth 是本次使用的凭据。
	Auth *storedAuth
	// Body 是转发给上游的请求体。
	Body []byte
	// Request 是宿主下发的执行请求，用于记录模型级冷却结果。
	Request pluginapi.ExecutorRequest
}

// pumpStream 读取上游 SSE 并把清洗后的分片推给宿主持有的流。
//
// [参数] params 流式转发的全部输入。
// [返回] 无。
// 最近修改时间：2026-12-13 23:45:00；改动原因：新增模型级冷却记录。
func pumpStream(params pumpStreamParams) {
	streamID := params.StreamID
	sa := params.Auth
	body := params.Body
	req := params.Request
	ctx, cancel := context.WithTimeout(context.Background(), streamTimeout)
	defer cancel()
	upstream := newClient(currentConfig())
	stream, err := upstream.postChatStream(ctx, sa, body)
	if err != nil {
		recordExecutorOutcome(req, err)
		// 网关 5xx 的正文是整段 HTML 错误页，直接下发会让客户端收到一串标签。
		streamEmitError(streamID, streamFailureMessage(err))
		streamClose(streamID)
		return
	}
	defer stream.Close()
	defer releaseUpstreamSession(upstream, sa, modelFromStreamBody(body))
	// 逐帧转发：上游吐第一帧就推给宿主，不等整条流读完。
	// 旧实现先收齐全部分片再转发，会把首字延时拖到与总耗时相同。
	//
	// emitted 统计真正推给宿主的帧数，downstreamGone 标记下游是否已断开：
	// 两者共同决定「上游零产出」这条分支，判据见 shouldFailEmptyStream。
	emitted := 0
	downstreamGone := false
	readErr := streamFrames(stream, func(chunk string) bool {
		if err := streamEmit(streamID, []byte(chunk)); err != nil {
			// 下游客户端已断开：停止读上游。
			downstreamGone = true
			return false
		}
		emitted++
		return true
	})
	if readErr != nil {
		// 上游流没读完就断了：这次请求是失败的，不能记成成功。
		// 记成成功会让用量面板显示「成功」、不触发模型级冷却，
		// 下一轮继续打同一个已经坏掉的上游。
		logWarn("upstream stream read failed", map[string]any{
			"error": truncate(readErr.Error(), 200),
		})
		recordExecutorOutcome(req, readErr)
		streamEmitError(streamID, readErr.Error())
		streamClose(streamID)
		return
	}
	if shouldFailEmptyStream(readErr, emitted, downstreamGone) {
		// 上游把流正常关掉了，却一帧输出都没有。
		//
		// 旧实现走到这里会 recordExecutorOutcome(req, nil)：既把「账号 × 模型」
		// 的失败计数清零（等于把刚坏掉的账号当成健康），又把这次请求当成功结束，
		// 生产实测至少 8 条这样的记录，其 latency/ttft 与宿主的 empty_stream 逐一吻合。
		//
		// 刻意不发 streamEmitError，理由经宿主源码逐条核对：
		//   1. 宿主自己在 readStreamBootstrap 之后按「流关闭且零 payload」
		//      判 empty_stream，产生的是 typed 错误
		//      &Error{Code:"empty_stream", Message:..., Retryable:true}；
		//   2. 插件发出的错误帧经 host_callbacks.go 的 callHostStreamEmit
		//      被转成 fmt.Errorf("%s", req.Error)，Code 与 Retryable 全部丢失；
		//   3. Retryable 并不参与宿主重试判据——isRequestRetryRoundError 只看
		//      状态码（403/408/429/500/502/503/504）与瞬时传输关键词，
		//      empty_stream 两者都不命中，所以发错误帧换不来任何一次重试；
		//   4. 但 Retryable 会随错误响应下发客户端（handlers 层 retryable 字段），
		//      发错误帧等于把原本的 retryable:true 降级成 false，是真实回归。
		//
		// 因此这里只做插件侧记账，流行为保持原样，让宿主继续走它自己的判定。
		logWarn("upstream stream produced no output", map[string]any{
			"error": errUpstreamEmptyStream.Error(),
		})
		recordExecutorOutcome(req, errUpstreamEmptyStream)
		streamClose(streamID)
		return
	}
	recordExecutorOutcome(req, nil)
	streamClose(streamID)
}

// shouldFailEmptyStream 判定一次流式转发是否属于「上游零产出」。
//
// 判据与宿主严格对齐：宿主 readStreamBootstrap 只看有没有收到 payload，
// 流关闭且一帧 payload 都没有就判 empty_stream 失败，与上游是否发过
// [DONE] / event: done 无关。插件这边同样只认「成功推给宿主的帧数」。
//
// 三种终止形态的归属：
//   - 上游零输出后正常关闭（无论有没有终止帧）：emitted == 0 → 记为失败；
//   - 上游有输出后正常关闭：[readErr] 为空且 emitted > 0 → 记为成功；
//   - 下游客户端先断开：downstreamGone 为真 → 不是上游的错，不记为失败，
//     也不记为成功（冷却保持原状），避免把客户端取消算成上游故障。
//
// 判定结果只影响插件侧的冷却记账与日志，不改变推给宿主的帧：
// 宿主仍会按它自己的规则把「流关闭且零 payload」判成 empty_stream，
// 重复发错误帧会把这条 typed 错误的 retryable 语义降级，理由见 pumpStream。
//
// [参数] readErr 流读取错误；emitted 已成功推给宿主的帧数；downstreamGone 下游是否断开。
// [返回] bool：是否应记为上游零产出失败。
// 最近修改时间：2026-12-14 21:40:00；改动原因：判定收窄为插件侧记账，不再改流行为。
func shouldFailEmptyStream(readErr error, emitted int, downstreamGone bool) bool {
	if readErr != nil {
		// 读取出错由调用方按截断流处理，不重复判定。
		return false
	}
	if downstreamGone {
		return false
	}
	return emitted == 0
}

// streamFailureMessage 生成随流下发的失败文案。
//
// 网关 5xx 的正文是 nginx 生成的整段 HTML 错误页，直接下发会让客户端
// 收到一串 `<html><head><title>502 Bad Gateway</title>...` 标签；
// 这里统一换成一句可读文案，原始正文只留在插件日志里。
//
// [参数] err 上游返回的错误。
// [返回] string：可读文案。
// 最近修改时间：2026-12-21 21:20:00；改动原因：5xx 不再把 HTML 错误页透传给客户端。
func streamFailureMessage(err error) string {
	if err == nil {
		return ""
	}
	if isGlobalTransientFailure(err) {
		return msgUpstreamTransient
	}
	return truncate(err.Error(), 200)
}

// modelFromStreamBody 取出请求体里的模型 id，用于释放对应的上游槽位。
//
// [参数] body 请求体字节。
// [返回] string：模型 id；解析失败时为空串。
// 最近修改时间：2026-12-13 09:30:00；改动原因：新增流式路径的槽位释放。
func modelFromStreamBody(body []byte) string {
	var obj struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &obj) != nil {
		return ""
	}
	return strings.TrimSpace(obj.Model)
}

// collectStream 把上游 SSE 收成离散分片，用于宿主没有下发流 id 的同步路径。
//
// [参数] sa 凭据；body 请求体。
// [返回] []pluginapi.ExecutorStreamChunk 分片列表；error 失败原因。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式推理收集。
func collectStream(sa *storedAuth, body []byte) ([]pluginapi.ExecutorStreamChunk, error) {
	ctx, cancel := context.WithTimeout(context.Background(), streamTimeout)
	defer cancel()
	upstream := newClient(currentConfig())
	stream, err := upstream.postChatStream(ctx, sa, body)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	defer releaseUpstreamSession(upstream, sa, modelFromStreamBody(body))
	frames := scanStreamFrames(stream)
	chunks := make([]pluginapi.ExecutorStreamChunk, 0, len(frames))
	for _, frame := range frames {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: []byte(frame)})
	}
	return chunks, nil
}
