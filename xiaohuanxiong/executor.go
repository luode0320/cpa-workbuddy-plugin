// executor.go 实现宿主 executor 四个分支：标识、一次性执行、流式执行与 token 估算。
// 请求体构造负责模型校验、max_tokens 自适应与思考档位归一，流式路径复用 stream.go 的即时终止扫描。
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// defaultExecutorModel 是客户端未指定模型或指定别名时使用的上游默认模型。
	defaultExecutorModel = "sn-deepseek-v4-1-flash-1214"
	// executorModelAliasChat 是客户端通用对话别名。
	executorModelAliasChat = "raccoon-chat"
	// executorModelAliasChatML 是客户端多模态对话别名。
	executorModelAliasChatML = "raccoon-chat-ml"
	// headerClientSessionID 是客户端透传会话标识的首选请求头。
	headerClientSessionID = "X-Session-Id"
	// headerClientConversationID 是客户端透传会话标识的备用请求头。
	headerClientConversationID = "X-Conversation-Id"
	// headerClientSessionAlt 是客户端透传会话标识的第二备用请求头。
	headerClientSessionAlt = "Session-Id"
	// headerClientTurnID 是客户端透传轮次标识的请求头。
	headerClientTurnID = "X-Turn-Id"
	// upstreamErrorBodyLimit 是读取上游错误体的字节上限。
	upstreamErrorBodyLimit = 64 << 10
	// executorStreamTimeout 是执行器流式路径的总超时时间。
	executorStreamTimeout = 10 * time.Minute
	// streamAcceptHeader 是对上游对话请求声明的 Accept 取值。
	streamAcceptHeader = "application/json, text/event-stream"
	// sessionIDHashHexLen 是内容派生会话标识截取的十六进制长度。
	sessionIDHashHexLen = 16
	// sessionIDPrefix 是内容派生会话标识的前缀。
	sessionIDPrefix = "xhx-session-"
	// titleMaxRunes 是会话标题的最大字符数。
	titleMaxRunes = 20
	// upstreamMessageRoleUser 是用户消息角色名。
	upstreamMessageRoleUser = "user"
	// upstreamMessageRoleAssistant 是助手消息角色名。
	upstreamMessageRoleAssistant = "assistant"
	// metadataSessionID 是宿主元数据中的会话标识键。
	metadataSessionID = "session_id"
	// metadataConversationID 是宿主元数据中的会话标识备用键。
	metadataConversationID = "conversation_id"
	// metadataSessionKey 是宿主元数据中的会话键。
	metadataSessionKey = "session_key"
	// metadataTurnID 是宿主元数据中的轮次标识键。
	metadataTurnID = "turn_id"
	// turnIDFallbackMask 是随机源失败时混入时间戳的掩码。
	turnIDFallbackMask = 8
)

// errUnknownModel 表示客户端请求的模型不在模型目录与兜底规格表中。
var errUnknownModel = errors.New("unknown model")

// sessionHeaderKeys 是会话标识请求头的优先级顺序。
var sessionHeaderKeys = []string{headerClientSessionID, headerClientConversationID, headerClientSessionAlt}

// sessionMetadataKeys 是会话标识元数据键的优先级顺序。
var sessionMetadataKeys = []string{metadataSessionID, metadataConversationID, metadataSessionKey}

// sessionBodyKeys 是会话标识请求体键的优先级顺序。
var sessionBodyKeys = []string{"conversation_id", "conversationId", "session_id", "session_key", "prompt_cache_key"}

// sessionInfo 描述上游会话请求头需要的会话标识、轮次标识与标题。
type sessionInfo struct {
	// SessionID 是写入 X-RACCOON-Session-ID 的会话标识。
	SessionID string
	// TurnID 是写入 X-RACCOON-Turn-ID 的轮次标识。
	TurnID string
	// Title 是写入 X-RACCOON-Title 的会话标题。
	Title string
}

