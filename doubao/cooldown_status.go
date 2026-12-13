package main

import (
	"time"
)

// 本文件把失败冷却状态整理成面板可直接展示的字段。
//
// 面板需要区分两种冷却，否则用户会把两件事看成一件：
//   - 失败冷却：插件按上游失败判据施加的运行期路由优化，到期自动恢复。
//   - 风控冷却：上游主动拦下该账号（人机验证 / 请求过频），需要人处理。

// cooldownScopeSnapshot 是一次冷却状态的对外快照。
type cooldownScopeSnapshot struct {
	// Seconds 是剩余冷却秒数；0 表示未冷却。
	Seconds int64
	// Scope 是冷却维度：account / model；未冷却时为空。
	Scope string
	// Model 是模型级冷却涉及的模型；账号级冷却时为空。
	Model string
}

// cooldownSnapshotOf 汇总账号当前生效的冷却状态。
//
// 账号级冷却优先：它覆盖该账号的全部模型，面板展示模型级信息会误导用户。
// 账号未在冷却时再看模型级，取剩余时间最长的一条。
// [参数] authID: 账号标识。
// [返回] 冷却状态快照。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，冷却状态汇总。
func cooldownSnapshotOf(authID string) cooldownScopeSnapshot {
	key := cooldownKeyOf(authID)
	if key == "" {
		return cooldownScopeSnapshot{}
	}
	now := time.Now()

	cooldownMu.Lock()
	defer cooldownMu.Unlock()
	state := cooldownStates[key]
	if state == nil {
		return cooldownScopeSnapshot{}
	}
	if state.CooldownUntil.After(now) {
		return cooldownScopeSnapshot{
			Seconds: int64(state.CooldownUntil.Sub(now).Seconds()),
			Scope:   "account",
		}
	}
	var longest time.Duration
	longestModel := ""
	for name, modelState := range state.Models {
		if !modelState.CooldownUntil.After(now) {
			continue
		}
		if remaining := modelState.CooldownUntil.Sub(now); remaining > longest {
			longest = remaining
			longestModel = name
		}
	}
	if longest <= 0 {
		return cooldownScopeSnapshot{}
	}
	return cooldownScopeSnapshot{
		Seconds: int64(longest.Seconds()),
		Scope:   "model",
		Model:   longestModel,
	}
}

// cooldownSecondsOf 返回账号的失败冷却剩余秒数。
// [参数] authID: 账号标识。
// [返回] 剩余秒数；未冷却时返回 0。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，面板展示冷却剩余时长。
func cooldownSecondsOf(authID string) int64 {
	return cooldownSnapshotOf(authID).Seconds
}

// cooldownScopeOf 返回账号的失败冷却维度标签。
// [参数] authID: 账号标识。
// [返回] account / model；未冷却时返回空串。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，面板展示冷却维度。
func cooldownScopeOf(authID string) string {
	return cooldownSnapshotOf(authID).Scope
}

// cooldownModelOf 返回账号模型级冷却涉及的模型。
// [参数] authID: 账号标识。
// [返回] 模型名；非模型级冷却时返回空串。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，面板展示冷却模型。
func cooldownModelOf(authID string) string {
	return cooldownSnapshotOf(authID).Model
}
