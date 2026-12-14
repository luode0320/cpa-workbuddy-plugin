package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// 本文件实现 /samantha/chat/completion 免签名对话通道的请求构造。
//
// 为什么需要它：/chat/completion 必须带 msToken + a_bogus 两段风控签名（见 sign.go），
// 而签名 SDK 跑在 goja 解释器里、单次签名约 200ms，且签名一旦失效是**静默**的
// （sign.go:178-181 注释自述「签名不生效且不报错」，sign.go:284-305 失败时原样
// 返回 URL）。相比之下 samantha 通道使用网页端简化的 message/completion_option
// 结构，不要求字节签名，出字链路短很多。
//
// 事实来源（2026-12-12 对 wangxiaoshuai136/doujie-oauth v0.2.23 源码交叉核对）：
//   - go/doubao.go:126-132 samantha 端点路径与请求体入口；
//   - go/doubao.go:451-478 samanthaPayload 的 body 形状；
//   - go/doubao.go:718-732 samanthaModelExt 的选型扩展；
//   - go/doubao.go:167-196 securityParams 的 query 参数集。
//
// 与 /chat/completion 的三处关键差异（错一处都不出字）：
//  1. 消息体是 content(字符串套 JSON) + content_type=2001，不是 content_block 数组；
//  2. 顶层是 completion_option / evaluate_option / local_conversation_id / bot_id，
//     没有 client_meta；
//  3. Content-Type 仍是纯 application/json（与 /chat/completion 相同，与 /im/* 相反）。
//
// 本通道不改变视频链路：视频确认轮依赖 chat_ability 与续接三段，只能走
// /chat/completion，因此本文件的构造器只在对话请求上使用。

const (
	// samanthaCompletionPath 是免签名对话端点路径。
	samanthaCompletionPath = "/samantha/chat/completion"

	// samanthaContentType 是 message.content_type 的文本取值。
	//
	// 上游按这个数字决定把 content 当文本还是当结构化块解析；2001 是网页端
	// 普通文本消息的固定取值（对方 go/doubao.go:452 同值）。
	samanthaContentType = 2001

	// samanthaLaunchStage 是 completion_option.launch_stage 的固定取值。
	samanthaLaunchStage = 1

	// samanthaMemoryType 是 completion_option.memory_type 的固定取值。
	//
	// 2 表示使用会话记忆；改成其它值上游不会报错，但多轮上下文会丢失。
	samanthaMemoryType = 2
)

// samanthaMessage 是 samantha 通道的一条上行消息。
//
// Content 是**字符串套 JSON**（如 {"text":"..."}），与 video 链路的 ability_param
// 同一路数：真实网页就是这么发的，拆成嵌套对象反而与抓包不一致。
type samanthaMessage struct {
	// Content 是字符串化的内容体。
	Content string `json:"content"`
	// ContentType 是内容类型，文本固定 2001。
	ContentType int `json:"content_type"`
	// Attachments 是附件列表，纯文本对话恒为空数组（不能省略该键）。
	Attachments []any `json:"attachments"`
	// References 是引用列表，纯文本对话恒为空数组。
	References []any `json:"references"`
	// Ext 是模型选型扩展，无选型时不出现。
	Ext map[string]any `json:"ext,omitempty"`
}

// samanthaCompletionOption 是 samantha 通道的行为开关段。
//
// 字段顺序不影响语义，但全部显式下发：网页端每次都带齐，缺项不会报错却会
// 让上游按「老客户端」分支处理。
type samanthaCompletionOption struct {
	// IsRegen 表示重新生成，新会话恒 false。
	IsRegen bool `json:"is_regen"`
	// WithSuggest 表示附带追问建议；插件不消费建议，恒 false。
	WithSuggest bool `json:"with_suggest"`
	// NeedCreateConversation 要求上游分配新会话。
	NeedCreateConversation bool `json:"need_create_conversation"`
	// LaunchStage 是启动阶段，网页端固定 1。
	LaunchStage int `json:"launch_stage"`
	// IsReplace / IsDelete 是编辑与删除语义，新会话恒 false。
	IsReplace bool `json:"is_replace"`
	IsDelete  bool `json:"is_delete"`
	// IsAIPlayground 表示 AI 实验室场景，恒 false。
	IsAIPlayground bool `json:"is_ai_playground"`
	// MemoryType 是记忆类型，2 表示使用会话记忆。
	MemoryType int `json:"memory_type"`
	// MessageFrom 是消息来源标识，网页端恒 0。
	MessageFrom int `json:"message_from"`
	// UseDeepThink 表示开启深度思考。
	UseDeepThink bool `json:"use_deep_think"`
	// UseAutoCOT 表示自动思维链：无模型选型且开了深度思考时上游才认。
	UseAutoCOT bool `json:"use_auto_cot"`
	// ResendForRegen 是重发语义，恒 false。
	ResendForRegen bool `json:"resend_for_regen"`
	// EnableCommerceCredit 表示计入商用额度，插件不启用。
	EnableCommerceCredit bool `json:"enable_commerce_credit"`
}

