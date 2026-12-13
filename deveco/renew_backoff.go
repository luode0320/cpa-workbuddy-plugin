package main

import (
	"strings"
	"sync"
	"time"
)

// 续期退避的时长阶梯。
const (
	// renewBackoffBase 是首次续期失败后的退避基数。
	renewBackoffBase = 5 * time.Minute
	// renewBackoffMax 是退避时长上限。
	renewBackoffMax = 30 * time.Minute
	// renewBackoffSafetyMargin 是贴齐到期时间时预留的安全余量。
	//
	// 余量太短会让续期撞上过期，太长会让凭据提前失效。
	renewBackoffSafetyMargin = 5 * time.Minute
)

var (
	// renewBackoffMu 保护续期失败计数与尝试时刻。
	renewBackoffMu sync.Mutex
	// renewBackoffFailures 记录每个凭据的连续续期失败次数。
	renewBackoffFailures = map[string]int{}
	// renewBackoffAttempts 记录每个凭据最后一次真正打上游的续期时刻。
	renewBackoffAttempts = map[string]time.Time{}
)

// renewBackoffKey 生成退避表的键。
//
// [参数] authID 凭据标识。
// [返回] string：退避键。
// 最近修改时间：2026-12-13 22:25:00；改动原因：新增续期退避。
func renewBackoffKey(authID string) string {
	return authID
}

// renewBackoffDuration 按连续失败次数计算下次续期的间隔。
//
// [参数] strikes 连续失败次数。
// [返回] time.Duration：退避后的间隔。
// 最近修改时间：2026-12-13 22:25:00；改动原因：新增续期退避。
func renewBackoffDuration(strikes int) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	duration := renewBackoffBase * time.Duration(strikes)
	if duration > renewBackoffMax {
		return renewBackoffMax
	}
	return duration
}

// recordRenewFailure 记录一次续期失败并返回退避时长。
//
// [参数] authID 凭据标识。
// [返回] time.Duration：本次退避时长。
// 最近修改时间：2026-12-13 22:25:00；改动原因：新增续期退避。
func recordRenewFailure(authID string) time.Duration {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	defer renewBackoffMu.Unlock()
	renewBackoffFailures[key]++
	return renewBackoffDuration(renewBackoffFailures[key])
}

// clearRenewFailure 清零某个凭据的续期失败计数。
//
// [参数] authID 凭据标识。
// [返回] 无。
// 最近修改时间：2026-12-13 23:30:00；改动原因：新增续期退避闸门，成功后清掉尝试时刻。
func clearRenewFailure(authID string) {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	delete(renewBackoffFailures, key)
	delete(renewBackoffAttempts, key)
	renewBackoffMu.Unlock()
}

// renewBackoffStrikes 返回某个凭据当前的连续失败次数。
//
// [参数] authID 凭据标识。
// [返回] int：连续失败次数。
// 最近修改时间：2026-12-13 22:25:00；改动原因：新增续期退避。
func renewBackoffStrikes(authID string) int {
	key := renewBackoffKey(authID)
	renewBackoffMu.Lock()
	defer renewBackoffMu.Unlock()
	return renewBackoffFailures[key]
}

// refreshAuthID 取凭据在退避表里的稳定标识。
//
// 用凭据文件名口径，与宿主下发的 AuthID 对齐。
//
// [参数] sa 解析后的凭据。
// [返回] string：凭据标识；取不到时为空串。
// 最近修改时间：2026-12-13 22:35:00；改动原因：新增续期退避。
func refreshAuthID(sa *storedAuth) string {
	if sa == nil {
		return ""
	}
	uid := strings.TrimSpace(sa.Account.UID)
	if uid == "" {
		return ""
	}
	return authFilePrefix + uid + ".json"
}
