package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// failoverCooldownBase 是阶梯基数：第 1 次失败冷却 1 个基数（60 秒）。
const failoverCooldownBase = 60 * time.Second

// failoverCooldownMax 是阶梯上限：连续失败再多也不超过 10 分钟。
const failoverCooldownMax = 10 * time.Minute

// failoverCooldownLadderCap 是达到上限所需的连续失败次数。
const failoverCooldownLadderCap = int(failoverCooldownMax / failoverCooldownBase)

var (
	// failoverEnabledMu 保护 failoverEnabled 开关。
	failoverEnabledMu sync.RWMutex
	// failoverEnabled 是换号与冷却机制的总开关。
	failoverEnabled = true
	// failoverMu 保护冷却状态表。
	failoverMu sync.Mutex
	// failoverStates 是账号级冷却状态表，键为账号标识。
	failoverStates = make(map[string]*authCooldownState)
)

// authCooldownState 是单个账号的连续失败与冷却状态。
type authCooldownState struct {
	count         int
	cooldownUntil time.Time
	lastModel     string
	modelStates   map[string]*modelCooldownState
}

// modelCooldownState 是账号乘模型维度的冷却状态。
type modelCooldownState struct {
	count         int
	cooldownUntil time.Time
}

// failoverActive 返回换号与冷却机制是否启用。
//
// [参数] 无。
// [返回] bool 是否启用。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 冷却开关读取。
func failoverActive() bool {
	failoverEnabledMu.RLock()
	defer failoverEnabledMu.RUnlock()
	return failoverEnabled
}

// failoverCooldownFor 返回第 count 次连续失败对应的阶梯冷却时长。
//
// 时长按 failoverCooldownBase 线性递增并以 failoverCooldownMax 封顶；
// count <= 0 返回零值表示不冷却。先比较次数再相乘，避免 count 极大时溢出。
//
// [参数] count 当前连续失败次数。
// [返回] time.Duration 本次失败应施加的冷却时长。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 阶梯冷却计算。
func failoverCooldownFor(count int) time.Duration {
	if count <= 0 {
		return 0
	}
	if count >= failoverCooldownLadderCap {
		return failoverCooldownMax
	}
	return failoverCooldownBase * time.Duration(count)
}

// ensureCooldownStateLocked 返回账号状态，不存在时创建。
//
// 调用方必须已持有 failoverMu。
// [参数] authID 账号标识。
// [返回] *authCooldownState 账号冷却状态。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 冷却状态惰性初始化。
func ensureCooldownStateLocked(authID string) *authCooldownState {
	st := failoverStates[authID]
	if st == nil {
		st = &authCooldownState{modelStates: make(map[string]*modelCooldownState)}
		failoverStates[authID] = st
	} else if st.modelStates == nil {
		st.modelStates = make(map[string]*modelCooldownState)
	}
	return st
}

