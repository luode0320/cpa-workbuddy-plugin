package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现 CPA executor 接入：OpenAI 请求进，OpenAI 响应出。
//
// 宿主的 RPC 是「请求/响应」形态而非长连接：流式请求带 stream_id，插件通过
// host.stream.emit 逐帧回推，最后 host.stream.close 收尾。因此流式路径在
// 后台 goroutine 里读上游，RPC 立即返回响应头。

// errReadAccountsFailed 是账号池读取失败的统一文案。
//
// 账号回钉与凭据解析两条路径都会读本地账号池，同一失败原因不该散落两处字面量。
const errReadAccountsFailed = "读取账号失败：%w"

// errVideoImagesUnsupported 是视频模型收到图片输入时的拒绝错误。
//
// 非流式与流式两条执行路径共用同一错误值，避免同一文案散落两处。
var errVideoImagesUnsupported = errors.New("视频模型不支持图片输入")

// errNoSendableText 是请求既没有文本也没有图片时的拒绝错误。
//
// 两条执行路径共用同一错误值，图片存在时不会走到这里。
var errNoSendableText = errors.New("请求中没有可发送的文本内容")

// streamResponse 是 executor.execute_stream 的响应信封。
type streamResponse struct {
	// Headers 是宿主需要先回给客户端的响应头。
	Headers http.Header `json:"headers,omitempty"`
	// Chunks 是同步收集模式下的帧列表（无 stream_id 时使用）。
	Chunks []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executorStreamRequest 是宿主下发的流式执行请求。
type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	// StreamID 是宿主用于接收帧的流标识。
	StreamID string `json:"stream_id,omitempty"`
}

// chatRequest 是本插件读取的 OpenAI 请求字段。
type chatRequest struct {
	// Model 是客户端请求的模型名。
	Model string `json:"model"`
	// Messages 是消息数组原文。
	Messages json.RawMessage `json:"messages"`
	// Tools 是客户端声明的可用工具清单原文。
	//
	// 上游没有原生 Function Calling，工具清单经提示词注入后由模型以围栏块表达
	// 调用意图，再翻回标准 tool_calls；这里只保留原文，解析在构造提示词时做。
	Tools json.RawMessage `json:"tools,omitempty"`
	// ToolChoice 是客户端对工具选择的约束，"none" 表示本轮禁止调用。
	ToolChoice json.RawMessage `json:"tool_choice,omitempty"`
	// Stream 表示客户端是否要求流式返回。
	Stream bool `json:"stream"`
	// ConversationID 是续接点之一：上一轮响应的 conversation_id。
	//
	// 视频是两段式的，次轮必须指回同一条会话，否则参数确认永远等不到「开始生成」。
	// 三个续接字段都是可选扩展，不认识的客户端不传，行为等同新会话。
	ConversationID string `json:"conversation_id,omitempty"`
	// SectionID 是续接点之二：上一轮响应的 section_id。
	SectionID string `json:"section_id,omitempty"`
	// LastMessageIndex 是续接点之三：上一轮响应的 message_index。
	LastMessageIndex int64 `json:"last_message_index,omitempty"`
	// VideoDuration 是目标时长（秒），0 表示不指定。
	//
	// 三个视频参数都是可选扩展：真实网页把它们写在首轮确认文本里，次轮随
	// chat_ability 提交。不传时按 protocol.go 的默认档，与旧版行为一致。
	VideoDuration int `json:"video_duration,omitempty"`
	// VideoResolution 是目标清晰度，如 720p。
	VideoResolution string `json:"video_resolution,omitempty"`
	// VideoRatio 是画面比例，如 16:9、9:16、auto。
	VideoRatio string `json:"video_ratio,omitempty"`
	// openaiBody 是翻译后的 OpenAI 形态请求体原文。
	openaiBody []byte
	// upstreamSession 是本轮的上游会话续接状态。
	//
	// 它由 decodeExecutorRequest 统一判定：两条执行路径共享这一处决策，
	// 不用各自再接一遍，也就不用改 executor_stream.go。
	upstreamSession upstreamSessionState
	// images 是从本轮消息里提取出的待上传图片（两条执行路径共用）。
	images []imageInput
}

