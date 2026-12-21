package main

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现 executor 的流式路径。

// executorExecuteStream 处理流式推理请求。
// [参数] raw: 宿主请求 JSON。
// [返回] 含响应头的信封 JSON 与错误。
// 最近修改时间：2026-12-13 01:40:00；改动原因：流式路径接入三协议格式翻译。
func executorExecuteStream(raw []byte) ([]byte, error) {
	req, sa, chat, errDecode := decodeExecutorRequest(raw)
	if errDecode != nil {
		return nil, errDecode
	}
	streamID := streamIDOf(raw, req)
	mode, errMode := resolveGenerationMode(chat.Model)
	if errMode != nil {
		return nil, errMode
	}

	// 宿主思考档位接进生成模式：与非流式路径同一口径。
	mode = applyHostEffort(mode, chat.openaiBody)

	// 视频模型不接受图片输入：与非流式路径同一口径，直接报错而不是静默丢弃。
	if isVideoMode(mode) && len(chat.images) > 0 {
		return nil, errVideoImagesUnsupported
	}

	params := normalizeVideoParams(chat.VideoDuration, chat.VideoResolution, chat.VideoRatio)

	// 工具协议与视频参数并列注入：只有文本形态会真正带上工具。
	toolSpecs := toolSpecsForRequest(chat, mode)
	toolSection := toolPromptSection(toolSpecs)

	// 先算出折叠后要追加的固定段长度（视频参数要求、工具规则、重试纠正指令），
	// 让消息级裁剪把它们计入预算，保证追加后的完整提示词不超过上游字符上限。
	reserve := utf8.RuneCountInString(appendVideoParamHint("", mode, params)) +
		utf8.RuneCountInString(toolSection) +
		utf8.RuneCountInString(toolRetryHint)

	prompt, errPrompt := buildPromptWithReserve(chat.Messages, reserve)
	if errPrompt != nil {
		return nil, errPrompt
	}
	if strings.TrimSpace(prompt) == "" {
		if len(chat.images) == 0 {
			return nil, errNoSendableText
		}
		// 只有图片没有文本时补一句兜底提问，附件块仍会同时生效。
		prompt = imageOnlyPrompt
	}
	prompt = appendVideoParamHint(prompt, mode, params)
	prompt += toolSection

	// 同步收集模式：宿主未提供 stream_id 时一次性返回全部帧。
	run := streamRunParams{
		account:    sa,
		mode:       mode,
		resume:     chat.resumePointOf(),
		video:      params,
		chat:       chat,
		prompt:     prompt,
		images:     chat.images,
		toolSpecs:  toolSpecs,
		translator: newStreamTranslator(newTranslateParams(req, chat)),
	}
	if streamID == "" {
		return collectStreamResponse(run)
	}

	run.streamID = streamID
	go pumpCompletionStream(run)
	return okEnvelope(streamResponse{Headers: streamHeaders()})
}

