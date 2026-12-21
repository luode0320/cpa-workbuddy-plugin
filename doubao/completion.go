package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 本文件实现 /chat/completion 的请求体构造与 SSE 流解析。
//
// 协议事实来源：Lxapk/DouBao-CPA-Plugin 的 completion.go（实施总览 EXT-001，
// 无 license，仅作字段名与调用形态参考，实现按本仓库风格重写）+ 本仓库实测。
//
// 两个静默降级陷阱（错了两者都不报错，只是行为不对）：
//  1. 消息文本必须放在 content_block[0].content.text_block.text；写成 content
//     会被当作纯聊天，生成请求只会得到「描述」而不是「生成」。
//  2. option.aggregate_params.mode_id 必须为 "1"；缺失时请求被接受但不进入
//     生成路径。
//
// 与 /im/* 族相反，本端点 Content-Type 必须是纯 "application/json"。

// completionRequest 是 /chat/completion 的请求体。
//
// 首轮与确认轮共用一个结构体，靠两个可选字段区分：ChatAbility 只在确认轮出现，
// 首轮为 nil 因而不序列化。
type completionRequest struct {
	ClientMeta  clientMeta       `json:"client_meta"`
	Messages    []completionMsg  `json:"messages"`
	Option      completionOption `json:"option"`
	UserContext []any            `json:"user_context"`
	// Ext 是技能管线的顶层扩展（agent_mode=2）：网页端把扩展放在顶层而非
	// option 内部，两处同名不同层级，串了就整段失效。
	Ext map[string]string `json:"ext,omitempty"`
	// ChatAbility 只在视频确认轮出现，是「真正开跑」的开关。
	//
	// 首轮只回一段参数确认文本，不同步产生任何产物；带上该字段重发才会转成
	// 异步视频任务（2026-11-17 抓包对比首轮与确认轮，唯一新增的顶层键）。
	ChatAbility *chatAbility `json:"chat_ability,omitempty"`
}

// chatAbility 是视频确认轮的能力声明。
//
// AbilityParam 是**字符串套 JSON**（与 video_model 同一套路数），真实网页就是
// 这么发的，拆成嵌套对象反而与抓包不一致。
type chatAbility struct {
	// AbilityType 是能力类型，视频生成固定 17。
	AbilityType int `json:"ability_type"`
	// AbilityParam 是字符串化参数，见 videoAbilityParam。
	AbilityParam string `json:"ability_param"`
}

// clientMeta 把请求锚定到一个会话。
//
// LocalConversationID 是**必填项**：实测缺失或空串都会被上游以
// 710020202 "common invalid param" 拒绝（HTTP 200 + SSE 错误帧，不报 HTTP 错误），
// 且该值任意非空即可（网页端发的是 "local_<随机串>"）。这一项不在 Lxapk 的
// 参考实现里，是本仓库对照浏览器真实请求逐字段消融定位出来的。
//
// last_section_id / last_message_index 是续接点：新会话可空，续接既有会话时必须带。
//
// 这两项不用 omitempty 是为了与浏览器抓到的请求逐字节对齐（网页新会话时显式发
// last_section_id="" 与 last_message_index=null）。注意：早期曾把省略它们当成
// -1「委托输入协议不符」的成因，2026-11-16 21:20 已证伪 —— 真实浏览器原样 body
// 在未投放工作模式的账号上同样回 -1，故 -1 与请求体字段无关。
type clientMeta struct {
	// LocalConversationID 用 omitempty：新会话必填（缺失会被 710020202 拒），
	// 但视频确认轮的浏览器请求里**根本没有这个键**，只有续接用的
	// conversation_id / last_section_id / last_message_index。新会话路径始终会
	// 填一个非空值，所以 omitempty 只在确认轮起作用。
	LocalConversationID string       `json:"local_conversation_id,omitempty"`
	ConversationID      string       `json:"conversation_id"`
	BotID               string       `json:"bot_id"`
	LastSectionID       string       `json:"last_section_id"`
	LastMessageIndex    *int64       `json:"last_message_index"`
	LocalPermissions    []permission `json:"local_permissions,omitempty"`
}

// permission 是一条本地权限声明，网页端固定全量上报。
type permission struct {
	PermissionName string `json:"permission_name"`
	Status         int    `json:"status"`
}

// completionMsg 是请求中的一条消息。
type completionMsg struct {
	LocalMessageID string         `json:"local_message_id"`
	ContentBlock   []requestBlock `json:"content_block"`
	MessageStatus  int            `json:"message_status"`
}

// requestBlock 是上行消息的一个内容块。
type requestBlock struct {
	BlockType    int              `json:"block_type"`
	Content      requestBlockBody `json:"content"`
	BlockID      string           `json:"block_id"`
	ParentID     string           `json:"parent_id"`
	MetaInfo     []any            `json:"meta_info"`
	AppendFields []any            `json:"append_fields"`
	// ExtraInfo 是块级扩展：真实网页每块都发一个空对象，缺了不报错但形状不一致。
	ExtraInfo map[string]any `json:"extra_info"`
	// IsFinish 标记块已完整：参考实现的图片附件块与文本块都带 true，
	// 本插件既有文本块保持不带该键，只有图片附件块设置它，避免改变既有请求形状。
	IsFinish bool `json:"is_finish,omitempty"`
	// PatchType 是补丁类型：图片附件块固定为 2（与参考实现一致）。
	PatchType int `json:"patch_type,omitempty"`
}

// requestBlockBody 是上行块体。
type requestBlockBody struct {
	TextBlock       *textBlockPayload       `json:"text_block,omitempty"`
	AttachmentBlock *attachmentBlockPayload `json:"attachment_block,omitempty"`
	PCEventBlock    string                  `json:"pc_event_block"`
}

// textBlockPayload 是文本块内容。
type textBlockPayload struct {
	Text        string `json:"text"`
	IconURL     string `json:"icon_url"`
	IconURLDark string `json:"icon_url_dark"`
	Summary     string `json:"summary"`
}

// attachmentBlockPayload 是附件块内容（block_type=10052）。
type attachmentBlockPayload struct {
	// Attachments 是附件列表，每条图片附件带 uri 与 CDN 地址。
	Attachments []attachmentItem `json:"attachments"`
}

// attachmentItem 是附件块里的一条附件。
type attachmentItem struct {
	// Type 是附件类型：图片固定为 1。
	Type int `json:"type"`
	// Identifier 是附件唯一标识（随机 UUID）。
	Identifier string `json:"identifier"`
	// Image 是图片附件元数据。
	Image attachmentImage `json:"image"`
	// ParseState 是解析状态：图片固定为 0（参考实现原样发送）。
	ParseState int `json:"parse_state"`
	// ReviewState 是审核状态：图片固定为 0（参考实现原样发送）。
	ReviewState int `json:"review_state"`
}

// attachmentImage 是图片附件的元数据体。
type attachmentImage struct {
	// Name 是文件名。
	Name string `json:"name"`
	// URI 是附件引用的图片 uri。
	URI string `json:"uri"`
	// ImageOri 是原始图片信息（CDN 地址与宽高）。
	ImageOri attachmentImageOri `json:"image_ori"`
}

// attachmentImageOri 是图片的原始信息。
type attachmentImageOri struct {
	// URL 是图片可访问的 CDN 地址。
	URL string `json:"url"`
	// Width 是图片像素宽度。
	Width int `json:"width"`
	// Height 是图片像素高度。
	Height int `json:"height"`
	// Format 是图片格式。
	Format string `json:"format"`
	// URLFormats 是多格式地址映射：参考实现发空对象。
	URLFormats map[string]any `json:"url_formats"`
}

// completionOption 承载行为开关。
type completionOption struct {
	SendMessageScene  string `json:"send_message_scene"`
	CreateTimeMS      int64  `json:"create_time_ms"`
	CollectID         string `json:"collect_id"`
	IsAudio           bool   `json:"is_audio"`
	AnswerWithSuggest bool   `json:"answer_with_suggest"`
	// AgentMode 用 omitempty：确认轮的真实请求里没有这个键，写 0 会多出一个
	// 首轮没有的字段，与抓包不一致。
	AgentMode     int  `json:"agent_mode,omitempty"`
	TTSSwitch     bool `json:"tts_switch"`
	NeedDeepThink int  `json:"need_deep_think"`

	// AggregateParams 是必需项，mode_id 缺失会让请求退回纯聊天路径。
	AggregateParams aggregateParams `json:"aggregate_params"`

	ModelConfig modelConfig `json:"model_config"`

	SSERecvEventOptions struct {
		SupportChunkDelta bool `json:"support_chunk_delta"`
	} `json:"sse_recv_event_options"`
	SupportLazyFetchStream bool `json:"support_lazy_fetch_stream"`

	UniqueKey string `json:"unique_key"`
	StartSeq  int    `json:"start_seq"`

	// NeedCreateConversation 要求上游分配新会话；空 conversation_id 且不带它
	// 会被以「参数不合法」拒绝。
	NeedCreateConversation bool `json:"need_create_conversation"`

	// 以下字段一律不写 omitempty：网页端每次都会把它们显式发出去，逐字节对齐
	// 真实请求，避免任何「形状差异」成为排查噪音（2026-11-16 抓包对齐）。
	ClickClearContext     bool           `json:"click_clear_context"`
	ConnectorInfoList     []any          `json:"connector_info_list"`
	DisableSSECache       bool           `json:"disable_sse_cache"`
	EditQueryID           []any          `json:"edit_query_id"`
	FromSuggest           bool           `json:"from_suggest"`
	IsAIPlayground        bool           `json:"is_ai_playground"`
	IsFromClickOption     bool           `json:"is_from_click_option"`
	IsFromClickSoftlink   bool           `json:"is_from_click_softlink"`
	IsRegen               bool           `json:"is_regen"`
	IsReplace             bool           `json:"is_replace"`
	IsSelectText          bool           `json:"is_select_text"`
	MessageFrom           int            `json:"message_from"`
	NoReplaceForRegen     bool           `json:"no_replace_for_regen"`
	RegenInstruction      string         `json:"regen_instruction"`
	RegenQueryID          []any          `json:"regen_query_id"`
	ResendForRegen        bool           `json:"resend_for_regen"`
	SceneType             int            `json:"scene_type"`
	SelectTextAction      string         `json:"select_text_action"`
	SharedAppID           string         `json:"shared_app_id"`
	SharedAppName         string         `json:"shared_app_name"`
	RelatedDeletedMessage map[string]any `json:"related_deleted_message_ids"`

	// RecoveryOption 是恢复/重试参数，网页端每次都带（且 req_create_time_sec 为当前秒）。
	RecoveryOption recoveryOption `json:"recovery_option"`

	// GeneralTaskParam 承载 agent 任务参数，两种形态互斥：视频确认轮填
	// *generalTaskParamPayload 对象，工作模式填 *generalTaskParam 对象。
	// 禁止赋 typed-nil 指针，否则首轮的 nil 判据会失效。
	GeneralTaskParam any `json:"general_task_param,omitempty"`

	// ConversationMode 是会话类型，工作模式填整数 2；技能管线不出现。
	ConversationMode int `json:"conversation_mode,omitempty"`

	// ConversationInitOption 是会话初始化确认项，工作模式必带。
	ConversationInitOption *conversationInitOption `json:"conversation_init_option,omitempty"`

	// ConversationInitExt 承载模型主键与 agent 任务参数，工作模式必带。
	ConversationInitExt *conversationInitExt `json:"conversation_init_ext,omitempty"`

	// IsOldUser / MessageStorageType 仅确认轮出现：真实确认轮 option 里这两个键
	// 有值（true / 0），首轮没有。用指针区分「未设置」与「显式零值」。
	IsOldUser          *bool `json:"is_old_user,omitempty"`
	MessageStorageType *int  `json:"message_storage_type,omitempty"`
}

