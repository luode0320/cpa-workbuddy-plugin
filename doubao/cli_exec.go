package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件把账号独立的命令行执行接入三协议执行入口。

// cliExecInput 是命令行执行请求的解析结果。
type cliExecInput struct {
	req  *pluginapi.ExecutorRequest
	sa   *StoredAuth
	chat *chatRequest
	cf   clientFormat
}

// cliExecPrepared 是一次命令行执行已经解析好的运行参数。
type cliExecPrepared struct {
	binaryPath string
	profileDir string
	modelID    string
	effort     string
	prompt     string
	workDir    string
	cleanup    func()
	cfg        Config
}

// decodeCLIExecutorRequest 判断请求是否属于命令行账号并解析请求。
// [参数] raw: 宿主请求 JSON。
// [返回] 解析结果、是否命中命令行路径与错误。
// 最近修改时间：2027-01-01 18:57:00；改动原因：新增，三协议入口先按账号结构分流命令行路径。
func decodeCLIExecutorRequest(raw []byte) (*cliExecInput, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var req pluginapi.ExecutorRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, false, nil
	}
	if !requestUsesCLIProfile(&req) {
		return nil, false, nil
	}
	sa, errAuth := resolveExecutionAuth(&req)
	if errAuth != nil {
		return nil, true, errAuth
	}
	if errValidate := validateCLIAccount(sa); errValidate != nil {
		return nil, true, errValidate
	}
	cf := resolveClientFormat(&req)
	payload, errTranslate := translateRequestToOpenAI(&req, cf)
	if errTranslate != nil {
		return nil, true, errTranslate
	}
	chat := &chatRequest{}
	if len(payload) > 0 {
		if errUnmarshal := json.Unmarshal(payload, chat); errUnmarshal != nil {
			return nil, true, fmt.Errorf("解析请求体失败：%w", errUnmarshal)
		}
	}
	chat.openaiBody = payload
	if chat.Model == "" {
		chat.Model = req.Model
	}
	if len(chat.Messages) == 0 {
		return nil, true, fmt.Errorf("请求中没有 messages")
	}
	return &cliExecInput{req: &req, sa: sa, chat: chat, cf: cf}, true, nil
}

// requestUsesCLIProfile 判断请求账号是否带有命令行数据目录。
// [参数] req: 宿主执行请求。
// [返回] 命中命令行账号时返回 true。
// 最近修改时间：2027-01-01 18:57:00；改动原因：新增，旧 Cookie 账号继续走过渡路径。
func requestUsesCLIProfile(req *pluginapi.ExecutorRequest) bool {
	if req == nil {
		return false
	}
	if len(req.StorageJSON) > 0 {
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal == nil {
			return strings.TrimSpace(sa.ProfileDir) != ""
		}
		return false
	}
	authID := strings.TrimSuffix(strings.TrimSpace(req.AuthID), ".json")
	if authID == "" {
		return false
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return false
	}
	for _, account := range accounts {
		if account.AuthID == authID {
			return strings.TrimSpace(account.ProfileDir) != ""
		}
	}
	return false
}