// resumePointOf 把客户端带的三个续接字段收敛成续接点。
// [参数] 无。
// [返回] 续接点；三字段全空时为零值，表示新会话。
// 最近修改时间：2026-11-17 01:36:00；改动原因：新增，客户端续接点解析。
func (r *chatRequest) resumePointOf() resumePoint {
	if r == nil {
		return resumePoint{}
	}
	return resumePoint{
		ConversationID:  strings.TrimSpace(r.ConversationID),
		SectionID:       strings.TrimSpace(r.SectionID),
		MessageIndex:    r.LastMessageIndex,
		UpstreamSession: r.upstreamSession,
	}
}

// decodeExecutorRequest 拆分宿主请求中的账号与 OpenAI 请求体。
//
// 账号优先取 StorageJSON（宿主随请求下发的凭据快照），缺失时按 AuthID 回落到
// 本地账号目录。凭据必须通过字段齐备性校验，否则直接报错而不是发无效请求。
//
// 解析出请求体之后还要过一次会话粘性：宿主选号同样是轮转的，视频确认轮如果被
// 分到首轮以外的账号，上游认不出上下文，只会白等一次超时。粘性表的修正必须是
// 最后一步 —— 早于请求体解析拿不到 conversation_id。
//
// 粘性之后还有一次会话锚点回钉：按客户端会话键把请求拉回绑定账号，让同一会话
// 在执行侧也落到同一个号。
// [参数] raw: 宿主请求 JSON。
// [返回] 宿主请求、账号、OpenAI 请求与错误。
// 最近修改时间：2026-12-17 02:35:00；改动原因：接入三协议格式翻译，请求先归一到 OpenAI 形态。
func decodeExecutorRequest(raw []byte) (*pluginapi.ExecutorRequest, *StoredAuth, *chatRequest, error) {
	var req pluginapi.ExecutorRequest
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return nil, nil, nil, fmt.Errorf("解析执行请求失败：%w", errUnmarshal)
		}
	}

	sa, errAuth := resolveExecutionAuth(&req)
	if errAuth != nil {
		return nil, nil, nil, errAuth
	}

	// 1. 把客户端格式翻译成 OpenAI 形态。
	payload, errTranslate := translateRequestToOpenAI(&req, resolveClientFormat(&req))
	if errTranslate != nil {
		return nil, nil, nil, errTranslate
	}
	chat := &chatRequest{}
	if len(payload) > 0 {
		if errUnmarshal := json.Unmarshal(payload, chat); errUnmarshal != nil {
			return nil, nil, nil, fmt.Errorf("解析请求体失败：%w", errUnmarshal)
		}
	}
	// 翻译后的 OpenAI 形态请求体原文。
	chat.openaiBody = payload
	if chat.Model == "" {
		chat.Model = req.Model
	}
	if len(chat.Messages) == 0 {
		return nil, nil, nil, fmt.Errorf("请求中没有 messages")
	}

	// 2. 续接点逐字段合并：原始请求体优先，载荷补齐缺项。
	resume, errResume := resumePointFromOriginal(req.OriginalRequest)
	if errResume != nil {
		return nil, nil, nil, errResume
	}
	if len(req.Payload) > 0 {
		fromPayload, errPayload := resumePointFromOriginal(req.Payload)
		if errPayload != nil {
			return nil, nil, nil, errPayload
		}
		resume = mergeResumePoint(resume, fromPayload)
	}
	chat.ConversationID = resume.ConversationID
	chat.SectionID = resume.SectionID
	chat.LastMessageIndex = resume.MessageIndex

	// 3. 会话粘性：续接请求回钉首轮账号。
	sa, errSticky := applySessionSticky(sa, chat.resumePointOf())
	if errSticky != nil {
		return nil, nil, nil, errSticky
	}

	// 4. 会话锚点：按客户端会话键把请求回钉到绑定账号。
	//
	// 续接请求不回钉：那一轮的账号由上游会话粘性决定（硬约束，跨账号续接必然
	// 拿不到上下文），锚点必须让粘性胜出，否则视频确认轮会被改号，两段式就断了。
	// 4. 会话锚点：按客户端会话键把请求回钉到绑定账号。
	//
	// 续接请求不回钉：那一轮的账号由上游会话粘性决定（硬约束，跨账号续接必然
	// 拿不到上下文），锚点必须让粘性胜出，否则视频确认轮会被改号，两段式就断了。
	sa, errAnchor := applySessionAnchor(sa, &req, chat.resumePointOf())
	if errAnchor != nil {
		return nil, nil, nil, errAnchor
	}

	// 5. 上游会话续接：本轮是否复用同一条上游会话、是否只发新增内容。
	//
	// 放在这里是因为它是流式与非流式共享的唯一入口：两条路径都从这里拿到
	// 已经裁好的消息与续接状态，不需要各自再接一遍。
	if state, ok := applyUpstreamSession(sa, &req, chat); ok {
		chat.Messages = state.Messages
		chat.ConversationID = state.State.ConversationID
		chat.SectionID = state.State.SectionID
		chat.LastMessageIndex = state.State.MessageIndex
		// 续接状态随续接点传下去：请求构造阶段靠它固定上游会话标识。
		chat.upstreamSession = state.State
	}
	// 6. 图片输入提取：放在上游会话切片之后，只提取本轮真正要发出去的图片，
	//    避免把上一轮已经发过的图片重复上传。
	images, errImages := extractImageInputs(chat.Messages)
	if errImages != nil {
		return nil, nil, nil, errImages
	}
	chat.images = images
	return &req, sa, chat, nil
}

