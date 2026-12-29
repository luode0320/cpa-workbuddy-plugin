// policy.go owns the failure-classification and check-in verdict helpers.
// The status/body → failure mapping mirrors the workbuddy-provider plugin
// (accountFailover.go) with markers adapted to the Trae SOLO upstream
// (4011 rate-limit, quota markers, device-dedupe wording).
package main

import (
	"fmt"
	"strings"
	"sync"
)

const httpStatusPaymentRequired = 402

// httpStatusBadRequest 是请求级与模型级失败对外的状态码。
//
// 选 400：宿主 IsRequestFault(400) 为真，判定为请求级故障后既不冷却凭据
// 也不跨凭据轮转；402/429 会被宿主视为额度/限流并继续换号。
const httpStatusBadRequest = 400

// defaultMinRoutableCredits 是安全缓冲额度红线默认值（20 点）。
// 剩余额度低于该阈值的账号不再承载新请求，防止推理中途断开。
const defaultMinRoutableCredits int64 = 20

// defaultLowCreditDisableBelow 是积分硬禁用线的默认值：10 点。
//
// 2026-11-10 生产取证后从 100 降回 10：100 点对小账号池是毁灭性的。Trae 单账号
// 总积分 2800 点，正常消耗后余量长期落在 20-99 区间；100 点的线把剩下的健康账号
// 逐个写盘停用，实测把 41 个账号的池子压到 1 个，其中一个 remain=0 已耗尽的号
// 仍被宿主内置调度器兜底选中，上游回「exceeded the quota」，同时单号排队把首字
// 延迟推到 10s 以上。禁用线必须低于保活线（min_routable_credits，默认 20），
// 三档分级才有「正常 / 保活降级 / 停用」的完整语义；禁用线高于保活线时保活档
// 永远不会出现，等于把「降级排序」这一档整个抹掉。
//
// 停用与恢复必须成对：禁用只写本机制自己的 low_credit_disable 标记，
// manual_disable / failover_disable / exhausted_disable 一律不接管；禁用后的账号
// 仍参与全量积分刷新（hostAuthList 不按 disabled 过滤），因此不存在「禁了之后
// 再也刷不到积分、永远解不了」的死锁。
//
// 设 0 仍表示关闭（kill switch），行为回到 0.3.0；关闭后历史禁用账号会在下一轮
// 积分刷新时自动解禁。
const defaultLowCreditDisableBelow int64 = 10

var (
	minRoutableCredits   int64 = defaultMinRoutableCredits
	minRoutableCreditsMu sync.RWMutex

	lowCreditDisableBelow   int64 = defaultLowCreditDisableBelow
	lowCreditDisableBelowMu sync.RWMutex
)

// loadedMinRoutableCredits 返回当前生效的安全缓冲额度红线。
func loadedMinRoutableCredits() int64 {
	minRoutableCreditsMu.RLock()
	defer minRoutableCreditsMu.RUnlock()
	return minRoutableCredits
}

// loadedLowCreditDisableBelow 返回当前生效的积分硬禁用线；0 表示关闭。
// [参数] 无。
// [返回] 禁用线阈值。
// 最近修改时间：2026-10-25；改动原因：新增，积分三档分级的配置入口。
func loadedLowCreditDisableBelow() int64 {
	lowCreditDisableBelowMu.RLock()
	defer lowCreditDisableBelowMu.RUnlock()
	return lowCreditDisableBelow
}

// effectiveLowCreditDisableBelow 返回真正参与判定的积分硬禁用线。
//
// 配置值只在不超过保活线时才生效：禁用线高于保活线时，保活档在数学上不可达
// （creditTierFor 先判禁用线），整个池子会被压到只剩「余额 >= 禁用线」的少数
// 账号，并发堆到它们身上，首字延迟尾部同步抬升——这正是 0.5.30 把默认值从
// 10 改成 100 后，21 个在池账号掉到 7 个、实测只有 2 个账号在扛全部流量的成因；
// 0.5.42 把默认值回滚成 10，但配置项本身仍然接受任意整数，运维填 100 就会
// 再次触发同一个故障。
//
// 取消禁用线（<=0）不受此约束：那是 kill switch，语义是「关闭本机制」。
//
// 所有判定点都必须走本函数而不是 loadedLowCreditDisableBelow，否则会出现
// 「分级按夹取后的值判、写盘标记按原始值记」的错位。
// [参数] 无。
// [返回] 生效的禁用线；0 表示关闭。
// 最近修改时间：2026-11-11 01:35:00；改动原因：新增，堵住禁用线与保活线配反的入口。
func effectiveLowCreditDisableBelow() int64 {
	below := loadedLowCreditDisableBelow()
	if below <= 0 {
		return 0
	}
	preserve := loadedMinRoutableCredits()
	// 保活线 <= 0 表示不设保活档：此时禁用线没有可比对象，按原值生效。
	if preserve > 0 && below > preserve {
		return preserve
	}
	return below
}