// streamResponse 是流式执行返回给宿主的头分片与同步分片集合。
type streamResponse struct {
	// Headers 是流式响应头。
	Headers http.Header `json:"headers,omitempty"`
	// Chunks 是同步模式下的流式分片集合。
	Chunks []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executorStreamRequest 是宿主流式执行请求，含异步流标识与回调标识。
type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	// StreamID 是异步宿主流标识，为空时走同步分片返回。
	StreamID string `json:"stream_id,omitempty"`
	// HostCallbackID 是宿主回调标识。
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// executorIdentifier 返回 executor.identifier 的 provider 标识。
// [参数] 无。
// [返回] identifierResponse：identifier 固定为 xiaohuanxiong。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现 executor.identifier 分支。
func executorIdentifier() identifierResponse {
	return identifierResponse{Identifier: providerName}
}

// resolveExecutorModel 归一模型别名并在调用上游前校验模型已知性。
// [参数] requested：客户端请求的模型标识；sa：账号凭据。
// [返回] string：上游模型标识；modelSpec：模型规格；error：未知模型时包装 errUnknownModel。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现未知模型本地报错且不外呼。
func resolveExecutorModel(requested string, sa *storedAuth) (string, modelSpec, error) {
	name := strings.TrimSpace(requested)
	if name == "" || strings.EqualFold(name, executorModelAliasChat) || strings.EqualFold(name, executorModelAliasChatML) {
		name = defaultExecutorModel
	}
	if spec, ok := lookupModelSpec(sa, name); ok {
		return name, spec, nil
	}
	return "", modelSpec{}, fmt.Errorf("%w: %s", errUnknownModel, name)
}

// parseExecutorAuth 解析宿主传入的凭据存储 JSON。
// [参数] req：宿主执行器请求。
// [返回] *storedAuth：凭据文档；error：存储为空或缺少访问令牌时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 建立执行器凭据解析入口。
func parseExecutorAuth(req pluginapi.ExecutorRequest) (*storedAuth, error) {
	return parseStoredAuth(req.StorageJSON)
}

// executorFailoverAuthID 返回执行器请求对应的失败记账账号键，优先取宿主传入 AuthID，缺失时回退凭据里的 UserID。
// [参数] req：宿主执行器请求；sa：已解析的账号凭据。
// [返回] string：用于失败冷却记账的账号键，均为空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 让 executor 失败与成功分支都能定位到冷却状态键。
func executorFailoverAuthID(req pluginapi.ExecutorRequest, sa *storedAuth) string {
	if strings.TrimSpace(req.AuthID) != "" {
		return strings.TrimSpace(req.AuthID)
	}
	if sa != nil {
		return strings.TrimSpace(sa.UserID)
	}
	return ""
}

// rawExecutorBody 返回宿主请求中的原始请求体字节，优先取 Payload。
// [参数] req：宿主执行器请求。
// [返回] []byte：原始请求体；error：无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一 Payload 与 OriginalRequest 取值。
func rawExecutorBody(req pluginapi.ExecutorRequest) []byte {
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		return req.Payload
	}
	return req.OriginalRequest
}

// extractReasoningEffort 从请求体中提取思考档位，兼容 reasoning_effort 与 thinking 开关两种写法。
// [参数] body：反序列化后的请求体 map。
// [返回] string：档位字样，未指定时为空串；关闭思考返回 disabled。
// 最近修改时间：2026-12-21；改动原因：TASK-04 判定请求是否处于思考模式。
func extractReasoningEffort(body map[string]any) string {
	if value, ok := body["reasoning_effort"].(string); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	if thinking, ok := body["thinking"].(map[string]any); ok {
		kind, _ := thinking["type"].(string)
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case thinkingTypeEnabled:
			return effortLevelHigh
		case thinkingTypeDisabled:
			return thinkingTypeDisabled
		}
	}
	return ""
}