// upstreamSessionRequest 是上游会话续接对本轮请求的改写结果。
type upstreamSessionRequest struct {
	// Messages 是裁剪后的消息数组；未裁剪时是原始内容。
	Messages json.RawMessage
	// State 是本轮的续接状态。
	State upstreamSessionState
}

// applyUpstreamSession 判定本轮能否复用上游会话，并给出改写后的请求。
//
// 三条边界：
//  1. 开关默认关闭。真实链路探针未执行（缺本地凭据），上游对续接的接受度
//     尚未验证，默认开启等于拿生产流量试错。
//  2. 视频与客户端自带续接点的请求一律不动。视频是两段式，请求形态不能改；
//     客户端自带续接点是客户端自己的语义，优先按原路径走。
//  3. 命中锚点时只发新增轮次；不命中时发全量历史并新建上游会话。
//
// [参数] sa: 本次执行账号；req: 宿主执行请求；chat: 客户端请求。
// [返回] 改写结果与是否改写。
// 最近修改时间：2026-12-17 05:30:00；改动原因：新增，上游会话续接接入请求路径。
func applyUpstreamSession(sa *StoredAuth, req *pluginapi.ExecutorRequest, chat *chatRequest) (upstreamSessionRequest, bool) {
	if chat == nil {
		return upstreamSessionRequest{}, false
	}
	sessionKey, _ := extractSessionKeyFromSources(map[string][]string(req.Headers), req.Metadata)

	// 1. 模式解析失败时不做续接判断：模型名不认识的请求本来就发不出去。
	mode, errMode := resolveGenerationMode(chat.Model)
	if errMode != nil {
		return upstreamSessionRequest{}, false
	}

	// 2. 折叠前统计用户轮次：折叠之后已经分不出哪些是新增轮次。
	userTurns := countUserTurns(chat.Messages)

	// 3. 判定本轮能否复用上游会话。
	hasImages := messageHasImages(chat.Messages)
	decision := decideUpstreamSession(sessionKey, accountAuthID(sa), userTurns, mode, chat.resumePointOf(), useSamanthaDialog(mode, chat.resumePointOf(), hasImages))

	// 4. 本轮不参与上游会话管理：视频、samantha、客户端自带续接点、开关关闭。
	//    这些场景原路径不动，返回 false 让调用方保持原请求。
	if !decision.Eligible {
		return upstreamSessionRequest{}, false
	}

	// 5. 未命中锚点：发全量历史，让上游新建会话。
	//
	// 仍要返回状态：本轮成功后由提交阶段写入锚点，下一轮才有可续接的上游会话。
	// 不返回状态会让锚点永远建不起来，整个续接能力等于没做。
	if !decision.Hit {
		state := upstreamSessionState{
			Enabled:       true,
			SessionKey:    decision.SessionKey,
			SentUserTurns: userTurns,
			Decision:      decision,
		}
		chat.upstreamSession = state
		logUpstreamSessionEvent("miss", decision.SessionKey, decision.AuthID, decision.SkipReason)
		return upstreamSessionRequest{
			Messages: chat.Messages,
			State:    state,
		}, true
	}

	// 5. 命中锚点：裁掉已发送的轮次，只发新增内容。
	//
	// 切片失败时保持全量历史：重复发历史只是多花额度，漏发上下文会让模型
	// 以为自己从没调用过工具，两害相权取其轻。
	sliced := sliceMessagesAfter(chat.Messages, decision.Entry.sentUserTurns)
	if len(sliced) == 0 {
		sliced = chat.Messages
	}

	// 6. 组装续接状态：它随续接点一路传到请求构造阶段。
	state := upstreamSessionState{
		Enabled:             true,
		SessionKey:          decision.SessionKey,
		ConversationID:      decision.Entry.conversationID,
		LocalConversationID: decision.Entry.localConversationID,
		SectionID:           decision.Entry.lastSectionID,
		MessageIndex:        decision.Entry.lastMessageIndex,
		SentUserTurns:       userTurns,
		Decision:            decision,
	}
	chat.upstreamSession = state
	logUpstreamSessionEvent("hit", decision.SessionKey, decision.AuthID, "sliced")

	return upstreamSessionRequest{
		Messages: sliced,
		State:    state,
	}, true
}