// conversationInitOption 是会话初始化确认项。
type conversationInitOption struct {
	ProjectID           string `json:"project_id"`
	NeedAckConversation bool   `json:"need_ack_conversation"`
}

// conversationInitExt 是会话初始化扩展参数。
type conversationInitExt struct {
	ModelItemKey    string `json:"model_item_key"`
	ReasoningEffort string `json:"reasoning_effort"`
	ModeID          string `json:"mode_id"`
	AgentTaskParam  string `json:"agent_task_param"`
}

// agentTaskParam 描述 agent 运行环境，initExt 与 general_task_param 两处复用。
type agentTaskParam struct {
	RuntimeType   int    `json:"runtime_type"`
	FolderName    string `json:"folder_name"`
	DeviceName    string `json:"device_name"`
	Workspace     string `json:"workspace"`
	LocalAppID    string `json:"local_app_id"`
	LocalDeviceID string `json:"local_device_id"`
}

// generalTaskParam 是工作模式的任务参数总成。
type generalTaskParam struct {
	Action               int            `json:"action"`
	ThreadLocalMessageID []string       `json:"thread_local_message_id"`
	ProjectID            string         `json:"project_id"`
	RuntimeType          int            `json:"runtime_type"`
	AgentTaskParam       agentTaskParam `json:"agent_task_param"`
	ServerDoCompare      bool           `json:"server_do_compare"`
}

// generalTaskParamPayload 是确认轮 option.general_task_param 的对象形态。
//
// 四个键与真实确认轮逐字对齐；首轮的字符串版本多一层 agent_task_param_change，
// 两者不是同一份数据，不能复用构造逻辑。
type generalTaskParamPayload struct {
	// RuntimeType 是运行类型，确认轮固定 0（首轮字符串版本也是 0）。
	RuntimeType int `json:"runtime_type"`
	// AgentTaskParam 确认轮恒为空对象。
	AgentTaskParam map[string]any `json:"agent_task_param"`
	// ProjectID 确认轮恒为空串。
	ProjectID string `json:"project_id"`
	// ServerDoCompare 确认轮为 true。
	ServerDoCompare bool `json:"server_do_compare"`
}

// recoveryOption 是网页端的恢复选项段。
type recoveryOption struct {
	IsRecovery          bool  `json:"is_recovery"`
	ReqCreateTimeSec    int64 `json:"req_create_time_sec"`
	AppendSSEEventScene int   `json:"append_sse_event_scene"`
}

// aggregateParams 是生成路径选择参数。
type aggregateParams struct {
	MentionSkillList  string `json:"mention_skill_list"`
	MentionPluginList string `json:"mention_plugin_list"`
	MentionExt        string `json:"mention_ext"`
	ConversationMode  string `json:"conversation_mode"`
	ModeID            string `json:"mode_id"`
	ModelItemKey      string `json:"model_item_key"`
	AgentMode         string `json:"agent_mode"`
	ReasoningEffort   string `json:"reasoning_effort"`
	ProviderID        string `json:"provider_id"`
}

// modelConfig 是模型侧配置。
type modelConfig struct {
	ModelItemKey     string         `json:"model_item_key"`
	ModelExtraParams map[string]any `json:"model_extra_params"`
	ReasoningEffort  int            `json:"reasoning_effort"`
}

// nowMillis 返回当前 Unix 毫秒时间戳。
// [参数] 无。
// [返回] 毫秒时间戳。
// 最近修改时间：2026-10-17；改动原因：新增，请求体 create_time_ms 取值。
func nowMillis() int64 {
	return time.Now().UnixMilli()
}

// buildCompletionRequest 组装一轮对话的请求体。
//
// 请求形态由请求阶段决定，不由续接点是否存在决定：工作模式与文本模式在任何
// 阶段都走自己的管线，只有视频确认轮才换形态。详见 request_stage.go。
//
// [参数] input: 请求输入（账号、文本、模式、续接点、意图、视频参数）。
// [返回] 请求体。
// 最近修改时间：2026-12-13 16:15:00；改动原因：入参收敛为单一结构体，消除阶段与续接点并存的陷阱。
func buildCompletionRequest(input requestInput) *completionRequest {
	sa := input.Account
	// 上游 text_block.text 有 262,144 字符硬上限（实测），超限统一在这里裁剪，
	// 保证工作/技能/重试等所有形态发出去都不越过该上限。
	text := clampPrompt(input.Text)
	mode := input.Mode
	resume := input.Resume
	confirm := input.Intent.Stage == stageVideoConfirm
	needCreate := input.Intent.NeedCreate
	// 视频参数在这里归一：调用方漏填时零值必须回落缺省档，
	// 否则确认轮的 chat_ability 会提交 0 秒空档，上游不认。
	video := normalizeVideoParams(input.Video.Duration, input.Video.Resolution, input.Video.Ratio)
	botID := strings.TrimSpace(sa.BotID)
	if botID == "" {
		botID = defaultBotID
	}

	// 上游会话续接状态：本轮启用时用它固定上游会话标识与建会话标记。
	upstream := input.Resume.UpstreamSession

	// 1. 先落地消息块：消息 id 由本地生成，上游只做透传回显。
	localMessageID := randomUUID()
	// 确认轮的浏览器请求里没有 local_conversation_id，留空并由 omitempty 省略。
	localConversationID := ""
	if !confirm {
		localConversationID = "local_" + randomUUID()
	}
	// 2. 上游会话续接：命中锚点时复用同一条上游会话，并把它认成续接而非新建。
	//
	// 三处必须一起改，缺一处上游就认不出历史：
	//   - client_meta.conversation_id  指回原会话；
	//   - client_meta.last_section_id 与 last_message_index  指回上一条提问；
	//   - option.need_create_conversation  置否，否则上游另起新会话。
	//
	// local_conversation_id 也必须复用：上游按它把请求认到同一条会话上，
	// 每轮换新值会让续接退化成孤立的新消息。
	//
	// 只在真正命中锚点时覆盖：未命中时 upstream 里没有上游会话标识，
	// 覆盖会把此刻随机生成的 local_conversation_id 抹成空串，
	// 而它是上游必填项，缺了会被以 710020202 拒绝。
	if upstream.Enabled && !confirm && upstream.Decision.Hit {
		resume.ConversationID = upstream.ConversationID
		resume.SectionID = upstream.SectionID
		resume.MessageIndex = upstream.MessageIndex
		localConversationID = upstream.LocalConversationID
		needCreate = false
	}

	// 3. 序号指针在续接覆盖之后才算：续接点可能把 MessageIndex 换成锚点里的值，
	// 提前算会让续接请求漏掉 last_message_index，上游接不上历史。
	//
	// 新会话（未给续接点）显式发 null，与浏览器一致。
	var lastIndex *int64
	if resume.MessageIndex > 0 {
		messageIndex := resume.MessageIndex
		lastIndex = &messageIndex
	}
	// 4. 内容块：图片附件块必须排在文本块之前，视频确认轮不接受图片输入。
	contentBlocks := make([]requestBlock, 0, len(input.Images)+1)
	if !confirm && !isVideoMode(mode) {
		for _, img := range input.Images {
			contentBlocks = append(contentBlocks, buildImageAttachmentBlock(img))
		}
	}
	contentBlocks = append(contentBlocks, requestBlock{
		BlockType:    blockTypeText,
		BlockID:      randomUUID(),
		ParentID:     "",
		MetaInfo:     []any{},
		AppendFields: []any{},
		ExtraInfo:    map[string]any{},
		Content: requestBlockBody{
			TextBlock: &textBlockPayload{Text: text},
		},
	})
	body := &completionRequest{
		ClientMeta: clientMeta{
			LocalConversationID: localConversationID,
			ConversationID:      resume.ConversationID,
			BotID:               botID,
			LastSectionID:       resume.SectionID,
			LastMessageIndex:    lastIndex,
			LocalPermissions:    localPermissionsFor(),
		},
		Messages: []completionMsg{{
			LocalMessageID: localMessageID,
			MessageStatus:  0,
			ContentBlock:   contentBlocks,
		}},
		UserContext: []any{},
	}

	// 2. 组装 option 与顶层 ext：三条形态不可混用。
	if confirm {
		body.Option = buildConfirmOption(mode, needCreate)
		body.Ext = confirmExt()
		// chat_ability 是确认轮「真正开跑」的唯一开关，必须由构造器负责注入：
		// 交给调用方手工挂会漏，漏了就只剩一段确认文本、不产生任何产物。
		// 参数取调用方给的那一份，与首轮提示词同源——两处各读一遍入参是 0.1.27
		// 出现「承诺 5 秒、提交 10 秒」的直接原因。
		body.ChatAbility = buildVideoConfirmAbility(text, video, videoConfirmModel)
		return body
	}
	if mode.WorkMode {
		body.Option = buildWorkOption(currentConfig(), sa, mode, localMessageID, needCreate)
		generalTaskJSON, errMarshal := json.Marshal(body.Option.GeneralTaskParam)
		if errMarshal != nil {
			// 序列化失败只可能是内部结构不可编码；此时退回技能管线会静默降级，因此仍按工作模式下发空串由上游报错暴露。
			generalTaskJSON = nil
		}
		body.Ext = workModeExt(string(generalTaskJSON))
		return body
	}
	body.Option = buildSkillOption(mode, needCreate)
	body.Ext = skillExt()
	return body
}