// setLowCreditDisableBelow 设置积分硬禁用线并返回清理函数。
// [参数] n：阈值，负值按 0（关闭）处理。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-10-25；改动原因：新增，供 configure 与单测使用。
func setLowCreditDisableBelow(n int64) func() {
	if n < 0 {
		n = 0
	}
	lowCreditDisableBelowMu.Lock()
	old := lowCreditDisableBelow
	lowCreditDisableBelow = n
	lowCreditDisableBelowMu.Unlock()
	return func() {
		lowCreditDisableBelowMu.Lock()
		lowCreditDisableBelow = old
		lowCreditDisableBelowMu.Unlock()
	}
}

// creditTier 是积分三档分级的档位标识。
type creditTier string

const (
	// creditTierDisabled 低于硬禁用线：写盘 disabled，宿主级停用。
	creditTierDisabled creditTier = "disabled"
	// creditTierPreserve 低于保活线但高于禁用线：可路由，但排在健康号之后。
	creditTierPreserve creditTier = "preserve"
	// creditTierNormal 高于保活线：正常参与路由。
	creditTierNormal creditTier = "normal"
)

// String 返回档位的字符串形式，便于日志与 JSON 直接使用。
// [参数] 无。
// [返回] 档位名。
// 最近修改时间：2026-10-25；改动原因：新增。
func (t creditTier) String() string { return string(t) }

// creditTierFor 判定积分余量所属档位。
//
// 判定顺序必须先判禁用线：禁用一个号远比把它排到后面严重，阈值配反
// （禁用线 >= 保活线）时也应当优先保证「不会把有余额的号误禁」。
// [参数] remain：积分余量，负数表示未知；disableBelow：硬禁用线；preserveBelow：保活线。
// [返回] 该余量所属档位；未知余量返回 creditTierNormal（不参与任何降级）。
// 最近修改时间：2026-10-25；改动原因：新增，三档分级的唯一判定点。
func creditTierFor(remain, disableBelow, preserveBelow int64) creditTier {
	// 1. 未知积分不降级：没有数据不等于没钱，误判会把健康号踢出路由。
	if remain < 0 {
		return creditTierNormal
	}
	// 2. 低于硬禁用线：宿主级停用。必须与 isCreditsLowOrExhausted 同侧边界，
	// 否则分级判停用、路由判可用，落盘结果与实际行为互相打架。
	if disableBelow > 0 && remain < disableBelow {
		return creditTierDisabled
	}
	// 3. 低于保活线：保留可路由，仅降级排序。
	if preserveBelow > 0 && remain < preserveBelow {
		return creditTierPreserve
	}
	// 4. 其余正常。
	return creditTierNormal
}

// 积分充裕度分档阈值（可配置）。
//
// 分档而不是连续排序：连续排序会让积分最高的单号独占全部新会话，把并发推到
// 上游槽位之上（实测并发 15+ 时首字延迟 7.8s）；分档只在档与档之间让位，
// 同档内仍按真实并发平摊。
//
// 取值依据（2026-12-10 生产实测）：Trae 是「日额度」模型——每个账号每天签到
// +100，白天被消耗，夜间剩余稳定落在 100 上下（30 个号 remain 中位数 100，
// total_size 3400-5300 是累计额度，不是当天可用量）。最初按累计额度取的
// 2000/500 在这个模型下永不触发，全池都落在同一档，等于没有分档。改按日额度
// 取值后：100 的号是充裕档、40 的号是中等档、10 的号是偏低档，只有日内消耗
// 不均时才真正产生分流，这正是该机制要解决的场景。
const (
	// defaultCreditAbundanceHigh 充裕档默认线（日额度 100 的 70%）。
	defaultCreditAbundanceHigh int64 = 70
	// defaultCreditAbundanceMedium 中等档默认线（日额度 100 的 30%）。
	defaultCreditAbundanceMedium int64 = 30
)

