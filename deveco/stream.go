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
		streamEmitError(streamID, err.Error())
		streamClose(streamID)
		return
	}
	defer stream.Close()
	defer releaseUpstreamSession(upstream, sa, modelFromStreamBody(body))
	// 逐帧转发：上游吐第一帧就推给宿主，不等整条流读完。
	// 旧实现先收齐全部分片再转发，会把首字延时拖到与总耗时相同。
	readErr := streamFrames(stream, func(chunk string) bool {
		if err := streamEmit(streamID, []byte(chunk)); err != nil {
			// 下游客户端已断开：停止读上游。
			return false
		}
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
	recordExecutorOutcome(req, nil)
	streamClose(streamID)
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