// buildExecutorRequest 构造上游请求体：校验模型、裁决 max_tokens、归一思考档位并强制流式与用量回传。
// [参数] req：宿主执行器请求；sa：账号凭据。
// [返回] []byte：上游请求体 JSON；string：上游模型标识；modelSpec：模型规格；error：解析或校验失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现请求体构造与 max_tokens 自适应。
func buildExecutorRequest(req pluginapi.ExecutorRequest, sa *storedAuth) ([]byte, string, modelSpec, error) {
	rawBody := rawExecutorBody(req)
	if len(bytes.TrimSpace(rawBody)) == 0 {
		return nil, "", modelSpec{}, fmt.Errorf("empty executor request payload")
	}
	body := map[string]any{}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, "", modelSpec{}, fmt.Errorf("decode executor request: %w", err)
	}
	requested := strings.TrimSpace(req.Model)
	if value, ok := body["model"].(string); ok && strings.TrimSpace(value) != "" {
		requested = strings.TrimSpace(value)
	}
	upstreamModel, spec, err := resolveExecutorModel(requested, sa)
	if err != nil {
		return nil, "", modelSpec{}, err
	}
	effort := extractReasoningEffort(body)
	reasoningOn := effort != "" && !isOffLevel(strings.ToLower(effort))
	normalizeMaxTokensInPlace(body, spec, reasoningOn)
	delete(body, "reasoning_effort")
	delete(body, "thinking")
	delete(body, "conversation_id")
	delete(body, "conversationId")
	delete(body, "prompt_cache_key")
	body["model"] = upstreamModel
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	if normalized := normalizeReasoning(upstreamModel, effort); normalized.Thinking != nil || normalized.ReasoningEffort != "" {
		if normalized.Thinking != nil {
			body["thinking"] = normalized.Thinking
		}
		if normalized.ReasoningEffort != "" {
			body["reasoning_effort"] = normalized.ReasoningEffort
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, "", modelSpec{}, fmt.Errorf("encode executor request: %w", err)
	}
	return encoded, upstreamModel, spec, nil
}

// metadataString 读取宿主元数据中的字符串值。
// [参数] metadata：宿主元数据 map；key：键名。
// [返回] string：去空白后的字符串值，缺失或非字符串时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 抽取会话与轮次元数据。
func metadataString(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	value, ok := metadata[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

// lastUserContentText 返回请求消息中最后一条用户消息的文本内容。
// [参数] body：反序列化后的请求体 map。
// [返回] string：最后一条用户消息文本，缺失时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 为内容派生会话标识提供种子。
func lastUserContentText(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	for idx := len(messages) - 1; idx >= 0; idx-- {
		msg, ok := messages[idx].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if !strings.EqualFold(strings.TrimSpace(role), upstreamMessageRoleUser) {
			continue
		}
		if text := strings.TrimSpace(contentText(msg["content"])); text != "" {
			return text
		}
	}
	return ""
}

// trimTitleRunes 按字符数截断会话标题，不追加省略号。
// [参数] title：原始标题；maxRunes：最大字符数。
// [返回] string：截断后的标题。
// 最近修改时间：2026-12-21；改动原因：TASK-04 对齐 EXT-01 的标题 20 字符截断。
func trimTitleRunes(title string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(title))
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes])
}

// firstUserTitle 从请求消息中提取首条用户消息作为会话标题。
// [参数] body：反序列化后的请求体 map。
// [返回] string：合并空白并截断后的标题，缺失时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 对齐 EXT-01 的 titleOf 口径。
func firstUserTitle(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if !strings.EqualFold(strings.TrimSpace(role), upstreamMessageRoleUser) {
			continue
		}
		text := strings.TrimSpace(contentText(msg["content"]))
		if text == "" {
			continue
		}
		return trimTitleRunes(strings.Join(strings.Fields(text), " "), titleMaxRunes)
	}
	return ""
}

// newTurnID 生成 8-4-4-4-12 形态的随机轮次标识。
// [参数] 无。
// [返回] string：轮次标识字符串。
// 最近修改时间：2026-12-21；改动原因：TASK-04 对齐 EXT-01 的 NewTurnID 形态。
func newTurnID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		now := time.Now().UnixNano()
		for idx := range buf {
			buf[idx] = byte(now >> (8 * (idx % turnIDFallbackMask)))
		}
	}
	hexText := hex.EncodeToString(buf)
	return hexText[0:8] + "-" + hexText[8:12] + "-" + hexText[12:16] + "-" + hexText[16:20] + "-" + hexText[20:32]
}