// accountAuthID 取账号标识，空账号返回空串。
// [参数] sa: 账号，允许为 nil。
// [返回] 账号标识。
// 最近修改时间：2026-12-17 05:30:00；改动原因：新增，账号标识取值。
func accountAuthID(sa *StoredAuth) string {
	if sa == nil {
		return ""
	}
	return sa.AuthID
}

// applySessionAnchor 按会话键把本次请求回钉到锚点表绑定的账号。
//
// 调度与执行可能被宿主拆开：调度侧选好的账号未必就是执行侧拿到的账号。回钉让
// 同一客户端会话在执行侧也落到同一个号，避免上下文被拆散。
//
// 三个边界：
//  1. 续接请求不回钉。续接轮的账号由上游会话粘性决定，那是硬约束；锚点在此
//     让位，否则视频确认轮会被改号，两段式直接断掉。
//  2. 回钉是软约束。拿不到绑定账号（已停用、账号被删、冷却中）时沿用原账号，
//     不报错 —— 锚点只是优化，硬失败会让本可成功的请求直接失败。
//  3. 绑定账号此刻在冷却或风控中时不回钉：钉过去必然失败，还会把这个号也冷却掉。
//
// [参数] sa: 宿主或调度器给出的账号，允许为 nil；req: 宿主执行请求；
// resume: 本次请求的续接点。
// [返回] 最终账号与错误。
// 最近修改时间：2026-12-17 02:35:00；改动原因：新增，执行侧按会话键回钉。
func applySessionAnchor(sa *StoredAuth, req *pluginapi.ExecutorRequest, resume resumePoint) (*StoredAuth, error) {
	sessionKey, keyLevel := extractSessionKeyFromSources(map[string][]string(req.Headers), req.Metadata)
	logSessionKeyProbe("executor", req.Metadata, keyLevel)
	if sessionKey == "" {
		return sa, nil
	}

	// 1. 续接轮交给上游会话粘性，锚点不介入。
	if !resume.isZero() {
		return sa, nil
	}

	// 2. 没有绑定：沿用调度结果，不建绑定（绑定由调度侧建立）。
	bound := lookupSessionAnchor(sessionKey)
	if bound == "" {
		return sa, nil
	}

	// 3. 绑定账号此刻不可用（冷却或风控）：沿用当前账号，等调度侧下次重绑。
	if !sessionAnchorCandidateUsable(bound, req.Model) {
		return sa, nil
	}

	// 4. 已经是绑定的那个账号，直接复用宿主给的凭据快照（它比本地文件新）。
	if sa != nil && anchorAuthKey(sa.AuthID) == bound {
		return sa, nil
	}

	// 5. 换到绑定的账号：从本地池取插件自己维护的那份凭据。
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, fmt.Errorf(errReadAccountsFailed, errList)
	}
	for _, account := range accounts {
		if account.Disabled || anchorAuthKey(account.AuthID) != bound {
			continue
		}
		return account, nil
	}

	// 6. 绑定账号已不在池内：沿用当前账号，等调度侧下次重绑。
	return sa, nil
}

