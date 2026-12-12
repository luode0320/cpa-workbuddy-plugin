package main

import (
	"bufio"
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

// pumpStream 读取上游 SSE 并把清洗后的分片推给宿主持有的流。
//
// [参数] streamID 宿主流 id；sa 凭据；body 请求体。
// [返回] 无。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式推理转发。
func pumpStream(streamID string, sa *storedAuth, body []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), streamTimeout)
	defer cancel()
	upstream := newClient(currentConfig())
	stream, err := upstream.postChatStream(ctx, sa, body)
	if err != nil {
		streamEmitError(streamID, err.Error())
		streamClose(streamID)
		return
	}
	defer stream.Close()
	defer releaseUpstreamSession(upstream, sa, modelFromStreamBody(body))
	for _, chunk := range scanStreamFrames(stream) {
		if err := streamEmit(streamID, []byte(chunk)); err != nil {
			// 下游客户端已断开：停止读上游。
			return
		}
	}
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

// scanStreamFrames 读取一条 SSE 流并返回可直接转发的分片。
//
// [参数] stream 上游流。
// [返回] []string：分片正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增 SSE 分帧读取。
//
// 上游实测是 5 个 data 块加一个 [DONE]；这里按 data: 前缀取正文，
// 并丢掉空值 delta 字段，避免严格 OpenAI 客户端拒绝。
func scanStreamFrames(stream interface{ Read([]byte) (int, error) }) []string {
	frames := make([]string, 0, 16)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			// event: done 与 data: [DONE] 同为终止信号，必须立即退出读取循环，
			// 否则会死等在 Keep-Alive 空闲连接上直到上游超时。
			if strings.Contains(strings.ToLower(line), "done") {
				break
			}
			continue
		}
		payload := stripDataPrefix(line)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		if err := decodeStreamError(payload); err != nil {
			frames = append(frames, errorFrame(err))
			continue
		}
		cleaned := cleanChunkJSON(payload)
		if cleaned == "" {
			continue
		}
		frames = append(frames, "data: "+cleaned+"\n\n")
	}
	return frames
}

// stripDataPrefix 去掉 SSE 的 data: 前缀。
//
// [参数] s 原始行。
// [返回] string：正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增 SSE 前缀处理。
func stripDataPrefix(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "data:") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "data:"))
	}
	return s
}

// cleanChunkJSON 丢掉空值字段，避免严格客户端拒绝。
//
// [参数] s 一帧正文。
// [返回] string：清洗后的正文；无法解析时原样返回。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式分帧清洗。
func cleanChunkJSON(s string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) != nil {
		return s
	}
	for _, key := range []string{"usage", "service_tier"} {
		if value, ok := obj[key]; ok && value == nil {
			delete(obj, key)
		}
	}
	choices, ok := obj["choices"].([]any)
	if !ok {
		return s
	}
	for _, item := range choices {
		choice, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		delta, isDelta := choice["delta"].(map[string]any)
		if !isDelta {
			continue
		}
		for key, value := range delta {
			if isEmptyValue(value) {
				delete(delta, key)
			}
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return s
	}
	return string(out)
}

// errorFrame 把上游业务错误包成一帧 SSE 错误。
//
// [参数] err 上游错误。
// [返回] string：SSE 帧正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式错误帧构造。
func errorFrame(err error) string {
	payload, marshalErr := json.Marshal(map[string]any{
		"error": map[string]any{"message": err.Error()},
	})
	if marshalErr != nil {
		return "data: {}\n\n"
	}
	return "data: " + string(payload) + "\n\n"
}
