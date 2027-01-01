package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现直连执行路径：请求解码、模型与推理档位解析、非流式聚合与流式回推。

// directClientFactory 构造直连客户端；测试可替换为指向本进程测试服务的实现。
var directClientFactory = newDirectClient

// directExecInput 是直连执行请求的解析结果。
type directExecInput struct {
	req  *pluginapi.ExecutorRequest
	sa   *StoredAuth
	chat *chatRequest
	cf   clientFormat
}

// directExecPrepared 是一次直连执行已经解析好的运行参数。
type directExecPrepared struct {
	client *directClient
	sa     *StoredAuth
	chat   *chatRequest
	cf     clientFormat
	model  directModel
	effort string
	prompt string
	cfg    Config
}

// decodeDirectExecutorRequest 解析宿主执行请求、账号、客户端格式与 OpenAI 形态请求体。
// [参数] raw: 宿主请求 JSON。
// [返回] 解析结果与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，替代旧命令行请求分流入口。
func decodeDirectExecutorRequest(raw []byte) (*directExecInput, error) {
	if len(raw) == 0 {
		return nil, errDirectAuthMissing
	}
	var req pluginapi.ExecutorRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, fmt.Errorf("解析执行请求失败：%w", errUnmarshal)
	}
	sa, errAuth := resolveExecutionAuth(&req)
	if errAuth != nil {
		return nil, errAuth
	}
	if errValidate := validateDirectAccount(sa); errValidate != nil {
		return nil, errValidate
	}
	cf := resolveClientFormat(&req)
	payload, errTranslate := translateRequestToOpenAI(&req, cf)
	if errTranslate != nil {
		return nil, errTranslate
	}
	chat := &chatRequest{}
	if len(payload) > 0 {
		if errUnmarshal := json.Unmarshal(payload, chat); errUnmarshal != nil {
			return nil, fmt.Errorf("解析请求体失败：%w", errUnmarshal)
		}
	}
	chat.openaiBody = payload
	if chat.Model == "" {
		chat.Model = req.Model
	}
	if len(chat.Messages) == 0 {
		return nil, fmt.Errorf("请求中没有 messages")
	}
	return &directExecInput{req: &req, sa: sa, chat: chat, cf: cf}, nil
}

// prepareDirectExecution 解析模型目录、模型别名、推理强度与提示词。
// [参数] ctx: 上下文；input: 解析后的执行请求。
// [返回] 执行参数与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连模型目录刷新与请求参数准备。
func prepareDirectExecution(ctx context.Context, input *directExecInput) (*directExecPrepared, error) {
	if input == nil || input.sa == nil || input.chat == nil {
		return nil, fmt.Errorf("直连执行请求不完整")
	}
	cfg := currentConfig()
	catalog, errCatalog := refreshDirectModelCatalog(ctx, input.sa)
	if errCatalog != nil {
		if len(catalog) == 0 {
			return nil, errCatalog
		}
		log.Printf("[doubao] 模型目录刷新失败，使用上次成功目录：%v", errCatalog)
	}
	modelName := strings.TrimSpace(input.chat.Model)
	var selected directModel
	if modelName == "" {
		for _, entry := range catalog {
			if entry.IsDefault {
				selected = entry
				break
			}
		}
		if selected.ID == "" && len(catalog) > 0 {
			selected = catalog[0]
		}
	} else {
		resolved, ok := resolveDirectModel(modelName, catalog)
		if !ok {
			return nil, fmt.Errorf("不支持的模型 %q：豆包模型目录中未找到", modelName)
		}
		selected = resolved
	}
	if selected.ID == "" {
		return nil, fmt.Errorf("豆包模型目录为空")
	}
	prompt, errPrompt := buildPromptWithReserve(input.chat.Messages, 0)
	if errPrompt != nil {
		return nil, errPrompt
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errNoSendableText
	}
	return &directExecPrepared{
		client: directClientFactory(),
		sa:     input.sa,
		chat:   input.chat,
		cf:     input.cf,
		model:  selected,
		effort: resolveDirectEffort(input.chat.ReasoningEffort, cfg.DefaultEffort, selected),
		prompt: prompt,
		cfg:    cfg,
	}, nil
}