// resolveExecutionAuth 解析本次请求应使用的账号。
//
// 优先用宿主下发的凭据快照（那是宿主已经选定的账号）；没有快照时按 AuthID
// 在本地池中定位，仍找不到就交给调度器挑一个健康账号。
// [参数] req: 宿主执行请求。
// [返回] 账号与错误。
// 最近修改时间：2026-10-17；改动原因：新增，账号解析（TASK-008 接入选号与冷却）。
func resolveExecutionAuth(req *pluginapi.ExecutorRequest) (*StoredAuth, error) {
	if len(req.StorageJSON) > 0 {
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal == nil && sa.CookieHeader != "" {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(req.AuthID, ".json")
			}
			return &sa, nil
		}
	}

	authID := strings.TrimSuffix(strings.TrimSpace(req.AuthID), ".json")
	if authID != "" {
		accounts, errList := listAllAuthFiles()
		if errList != nil {
			return nil, fmt.Errorf(errReadAccountsFailed, errList)
		}
		for _, account := range accounts {
			if account.Disabled {
				continue
			}
			if account.AuthID == authID {
				return account, nil
			}
		}
		return nil, fmt.Errorf("账号 %s 不存在或已停用", authID)
	}

	return pickAccount(pickAccountParams{})
}

// runWithFailover 执行一次对话，失败时按冷却策略换号重试。
//
// 实现见 executor_failover.go：本文件只负责把宿主请求翻译成上游调用。

// resolveGenerationMode 把客户端模型名解析成生成模式。
//
// 目录外一律报错而不是回落：插件只做生视频，静默换成别的模型会让调用方
// 把「模型名写错」误判成「账号不可用」。错误文案直接列出可选别名，省一次查文档。
// [参数] model: 客户端传入的模型名。
// [返回] 生成模式与错误。
// 最近修改时间：2026-11-17 00:45:00；改动原因：工作模式模型目录删除，未知名由回落改为报错。
func resolveGenerationMode(model string) (generationMode, error) {
	mode, ok := modeForModel(model)
	if !ok {
		return generationMode{}, fmt.Errorf("不支持的模型 %q：本插件只做生视频，可选 %s",
			model, strings.Join(testableModelIDs(), " / "))
	}
	return mode, nil
}

