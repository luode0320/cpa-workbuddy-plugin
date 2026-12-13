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
// [参数] req 宿主执行请求；err 本次执行错误，nil 表示成功。
// [返回] 无。
// 最近修改时间：2026-12-13 22:10:00；改动原因：新增模型级冷却接线。
func recordExecutorOutcome(req pluginapi.ExecutorRequest, err error) {
	authID := executorAuthID(req)
	model := strings.TrimSpace(req.Model)
	if authID == "" || model == "" {
		return
	}
	if err == nil {
		clearModelCooldown(authID, model)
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
