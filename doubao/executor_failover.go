package main

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"time"
)

// 本文件实现执行期的账号故障转移。
//
// 与 failover.go 的分工：那个文件只维护冷却状态与选号，本文件负责在一次具体
// 请求里把「失败 → 记账 → 换号 → 重试」串起来。

// runWithFailover 执行一次对话，失败时按冷却策略换号重试。
//
// 每次失败先记账（决定是否冷却该账号），再判断是否值得同请求换号：
// 429 / 额度耗尽 / 登录态失效值得立刻换号；5xx 与传输错误只记冷却，不烧预算。
// 换号时排除刚失败的账号，避免又打回去。
//
// 两点与视频强相关：
//   - 续接请求（resume 非零）一律不换号。上游只认建会话的那个账号，换号后
//     conversation_id 在新账号上不存在，等于把一次注定失败的追问打到健康账号上，
//     既救不回来，还会把它记进冷却。
//   - 返回值带上实际执行成功的账号。产物回灌必须用这个账号，不能用调用方给的
//     首选账号 —— 换号后两者可能不同。
//
// failoverParams 是一次带故障转移的对话执行入参。
//
// 收敛成结构体的原因：入参原本有七个，其中续接点与视频参数分属两套语义，
// 调用方很容易只填一半。
type failoverParams struct {
	// Account 是首选账号。
	Account *StoredAuth
	// Timeout 是单次尝试超时。
	Timeout time.Duration
	// Mode 是生成模式。
	Mode generationMode
	// Model 是客户端请求的模型名，用于模型级冷却的维度判定。
	//
	// 空串表示没有模型上下文：此时失败只按账号级记账。
	Model string
	// Prompt 是本轮提示词。
	Prompt string
	// Resume 是会话续接点（零值表示新会话）。
	Resume resumePoint
	// Video 是视频参数（缺省即按默认档）。
	Video videoParams
	// Images 是待上传的图片输入（换号重试时按新账号重新上传）。
	Images []imageInput
	// OnDelta 是文本增量回调。
	OnDelta func(string)
	// OnDiscard 在本次尝试的响应被判成额度耗尽提示、需要整段丢弃时回调。
	//
	// 流式路径已经累计了正文帧或扣留缓冲区，必须在这里清空，否则换号成功后的新回答
	// 会和被丢弃的额度提示拼在一起。
	OnDiscard func()
}

// [参数] params: 本次执行的入参。
// [返回] 聚合结果、实际执行成功的账号与错误；全部尝试失败时账号为 nil。
// 最近修改时间：2026-12-13 16:50:00；改动原因：入参收敛为结构体。
func runWithFailover(params failoverParams) (*completionResult, *StoredAuth, error) {
	const maxAttempts = 3

	sa := params.Account
	mode := params.Mode
	resume := params.Resume
	prompt := params.Prompt
	onDelta := params.OnDelta
	model := strings.TrimSpace(params.Model)

	// 1. 请求语义只由生成模式与续接点决定，重试时两者都不变：
	//    换号不能把一次请求换成另一种形态的问题。
	current := sa
	var lastErr error
	// riskErr 单独保留风控错误：换号后新账号若因别的原因失败，lastErr 会被覆盖，
	// 但宿主仍需要知道「确实有账号被风控」这件事才能冷却对账号。
	var riskErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if current == nil {
			lastErr = errNoAvailableAccount
			break
		}

		// 1. 换号重试前清掉上一次失败尝试的未下发残留：流式路径可能已经扣留了一段
		//    正文（或累了一批未交付的帧），不清掉会拼进换号后的新回答。
		if attempt > 0 && params.OnDiscard != nil {
			params.OnDiscard()
		}

		ctx, cancel := context.WithTimeout(context.Background(), params.Timeout)
		res, errRun := collectCompletionWithResume(ctx, completionRequestParams{
			Account: current,
			Text:    prompt,
			Mode:    mode,
			Resume:  resume,
			Video:   params.Video,
			Images:  params.Images,
		}, onDelta)
		cancel()

		// 1. 上游可能以 HTTP 200 纯文本回额度耗尽提示：它不是回答，是账号级失败，
		//    必须走冷却与换号，否则客户端会把提示当正文收尾（「一次性回复就断开」）。
		if errRun == nil {
			if errQuota := quotaFailureOf(res); errQuota != nil {
				if params.OnDiscard != nil {
					params.OnDiscard()
				}
				errRun = errQuota
			}
		}

		if errRun == nil {
			// 1. 成功按本次请求的模型维度清账：模型级失败只涉及这一个模型，
			//    清掉整份账本会把同账号其它模型的冷却连坐清零。
			clearCooldownScope(cooldownClearScope{
				AuthID: current.AuthID,
				Scope:  cooldownScopeForModel(model),
				Model:  model,
			})
			// 1. 记账本次承载：均匀路由按承载次数分摊，成功才计入。
			noteRotationUsage(current.AuthID)
			// 1. 首轮把会话钉在真正跑通的账号上，确认轮才能回到同一个账号。
			if resume.isZero() && res != nil {
				rememberSessionAuth(res.ConversationID, current.AuthID)
			}
			return res, current, nil
		}
		lastErr = errRun

		status, code := classifyUpstreamError(errRun)
		// 1. 失败按维度记账：账号级故障冷却整个账号，模型级故障只冷却该模型。
		noteCooldownFailure(current.AuthID, model, status, code)

		// 1. 凭证级风控判定：只有账号被上游拦（人机验证 / 请求过频）时才记，
		//    且只记在当前账号头上，池内其它账号不受影响。
		if errRisk := applyRiskControl(current.AuthID, errRun); errRisk != nil {
			riskErr = errRisk
			lastErr = errRisk
		}

		// 2. 续接请求到此为止：会话已经绑死在当前账号上，换号只会污染下一个账号。
		if !resume.isZero() {
			break
		}
		if !shouldRotate(status, code) {
			break
		}

		next, errPick := pickAccount(pickAccountParams{Exclude: current.AuthID, Model: model})
		if errPick != nil {
			break
		}
		current = next
		// 3. 换号后先退避再打：零间隔连续重试是触发上游频率风控的主要原因。
		retrySleep(retryBackoff(attempt))
	}

	// 1. 全程都没换到可用账号时，优先报风控错误：它带宿主契约字段，
	//    能让宿主冷却到真正被拦的那个账号。
	if riskErr != nil {
		lastErr = riskErr
	}
	if lastErr == nil {
		lastErr = errNoAvailableAccount
	}
	return nil, nil, lastErr
}

