package main

import (
	"strings"
	"sync"
	"time"
)

// 模型级冷却的时长阶梯。
const (
	// modelCooldownBase 是首次失败的冷却时长。
	modelCooldownBase = 60 * time.Second
	// modelCooldownMax 是冷却时长上限。
	modelCooldownMax = 10 * time.Minute
	// modelCooldownMaxEntries 是冷却表容量上限。
	modelCooldownMaxEntries = 512
)

// modelCooldownEntry 是一个账号与模型的冷却记录。
type modelCooldownEntry struct {
	// Until 是冷却结束时刻。
	Until time.Time
	// Strikes 是连续失败次数，决定下一次冷却时长。
	Strikes int
}

var (
	// modelCooldownMu 保护模型冷却表。
	modelCooldownMu sync.Mutex
	// modelCooldowns 按「账号 × 模型」保存冷却状态。
	modelCooldowns = map[string]modelCooldownEntry{}
)

// modelCooldownKey 生成冷却表的键。
//
// [参数] authID 账号标识；model 归一化后的模型名。
// [返回] string：冷却键。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func modelCooldownKey(authID, model string) string {
	return strings.TrimSpace(authID) + "|" + normalizeCooldownModel(model)
}

// normalizeCooldownModel 归一化模型名，使同一模型的不同写法落到同一个冷却项。
//
// [参数] model 原始模型名。
// [返回] string：归一化模型名。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func normalizeCooldownModel(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

// markModelCooldown 记录一次模型级失败并返回冷却时长。
//
// [参数] authID 账号标识；model 模型名。
// [返回] time.Duration：本次冷却时长。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func markModelCooldown(authID, model string) time.Duration {
	if !currentConfig().modelCooldownEnabled() {
		return 0
	}
	key := modelCooldownKey(authID, model)
	modelCooldownMu.Lock()
	defer modelCooldownMu.Unlock()
	entry := modelCooldowns[key]
	entry.Strikes++
	duration := modelCooldownDuration(entry.Strikes)
	entry.Until = time.Now().Add(duration)
	modelCooldowns[key] = entry
	pruneModelCooldownsLocked()
	return duration
}

// modelCooldownDuration 按连续失败次数计算冷却时长。
//
// [参数] strikes 连续失败次数。
// [返回] time.Duration：冷却时长。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func modelCooldownDuration(strikes int) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	duration := modelCooldownBase * time.Duration(strikes)
	if duration > modelCooldownMax {
		return modelCooldownMax
	}
	return duration
}

// isModelCoolingDown 判断账号与模型是否正在冷却。
//
// [参数] authID 账号标识；model 模型名。
// [返回] bool：是否冷却中。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func isModelCoolingDown(authID, model string) bool {
	if !currentConfig().modelCooldownEnabled() {
		return false
	}
	if strings.TrimSpace(authID) == "" || strings.TrimSpace(model) == "" {
		return false
	}
	key := modelCooldownKey(authID, model)
	modelCooldownMu.Lock()
	defer modelCooldownMu.Unlock()
	entry, ok := modelCooldowns[key]
	if !ok {
		return false
	}
	if time.Now().After(entry.Until) {
		delete(modelCooldowns, key)
		return false
	}
	return true
}

// clearModelCooldown 清除账号与模型的冷却状态。
//
// [参数] authID 账号标识；model 模型名。
// [返回] 无。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
func clearModelCooldown(authID, model string) {
	key := modelCooldownKey(authID, model)
	modelCooldownMu.Lock()
	delete(modelCooldowns, key)
	modelCooldownMu.Unlock()
}

// pruneModelCooldownsLocked 清理过期冷却项并控制表容量。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:25:00；改动原因：新增模型级冷却。
//
// 调用方必须已持有 modelCooldownMu。
func pruneModelCooldownsLocked() {
	now := time.Now()
	for key, entry := range modelCooldowns {
		if now.After(entry.Until) {
			delete(modelCooldowns, key)
		}
	}
	if len(modelCooldowns) <= modelCooldownMaxEntries {
		return
	}
	for key := range modelCooldowns {
		if len(modelCooldowns) <= modelCooldownMaxEntries {
			return
		}
		delete(modelCooldowns, key)
	}
}
