package main

import (
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// 本文件实现「降职观测」：把「推理能力是否被静默剥夺」变成可判定的事实。
//
// 判定依据只有一个：上游响应里有没有带深度思考块。
//
// 为什么用推理块存在性，而不是上游实际使用的模型：后者在响应帧里恒为同一取值，
// 取不到真实值，本轮已明确放弃该方向（计划 GAP-V-001）。推理块是上游在高推理档
// 下本应产出的东西，它缺席就是「推理能力被静默剥夺」的可观测痕迹。
//
// 为什么窗口只观测不降档：判定口径还没有被真实流量校准，窗口一旦参与选号，
// 误报会把健康账号踢出候选池，而「上游是否真的降级」这件事本轮还没有证据。
// 因此窗口只记录状态、只落日志与响应标记，不改请求形态、不改选号、不排除账号。
// 这与计划 §11.3 的红线「降级行为＝只观测不降档」一致。

// degradeProbeEnv 是降职观测的开关环境变量名。
//
// 取值 "1" 才启用观测，默认关闭：判定口径本身还没被真实流量校准，
// 默认开启会让生产日志里出现未经确认的降级结论。
const degradeProbeEnv = "CPA_PLUGIN_DOUBAO_DEGRADE_PROBE"

// degradeProbeEnabled 判断降职观测是否启用。
//
// 只认 "1"：其余取值（含 "0"、"true"、空串）一律视为关闭。
// [参数] 无。
// [返回] 启用时返回 true。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测开关。
func degradeProbeEnabled() bool {
	return strings.TrimSpace(os.Getenv(degradeProbeEnv)) == "1"
}

// degradeSample 是一个降职观测样本的输入。
type degradeSample struct {
	// Mode 是本次请求的生成模式。
	Mode generationMode
	// HasReasoning 表示本次响应是否带回推理块。
	HasReasoning bool
	// PromptText 是本次提示词正文，用于判定请求是否非平凡。
	PromptText string
	// Samantha 表示本次请求走的是 samantha 免签名通道。
	//
	// 该通道的思考开关是配置项 DialogDeepThink，与 ReasoningEffort 无关：
	// 高推理档的请求走这条通道照样可能不出思考块，拿它判降级是拿通道特性
	// 当成降级证据。因此这条通道不进判定样本集。
	Samantha bool
}

// degradeJudgment 是一次降职判定的结果。
type degradeJudgment struct {
	// Applicable 表示本次请求进入判定样本集。
	//
	// 为假表示本次请求不参与判定：技能管线恒为低配、请求过短、
	// 档位不高、开关关闭这四种情况。
	Applicable bool
	// Degraded 表示本次是否判为降级嫌疑。
	//
	// 口径是「连续两次无推理块」：单次缺席可能是偶发，连续缺席才是信号。
	// 窗口期内已经判过降级时，本字段保持为真，但不再重复累计降级次数。
	Degraded bool
	// InWindow 表示本次判定时账号已处于降级观测窗口内。
	//
	// 它只用于观测：窗口不参与选号，也不改请求形态。
	InWindow bool
	// Reason 说明判定结论，供日志与用例断言。
	Reason string
}

// degradeMinEffort 是进入判定样本集的最低推理档位。
//
// 5 对应宿主档位 high（档位表：minimal 2 / low 3 / medium 4 / high 5 /
// xhigh 6 / max 7）。只有明确要求思考的档位才谈得上「推理能力被剥夺」，
// 低档位本来就不产出思考块，拿它判降级是拿正常当异常。
//
// 注意：工作模式默认档位是 4（defaultWorkReasoningEffort），低于本门槛。
// 也就是说默认配置下样本集为空，只有宿主显式选择 high 及以上才有样本。
// 这是刻意的：默认档位本就不产出思考块，把它算进降级样本只会制造误报。
const degradeMinEffort = 5

// degradeMinPromptChars 是进入判定样本集的最低提示词长度。
//
// 取 40：太短的请求（问候、单字提问）常常直接一句话答完，没有推理块是正常的，
// 把它算进降级样本会把统计口径污染。
const degradeMinPromptChars = 40

// degradeDegradeThreshold 是判定为降级所需的连续无推理块次数。
//
// 取 2：单次缺席可能是上游偶发，连续两次才是「推理能力被静默剥夺」的信号。
// 该口径与计划 §5.7 的 AC-07 完成条件一致。
const degradeDegradeThreshold = 2

// degradeCooldownWindow 是降级观测窗口的长度。
//
// 取 30 分钟：与同目录会话锚点表、上游会话锚点表同量级。
// 窗口只做观测记录，不参与选号。
const degradeCooldownWindow = 30 * time.Minute

// degradeSkillPipelineReason 是技能管线被排除的原因。
const degradeSkillPipelineReason = "skill_pipeline"

// degradeEffortLowReason 是推理档位不够高被排除的原因。
const degradeEffortLowReason = "effort_too_low"

// degradeShortRequestReason 是请求过短被排除的原因。
const degradeShortRequestReason = "request_too_short"

// degradeSamanthaReason 是 samantha 免签名通道被排除的原因。
//
// 该通道的思考开关与推理档位无关：它由配置项 DialogDeepThink 决定，
// 高推理档的请求走这条通道也可能不出思考块。
const degradeSamanthaReason = "samantha_channel"

// degradeObservationReason 是进入判定样本集且未降级的原因。
const degradeObservationReason = "observed"

// degradeSuspectReason 是进入判定样本集且本次无推理块的原因。
const degradeSuspectReason = "no_reasoning_block"

// degradeWindowReason 是账号已处于降级观测窗口内的原因。
const degradeWindowReason = "degrade_window"

// degradeProbeState 是一条账号级的降职观测状态。
type degradeProbeState struct {
	// consecutive 是连续无推理块的次数。
	consecutive int
	// degradedUntil 是降级观测窗口的结束时刻；零值表示不在窗口内。
	//
	// 它是纯观测字段：不参与选号，也不排除账号。
	degradedUntil time.Time
	// samples 是累计样本数。
	samples int
	// degraded 是累计判为降级的次数。
	//
	// 窗口期内不重复累计：一次降级事件只记一次，窗口过期后才允许重新累计。
	degraded int
	// updatedAt 是本条状态最后一次更新的时刻。
	updatedAt time.Time
}

// degradeProbeTTL 是降职观测状态的有效期。
//
// 取 30 分钟：与同目录会话锚点表、上游会话锚点表同量级，避免状态长期堆积。
var degradeProbeTTL = 30 * time.Minute

var (
	// degradeProbeMu 保护 degradeProbeTable。
	degradeProbeMu sync.Mutex
	// degradeProbeTable 是「账号」到降职观测状态的映射。
	degradeProbeTable = map[string]degradeProbeState{}
)

// degradeProbeKey 拼出观测状态的键。
//
// 键只含账号：降级是账号级事实，同一账号的不同会话共享同一份观测状态。
// [参数] authID: 执行账号标识。
// [返回] 观测状态键；账号为空时返回空串。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测状态键构造。
func degradeProbeKey(authID string) string {
	return anchorAuthKey(authID)
}

// lookupDegradeState 查账号的降职观测状态。
//
// [参数] authID: 执行账号标识。
// [返回] 观测状态与是否命中。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测状态查询。
// 最近修改时间：2026-12-17 13:40:00；改动原因：窗口过期时归零连续计数并退出窗口。
func lookupDegradeState(authID string) (degradeProbeState, bool) {
	key := degradeProbeKey(authID)
	if key == "" {
		return degradeProbeState{}, false
	}

	degradeProbeMu.Lock()
	defer degradeProbeMu.Unlock()

	state, ok := degradeProbeTable[key]
	if !ok {
		return degradeProbeState{}, false
	}
	now := time.Now()
	if !state.degradedUntil.IsZero() && now.After(state.degradedUntil) {
		// 观测窗口已过：连续计数归零，重新开始观察。
		state.consecutive = 0
		state.degradedUntil = time.Time{}
		degradeProbeTable[key] = state
	}
	return state, true
}

// rememberDegradeState 写回账号的降职观测状态。
//
// 顺手清过期条目：这张表只在请求路径上写，没有独立清理协程。
// 清理按「窗口结束」与「状态未更新超过 TTL」两条判据：前者是窗口条目，
// 后者是只观测过、从未进窗的账号，它们同样不该长期留在表里。
//
// [参数] authID: 执行账号标识；state: 观测状态。
// [返回] 无。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测状态写回。
// 最近修改时间：2026-12-17 13:40:00；改动原因：按 TTL 清理只观测过的账号。
func rememberDegradeState(authID string, state degradeProbeState) {
	key := degradeProbeKey(authID)
	if key == "" {
		return
	}

	degradeProbeMu.Lock()
	defer degradeProbeMu.Unlock()

	now := time.Now()
	for k, item := range degradeProbeTable {
		if !item.degradedUntil.IsZero() && now.After(item.degradedUntil) {
			delete(degradeProbeTable, k)
			continue
		}
		if !item.updatedAt.IsZero() && now.Sub(item.updatedAt) > degradeProbeTTL {
			delete(degradeProbeTable, k)
		}
	}
	state.updatedAt = now
	degradeProbeTable[key] = state
}

// clearDegradeState 清掉账号的降职观测状态。
//
// [参数] authID: 执行账号标识。
// [返回] 无。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测状态复位。
func clearDegradeState(authID string) {
	key := degradeProbeKey(authID)
	if key == "" {
		return
	}

	degradeProbeMu.Lock()
	defer degradeProbeMu.Unlock()
	delete(degradeProbeTable, key)
}

// degradeSampleEligible 判断本次请求是否进入降职判定样本集。
//
// 四个排除条件，每条都有硬理由：
//
//  1. 开关关闭：判定口径未经真实流量校准。
//  2. 技能管线：buildSkillOption 恒置 AgentMode 为 2 且 NeedDeepThink 为 0，
//     它本来就不产出思考块，拿它判降级等于把恒定行为当异常。
//  3. 档位不高：低档位本就不产出思考块。
//  4. 请求过短：短请求常常直接答完，没有思考块是正常的。
//
// [参数] sample: 观测样本。
// [返回] 进入样本集时返回 true。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，判定样本集口径。
func degradeSampleEligible(sample degradeSample) bool {
	if !degradeProbeEnabled() {
		return false
	}
	// samantha 免签名通道：思考开关与推理档位无关，不进判定样本集。
	if sample.Samantha {
		return false
	}
	// 只有工作模式才有可判定的推理档位。
	//
	// 技能管线（Skill 大于 0 且非工作模式）恒置 AgentMode 为 2 且
	// NeedDeepThink 为 0，它本来就不产出思考块，拿它判降级等于把恒定行为当异常。
	if !sample.Mode.WorkMode {
		return false
	}
	if atoiSafe(sample.Mode.ReasoningEffort) < degradeMinEffort {
		return false
	}
	if len(strings.TrimSpace(sample.PromptText)) < degradeMinPromptChars {
		return false
	}
	return true
}

// judgeDegrade 判定本次请求是否处于降级态。
//
// 判定只做一件事：本次响应有没有带回推理块。高推理档的非平凡请求连续两次
// 没有推理块，就是「推理能力被静默剥夺」的可观测证据。
//
// 窗口口径：连续无推理块达到阈值才判降级，并把账号记入三十分钟观测窗口。
// 窗口期内不再重复累计降级次数，但判定标记保持为真——这样「一次降级事件」
// 只记一次，窗口内的重复样本也不会把统计口径放大。
//
// 本函数不改变任何请求行为，也不做降档。第二阶段的降档逻辑不在这轮范围内。
//
// [参数] authID: 执行账号标识；sample: 观测样本。
// [返回] 判定结果。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，降级判定。
// 最近修改时间：2026-12-17 13:40:00；改动原因：改为连续两次阈值并落观测窗口。
func judgeDegrade(authID string, sample degradeSample) degradeJudgment {
	if !degradeSampleEligible(sample) {
		return degradeJudgment{Reason: degradeSampleSkipReason(sample)}
	}

	state, _ := lookupDegradeState(authID)
	state.samples++

	// 窗口期内：不再重复累计降级次数，判定标记保持为真。
	if !state.degradedUntil.IsZero() && time.Now().Before(state.degradedUntil) {
		if sample.HasReasoning {
			// 窗口期内重新带回推理块：连续计数归零，窗口同步解除。
			state.consecutive = 0
			state.degradedUntil = time.Time{}
			rememberDegradeState(authID, state)
			return degradeJudgment{Applicable: true, Reason: degradeObservationReason}
		}
		rememberDegradeState(authID, state)
		return degradeJudgment{Applicable: true, Degraded: true, InWindow: true, Reason: degradeWindowReason}
	}

	if sample.HasReasoning {
		// 有推理块：连续计数归零，本次不是降级。
		state.consecutive = 0
		rememberDegradeState(authID, state)
		return degradeJudgment{Applicable: true, Reason: degradeObservationReason}
	}

	// 无推理块：连续计数加一。
	state.consecutive++
	if state.consecutive < degradeDegradeThreshold {
		// 未达阈值：只记嫌疑，不判降级。
		rememberDegradeState(authID, state)
		return degradeJudgment{Applicable: true, Reason: degradeSuspectReason}
	}

	// 达到阈值：判降级，并把账号记入观测窗口。
	state.degraded++
	state.degradedUntil = time.Now().Add(degradeCooldownWindow)
	rememberDegradeState(authID, state)
	return degradeJudgment{Applicable: true, Degraded: true, Reason: degradeSuspectReason}
}

// degradeSampleSkipReason 返回本次请求被排除出判定样本集的原因。
//
// [参数] sample: 观测样本。
// [返回] 排除原因；未被排除时返回空串。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，排除原因归类。
func degradeSampleSkipReason(sample degradeSample) string {
	if !degradeProbeEnabled() {
		return "switch_off"
	}
	if sample.Samantha {
		return degradeSamanthaReason
	}
	if !sample.Mode.WorkMode {
		if sample.Mode.Skill > 0 {
			return degradeSkillPipelineReason
		}
		return "not_work_mode"
	}
	if atoiSafe(sample.Mode.ReasoningEffort) < degradeMinEffort {
		return degradeEffortLowReason
	}
	if len(strings.TrimSpace(sample.PromptText)) < degradeMinPromptChars {
		return degradeShortRequestReason
	}
	return ""
}

// judgeDegradeOnResult 对本轮结果做降职判定，并把结论写回结果。
//
// 接线放在这里是因为它是流式与非流式的共同汇聚点：executor_stream.go 与
// executor_failover.go 都不可改，判定必须落在两条路径都会经过的地方。
//
// 被排除出样本集的请求不改结果字段：观测口径要干净，
// 不能让短请求与技能管线把统计拖偏。
//
// [参数] sa: 本次执行账号；mode: 生成模式；promptText: 本轮提示词正文；
// result: 本轮聚合结果；samantha: 本次是否走 samantha 免签名通道。
// [返回] 无。
// 最近修改时间：2026-12-17 12:20:00；改动原因：新增，判定接线。
// 最近修改时间：2026-12-17 14:20:00；改动原因：samantha 通道不进判定样本集。
func judgeDegradeOnResult(sa *StoredAuth, mode generationMode, promptText string, result *completionResult, samantha bool) {
	if result == nil {
		return
	}
	authID := ""
	if sa != nil {
		authID = sa.AuthID
	}
	judgment := judgeDegrade(authID, degradeSample{
		Mode:         mode,
		HasReasoning: result.HasReasoning,
		PromptText:   promptText,
		Samantha:     samantha,
	})
	if !judgment.Applicable {
		return
	}
	result.Degraded = judgment.Degraded
	state, _ := lookupDegradeState(authID)
	logDegradeObservation(authID, judgment, state.consecutive)
}

// degradeResponseReason 返回本次请求的判定原因，供响应扩展与日志共用。
//
// [参数] result: 本轮聚合结果。
// [返回] 判定原因；本次不参与判定时返回空串。
// 最近修改时间：2026-12-17 14:30:00；改动原因：新增，观测结论对外可读。
func degradeResponseReason(result *completionResult) string {
	if result == nil {
		return ""
	}
	if result.Degraded {
		return degradeSuspectReason
	}
	if !result.HasReasoning {
		return degradeSuspectReason
	}
	return degradeObservationReason
}

// logDegradeObservation 打印一条降职观测事件。
//
// 日志只写账号标识、判定结论与原因，不写提示词正文。
// [参数] authID: 执行账号标识；judgment: 判定结果；consecutive: 连续无推理块次数。
// [返回] 无。
// 最近修改时间：2026-12-17 12:10:00；改动原因：新增，观测事件落日志。
func logDegradeObservation(authID string, judgment degradeJudgment, consecutive int) {
	if !judgment.Applicable {
		return
	}
	log.Printf("[degrade-probe] auth=%s degraded=%v reason=%s consecutive=%d",
		anchorAuthKey(authID), judgment.Degraded, judgment.Reason, consecutive)
}