// classifyUpstreamError 从错误中取出状态码与上游业务码，供故障分类使用。
// [参数] err: 上游错误。
// [返回] HTTP 状态码与业务码；非上游错误时两者均为 0。
// 最近修改时间：2026-10-17；改动原因：新增，故障分类入参提取。
func classifyUpstreamError(err error) (int, int) {
	var up *upstreamError
	if errors.As(err, &up) {
		return up.StatusCode, up.Code
	}
	return 0, 0
}

// retryBackoffBase 是换号重试的基础退避时长，按尝试次数翻倍。
const retryBackoffBase = time.Second

// retryBackoff 计算第 attempt 次尝试失败后到下一次尝试之间的等待时长。
//
// 阶梯是 1s、2s、4s……，并叠加 ±10% 抖动：固定间隔会让多个并发请求在同一时刻
// 一起回到上游，抖动把它们错开，避免自造尖峰。
// [参数] attempt: 当前尝试序号，从 0 开始。
// [返回] 等待时长，落在基准值的 0.9~1.1 倍之间。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增，换号重试不再零间隔连打。
func retryBackoff(attempt int) time.Duration {
	wait := retryBackoffBase
	for i := 0; i < attempt; i++ {
		wait *= 2
	}
	// 抖动幅度取基准的 1/10，整体落在 0.9~1.1 倍之间。
	span := int64(wait) / 10
	if span <= 0 {
		return wait
	}
	return wait - time.Duration(span) + time.Duration(rand.Int63n(2*span))
}

// retrySleep 是换号退避的等待入口，测试可替换以免久等。
var retrySleep = func(d time.Duration) {
	if d <= 0 {
		return
	}
	time.Sleep(d)
}

// applyRiskControl 判定一次失败是否属于账号级风控，并记录该账号的凭证级冷却。
//
// 返回值语义：
//   - nil：不是风控失败，调用方按原错误继续处理；
//   - 凭证级错误：已记入该账号的冷却，并带上宿主契约字段（CredentialScoped、
//     RetryAfterSeconds），宿主据此只冷却该账号、不牵连池内其它账号。
//
// 判定依据是上游业务码与 extra.decision：同一个 710022004 既能是「人机验证」
// 也能是「请求过频」，只有 decision 能区分成因。
// [参数] authID: 账号标识；err: 本次失败。
// [返回] 凭证级错误；不是风控失败时返回 nil。
// 最近修改时间：2026-12-12 22:35:00；改动原因：新增，凭证级风控记账与错误翻译。
func applyRiskControl(authID string, err error) error {
	if err == nil {
		return nil
	}
	var up *upstreamError
	if !errors.As(err, &up) || up == nil {
		return nil
	}

	// 1. 先按 decision 与业务码收敛风控类别。
	kind := classifyRisk(up.Code, up.Decision)
	if kind == riskKindNone {
		return nil
	}

	// 2. 记账该账号的冷却：只影响这一个账号。
	duration := riskCooldownDuration(kind)
	scene := ""
	subtype := ""
	if up.Decision != nil {
		scene = up.Decision.VerifyScene
		subtype = up.Decision.Subtype
	}
	markRiskCooldown(authID, kind, duration, scene, subtype)

	// 3. 翻译成宿主契约里的凭证级错误。
	return riskPluginError(kind, int(duration.Seconds()), scene, subtype)
}
