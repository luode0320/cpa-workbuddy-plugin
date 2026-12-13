package main

import (
	"strings"
	"sync"
	"time"
)

// 本文件实现「失败冷却模型」：账号级与账号×模型级双层冷却，到期自动恢复。
//
// 与 failover.go 的分工：那个文件维护账号级阶梯冷却（60s 起、封顶 10 分钟），
// 本文件在其之上补齐模型级维度——同一账号在某个模型上失败时只冷却该模型的
// 通道，其它模型继续可用；冷却到期自动回到路由，不写盘、不摘账号。
//
// 为什么改成冷却而不是写盘禁用：
//   - 写盘禁用会把账号从宿主路由里彻底摘掉，恢复只能靠探活；而豆包按账号
//     限流，探活本身要消耗上游额度，高峰期会把整池健康号逐个摘光。
//   - 失败冷却是「运行期路由优化」：到期自动恢复，宿主侧状态不变，池子规模
//     不受影响，单号故障的影响面被限制在它自己的冷却窗口内。
//   - 模型级维度让局部故障（某模型未投放、某模型被限流）不再毒化整个账号。
//
// 冷却维度判定：
//   - 账号级：登录态失效、额度耗尽、人机验证、传输错误、5xx —— 与模型无关，
//     该账号无论用哪个模型都会失败。
//   - 账号×模型级：模型未投放（-1）、模型不可用、模型级限流 —— 只否掉该模型。
//
// 状态只存内存：进程重启即清空，这是刻意的——冷却是运行期路由优化，不是账号
// 状态，落盘反而会让「早已恢复的账号」在重启后继续被跳过。

const (
	// cooldownModelBase 是模型级冷却的阶梯基数。
	//
	// 取 2 分钟：模型级失败通常比账号级轻（该模型没投放、该模型被限流），
	// 短冷却即可让流量重新回到健康通道；同时比账号级的 60s 长一档，避免
	// 同一个模型在几分钟内被反复打穿。
	cooldownModelBase = 2 * time.Minute

	// cooldownModelMax 是模型级冷却的阶梯上限。
	//
	// 取 30 分钟：模型未投放（-1）是账号维度的投放事实，人不参与活动就不会变，
	// 但它只影响工作模式，技能模式仍可用，因此不必按账号级封顶。
	cooldownModelMax = 30 * time.Minute

	// cooldownModelLadderCap 是达到模型级冷却上限所需的连续失败次数。
	cooldownModelLadderCap = int(cooldownModelMax / cooldownModelBase)
)

// modelCooldownState 是单个账号在单个模型上的冷却状态。
type modelCooldownState struct {
	// Count 是该模型上的连续失败次数，成功一次即清零。
	Count int
	// CooldownUntil 是冷却截止时间；零值表示未冷却。
	CooldownUntil time.Time
	// LastAt 是最近一次失败的时刻，供面板展示。
	LastAt time.Time
}

// authCooldownState 是单个账号的冷却状态，账号级与模型级并存。
type authCooldownState struct {
	// Count 是账号级连续失败次数。
	Count int
	// CooldownUntil 是账号级冷却截止时间；零值表示未冷却。
	CooldownUntil time.Time
	// LastAt 是最近一次账号级失败的时刻。
	LastAt time.Time
	// Models 按模型名记录模型级冷却状态。
	Models map[string]*modelCooldownState
}

var (
	// cooldownMu 保护 cooldownStates。
	cooldownMu sync.Mutex
	// cooldownStates 按账号标识记录冷却状态。
	cooldownStates = make(map[string]*authCooldownState)
)

// cooldownKeyOf 归一化账号标识，作为冷却表的键。
// [参数] authID: 账号标识。
// [返回] 归一化后的键；输入为空时返回空串。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，冷却表键归一化。
func cooldownKeyOf(authID string) string {
	return strings.ToLower(strings.TrimSpace(authID))
}

