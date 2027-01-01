package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 本文件实现宿主流式通道的写入与 OpenAI 帧构造。
//
// 宿主的流式 RPC 是「请求/响应」形态：插件在 executor.execute_stream 里立即返回
// 响应头，随后通过 host.stream.emit 逐帧回推，最后 host.stream.close 收尾。
// 帧内容是 OpenAI chat.completion.chunk JSON，SSE 的 "data: " 分帧由宿主添加。

// resumePoint 是会话续接点；命令行路径不携带续接点，保留零值结构供流式帧 API 复用。
type resumePoint struct {
	// ConversationID 是会话 id。
	ConversationID string
	// SectionID 是分节 id。
	SectionID string
	// MessageIndex 是消息序号。
	MessageIndex int64
}

// isZero 判断续接点是否为空。
// [参数] 无。
// [返回] 三个字段全空时返回 true。
// 最近修改时间：2027-01-01 20:20:00；改动原因：从已删除旧完成模块迁入最小续接点类型。
func (r resumePoint) isZero() bool {
	return strings.TrimSpace(r.ConversationID) == "" && strings.TrimSpace(r.SectionID) == "" && r.MessageIndex == 0
}

// streamHeaders 返回流式响应的标准头。
// [参数] 无。
// [返回] 响应头。
// 最近修改时间：2026-10-17；改动原因：新增，流式响应头。
func streamHeaders() http.Header {
	h := http.Header{}
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	return h
}

// streamEmit 向宿主推送一个流式帧。
// [参数] streamID: 宿主流标识；payload: 帧内容。
// [返回] 推送错误；客户端已断开时由宿主返回错误。
// 最近修改时间：2026-10-17；改动原因：新增，宿主流写入。
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return fmt.Errorf("缺少 stream id")
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	_, errCall := hostCall(pluginabi.MethodHostStreamEmit, body)
	return errCall
}

// streamEmitError 向宿主发送流式错误终止信号。
// [参数] streamID: 宿主流标识；message: 错误说明。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，流式错误上报。
func streamEmitError(streamID, message string) {
	streamEmitErrorDetail(streamID, message, nil)
}

// streamEmitErrorDetail 推送流内错误，可选带上结构化错误明细。
//
// error_detail 是宿主 v8.1.x 的契约字段：宿主从它读 HTTPStatus、
// RetryAfterSeconds 与 CredentialScoped，用来决定这次流式失败该不该冷却
// 整个凭据。少了它，凭证级风控在流式路径上完全失效。
// [参数] streamID: 宿主流标识；message: 错误文本；detail: 结构化错误明细，可为 nil。
// [返回] 无。
// 最近修改时间：2026-12-12 22:40:00；改动原因：新增，流式路径透传凭证级字段。
func streamEmitErrorDetail(streamID, message string, detail *pluginabi.Error) {
	if streamID == "" {
		return
	}
	body, _ := json.Marshal(streamErrorPayload(streamID, message, detail))
	_, _ = hostCall(pluginabi.MethodHostStreamEmit, body)
}

// streamErrorPayload 构造流式错误的载荷。
//
// 路载字段名与宿主 v8.1.x 的 rpcStreamEmitRequest / rpcStreamCloseRequest
// 一致：error_detail 是结构化错误对象，存在时优先于纯文本 error。
// [参数] streamID: 宿主流标识；message: 错误文本；detail: 结构化错误明细，可为 nil。
// [返回] 跽荷对象。
// 最近修改时间：2026-12-12 23:20:00；改动原困效件构造与推送解耧。
func streamErrorPayload(streamID, message string, detail *pluginabi.Error) map[string]any {
	payload := map[string]any{"stream_id": streamID, "error": message}
	if detail != nil {
		payload["error_detail"] = detail
	}
	return payload
}

// streamClose 关闭宿主流。
//
// 每条流必须且只能关闭一次：未关闭会泄漏宿主侧资源，重复关闭会被宿主忽略但
// 仍属调用方缺陷。
// [参数] streamID: 宿主流标识。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，流式收尾。
func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID})
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}