// recordAccountFailure 按账号维度记一次失败并施加阶梯冷却。
//
// [参数] authID 账号标识；model 上游模型名，可为空。
// [返回] time.Duration 本次施加的冷却时长；机制关闭或参数为空时返回 0。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 账号级失败记录。
func recordAccountFailure(authID, model string) time.Duration {
	if !failoverActive() || authID == "" {
		return 0
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := ensureCooldownStateLocked(authID)
	st.count++
	ttl := failoverCooldownFor(st.count)
	st.cooldownUntil = time.Now().Add(ttl)
	if model != "" {
		st.lastModel = model
	}
	return ttl
}

// recordModelFailure 按账号乘模型维度记一次失败并施加阶梯冷却。
//
// 模型名为空时退化为账号级记录，避免失败被静默丢弃。
//
// [参数] authID 账号标识；model 已归一化的上游模型名。
// [返回] time.Duration 本次施加的冷却时长。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 账号乘模型失败记录。
func recordModelFailure(authID, model string) time.Duration {
	if !failoverActive() || authID == "" {
		return 0
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return recordAccountFailure(authID, "")
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := ensureCooldownStateLocked(authID)
	st.lastModel = model
	ms := st.modelStates[model]
	if ms == nil {
		ms = &modelCooldownState{}
		st.modelStates[model] = ms
	}
	ms.count++
	ttl := failoverCooldownFor(ms.count)
	ms.cooldownUntil = time.Now().Add(ttl)
	return ttl
}

// clearFailures 清空某账号的连续失败计数与冷却窗口。
//
// 任意一次成功请求都会调用它：成功后计数清零、冷却立即解除。
//
// [参数] authID 账号标识。
// [返回] 无。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 成功清零。
func clearFailures(authID string) {
	if authID == "" {
		return
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return
	}
	st.count = 0
	st.cooldownUntil = time.Time{}
	for k := range st.modelStates {
		delete(st.modelStates, k)
	}
}

// isAccountCoolingDown 判断账号是否处于账号级冷却窗口内。
//
// [参数] authID 账号标识。
// [返回] bool 是否应跳过该账号。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 账号冷却查询。
func isAccountCoolingDown(authID string) bool {
	if !failoverActive() || authID == "" {
		return false
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return false
	}
	return time.Now().Before(st.cooldownUntil)
}

// isModelCoolingDown 判断账号在指定模型上是否处于冷却窗口内。
//
// 账号级冷却在任何模型上都让位；模型维度只认真正记下来的那个模型。
//
// [参数] authID 账号标识；model 上游模型名。
// [返回] bool 是否应跳过该账号在该模型上的路由。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 账号乘模型冷却查询。
func isModelCoolingDown(authID, model string) bool {
	if !failoverActive() || authID == "" {
		return false
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return false
	}
	now := time.Now()
	if now.Before(st.cooldownUntil) {
		return true
	}
	if model == "" {
		return false
	}
	ms := st.modelStates[model]
	return ms != nil && now.Before(ms.cooldownUntil)
}

// cooldownSnapshot 返回某账号当前冷却状态的只读快照，供面板展示。
//
// [参数] authID 账号标识。
// [返回] cooldownView 冷却快照。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 冷却状态快照。
func cooldownSnapshot(authID string) cooldownView {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return cooldownView{}
	}
	now := time.Now()
	view := cooldownView{Count: st.count, LastModel: st.lastModel}
	if now.Before(st.cooldownUntil) {
		view.RemainingSeconds = int(st.cooldownUntil.Sub(now).Seconds())
	}
	for model, ms := range st.modelStates {
		if !now.Before(ms.cooldownUntil) {
			continue
		}
		if view.Models == nil {
			view.Models = map[string]int{}
		}
		view.Models[model] = int(ms.cooldownUntil.Sub(now).Seconds())
	}
	return view
}

// cooldownView 是冷却状态的只读视图。
type cooldownView struct {
	Count            int            `json:"count"`
	LastModel        string         `json:"last_model,omitempty"`
	RemainingSeconds int            `json:"remaining_seconds,omitempty"`
	Models           map[string]int `json:"models,omitempty"`
}

// accountNameFor 把宿主下发的凭据 ID 归一化成账号池内的账号名。
//
// [参数] authID 宿主下发的 AuthID（可能带 .json 后缀）。
// [返回] string 账号池内 Name；无法匹配时回显去空白后的原值。
// 最近修改时间：2026-12-21 16:40:00；改动原因：新增 Loomy 账号名归一化。
func accountNameFor(authID string) string {
	id := strings.TrimSpace(authID)
	if id == "" {
		return ""
	}
	if rec := pool.find(id); rec != nil && rec.Name != "" {
		return rec.Name
	}
	return id
}

// streamCooldownBlock 判断宿主为本请求指定的账号是否处于冷却窗口内。
//
// 流式路径不走 doWithFailover 的多账号换号，所以这里只检查宿主指定的账号：
// 命中冷却时直接返回本地 429 信封，避免在冷却窗口内继续打上游。
//
// [参数] authID 宿主下发的凭据文件名；model 上游模型名（已去前缀）。
// [返回] 拒绝时的错误信封字节，放行时为 nil。
// 最近修改时间：2026-12-21 16:40:00；改动原因：新增 Loomy 流式冷却短路。
func streamCooldownBlock(authID, model string) []byte {
	ensurePool()
	name := strings.TrimSpace(authID)
	if rec := pool.find(authID); rec != nil && rec.Name != "" {
		name = rec.Name
	}
	if name == "" || !isModelCoolingDown(name, model) {
		return nil
	}
	msg := "该 Loomy 账号正在冷却中，请稍后重试"
	retry := cooldownRemainingFor(name, model)
	return rateLimitedEnvelope("account_cooling", msg, retry)
}

// cooldownRemainingFor 返回账号在该模型上最早解除冷却的剩余秒数，至少 1。
//
// [参数] authID 账号名（池内 Name）；model 上游模型名。
// [返回] int 剩余秒数。
// 最近修改时间：2026-12-21 16:40:00；改动原因：新增 Loomy 冷却剩余秒数计算。
func cooldownRemainingFor(authID, model string) int {
	failoverMu.Lock()
	defer failoverMu.Unlock()
	st := failoverStates[authID]
	if st == nil {
		return 1
	}
	now := time.Now()
	remain := 0
	if now.Before(st.cooldownUntil) {
		remain = int(st.cooldownUntil.Sub(now).Seconds())
	}
	if model != "" {
		if ms := st.modelStates[model]; ms != nil && now.Before(ms.cooldownUntil) {
			if r := int(ms.cooldownUntil.Sub(now).Seconds()); r > remain {
				remain = r
			}
		}
	}
	if remain < 1 {
		remain = 1
	}
	return remain
}

// allCoolingDownError 表示本次请求没有可用账号：所有候选都处于冷却窗口内。
//
// 与「池里根本没有账号」区分开：前者是暂时性的，执行器应本地返回 429
// 并提示剩余等待时间，避免在冷却窗口内继续打上游把限流打穿。
type allCoolingDownError struct {
	// RetryAfterSeconds 是所有候选里最早解除冷却的剩余秒数，至少 1。
	RetryAfterSeconds int
	// Message 可直接下发给客户端的提示文案。
	Message string
}

// Error 实现 error 接口。
func (e *allCoolingDownError) Error() string {
	if e == nil {
		return "all loomy accounts are cooling down"
	}
	return e.Message
}

// allAccountsCoolingDownErr 构造所有候选冷却中错误，并计算最早解除冷却的等待秒数。
//
// [参数] model 上游模型名，可为空；空时按账号级冷却计算。
// [返回] error 冷却中错误；若实际没有任何账号在冷却（例如池为空）则返回通用错误。
// 最近修改时间：2026-12-21 16:40:00；改动原因：新增 Loomy 冷却短路错误。
func allAccountsCoolingDownErr(model string) error {
	ensurePool()
	records := pool.snapshot()
	if len(records) == 0 {
		return errors.New("no available account")
	}
	failoverMu.Lock()
	now := time.Now()
	minRemain := 0
	for _, rec := range records {
		st := failoverStates[rec.Name]
		if st == nil {
			continue
		}
		remain := 0
		if now.Before(st.cooldownUntil) {
			remain = int(st.cooldownUntil.Sub(now).Seconds())
		}
		if model != "" {
			if ms := st.modelStates[model]; ms != nil && now.Before(ms.cooldownUntil) {
				if r := int(ms.cooldownUntil.Sub(now).Seconds()); r > remain {
					remain = r
				}
			}
		}
		if remain <= 0 {
			continue
		}
		if minRemain == 0 || remain < minRemain {
			minRemain = remain
		}
	}
	failoverMu.Unlock()
	if minRemain <= 0 {
		return errors.New("no available account")
	}
	if minRemain < 1 {
		minRemain = 1
	}
	return &allCoolingDownError{
		RetryAfterSeconds: minRemain,
		Message:           fmt.Sprintf("所有 Loomy 账号都在冷却中，约 %d 秒后可重试", minRemain),
	}
}
