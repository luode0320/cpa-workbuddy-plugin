package main

import (
	"context"
	"sync"
	"time"
)

// 插件自主续期循环（2026-12-14）。
//
// 为什么需要这个循环，而不是只靠宿主来问：
//  1. 宿主 refresh 成功后会把 NextRefreshAfter 清零，下一轮重新回到
//     metadata 的 refresh_interval_seconds，插件单次下发的调度时刻长程失效；
//  2. 宿主的 401 应急续期与定时调度在插件侧收到的请求完全一样，
//     插件无法区分「该续」与「救急」，只有插件自己记账才分得清。
//
// 口径与 traework/workbuddy 同款：每小时一个判定点，
// 距上次成功续期满 7 小时（8 小时承诺间隔 − 1 小时判定粒度）就真换票，
// 因此实际换票间隔稳定落在 [7h, 8h]，满足「每 8 小时至少主动续一次」的红线。

// renewLoopTickInterval 是循环的 tick 间隔。
//
// tick 粒度取 1 分钟，判定点取小时：判定点用小时对齐，
// 保证同一小时内只判定一次，不会在分钟之间重复触发。
const renewLoopTickInterval = 1 * time.Minute

var (
	// renewLoopMu 保护续期循环的运行态。
	renewLoopMu sync.Mutex
	// renewLoopCancel 是当前续期循环的取消函数。
	renewLoopCancel context.CancelFunc
	// renewLoopGeneration 是续期循环世代号，用于让旧循环自然退出。
	renewLoopGeneration uint64
	// renewLoopLastSlot 记录上一次判定过的槽位，避免同一小时重复判定。
	renewLoopLastSlot renewLoopSlot
)

// renewLoopSlot 是续期判定的槽位（本地日期 + 小时）。
//
// 用槽位而不是纯时间戳，是为了让「每小时判定一次」这件事在重启后仍然成立：
// 进程重启后槽位归零，第一个 tick 会判定一次，之后按槽位推进。
type renewLoopSlot struct {
	day  int
	hour int
}

// startRenewLoop 启动续期循环。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，续期循环启动入口。
//
// 热重载会让旧实例的循环继续跑，世代号让旧循环在下一次唤醒时自行退出，
// 不依赖宿主一定会下发 quiesce。
func startRenewLoop() {
	renewLoopMu.Lock()
	defer renewLoopMu.Unlock()
	if renewLoopCancel != nil {
		renewLoopCancel()
		renewLoopCancel = nil
	}
	generation := renewLoopGeneration + 1
	renewLoopGeneration = generation
	ctx, cancel := context.WithCancel(context.Background())
	renewLoopCancel = cancel
	go runRenewLoop(ctx, generation)
}

// stopRenewLoop 停止续期循环。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，续期循环停止入口。
func stopRenewLoop() {
	renewLoopMu.Lock()
	defer renewLoopMu.Unlock()
	if renewLoopCancel != nil {
		renewLoopCancel()
		renewLoopCancel = nil
	}
	renewLoopGeneration++
}

// runRenewLoop 按分钟 tick、每小时判定一次续期。
//
// [参数] ctx 上下文；generation 本次循环的世代号。
// [返回] 无。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，续期循环主体。
func runRenewLoop(ctx context.Context, generation uint64) {
	ticker := time.NewTicker(renewLoopTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !renewLoopCurrent(generation) {
			return
		}
		// 实例守卫：热重载后旧实例不会收到 plugin.shutdown，
		// goroutine 会一直跑到进程结束。旧实例继续续期等于同一批账号被重复换票。
		if !activeInstanceIsCurrent() {
			logWarn("renew loop stopped: superseded by newer instance", map[string]any{
				"version": pluginVersion,
			})
			return
		}
		now := time.Now()
		slot, due := renewDueInSlot(now, renewLoopLastSlotSnapshot())
		if !due {
			continue
		}
		setRenewLoopLastSlot(slot)
		renewAllCredentials(now, false)
	}
}