// prepareCLIExecution 解析命令行路径、模型目录、提示词与空工作目录。
// [参数] ctx: 上下文；input: 解析后的执行请求。
// [返回] 执行参数与错误。
// 最近修改时间：2027-01-01 19:10:00；改动原因：每次执行独立创建空工作目录，避免跨请求共享可写目录。
func prepareCLIExecution(ctx context.Context, input *cliExecInput) (*cliExecPrepared, error) {
	if input == nil || input.sa == nil || input.chat == nil {
		return nil, fmt.Errorf("命令行执行请求不完整")
	}
	cfg := currentConfig()
	profileDir, errProfile := profileDirForAccount(input.sa)
	if errProfile != nil {
		return nil, errProfile
	}
	binaryPath, errBin := locateCLIBinary(cfg)
	if errBin != nil {
		return nil, errBin
	}
	catalog, errCatalog := refreshModelCatalog(ctx, binaryPath, profileDir)
	if errCatalog != nil {
		if len(catalog) == 0 {
			return nil, errCatalog
		}
		log.Printf("[doubao] 模型目录刷新失败，使用上次成功目录：%v", errCatalog)
	}
	modelRequest := strings.TrimSpace(input.chat.Model)
	modelID := ""
	if modelRequest == "" {
		for _, entry := range catalog {
			if entry.IsDefault {
				modelID = entry.ID
				break
			}
		}
		if modelID == "" && len(catalog) > 0 {
			modelID = catalog[0].ID
		}
	} else {
		resolved, ok := resolveModelAlias(modelRequest, catalog)
		if !ok {
			return nil, fmt.Errorf("不支持的模型 %q：命令行模型目录中未找到", modelRequest)
		}
		modelID = resolved
	}
	if modelID == "" {
		return nil, fmt.Errorf("命令行模型目录为空")
	}
	prompt, errPrompt := buildPromptWithReserve(input.chat.Messages, 0)
	if errPrompt != nil {
		return nil, errPrompt
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errNoSendableText
	}
	baseDir := strings.TrimSpace(cfg.CLIWorkdir)
	if baseDir != "" {
		if errMkdir := os.MkdirAll(baseDir, 0o700); errMkdir != nil {
			return nil, fmt.Errorf(errPrepareCLIWorkdir, errMkdir)
		}
	}
	created, errTemp := os.MkdirTemp(baseDir, "doubao-cli-work-*")
	if errTemp != nil {
		return nil, fmt.Errorf("创建空工作目录失败：%w", errTemp)
	}
	workDir := created
	cleanup := func() { _ = os.RemoveAll(created) }
	return &cliExecPrepared{
		binaryPath: binaryPath,
		profileDir: profileDir,
		modelID:    modelID,
		effort:     strings.TrimSpace(cfg.DefaultEffort),
		prompt:     prompt,
		workDir:    workDir,
		cleanup:    cleanup,
		cfg:        cfg,
	}, nil
}

// oneShotRequestForCLI 构造一次性执行请求。
// [参数] prepared: 执行参数；input: 执行请求；timeout: 总超时；idleTimeout: 流式空闲超时；onText: 文本回调；onThinking: 思考回调。
// [返回] 一次性执行请求。
// 最近修改时间：2027-01-01 22:00:00；改动原因：接入流式空闲超时字段。
func oneShotRequestForCLI(prepared *cliExecPrepared, input *cliExecInput, timeout, idleTimeout time.Duration, onText, onThinking func(string)) oneShotRequest {
	return oneShotRequest{
		BinaryPath:     prepared.binaryPath,
		WorkDir:        prepared.workDir,
		XDGDataHome:    prepared.profileDir,
		Model:          prepared.modelID,
		Effort:         prepared.effort,
		PermissionMode: prepared.cfg.PermissionMode,
		Prompt:         prepared.prompt,
		Timeout:        timeout,
		IdleTimeout:    idleTimeout,
		MaxOutputBytes: prepared.cfg.MaxOutputBytes,
		OnText:         onText,
		OnThinking:     onThinking,
	}
}

