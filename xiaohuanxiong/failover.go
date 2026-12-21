// failover.go 实现账号级与账号模型级的失败冷却阶梯、失败分类映射与成功清零。
//
// 冷却阶梯按 DEC-03 冻结口径：连续失败第 n 次冷却 n 倍基数（60 秒），
// 封顶 10 分钟；任意一次成功调用 resetAccountFailure 清零计数并解除冷却。
// 积分不足类失败冷却到下一个本地日期零点；内容策略类失败不计数不冷却。
package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// failoverCooldownBase 是冷却阶梯基数，首次失败即冷却一个基数（60 秒）。
	failoverCooldownBase = 60 * time.Second
	// failoverCooldownMax 是冷却阶梯上限，连续失败再多也不超过 10 分钟。
	failoverCooldownMax = 10 * time.Minute
	// failoverCooldownLadderCap 是达到上限所需的连续失败次数。
	failoverCooldownLadderCap = int(failoverCooldownMax / failoverCooldownBase)
	// failoverKeyPrefix 是账号键归一化时剥离的 auth 文件名前缀。
	failoverKeyPrefix = providerName + "-"
	// failoverFileSuffix 是账号键归一化时剥离的文件后缀。
	failoverFileSuffix = ".json"
)

// failoverScope 表示一次失败应记入的冷却维度。
type failoverScope int

const (
	// failoverScopeNone 表示不计数也不冷却。
	failoverScopeNone failoverScope = iota
	// failoverScopeAccount 表示账号级冷却。
	failoverScopeAccount
)

// failoverState 保存单个账号的连续失败计数、冷却截止时间与模型维度冷却记录。
type failoverState struct {
	// count 是连续失败次数，成功后清零。
	count int
	// cooldownUntil 是账号级冷却截止时间，零值表示未冷却。
	cooldownUntil time.Time
	// modelStates 保存账号在各模型上的冷却记录，键为上游模型名。
	modelStates map[string]*modelFailoverState
}

// modelFailoverState 保存单个账号在某个模型上的连续失败次数与冷却截止时间。
type modelFailoverState struct {
	// count 是该模型上的连续失败次数。
	count int
	// cooldownUntil 是该模型上的冷却截止时间。
	cooldownUntil time.Time
}

var (
	// failoverMu 保护 failoverStates。
	failoverMu sync.Mutex
	// failoverStates 把账号键映射到冷却状态。
	failoverStates = make(map[string]*failoverState)
	// failoverNow 是可替换的当前时间源，供测试注入。
	failoverNow = time.Now
)

// normalizeFailoverKey 把账号标识归一化为不带文件名前缀与后缀的小写键。
// [参数] authID：账号标识。
// [返回] string：归一化后的账号键。
// 最近修改时间：2026-12-21；改动原因：TASK-10 让冷却键与调度候选键跨格式匹配。
func normalizeFailoverKey(authID string) string {
	key := strings.ToLower(strings.TrimSpace(authID))
	key = strings.TrimSuffix(key, failoverFileSuffix)
	key = strings.TrimPrefix(key, failoverKeyPrefix)
	return key
}

// failoverKeys 返回账号键与其归一化别名的去重列表。
// [参数] authID：账号标识。
// [返回] []string：非空且去重的账号键列表。
// 最近修改时间：2026-12-21；改动原因：TASK-10 统一冷却状态的键查找。
func failoverKeys(authID string) []string {
	keys := make([]string, 0, 2)
	trimmed := strings.TrimSpace(authID)
	if trimmed != "" {
		keys = append(keys, trimmed)
	}
	if norm := normalizeFailoverKey(authID); norm != "" && norm != trimmed {
		keys = append(keys, norm)
	}
	return keys
}

// ensureFailoverStateLocked 返回账号对应的冷却状态，缺失时创建并绑定别名键。
// [参数] authID：账号标识。
// [返回] *failoverState：冷却状态指针；调用方须已持有 failoverMu。
// 最近修改时间：2026-12-21；改动原因：TASK-10 提供冷却状态创建辅助。
func ensureFailoverStateLocked(authID string) *failoverState {
	keys := failoverKeys(authID)
	for _, key := range keys {
		if st := failoverStates[key]; st != nil {
			return st
		}
	}
	st := &failoverState{}
	for _, key := range keys {
		failoverStates[key] = st
	}
	return st
}

// failoverCooldownFor 返回第 count 次连续失败对应的阶梯冷却时长。
// [参数] count：当前连续失败次数。
// [返回] time.Duration：冷却时长，count 不大于 0 时返回 0。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现 DEC-03 的 60 秒基数阶梯与 10 分钟封顶。
func failoverCooldownFor(count int) time.Duration {
	if count <= 0 {
		return 0
	}
	if count >= failoverCooldownLadderCap {
		return failoverCooldownMax
	}
	return failoverCooldownBase * time.Duration(count)
}

// insufficientPointsCooldownUntilNextCheckin 返回积分不足冷却结束的下一个本地日期零点。
// [参数] now：当前时间；loc：本地时区，为空时使用 time.Local。
// [返回] time.Time：下一个本地日期零点。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现积分不足冷却到次日零点。
func insufficientPointsCooldownUntilNextCheckin(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
}

// classifyToFailover 把错误分类映射为冷却维度，内容策略与无错误不冷却。
// [参数] class：上游错误分类。
// [返回] failoverScope：冷却维度。
// 最近修改时间：2026-12-21；改动原因：TASK-10 固化内容策略不冷却与其余失败计入阶梯的判定。
func classifyToFailover(class errClass) failoverScope {
	switch class {
	case errClassContentPolicy, errClassNone:
		return failoverScopeNone
	case errClassInsufficientPoints, errClassAuth, errClassRateLimit, errClassUpstream:
		return failoverScopeAccount
	default:
		return failoverScopeNone
	}
}