// buildWorkOption 构造工作模式（agent_mode=1）的 option 段。
//
// model_item_key 必须同时出现在 conversation_init_ext、model_config、
// aggregate_params 三处，任一处不一致都会让上游回落到账号默认模型。
// [参数] cfg: 运行期配置；sa: 账号；mode: 生成模式；localMessageID: 本轮消息 id；
// needCreate: 是否新建会话。
// [返回] option 段。
// 最近修改时间：2026-11-27 00:50:00；改动原因：恢复工作模式请求协议。
func buildWorkOption(cfg Config, sa *StoredAuth, mode generationMode, localMessageID string, needCreate bool) completionOption {
	modeID := strings.TrimSpace(cfg.WorkModeID)
	if modeID == "" {
		modeID = defaultWorkModeID
	}
	effort := strings.TrimSpace(mode.ReasoningEffort)
	if effort == "" {
		effort = defaultWorkReasoningEffort
	}
	memoryProfile := strings.TrimSpace(mode.MemoryProfile)
	if memoryProfile == "" {
		memoryProfile = cfg.WorkMemoryProfile
	}
	totalWindow := strings.TrimSpace(mode.TotalWindow)
	if totalWindow == "" {
		totalWindow = cfg.WorkTotalWindow
	}

	// 1. 组装 agent 任务参数：网页来源六字段全空，runtime_type 固定 1。
	taskParam := agentTaskParam{RuntimeType: 1}
	taskParamJSON, errTask := json.Marshal(taskParam)
	if errTask != nil {
		taskParamJSON = nil
	}

	// 2. 组装 option 主体：三处 model_item_key 取同一个值。
	option := completionOption{
		CreateTimeMS:           nowMillis(),
		AgentMode:              1,
		NeedDeepThink:          needDeepThinkOn,
		UniqueKey:              randomUUID(),
		NeedCreateConversation: needCreate,
		ConversationMode:       workConversationMode,
		ConversationInitOption: &conversationInitOption{NeedAckConversation: true},
		ConversationInitExt: &conversationInitExt{
			ModelItemKey:    mode.ModelItemKey,
			ReasoningEffort: effort,
			ModeID:          modeID,
			AgentTaskParam:  string(taskParamJSON),
		},
		ModelConfig: modelConfig{
			ModelItemKey: mode.ModelItemKey,
			ModelExtraParams: map[string]any{
				"memory_profile":    memoryProfile,
				"total_window_size": totalWindow,
			},
			ReasoningEffort: atoiSafe(effort),
		},
		AggregateParams: aggregateParams{
			MentionSkillList:  "[]",
			MentionPluginList: "[]",
			MentionExt:        "[{}]",
			ConversationMode:  strconv.Itoa(workConversationMode),
			ModeID:            modeID,
			ModelItemKey:      mode.ModelItemKey,
			AgentMode:         "1",
			ReasoningEffort:   effort,
		},
	}
	option.SSERecvEventOptions.SupportChunkDelta = true
	option.SupportLazyFetchStream = true

	// 3. 补齐网页端每次都会显式发送的默认值段。
	option.ConnectorInfoList = []any{}
	option.EditQueryID = []any{}
	option.RegenQueryID = []any{}
	option.RelatedDeletedMessage = map[string]any{}
	option.RecoveryOption = recoveryOption{ReqCreateTimeSec: time.Now().Unix()}

	// 4. 工作模式固定声明老用户与消息存储类型。
	var isOldUser = true
	var storageType = 0
	option.IsOldUser = &isOldUser
	option.MessageStorageType = &storageType

	// 4. 组装 general_task_param；网页来源不带任何客户端沙箱字段。
	option.GeneralTaskParam = &generalTaskParam{
		ThreadLocalMessageID: []string{localMessageID},
		RuntimeType:          1,
		AgentTaskParam:       taskParam,
		ServerDoCompare:      true,
	}
	return option
}

// workModeExt 返回工作模式的顶层 ext 段（8 键）。
// [参数] generalTaskJSON: 已序列化的 general_task_param 串。
// [返回] 顶层 ext 字典。
// 最近修改时间：2026-11-27 00:50:00；改动原因：恢复工作模式顶层扩展。
func workModeExt(generalTaskJSON string) map[string]string {
	return map[string]string{
		"general_task_param":            generalTaskJSON,
		"use_deep_think":                strconv.Itoa(needDeepThinkOn),
		"agent_mode":                    "1",
		"conversation_init_option":      "{\"project_id\":\"\",\"need_ack_conversation\":true}",
		"sub_conv_firstmet_type":        "1",
		"collection_id":                 "",
		"is_finish":                     "1",
		"commerce_credit_config_enable": "0",
	}
}

// localPermissionsFor 返回本地权限声明列表。
//
// status=3 是网页端真实取值（浏览器抓包 confirmed）。旧实现曾给工作模式报 1，
// 来自「客户端已授权」的错误推断，会让网页来源的请求被判成客户端协议
// （-1 delegated input protocol violation，2026-11-16 实测）。
// [参数] 无。
// [返回] 权限声明列表。
// 最近修改时间：2026-11-17 00:55:00；改动原因：工作模式删除，去掉无意义的入参。
func localPermissionsFor() []permission {
	// 1. 固定取值，与真实网页对齐。
	const status = 3

	// 2. 三条权限同名同值，缺一条会被上游当能力声明不完整。
	return []permission{
		{PermissionName: "ACCESS_COARSE_LOCATION", Status: status},
		{PermissionName: "ACCESS_FINE_LOCATION", Status: status},
		{PermissionName: "ACCESS_BACKGROUND_LOCATION", Status: status},
	}
}

// buildSkillOption 构造网页端技能管线的 option 段。
//
// 该链路已验证可用，字段取值保持不变：mode_id 固定 "1"、model_item_key "0"、
// agent_mode 2；生视频靠 mention_skill_list 激活。
// [参数] mode: 生成模式（Skill 决定 skill 清单）；needCreate: 是否新建会话。
// [返回] option 段。
// 最近修改时间：2026-11-14 02:30:00；改动原因：从 buildCompletionRequest 抽出，行为不变。
func buildSkillOption(mode generationMode, needCreate bool) completionOption {
	// 1. 固定字段一气写完：该组合已在上游验证可用，逐字段改动会打断生成链路。
	option := completionOption{
		AgentMode:     2,
		CreateTimeMS:  nowMillis(),
		NeedDeepThink: 0,
		AggregateParams: aggregateParams{
			MentionSkillList:  "[]",
			MentionPluginList: "[]",
			MentionExt:        "[{}]",
			ModeID:            "1",
			ModelItemKey:      "0",
			AgentMode:         "2",
			ReasoningEffort:   "3",
		},
		ModelConfig: modelConfig{
			ModelItemKey:     "0",
			ModelExtraParams: map[string]any{},
			ReasoningEffort:  3,
		},
		UniqueKey:              randomUUID(),
		NeedCreateConversation: needCreate,
	}
	// 2. 两个流式开关必须显式打开，否则拿不到增量帧。
	option.SSERecvEventOptions.SupportChunkDelta = true
	option.SupportLazyFetchStream = true

	// 3. 网页端每次都会显式发送这些默认值段，逐字节对齐真实请求。
	option.ConnectorInfoList = []any{}
	option.EditQueryID = []any{}
	option.RegenQueryID = []any{}
	option.RelatedDeletedMessage = map[string]any{}
	option.RecoveryOption = recoveryOption{
		IsRecovery:          false,
		ReqCreateTimeSec:    time.Now().Unix(),
		AppendSSEEventScene: 0,
	}

	// 4. 生成请求必须显式点名 skill，否则上游按普通对话处理。
	if mode.Skill > 0 {
		option.AggregateParams.MentionSkillList = fmt.Sprintf("[%d]", mode.Skill)
	}
	return option
}

// skillExt 返回网页端技能链路的顶层 ext 段。
// 网页端把扩展放在**顶层** ext（不是 option.ext），首轮共 6 键。
// [参数] 无。
// [返回] ext 字典。
// 最近修改时间：2026-11-14 02:30:00；改动原因：从 buildCompletionRequest 抽出，取值不变。
func skillExt() map[string]string {
	// 1. 技能链路的 general_task_param 是空壳，仅占位。
	generalTaskParam, _ := json.Marshal(map[string]any{
		"runtime_type":     0,
		"agent_task_param": map[string]any{},
		"agent_task_param_change": map[string]any{
			"runtime_changed":           false,
			"device_changed":            false,
			"sandbox_auth_type_changed": false,
		},
		"project_id":               "",
		"need_modify_conversation": false,
	})
	// 2. 固定键值：agent_mode=2 与 use_deep_think=0 是技能链路的标志位。
	return map[string]string{
		"agent_mode":                    "2",
		"use_deep_think":                "0",
		"general_task_param":            string(generalTaskParam),
		"collection_id":                 "",
		"is_finish":                     "1",
		"commerce_credit_config_enable": "0",
	}
}

// buildConfirmOption 构造视频确认轮的 option 段。
//
// 确认轮与首轮不是同一份形态（2026-11-17 抓包逐字段对比）：
//   - agent_mode 键整个不出现（首轮是 2）；
//   - aggregate_params 六个路径字段全为空串（首轮是 mode_id=1 / agent_mode=2 …）；
//   - model_config 只留空 model_item_key 与空 map，没有 reasoning_effort；
//   - need_create_conversation=false（必须续接既有会话）；
//   - 多出 general_task_param 对象、is_old_user、message_storage_type 三项。
//
// 上游只认「续接点 + chat_ability」这一组合来真正开跑，路径参数留空是它的正常
// 形态；照首轮那样填满反而会被当成新的一轮对话。
// [参数] mode: 生成模式（仅用于注释语义，确认轮不写路径参数）；needCreate 恒 false。
// [返回] option 段。
// 最近修改时间：2026-11-17 01:36:00；改动原因：新增，视频两段式的第二段形态。
func buildConfirmOption(mode generationMode, needCreate bool) completionOption {
	// 1. 基础字段与技能轮同源，但路径参数一律留空。
	option := completionOption{
		CreateTimeMS:  nowMillis(),
		NeedDeepThink: 0,
		AggregateParams: aggregateParams{
			MentionSkillList:  "[]",
			MentionPluginList: "[]",
			MentionExt:        "[{}]",
		},
		ModelConfig: modelConfig{
			ModelItemKey:     "",
			ModelExtraParams: map[string]any{},
		},
		UniqueKey:              randomUUID(),
		NeedCreateConversation: needCreate,
		GeneralTaskParam: &generalTaskParamPayload{
			RuntimeType:     0,
			AgentTaskParam:  map[string]any{},
			ProjectID:       "",
			ServerDoCompare: true,
		},
	}
	// 2. 两个流式开关与首轮一致，否则拿不到增量帧。
	option.SSERecvEventOptions.SupportChunkDelta = true
	option.SupportLazyFetchStream = true

	// 3. 三个「仅确认轮出现」的标量：显式置值，靠指针与 omitempty 表达存在性。
	isOldUser := true
	storageType := 0
	option.IsOldUser = &isOldUser
	option.MessageStorageType = &storageType

	// 4. 网页端默认值段与首轮一致。
	option.ConnectorInfoList = []any{}
	option.EditQueryID = []any{}
	option.RegenQueryID = []any{}
	option.RelatedDeletedMessage = map[string]any{}
	option.RecoveryOption = recoveryOption{
		IsRecovery:          false,
		ReqCreateTimeSec:    time.Now().Unix(),
		AppendSSEEventScene: 0,
	}
	// 5. 确认轮不点名 skill：走的是 chat_ability 而不是 mention_skill_list。
	_ = mode
	return option
}

// confirmExt 返回视频确认轮的顶层 ext 段。
//
// 与首轮 skillExt 的差异：没有 agent_mode / use_deep_think / sub_conv_firstmet_type，
// 多一个 answer_with_suggest="0"，且 general_task_param 换成确认轮那份对象序列化。
// [参数] 无。
// [返回] ext 字典。
// 最近修改时间：2026-11-17 01:36:00；改动原因：新增，确认轮 ext 只有 5 键。
func confirmExt() map[string]string {
	taskParam, _ := json.Marshal(generalTaskParamPayload{
		RuntimeType:     0,
		AgentTaskParam:  map[string]any{},
		ProjectID:       "",
		ServerDoCompare: true,
	})
	return map[string]string{
		"answer_with_suggest":           "0",
		"general_task_param":            string(taskParam),
		"collection_id":                 "",
		"is_finish":                     "1",
		"commerce_credit_config_enable": "0",
	}
}

// buildVideoConfirmAbility 组装视频确认轮的 chat_ability。
//
// ability_param 是**字符串套 JSON**：真实网页这么发，拆成对象会与抓包不一致。
// reply_message_format 里的 %s 是上游回填视频描述的位置，不是本地格式化占位，
// 必须原样送出。
// [参数] text: 用户在确认轮输入的文本（真实网页原样回填进 user_input_content）；
// params: 目标参数（时长/清晰度/比例），必须与首轮提示词里给出的一致；
// model: 上游模型代号。
// [返回] 能力声明。
// 最近修改时间：2026-11-17 21:52:00；改动原因：三个参数改从 videoParams 取，避免与首轮脱钩。
func buildVideoConfirmAbility(text string, params videoParams, model string) *chatAbility {
	param, _ := json.Marshal(map[string]any{
		"ratio":      params.Ratio,
		"model":      model,
		"duration":   params.Duration,
		"resolution": params.Resolution,
		"input_box_content": map[string]any{
			"user_input_content":   text,
			"reply_message_format": "生成视频：%s",
		},
	})
	return &chatAbility{
		AbilityType:  abilityTypeVideoGen,
		AbilityParam: string(param),
	}
}

