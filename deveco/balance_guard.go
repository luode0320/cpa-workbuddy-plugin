package main

import (
	"encoding/json"
	"strings"
	"time"
)

// 余额守卫的自有顶层键。
const (
	// balanceGuardStateKey 记录余额守卫的判定归属。
	balanceGuardStateKey = "deveco_balance_guard"
)

// 余额守卫的判定结果。
const (
	// balanceStateUnknown 表示余额未知：快照缺失、不可用或没有有效额度池。
	balanceStateUnknown = "unknown"
	// balanceStateExhausted 表示额度已耗尽。
	balanceStateExhausted = "exhausted"
	// balanceStateAvailable 表示额度可用。
	balanceStateAvailable = "available"
)

// balanceGuardMarker 是插件在凭据里留下的归属指纹。
type balanceGuardMarker struct {
	// State 是判定结果。
	State string
	// ExhaustedAt 是判定为耗尽的时刻。
	ExhaustedAt time.Time
	// DisabledByBalanceGuard 表示禁用由余额守卫置下，可自动恢复。
	DisabledByBalanceGuard bool
}

// balanceGuardMarkerValue 返回归属指纹的落盘形态。
//
// [参数] marker 归属指纹。
// [返回] map[string]any：可 JSON 序列化的指纹。
// 最近修改时间：2026-12-13 19:50:00；改动原因：新增余额守卫归属标记。
func balanceGuardMarkerValue(marker balanceGuardMarker) map[string]any {
	value := map[string]any{
		"state":    marker.State,
		"disabled": marker.DisabledByBalanceGuard,
	}
	if !marker.ExhaustedAt.IsZero() {
		value["exhausted_at"] = marker.ExhaustedAt.UTC().Format(time.RFC3339)
	}
	return value
}

// evaluateBalanceState 判定一份配额快照的余额状态。
//
// [参数] snapshot 配额快照。
// [返回] string：判定结果，取值为 balanceState* 之一。
// 最近修改时间：2026-12-13 19:50:00；改动原因：新增余额耗尽判据。
//
// 判据：账号级 userHourly 折叠池中存在任一池「有额度且已用尽」即判耗尽。
// 快照缺失、池不可用或没有有效额度池时判未知：未知不动账号，
// 避免把一次查询失败误判成额度耗尽。
//
// 总额为零的池不算有效额度池：上游把没有额度配置的模型也列进 usage，
// 把它当可用会让「一个池都没有」被误判成额度正常。
func evaluateBalanceState(snapshot *quotaSnapshot) string {
	if snapshot == nil || !snapshot.Enabled {
		return balanceStateUnknown
	}
	valid := false
	for _, pool := range snapshot.Models {
		if pool.Total <= 0 {
			continue
		}
		valid = true
		if pool.Remaining <= 0 {
			return balanceStateExhausted
		}
	}
	if !valid {
		return balanceStateUnknown
	}
	return balanceStateAvailable
}

// balanceExhausted 判断快照是否判定为额度耗尽。
//
// [参数] snapshot 配额快照。
// [返回] bool：是否耗尽。
// 最近修改时间：2026-12-13 19:50:00；改动原因：新增余额耗尽判据。
func balanceExhausted(snapshot *quotaSnapshot) bool {
	return evaluateBalanceState(snapshot) == balanceStateExhausted
}

// markerStateFromRaw 从凭据原文读出余额守卫归属指纹。
//
// [参数] raw 凭据 JSON 原文。
// [返回] balanceGuardMarker：归属指纹；没有指纹时为零值。
// 最近修改时间：2026-12-13 19:50:00；改动原因：新增余额守卫归属标记。
func markerStateFromRaw(raw []byte) balanceGuardMarker {
	marker := balanceGuardMarker{}
	var probe struct {
		Guard map[string]any `json:"deveco_balance_guard"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return marker
	}
	if probe.Guard == nil {
		return marker
	}
	if state, ok := probe.Guard["state"].(string); ok {
		marker.State = strings.TrimSpace(state)
	}
	if disabled, ok := probe.Guard["disabled"].(bool); ok {
		marker.DisabledByBalanceGuard = disabled
	}
	if exhaustedAt, ok := probe.Guard["exhausted_at"].(string); ok {
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(exhaustedAt)); err == nil {
			marker.ExhaustedAt = parsed
		}
	}
	return marker
}
