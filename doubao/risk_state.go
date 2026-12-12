package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 本文件实现凭证级风控状态与宿主错误契约。
//
// 背景：上游风控是「账号维度」的 —— 某个账号被人机验证拦下时，池子里其它账号
// 完全正常。插件原有的阶梯冷却只改插件自己的选号逻辑，宿主并不知道这次失败
// 是账号级还是请求级，冷却与换号决策全部落在插件内部，宿主侧的账号池统计、
// 冷却展示与自动恢复都拿不到事实。
//
// 宿主 v8.1.x 的契约（sdk/pluginabi.Error）：
//   - CredentialScoped: true 表示失败作用于整个凭据（跨模型），宿主据此只冷却
//     该账号，不会拖累同账号其它模型，也不会误伤池内其它账号；
//   - RetryAfterSeconds 给出上游建议的重试秒数，宿主按它安排冷却时长；
//   - ErrorCodeCredentialQuota 等机器可读码决定宿主走哪条冷却分支。
//
// 关键约束：这三个字段只能经由 pluginabi.Envelope 传给宿主。插件自定义的
// envelope 结构只带 code 与 message，字段在跨进程序列化时会被丢掉，宿主
// 收到的是「普通失败」，凭证级语义完全丢失。

const (
	// riskVerificationCooldown 是人机验证的冷却时长。
	//
	// 取 10 分钟：上游弹九宫格验证后账号进入验证态，期间该账号每个请求都被拦，
	// 人在浏览器里手动过一次即可恢复。窗口给足 10 分钟，避免冷却刚过就又把
	// 请求打回仍在验证态的账号。
	riskVerificationCooldown = 10 * time.Minute

	// riskRateLimitCooldown 是「访问频繁」的冷却时长。
	//
	// 取 30 秒：这是请求过频而非账号封禁，等窗口过去通常就能继续用。
	riskRateLimitCooldown = 30 * time.Second
)

// riskKind 标识一次风控判定的类别。
type riskKind int

const (
	// riskKindNone 表示不是风控失败。
	riskKindNone riskKind = 0
	// riskKindVerification 表示上游要求人机验证（语义选图）。
	riskKindVerification riskKind = 1
	// riskKindRateLimit 表示上游判定请求过频。
	riskKindRateLimit riskKind = 2
)

// riskState 是单个账号的风控状态。
type riskState struct {
	// Until 是冷却截止时刻；零值表示未冷却。
	Until time.Time
	// Kind 是本次冷却的风控类别。
	Kind riskKind
	// Scene 是上游给出的验证场景标识，仅验证类有值。
	Scene string
	// Subtype 是上游给出的验证子类型，仅验证类有值。
	Subtype string
}

var (
	// riskMu 保护 riskStates。
	riskMu sync.Mutex
	// riskStates 按账号标识记录风控冷却状态。
	//
	// 键是账号标识而非模型名：上游风控判定的是账号本身，同账号的对话、视频
	// 与保活请求都该被一起挡住；按模型分键会让同一个账号在不同模型上各冷一次，
	// 反而把账号打得更频繁。
	riskStates = make(map[string]riskState)
)

// riskAccountKey 归一化账号标识，空值收敛到 default。
// [参数] authID: 账号标识。
// [返回] 归一化后的键。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，凭证级风控按账号分键。
func riskAccountKey(authID string) string {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return "default"
	}
	return authID
}

// markRiskCooldown 记入账号级风控冷却。
//
// 已有的更长冷却不被缩短：宿主与插件可能先后对同一账号施加不同长度的冷却，
// 取更长的一份才不会把仍在生效的冷却提前放掉。
// [参数] authID: 账号标识；kind: 风控类别；duration: 冷却时长；scene: 验证场景；subtype: 验证子类型。
// [返回] 无。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，凭证级冷却记账。
func markRiskCooldown(authID string, kind riskKind, duration time.Duration, scene, subtype string) {
	if kind == riskKindNone || duration <= 0 {
		return
	}
	key := riskAccountKey(authID)
	until := time.Now().Add(duration)

	riskMu.Lock()
	defer riskMu.Unlock()
	if existing, ok := riskStates[key]; ok && existing.Until.After(until) {
		return
	}
	riskStates[key] = riskState{Until: until, Kind: kind, Scene: scene, Subtype: subtype}
}

