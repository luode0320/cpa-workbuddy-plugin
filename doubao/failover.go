package main

import (
	"net/http"
	"strings"
	"time"
)

// 本文件是账号级阶梯冷却的对外接口，实际状态由 cooldown_model.go 统一维护。
//
// 为什么不再单独维护一份账本：失败冷却有账号级与账号×模型级两个维度，
// 两份账本各判各的会让「账号冷却中」与「该模型冷却中」出现互相矛盾的结论，
// 选号时不知道该信哪一份。冷却状态只有一份，由本文件转出账号级视角，
// 模型级视角由 cooldown_model.go 直接提供。

const (
	// failoverCooldownBase 是阶梯基数：第 n 次连续失败冷却 n × 基数（60s 起、每次 +60s）。
	failoverCooldownBase = 60 * time.Second

	// failoverCooldownMax 是阶梯上限，连续失败再多也不超过 10 分钟。
	failoverCooldownMax = 10 * time.Minute

	// failoverCooldownLadderCap 是达到上限所需的连续失败次数（600s / 60s = 10）。
	// 先比次数再相乘，避免次数极大时的乘法溢出。
	failoverCooldownLadderCap = int(failoverCooldownMax / failoverCooldownBase)
)

// failoverCooldownFor 返回第 count 次连续失败对应的冷却时长。
// [参数] count: 当前连续失败次数。
// [返回] 冷却时长；count <= 0 返回 0。
// 最近修改时间：2026-10-17；改动原因：新增，阶梯计算。
func failoverCooldownFor(count int) time.Duration {
	if count <= 0 {
		return 0
	}
	if count >= failoverCooldownLadderCap {
		return failoverCooldownMax
	}
	return failoverCooldownBase * time.Duration(count)
}

// isAccountFailure 判断一次失败是否应计入账号级冷却。
//
// 计入：传输层失败（status 0）、5xx、429、402（额度耗尽）、401/403（登录态失效）。
// 另计入两个「流内账号级」业务码：710012001（登录失效）、710022004/710022005
// （该账号被人机验证拦下）。
// 不计入：400 等业务错误——请求本身有问题，换任何账号都会同样失败，计入只会
// 把健康账号逐个冷却掉（既有插件踩过的坑）。
//
// -1（该账号未投放工作模式）刻意不计入账号级冷却：它只否掉工作模式
// （agent_mode=1），同一账号的技能模式（agent_mode=2）完全正常。若把它计入
// 账号级冷却，账号会被整体跳过 60 秒起，连能用的技能模式也一起打不通。
//
// 2026-12-12 修正：710022002（访问频繁）是请求过频而非账号被封，换号并不能
// 绕过——同一账号在同一设备上继续发请求只会继续被判过频。它改由凭证级风控
// 单独冷却该账号处理，不再走阶梯冷却。
// [参数] status: HTTP 状态码；code: 上游业务码（可为 0）。
// [返回] 应计入时返回 true。
// 最近修改时间：2026-12-12 22:30:00；改动原因：710022002 移出阶梯冷却，改由凭证级风控单独处理。
func isAccountFailure(status, code int) bool {
	scope := classifyCooldownScope(status, code)
	if scope == cooldownScopeAccount {
		return true
	}
	// 模型级失败（工作模式未投放）只冷却该模型，不进账号级账本。
	return false
}

// shouldRotate 判断一次失败是否值得在同一次请求内换号。
//
// 429 与登录态失效值得立刻换号（换号即可恢复）；5xx 与传输错误只记冷却、
// 不在同请求内烧预算——它们往往是上游整体抖动，换号也大概率失败。
// -1（工作模式未投放）属于账号维度事实：换到已投放的账号立刻可用，值得当次换号,
// 但只换号、不冷却（见 isAccountFailure 的说明）。
// 710022002（访问频繁）换号无效：它是「同一账号 + 同一设备」维度的判定，
// 换到下一个账号同一台机器继续发请求，同样会被判过频。这类失败只换号不解决，
// 由凭证级风控冷却该账号（risk_state.go），本函数不再处理。
// [参数] status: HTTP 状态码；code: 上游业务码。
// [返回] 应换号时返回 true。
// 最近修改时间：2026-12-12 22:30:00；改动原因：访问频繁移出换号判据，改由凭证级风控冷却单账号。
func shouldRotate(status, code int) bool {
	if status == http.StatusTooManyRequests || status == http.StatusPaymentRequired {
		return true
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	return code == 710012001 || code == 710022004 || code == 710022005 || code == -1
}

// noteAccountFailure 递增连续失败计数并施加账号级阶梯冷却。
//
// 只记账号级失败：模型级失败（工作模式未投放等）由 noteCooldownFailure 按
// 模型维度单独记账，不进账号级账本——否则会连坐同账号的其它模型。
// [参数] authID: 账号标识；status: HTTP 状态码；code: 上游业务码。
// [返回] true 表示已计入账号级冷却。
// 最近修改时间：2026-10-17；改动原因：新增，失败记账。
func noteAccountFailure(authID string, status, code int) bool {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	// 只有账号级失败才进账号级账本：模型级失败（工作模式未投放等）没有模型名
	// 可记，退化成账号级会连坐同账号的其它模型。
	if !isAccountFailure(status, code) {
		return false
	}
	return noteCooldownFailure(authID, "", status, code) == cooldownScopeAccount
}

// isAccountCoolingDown 判断账号是否仍处于账号级冷却窗口内。
//
// 只看账号级冷却：模型级冷却属于「该模型不可用」，同账号的其它模型仍可承载
// 流量，按账号整体跳过会误伤健康模型。
// [参数] authID: 账号标识。
// [返回] 冷却中返回 true。
// 最近修改时间：2026-10-17；改动原因：新增，路由跳过判定。
func isAccountCoolingDown(authID string) bool {
	return isAccountCooldownActive(authID)
}

// resetAccountFailover 在请求成功后清零计数并解除冷却。
// [参数] authID: 账号标识。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，成功清零。
func resetAccountFailover(authID string) {
	clearCooldownOnSuccess(authID)
}

// accountFailureCount 返回账号当前账号级连续失败次数（供面板展示）。
// [参数] authID: 账号标识。
// [返回] 连续失败次数。
// 最近修改时间：2026-10-17；改动原因：新增，面板状态展示。
func accountFailureCount(authID string) int {
	return cooldownFailureCount(authID, "")
}

// resetFailoverStates 清空全部冷却状态（仅测试使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，避免测试间状态串扰。
func resetFailoverStates() {
	resetCooldownStates()
}