// extractSessionInfo 从请求头、元数据与请求体中提取上游会话请求头所需信息。
// [参数] req：宿主执行器请求；rawBody：原始请求体字节。
// [返回] sessionInfo：会话标识、轮次标识与标题。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现 DEC-07 会话粘性标识提取。
func extractSessionInfo(req pluginapi.ExecutorRequest, rawBody []byte) sessionInfo {
	body := map[string]any{}
	if len(bytes.TrimSpace(rawBody)) > 0 {
		_ = json.Unmarshal(rawBody, &body)
	}
	sessionID := ""
	for _, name := range sessionHeaderKeys {
		if value := strings.TrimSpace(req.Headers.Get(name)); value != "" {
			sessionID = value
			break
		}
	}
	if sessionID == "" {
		for _, key := range sessionMetadataKeys {
			if value := metadataString(req.Metadata, key); value != "" {
				sessionID = value
				break
			}
		}
	}
	if sessionID == "" {
		for _, key := range sessionBodyKeys {
			if value, ok := body[key].(string); ok && strings.TrimSpace(value) != "" {
				sessionID = strings.TrimSpace(value)
				break
			}
		}
	}
	if sessionID == "" {
		sum := sha256.Sum256([]byte(lastUserContentText(body)))
		sessionID = sessionIDPrefix + hex.EncodeToString(sum[:])[:sessionIDHashHexLen]
	}
	turnID := strings.TrimSpace(req.Headers.Get(headerClientTurnID))
	if turnID == "" {
		turnID = metadataString(req.Metadata, metadataTurnID)
	}
	if turnID == "" {
		turnID = newTurnID()
	}
	title := firstUserTitle(body)
	if title == "" {
		title = pluginDisplayName
	}
	return sessionInfo{SessionID: sessionID, TurnID: turnID, Title: title}
}

// jsonResponseHeaders 返回 JSON 响应的基础响应头。
// [参数] 无。
// [返回] http.Header：Content-Type 为 application/json 的响应头。
// 最近修改时间：2026-12-21；改动原因：TASK-04 为一次性执行与 token 估算提供响应头。
func jsonResponseHeaders() http.Header {
	headers := http.Header{}
	headers.Set(headerContentType, jsonContentType)
	return headers
}

// newUpstreamChatRequest 构造上游对话补全请求，写入认证头、指纹头、会话头与团队组织头。
// [参数] ctx：请求上下文；sa：账号凭据；body：上游请求体 JSON；info：会话信息。
// [返回] *http.Request：可发送的上游请求；error：请求构造失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现上游对话请求头组装。
func newUpstreamChatRequest(ctx context.Context, sa *storedAuth, body []byte, info sessionInfo) (*http.Request, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil stored auth")
	}
	endpoint := strings.TrimRight(upstreamBaseURL, "/") + chatCompletionsPath
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	fp := currentFingerprint()
	deviceID := firstNonEmptyString(strings.TrimSpace(sa.DeviceID), deriveDeviceID(sa.UserID))
	httpReq.Header.Set(headerContentType, jsonContentType)
	httpReq.Header.Set(headerAccept, streamAcceptHeader)
	httpReq.Header.Set(headerUserAgent, userAgentValue(fp))
	httpReq.Header.Set(headerAuthorization, "Bearer "+strings.TrimSpace(sa.AccessToken))
	applyClientHeaders(httpReq, fp, deviceID)
	applySessionHeaders(httpReq, info.SessionID, info.TurnID, info.Title, defaultCallKind)
	if isTeam(sa.OfficeIdentity) {
		httpReq.Header.Set(headerOrgCode, strings.TrimSpace(sa.OfficeIdentity))
	}
	return httpReq, nil
}

// newExecutorStreamClient 返回用于流式读取的上游客户端，关闭总超时但保留响应头超时。
// [参数] 无。
// [返回] *http.Client：可长时间读取流式响应的客户端。
// 最近修改时间：2026-12-21；改动原因：TASK-04 流式路径禁止总超时截断长响应。
func newExecutorStreamClient() *http.Client {
	client := newUpstreamClient(0)
	client.Timeout = 0
	return client
}

// upstreamErrorMessage 从上游错误响应体提取业务码与文案，供 TASK-10 分类与错误回传。
// [参数] status：HTTP 状态码；body：错误响应体字节。
// [返回] string：包含业务码与文案的描述文本。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一上游错误体解析。
func upstreamErrorMessage(status int, body []byte) string {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err == nil && obj != nil {
		code := codeFieldText(obj["code"])
		if code == "" {
			code = codeFieldText(obj["error_code"])
		}
		message := firstNonEmptyString(jsonStringValue(obj["msg"]), jsonStringValue(obj["message"]), errorFieldText(obj["error"]))
		switch {
		case code != "" && message != "":
			return "code=" + code + " " + message
		case message != "":
			return message
		case code != "":
			return "code=" + code
		}
	}
	if text := strings.TrimSpace(string(body)); text != "" {
		return text
	}
	return fmt.Sprintf("http status %d", status)
}