// riskCooldownRemaining 返回账号剩余的冷却时长，未冷却时返回 0。
// [参数] authID: 账号标识。
// [返回] 剩余时长。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，供面板与用例观察冷却状态。
func riskCooldownRemaining(authID string) time.Duration {
	key := riskAccountKey(authID)
	riskMu.Lock()
	defer riskMu.Unlock()
	state, ok := riskStates[key]
	if !ok {
		return 0
	}
	if remaining := time.Until(state.Until); remaining > 0 {
		return remaining
	}
	return 0
}

// riskCooldownActive 判断账号当前是否处于风控冷却中。
//
// 已过期的条目在此处顺手清掉：状态只存内存，过期不清会让 map 随账号数单调增长。
// [参数] authID: 账号标识。
// [返回] 冷却中返回 true。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，冷却生效判定与过期清理。
func riskCooldownActive(authID string) bool {
	key := riskAccountKey(authID)
	now := time.Now()

	riskMu.Lock()
	defer riskMu.Unlock()
	state, ok := riskStates[key]
	if !ok {
		return false
	}
	if !state.Until.After(now) {
		delete(riskStates, key)
		return false
	}
	return true
}

// clearRiskCooldown 清除账号的风控冷却状态。
// [参数] authID: 账号标识。
// [返回] 无。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，请求成功后解除冷却。
func clearRiskCooldown(authID string) {
	key := riskAccountKey(authID)
	riskMu.Lock()
	defer riskMu.Unlock()
	delete(riskStates, key)
}

// resetRiskStates 清空全部风控状态（仅测试使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，避免测试间状态串扰。
func resetRiskStates() {
	riskMu.Lock()
	defer riskMu.Unlock()
	riskStates = make(map[string]riskState)
}

// riskDecision 是上游风控帧 extra.decision 里与判定相关的字段。
//
// 上游把 decision 编成一段 JSON 字符串塞在 extra 里，字段含义见实测帧：
// type=verify、subtype=semantic_reasoning、from=shark_admin、
// verify_scene=doubao_message_web。
type riskDecision struct {
	// Type 是决策类型，verify 表示人机验证。
	Type string `json:"type"`
	// Subtype 是验证子类型，如 semantic_reasoning。
	Subtype string `json:"subtype"`
	// VerifyScene 是验证场景标识。
	VerifyScene string `json:"verify_scene"`
	// LogID 是上游日志标识，便于对账。
	LogID string `json:"log_id"`
}

// riskDecisionOf 解析 extra.decision，判定这次失败是否由人机验证触发。
//
// decision 可能是 JSON 字符串，也可能是已经展开的对象，两种形态都认。
// 上游可能把 decision 放在 extra 或 data 下层，这里逐层找。
// [参数] source: 已解码的上游响应对象。
// [返回] 决策信息；不是验证帧或解析失败时返回 nil。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，按上游真实语义判风控。
func riskDecisionOf(source map[string]any) *riskDecision {
	if len(source) == 0 {
		return nil
	}
	if decision, ok := decodeRiskDecision(source["decision"]); ok {
		return decision
	}
	for _, key := range []string{"extra", "data"} {
		nested := mapValueOf(source[key])
		if len(nested) == 0 {
			continue
		}
		if decision, ok := decodeRiskDecision(nested["decision"]); ok {
			return decision
		}
	}
	return nil
}

// decodeRiskDecision 从任意形态的值里解析出风控决策。
// [参数] value: 原始值，可能是 JSON 字符串或已展开的对象。
// [返回] 决策信息与是否解析成功。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，决策字段解码。
func decodeRiskDecision(value any) (*riskDecision, bool) {
	switch item := value.(type) {
	case string:
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, false
		}
		var decision riskDecision
		if json.Unmarshal([]byte(item), &decision) != nil {
			return nil, false
		}
		return &decision, true
	case map[string]any:
		raw, errMarshal := json.Marshal(item)
		if errMarshal != nil {
			return nil, false
		}
		var decision riskDecision
		if json.Unmarshal(raw, &decision) != nil {
			return nil, false
		}
		return &decision, true
	}
	return nil, false
}