var (
	creditAbundanceHighThreshold   int64 = defaultCreditAbundanceHigh
	creditAbundanceMediumThreshold int64 = defaultCreditAbundanceMedium
	creditAbundanceMu              sync.RWMutex
)

// loadedCreditAbundanceThresholds 返回当前生效的充裕/中等分档线。
// [参数] 无。
// [返回] high：充裕档下限；medium：中等档下限。
// 最近修改时间：2026-12-10；改动原因：新增，阈值改为可配置。
func loadedCreditAbundanceThresholds() (high, medium int64) {
	creditAbundanceMu.RLock()
	defer creditAbundanceMu.RUnlock()
	return creditAbundanceHighThreshold, creditAbundanceMediumThreshold
}

// setCreditAbundanceThresholds 更新分档线并返回清理函数，供配置与单测使用。
// 负值按 0 处理（关闭该档），避免笔误留下无效阈值。
// [参数] high：充裕档下限；medium：中等档下限。
// [返回] 恢复原值的清理函数。
// 最近修改时间：2026-12-10；改动原因：新增，阈值改为可配置。
func setCreditAbundanceThresholds(high, medium int64) func() {
	if high < 0 {
		high = 0
	}
	if medium < 0 {
		medium = 0
	}
	creditAbundanceMu.Lock()
	oldHigh, oldMedium := creditAbundanceHighThreshold, creditAbundanceMediumThreshold
	creditAbundanceHighThreshold, creditAbundanceMediumThreshold = high, medium
	creditAbundanceMu.Unlock()
	return func() {
		creditAbundanceMu.Lock()
		creditAbundanceHighThreshold, creditAbundanceMediumThreshold = oldHigh, oldMedium
		creditAbundanceMu.Unlock()
	}
}

// creditAbundanceRank 把剩余积分压成「充裕度档位」，作为会话分配的第一优先级。
//
// 为什么需要它（2026-12-10 生产取证）：session 模式的新会话分配原先以「实时在跑
// 请求数」为第一优先级，剩余积分只在平级时做 tie-break。结果是池子里所有账号
// 按并发容量均摊流量，与各自额度存量无关——额度 3300/3400 的小号会和 5300 的
// 大号承担同样多的请求，于是小号先归零。实测 12 个号里 10 个剩余恰好 100、两个
// 额度最小的停在 0，是均摊消耗而非调度偏向的直接证据。
//
// 引入档位后，低积分号退化为「溢出档」：只有当充裕与中等档的账号都忙时才会被
// 选中，从而把有限额度留给真正需要它的会话，而不是被均匀磨光。
//
// [参数] authID：宿主账号标识。
// [返回] 0 充裕 / 1 中等 / 2 偏低 / 3 未测（无缓存，排最后）。
// 最近修改时间：2026-12-10；改动原因：新增，修复小额度账号在均摊调度下先归零。
func creditAbundanceRank(authID string) int {
	remain, _ := cachedCreditsScore(authID)
	high, medium := loadedCreditAbundanceThresholds()
	switch {
	case remain < 0:
		return 3
	case remain >= high:
		return 0
	case remain >= medium:
		return 1
	default:
		return 2
	}
}

// setMinRoutableCredits 设置安全缓冲额度红线并返回清理函数，供单测或动态配置使用。
func setMinRoutableCredits(n int64) func() {
	minRoutableCreditsMu.Lock()
	old := minRoutableCredits
	minRoutableCredits = n
	minRoutableCreditsMu.Unlock()
	return func() {
		minRoutableCreditsMu.Lock()
		minRoutableCredits = old
		minRoutableCreditsMu.Unlock()
	}
}

// hardCreditMarkers match upstream bodies that indicate the account's credit
// quota is exhausted (as opposed to a transient/rate-limit failure).
var hardCreditMarkers = []string{
	"credit", "quota", "额度", "积分不足", "余额不足", "已用完", "exhausted",
}