// streamDelta 构造一个文本增量帧。
//
// 首帧带 role=assistant：OpenAI 客户端据此初始化消息对象，缺失会导致部分 SDK
// 渲染异常；后续帧不再重复该字段。
// [参数] model: 客户端请求的模型名；delta: 文本增量；first: 是否首帧。
// [返回] 帧 JSON；序列化失败时返回 nil。
// 最近修改时间：2026-10-17；改动原因：新增，增量帧构造。
func streamDelta(model, delta string, first bool) []byte {
	body := map[string]any{"content": delta}
	if first {
		body["role"] = "assistant"
	}
	payload, errMarshal := json.Marshal(streamChunk(model, "", body, ""))
	if errMarshal != nil {
		return nil
	}
	return payload
}

// streamStopFrame 构造终止帧。
//
// 终止帧是整条流里唯一能带续接点的位置：增量帧在文本到达时就发出去了，那时
// 聚合还没完成，取不到 section_id 与 message_index。视频两段式必须靠这三个
// 字段续接（次轮 agent_mode / conversation_mode / model_item_key 全留空，上游
// 只认续接点），缺一个就变成一条孤立的新消息。2026-11-17 生产实测：改之前
// 每帧的 conversation_id 都是空串，客户端根本发不出确认轮。
// [参数] model: 模型名；resume: 本次回复的续接点（零值时只写 conversation_id）。
// [返回] 帧 JSON；序列化失败时返回 nil。
// 最近修改时间：2026-11-17 22:45:00；改动原因：终止帧带上完整续接点，流式视频两段式才能续接。
func streamStopFrame(model string, resume resumePoint) []byte {
	chunk := streamChunk(model, resume.ConversationID, map[string]any{}, "stop")
	attachResumePoint(chunk, resume)
	payload, errMarshal := json.Marshal(chunk)
	if errMarshal != nil {
		return nil
	}
	return payload
}

// streamStopFrameWithUsage 构造带用量的终止帧。
//
// 为什么要单独一个入口：宿主的流式用量统计有一条硬门槛——
// 帧里没有 "usage" 这个键，整个 usage 解析分支会被整体跳过，
// 于是这次请求在 token-usage-tracker 里是「零 Token」，
// 而实际上下游已经产生了消耗。终止帧是整条流里唯一带总结算结果的位置，
// 用量必须落在这一帧上。
//
// 用量取自插件既有的估算口径（上游网页端不返回真实用量），
// 并标记 estimated:true 供消费方与实测值区分。
// [参数] model: 模型名；resume: 续接点；prompt: 本轮提示词；completion: 本轮回复正文。
// [返回] 帧 JSON；序列化失败时返回 nil。
// 最近修改时间：2026-12-14 01:40:00；改动原因：新增，终止帧补用量，供宿主用量统计识别。
func streamStopFrameWithUsage(model string, resume resumePoint, prompt, completion string) []byte {
	chunk := streamChunk(model, resume.ConversationID, map[string]any{}, "stop")
	attachResumePoint(chunk, resume)
	chunk["usage"] = estimateUsage(prompt, completion)
	payload, errMarshal := json.Marshal(chunk)
	if errMarshal != nil {
		return nil
	}
	return payload
}

// streamThinkingDelta 构造思考增量帧。
// [参数] model: 客户端模型名；delta: 思考增量；first: 是否首帧。
// [返回] 帧 JSON；序列化失败时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：从旧命令行执行模块迁入流式思考帧构造。
func streamThinkingDelta(model, delta string, first bool) []byte {
	body := map[string]any{"reasoning_content": delta}
	if first {
		body["role"] = "assistant"
	}
	payload, errMarshal := json.Marshal(streamChunk(model, "", body, ""))
	if errMarshal != nil {
		return nil
	}
	return payload
}
