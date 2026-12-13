package main

import (
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

// 本文件实现冷却到期后的恢复探测。
//
// 与面板手动测试的分工：手动测试由用户触发、只验一次；本文件是后台周期任务，
// 在账号冷却到期后主动探一次，探通就立刻放回路由，不必等用户下次请求才恢复。
//
// 探测模型按冷却维度选：
//   - 账号级用支持思考推理的工作模式模型：纯文本模式（agent_mode=2 的技能管线）
//     不携带 reasoning_effort，探测不出工作模式链路是否真的健康——而账号级故障
//     （登录失效、额度耗尽、人机验证）多半先在工作模式上暴露；视频别名
//     （defaultModelID）会走两段式确认轮，首轮根本不产生产物，探测结论与账号
//     可用性无关。工作模式默认模型（deepseek-v4-flash）带 reasoning_effort
//     （默认 4 档），能同时验证账号态与工作模式链路。
//   - 模型级用失败的那个模型本身：模型级失败最常见的成因是「该账号未被投放到
//     工作模式」（业务码 -1），拿工作模式模型去探必然还是 -1，每分钟空烧一次
//     额度且永远探不通。
//
// 探测失败不立即重试：同一账号连续探不通时按阶梯拉长重试间隔，避免一个坏号
// 每分钟消耗一次上游额度。

const (
	// cooldownProbeInterval 是恢复探测的调度周期。
	//
	// 取 1 分钟：冷却窗口最短是 60s（账号级第 1 次失败），探测周期必须短于
	// 冷却窗口才能在到期后尽快放回路由。探测本身走的是账号级限流闸门，
	// 不会对上游造成压力。
	cooldownProbeInterval = time.Minute

	// cooldownProbeTimeout 是单次探测的等待上限。
	cooldownProbeTimeout = 20 * time.Second
)

// cooldownProbeTarget 是一个待探测的账号。
type cooldownProbeTarget struct {
	// Account 是待探测的账号。
	Account *StoredAuth
	// Scope 是待确认恢复的冷却维度：account / model。
	Scope cooldownScope
	// Model 是模型级冷却涉及的模型；账号级冷却时为空。
	Model string
}

// probeModelForRecovery 返回恢复探测使用的生成模式。
//
// 固定取工作模式默认模型：它带 reasoning_effort，是唯一能同时验证账号态与
// 工作模式链路的形态。解析失败时回落到配置里的默认推理档位，保证探测请求
// 一定带思考能力，不会退化成纯文本空探测。
// [参数] 无。
// [返回] 生成模式。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，探测固定走带推理档位的工作模式模型。
func probeModelForRecovery() generationMode {
	alias, ok := aliasForWorkModel(defaultWorkModelID)
	if !ok {
		return generationMode{
			Kind:            "text",
			WorkMode:        true,
			ReasoningEffort: defaultWorkReasoningEffort,
		}
	}
	mode := workModeForAlias(alias)
	if strings.TrimSpace(mode.ReasoningEffort) == "" {
		mode.ReasoningEffort = defaultWorkReasoningEffort
	}
	return mode
}

// probeModelForTarget 按冷却维度返回恢复探测所用的生成形态。
//
// 账号级用工作模式推理模型：它带 reasoning_effort，能同时验证账号态与工作
// 模式链路，而账号级故障（登录失效、额度耗尽、人机验证）多半先在工作模式上
// 暴露。
//
// 模型级用失败的那个模型本身：模型级失败最常见的成因是「该账号未被投放到
// 工作模式」（业务码 -1），拿工作模式模型去探必然还是 -1，每分钟空烧一次额度
// 且永远探不通。改用失败模型自身探测，才能真正确认该模型是否恢复可用。
// [参数] target: 待探测目标。
// [返回] 生成模式。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，探测形态按冷却维度分流。
func probeModelForTarget(target cooldownProbeTarget) generationMode {
	if target.Scope == cooldownScopeModel {
		mode := probeModelForFailedModel(target.Model)
		if mode.ModelItemKey != "" || mode.Skill != 0 {
			return mode
		}
	}
	return probeModelForRecovery()
}

// probeModelForFailedModel 把失败模型名解析成生成形态。
//
// 解析不出目录内的模型时返回零值，调用方据此放弃探测：拿一个目录外的模型
// 去打上游只会得到参数错误，探不通是必然结果，只会白烧额度。
// [参数] model: 冷却时记录的失败模型名。
// [返回] 生成模式；模型名无法解析时返回零值。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，模型级探测改用失败模型自身。
func probeModelForFailedModel(model string) generationMode {
	name := normalizeModelName(model)
	if name == "" {
		return generationMode{}
	}
	if alias, ok := aliasForWorkModel(name); ok {
		return workModeForAlias(alias)
	}
	for _, alias := range capabilityAliases {
		if strings.EqualFold(name, alias.ID) {
			return modeForAlias(alias)
		}
	}
	return generationMode{}
}

// probeAccountRecovery 对一个账号发一次真实请求，判断它是否恢复。
//
// 判定口径与手动测试一致：必须拿到真实输出才算探通。HTTP 200 下游会用
// STREAM_ERROR 帧表达额度耗尽/限流，只看首包会把死号判成已恢复。
//
// 探测形态按冷却维度选：账号级用工作模式推理模型（能验证账号态与工作模式
// 链路），模型级用失败的那个模型本身——模型级失败最常见的成因是「该账号
// 未被投放到工作模式」（业务码 -1），拿工作模式模型去探必然还是 -1，每分钟
// 空烧一次额度且永远探不通。
// [参数] target: 待探测目标。
// [返回] true 表示该维度已恢复可用。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，单账号恢复探测。
func probeAccountRecovery(target cooldownProbeTarget) bool {
	if target.Account == nil {
		return false
	}
	mode := probeModelForTarget(target)
	if mode.ModelItemKey == "" && !mode.WorkMode && mode.Skill == 0 {
		return false
	}
	body := buildCompletionRequest(newRequestInput(requestInput{
		Account: target.Account,
		Text:    testPingPromptFor("text"),
		Mode:    mode,
	}))

	ctx, cancel := context.WithTimeout(context.Background(), cooldownProbeTimeout)
	defer cancel()

	var sawOutput bool
	var streamErr error
	errStream := streamCompletion(ctx, target.Account, body, func(ev completionEvent) bool {
		switch ev.Name {
		case "STREAM_ERROR", "ERROR":
			if e, ok := parseStreamError(ev.Data); ok {
				streamErr = &upstreamError{Code: e.ErrorCode, Message: streamErrorHint(e)}
			}
			return false
		case "SSE_REPLY_END":
			return false
		}
		if _, ok := activeTestOutput(ev); ok {
			sawOutput = true
		}
		return true
	})

	if streamErr != nil || errStream != nil || !sawOutput {
		return false
	}
	return true
}

// runCooldownProbeTick 执行一轮恢复探测。
//
// 只探测冷却已到期、但仍留有失败记录的账号：还在冷却窗口内的账号探测它也
// 探不通，只会白白消耗上游额度。探通即清除该账号的冷却账本，让它立刻回到
// 路由；探不通则保留记录，等下一个周期再试。
// [返回] 本轮实际探测的账号数。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，恢复探测轮次。
func runCooldownProbeTick() int {
	targets := cooldownProbeTargets()
	probed := 0
	for _, target := range targets {
		if retireIfSuperseded("cooldown probe") {
			return probed
		}
		if !cooldownProbeDue(target) {
			continue
		}
		probed++
		if !probeAccountRecovery(target) {
			noteCooldownProbeFailure(target)
			log.Printf("[doubao] cooldown probe failed: auth=%s scope=%s model=%s", target.Account.AuthID, target.Scope, target.Model)
			continue
		}
		clearCooldownScope(cooldownClearScope{
			AuthID: target.Account.AuthID,
			Scope:  target.Scope,
			Model:  target.Model,
		})
		clearCooldownProbeBackoff(target)
		log.Printf("[doubao] cooldown probe recovered: auth=%s scope=%s model=%s", target.Account.AuthID, target.Scope, target.Model)
	}
	return probed
}

// cooldownProbeTargets 枚举冷却已到期、且仍留有失败记录的账号。
//
// 冷却到期本身不需要探测——账号自动回到路由。但「到期」只是冷却窗口结束，
// 故障未必真的好了：探测的作用是确认账号确实恢复，探不通就把它留在记录里，
// 下一个周期继续试，直到真正恢复为止。
// [返回] 待探测目标列表。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，探测候选枚举。
func cooldownProbeTargets() []cooldownProbeTarget {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil
	}
	var out []cooldownProbeTarget
	for _, sa := range accounts {
		if sa == nil || sa.Disabled {
			continue
		}
		out = append(out, cooldownProbeTargetsOf(sa)...)
	}
	return out
}