// resolveDirectEffort 按请求、配置与模型默认顺序选出有效推理档位。
// [参数] requested: 客户端请求档位；cfgDefault: 配置默认档位；model: 选中的模型。
// [返回] 推理档位名称；均无效时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，推理强度取值收敛。
func resolveDirectEffort(requested, cfgDefault string, model directModel) string {
	candidates := []string{requested, cfgDefault, model.DefaultEffort}
	for _, candidate := range candidates {
		effort := strings.ToLower(strings.TrimSpace(candidate))
		if directEffortNumber(effort) == 0 {
			continue
		}
		if len(model.Efforts) == 0 || directEffortInList(effort, model.Efforts) {
			return effort
		}
	}
	return strings.ToLower(strings.TrimSpace(model.DefaultEffort))
}

// directResponseModel 返回响应里展示的模型名。
// [参数] chat: 客户端请求；model: 实际选中的模型目录条目。
// [返回] 非空模型名。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，缺省模型名补齐。
func directResponseModel(chat *chatRequest, model directModel) string {
	if chat != nil && strings.TrimSpace(chat.Model) != "" {
		return strings.TrimSpace(chat.Model)
	}
	return modelIDPrefix + modelAliasForDirect(model)
}

// executorExecuteDirect 执行直连非流式请求并返回客户端格式响应。
// [参数] input: 解析后的执行请求。
// [返回] 宿主响应信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连聚合响应。
func executorExecuteDirect(input *directExecInput) ([]byte, error) {
	cfg := currentConfig()
	ctx, cancel := context.WithTimeout(context.Background(), directTimeoutFromSeconds(cfg.TimeoutSeconds, 120))
	defer cancel()
	prepared, errPrepare := prepareDirectExecution(ctx, input)
	if errPrepare != nil {
		return nil, errPrepare
	}
	result, errRun := prepared.client.chatStream(ctx, directChatOptions{
		Cookie:   prepared.sa.CookieHeader,
		Device:   directDeviceForAccount(prepared.sa),
		Model:    prepared.model,
		Effort:   prepared.effort,
		Prompt:   prepared.prompt,
		MaxBytes: prepared.cfg.MaxOutputBytes,
	})
	if errRun != nil {
		return nil, errRun
	}
	modelName := directResponseModel(input.chat, prepared.model)
	resp := buildChatCompletion(modelName, result.Text, result.Thinking, result.ConversationID, prepared.prompt)
	body, errMarshal := json.Marshal(resp)
	if errMarshal != nil {
		return nil, errMarshal
	}
	body = translateResponseToClient(newTranslateParams(input.req, input.chat), body)
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: body,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	})
}

// executorExecuteStreamDirect 执行直连流式请求。
// [参数] input: 解析后的执行请求；streamID: 宿主流标识。
// [返回] 流式响应信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连流式与同步收集两条路径共用事件转换。
func executorExecuteStreamDirect(input *directExecInput, streamID string) ([]byte, error) {
	cfg := currentConfig()
	timeout := directTimeoutFromSeconds(cfg.StreamTimeoutSeconds, 600)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	prepared, errPrepare := prepareDirectExecution(ctx, input)
	if errPrepare != nil {
		cancel()
		return nil, errPrepare
	}
	translator := newStreamTranslator(newTranslateParams(input.req, input.chat))
	if streamID == "" {
		defer cancel()
		return collectDirectStreamResponse(ctx, prepared, input, translator)
	}
	go pumpDirectStream(streamID, ctx, cancel, prepared, input, translator)
	return okEnvelope(streamResponse{Headers: streamHeaders()})
}