// executorExecute 处理非流式推理请求。
// [参数] raw: 宿主请求 JSON。
// [返回] 含客户端格式响应的信封 JSON 与错误。
// 最近修改时间：2026-12-13 01:30:00；改动原因：响应按客户端格式翻译后再返回。
func executorExecute(raw []byte) ([]byte, error) {
	req, sa, chat, errDecode := decodeExecutorRequest(raw)
	if errDecode != nil {
		return nil, errDecode
	}

	mode, errMode := resolveGenerationMode(chat.Model)
	if errMode != nil {
		return nil, errMode
	}

	// 宿主思考档位接进生成模式：客户端选的档位必须真正作用到上游，
	// 而不是沿用模型别名的固定档。
	mode = applyHostEffort(mode, chat.openaiBody)

	// 视频模型不接受图片输入：图片附件块只接在文本/工作模式管线上，
	// 静默丢弃会让调用方以为图片已被理解，这里直接报错。
	if isVideoMode(mode) && len(chat.images) > 0 {
		return nil, errVideoImagesUnsupported
	}

	// 视频参数在这里归一一次，首轮提示词与确认轮 chat_ability 都从这里取值。
	params := normalizeVideoParams(chat.VideoDuration, chat.VideoResolution, chat.VideoRatio)

	// 工具协议只对文本形态有意义：视频管线不接受工具，注入只会污染提示词。
	toolSpecs := toolSpecsForRequest(chat, mode)
	toolSection := toolPromptSection(toolSpecs)

	// 先算出折叠后要追加的固定段长度（视频参数要求、工具规则、纠正重试指令），
	// 让消息级裁剪把它们计入预算：这些段必须完整保留在提示词末尾，不能被兜底裁剪截掉。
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

	res, used, errRun := runWithFailover(failoverParams{
		Account: sa,
		Timeout: time.Duration(currentConfig().TimeoutSeconds) * time.Second,
		Mode:    mode,
		Model:   chat.Model,
		Prompt:  prompt,
		Resume:  chat.resumePointOf(),
		Video:   params,
		Images:  chat.images,
	})
	if errRun != nil {
		return nil, errRun
	}

	// 视频是异步产物：确认轮只回一句「正在生成」，成品得从会话消息链里拉。
	// 放在这里而不是流里，是因为这条链路的产物从来不会推给本次连接。
	// 续接点要一起传进去：首轮与视频模式同时成立，只有「这一次是确认轮」才该等产物。
	// 回灌用实际执行账号：换号后 res 里的会话属于新账号，拿首选账号的凭据拉不到。
	if errVideo := ensureVideoAsset(used, mode, chat.resumePointOf(), res); errVideo != nil {
		return nil, errVideo
	}

	// 1. 模型一个调用都没给时，这次正文多半是编造或拒答：客户端收到正文会就地收尾，
	//    表现为「一次性回复就断开」。丢弃它并按纠正指令重发一次。
	// 2. 重发走空续接点（新会话），避免上游把同一条消息当成重复提问；
	//    第二次结果无论好坏都直接采用，不再递归重试。
	if needsToolRetry(toolSpecs, chat) {
		callsFound, _ := parseToolCalls(res.Text)
		if len(callsFound) == 0 {
			retryRes, retryUsed, errRetry := runWithFailover(failoverParams{
				Account: used,
				Timeout: time.Duration(currentConfig().TimeoutSeconds) * time.Second,
				Mode:    mode,
				Model:   chat.Model,
				Prompt:  prompt + toolRetryHint,
				Resume:  resumePoint{},
				Video:   params,
				Images:  chat.images,
			})
			if errRetry == nil {
				res = retryRes
				used = retryUsed
			}
		}
	}

	answer, think := splitReasoning(res.Text)
	if res.Reasoning != "" && think == "" {
		think = res.Reasoning
	}
	// 生成类回复本身没有正文：给一句摘要，避免客户端显示空白消息。
	if strings.TrimSpace(answer) == "" && len(res.Assets) > 0 {
		answer = describeAssets(res.Assets)
	}
	resp := buildChatCompletion(chat.Model, answer, think, res.ConversationID, prompt)
	// 降职观测结论挂到响应扩展上：只在观测开关打开时挂，关闭时响应逐字节不变。
	attachDegradeObservation(resp, res)
	// 带工具的请求要把围栏块翻成标准 tool_calls：agent 客户端靠它继续下一轮。
	applyToolCallsToResponse(resp, toolSpecs, answer, think)
	attachAssets(resp, res.Assets)
	// 把续接点回给客户端：视频要靠它发第二轮，不认识的客户端会忽略这些扩展字段。
	attachResumePoint(resp, res.resumePointOf())

	body, errMarshal := json.Marshal(resp)
	if errMarshal != nil {
		return nil, errMarshal
	}

	// 翻译成客户端格式并回填续接点。
	cf := resolveClientFormat(req)
	if cf.NeedsResponseTranslate {
		body = translateResponseToClient(newTranslateParams(req, chat), body)
		body = reattachResumePoint(reattachParams{
			payload: body,
			resume:  res.resumePointOf(),
			format:  cf.Format,
		})
	}
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: body,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	})
}