// appendVideoParamHint 把目标参数追加到首轮提示词末尾。
//
// 为什么要写进提示词：上游是让模型读提示词、再由模型回出「参数确认」文本的。
// 不把参数说清楚，模型会按自己的默认值回出确认文本，而确认轮的 chat_ability
// 用的是调用方给的值——两段就脱钩了（0.1.27 的「承诺 5 秒、提交 10 秒」）。
// 缺省参数时一字不加：不传参数的老调用方请求体必须与之前逐字节一致。
// [参数] prompt: 折叠后的提示词；mode: 生成模式；params: 归一后的视频参数。
// [返回] 可能要追加参数要求的新提示词。
// 最近修改时间：2026-11-17 21:52:00；改动原因：新增，首轮提示词必须与确认轮同源。
func appendVideoParamHint(prompt string, mode generationMode, params videoParams) string {
	// 1. 只有视频能力且参数非缺省才追加：其余情况保持原样。
	if mode.Kind != "video" || params.isDefault() {
		return prompt
	}

	// 2. 单独成段，避免与用户原话粘连成一个长句被模型忽略。
	return fmt.Sprintf("%s\n\n视频参数要求：时长 %d 秒、清晰度 %s、画面比例 %s。请直接按这组参数生成，不要再改成其它值。",
		prompt, params.Duration, params.Resolution, params.Ratio)
}

// completionEvent 是一条解码后的 SSE 事件。
type completionEvent struct {
	// Name 是 "event:" 字段。
	Name string
	// Data 是 "data:" 负载（多行 data 以换行拼接）。
	Data []byte
}

// responseBlock 是流式消息中的一个内容块。
//
// Content 用 RawMessage：流式端点内联下发对象，而存储会话端点会二次编码，
// 两种形态都由调用方各自解析。
type responseBlock struct {
	BlockType int             `json:"block_type"`
	BlockID   string          `json:"block_id"`
	Content   json.RawMessage `json:"content"`
	IsFinish  bool            `json:"is_finish"`
	PatchType int             `json:"patch_type"`
}

// blockContent 是本插件读取的块体并集。
type blockContent struct {
	TextBlock     *textBlockContent `json:"text_block"`
	CreationBlock json.RawMessage   `json:"creation_block"`
}

// textBlockContent 是下行文本块内容。
type textBlockContent struct {
	Text string `json:"text"`
}

// streamMessageContent 是 STREAM_MSG_NOTIFY / STREAM_CHUNK 的 content 对象。
type streamMessageContent struct {
	ContentBlock  []responseBlock `json:"content_block"`
	ContentStatus int             `json:"content_status"`
	Ext           json.RawMessage `json:"ext"`
}

// textOf 拼接消息中的文本块。
// [参数] 无。
// [返回] 文本内容。
// 最近修改时间：2026-10-17；改动原因：新增，文本增量提取。
func (m *streamMessageContent) textOf() string {
	var b strings.Builder
	for i := range m.ContentBlock {
		if m.ContentBlock[i].BlockType != blockTypeText {
			continue
		}
		var c blockContent
		if json.Unmarshal(m.ContentBlock[i].Content, &c) != nil || c.TextBlock == nil {
			continue
		}
		b.WriteString(c.TextBlock.Text)
	}
	return b.String()
}

// reasoningOf 拼接深度思考块。
// [参数] 无。
// [返回] 思考内容。
// 最近修改时间：2026-10-17；改动原因：新增，reasoning_content 数据来源。
func (m *streamMessageContent) reasoningOf() string {
	var b strings.Builder
	for i := range m.ContentBlock {
		if m.ContentBlock[i].BlockType != blockTypeDeepThink {
			continue
		}
		var c blockContent
		if json.Unmarshal(m.ContentBlock[i].Content, &c) != nil || c.TextBlock == nil {
			continue
		}
		b.WriteString(c.TextBlock.Text)
	}
	return b.String()
}

// patchOp 是 STREAM_CHUNK 的增量补丁项。
type patchOp struct {
	PatchObject int        `json:"patch_object"`
	PatchType   int        `json:"patch_type"`
	PatchValue  patchValue `json:"patch_value"`
}

// patchValue 是补丁值。
//
// ContentBlock 是当前形态；Content 是旧包装，部分补丁类型仍在用，两种都要认。
type patchValue struct {
	ContentBlock []responseBlock    `json:"content_block"`
	Content      messageContentBody `json:"content"`
	Ext          json.RawMessage    `json:"ext"`
}

// blocks 返回补丁携带的全部块（兼容两种拼写）。
// [参数] 无。
// [返回] 内容块列表。
// 最近修改时间：2026-10-17；改动原因：新增，双形态兼容。
func (p *patchValue) blocks() []responseBlock {
	if len(p.ContentBlock) > 0 {
		return p.ContentBlock
	}
	return p.Content.ContentBlock
}

// textOf 拼接补丁中的文本块。
//
// 空 text_block 只是保持块 id 存活，不是内容，不能当增量。
// [参数] 无。
// [返回] 文本内容。
// 最近修改时间：2026-10-17；改动原因：新增，补丁文本提取。
func (p *patchValue) textOf() string {
	var out strings.Builder
	for _, b := range p.blocks() {
		if b.BlockType != blockTypeText {
			continue
		}
		var c blockContent
		if json.Unmarshal(b.Content, &c) != nil || c.TextBlock == nil {
			continue
		}
		out.WriteString(c.TextBlock.Text)
	}
	return out.String()
}

// messageContentBody 是补丁与整消息共用的 content 包装。
type messageContentBody struct {
	ContentBlock []responseBlock `json:"content_block"`
}

// streamError 是 STREAM_ERROR 事件的负载。
//
// extra.decision 是关键：710022004 看起来像限流（error_msg 写的就是 "rate limited"），
// 实际是上游弹的人机验证，判定依据全在 decision 里（type=verify /
// subtype=semantic_reasoning / log_id）。不解析它就只能靠错误码猜成因，
// 0.1.21 正是这样把「人机验证」误判成「设备指纹不匹配」的。
type streamError struct {
	ErrorCode int    `json:"error_code"`
	ErrorMsg  string `json:"error_msg"`
	Extra     struct {
		Decision string `json:"decision"`
		Ack      string `json:"ack"`
	} `json:"extra"`
}

// verifyDecision 是 extra.decision 里与「人机验证」相关的那部分字段。
//
// 上游把 decision 编成一段 JSON 字符串塞在 extra 里，字段名与含义见
// 2026-11-16 实测帧：type=verify、subtype=semantic_reasoning、
// from=shark_admin、verify_scene=doubao_message_web。
type verifyDecision struct {
	Code        string `json:"code"`
	From        string `json:"from"`
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	Region      string `json:"region"`
	LogID       string `json:"log_id"`
	VerifyScene string `json:"verify_scene"`
}

// verifyOf 解析 extra.decision，判定这次失败是否由人机验证触发。
// [参数] 无。
// [返回] 人机验证信息；不是验证帧或解析失败时返回 nil。
// 最近修改时间：2026-11-16 06:05:00；改动原因：新增，710022004 的真实成因要靠 decision 判定。
func (e *streamError) verifyOf() *verifyDecision {
	// 1. decision 是嵌套 JSON 字符串，空串直接排除。
	raw := strings.TrimSpace(e.Extra.Decision)
	if raw == "" {
		return nil
	}

	// 2. 只认 type=verify，其他决策类型不改变提示口径。
	var d verifyDecision
	if json.Unmarshal([]byte(raw), &d) != nil || d.Type != "verify" {
		return nil
	}
	return &d
}

// streamErrorHint 把 STREAM_ERROR 帧翻译成面向用户的文案。
//
// 有 decision 的验证帧优先走验证文案：错误码本身（710022004）在两种成因下
// 完全相同，只有 decision 能区分「人机验证」与「真的被限流」。
// [参数] e: 已解析的错误帧。
// [返回] 中文提示。
// 最近修改时间：2026-11-16 06:05:00；改动原因：新增，验证帧按 decision 给专项文案。
func streamErrorHint(e *streamError) string {
	// 1. 人机验证帧：说清要做什么，并带上游 log_id 便于对账。
	if d := e.verifyOf(); d != nil {
		return fmt.Sprintf("上游要求人机验证（%s，语义选图）：该账号已进入验证态，需要在浏览器里登录同一账号并手动完成一次验证（豆包网页任意发一句话，弹出的九宫格按要求拖图即可）；验证通过后账号即恢复，无需重新授权。上游 log_id=%s，verify_scene=%s", d.Subtype, d.LogID, d.VerifyScene)
	}

	// 2. 其他错误帧沿用错误码文案。
	return statusCodeHint(e.ErrorCode, e.ErrorMsg)
}

// parseStreamError 解码 STREAM_ERROR 事件。
// [参数] data: 事件负载。
// [返回] 错误结构；不是错误帧时第二返回值为 false。
// 最近修改时间：2026-11-16 06:00:00；改动原因：新增 extra.decision 解析，用于区分人机验证与限流。
func parseStreamError(data []byte) (*streamError, bool) {
	var e streamError
	if json.Unmarshal(data, &e) != nil || e.ErrorCode == 0 {
		return nil, false
	}
	return &e, true
}

// scanSSE 逐帧解析 SSE 流。
//
// 分帧规则：空行结束一帧；"event:" 取事件名；"data:" 可多行，以换行拼接。
// 缓冲区放大到 8MiB：生成块携带图片数据时单行可轻易超过 bufio 默认的 64KiB，
// 否则会被当成超长行丢弃。
// onEvent 返回 false 表示调用方已拿到所需内容，立即停止读取。
// [参数] r: 流读取器；onEvent: 事件回调。
// [返回] 读取错误。
// 最近修改时间：2026-10-17；改动原因：新增，SSE 分帧核心。
func scanSSE(r io.Reader, onEvent func(completionEvent) bool) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8<<20)

	var current completionEvent
	flush := func() bool {
		if current.Name == "" && len(current.Data) == 0 {
			return true
		}
		keep := onEvent(current)
		current = completionEvent{}
		return keep
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if !flush() {
				return nil
			}
		case strings.HasPrefix(line, "event:"):
			current.Name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			chunk := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if len(current.Data) > 0 {
				current.Data = append(current.Data, '\n')
			}
			current.Data = append(current.Data, chunk...)
		}
	}
	// 流结束时若没有尾随空行，最后一帧仍然有效。
	if !flush() {
		return nil
	}
	return scanner.Err()
}