// cooldownProbeTargetsOf 枚举单个账号待确认恢复的冷却维度。
//
// 账号级与模型级分别成一条目标：两者要探的模型不同，探通的含义也不同
// （账号级探通说明账号整体恢复，模型级探通只说明那一个模型恢复）。
// [参数] sa: 账号。
// [返回] 待探测目标列表。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，按维度拆分探测目标。
func cooldownProbeTargetsOf(sa *StoredAuth) []cooldownProbeTarget {
	if sa == nil {
		return nil
	}
	accountDue, modelDue := cooldownDueScopes(sa.AuthID)
	var out []cooldownProbeTarget
	if accountDue {
		out = append(out, cooldownProbeTarget{Account: sa, Scope: cooldownScopeAccount})
	}
	for _, model := range modelDue {
		out = append(out, cooldownProbeTarget{Account: sa, Scope: cooldownScopeModel, Model: model})
	}
	return out
}

// cooldownDueScopes 返回账号待确认恢复的冷却维度。
//
// 账号级与模型级分别判定：账号级冷却到期只说明窗口结束，模型级冷却到期也只
// 说明该模型不再被跳过，两者都要靠探测确认故障是否真的消失。按维度分开返回，
// 探测才知道该用哪个模型、探通后该清哪一层记录。
// [参数] authID: 账号标识。
// [返回] 账号级是否待确认恢复；模型级待确认恢复的模型名列表。
// 最近修改时间：2026-12-13 21:30:00；改动原因：新增，按维度判定冷却到期。
func cooldownDueScopes(authID string) (bool, []string) {
	key := cooldownKeyOf(authID)
	if key == "" {
		return false, nil
	}
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return false, nil
	}
	accountDue := state.Count > 0 && !state.CooldownUntil.After(now)
	var models []string
	for name, modelState := range state.Models {
		if modelState.Count > 0 && !modelState.CooldownUntil.After(now) {
			models = append(models, name)
		}
	}
	sort.Strings(models)
	return accountDue, models
}