// executorExecuteCLI 执行命令行非流式请求。
// [参数] input: 解析后的执行请求。
// [返回] 宿主响应信封与错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：非流式路径显式关闭空闲超时。
func executorExecuteCLI(input *cliExecInput) ([]byte, error) {
	ctx := context.Background()
	prepared, errPrepare := prepareCLIExecution(ctx, input)
	if errPrepare != nil {
		return nil, errPrepare
	}
	defer prepared.cleanup()
	timeout := time.Duration(prepared.cfg.TimeoutSeconds) * time.Second
	result, errRun := runOneShot(ctx, oneShotRequestForCLI(prepared, input, timeout, 0, nil, nil))
	if errRun != nil {
		return nil, errRun
	}
	answer := result.Text
	if answer == "" {
		answer = result.FinalText
	}
	resp := buildChatCompletion(input.chat.Model, answer, result.Thinking, "", prepared.prompt)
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

// executorExecuteStreamCLI 执行命令流式请求。
// [参数] input: 解析后的执行请求；streamID: 宿主流标识。
// [返回] 流式响应信封与错误。
// 最近修改时间：2027-01-01 18:57:00；改动原因：新增，流式与同步收集两条路径共用事件转换。
func executorExecuteStreamCLI(input *cliExecInput, streamID string) ([]byte, error) {
	ctx := context.Background()
	prepared, errPrepare := prepareCLIExecution(ctx, input)
	if errPrepare != nil {
		return nil, errPrepare
	}
	translator := newStreamTranslator(newTranslateParams(input.req, input.chat))
	if streamID == "" {
		defer prepared.cleanup()
		return collectCLIStreamResponse(ctx, prepared, input, translator)
	}
	go pumpCLIStream(streamID, ctx, prepared, input, translator)
	return okEnvelope(streamResponse{Headers: streamHeaders()})
}

// collectCLIStreamResponse 同步收集命令行流式帧。
// [参数] ctx: 上下文；prepared: 执行参数；input: 执行请求；translator: 格式翻译器。
// [返回] 含帧列表的信封与错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：流式同步收集路径接入空闲超时。
func collectCLIStreamResponse(ctx context.Context, prepared *cliExecPrepared, input *cliExecInput, translator *streamTranslator) ([]byte, error) {
	var chunks []pluginapi.ExecutorStreamChunk
	var completion strings.Builder
	first := true
	timeout := time.Duration(prepared.cfg.StreamTimeoutSeconds) * time.Second
	idleTimeout := time.Duration(prepared.cfg.TimeoutSeconds) * time.Second
	result, errRun := runOneShot(ctx, oneShotRequestForCLI(prepared, input, timeout, idleTimeout,
		func(delta string) {
			completion.WriteString(delta)
			if payload := streamDelta(input.chat.Model, delta, first); payload != nil {
				first = false
				chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
			}
		},
		func(delta string) {
			if payload := streamThinkingDelta(input.chat.Model, delta, first); payload != nil {
				first = false
				chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
			}
		},
	))
	if errRun != nil {
		return nil, errRun
	}
	answer := result.Text
	if answer == "" {
		answer = result.FinalText
	}
	if completion.Len() == 0 && answer != "" {
		if payload := streamDelta(input.chat.Model, answer, first); payload != nil {
			first = false
			chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
		}
	}
	if payload := streamStopFrameWithUsage(input.chat.Model, resumePoint{}, prepared.prompt, answer); payload != nil {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: payload})
	}
	chunks = translator.translateChunks(chunks)
	for _, frame := range translator.finish() {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: frame})
	}
	return okEnvelope(streamResponse{Headers: streamHeaders(), Chunks: chunks})
}

// pumpCLIStream 后台执行命令并把流式帧推给宿主。
// [参数] streamID: 宿主流标识；ctx: 上下文；prepared: 执行参数；input: 执行请求；translator: 格式翻译器。
// [返回] 无。
// 最近修改时间：2027-01-01 22:00:00；改动原因：后台流式路径接入空闲超时。
func pumpCLIStream(streamID string, ctx context.Context, prepared *cliExecPrepared, input *cliExecInput, translator *streamTranslator) {
	defer streamClose(streamID)
	defer prepared.cleanup()
	first := true
	var completion strings.Builder
	timeout := time.Duration(prepared.cfg.StreamTimeoutSeconds) * time.Second
	idleTimeout := time.Duration(prepared.cfg.TimeoutSeconds) * time.Second
	result, errRun := runOneShot(ctx, oneShotRequestForCLI(prepared, input, timeout, idleTimeout,
		func(delta string) {
			completion.WriteString(delta)
			if payload := streamDelta(input.chat.Model, delta, first); payload != nil {
				first = false
				translator.emit(streamID, payload)
			}
		},
		func(delta string) {
			if payload := streamThinkingDelta(input.chat.Model, delta, first); payload != nil {
				first = false
				translator.emit(streamID, payload)
			}
		},
	))
	if errRun != nil {
		streamEmitErrorDetail(streamID, errRun.Error(), pluginabiErrorOf(errRun))
		return
	}
	answer := result.Text
	if answer == "" {
		answer = result.FinalText
	}
	if completion.Len() == 0 && answer != "" {
		if payload := streamDelta(input.chat.Model, answer, first); payload != nil {
			first = false
			translator.emit(streamID, payload)
		}
	}
	if payload := streamStopFrameWithUsage(input.chat.Model, resumePoint{}, prepared.prompt, answer); payload != nil {
		translator.emit(streamID, payload)
	}
	for _, frame := range translator.finish() {
		_ = streamEmit(streamID, frame)
	}
}

// streamThinkingDelta 构造思考增量帧。
// [参数] model: 客户端模型名；delta: 思考增量；first: 是否首帧。
// [返回] 帧 JSON；序列化失败时返回 nil。
// 最近修改时间：2027-01-01 18:57:00；改动原因：新增，按 OpenAI reasoning_content 字段输出思考增量。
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
