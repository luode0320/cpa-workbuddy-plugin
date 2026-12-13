package main

import (
	"context"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// checkAllAccountBalances 逐个账号检查余额并同步禁用状态。
//
// [参数] ctx 上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:35:00；改动原因：新增余额轮询器。
func checkAllAccountBalances(ctx context.Context) {
	entries, err := hostAuthList()
	if err != nil {
		logWarn("balance check failed to list credentials", map[string]any{
			"error": truncate(err.Error(), 200),
		})
		return
	}
	for _, entry := range entries {
		if !isDevEcoAuthEntry(entry) {
			continue
		}
		checkOneAccountBalance(ctx, entry)
	}
}

// checkOneAccountBalance 检查单个账号的余额并同步禁用状态。
//
// 单个账号的异常不得中断整轮扫描：这里逐个吞掉错误并继续下一个。
//
// [参数] ctx 上下文；entry 宿主凭据条目。
// [返回] 无。
// 最近修改时间：2026-12-13 21:35:00；改动原因：新增余额轮询器。
func checkOneAccountBalance(ctx context.Context, entry pluginapi.HostAuthFileEntry) {
	record, err := hostAuthGetRecord(entry.AuthIndex)
	if err != nil {
		logWarn("balance check failed to read credential", map[string]any{
			"auth_index": entry.AuthIndex,
			"error":      truncate(err.Error(), 200),
		})
		return
	}
	if len(record.JSON) == 0 {
		return
	}
	marker := markerStateFromRaw(record.JSON)
	sa, errParse := parseStored(record.JSON)
	if errParse != nil {
		return
	}
	snapshot, errQuota := newClient(currentConfig()).fetchQuota(ctx, sa)
	if errQuota != nil {
		logWarn("balance check failed to fetch quota", map[string]any{
			"auth_index": entry.AuthIndex,
			"error":      truncate(errQuota.Error(), 200),
		})
		return
	}
	// 轮询拿到最新配额后顺带写入持久化快照。
	recordQuotaSnapshot(entry.AuthIndex, snapshot)
	if errPersist := persistQuotaSnapshot(); errPersist != nil {
		logWarn("quota snapshot persist failed", map[string]any{
			"auth_index": entry.AuthIndex,
			"error":      truncate(errPersist.Error(), 200),
		})
	}
	state := evaluateBalanceState(snapshot)
	if state == balanceStateUnknown {
		return
	}
	syncAccountBalanceState(balanceSyncParams{Record: record, Marker: marker, State: state})
}

// balanceSyncParams 是把余额判定同步到禁用状态的全部输入。
type balanceSyncParams struct {
	// Record 是宿主凭据记录。
	Record *rpcHostAuthGetResponse
	// Marker 是当前归属指纹。
	Marker balanceGuardMarker
	// State 是余额判定结果。
	State string
}

// syncAccountBalanceState 把余额判定同步到账号的禁用状态。
//
// 手动禁用优先：账号被人工禁用且没有插件归属指纹时，插件不动它。
//
// [参数] params 同步禁用状态的全部输入。
// [返回] 无。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增余额轮询器。
func syncAccountBalanceState(params balanceSyncParams) {
	record := params.Record
	marker := params.Marker
	if record == nil {
		return
	}
	shouldDisable := params.State == balanceStateExhausted
	if !shouldDisable && !marker.DisabledByBalanceGuard {
		return
	}
	if !ensureActiveInstanceBeforeWrite() {
		return
	}
	writeResult, err := applyBalanceState(balanceWriteParams{Path: record.Path, Raw: record.JSON, Disabled: shouldDisable})
	if err != nil {
		logWarn("balance write failed", map[string]any{
			"name":  record.Name,
			"error": truncate(err.Error(), 200),
		})
		return
	}
	if !writeResult.Changed {
		return
	}
	if err := setHostAuthDisabled(hostAuthStatusParams{Name: record.Name, AuthIndex: record.AuthIndex, Disabled: shouldDisable}); err != nil {
		if err == errCPAManagementNotConfigured {
			logInfo("balance state changed without management api sync", map[string]any{
				"name":     record.Name,
				"disabled": shouldDisable,
			})
			return
		}
		logWarn("balance management api sync failed", map[string]any{
			"name":     record.Name,
			"disabled": shouldDisable,
			"error":    truncate(err.Error(), 200),
		})
		return
	}
	logInfo("balance state changed", map[string]any{
		"name":     record.Name,
		"disabled": shouldDisable,
	})
}