// cooldownModelKey 归一化模型标识，作为模型级冷却的键。
//
// 大小写不敏感：客户端可能用 doubao/DeepSeek-V4-Flash 或 doubao/deepseek-v4-flash，
// 同一模型必须落到同一条冷却记录上，否则同一故障会被拆成多条冷却。
// [参数] model: 模型标识。
// [返回] 归一化后的键；输入为空时返回空串。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，模型级冷却键归一化。
func cooldownModelKey(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

// cooldownScope 标识一次失败的冷却维度。
type cooldownScope int

const (
	// cooldownScopeNone 表示不冷却。
	cooldownScopeNone cooldownScope = 0
	// cooldownScopeAccount 表示账号级冷却：换任何模型都会失败。
	cooldownScopeAccount cooldownScope = 1
	// cooldownScopeModel 表示账号×模型级冷却：只否掉该模型。
	cooldownScopeModel cooldownScope = 2
)

// String 返回冷却维度的可读标签。
//
// 面板与日志都需要人可读的维度名：账号级是「账号级」，模型级是「模型级」，
// 未冷却是「无」。
// [参数] 无.
// [返回] 维度标签。
// 最近修改时间：2026-12-13 21:55:00；改动原因：新增，冷却维度标签。
func (s cooldownScope) String() string {
	switch s {
	case cooldownScopeAccount:
		return "账号级"
	case cooldownScopeModel:
		return "模型级"
	default:
		return "无"
	}
}

// classifyCooldownScope 把一次上游失败收敛到冷却维度。
//
// 账号级判据（与模型无关）：
//   - 传输层失败与 5xx：账号与上游链路都不可用。
//   - 401/403/710012001：登录态失效，任何模型都用不了。
//   - 402：额度耗尽，任何模型都发不出去。
//   - 710022004/710022005：账号被弹人机验证，账号级。
//
// 模型级判据：
//   - -1（delegated input protocol violation）：该账号未被投放到工作模式，
//     只否掉工作模式通道，同账号的技能模式仍然可用。
//
// 其余业务错误（如 400 参数错误、710020202）一律不冷却：请求本身有问题，
// 换任何账号、任何模型都会同样失败，计入只会误伤健康账号。
// [参数] status: HTTP 状态码；code: 上游业务码。
// [返回] 冷却维度。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，失败分类到冷却维度的收敛。
func classifyCooldownScope(status, code int) cooldownScope {
	if code == -1 {
		return cooldownScopeModel
	}
	if status == 0 || status >= 500 {
		return cooldownScopeAccount
	}
	switch status {
	case 401, 403, 402, 429:
		return cooldownScopeAccount
	}
	switch code {
	case 710012001, 710022004, 710022005:
		return cooldownScopeAccount
	}
	return cooldownScopeNone
}

// cooldownModelDuration 返回第 count 次连续模型级失败对应的冷却时长。
// [参数] count: 当前连续失败次数。
// [返回] 冷却时长；count <= 0 返回 0。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，模型级阶梯计算。
func cooldownModelDuration(count int) time.Duration {
	if count <= 0 {
		return 0
	}
	if count >= cooldownModelLadderCap {
		return cooldownModelMax
	}
	return cooldownModelBase * time.Duration(count)
}

// ensureCooldownStateLocked 返回账号冷却状态，不存在时创建并注册。
// 调用方必须已持有 cooldownMu。
// [参数] key: cooldownStates 的键。
// [返回] 该键对应的状态指针。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，惰性初始化。
func ensureCooldownStateLocked(key string) *authCooldownState {
	state := cooldownStates[key]
	if state == nil {
		state = &authCooldownState{Models: make(map[string]*modelCooldownState)}
		cooldownStates[key] = state
	} else if state.Models == nil {
		state.Models = make(map[string]*modelCooldownState)
	}
	return state
}

// noteCooldownFailure 按失败维度记入冷却，是冷却侧的唯一写入落点。
//
// 账号级失败写账号层；模型级失败只写该模型层，账号其它模型不受影响。
// 模型级失败必须有模型名才能记：模型级冷却的作用就是「只否掉这一个模型」，
// 没有模型名就无法定位要否掉哪一个，退化成账号级会连坐同账号其它模型。此时
// 直接丢弃该次记账：账号级失败不受影响，模型级失败靠同请求换号消化。
// [参数] authID: 账号标识；model: 已归一化的模型名，可为空；status: HTTP 状态码；code: 上游业务码。
// [返回] 实际生效的冷却维度；不冷却时返回 cooldownScopeNone。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，失败冷却记账入口。
func noteCooldownFailure(authID, model string, status, code int) cooldownScope {
	scope := classifyCooldownScope(status, code)
	if scope == cooldownScopeNone {
		return cooldownScopeNone
	}
	key := cooldownKeyOf(authID)
	if key == "" {
		return cooldownScopeNone
	}
	modelKey := cooldownModelKey(model)

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := ensureCooldownStateLocked(key)

	if scope == cooldownScopeModel {
		if modelKey == "" {
			return cooldownScopeNone
		}
		modelState := state.Models[modelKey]
		if modelState == nil {
			modelState = &modelCooldownState{}
			state.Models[modelKey] = modelState
		}
		modelState.Count++
		modelState.CooldownUntil = time.Now().Add(cooldownModelDuration(modelState.Count))
		modelState.LastAt = time.Now()
		return cooldownScopeModel
	}

	state.Count++
	state.CooldownUntil = time.Now().Add(failoverCooldownFor(state.Count))
	state.LastAt = time.Now()
	return cooldownScopeAccount
}

// isAccountCooldownActive 判断账号是否处于账号级冷却窗口内。
//
// 只看账号级冷却：模型级冷却属于「该模型不可用」，同账号的其它模型仍可承载
// 流量，按账号整体跳过会误伤健康模型。
// [参数] authID: 账号标识。
// [返回] 账号级冷却中返回 true。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，账号级冷却判定入口。
func isAccountCooldownActive(authID string) bool {
	key := cooldownKeyOf(authID)
	if key == "" {
		return false
	}
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return false
	}
	return state.CooldownUntil.After(now)
}