// popStreamChunk 按客户端入口格式把上游载荷包装为宿主流式分片。
// [参数] payload：上游 JSON 载荷；sseFramed：是否需要补写 data: 前缀。
// [返回] []byte：写入宿主流式分片的字节副本。
// 最近修改时间：2026-12-21；改动原因：TASK-04 统一同步与异步流式分片格式。
func popStreamChunk(payload []byte, sseFramed bool) []byte {
	if sseFramed {
		framed := make([]byte, 0, len(streamFrameDataPrefix)+len(payload))
		framed = append(framed, streamFrameDataPrefix...)
		framed = append(framed, payload...)
		return framed
	}
	return append([]byte(nil), payload...)
}

// collectExecutorStream 同步读取上游流式响应并收集为宿主分片集合，同时记录失败冷却与成功清零。
// [参数] req：宿主执行器请求；sa：账号凭据；body：上游请求体；info：会话信息；sseFramed：是否需要补写 SSE 前缀；upstreamModel：上游模型名。
// [返回] []pluginapi.ExecutorStreamChunk：流式分片集合；error：上游失败、错误帧或读取失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-10 在同步流式分支接入失败冷却与成功清零。
func collectExecutorStream(req pluginapi.ExecutorRequest, sa *storedAuth, body []byte, info sessionInfo, sseFramed bool, upstreamModel string) ([]pluginapi.ExecutorStreamChunk, error) {
	authID := executorFailoverAuthID(req, sa)
	ctx, cancel := context.WithTimeout(context.Background(), executorStreamTimeout)
	defer cancel()
	httpReq, err := newUpstreamChatRequest(ctx, sa, body, info)
	if err != nil {
		return nil, err
	}
	resp, err := newExecutorStreamClient().Do(httpReq)
	if err != nil {
		recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamErrorBodyLimit))
		recordAccountFailureForModel(authID, upstreamModel, resp.StatusCode, string(errBody))
		return nil, fmt.Errorf("upstream %d: %s", resp.StatusCode, redactErrorMessage(upstreamErrorMessage(resp.StatusCode, errBody)))
	}
	var chunks []pluginapi.ExecutorStreamChunk
	onChunk := func(payload []byte) error {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: popStreamChunk(payload, sseFramed)})
		return nil
	}
	if err := copyUpstreamSSE(ctx, nil, resp.Body, onChunk); err != nil && !errors.Is(err, errStreamDone) {
		recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	resetAccountFailure(authID)
	return chunks, nil
}

// pumpExecutorStream 在后台把上游流式响应逐帧转发给宿主，结束或失败时关闭流，并记录失败冷却与成功清零。
// [参数] ctx：请求上下文；cancel：上下文取消函数；streamID：宿主流标识；httpReq：上游请求；sseFramed：是否需要补写 SSE 前缀；authID：失败记账账号键；upstreamModel：上游模型名。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 在异步流式分支接入失败冷却与成功清零。
func pumpExecutorStream(ctx context.Context, cancel context.CancelFunc, streamID string, httpReq *http.Request, sseFramed bool, authID, upstreamModel string) {
	defer cancel()
	defer streamClose(streamID)
	resp, err := newExecutorStreamClient().Do(httpReq)
	if err != nil {
		if ctx.Err() == nil {
			recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
			streamEmitError(streamID, err.Error())
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamErrorBodyLimit))
		recordAccountFailureForModel(authID, upstreamModel, resp.StatusCode, string(errBody))
		streamEmitError(streamID, fmt.Sprintf("upstream %d: %s", resp.StatusCode, upstreamErrorMessage(resp.StatusCode, errBody)))
		return
	}
	onChunk := func(payload []byte) error {
		return streamEmit(streamID, popStreamChunk(payload, sseFramed))
	}
	if err := copyUpstreamSSE(ctx, nil, resp.Body, onChunk); err != nil && !errors.Is(err, errStreamDone) {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
		streamEmitError(streamID, err.Error())
		return
	}
	resetAccountFailure(authID)
}