// classifyRisk 把上游业务码与 decision 收敛成风控类别。
//
// 710022004 的 error_msg 写的是 "rate limited"，但真义是账号被弹人机验证：
// 同一错误码既能是验证也能是限流，只有 decision 能区分。因此判定顺序是
// 「decision 说验证就是验证，没有 decision 才按错误码兜底」。
// [参数] code: 上游业务码；decision: 上游风控决策（可为空）。
// [返回] 风控类别。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，按上游真实语义归类风控。
func classifyRisk(code int, decision *riskDecision) riskKind {
	if decision != nil && strings.EqualFold(decision.Type, "verify") {
		return riskKindVerification
	}
	switch code {
	case 710022004, 710022005:
		return riskKindVerification
	case rateLimitFrequentCode:
		return riskKindRateLimit
	}
	return riskKindNone
}

// mapValueOf 把任意值收敛成 map，非 map 返回空 map。
// [参数] value: 原始值。
// [返回] 映射结果。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，风控帧逐层查找。
func mapValueOf(value any) map[string]any {
	if item, ok := value.(map[string]any); ok {
		return item
	}
	return nil
}

// riskCooldownDuration 返回风控类别对应的冷却时长。
// [参数] kind: 风控类别。
// [返回] 冷却时长。
// 最近修改时间：2026-12-12 22:10:00；改动原因：新增，类别到时长的映射。
func riskCooldownDuration(kind riskKind) time.Duration {
	switch kind {
	case riskKindVerification:
		return riskVerificationCooldown
	case riskKindRateLimit:
		return riskRateLimitCooldown
	}
	return 0
}

// riskPluginError 把风控失败翻译成宿主契约里的凭证级错误。
//
// 返回的 error 带 CredentialScoped 与 RetryAfterSeconds：宿主据此只冷却该
// 账号、并在冷却期内把流量转给池内其它账号，不会因为一个账号被验证就判定
// 整个 provider 不可用。
// [参数] kind: 风控类别；remaining: 剩余冷却秒数；scene: 验证场景；subtype: 验证子类型。
// [返回] 凭证级错误；非风控类别返回 nil。
// 最近修改时间：2026-12-12 23:15:00；改动原因：请求过频也标凭证级，上游按账号+设备维度判定，换号绕不过。
func riskPluginError(kind riskKind, remaining int, scene, subtype string) error {
	switch kind {
	case riskKindVerification:
		scene = strings.TrimSpace(scene)
		if scene == "" {
			scene = "doubao_message_web"
		}
		detail := "上游要求该账号完成人机验证（语义选图）"
		if subtype = strings.TrimSpace(subtype); subtype != "" {
			detail += "，subtype=" + subtype
		}
		detail += "（scene=" + scene + "）：请在浏览器里登录同一账号，在豆包网页任意发一句话，按弹出的九宫格完成一次验证；验证通过后账号即恢复，不需要重新授权"
		err := pluginabi.NewError("verification_required", detail, http.StatusTooManyRequests)
		err.CredentialScoped = true
		err.RetryAfterSeconds = remaining
		return err
	case riskKindRateLimit:
		// 同样标凭证级：上游的过频判定是「同一账号 + 同一设备」维度，
		// 换号并不能绕过，冷却必须落在这个账号上。宿主看到 CredentialScoped
		// 才会把它记成整账号冷却，而不是只冷当前模型。
		err := pluginabi.NewError(
			pluginabi.ErrorCodeTransientRateLimit,
			"上游判定该账号当前请求过频，已对该账号单独冷却",
			http.StatusTooManyRequests,
		)
		err.CredentialScoped = true
		err.RetryAfterSeconds = remaining
		return err
	}
	return nil
}