// collectDirectStreamResponse 同步收集直连流式帧。
// [参数] ctx: 上下文；prepared: 执行参数；input: 执行请求；translator: 格式翻译器。
// [返回] 含帧列表的信封与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，无 stream_id 时一次性回帧。
func collectDirectStreamResponse(ctx context.Context, prepared *directExecPrepared, input *directExecInput, translator *streamTranslator) ([]byte, error) {
	var chunks []pluginapi.ExecutorStreamChunk
	var completion strings.Builder
	first := true
	modelName := directResponseModel(input.chat, prepared.model)
	result, errRun := prepared.client.chatStream(ctx, directChatOptions{
		Cookie:   prepared.sa.CookieHeader,
		Device:   directDeviceForAccount(prepared.sa),
		Model:    prepared.model,
		Effort:   prepared.effort,
		Prompt:   prepared.prompt,
		MaxBytes: prepared.cfg.MaxOutputBytes,
		OnText: func(delta string) {
			completion.WriteString(delta)
			if payload := streamDelta(modelName, delta, first); payload != nil {
				first = false
				chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
			}
		},
		OnThought: func(delta string) {
			if payload := streamThinkingDelta(modelName, delta, first); payload != nil {
				first = false
				chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
			}
		},
	})
	if errRun != nil {
		return nil, errRun
	}
	if completion.Len() == 0 && result.Text != "" {
		if payload := streamDelta(modelName, result.Text, first); payload != nil {
			first = false
			chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
		}
	}
	resume := resumePoint{ConversationID: result.ConversationID}
	if payload := streamStopFrameWithUsage(modelName, resume, prepared.prompt, result.Text); payload != nil {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
	}
	chunks = translator.translateChunks(chunks)
	for _, frame := range translator.finish() {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: frame})
	}
	return okEnvelope(streamResponse{Headers: streamHeaders(), Chunks: chunks})
}

// pumpDirectStream 后台执行直连对话并把流式帧推给宿主。
// [参数] streamID: 宿主流标识；ctx: 上下文；cancel: 取消函数；prepared: 执行参数；input: 执行请求；translator: 格式翻译器。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，后台流式推送与错误明细上报。
func pumpDirectStream(streamID string, ctx context.Context, cancel context.CancelFunc, prepared *directExecPrepared, input *directExecInput, translator *streamTranslator) {
	defer cancel()
	defer streamClose(streamID)
	first := true
	var completion strings.Builder
	modelName := directResponseModel(input.chat, prepared.model)
	result, errRun := prepared.client.chatStream(ctx, directChatOptions{
		Cookie:   prepared.sa.CookieHeader,
		Device:   directDeviceForAccount(prepared.sa),
		Model:    prepared.model,
		Effort:   prepared.effort,
		Prompt:   prepared.prompt,
		MaxBytes: prepared.cfg.MaxOutputBytes,
		OnText: func(delta string) {
			completion.WriteString(delta)
			if payload := streamDelta(modelName, delta, first); payload != nil {
				first = false
				translator.emit(streamID, payload)
			}
		},
		OnThought: func(delta string) {
			if payload := streamThinkingDelta(modelName, delta, first); payload != nil {
				first = false
				translator.emit(streamID, payload)
			}
		},
	})
	if errRun != nil {
		markDirectAuthInvalidOnLoginError(prepared.sa, errRun)
		mapped := normalizeExecutorError(errRun)
		message := errRun.Error()
		if mapped != nil {
			message = mapped.Error()
		}
		streamEmitErrorDetail(streamID, message, pluginabiErrorOf(mapped))
		return
	}
	if completion.Len() == 0 && result.Text != "" {
		if payload := streamDelta(modelName, result.Text, first); payload != nil {
			first = false
			translator.emit(streamID, payload)
		}
	}
	resume := resumePoint{ConversationID: result.ConversationID}
	if payload := streamStopFrameWithUsage(modelName, resume, prepared.prompt, result.Text); payload != nil {
		translator.emit(streamID, payload)
	}
	for _, frame := range translator.finish() {
		_ = streamEmit(streamID, frame)
	}
}

// markDirectAuthInvalidOnLoginError 在上游判定登录失效时标记账号待重新登录。
// [参数] sa: 当前账号；err: 执行错误。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连登录失效落盘标记。
func markDirectAuthInvalidOnLoginError(sa *StoredAuth, err error) {
	if sa == nil || err == nil {
		return
	}
	var apiErr *directAPIError
	if !errors.As(err, &apiErr) || apiErr == nil || !apiErr.LoginRequired {
		return
	}
	if errMark := markAccountAuthInvalidByID(sa.AuthID, true); errMark != nil {
		log.Printf(directMarkInvalidLogFormat, sa.AuthID, errMark)
	}
}
