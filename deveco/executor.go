package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// executorStreamResponse 是 executor.execute_stream 的同步回包形态。
//
// SDK 的 ExecutorStreamResponse.Chunks 是 channel，无法 JSON 序列化，
// 宿主在 ABI 侧消费的是分片列表（与 coze / lobster 一致）。
type executorStreamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executorStreamRequest 是 execute_stream 的请求体。
type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	StreamID string `json:"stream_id,omitempty"`
}

// resolveRequestPayload 取出本次要转发的请求体。
//
// [参数] req 宿主执行请求。
// [返回] []byte 请求体；error 无可用请求体。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增执行器请求体解析。
func resolveRequestPayload(req pluginapi.ExecutorRequest) ([]byte, error) {
	if len(req.Payload) > 0 {
		return req.Payload, nil
	}
	if len(req.OriginalRequest) > 0 {
		return req.OriginalRequest, nil
	}
	return nil, errEmptyRequestPayload
}

// prepareExecution 校验并准备一次上游调用。
//
// [参数] req 宿主执行请求。
// [返回] *storedAuth 凭据；[]byte 请求体；error 失败原因。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增执行器前置校验。
func prepareExecution(req pluginapi.ExecutorRequest) (*storedAuth, []byte, error) {
	if modelExcluded(req.Model) {
		return nil, nil, fmt.Errorf("model_excluded: %s 已被插件配置排除，拒绝转发", req.Model)
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, nil, err
	}
	payload, err := resolveRequestPayload(req)
	if err != nil {
		return nil, nil, err
	}
	body, err := prepareModelPayload(payload, req.Model)
	if err != nil {
		return nil, nil, fmt.Errorf("decode request body: %w", err)
	}
	return sa, body, nil
}

// handleExecExecute 处理非流式执行。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增非流式推理代理。
//
// 非流式端点直接返回普通 chat.completion JSON，
// 因此这里按普通 JSON 读取，不做 lobster 式的 SSE 聚合。
func handleExecExecute(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, body, err := prepareExecution(req)
	if err != nil {
		return nil, err
	}
	if gated := gateReply(req, ""); gated != nil {
		return gated.Raw, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), currentConfig().requestTimeout())
	defer cancel()
	upstream := newClient(currentConfig())
	completion, err := upstream.postChatJSON(ctx, sa, nonStreamChatPath, body)
	if err != nil {
		recordExecutorOutcome(req, err)
		return nil, executorErrorEnvelope(err)
	}
	if businessErr := decodeStreamError(string(completion)); businessErr != nil {
		recordExecutorOutcome(req, businessErr)
		return nil, executorErrorEnvelope(businessErr)
	}
	releaseUpstreamSession(upstream, sa, req.Model)
	recordExecutorOutcome(req, nil)
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: completion,
		Headers: jsonHeaders(),
	})
}

// releaseUpstreamSession 释放上游的并发槽位。
//
// [参数] upstream 上游客户端；sa 凭据；model 模型 id。
// [返回] 无。
// 最近修改时间：2026-12-13 09:25:00；改动原因：非流式推理结束后释放槽位。
//
// 上游按账号限制并发槽位，不释放会让账号在若干次请求后被判定为占用。
// 释放失败不阻断本次结果：槽位泄漏只影响并发容量，不影响输出内容。
func releaseUpstreamSession(upstream *client, sa *storedAuth, model string) {
	if upstream == nil || sa == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := upstream.releaseSession(ctx, sa, model); err != nil {
		logWarn("failed to release the upstream session slot", map[string]any{
			"model": model,
			"error": truncate(err.Error(), 200),
		})
	}
}

// handleExecStream 处理流式执行。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增流式推理代理。
func handleExecStream(raw []byte) ([]byte, error) {
	var req executorStreamRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, body, err := prepareExecution(req.ExecutorRequest)
	if err != nil {
		return nil, err
	}
	if gated := gateReply(req.ExecutorRequest, req.StreamID); gated != nil {
		return gated.Raw, nil
	}
	if strings.TrimSpace(req.StreamID) == "" {
		chunks, errCollect := collectStream(sa, body)
		if errCollect != nil {
			recordExecutorOutcome(req.ExecutorRequest, errCollect)
			return nil, executorErrorEnvelope(errCollect)
		}
		recordExecutorOutcome(req.ExecutorRequest, nil)
		return okEnvelope(executorStreamResponse{Headers: sseHeaders(), Chunks: chunks})
	}
	go pumpStream(pumpStreamParams{
		StreamID: req.StreamID,
		Auth:     sa,
		Body:     body,
		Request:  req.ExecutorRequest,
	})
	return okEnvelope(executorStreamResponse{Headers: sseHeaders()})
}

// resolveModelForLog 返回用于日志的模型标识。
//
// [参数] req 宿主执行请求。
// [返回] string：模型标识。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增执行器日志辅助。
func resolveModelForLog(req pluginapi.ExecutorRequest) string {
	if trimmed := strings.TrimSpace(req.Model); trimmed != "" {
		return trimmed
	}
	return "<unspecified>"
}

// sseHeaders 返回 SSE 响应头。
//
// [参数] 无。
// [返回] http.Header：响应头。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增响应头构造。
func sseHeaders() http.Header {
	header := http.Header{}
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	return header
}

// jsonHeaders 返回 JSON 响应头。
//
// [参数] 无。
// [返回] http.Header：响应头。
// 最近修改时间：2026-12-13 05:15:00；改动原因：新增响应头构造。
func jsonHeaders() http.Header {
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	return header
}