// isAuthModelCoolingDown 判定账号在指定模型上是否处于冷却。
//
// 账号级冷却命中即返回 true：账号整体不可用时，该账号的任何模型都不能承载流量。
// 账号可用时只看该模型自己的冷却记录——同账号的其它模型仍可正常承载。
// [参数] authID: 账号标识；model: 模型名，可为空。
// [返回] 冷却中返回 true。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，模型级冷却判定入口。
func isAuthModelCoolingDown(authID, model string) bool {
	key := cooldownKeyOf(authID)
	if key == "" {
		return false
	}
	modelKey := cooldownModelKey(model)
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return false
	}
	if state.CooldownUntil.After(now) {
		return true
	}
	if modelKey == "" {
		return false
	}
	modelState := state.Models[modelKey]
	if modelState == nil {
		return false
	}
	return modelState.CooldownUntil.After(now)
}

// isAuthModelCoolingForAnyModel 判定账号是否有任何一层冷却生效。
//
// 账号级冷却或任一模型级冷却命中即返回 true。选号阶段还没有具体模型时用它
// 过滤掉整体不可用的账号，避免把请求派给一个正在冷却的号。
// [参数] authID: 账号标识。
// [返回] 存在生效冷却返回 true。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，无模型上下文时的冷却判定。
func isAuthModelCoolingForAnyModel(authID string) bool {
	key := cooldownKeyOf(authID)
	if key == "" {
		return false
	}
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return false
	}
	if state.CooldownUntil.After(now) {
		return true
	}
	for _, modelState := range state.Models {
		if modelState.CooldownUntil.After(now) {
			return true
		}
	}
	return false
}

// cooldownScopeForModel 返回一次成功请求应当清理的冷却维度。
//
// 请求带模型名时按模型级清理：模型级失败只涉及这一个模型，连坐清掉同账号
// 其它模型的冷却会让那条记录的阶梯计数归零，冷却时长永远从基数重新开始。
// 请求没有模型名（无从判断是哪一层失败）时按账号级清理：账号级失败影响全部
// 模型，此时不清理会让已恢复的账号继续被整体跳过。
// [参数] model: 本次请求的模型名，可为空。
// [返回] 冷却维度。
// 最近修改时间：2026-12-13 21:50:00；改动原因：新增，成功清理维度判定。
func cooldownScopeForModel(model string) cooldownScope {
	if strings.TrimSpace(model) == "" {
		return cooldownScopeAccount
	}
	return cooldownScopeModel
}

