package main

import (
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// recordExecutorOutcome 记录一次执行结果对模型级冷却的影响。
//
// 成功一次即清零该「账号 × 模型」的失败计数；
// 模型级失败按阶梯拉长冷却；账号级失败不进冷却表——
// 账号的问题是凭据与额度，不是某个模型不可用。
//
// 网关级 5xx 单独处置：它不记到任何具体账号或模型，只拉全局闸门（cooldown_global.go）。
// 依据是 0.4.2 的生产实测：同账号同模型 5 次连续成功，换账号立刻 502，
// 45 秒后同一账号又成功 —— 502 是时间窗口性的网关故障，与哪个账号无关。
//
// [参数] req 宿主执行请求；err 本次执行错误，nil 表示成功。
// [返回] 无。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增模型级冷却接线。
func recordExecutorOutcome(req pluginapi.ExecutorRequest, err error) {
	authID := executorAuthID(req)
	model := strings.TrimSpace(req.Model)
	if err == nil {
		// 任一请求成功即证明上游此刻可用：模型级冷却与全局闸门一起清零，
		// 否则闸门阶梯会跨过整段健康期继续累加。
		clearGlobalTransient()
		if authID == "" || model == "" {
			return
		}
		clearModelCooldown(authID, model)
		return
	}
	if isGlobalTransientFailure(err) {
		recordGlobalTransientOutcome(err, authID, model)
		return
	}
	if authID == "" || model == "" {
		return
	}
	switch classifyFailure(err) {
	case failureClassModel, failureClassTransient:
	default:
		return
	}
	duration := markModelCooldown(authID, model)
	if duration <= 0 {
		return
	}
	logInfo("model marked as cooling down", map[string]any{
		"model":    model,
		"duration": duration.String(),
	})
}

// recordGlobalTransientOutcome 记录一次网关级瞬态失败。
//
// 502 这类故障对整池账号同时成立（同账号 45 秒后即恢复），
// 因此只拉全局闸门、不记到具体「账号 × 模型」上。
// 旧实现把它记到单个组合上，冷却一结束该账号就重新回到候选集、再被打一次 502，
// 于是每失败一次就多冻一个组合，用户侧看到「一个一个账号轮流冷却」。
//
// [参数] err 上游返回的错误；authID 账号标识；model 模型名。
// [返回] 无。
// 最近修改时间：2026-12-21 21:10:00；改动原因：502 改为全局瞬时限流，不再冻单个账号模型。
func recordGlobalTransientOutcome(err error, authID, model string) {
	duration := markGlobalTransient(err)
	if duration <= 0 {
		return
	}
	logWarn("upstream gateway transient, global cooldown armed", map[string]any{
		"status":   upstreamStatusFromError(err),
		"model":    model,
		"auth_id":  authID,
		"duration": duration.String(),
	})
}

// executorAuthID 取本次执行使用的凭据标识。
//
// 宿主下发的 AuthID 是凭据文件名（含 .json），与冷却表的键口径一致。
//
// [参数] req 宿主执行请求。
// [返回] string：凭据标识；取不到时为空串。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增模型级冷却接线。
func executorAuthID(req pluginapi.ExecutorRequest) string {
	if id := strings.TrimSpace(req.AuthID); id != "" {
		return id
	}
	return strings.TrimSpace(req.AuthAttributes["id"])
}

// cooldownRemaining 返回当前仍在冷却中的剩余时长。
//
// [参数] authID 账号标识；model 模型名。
// [返回] time.Duration：剩余冷却时长；不在冷却中时为 0。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增模型级冷却接线。
func cooldownRemaining(authID, model string) time.Duration {
	modelCooldownMu.Lock()
	defer modelCooldownMu.Unlock()
	entry, ok := modelCooldowns[modelCooldownKey(authID, model)]
	if !ok {
		return 0
	}
	remaining := time.Until(entry.Until)
	if remaining <= 0 {
		return 0
	}
	return remaining
}