// isHardCreditError reports whether the upstream response indicates the
// account ran out of credits (402 or a marker in the body).
func isHardCreditError(status int, body string) bool {
	if status == httpStatusPaymentRequired {
		return true
	}
	lower := strings.ToLower(body)
	for _, m := range hardCreditMarkers {
		if strings.Contains(lower, strings.ToLower(m)) || strings.Contains(body, m) {
			return true
		}
	}
	return false
}

// isSoftRateLimit reports whether the response is a soft per-account rate
// limit (429 or a marker), distinct from a hard credit error.
func isSoftRateLimit(status int, body string) bool {
	if isHardCreditError(status, body) {
		return false
	}
	if status == 429 {
		return true
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "throttl") ||
		strings.Contains(lower, "4011") // Trae WAF rate-limit event code
}

// isTraeAccessRejected 判定是否为上游明确的访问拒绝（4011 + access_rejected [U002]）。
//
// 该拒绝来自 agent-v3 准入校验（缺 X-Helios/X-Medusa 或工具槽不足），与账号健康
// 无关：换号、冷却、写盘禁用都不能改变结果，只会把整池账号逐个误伤。
// 普通限流 4011（无 access_rejected [U002] 文案）不在此列，保持既有账号冷却口径。
// [参数] status: 上游 HTTP 状态码；body: 上游响应正文/错误帧文本。
// [返回] true 表示明确访问拒绝；false 表示不是该形态。
// 最近修改时间：2026-12-29；改动原因：新增，避免 U002 拒绝被误判成限流而惩罚账号池。
func isTraeAccessRejected(status int, body string) bool {
	_ = status
	lower := strings.ToLower(body)
	return strings.Contains(lower, "access_rejected") && strings.Contains(lower, "u002")
}

// isEmptyStreamBody reports whether the failure text describes an upstream
// zero-byte stream: the gateway accepted the connection and then closed it
// before delivering any payload (host-side empty_stream / the collect error
// for a 200 SSE body carrying neither output nor done). Pumps and collectors
// record such attempts with these canonical texts.
func isEmptyStreamBody(body string) bool {
	return strings.Contains(body, "closed before first payload") ||
		strings.Contains(body, "empty stream") ||
		strings.Contains(body, "invalid SSE response: missing output and done event")
}

// isTransientThrottle 判定失败是否属于上游瞬时过载信号：429 无额度标记、
// 软限流文案或上游零字节断流。2026-10-16 起这类失败与硬失败共用
// recordAccountFailure 的计数与阶梯冷却路径，不再单独豁免计数；本函数仅用于
// 把「HTTP 200 承载的零字节断流文案」等不命中 isAccountFailure 状态码判据的
// 失败纳入可记账范围。硬额度错误优先排除：429 + 额度标记属账号耗尽。
// 历史沿革：2026-09-06 曾因网关抖动连续零字节失败误隔离 4 个健康账号而把
// 这类失败改为「只冷却不计数」；异常池于 2026-09-08 移除后计数不再触发
// 冻结，2026-10-16 起软失败重新并入阶梯计数，代价是抖动期间账号会沿阶梯
// 冷却更久，由「一次成功即清零」兜底回落。
func isTransientThrottle(status int, body string) bool {
	if isHardCreditError(status, body) {
		return false
	}
	return isSoftRateLimit(status, body) || isEmptyStreamBody(body)
}

// DeviceBlocked reports whether the check-in body indicates a device-level
// block (Trae dedupes check-in per device per day).
func DeviceBlocked(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(body, "设备") ||
		strings.Contains(lower, "device") ||
		strings.Contains(lower, "machine")
}

// modelLevelFailureMarkers 匹配「上游模型/后端池整体不可用」的正文。
//
// 这类失败的成因在服务端模型侧，与具体账号无关：换号只会把同一个错误在池里
// 逐个重放一遍，最后既白烧额度又把整池账号禁用。workbuddy/qoderwork 的
// 「All backends failed」生产事故就是这个形态（单请求连禁 9 个号）。
//
// 刻意不含 Qoder 专属的 RESOURCE_LIMIT / 10605：Trae 上游没有排队帧概念，
// 误加会把真实的账号级资源受限一并吞掉。
var modelLevelFailureMarkers = []string{
	"all backends failed",
	"no available backend",
	"no backend available",
	"backend pool unavailable",
	"model not available",
	"model unavailable",
}