// clearCooldownOnSuccess 在请求成功后清除账号的冷却记录.
//
// 成功一次说明账号与当前模型都恢复正常。清理范围必须与失败记账的范围对称：
// 账号级失败影响该账号的全部模型，因此账号级记录整体清掉；模型级失败只影响
// 一个模型，成功时只清该模型，不动同账号其它模型的冷却——否则一次偶然成功
// 会把另一个模型刚建立的冷却连坐清零，那条记录下的阶梯计数归零，冷却时长
// 永远从基数重新开始，永远升不到上限。
// [参数] authID: 账号标识.
// [返回] 无.
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，成功清零。
func clearCooldownOnSuccess(authID string) {
	clearCooldownScope(cooldownClearScope{AuthID: authID, Scope: cooldownScopeAccount})
}

// cooldownClearScope 是按维度清理冷却记录的入参。
type cooldownClearScope struct {
	// AuthID 是账号标识。
	AuthID string
	// Scope 是冷却维度：account / model。
	Scope cooldownScope
	// Model 是模型名；账号级清理时为空。
	Model string
}

// clearCooldownScope 按冷却维度清理账号的冷却记录。
//
// 维度与失败记账对称：
//   - account：账号级失败影响全部模型，账号级记录整体清掉。
//   - model：模型级失败只影响一个模型，只清该模型的记录。
//
// 模型级成功只清该模型，账号级记录保持不变：账号级失败是「这个账号整体不可用」，
// 某个模型成功不能证明账号整体恢复，把它一起清掉会让失效账号立刻重新吃流量。
// [参数] params: 清理入参。
// [返回] 无.
// 最近修改时间：2026-12-13 21:05:00；改动原因：新增，按维度清理冷却记录。
func clearCooldownScope(params cooldownClearScope) {
	key := cooldownKeyOf(params.AuthID)
	if key == "" {
		return
	}
	modelKey := cooldownModelKey(params.Model)

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return
	}
	if params.Scope == cooldownScopeModel {
		if modelKey == "" {
			return
		}
		delete(state.Models, modelKey)
		if len(state.Models) == 0 && state.Count == 0 {
			delete(cooldownStates, key)
		}
		return
	}
	delete(cooldownStates, key)
}

// cooldownRemainingFor 返回账号在指定模型上的剩余冷却时长。
// [参数] authID: 账号标识；model: 模型名，可为空。
// [返回] 剩余时长；未冷却时返回 0。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，面板展示冷却剩余时长。
func cooldownRemainingFor(authID, model string) time.Duration {
	key := cooldownKeyOf(authID)
	if key == "" {
		return 0
	}
	modelKey := cooldownModelKey(model)
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return 0
	}
	if remaining := state.CooldownUntil.Sub(now); remaining > 0 {
		return remaining
	}
	if modelKey == "" {
		return 0
	}
	modelState := state.Models[modelKey]
	if modelState == nil {
		return 0
	}
	if remaining := modelState.CooldownUntil.Sub(now); remaining > 0 {
		return remaining
	}
	return 0
}

// cooldownFailureCount 返回账号在指定模型上的连续失败次数。
//
// 模型名为空时返回账号级计数。
// [参数] authID: 账号标识；model: 模型名，可为空。
// [返回] 连续失败次数。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，面板展示失败次数。
func cooldownFailureCount(authID, model string) int {
	key := cooldownKeyOf(authID)
	if key == "" {
		return 0
	}
	modelKey := cooldownModelKey(model)

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return 0
	}
	if modelKey == "" {
		return state.Count
	}
	modelState := state.Models[modelKey]
	if modelState == nil {
		return 0
	}
	return modelState.Count
}

// resetCooldownStates 清空全部冷却状态（仅测试使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，避免测试间状态串扰。
func resetCooldownStates() {
	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	cooldownStates = make(map[string]*authCooldownState)
}