// cooldownProbeBackoffBase 是探测连续失败时的重试基数。
//
// 取 5 分钟：冷却窗口最短 60 秒，探不通说明故障不是抖动，靠每分钟重试只是
// 空烧上游额度。5 分钟起步，最长 30 分钟。
const cooldownProbeBackoffBase = 5 * time.Minute

// cooldownProbeBackoffMax 是探测重试间隔上限。
const cooldownProbeBackoffMax = 30 * time.Minute

// cooldownProbeBackoffState 记录某个账号某个维度的连续探测失败次数。
type cooldownProbeBackoffState struct {
	// Count 是连续探测失败次数。
	Count int
	// NextAt 是下次允许探测的时刻。
	NextAt time.Time
}

var (
	// cooldownProbeBackoffMu 保护 cooldownProbeBackoffs。
	cooldownProbeBackoffMu sync.Mutex
	// cooldownProbeBackoffs 按账号与维度记录探测重试状态。
	cooldownProbeBackoffs = make(map[string]*cooldownProbeBackoffState)
)

// cooldownProbeBackoffKey 构造探测退避的键，账号与维度共同标识一次探测。
// [参数] target: 待探测目标。
// [返回] 退避键。
// 最近修改时间：2026-12-13 21:40:00；改动原因：新增，探测退避键。
func cooldownProbeBackoffKey(target cooldownProbeTarget) string {
	return cooldownKeyOf(target.Account.AuthID) + "|" + target.Model
}