// samanthaEvaluateOption 是实验参数段，网页端带空串。
type samanthaEvaluateOption struct {
	// WebABParams 是 Web 侧 AB 实验参数，恒为空串。
	WebABParams string `json:"web_ab_params"`
}

// samanthaCompletionRequest 是 /samantha/chat/completion 的请求体。
type samanthaCompletionRequest struct {
	// Messages 是上行消息列表，纯文本对话只放一条。
	Messages []samanthaMessage `json:"messages"`
	// CompletionOption 是行为开关。
	CompletionOption samanthaCompletionOption `json:"completion_option"`
	// EvaluateOption 是实验参数段。
	EvaluateOption samanthaEvaluateOption `json:"evaluate_option"`
	// LocalConversationID 是本地会话标识，任意非空 UUID 即可。
	LocalConversationID string `json:"local_conversation_id"`
	// LocalMessageID 是本地消息标识。
	LocalMessageID string `json:"local_message_id"`
	// BotID 是机器人标识，优先取账号上的值。
	BotID string `json:"bot_id"`
}

// samanthaTextContent 把文本打包成 samantha 要的「字符串化 JSON」。
//
// 为什么不用 json.Marshal 直接嵌套：上游按字符串解析 content，收到对象会当
// 空消息处理（不报错、只回空回答），属于最难排查的静默失败。
// [参数] text: 用户文本。
// [返回] 形如 {"text":"..."} 的 JSON 字符串。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，samantha 通道文本内容打包。
func samanthaTextContent(text string) string {
	raw, errMarshal := json.Marshal(map[string]string{"text": text})
	if errMarshal != nil {
		// 只可能因文本含非法 UTF-8 失败；此时退化为手工转义的空对象，
		// 让上游明确回「无内容」而不是把畸形 JSON 发出去。
		return `{"text":""}`
	}
	return string(raw)
}

// samanthaModelExt 构造模型选型扩展。
//
// 与 /chat/completion 的 model_config 不同：samantha 把选型放进 message.ext，
// 且 model_extra_params 必须是字符串化 JSON。无选型时返回 nil，此时上游按
// 账号默认模型回答（这是 samantha 通道的默认行为）。
// [参数] mode: 生成模式（提供 ModelItemKey / ReasoningEffort）；deepValue: 深度思考档位。
// [返回] 扩展映射；无选型键时返回 nil。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，samantha 通道模型选型扩展。
func samanthaModelExt(mode generationMode, deepValue string) map[string]any {
	itemKey := strings.TrimSpace(mode.ModelItemKey)
	if itemKey == "" {
		return nil
	}
	effort := strings.TrimSpace(mode.ReasoningEffort)
	if effort == "" {
		effort = defaultWorkReasoningEffort
	}
	return map[string]any{
		"model_item_key":     itemKey,
		"mode_id":            modeIDForSamantha(mode),
		"agent_mode":         "1",
		"model_extra_params": "{}",
		"reasoning_effort":   effort,
		"use_deep_think":     deepValue,
	}
}

// modeIDForSamantha 返回选型扩展里的 mode_id。
//
// 工作模式固定 3（上游「工作任务」）；非工作模式留空，让上游按默认模式处理。
// [参数] mode: 生成模式。
// [返回] mode_id 字符串。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，选型扩展 mode_id 取值。
func modeIDForSamantha(mode generationMode) string {
	if !mode.WorkMode {
		return ""
	}
	modeID := strings.TrimSpace(currentConfig().WorkModeID)
	if modeID == "" {
		return defaultWorkModeID
	}
	return modeID
}

// samanthaDeepValue 把「是否开深度思考」换算成上游的档位字符串。
//
// 上游语义（对方 go/doubao.go:89-113 同源）："0" 关闭，"1" 通用深度思考，
// 其余值对应具体思考档。本插件只暴露开关，因此非开即"1"。
// [参数] deepThink: 是否开启深度思考。
// [返回] 档位字符串。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，深度思考档位换算。
func samanthaDeepValue(deepThink bool) string {
	if deepThink {
		return "1"
	}
	return "0"
}