// parseFailoverErrorBody 从上游错误正文提取业务码与错误文案。
// [参数] body：上游响应正文。
// [返回] int：业务码，无法解析时为 0；string：错误文案。
// 最近修改时间：2026-12-21；改动原因：TASK-10 为冷却分类提供状态码之外的业务码与文案。
func parseFailoverErrorBody(body string) (int, string) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return 0, ""
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return 0, trimmed
	}
	bizCode := 0
	if rawCode, ok := payload["code"]; ok {
		if code, ok := jsonIntValue(rawCode); ok {
			bizCode = code
		} else if text := codeFieldText(rawCode); text != "" {
			if parsed, err := strconv.Atoi(text); err == nil {
				bizCode = parsed
			}
		}
	}
	if bizCode == 0 {
		if obj, ok := payload["error"].(map[string]any); ok {
			if code, ok := jsonIntValue(obj["code"]); ok {
				bizCode = code
			} else if text := codeFieldText(obj["code"]); text != "" {
				if parsed, err := strconv.Atoi(text); err == nil {
					bizCode = parsed
				}
			}
		}
	}
	message := firstNonEmptyString(
		jsonStringValue(payload["message"]),
		jsonStringValue(payload["msg"]),
		jsonStringValue(payload["error"]),
		errorFieldText(payload["error"]),
	)
	if message == "" {
		message = trimmed
	}
	return bizCode, message
}

// recordAccountFailure 递增账号连续失败计数并按阶梯设置冷却窗口。
// [参数] authID：账号标识；status：上游 HTTP 状态码；body：上游响应正文。
// [返回] bool：true 表示失败已计入冷却阶梯。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现账号级失败记账入口。
func recordAccountFailure(authID string, status int, body string) bool {
	return recordAccountFailureForModel(authID, "", status, body)
}

// recordAccountFailureForModel 按账号维度记账，并在模型非空时同时记录模型维度冷却。
// [参数] authID：账号标识；model：上游模型名，可为空；status：上游 HTTP 状态码；body：上游响应正文。
// [返回] bool：true 表示失败已计入冷却阶梯。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现带模型维度的失败记账与内容策略豁免。
func recordAccountFailureForModel(authID, model string, status int, body string) bool {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	bizCode, message := parseFailoverErrorBody(body)
	class := classifyUpstreamError(status, bizCode, message)
	if classifyToFailover(class) == failoverScopeNone {
		return false
	}
	now := failoverNow()
	failoverMu.Lock()
	st := ensureFailoverStateLocked(authID)
	st.count++
	if class == errClassInsufficientPoints {
		st.cooldownUntil = insufficientPointsCooldownUntilNextCheckin(now, time.Local)
	} else {
		st.cooldownUntil = now.Add(failoverCooldownFor(st.count))
	}
	if model = strings.TrimSpace(model); model != "" {
		if st.modelStates == nil {
			st.modelStates = make(map[string]*modelFailoverState)
		}
		ms := st.modelStates[model]
		if ms == nil {
			ms = &modelFailoverState{}
			st.modelStates[model] = ms
		}
		ms.count++
		ms.cooldownUntil = st.cooldownUntil
	}
	failoverMu.Unlock()
	evictSessionBindingsForAuth(authID)
	return true
}

// failureCounts 返回账号当前连续失败次数，未记录时返回 0。
// [参数] authID：账号标识。
// [返回] int：连续失败次数。
// 最近修改时间：2026-12-21；改动原因：TASK-10 为面板与测试提供失败计数读取。
func failureCounts(authID string) int {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return 0
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, key := range failoverKeys(authID) {
		if st := failoverStates[key]; st != nil {
			return st.count
		}
	}
	return 0
}

// isAccountCoolingDown 判断账号是否处于账号级冷却窗口内。
// [参数] authID：账号标识。
// [返回] bool：true 表示账号正在冷却。
// 最近修改时间：2026-12-21；改动原因：TASK-10 为调度排除提供账号级冷却判定。
func isAccountCoolingDown(authID string) bool {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	now := failoverNow()
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, key := range failoverKeys(authID) {
		if st := failoverStates[key]; st != nil && now.Before(st.cooldownUntil) {
			return true
		}
	}
	return false
}

// isAuthModelCoolingDown 判断账号在指定模型上是否处于冷却中，模型为空时退化为账号级判定。
// [参数] authID：账号标识；model：上游模型名。
// [返回] bool：true 表示该账号不应承载该模型请求。
// 最近修改时间：2026-12-21；改动原因：TASK-10 为调度排除提供账号模型级冷却判定。
func isAuthModelCoolingDown(authID, model string) bool {
	if isAccountCoolingDown(authID) {
		return true
	}
	model = strings.TrimSpace(model)
	authID = strings.TrimSpace(authID)
	if model == "" || authID == "" {
		return false
	}
	now := failoverNow()
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, key := range failoverKeys(authID) {
		st := failoverStates[key]
		if st == nil {
			continue
		}
		if ms := st.modelStates[model]; ms != nil && now.Before(ms.cooldownUntil) {
			return true
		}
	}
	return false
}

// resetAccountFailure 清零账号的连续失败计数并解除账号级与模型级冷却。
// [参数] authID：账号标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-10 在成功请求后清零冷却状态。
func resetAccountFailure(authID string) {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	for _, key := range failoverKeys(authID) {
		if st := failoverStates[key]; st != nil {
			st.count = 0
			st.cooldownUntil = time.Time{}
			st.modelStates = nil
		}
	}
}