// validOpenAIRoles 是 OpenAI chat-completions 允许的消息角色。
//
// 上游对非法 role 一律拒绝，且**报错文案不固定**：本上游在不同渠道上分别回过
// "wizard is not one of ['system', 'assistant', 'user', 'tool', 'function']" 与
// "The parameter `messages.role` specified in the request are not valid:
// invalid value: `wizard`, supported values are: ..."。靠匹配报错正文永远穷不尽。
// 因此本项目在**发请求之前**就按本表校验，非法请求直接以 400 拒绝，根本不发往上游。
//
// 2026-11-07 生产实测：一次 role=wizard 请求在修复前逐个禁用 9 个 traework 账号，
// 之后正常请求全部 503 auth_unavailable。
var validOpenAIRoles = map[string]bool{
	"system":    true,
	"user":      true,
	"assistant": true,
	"tool":      true,
	"developer": true,
	"function":  true,
}

// validateOpenAIMessageRoles 校验客户端消息列表的 role 是否合法。
//
// 放在请求入口而非失败记账侧：记账侧的正文匹配只能覆盖已知文案，
// 而请求体是否合法是可以在本地确定的事实。
//
// [参数] messages：客户端消息列表（openAIRequest.Messages 的原始 any 形态）。
// [返回] 首个非法 role 的错误描述；全部合法时返回 nil。
// 最近修改时间：2026-11-07 23:10:00；改动原因：新增，从源头拦掉会打穿整池的畸形请求。
func validateOpenAIMessageRoles(messages []map[string]any) error {
	for i, m := range messages {
		role, _ := m["role"].(string)
		role = strings.TrimSpace(role)
		if role == "" {
			return fmt.Errorf("messages[%d].role is required", i)
		}
		if !validOpenAIRoles[role] {
			return fmt.Errorf("messages[%d].role %q is not a valid role", i, role)
		}
	}
	return nil
}

// requestShapeFailureMarkers 是「上游明确指认请求体形状错误」的固定文案。
//
// 这类失败成因在客户端发来的请求本身（非法 role、非法参数类型、字段越界），
// 与账号健康度完全无关：换任何账号、任何模型都会被同样拒绝。
//
// 2026-11-07 生产实测（本插件 0.5.14）：发一次 role=wizard 的请求，上游返回
// HTTP 200 + "invalid_parameter_error: wizard is not one of [...]"；插件按账号级
// 失败记账并逐个写盘禁用，撞到第 9 个账号才因预算耗尽停下，随后正常请求全部
// 503 auth_unavailable。同一批测试里 kimi-k3 与 DeepSeek-V4-Pro-Official 各自被
// 打穿一遍。
//
// 刻意不含通用 transport / 限流 / 5xx 文案：那些与请求形状无关，仍须记账。
var requestShapeFailureMarkers = []string{
	"is not one of",
	"invalid_parameter",
	"invalid parameter",
	"invalid request",
	"cannot unmarshal",
	"unmarshal",
	"missing required",
	"required field",
	"field validation",
	"bad request",
	"tool call failed",
	// Trae 对模型名大小写/写法不匹配时回此文案（生产实测 2026-11-08：
	// 客户端按 MiniMax-M3.1-Flash 请求，上游只认 config_name 原始写法）。
	"param is invalid",
	"the param is invalid",
}