// renewLoopCurrent 判断本次循环是否仍是当前世代。
//
// [参数] generation 世代号。
// [返回] bool：是否为当前世代。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，世代号判定。
func renewLoopCurrent(generation uint64) bool {
	renewLoopMu.Lock()
	defer renewLoopMu.Unlock()
	return generation == renewLoopGeneration
}

// renewDueInSlot 判断当前时刻是否该做一轮续期判定。
//
// [参数] now 当前时间；last 上一次判定的槽位。
// [返回] renewLoopSlot 本轮应记下的槽位；bool 表示本轮需要判定。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，按小时槽位判定续期轮次。
func renewDueInSlot(now time.Time, last renewLoopSlot) (renewLoopSlot, bool) {
	slot := renewLoopSlot{day: now.Day(), hour: now.Hour()}
	if slot == last {
		return last, false
	}
	return slot, true
}

// renewLoopLastSlotSnapshot 读取上一次判定过的槽位。
//
// [参数] 无。
// [返回] renewLoopSlot：上一次判定的槽位。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，槽位读写加锁封装。
func renewLoopLastSlotSnapshot() renewLoopSlot {
	renewLoopMu.Lock()
	defer renewLoopMu.Unlock()
	return renewLoopLastSlot
}

// setRenewLoopLastSlot 记录本轮判定过的槽位。
//
// [参数] slot 本轮槽位。
// [返回] 无。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，槽位读写加锁封装。
func setRenewLoopLastSlot(slot renewLoopSlot) {
	renewLoopMu.Lock()
	renewLoopLastSlot = slot
	renewLoopMu.Unlock()
}

// renewAllCredentials 对全部凭据跑一轮续期判定。
//
// force=true 时忽略 keepaliveDue 判定，全部真换票（手动「保号刷新」语义）。
//
// [参数] now 本轮判定时刻；force 是否强制全量换票。
// [返回] int：本轮真正换票的账号数。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，续期轮次的主流程。
func renewAllCredentials(now time.Time, force bool) int {
	entries, err := hostAuthList()
	if err != nil {
		logWarn("renew list failed", map[string]any{
			"error": truncate(err.Error(), 200),
		})
		return 0
	}
	refreshed := 0
	for _, entry := range entries {
		sa, errGet := credentialsForAuth(entry.AuthIndex)
		if errGet != nil || sa == nil {
			continue
		}
		if !force && !keepaliveDue(sa, now) {
			continue
		}
		if renewOneCredential(entry.AuthIndex, sa) {
			refreshed++
		}
	}
	if refreshed > 0 {
		logInfo("renew round done", map[string]any{
			"refreshed": refreshed,
			"total":     len(entries),
			"force":     force,
		})
	}
	return refreshed
}

// renewOneCredential 对单个凭据执行一次换票。
//
// 换票成功后把 refreshed_at 落盘：主动续期判定依赖它，
// 不落盘则每轮都判成「从未续期过」，实际间隔退化成一个判定粒度。
//
// [参数] authIndex 凭据索引；sa 已解析的凭据。
// [返回] bool：true 表示换票成功并已落盘。
// 最近修改时间：2026-12-14 05:50:00；改动原因：新增，单账号换票与落盘。
func renewOneCredential(authIndex string, sa *storedAuth) bool {
	authID := refreshAuthID(sa)
	if allowed, remaining := renewAttemptGate(authID); !allowed {
		logInfo("renew deferred by backoff gate", map[string]any{
			"auth_id":   authID,
			"remaining": remaining.String(),
		})
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	markRenewAttempt(authID)
	if err := newClient(currentConfig()).refreshCredential(ctx, sa); err != nil {
		recordRenewFailure(authID)
		logWarn("renew failed", map[string]any{
			"auth_id": authID,
			"error":  truncate(err.Error(), 200),
		})
		return false
	}
	clearRenewFailure(authID)
	if err := persistRenewedCredential(authIndex, sa); err != nil {
		logWarn("renew persist failed", map[string]any{
			"auth_id": authID,
			"error":   truncate(err.Error(), 200),
		})
		return false
	}
	return true
}

