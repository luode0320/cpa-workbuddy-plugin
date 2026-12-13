package main

import (
	"strings"
)

// balanceGuardEnabled 返回是否启用余额耗尽自动禁用与恢复。
//
// [参数] 无。
// [返回] bool：是否启用。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增余额守卫配置。
func (c featureConfig) balanceGuardEnabled() bool {
	if c.BalanceGuardEnabled == nil {
		return true
	}
	return *c.BalanceGuardEnabled
}

// balanceCheckIntervalSeconds 返回余额轮询周期。
//
// [参数] 无。
// [返回] int：秒数。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增余额守卫配置。
func (c featureConfig) balanceCheckIntervalSeconds() int {
	if c.BalanceCheckIntervalSecs == nil {
		return defaultBalanceCheckIntervalSecs
	}
	if *c.BalanceCheckIntervalSecs < minBalanceCheckIntervalSecs {
		return minBalanceCheckIntervalSecs
	}
	return *c.BalanceCheckIntervalSecs
}

// modelCooldownEnabled 返回是否启用模型级失败冷却。
//
// [参数] 无。
// [返回] bool：是否启用。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增模型冷却配置。
func (c featureConfig) modelCooldownEnabled() bool {
	if c.ModelCooldownEnabled == nil {
		return true
	}
	return *c.ModelCooldownEnabled
}

// cpaManagementURL 返回宿主管理 API 地址。
//
// [参数] 无。
// [返回] string：管理 API 地址，恒非空。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增禁用状态同步配置。
func (c featureConfig) cpaManagementURL() string {
	if v := strings.TrimSpace(c.CPAManagementURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultCPAManagementURL
}

// cpaManagementKey 返回宿主管理 API 密钥。
//
// [参数] 无。
// [返回] string：密钥；未配置时为空串。
// 最近修改时间：2026-12-13 20:10:00；改动原因：新增禁用状态同步配置。
func (c featureConfig) cpaManagementKey() string {
	return strings.TrimSpace(c.CPAManagementKey)
}