// isRequestShapeErrorBody 判定失败正文是否表明「客户端请求体形状不合法」。
//
// 与既有 isRequestShapeFailure(status int) 分工：那个只看 HTTP 状态码（400/422），
// 而 Trae 上游把非法 role 之类的问题包在 HTTP 200 的业务错误帧里，状态码判据
// 完全命中不到，所以必须再有一条看正文的判据。
//
// 与 isModelLevelFailure 的分工：模型级故障是「模型后端不可用」，请求形状错误是
// 「这个请求本身不合法」；对记账而言结论一致——不冷却、不禁用、不换号。
//
// [参数] body：上游响应正文或错误帧文本。
// [返回] true 表示该失败由请求本身引起，与账号无关。
// 最近修改时间：2026-11-07 22:30:00；改动原因：新增，堵住畸形请求逐个禁用整池账号。
func isRequestShapeErrorBody(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	lower := strings.ToLower(body)
	for _, m := range requestShapeFailureMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// accountPoolExhaustedMarker 是「插件换号预算耗尽」的固定文案。
const accountPoolExhaustedMarker = "upstream account pool exhausted"

// isContentModerationFailure 判定失败是否为上游内容审核拦截。
//
// 上游在 done 事件的 data 里返回 "sensitive content error finish reason: sensitive"，
// 表示模型输出被内容安全策略截断。这类失败与账号健康度、模型可用性都无关，
// 换号重试必然重演（同一段对话内容触发同样的审核），必须按请求级终局处理，
// 让客户端拿到明确的 400 而不是一个看似成功的截断响应。
// [参数] body：失败文本。
// [返回] true 表示内容审核拦截。
// 最近修改时间：2026-11-09 23:30:00；改动原因：新增，审核失败需明确报错。
func isContentModerationFailure(body string) bool {
	lower := strings.ToLower(body)
	if strings.Contains(lower, "sensitive content") {
		return true
	}
	return strings.Contains(lower, "content error finish reason")
}

// isAccountPoolExhausted 判定失败是否为插件自身的换号预算耗尽。
//
// 该错误表示本插件已经把候选账号全部试过一遍，属于终局信号：宿主若再换一轮
// 凭据，只会把同一个失败在整池重放（生产实测单请求换遍 8 个账号后仍失败）。
// [参数] body：失败文本。
// [返回] true 表示换号预算已耗尽。
// 最近修改时间：2026-11-08 23:30:00；改动原因：新增，堵住插件换号与宿主换号双重放大。
func isAccountPoolExhausted(body string) bool {
	return strings.Contains(strings.ToLower(body), accountPoolExhaustedMarker)
}

// isModelLevelFailure 判定失败是否属于模型级/后端池级故障。
//
// 调用方必须把它放在账号级判据之前：硬额度（402 / 额度标记）与凭据类 4xx
// 优先由 isHardCreditError / isAccountLevel4xx 认领，本函数只看正文语义。
// [参数] body：上游响应正文或错误文本。
// [返回] true 表示该失败与账号无关，不应计入账号故障，也不应换号重试。
// 最近修改时间：2026-10-25；改动原因：新增，堵住模型级故障被记成账号级、整池自禁。
func isModelLevelFailure(body string) bool {
	if body == "" {
		return false
	}
	lower := strings.ToLower(body)
	for _, m := range modelLevelFailureMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	// 套餐限制：{"code":1005,"message":"","extra":"{\"plan\":5}"}。
	// 生产实测该码对 kimi-k3.1-pro 在全部 25 个样本上命中，换账号同样失败。
	return isPlanRestrictedFailure(body)
}

// planRestrictedBusinessCode 是上游「当前套餐不含该模型」的业务码。
const planRestrictedBusinessCode = "1005"

// isPlanRestrictedFailure 判定上游是否因套餐等级拒绝该模型。
//
// 该失败与账号健康度无关：换任何账号都返回同一码，统计上 25/25 全失败。
// [参数] body：上游响应正文或错误文本。
// [返回] true 表示属套餐限制，不应记账、不应换号。
// 最近修改时间：2026-11-08 21:00:00；改动原因：新增，1005 未被识别致单请求扇出 12 个账号。
func isPlanRestrictedFailure(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	// 业务码只在 JSON 键值位出现，避免与正文里的普通数字混淆。
	if !containsBusinessCode(body, planRestrictedBusinessCode) &&
		!strings.Contains(body, "\"code\":"+planRestrictedBusinessCode) {
		return false
	}
	return strings.Contains(body, "plan") || strings.Contains(body, "套餐")
}

// AlreadyCheckedIn reports whether the body indicates the account already
// checked in today (as opposed to a device-level block).
func AlreadyCheckedIn(body string) bool {
	if DeviceBlocked(body) {
		return false
	}
	lower := strings.ToLower(body)
	return strings.Contains(body, "已签到") ||
		strings.Contains(body, "已经签到") ||
		strings.Contains(body, "明日再来") ||
		strings.Contains(body, "今日已完成") ||
		strings.Contains(body, "已领取") ||
		strings.Contains(lower, "already") ||
		strings.Contains(lower, "checked") ||
		strings.Contains(lower, "claimed")
}