// streamIDOf 取出宿主用于接收帧的流标识。
//
// stream_id 不在 pluginapi.ExecutorRequest 里（那是插件自己的信封字段），所以只能
// 从原始 JSON 里补一次最小解析。这里只解出这一个键，不碰 StorageJSON 等大字段。
// [参数] raw: 宿主请求 JSON；req: 已解析的宿主请求（可能为 nil）。
// [返回] 流标识，缺失时为空串。
// 最近修改时间：2026-11-21 13:32:00；改动原因：新增，替代对整份 raw 的二次解析。
func streamIDOf(raw []byte, req *pluginapi.ExecutorRequest) string {
	if req != nil && req.Metadata != nil {
		if v, ok := req.Metadata["stream_id"].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if len(raw) == 0 {
		return ""
	}
	var probe struct {
		StreamID string `json:"stream_id"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	return strings.TrimSpace(probe.StreamID)
}

// streamRunParams 是流式两条执行路径共用的入参。
// 最近修改时间：2026-12-13 05:20:00；改动原因：新增，收敛流式执行入参。
type streamRunParams struct {
	streamID   string
	account    *StoredAuth
	mode       generationMode
	resume     resumePoint
	video      videoParams
	chat       *chatRequest
	prompt     string
	images     []imageInput
	toolSpecs  []toolCallSpec
	translator *streamTranslator
}

// collectStreamResponse 在无宿主流标识时同步收集全部帧。
// [参数] params: 本次执行的入参。
// [返回] 含帧列表的信封 JSON 与错误。
// 最近修改时间：2026-12-13 05:20:00；改动原因：入参收敛为结构体。
func collectStreamResponse(run streamRunParams) ([]byte, error) {
	sa := run.account
	mode := run.mode
	resume := run.resume
	chat := run.chat
	prompt := run.prompt
	translator := run.translator
	params := run.video
	var chunks []pluginapi.ExecutorStreamChunk
	first := true
	// 带工具时把调用块从正文里摘出来，普通聊天不介入。
	filter := newToolStreamFilter(len(run.toolSpecs) > 0)
	// 回复正文累计：终止帧要据此估算本轮用量，缺了它 usage 会是零。
	var completion strings.Builder
	res, used, errRun := runWithFailover(failoverParams{
		Account: sa,
		Timeout: time.Duration(currentConfig().StreamTimeoutSeconds) * time.Second,
		Mode:    mode,
		Model:   chat.Model,
		Prompt:  prompt,
		Resume:  resume,
		Video:   params,
		Images:  run.images,
		// 额度耗尽提示被丢弃时清空已累计的帧与过滤状态，换号后的回答从干净状态重新开始。
		OnDiscard: func() {
			chunks = nil
			completion.Reset()
			filter = newToolStreamFilter(len(run.toolSpecs) > 0)
			first = true
		},
		OnDelta: func(delta string) {
			completion.WriteString(delta)
			text := filter.push(delta)
			if text == "" {
				return
			}
			payload := streamDelta(chat.Model, text, first)
			first = false
			chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
		},
	})
	if errRun != nil {
		return nil, errRun
	}
	// 1. 零调用兜底：这里的帧还没交给宿主，可以整段丢弃后按纠正指令重发一次。
	if needsToolRetry(run.toolSpecs, chat) {
		firstCalls, _ := parseToolCalls(res.Text)
		if len(firstCalls) == 0 {
			retryRes, retryUsed, errRetry := runWithFailover(failoverParams{
				Account: used,
				Timeout: time.Duration(currentConfig().StreamTimeoutSeconds) * time.Second,
				Mode:    mode,
				Model:   chat.Model,
				Prompt:  prompt + toolRetryHint,
				Resume:  resumePoint{},
				Video:   params,
				Images:  run.images,
			})
			if errRetry == nil {
				// 2. 重发没有增量回调，按整段重新过一遍过滤器，后续收尾逻辑不用区分来源。
				res = retryRes
				used = retryUsed
				chunks = nil
				completion.Reset()
				first = true
				filter = newToolStreamFilter(len(run.toolSpecs) > 0)
				text := filter.push(res.Text)
				if text != "" {
					chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamDelta(chat.Model, text, first)})
					first = false
				}
				completion.WriteString(res.Text)
			}
		}
	}
	// 视频成品只能异步回灌：确认轮的 SSE 只回一段「正在生成」的文本。
	if errVideo := ensureVideoAsset(used, mode, resume, res); errVideo != nil {
		return nil, errVideo
	}

	// 生成结果无法拆成增量：在流末尾单独发帧。
	for _, payload := range streamAssetFrames(chat.Model, res.Assets) {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
	}
	// 先把被扣住的正文补发，再按是否命中工具调用决定终止帧形态。
	restText, calls := filter.finish()
	if restText != "" {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamDelta(chat.Model, restText, first)})
		first = false
	}
	if len(calls) > 0 {
		if payload := streamToolCallFrames(chat.Model, calls); payload != nil {
			chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
		}
		// 工具调用收尾：finish_reason=tool_calls，客户端据此进入下一轮。
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamToolStopFrame(chat.Model, res.resumePointOf(), prompt, completion.String())})
	} else {
		// 终止帧：finish_reason=stop，宿主据此收尾；同时带上本轮用量。
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: streamStopFrameWithUsage(chat.Model, res.resumePointOf(), prompt, completion.String())})
	}

	// 1. 先把整条流翻译成客户端格式。
	chunks = translator.translateChunks(chunks)
	// 2. 再补终止帧。
	for _, frame := range translator.finish() {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: frame})
	}
	return okEnvelope(streamResponse{Headers: streamHeaders(), Chunks: chunks})
}

// pumpCompletionStream 后台读取上游并把每个增量转成客户端格式的帧推给宿主。
// [参数] params: 本次执行的入参。
// [返回] 无。
// 最近修改时间：2026-12-13 05:20:00；改动原因：入参收敛为结构体。
func pumpCompletionStream(run streamRunParams) {
	streamID := run.streamID
	sa := run.account
	mode := run.mode
	resume := run.resume
	chat := run.chat
	prompt := run.prompt
	translator := run.translator
	params := run.video
	defer streamClose(streamID)

	first := true
	// 带工具时把调用块从正文里摘出来，普通聊天不介入。
	filter := newToolStreamFilter(len(run.toolSpecs) > 0)
	// 回复正文累计：终止帧要据此估算本轮用量，缺了它 usage 会是零。
	var completion strings.Builder
	// 1. 零调用兜底只做一次：第一轮模型若直接给结论就丢弃重发，第二轮不再重试。
	maxAttempts := 1
	if needsToolRetry(run.toolSpecs, chat) {
		maxAttempts = 2
	}
	promptText := prompt
	resumeNow := resume
	var deferBuf strings.Builder
	// 额度提示守卫：正文开头像额度耗尽提示时先扣住，确认不是提示再放行。
	guard := newQuotaGuard()
	var res *completionResult
	var used *StoredAuth
	var errRun error
	// 重发前先留一份结果：第二次若被频控等原因打掉，宁可回到第一次的答复也别把回答丢掉。
	var backupRes *completionResult
	var backupUsed *StoredAuth
	for attempt := 0; attempt < maxAttempts; attempt++ {
		filter = newToolStreamFilter(len(run.toolSpecs) > 0)
		completion.Reset()
		deferBuf.Reset()
		first = true
		guard = newQuotaGuard()
		// 2. 延迟窗口：本轮还要判零调用，正文先扣住不下发，免得客户端提前把回合收掉。
		deferring := attempt+1 < maxAttempts
		res, used, errRun = runWithFailover(failoverParams{
			Account: sa,
			Timeout: time.Duration(currentConfig().StreamTimeoutSeconds) * time.Second,
			Mode:    mode,
			Model:   chat.Model,
			Prompt:  promptText,
			Resume:  resumeNow,
			Video:   params,
			Images:  run.images,
			// 额度提示这条尝试整段作废：已扣住/已累计的内容全部清掉，换号后的回答从干净状态开始。
			// first 不重置：已下发过帧时客户端已收到首帧，重置会让后续帧重复带 role。
			OnDiscard: func() {
				filter = newToolStreamFilter(len(run.toolSpecs) > 0)
				completion.Reset()
				deferBuf.Reset()
				guard = newQuotaGuard()
			},
			OnDelta: func(delta string) {
				completion.WriteString(delta)
				// 额度提示守卫：扣留期间不下发任何帧。
				released := guard.push(delta)
				if released == "" {
					return
				}
				// 延迟窗口内先攒着；攒够预算说明模型在正常作答，立刻放行并转实时。
				if deferring {
					deferBuf.WriteString(released)
					if deferBuf.Len() <= toolDeferLimit {
						return
					}
					deferring = false
					text := filter.push(deferBuf.String())
					deferBuf.Reset()
					if text == "" {
						return
					}
					payload := streamDelta(chat.Model, text, first)
					first = false
					translator.emit(streamID, payload)
					return
				}
				text := filter.push(released)
				if text == "" {
					return
				}
				payload := streamDelta(chat.Model, text, first)
				first = false
				translator.emit(streamID, payload)
			},
		})
		if errRun != nil {
			break
		}
		if attempt == 0 {
			backupRes = res
			backupUsed = used
		}
		// 流结束时守卫还扣着文本，说明开头可疑但整段没超上限：现在确认真不是额度提示，放行。
		if pending := guard.release(); pending != "" {
			if deferring {
				deferBuf.WriteString(pending)
			} else if text := filter.push(pending); text != "" {
				payload := streamDelta(chat.Model, text, first)
				first = false
				translator.emit(streamID, payload)
			}
		}
		if !deferring {
			break
		}
		// 4. 延迟窗口内结束：整段零调用就丢弃重发，否则把扣住的正文放出去。
		held := deferBuf.String()
		deferBuf.Reset()
		deferring = false
		callsHeld, _ := parseToolCalls(held)
		if len(callsHeld) == 0 && attempt+1 < maxAttempts {
			promptText = prompt + toolRetryHint
			resumeNow = resumePoint{}
			continue
		}
		text := filter.push(held)
		if text != "" {
			payload := streamDelta(chat.Model, text, first)
			first = false
			translator.emit(streamID, payload)
		}
		break
	}
	// 5. 重发失败时回退到第一次的答复：延迟窗口内没下发过正文，回退不会重复。
	if errRun != nil && backupRes != nil {
		res = backupRes
		used = backupUsed
		errRun = nil
		filter = newToolStreamFilter(len(run.toolSpecs) > 0)
		// 被丢弃尝试重置过累计正文，回退时必须把第一次答复重新计入，否则用量估算为零。
		completion.Reset()
		completion.WriteString(res.Text)
		text := filter.push(res.Text)
		if text != "" {
			if payload := streamDelta(chat.Model, text, first); payload != nil {
				translator.emit(streamID, payload)
			}
			first = false
		}
	}
	if errRun != nil {
		// 错误明细带上凭证级冷却字段。
		streamEmitErrorDetail(streamID, errRun.Error(), pluginabiErrorOf(errRun))
		return
	}
	// 视频成品异步回灌，失败时推给客户端。
	if errVideo := ensureVideoAsset(used, mode, resume, res); errVideo != nil {
		streamEmitError(streamID, errVideo.Error())
		return
	}

	// 收尾：先补思考内容（若有），再发生成结果，最后发终止帧。
	if res.Reasoning != "" {
		if payload, errMarshal := json.Marshal(streamChunk(chat.Model, res.ConversationID, map[string]any{"reasoning_content": res.Reasoning}, "")); errMarshal == nil {
			translator.emit(streamID, payload)
		}
	}
	for _, payload := range streamAssetFrames(chat.Model, res.Assets) {
		translator.emit(streamID, payload)
	}
	// 补发被扣住的正文，再按是否命中工具调用决定收尾形态。
	restText, calls := filter.finish()
	if restText != "" {
		if payload := streamDelta(chat.Model, restText, first); payload != nil {
			translator.emit(streamID, payload)
		}
		first = false
	}
	if len(calls) > 0 {
		if payload := streamToolCallFrames(chat.Model, calls); payload != nil {
			translator.emit(streamID, payload)
		}
		if payload := streamToolStopFrame(chat.Model, res.resumePointOf(), prompt, completion.String()); payload != nil {
			translator.emit(streamID, payload)
		}
	} else if payload := streamStopFrameWithUsage(chat.Model, res.resumePointOf(), prompt, completion.String()); payload != nil {
		translator.emit(streamID, payload)
	}
	// 终止帧：跨格式下由翻译器生成。
	for _, frame := range translator.finish() {
		_ = streamEmit(streamID, frame)
	}
}