// samanthaStreamError 把上游非 200 的响应体解成结构化错误。
//
// samantha 通道出问题时上游仍会回 JSON 而非 SSE，若不还原业务码，换号与冷却
// 只能看到一个裸 HTTP 状态，把「账号被风控」误判成「上游故障」。
// [参数] status: HTTP 状态码；payload: 响应体（已截断）。
// [返回] 结构化上游错误。
// 最近修改时间：2026-12-12 17:05:00；改动原因：新增，samantha 非 200 响应结构化。
func samanthaStreamError(status int, payload []byte) error {
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"message"`
	}
	code := 0
	message := strings.TrimSpace(string(payload))
	if json.Unmarshal(payload, &body) == nil {
		if body.Code != 0 {
			code = body.Code
		}
		if strings.TrimSpace(body.Msg) != "" {
			message = body.Msg
		}
	}
	if len(message) > 200 {
		message = message[:200]
	}
	return &upstreamError{
		StatusCode: status,
		Code:       code,
		Message:    fmt.Sprintf("上游返回 HTTP %d：%s", status, message),
	}
}

// streamSamanthaCompletion 发起一次 samantha 对话请求并逐帧回调。
//
// 与 streamCompletion 的结构刻意保持一致（同样的闸门、同样的 msToken 采纳、
// 同样的 jar 落盘），差别只在三处，都是通道本身的属性：
//  1. 端点走 samanthaURL，不带 msToken 与 a_bogus 签名；
//  2. 请求体是 samanthaCompletionRequest，不复用 completionRequest；
//  3. 分帧器兼容 event_type/event_data 形态，见 scanSamanthaStream。
//
// [参数] ctx: 上下文；sa: 账号；body: samantha 请求体；deepThink: 是否开深度思考；
// onEvent: 事件回调（返回 false 提前结束）。
// [返回] 请求或读取错误。
// 最近修改时间：2026-12-12 17:05:00；改动原因：新增，免签名通道发流。
func streamSamanthaCompletion(ctx context.Context, sa *StoredAuth, body *samanthaCompletionRequest, deepThink bool, onEvent func(completionEvent) bool) error {
	// 1. 先编码请求体：后续几个分支都要用原始字节，避免重复序列化。
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		return fmt.Errorf("编码 samantha 请求失败：%w", errMarshal)
	}

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, samanthaURL(sa), bytes.NewReader(raw))
	if errReq != nil {
		return fmt.Errorf("构造 samantha 请求失败：%w", errReq)
	}
	for key, values := range samanthaRequestHeaders() {
		for _, v := range values {
			req.Header.Set(key, v)
		}
	}

	// 2. 与 chat 通道共用传输层与闸门：并发配额是账号级的，分两条通道只会削弱限制。
	client, jar := newUpstreamClient(sa, 0)
	ticket, errTicket := acquireUpstream(ctx, sa.AuthID, upstreamKindChat)
	if errTicket != nil {
		return errTicket
	}
	var gateErr error
	defer func() {
		releaseUpstream(ticket, gateErr)
	}()

	resp, errDo := client.Do(req)
	if errDo != nil {
		gateErr = errDo
		return fmt.Errorf("请求 samantha 上游失败：%w", errDo)
	}
	defer resp.Body.Close()
	defer func() {
		_ = jar.persist(sa)
	}()

	// 3. msToken 仍要接：即便本通道当前不用它签名，它也是账号下一条 /chat/completion
	//    请求的凭据，丢了等于让视频链路提前过期。
	adoptMsTokenFromHeader(sa, jar, resp.Header)

	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		gateErr = samanthaStreamError(resp.StatusCode, payload)
		return gateErr
	}

	// 4. 流内错误同样不体现在返回值上，另行截取业务码供闸门判定。
	errStream := scanSamanthaStream(resp.Body, wrapStreamErrorProbe(onEvent, &gateErr))
	return errStream
}

// newUpstreamClient 构造带上游凭据的 HTTP 客户端。
//
// 使用 durableJar 而非原始 header：上游下发的 Set-Cookie 需要被捕获并落盘
// （见 cookiejar.go）。已落盘的快照优先，首次导入的账号用原始 header 播种。
// 播种完成后先补一次替代会话 Cookie（ttwid）：4 条 session Cookie 已被出站
// 过滤掉，没有 ttwid 的请求会拿到空响应而非报错，属于最难排查的静默失败。
// [参数] sa: 账号；timeout: 客户端超时，0 表示不设（流式请求由 context 约束）。
// [返回] HTTP 客户端与 Jar。
// 最近修改时间：2026-11-15 15:56:00；改动原因：播种后自动补齐替代会话 Cookie。
func newUpstreamClient(sa *StoredAuth, timeout time.Duration) (*http.Client, *durableJar) {
	jar := newDurableJar()
	if len(sa.Cookies) > 0 {
		jar.restore(sa.Cookies)
	} else {
		jar.seedFromHeader(sa.CookieHeader, doubaoSiteHost+"/")
	}
	if sa.PhysicalPath != "" {
		jar.bind(sa.PhysicalPath)
	}
	// 1. 缺 ttwid 时先预热一次站点首页；失败不阻断，请求仍会发出（只是可能空响应）。
	_ = warmUpFallbackCookie(jar, 0)
	// 流式请求同样走共享传输层：默认 Transport 的 10s 握手超时会让慢节点
	// 直接断连，而回复可能已在上游开始生成、无法重来。
	return &http.Client{Jar: jar, Transport: sharedUpstreamTransport, Timeout: timeout}, jar
}

// applyUpstreamHeaders 设置业务端点所需的请求头。
//
// 固定用网页端 UA 与单值 agw-js-conv：换客户端 UA 会被上游按「桌面端协议」
// 解析请求体，与实际 body 形状不符，直接回 -1 delegated input protocol
// violation（2026-11-16 实测）。
// [参数] req: 请求。
// [返回] 无。
// 最近修改时间：2026-11-17 00:55:00；改动原因：工作模式删除，去掉无意义的入参。
func applyUpstreamHeaders(req *http.Request) {
	// 1. 只上报网页端那一套。
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Origin", doubaoSiteHost)
	req.Header.Set("Referer", doubaoSiteHost+"/chat/")
	req.Header.Set("Agw-Js-Conv", "str")
}

// completionEndpointOverride 是 /chat/completion 端点的测试覆盖点；非空时优先使用。
// 生产路径下始终为空，端点由 doubaoSiteHost + 路径常量拼装。
var completionEndpointOverride string

// swapCompletionEndpoint 临时覆盖对话端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-10-17；改动原因：新增，让流式链路可在 httptest 下验证。
func swapCompletionEndpoint(endpoint string) func() {
	prev := completionEndpointOverride
	completionEndpointOverride = endpoint
	return func() { completionEndpointOverride = prev }
}

// completionURL 返回对话端点完整地址（测试可通过 swapCompletionEndpoint 覆盖）。
//
// 用网页端参数集（aid=497858、doubao_device_platform=web、web_platform=browser）：
// 换客户端参数集会让上游按桌面端协议解析，与实际 body 形状不符，直接回 -1
// （2026-11-16 实测）。
//
// 必须补齐字节风控签名（msToken + a_bogus），否则上游直接回 710022002
// 「当前服务访问频繁」，与账号状态无关（见 sign.go）。
// [参数] sa: 账号（提供设备级标识与 msToken）；body: 即将发送的请求体（a_bogus 覆盖 body）。
// [返回] 完整 URL。
// 最近修改时间：2026-11-17 00:55:00；改动原因：工作模式删除，去掉无意义的入参。
func completionURL(sa *StoredAuth, body []byte) string {
	// 1. 测试覆盖点优先，保证流式链路能在 httptest 下验证。
	if completionEndpointOverride != "" {
		return completionEndpointOverride
	}

	// 2. 参数集固定；签名在参数集之后做，先签再改会失效。
	return signChatCompletionURL(sa, endpointURL(sa, "/chat/completion", nil), body)
}

// streamCompletion 发起一次 /chat/completion 请求并逐帧回调。
//
// 流式请求不设客户端超时：回复可能持续数分钟，由 ctx 的 deadline 约束。
// [参数] ctx: 上下文；sa: 账号；body: 请求体；onEvent: 事件回调（返回 false 提前结束）。
// [返回] 请求或读取错误。
// 最近修改时间：2026-11-21 15:10:00；改动原因：接管响应头下发的新 msToken，实现自动续期。
func streamCompletion(ctx context.Context, sa *StoredAuth, body *completionRequest, onEvent func(completionEvent) bool) error {
	// 1. 先编码请求体：签名要吃真实 body，必须先序列化再签。
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		return fmt.Errorf("编码请求失败：%w", errMarshal)
	}

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, completionURL(sa, raw), bytes.NewReader(raw))
	if errReq != nil {
		return fmt.Errorf("构造请求失败：%w", errReq)
	}
	// 与 /im/* 相反：本端点只接受纯 application/json。
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Accept", "text/event-stream")
	applyUpstreamHeaders(req)

	// 2. 流式请求不设客户端超时，回复可能持续数分钟，由 ctx 约束。
	client, jar := newUpstreamClient(sa, 0)
	ticket, errTicket := acquireUpstream(ctx, sa.AuthID, upstreamKindChat)
	if errTicket != nil {
		return errTicket
	}
	// gateErr 承载本次调用中闸门需要看见的错误，归还时据此判断要不要写软退避。
	var gateErr error
	defer func() {
		releaseUpstream(ticket, gateErr)
	}()

	resp, errDo := client.Do(req)
	if errDo != nil {
		gateErr = errDo
		return fmt.Errorf("请求上游失败：%w", errDo)
	}
	defer resp.Body.Close()
	defer func() {
		// 滚动下发的设备 Cookie 在请求结束后落盘；失败不影响本次回复。
		_ = jar.persist(sa)
	}()

	// 3. 顺手接住上游递过来的新 msToken：这是唯一的自动续期通道。
	//    为什么必须在这里收：`mssdk.bytedance.com` 的换 token 端点要设备侧加密
	//    串 strData，插件算不出来；而每一次 /chat/completion 的响应头都会带一个
	//    全新的 x-ms-token（2026-11-21 实测连发 5 次拿到 5 个互不相同的值）。
	//    丢掉它，账号里的 token 就只能靠用户重新点书签刷新。
	adoptMsTokenFromHeader(sa, jar, resp.Header)

	// 4. 非 200 一律转结构化上游错误，供换号与冷却判定使用。
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		gateErr = &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("上游返回 HTTP %d：%s", resp.StatusCode, truncateText(string(payload), 200)),
		}
		return gateErr
	}

	// 5. 流内错误不体现在 scanSSE 的返回值上，另行截取一次业务码供闸门判定。
	errStream := scanSSE(resp.Body, wrapStreamErrorProbe(onEvent, &gateErr))
	return errStream
}

// wrapStreamErrorProbe 包装事件回调，把流内业务码顺带记进 cause 供闸门判定。
// [参数] onEvent: 调用方的事件回调；cause: 承接流内错误的指针。
// [返回] 包装后的事件回调。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增，让闸门能看到 HTTP 200 下的流内限流码。
func wrapStreamErrorProbe(onEvent func(completionEvent) bool, cause *error) func(completionEvent) bool {
	return func(ev completionEvent) bool {
		if ev.Name == "STREAM_ERROR" || ev.Name == "ERROR" {
			if e, ok := parseStreamError(ev.Data); ok && *cause == nil {
				// 风控决策随错误一起带走：判定凭证级冷却要用它，不能只看错误码。
				decision := e.verifyOf()
				var riskDec *riskDecision
				if decision != nil {
					riskDec = &riskDecision{Type: decision.Type, Subtype: decision.Subtype, VerifyScene: decision.VerifyScene, LogID: decision.LogID}
				}
				*cause = &upstreamError{Code: e.ErrorCode, Message: streamErrorHint(e), Decision: riskDec}
			}
		}
		return onEvent(ev)
	}
}

// msTokenHeader 是上游下发新 msToken 的响应头名。
//
// 头名大小写不敏感（HTTP/1.1 规定），这里按规范小写书写。
const msTokenHeader = "x-ms-token"

// adoptMsTokenFromHeader 把响应头里的新 msToken 写回账号并落盘。
//
// 为什么整个续期机制只靠这一个响应头：`mssdk.bytedance.com/web/r/token` 需要
// 设备侧加密串 `strData`，缺它恒回 resultCode:-3（2026-11-21 四组对照实测，
// 带 Cookie、带 body、GET/POST 都只回同一个 12 字节 protobuf 状态码，不含 token）。
// 而 `/chat/completion` 每次业务请求都会随响应头递一个新的 x-ms-token，
// 因此只要正常出一次字，账号里的 token 就被换成上游刚签发的那个。
//
// 落盘优先交给 Jar：它带着「文件被外部替换就放弃写入」的闸门，避免本进程用
// 旧快照盖掉用户刚导入的新凭据。
// [参数] sa: 账号，MsToken 会被就地更新。
// [参数] jar: 本次请求绑定的持久化 Jar，可为 nil。
// [参数] header: 上游响应头。
// [返回] 无。写入失败只记日志：token 缺失不影响本次回复，只影响下一次续期机会。
// 最近修改时间：2026-11-21 15:10:00；改动原因：新增，从响应头实现 msToken 自动续期。
func adoptMsTokenFromHeader(sa *StoredAuth, jar *durableJar, header http.Header) {
	if sa == nil || header == nil {
		return
	}
	// 1. 取头并做形态粗筛：上游对 token 只按形态/长度粗判，截断或乱码的值会被
	//    当成伪造并回 710022002，因此宁可继续用旧值，也不要把脏值写进账号文件。
	token := strings.TrimSpace(header.Get(msTokenHeader))
	if !isMsTokenShaped(token) {
		return
	}

	// 2. 同值不重复落盘：确认轮与回灌会连发多次请求，没必要每次都写文件。
	if token == strings.TrimSpace(sa.MsToken) {
		return
	}

	// 3. 落盘。有 Jar 就交给它，没有才退回直写；不读 jar.path 判断绑定，
	//    那是未加锁字段，persist 内部自己会处理未绑定的情况。
	sa.MsToken = token
	sa.UpdatedAt = time.Now().Format(time.RFC3339)
	var errSave error
	if jar != nil {
		errSave = jar.persist(sa)
	} else {
		errSave = writeAuthFileDirect(resolveAuthFilePath(sa.AuthID, sa.PhysicalPath), sa)
	}
	if errSave != nil {
		log.Printf("[doubao] save refreshed ms_token failed for %s: %v", sa.AuthID, errSave)
		return
	}
	log.Printf("[doubao] ms_token refreshed from response header for %s (len=%d)", sa.AuthID, len(token))
}

// isMsTokenShaped 判断一个值是否符合 msToken 的字符集形态。
//
// 不校验长度：实测上游签发的长度在 104~188 之间浮动，写死区间会把合法值挡掉。
// [参数] token: 待校验的值。
// [返回] 非空且只含 base64/url-safe 字符时返回 true。
// 最近修改时间：2026-11-21 15:10:00；改动原因：新增，msToken 形态粗筛。
func isMsTokenShaped(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-', r == '_', r == '+', r == '/', r == '=':
		default:
			return false
		}
	}
	return true
}

// truncateText 截断过长文本，用于错误信息。
// [参数] s: 原文；n: 最大字节数。
// [返回] 截断后的文本。
// 最近修改时间：2026-10-17；改动原因：新增，错误信息裁剪。
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// businessEndpointOverride 是业务 JSON 端点的测试覆盖点；非空时所有业务 POST
// 都打到该地址。生产路径下始终为空。
var businessEndpointOverride string

// swapBusinessEndpoint 临时覆盖业务端点基址，返回恢复函数（仅测试使用）。
// [参数] base: 替换后的基址（不含路径）；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-10-17；改动原因：新增，无水印解析等端点可在 httptest 下验证。
func swapBusinessEndpoint(base string) func() {
	prev := businessEndpointOverride
	businessEndpointOverride = base
	return func() { businessEndpointOverride = prev }
}

// resumePoint 是会话续接点：指回上一条提问，让上游把新消息接在同一个 section 下。
//
// 视频是两段式的：首轮只回参数确认，次轮要「接着上一句说」。次轮的请求体里
// agent_mode / conversation_mode / model_item_key 全部留空，上游完全靠这三个
// 字段找回上下文（2026-11-17 抓包确认）。新会话时三个字段都为空，语义不变。
type resumePoint struct {
	// ConversationID 是上游分配的会话 id。
	ConversationID string
	// SectionID 是上一条回复所在分节 id。
	SectionID string
	// MessageIndex 是上一条提问在会话中的序号，0 表示不带。
	MessageIndex int64
	// UpstreamSession 是本轮的上游会话续接状态。
	//
	// 它不属于客户端语义：客户端看不到、也不需要知道上游会话被固定了。
	// 它存在的唯一原因是 executor_failover.go 与 executor_stream.go 不可改，
	// 续接状态只能搭着既有的续接点结构一路传下去。
	//
	// 零值表示「本轮不启用上游会话续接」，与 isZero 的判定口径一致：
	// 客户端自带续接点的请求不受影响。
	UpstreamSession upstreamSessionState
}

// upstreamSessionState 是一次请求的上游会话续接状态。
//
// 它同时承担三件事：把锚点命中的续接信息带给请求构造阶段、把本轮实际发出去的
// 本地会话标识与已发送轮次带回提交阶段、以及让请求构造阶段知道本轮该用哪条
// 上游会话。
type upstreamSessionState struct {
	// Enabled 表示本轮启用上游会话续接。
	Enabled bool
	// SessionKey 是客户端会话键。
	SessionKey string
	// ConversationID 是本轮要复用的上游会话 id。
	ConversationID string
	// LocalConversationID 是本轮要复用的本地会话标识。
	LocalConversationID string
	// SectionID 是上一轮回复所在分节 id。
	SectionID string
	// MessageIndex 是上一条提问在会话中的序号。
	MessageIndex int64
	// SentUserTurns 是本轮实际发送的用户轮次总数。
	//
	// 它不是客户端带来的轮次数：切片后发出去的只有新增部分，
	// 但锚点要记的是「上游已经收到多少轮」，所以必须是累计值。
	SentUserTurns int
	// Decision 是本轮的锚点决定，供提交阶段使用。
	Decision upstreamSessionDecision
}

// isZero 判断是否为「新会话」。
// [参数] 无。
// [返回] 三个字段全空时返回 true。
// 最近修改时间：2026-11-17 01:30:00；改动原因：新增，续接点判空。
func (r resumePoint) isZero() bool {
	return strings.TrimSpace(r.ConversationID) == "" && strings.TrimSpace(r.SectionID) == "" && r.MessageIndex == 0
}

// completionResult 是一次对话的聚合结果。
type completionResult struct {
	// Text 是可见回复正文。
	Text string
	// Reasoning 是深度思考内容。
	Reasoning string
	// ConversationID 是上游分配的会话 id。
	ConversationID string
	// SectionID 是本次回复所在分节 id。
	SectionID string
	// MessageIndex 是本次提问在会话中的序号。
	MessageIndex int64
	// Assets 是本次回复中的生成结果（图片/视频），纯文本回复为空。
	Assets []creationAsset
	// HasReasoning 表示本次响应是否带回推理块。
	//
	// 它是降职判定的唯一观测指标：上游在高推理档下本应产出推理块，
	// 它缺席就是「推理能力被静默剥夺」的可观测痕迹。
	HasReasoning bool
	// Degraded 表示本次是否处于降级态。
	//
	// 它的口径由 degrade_probe.go 给出：只对工作模式、高推理档、
	// 非平凡请求生效，技能管线恒不参与判定。
	Degraded bool
}

// resumePointOf 把聚合结果收敛成下一轮可用的续接点。
// [参数] 无。
// [返回] 续接点。
// 最近修改时间：2026-11-17 01:30:00；改动原因：新增，回程续接点。
func (r *completionResult) resumePointOf() resumePoint {
	if r == nil {
		return resumePoint{}
	}
	return resumePoint{ConversationID: r.ConversationID, SectionID: r.SectionID, MessageIndex: r.MessageIndex}
}

// collectCompletion 执行一轮新会话对话并聚合完整结果。
//
// 这是 collectCompletionWithResume 的新会话特例：不带续接点、要求上游新建会话。
// 保留这个签名是因为大量用例与测试替身只关心「发一句话拿回复」，让它们也被迫
// 构造空续接点没有收益。
//
// 新建会话开关由续接点推导，不再单独传入：两个来源可以互相矛盾，矛盾一旦
// 被表达出来就说明语义没定下来。
//
// [参数] ctx: 上下文；sa: 账号；text: 用户文本；mode: 生成模式；
// conversationID: 会话 id（空表示新会话）；onDelta: 文本增量回调。
// [返回] 聚合结果与错误。
// 最近修改时间：2026-12-13 16:30:00；改动原因：删除失效的 needCreate 入参。
func collectCompletion(ctx context.Context, sa *StoredAuth, text string, mode generationMode, conversationID string, onDelta func(string)) (*completionResult, error) {
	return collectCompletionWithResume(ctx, completionRequestParams{
		Account: sa,
		Text:    text,
		Mode:    mode,
		Resume:  resumePoint{ConversationID: conversationID},
	}, onDelta)
}

// samantha 通道的事件类型码（对方 go/doubao.go:280-341 同源）。
//
// 关键事实：samantha 的分帧没有 `event:` 行，事件名与负载都包在 data 的
// event_type / event_data 里，且 **event_type 是整数而不是字符串**。
// 按字符串解会把每一帧都当空事件丢掉，表现为「上游 200 但一个字都没有」。
const (
	// samanthaEventFinish 表示消息结束，可以停止读取。对方把它作为唯一的结束判据。
	samanthaEventFinish = 2003
	// samanthaEventError 表示流内失败，event_data 里带业务错误对象。
	samanthaEventError = 2005

	// samanthaContentTypeThinkMix 是「思考 + 正文」混合内容类型。
	samanthaContentTypeThinkMix = 2008
	// samanthaContentTypeThinkOnly 是纯思考内容类型。
	samanthaContentTypeThinkOnly = 10040
)

// samanthaEventEnvelope 是 samantha 通道的事件信封形态。
type samanthaEventEnvelope struct {
	// EventType 是事件类型码，**整数**。
	EventType int `json:"event_type"`
	// EventData 是该事件的负载，可能是对象、也可能是二次编码的字符串。
	EventData json.RawMessage `json:"event_data"`
}

// samanthaFrame 是本通道一帧解析出来的结果。
type samanthaFrame struct {
	// Text 是正文增量。
	Text string
	// Think 是思考内容增量。
	Think string
	// Failure 是流内失败文案，非空即应终止本次请求。
	Failure string
	// Code 是流内失败的业务码，供换号与冷却判定。
	Code int
	// Finished 表示这是结束帧。
	Finished bool
}

// samanthaTextDeltas 是 samantha 单帧的候选结构。
//
// 上游在 event_data 里直接给 message 对象，同时 message.content 可能是对象、
// 也可能是二次编码的字符串（对方 parseDoubaoEvent 的两个类型分支即此意），
// 因此两处都要能接住。
type samanthaStreamPayload struct {
	Message struct {
		Content     json.RawMessage `json:"content"`
		ContentType int             `json:"content_type"`
	} `json:"message"`
	Status int `json:"status"`
}

// samanthaContentBody 是 message.content 解出来的内容体。
type samanthaContentBody struct {
	Text  string `json:"text"`
	Think string `json:"think"`
	Title string `json:"title"`
}

// parseSamanthaFrame 解析一帧 samantha 事件。
//
// 逻辑与对方 parseDoubaoEvent 对齐，但只保留本插件需要的部分：
// 文本、思考、失败、结束。生成结果（图片/视频）不在本通道出现，故不解析。
// [参数] data: 事件负载（data: 行的内容）。
// [返回] 帧结果；无法识别时 ok 为 false。
// 最近修改时间：2026-12-12 17:20:00；改动原因：修正 event_type 为整数并补齐二次编码解包。
func parseSamanthaFrame(data []byte) (samanthaFrame, bool) {
	var frame samanthaFrame
	var envelope samanthaEventEnvelope
	if json.Unmarshal(data, &envelope) != nil || envelope.EventType == 0 {
		return frame, false
	}

	// 1. 失败帧：event_data 要么是错误对象，要么是一句纯文本原因。
	//    业务码必须原样带回：换号与冷却判定全靠它（failover.go:102 shouldRotate），
	//    只传文案会让「账号被风控」被当成「上游偶发失败」，账号永远不换。
	if envelope.EventType == samanthaEventError {
		frame.Finished = true
		// 本通道没有 error_code 包装，业务码直接躺在 event_data 顶层，因此按
		// 通用对象解一次再落到 streamError，而不是只认 `error_code` 键。
		var raw struct {
			Code      int             `json:"code"`
			ErrorCode int             `json:"error_code"`
			Message   string          `json:"message"`
			ErrorMsg  string          `json:"error_msg"`
			Extra     json.RawMessage `json:"extra"`
		}
		if json.Unmarshal(envelope.EventData, &raw) == nil && (raw.Code != 0 || raw.ErrorCode != 0) {
			code := raw.ErrorCode
			if code == 0 {
				code = raw.Code
			}
			message := strings.TrimSpace(raw.ErrorMsg)
			if message == "" {
				message = strings.TrimSpace(raw.Message)
			}
			frame.Code = code
			// 复用既有的错误码文案表：decisive 的是「人机验证 vs 限流」这种区分，
			// 自己拼文案会让两条通道对同一个 710022004 给出不同提示。
			frame.Failure = statusCodeHint(code, message)
			return frame, true
		}
		if e, ok := parseStreamError(envelope.EventData); ok {
			frame.Code = e.ErrorCode
			frame.Failure = streamErrorHint(e)
			return frame, true
		}
		var detail string
		if json.Unmarshal(envelope.EventData, &detail) == nil {
			frame.Failure = strings.TrimSpace(detail)
		} else {
			frame.Failure = truncateText(string(envelope.EventData), 200)
		}
		if frame.Failure == "" {
			frame.Failure = "上游流内返回失败"
		}
		return frame, true
	}

	// 2. 结束帧：正文在此之前已经全部到达。
	if envelope.EventType == samanthaEventFinish {
		frame.Finished = true
		return frame, true
	}

	// 3. 普通帧：event_data 可能是对象，也可能是一段二次编码的 JSON 字符串。
	payloadRaw := envelope.EventData
	var probe map[string]any
	if json.Unmarshal(payloadRaw, &probe) != nil {
		var inner string
		if json.Unmarshal(payloadRaw, &inner) != nil {
			return frame, false
		}
		payloadRaw = []byte(inner)
	}
	var payload samanthaStreamPayload
	if json.Unmarshal(payloadRaw, &payload) != nil {
		return frame, false
	}
	// 没有 message 段的帧（ACK、推荐追问等）解析成功但无文本，交给调用方忽略。
	content := decodeSamanthaContent(payload.Message.Content)

	// 按 content_type 决定这段内容是正文还是思考：同一帧里 text 与 think 可能同时
	// 存在，不看类型会让整段思考被当正文拼进回答（对方 go/doubao.go:325-337 同源）。
	// 2008 是「思考 + 正文混合」，两种都取；10040 只取思考。
	switch payload.Message.ContentType {
	case samanthaContentTypeThinkMix:
		frame.Think = content.Think
		frame.Text = content.Text
	case samanthaContentTypeThinkOnly:
		frame.Think = content.Think
		if frame.Think == "" {
			frame.Think = content.Title
		}
	default:
		frame.Text = content.Text
		// 类型缺失或未知时仍尝试取思考内容：思考帧不带 content_type 时
		// 完全不取会让思考链整段丢失，而这比多取一段文本代价小。
		if content.Think != "" && content.Text == "" {
			frame.Think = content.Think
		}
	}
	return frame, true
}

// decodeSamanthaContent 把 message.content 解成内容体。
//
// content 既可能是对象，也可能是二次编码的字符串，两种都要认；解不出来时
// 返回空内容体，让上层按「本帧无文本」处理，而不是把整帧当解析失败。
// [参数] raw: 原始 JSON。
// [返回] 内容体。
// 最近修改时间：2026-12-12 17:20:00；改动原因：新增，content 双形态解包。
func decodeSamanthaContent(raw json.RawMessage) samanthaContentBody {
	var body samanthaContentBody
	if len(raw) == 0 {
		return body
	}
	// 1. 字符串形态优先：它对 content 是"字符串化的对象"，直接解对象只会得到零值。
	var inner string
	if json.Unmarshal(raw, &inner) == nil {
		var decoded samanthaContentBody
		if json.Unmarshal([]byte(inner), &decoded) == nil {
			return decoded
		}
	}
	// 2. 对象形态。
	_ = json.Unmarshal(raw, &body)
	return body
}

// scanSamanthaStream 逐帧解析 samantha 通道的 SSE 流。
//
// 与 scanSSE 的差别只有一处：本通道可能把事件名与负载包在 data 里的
// event_type / event_data 中，因此在标准 `event:`/`data:` 分帧后多做一步解包。
// 标准形态仍然原样通过，所以两条通道可以共用同一套事件回调。
//
// onEvent 返回 false 表示调用方已拿到所需内容，立即停止读取。
// [参数] r: 流读取器；onEvent: 事件回调。
// [返回] 读取错误。
// 最近修改时间：2026-12-12 17:05:00；改动原因：新增，samantha 分帧器。
func scanSamanthaStream(r io.Reader, onEvent func(completionEvent) bool) error {
	return scanSSE(r, func(ev completionEvent) bool {
		frame, ok := parseSamanthaFrame(ev.Data)
		if !ok {
			// 纯文本 data（非 JSON）直接当正文：上游偶有裸文本帧。
			if text := strings.TrimSpace(string(ev.Data)); text != "" && ev.Name == "" {
				if !json.Valid(ev.Data) {
					return onEvent(completionEvent{Name: "CHUNK_DELTA", Data: mustJSONText(text)})
				}
			}
			return true
		}
		if frame.Failure != "" {
			// 业务码与文案一起递上去：只传文案会让上层拿到 code=0，
			// 换号判据失效（见 SAMANTHA_FAILURE 分支的说明）。
			if payload, errMarshal := json.Marshal(map[string]any{"code": frame.Code, "message": frame.Failure}); errMarshal == nil {
				return onEvent(completionEvent{Name: "SAMANTHA_FAILURE", Data: payload})
			}
			return onEvent(completionEvent{Name: "SAMANTHA_FAILURE", Data: mustJSONText(frame.Failure)})
		}
		if frame.Text != "" {
			// 借助既有回调形状复用上层累加逻辑：正文→CHUNK_DELTA，思考→STREAM_MSG_NOTIFY。
			if !onEvent(completionEvent{Name: "CHUNK_DELTA", Data: mustJSONText(frame.Text)}) {
				return false
			}
		}
		if frame.Think != "" {
			// 思考内容单独编码一次：mustJSONText 产出的是 {"delta":...}，
			// 思考帧的负载是裸字符串，两者形状不同，不能复用。
			if payload, errMarshal := json.Marshal(frame.Think); errMarshal == nil {
				if !onEvent(completionEvent{Name: "SAMANTHA_THINK", Data: payload}) {
					return false
				}
			}
		}
		if frame.Finished {
			return onEvent(completionEvent{Name: "SSE_REPLY_END"})
		}
		return true
	})
}

// mustJSONText 把纯文本包成 CHUNK_DELTA 期望的 {"delta":"..."} 形状。
//
// 为什么绕这一下而不是直接传原文本：上层的事件分发统一按 JSON 解包，
// 直接塞裸文本会让每一帧解析失败、静默丢字。
// [参数] text: 文本增量。
// [返回] 序列化后的字节；失败时返回空对象。
// 最近修改时间：2026-12-12 17:20:00；改动原因：新增，裸文本帧转标准形状。
func mustJSONText(text string) []byte {
	raw, errMarshal := json.Marshal(map[string]string{"delta": text})
	if errMarshal != nil {
		return []byte("{}")
	}
	return raw
}

// collectSamanthaWithResume 走免签名通道执行一轮对话并聚合完整结果。
//
// 调用方保证 resume.isZero() 成立（见 useSamanthaDialog）：本通道没有
// section_id / message_index，接不住续接请求。
// [参数] ctx: 上下文；sa: 账号；text: 用户文本；mode: 生成模式；
// onDelta: 文本增量回调。
// [返回] 聚合结果与错误。
// 最近修改时间：2026-12-12 17:05:00；改动原因：新增，免签名通道聚合。
func collectSamanthaWithResume(ctx context.Context, sa *StoredAuth, text string, mode generationMode, onDelta func(string)) (*completionResult, error) {
	cfg := currentConfig()
	deepThink := cfg.DialogDeepThink
	body := buildSamanthaRequest(sa, text, mode, deepThink)

	var (
		textBuf   strings.Builder
		fullText  string
		reasoning strings.Builder
		convID    string
		streamErr error
	)

	// 1. 正文按到达顺序累加，并同步回调增量。
	appendText := func(piece string) {
		if piece == "" {
			return
		}
		textBuf.WriteString(piece)
		if onDelta != nil {
			onDelta(piece)
		}
	}

	// 2. 事件分发：samantha 只有文本类事件，没有 creation / chat_ability。
	//    帧形状由 scanSamanthaStream 归一，这里只认三种：正文、思考、失败+结束。
	handleEvent := func(ev completionEvent) bool {
		switch ev.Name {
		case "CHUNK_DELTA":
			var payload struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(ev.Data, &payload) == nil {
				appendText(payload.Delta)
			}

		case "SAMANTHA_THINK":
			var think string
			if json.Unmarshal(ev.Data, &think) == nil && think != "" {
				reasoning.WriteString(think)
			}

		case "SAMANTHA_FAILURE":
			// 负载是 {code, message} 结构：业务码必须带出去，否则换号与冷却
			// 判据（failover.go:102 shouldRotate）看到的是 code=0，账号永不轮换。
			var failure struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(ev.Data, &failure)
			if strings.TrimSpace(failure.Message) == "" {
				failure.Message = "上游流内返回失败"
			}
			streamErr = &upstreamError{Code: failure.Code, Message: failure.Message}
			return false

		case "SSE_REPLY_END":
			return false
		}
		return true
	}

	// 3. 发起请求并收尾。
	if errStream := streamSamanthaCompletion(ctx, sa, body, deepThink, handleEvent); errStream != nil {
		return nil, errStream
	}
	if streamErr != nil {
		return nil, streamErr
	}

	// 4. 定稿正文：整消息事件存在时以它为准，否则用增量累加结果。
	final := textBuf.String()
	if fullText != "" {
		final = fullText
	}
	if strings.TrimSpace(final) == "" && strings.TrimSpace(reasoning.String()) == "" {
		return nil, errors.New("上游没有返回内容")
	}
	result := &completionResult{
		Text:           final,
		Reasoning:      reasoning.String(),
		ConversationID: convID,
		// 推理块存在性：降职判定的唯一观测指标。
		//
		// samantha 通道同样要填：否则这条通道上的降职永远不会被观测到，
		// 两条通道的观测口径就不一致了。
		HasReasoning: strings.TrimSpace(reasoning.String()) != "",
	}
	// 降职观测：只判定不改行为，被排除的请求不进入统计口径。
	//
	// samantha 为真：该通道的思考开关与推理档位无关，不进判定样本集。
	judgeDegradeOnResult(sa, mode, text, result, true)
	return result, nil
}

// completionRequestParams 是一次聚合请求的入参。
//
// 收敛成结构体的原因：阶段与新建会话开关原本一个由续接点推导、一个由调用方
// 传入，续接场景下调用方传的值会被静默丢弃——正是本次缺陷的同类反模式。
// 合成一个结构体后，请求语义只有一个来源。
type completionRequestParams struct {
	// Account 是执行账号。
	Account *StoredAuth
	// Text 是本轮用户文本。
	Text string
	// Mode 是生成模式。
	Mode generationMode
	// Resume 是会话续接点（零值表示新会话）。
	Resume resumePoint
	// Video 是视频参数（可选，缺省即按默认档）。
	Video videoParams
	// Images 是待上传的图片输入（空表示纯文本请求）。
	Images []imageInput
}

// collectCompletionWithResume 执行一轮对话并聚合完整结果。
//
// 文本聚合口径（2026-10-17 实测确认）：回复正文分散在多种事件里，必须按到达顺序
// 累加——STREAM_MSG_NOTIFY 的首块、STREAM_CHUNK 的 patch、CHUNK_DELTA 的 text
// 各贡献一段，缺任何一类都会丢字。反过来，FULL_MSG_NOTIFY 携带的是**用户自己的
// 提问回显**（message.user_type=1），把它计入会把问题拼进回答；只有 user_type=2
// 的整消息才是助手回复，可作最终权威值覆盖累加结果。
//
// 续接点是视频两段式的前提：次轮的 agent_mode / conversation_mode /
// model_item_key 全部留空，上游只靠 conversation_id + section_id +
// message_index 找回上下文（2026-11-17 抓包确认）。三个字段缺一个都会让次轮
// 变成一条孤立的新消息，参数确认永远等不到「开始生成」。
//
// onDelta 非空时，每收到一段文本增量回调一次（流式调用方使用）。
// [参数] ctx: 上下文；params: 本次请求入参；onDelta: 文本增量回调。
// [返回] 聚合结果与错误。
// 最近修改时间：2026-12-13 16:20:00；改动原因：入参收敛为结构体，请求语义只留一个来源。
func collectCompletionWithResume(ctx context.Context, params completionRequestParams, onDelta func(string)) (*completionResult, error) {
	sa := params.Account
	text := params.Text
	mode := params.Mode
	resume := params.Resume

	// 0. 上游会话锚点提交统一收口。
	//
	// 用具名返回值加 defer 而不是逐个返回点补提交：这条路径的错误返回点有四处，
	// 逐个补漏一条就会让失败请求留下半更新状态。defer 保证成功与失败都会走提交，
	// 失败时结果为 nil，提交层据此清掉旧锚点。
	var upstreamResult *completionResult
	defer func() {
		commitUpstreamSessionOnResult(resume, sa, upstreamResult)
	}()

	// 1. 请求意图：阶段由模型能力与续接点决定，形态由阶段决定。
	intent := newRequestIntent(mode, resume)
	if errIntent := validateRequestIntent(intent, resume); errIntent != nil {
		return nil, errIntent
	}

	// 2. 免签名通道分流。判据集中在 useSamanthaDialog：视频、续接与带图片的请求一律
	//    不走 samantha——本通道没有 chat_ability、接不住三段续接点，也没有附件块。
	if useSamanthaDialog(mode, resume, len(params.Images) > 0) {
		return collectSamanthaWithResume(ctx, sa, text, mode, onDelta)
	}

	// 3. 图片输入：先上传换取附件元数据，再随请求体放进附件块（视频模式不接受图片）。
	var uploadedImages []uploadedImage
	if len(params.Images) > 0 {
		uploaded, errImages := uploadImagesForRequest(ctx, sa, params.Images)
		if errImages != nil {
			return nil, errImages
		}
		uploadedImages = uploaded
	}

	// 4. 组装请求体：阶段决定形态，mode 决定激活视频 skill。
	//
	// 本轮实际发出去的本地会话标识要回填到续接状态里：新建会话时这个值是
	// 此刻才随机生成的，锚点必须记下它，下一轮才能复用同一条上游会话。
	body := buildCompletionRequest(requestInput{
		Account: sa,
		Text:    text,
		Mode:    mode,
		Resume:  resume,
		Intent:  intent,
		Video:   params.Video,
		Images:  uploadedImages,
	})
	if body != nil {
		resume.UpstreamSession.LocalConversationID = body.ClientMeta.LocalConversationID
	}

	var (
		textBuf   strings.Builder
		fullText  string
		reasoning strings.Builder
		assets    []creationAsset
		convID    = resume.ConversationID
		sectionID = resume.SectionID
		msgIndex  = resume.MessageIndex
		streamErr error
	)

	// 2. 逐帧聚合：正文按到达顺序累加，并同步回调增量。
	appendText := func(piece string) {
		if piece == "" {
			return
		}
		textBuf.WriteString(piece)
		if onDelta != nil {
			onDelta(piece)
		}
	}

	// 3. 事件分发：按事件名各自解析，遇到错误帧或结束帧立即停止读取。
	handleEvent := func(ev completionEvent) bool {
		switch ev.Name {
		case "SSE_ACK":
			var ack struct {
				AckClientMeta struct {
					ConversationID string `json:"conversation_id"`
					SectionID      string `json:"section_id"`
				} `json:"ack_client_meta"`
				QueryList []struct {
					MessageIndex int64 `json:"message_index"`
				} `json:"query_list"`
			}
			if json.Unmarshal(ev.Data, &ack) == nil {
				if ack.AckClientMeta.ConversationID != "" {
					convID = ack.AckClientMeta.ConversationID
				}
				// 逐字段非空才覆盖：确认轮带着 section_id 进来，上游 ACK 里这个字段
				// 可能为空，无条件赋值会把有效的续接点抹成空串，客户端下一次续接
				// 就断了（attachResumePoint 遇到空串会整条省略）。
				if ack.AckClientMeta.SectionID != "" {
					sectionID = ack.AckClientMeta.SectionID
				}
				if len(ack.QueryList) > 0 {
					msgIndex = ack.QueryList[0].MessageIndex
				}
			}

		case "FULL_MSG_NOTIFY":
			// 整消息事件：user_type=1 是用户提问回显，必须忽略；
			// user_type=2 才是助手回复，作为最终权威值。
			var payload struct {
				Message struct {
					UserType     int             `json:"user_type"`
					ContentBlock []responseBlock `json:"content_block"`
					Content      string          `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(ev.Data, &payload) == nil && payload.Message.UserType == 2 {
				content := streamMessageContent{ContentBlock: payload.Message.ContentBlock}
				if t := content.textOf(); t != "" {
					fullText = t
				}
				if r := content.reasoningOf(); r != "" {
					reasoning.Reset()
					reasoning.WriteString(r)
				}
				assets = collectCreationAssets(content.ContentBlock, assets)
			}

		case "STREAM_MSG_NOTIFY":
			var payload struct {
				Content streamMessageContent `json:"content"`
			}
			if json.Unmarshal(ev.Data, &payload) == nil {
				appendText(payload.Content.textOf())
				if r := payload.Content.reasoningOf(); r != "" {
					reasoning.Reset()
					reasoning.WriteString(r)
				}
				assets = collectCreationAssets(payload.Content.ContentBlock, assets)
			}

		case "STREAM_CHUNK", "CHUNK_DELTA":
			var payload struct {
				Content streamMessageContent `json:"content"`
				PatchOp []patchOp            `json:"patch_op"`
				Delta   string               `json:"delta"`
				Text    string               `json:"text"`
			}
			if json.Unmarshal(ev.Data, &payload) != nil {
				break
			}

			// 同一帧可能同时携带多种形态，按优先级只取一种，避免重复。
			switch {
			case payload.Delta != "":
				appendText(payload.Delta)
			case payload.Text != "":
				appendText(payload.Text)
			default:
				for _, op := range payload.PatchOp {
					appendText(op.PatchValue.textOf())
				}
				appendText(payload.Content.textOf())
			}
			if r := payload.Content.reasoningOf(); r != "" {
				reasoning.WriteString(r)
			}
			// 生成结果可能出现在 patch_value 里（实测路径），也可能在 content 里。
			for _, op := range payload.PatchOp {
				assets = collectCreationAssets(op.PatchValue.blocks(), assets)
			}
			assets = collectCreationAssets(payload.Content.ContentBlock, assets)

		case "STREAM_ERROR", "ERROR":
			if e, ok := parseStreamError(ev.Data); ok {
				streamErr = &upstreamError{Code: e.ErrorCode, Message: streamErrorHint(e)}
				return false
			}

		case "SSE_REPLY_END":
			// 正文在首个 SSE_REPLY_END（end_type=1，消息已结束）之前全部到齐；
			// 其后的帧只是推荐追问等附属信息。立即停止读取，不等待 Keep-Alive 空闲连接。
			return false
		}
		return true
	}

	// 4. 发起流式请求并收尾：结束帧之后不再关心剩余字节。
	if errStream := streamCompletion(ctx, sa, body, handleEvent); errStream != nil {
		noteWorkModelUnassignedFromError(sa, mode, errStream, time.Now())
		return nil, errStream
	}
	if streamErr != nil {
		noteWorkModelUnassignedFromError(sa, mode, streamErr, time.Now())
		return nil, streamErr
	}

	// 5. 定稿正文：助手整消息事件存在时以它为准，否则用增量累加结果。
	final := textBuf.String()
	if fullText != "" {
		final = fullText
	}
	// 生成类回复可能只有媒体没有正文；有媒体就不算空回复。
	if strings.TrimSpace(final) == "" && strings.TrimSpace(reasoning.String()) == "" && len(assets) == 0 {
		return nil, errors.New("上游没有返回内容")
	}
	result := &completionResult{
		Text:           final,
		Reasoning:      reasoning.String(),
		ConversationID: convID,
		SectionID:      sectionID,
		MessageIndex:   msgIndex,
		Assets:         assets,
		// 推理块存在性：降职判定的唯一观测指标。
		HasReasoning: strings.TrimSpace(reasoning.String()) != "",
	}
	// 降职观测：只判定不改行为，被排除的请求不进入统计口径。
	judgeDegradeOnResult(sa, mode, text, result, false)
	// 6. 上游会话锚点提交：请求成功，此刻才写入锚点。
	//
	// 提交放在这里是因为它是流式与非流式的共同汇聚点：executor_stream.go 与
	// executor_failover.go 都不可改，锚点提交必须落在两条路径都会经过的地方。
	upstreamResult = result
	return result, nil
}