// buildSamanthaRequest 组装一轮 samantha 对话的请求体。
//
// 是否新建会话由 needCreate 决定：samantha 通道本身不支持像 /chat/completion 那样
// 用三段续接点精确回指（没有 section_id / message_index），因此这里只透传
// conversation_id 语义上的「新建」开关，续接请求由调用方改走 /chat/completion。
// [参数] sa: 账号（提供 bot_id）；text: 用户文本；mode: 生成模式；
// deepThink: 是否开启深度思考。
// [返回] 请求体。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，samantha 请求体构造。
func buildSamanthaRequest(sa *StoredAuth, text string, mode generationMode, deepThink bool) *samanthaCompletionRequest {
	botID := strings.TrimSpace(sa.BotID)
	if botID == "" {
		botID = defaultBotID
	}
	deepValue := samanthaDeepValue(deepThink)

	message := samanthaMessage{
		Content:     samanthaTextContent(clampPrompt(text)), // 与 /chat/completion 同一上游文本上限（262,144 字符），超限同样裁剪
		ContentType: samanthaContentType,
		Attachments: []any{},
		References:  []any{},
	}
	if ext := samanthaModelExt(mode, deepValue); ext != nil {
		message.Ext = ext
	}

	return &samanthaCompletionRequest{
		Messages: []samanthaMessage{message},
		CompletionOption: samanthaCompletionOption{
			IsRegen:                false,
			WithSuggest:            false,
			NeedCreateConversation: true,
			LaunchStage:            samanthaLaunchStage,
			IsReplace:              false,
			IsDelete:               false,
			IsAIPlayground:         false,
			MemoryType:             samanthaMemoryType,
			MessageFrom:            0,
			UseDeepThink:           deepThink,
			// use_auto_cot 口径与对方一致：无选型时等同深度思考开关；
			// 有选型时只有档位明确为 "2"（自动思维链档）才置真。
			UseAutoCOT:           (message.Ext == nil && deepThink) || deepValue == "2",
			ResendForRegen:       false,
			EnableCommerceCredit: false,
		},
		EvaluateOption:      samanthaEvaluateOption{WebABParams: ""},
		LocalConversationID: randomUUID(),
		LocalMessageID:      randomUUID(),
		BotID:               botID,
	}
}

// samanthaURL 返回 samantha 对话端点完整地址（测试可覆盖）。
//
// query 参数集与 /chat/completion 同源（buildBusinessQuery），但 **不带 msToken**：
// 本通道不要求字节签名，塞一个过期的 msToken 反而会让上游按「签名不符」处理。
// [参数] sa: 账号（提供设备级标识与真实 fp）。
// [返回] 完整 URL。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，samantha 端点 URL 拼装。
func samanthaURL(sa *StoredAuth) string {
	if samanthaEndpointOverride != "" {
		return samanthaEndpointOverride
	}
	return endpointURL(sa, samanthaCompletionPath, nil)
}

// samanthaEndpointOverride 是 samantha 端点的测试覆盖点；非空时优先使用。
// 生产路径下始终为空。
var samanthaEndpointOverride string

// swapSamanthaEndpoint 临时覆盖 samantha 端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，让 samantha 链路可在 httptest 下验证。
func swapSamanthaEndpoint(endpoint string) func() {
	prev := samanthaEndpointOverride
	samanthaEndpointOverride = endpoint
	return func() { samanthaEndpointOverride = prev }
}

// samanthaQueryValues 返回 samantha 请求实际使用的 query 键集合，供测试断言。
//
// 单独抽出是因为「漏一个参数就静默返回空」是本仓库反复踩过的坑
// （protocol.go:218-258 注释自述缺少整块常量会回 {"code":0,"data":null}）。
// [参数] sa: 账号。
// [返回] 解析后的 query 值。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，query 形状可测试。
func samanthaQueryValues(sa *StoredAuth) url.Values {
	parsed, errParse := url.Parse(samanthaURL(sa))
	if errParse != nil {
		return url.Values{}
	}
	return parsed.Query()
}

// samanthaRequestHeaders 返回 samantha 请求头。
//
// 与 /chat/completion 的唯一差异是不带 CSRF 头：samantha 走网页端简化通道，
// 上游不校验 passport csrf（对方 go/doubao.go:153-158 仅 chat 通道补该头）。
// [参数] 无。
// [返回] 请求头映射。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，请求头集中出口。
func samanthaRequestHeaders() http.Header {
	h := http.Header{}
	h.Set("Accept", "text/event-stream")
	h.Set("Content-Type", contentTypeJSON)
	h.Set("Agw-Js-Conv", "str")
	h.Set("User-Agent", webUserAgent)
	h.Set("Referer", doubaoSiteHost+"/chat/")
	h.Set("Origin", doubaoSiteHost)
	// 语言头与 query 里的 language=zh 必须一致，缺少时上游按英文环境分流。
	h.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	return h
}

// samanthaUsageNote 说明本通道与签名的关系，供面板与日志提示。
//
// 保留成常量而不是注释：面板要把「当前走的是哪条通道」显式告诉用户，
// 否则出问题时分不清是签名失效还是会话失效（两者错误码不同，处理动作也不同）。
const samanthaUsageNote = "对话走 /samantha/chat/completion 免签名通道；视频仍走 /chat/completion（需签名与三段续接）"

// samanthaRequestPreview 返回请求体的简短描述，供日志与测试断言使用。
// [参数] req: 请求体。
// [返回] 形如 "messages=1 content_type=2001 ext=no" 的描述。
// 最近修改时间：2026-12-12 16:40:00；改动原因：新增，便于在日志里快速核对形状。
func samanthaRequestPreview(req *samanthaCompletionRequest) string {
	if req == nil || len(req.Messages) == 0 {
		return "messages=0"
	}
	first := req.Messages[0]
	extState := "no"
	if len(first.Ext) > 0 {
		extState = "yes"
	}
	return fmt.Sprintf("messages=%d content_type=%d ext=%s deep=%t",
		len(req.Messages), first.ContentType, extState, req.CompletionOption.UseDeepThink)
}