// handleExecExecute 处理宿主 executor.execute：一次性上游调用并把 SSE 聚合为 chat.completion，失败记录冷却、成功清零。
// [参数] raw：宿主请求 JSON。
// [返回] []byte：成功响应封包；error：凭据、模型、上游或解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-10 在失败与成功分支接入冷却记账。
func handleExecExecute(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseExecutorAuth(req)
	if err != nil {
		return nil, err
	}
	body, upstreamModel, _, err := buildExecutorRequest(req, sa)
	if err != nil {
		return nil, err
	}
	authID := executorFailoverAuthID(req, sa)
	info := extractSessionInfo(req, rawExecutorBody(req))
	ctx, cancel := context.WithTimeout(context.Background(), executorStreamTimeout)
	defer cancel()
	httpReq, err := newUpstreamChatRequest(ctx, sa, body, info)
	if err != nil {
		return nil, err
	}
	resp, err := newExecutorStreamClient().Do(httpReq)
	if err != nil {
		recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamErrorBodyLimit))
		recordAccountFailureForModel(authID, upstreamModel, resp.StatusCode, string(errBody))
		return nil, fmt.Errorf("upstream %d: %s", resp.StatusCode, redactErrorMessage(upstreamErrorMessage(resp.StatusCode, errBody)))
	}
	var collected bytes.Buffer
	if err := copyUpstreamSSE(ctx, &collected, resp.Body, nil); err != nil && !errors.Is(err, errStreamDone) {
		recordAccountFailureForModel(authID, upstreamModel, 0, err.Error())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	completion, err := aggregateSSEToCompletion(upstreamModel, collected.Bytes())
	if err != nil {
		return nil, err
	}
	resetAccountFailure(authID)
	return okEnvelope(pluginapi.ExecutorResponse{Payload: completion, Headers: jsonResponseHeaders()})
}

// handleExecStream 处理宿主 executor.execute_stream：支持同步分片与异步 host.stream 回调两种模式。
// [参数] raw：宿主流式执行请求 JSON。
// [返回] []byte：成功响应封包；error：同步模式下的凭据、模型或上游失败错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现流式执行分支。
func handleExecStream(raw []byte) ([]byte, error) {
	var req executorStreamRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseExecutorAuth(req.ExecutorRequest)
	if err != nil {
		return nil, err
	}
	body, upstreamModel, _, err := buildExecutorRequest(req.ExecutorRequest, sa)
	if err != nil {
		return nil, err
	}
	authID := executorFailoverAuthID(req.ExecutorRequest, sa)
	info := extractSessionInfo(req.ExecutorRequest, rawExecutorBody(req.ExecutorRequest))
	headers := streamHeaders()
	sseFramed := clientNeedsSSEFrame(req.Metadata)
	if req.StreamID == "" {
		chunks, err := collectExecutorStream(req.ExecutorRequest, sa, body, info, sseFramed, upstreamModel)
		if err != nil {
			return nil, err
		}
		return okEnvelope(streamResponse{Headers: headers, Chunks: chunks})
	}
	ctx, cancel := context.WithTimeout(context.Background(), executorStreamTimeout)
	httpReq, err := newUpstreamChatRequest(ctx, sa, body, info)
	if err != nil {
		cancel()
		streamEmitError(req.StreamID, err.Error())
		streamClose(req.StreamID)
		return okEnvelope(streamResponse{Headers: headers})
	}
	go pumpExecutorStream(ctx, cancel, req.StreamID, httpReq, sseFramed, authID, upstreamModel)
	return okEnvelope(streamResponse{Headers: headers})
}

// handleCountTokens 处理宿主 executor.count_tokens：按每 token 四字符本地估算，不外呼上游。
// [参数] raw：宿主请求 JSON。
// [返回] []byte：成功响应封包，Payload 为含 total_tokens 的 JSON；error：解析或序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现本地 token 估算分支。
func handleCountTokens(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	runes := utf8.RuneCountInString(string(rawExecutorBody(req)))
	total := 0
	if runes > 0 {
		total = (runes + countTokensCharsPerToken - 1) / countTokensCharsPerToken
	}
	payload, err := json.Marshal(map[string]any{"total_tokens": total})
	if err != nil {
		return nil, err
	}
	return okEnvelope(pluginapi.ExecutorResponse{Payload: payload, Headers: jsonResponseHeaders()})
}
