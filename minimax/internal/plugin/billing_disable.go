// billing_disable.go 实现执行期余额不足的即时停用。
//
// 背景（2026-12-13 生产取证）：
//   - MiniMax 账号余额耗尽时上游恒返回 HTTP 402 + "insufficient balance (1008)"；
//   - 现有低积分自动禁用只读「每小时刷新的额度快照」，扫描周期 10 分钟，
//     因此从上游第一次 402 到账号被写盘停用，最长要等 1 小时以上；
//   - 生产 48 小时内 402 事件 66 条、涉及 11 个账号，首次 402 到停用标记的
//     延迟区间为 14 分 37 秒 ~ 5 小时 15 分 08 秒。
//
// 处置口径：
//   - 只有「登录授权账号」才停用。API Key 账号按量付费、没有积分、也无法签到，
//     写停用标记会让它失去恢复通道；
//   - 复用既有低积分停用能力（原子写盘 + 宿主写锁等待 + 归属标记），
//     不另建一套凭据写盘机制；
//   - 归属键沿用 low_credit_disable / low_credit_disable_below / low_credit_disable_at
//     三个既有键：上游 402 与「积分余额耗尽」是同一维度（生产 11/11 账号的
//     额度快照在停用后均已降至 0 ~ 0.812），恢复链路据此照常生效。
//
// 账号定位口径：
//   - 用宿主完整账号清单（host.auth.list）按 entry.ID == req.AuthID 匹配，
//     再从条目里的物理路径读凭据原文确认它是授权账号；不猜路径、不用文件名拼装；
//   - 宿主 auth.ID、账号清单条目 ID 与凭据文件里的 id 字段三者在生产上取值一致，
//     因此该匹配是可靠的。
//
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，执行期余额不足即时停用。
package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
)

const (
	// billingDisableTimeout 限定一次即时停用（含账号清单读取与写盘）的总时长。
	// 它独立于发起请求的上下文：请求 ctx 往往已接近超时或被宿主取消，
	// 若复用它，停用会静默失败，账号会继续留在路由里。
	// 停用发生在错误返回路径上，因此上限取小值，避免拖慢客户端收到错误的时间。
	billingDisableTimeout = 10 * time.Second

	// billingDisableCredit 是执行期停用时写入的阈值标记。
	// 上游 402 已经明确余额耗尽，等价于「低于硬禁用线」，因此沿用同一条线。
	billingDisableCredit = "0"
)

// isBillingExhausted 判断一个分类错误是否表示「余额耗尽」。
//
// 只认「账单类」分类：MiniMax 的 1008 经 errclass 归一为 ClassBilling，
// HTTP 402 也经同一内核归到 ClassBilling；其它 4xx/5xx 不在此列。
// [参数] err：分类错误，允许为 nil。
// [返回] true 表示本次失败应触发执行期停用。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，余额耗尽判定。
func isBillingExhausted(err *errclass.Error) bool {
	if err == nil {
		return false
	}
	return err.Class == errclass.ClassBilling
}

// disableAccountOnBillingExhausted 在上游报余额耗尽时立即停用本次使用的账号。
//
// 只处理登录授权账号：API Key 账号的 402 表示按量付费账户欠费，
// 写低积分归属标记会让它被当成「积分耗尽可自动恢复」的账号，而它没有签到通道。
//
// 上下文说明：停用使用独立的 m.workContext() 有界上下文，而不是发起请求的
// ctx——请求 ctx 往往已接近超时或被宿主取消，复用它会让停用静默失败。
//
// [参数] authID：本次执行使用的凭据 ID（宿主 auth.ID）；e：本次失败的分类错误。
// [返回] 是否已写盘停用。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增，执行期余额不足即时停用。
func (m *Manager) disableAccountOnBillingExhausted(authID string, e *errclass.Error) bool {
	// 1. 只有账单类失败才停用：401/500 等与账号余额无关，
	//    误停会把健康账号踢出路由且无法自动恢复。
	if !isBillingExhausted(e) {
		return false
	}
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	// 2. 用独立有界上下文执行：发起请求的 ctx 可能已超时或被取消。
	disableCtx, cancel := context.WithTimeout(m.workContext(), billingDisableTimeout)
	defer cancel()

	// 3. 用宿主完整账号清单定位物理凭据：entry.ID 与宿主 auth.ID 同源，
	//    路径取自条目本身，不靠文件名拼装。
	entries, err := m.minimaxAuthEntries(disableCtx)
	if err != nil {
		debugTrace("billing disable list failed auth_id=%s err=%v", authID, err)
		return false
	}
	var target *pluginapi.HostAuthFileEntry
	for i := range entries {
		if strings.TrimSpace(entries[i].ID) == authID {
			target = &entries[i]
			break
		}
	}
	if target == nil {
		debugTrace("billing disable target not found auth_id=%s", authID)
		return false
	}
	// 4. 路径必须是绝对路径且真实存在：虚拟或运行时账号没有可写的凭据文件。
	path := strings.TrimSpace(target.Path)
	if !filepath.IsAbs(path) {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		debugTrace("billing disable read failed auth_id=%s err=%v", authID, err)
		return false
	}
	// 5. 只停用登录授权账号：读物理凭据原文确认身份，而不是靠请求属性推断。
	if !isOAuthRecord(readAuthRecord(path)) {
		return false
	}
	// 6. 已被停用的账号不重复写盘：其它机制的停用不归本机制接管。
	if authDisabledFromJSON(raw) {
		return false
	}
	if err := m.disableForLowCredits(disableCtx, *target, billingDisableCredit); err != nil {
		debugTrace("billing disable write failed auth_id=%s err=%v", authID, err)
		return false
	}
	debugTrace("billing disable applied auth_id=%s index=%s", authID, target.AuthIndex)
	return true
}
