package main

import (
	"fmt"
	"strings"
)

// 本文件定义一次上游请求的阶段与意图。
//
// 为什么需要独立建模：请求形态（工作模式 / 技能模式 / 视频确认轮）由「本次请求
// 想做什么」决定，不由「客户端有没有带续接字段」反推。旧实现用
// !resume.isZero() 推导确认轮，导致任何带续接字段的文本或工作模式请求都被拼成
// 视频确认形态：option 换成空路径参数、ext 换成确认轮那套、client_meta 丢掉
// local_conversation_id。上游对缺 local_conversation_id 的请求回
// 710020202 common invalid param，于是这类请求整体报 503 auth_unavailable。
//
// 真实上游实测（本仓库 2026-12-13 逐形态探针）：
//
//	工作形态：任何续接点组合都不触发 710020202；只有 conversation_id 非空且
//	          need_create_conversation=false 时才真正续接原会话，其余组合由
//	          上游自行新建会话。
//	确认形态：硬性要求 conversation_id 非空，缺它必回 710020202；section_id 与
//	          last_message_index 由上游按会话自行补齐。
//
// 所以阶段必须由调用方显式声明，并在构造请求体前统一校验。

// requestStage 是一次请求所处的对话阶段。
type requestStage int

const (
	// stageFirstTurn 表示首轮：还没有会话上下文，请求应走模型对应的首轮形态。
	stageFirstTurn requestStage = 0
	// stageContinuation 表示在既有会话里继续对话：续接点透传，但形态仍是模型
	// 自己的首轮形态（工作模式仍是 agent_mode=1，技能模式仍是 agent_mode=2）。
	stageContinuation requestStage = 1
	// stageVideoConfirm 表示视频两段式的第二段：确认参数并真正开跑，必须用
	// 确认轮形态（chat_ability + 空路径参数）。
	stageVideoConfirm requestStage = 2
)

// String 返回阶段的稳定名称，供日志与测试断言使用。
// [参数] 无。
// [返回] 阶段名称。
// 最近修改时间：2026-12-13 15:20:00；改动原因：新增，阶段可读化。
func (s requestStage) String() string {
	switch s {
	case stageFirstTurn:
		return "first_turn"
	case stageContinuation:
		return "continuation"
	case stageVideoConfirm:
		return "video_confirm"
	}
	return "unknown"
}

// requestIntent 是一次请求对上游的会话意图。
type requestIntent struct {
	// Stage 是本次请求所处的阶段。
	Stage requestStage
	// NeedCreate 要求上游分配新会话。
	//
	// 它是显式意图而不是从续接点推导：实测工作形态带完整续接点时，
	// need_create_conversation=true 会让上游另起新会话，false 才续接原会话。
	NeedCreate bool
}

// requestInput 是构造一次上游请求所需的全部输入。
//
// 收敛成结构体的原因：阶段与新建会话开关原本分属两个来源（阶段由续接点推导，
// 新建开关由调用方传入），两者可能互相打架——传了续接点却又要求新建会话，
// 或声明首轮却带着续接点。入口只接受这一个结构体后，矛盾无法被悄悄表达出来。
type requestInput struct {
	// Account 是执行账号。
	Account *StoredAuth
	// Text 是本轮用户文本。
	Text string
	// Mode 是生成模式。
	Mode generationMode
	// Resume 是会话续接点。
	Resume resumePoint
	// Intent 是请求意图（阶段与新建会话开关）。
	Intent requestIntent
	// Video 是视频参数（可选，缺省即按 protocol.go 的默认档）。
	Video videoParams
	// Images 是已上传完成的图片附件元数据（按出现顺序排在文本块之前）。
	Images []uploadedImage
}

// newRequestInput 补全请求输入里由调用方不必关心的部分。
//
// 它补两样东西：请求意图（阶段与新建会话开关）由生成模式与续接点推导，
// 视频参数归一（首轮提示词与确认轮 chat_ability 必须取同一份值，各读一遍
// 入参会让上游承诺的时长与实际提交的时长不一致）。
//
// [参数] input: 调用方已填好的请求输入。
// [返回] 补全后的请求输入。
// 最近修改时间：2026-12-13 16:40:00；改动原因：参数收敛到结构体并统一补全语义。
func newRequestInput(input requestInput) requestInput {
	input.Intent = newRequestIntent(input.Mode, input.Resume)
	input.Video = normalizeVideoParams(input.Video.Duration, input.Video.Resolution, input.Video.Ratio)
	return input
}

// newRequestIntent 按模型能力与续接点推导本次请求的阶段与意图。
//
// 阶段只由「模型能力 + 是否视频确认」决定，续接点只决定阶段内的意图：
//
//	1. 视频能力且带会话 id：视频确认轮。
//	2. 视频能力且无会话 id：首轮，等参数确认。
//	3. 非视频能力且带会话 id：既有会话里继续对话，形态仍走该模型自己的管线。
//	4. 非视频能力且无会话 id：首轮。
//
// [参数] mode: 生成模式；resume: 会话续接点。
// [返回] 请求意图。
// 最近修改时间：2026-12-13 15:20:00；改动原因：新增，阶段与意图显式建模。
func newRequestIntent(mode generationMode, resume resumePoint) requestIntent {
	// 1. 视频链路是两段式：带会话 id 才是确认轮，否则是首轮。
	if mode.Kind == "video" || mode.Skill == skillVideoGen {
		if strings.TrimSpace(resume.ConversationID) != "" {
			return requestIntent{Stage: stageVideoConfirm, NeedCreate: false}
		}
		return requestIntent{Stage: stageFirstTurn, NeedCreate: true}
	}

	// 2. 文本与工作模式：带会话 id 即在既有会话里继续对话。
	if !resume.isZero() {
		return requestIntent{Stage: stageContinuation, NeedCreate: false}
	}
	return requestIntent{Stage: stageFirstTurn, NeedCreate: true}
}

// validate 检查请求意图与续接点是否自洽。
//
// 确认轮是唯一对续接点有硬性要求的阶段：上游必须能凭 conversation_id 找回
// 上一轮对话，缺它就回 710020202。此时应明确报错，而不是静默退化成新会话
// ——退化成新会话会让用户看到「参数确认」重复出现，且已经烧掉的额度取不回。
//
// [参数] intent: 请求意图；resume: 会话续接点。
// [返回] 错误；自洽时返回 nil。
// 最近修改时间：2026-12-13 15:20:00；改动原因：新增，确认轮续接点硬校验。
func validateRequestIntent(intent requestIntent, resume resumePoint) error {
	if intent.Stage != stageVideoConfirm {
		return nil
	}
	if strings.TrimSpace(resume.ConversationID) == "" {
		return fmt.Errorf("视频确认轮缺少 conversation_id：上游需要它找回上一轮的参数确认，请带上一轮响应里的 conversation_id 重新发起")
	}
	return nil
}