// cooldownProbeDue 判断本次探测是否已到重试时刻。
// [参数] target: 待探测目标。
// [返回] 允许探测返回 true。
// 最近修改时间：2026-12-13 21:40:00；改动原因：新增，探测退避判定。
func cooldownProbeDue(target cooldownProbeTarget) bool {
	cooldownProbeBackoffMu.Lock()
	defer cooldownProbeBackoffMu.Unlock()
	state := cooldownProbeBackoffs[cooldownProbeBackoffKey(target)]
	if state == nil {
		return true
	}
	return !state.NextAt.After(time.Now())
}

// noteCooldownProbeFailure 记录一次探测失败并拉长下次重试间隔。
// [参数] target: 待探测目标。
// [返回] 无。
// 最近修改时间：2026-12-13 21:40:00；改动原因：新增，探测失败退避。
func noteCooldownProbeFailure(target cooldownProbeTarget) {
	key := cooldownProbeBackoffKey(target)

	cooldownProbeBackoffMu.Lock()
	defer cooldownProbeBackoffMu.Unlock()
	state := cooldownProbeBackoffs[key]
	if state == nil {
		state = &cooldownProbeBackoffState{}
		cooldownProbeBackoffs[key] = state
	}
	state.Count++
	wait := cooldownProbeBackoffBase * time.Duration(state.Count)
	if wait > cooldownProbeBackoffMax {
		wait = cooldownProbeBackoffMax
	}
	state.NextAt = time.Now().Add(wait)
}

// clearCooldownProbeBackoff 在探测成功后清掉该维度的退避状态。
// [参数] target: 待探测目标。
// [返回] 无。
// 最近修改时间：2026-12-13 21:40:00；改动原因：新增，探测成功清退避。
func clearCooldownProbeBackoff(target cooldownProbeTarget) {
	cooldownProbeBackoffMu.Lock()
	defer cooldownProbeBackoffMu.Unlock()
	delete(cooldownProbeBackoffs, cooldownProbeBackoffKey(target))
}

// cooldownProbeRuntime 保存探测定时器的运行期句柄。
var (
	// cooldownProbeMu 保护探测定时器句柄。
	cooldownProbeMu sync.Mutex
	// cooldownProbeCancel 非空表示探测定时器在跑。
	cooldownProbeCancel context.CancelFunc
	// cooldownProbeDone 用于关闭时确认协程已真正退出。
	cooldownProbeDone chan struct{}
)

// startCooldownProbeLoop 启动恢复探测定时器。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，探测循环启动。
func startCooldownProbeLoop() {
	stopCooldownProbeLoop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	cooldownProbeMu.Lock()
	cooldownProbeCancel = cancel
	cooldownProbeDone = done
	cooldownProbeMu.Unlock()

	go cooldownProbeLoop(ctx, done)
}

// cooldownProbeLoop 定时驱动冷却到期恢复探测。
// [参数] ctx: 取消上下文。
// [参数] done: 退出确认通道。
// [返回] 无。
// 最近修改时间：2026-12-13 21:55:00；改动原因：新增，探测循环体具名化，便于单独测试与阅读。
func cooldownProbeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(cooldownProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if retireIfSuperseded("cooldown probe") {
				return
			}
			runCooldownProbeTick()
		}
	}
}

// stopCooldownProbeLoop 停止探测定时器并等待协程退出。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增，配合热重载与卸载清理。
func stopCooldownProbeLoop() {
	cooldownProbeMu.Lock()
	cancel := cooldownProbeCancel
	done := cooldownProbeDone
	cooldownProbeCancel = nil
	cooldownProbeDone = nil
	cooldownProbeMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		<-done
	}
}
