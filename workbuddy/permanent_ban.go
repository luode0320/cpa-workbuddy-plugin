// permanent_ban.go 承载「账号级永久封禁」的唯一运行时判据。
//
// 背景（2026-12-13 退役写盘禁用）：上游返回 11140（request illegal + account
// blocked）表示凭据本身被封死，换模型、等冷却、重新登录都不会恢复。此前这条状态
// 只写在盘上 failover_permanent 标记里，路由排除依赖「禁用探活跳过它」——而禁用
// 探活已随写盘禁用整体退役，permanent 必须改由本文件承担。
//
// 取 A 语义（计划已裁定）：人工启用（宿主侧 disabled:false）后，插件侧 permanent
// 排除仍然保留，直到插件重启或用户显式清除。理由：11140 表示凭据被上游封死，
// 人工启用不会让它恢复；保留排除可避免反复打上游、反复白烧额度。风险是上游若
// 实际已解封，该号会被永久排除在插件路由外——因此面板提供「清除永久封禁标记」
// 入口供人工兜底。
//
// 与其它三类禁用归属的边界（不可误伤）：
//   - manual_disable：用户意图，插件永不解除、永不改写。
//   - exhausted_disable：额度耗尽，由 4 小时签到 reconcile 恢复，插件不抢占。
//   - low_credit_disable：积分分级恢复，插件不抢占。
//   - permanent（11140）：本文件认领，插件侧永久排除，等人工清除。
//
// 持久化由 failover_state.go 的 sidecar 承担（跨重启），本文件只保留内存集合
// 作为热路径快速判据：启动时从 sidecar 载入，命中 11140 时登记，账号删除时清除。
//
// 最近修改时间：2026-12-13；改动原因：新增，退役禁用探活后为 permanent 标记
// 建立独立且不依赖后台循环的路由排除通道。
package main

import (
	"strings"
	"sync"
)

var (
	// permanentBanMu 保护 permanentBanned 内存集合。
	permanentBanMu sync.RWMutex
	// permanentBanned 记录被上游账号级永久封禁的账号，键为归一化账号标识。
	// 它只是热路径快速判据，真相源是 failover_state.go 的 sidecar：
	// 插件热重载或进程重启后内存集合会由 sidecar 重新载入。
	permanentBanned = make(map[string]struct{})
)

// permanentBanKey 把账号标识归一化成永久封禁集合的键。
//
// 与冷却机制共用 normalizeFailoverKey，保证同一个账号在冷却判据与永久封禁判据
// 下得到同一个键——账号可能以 UID / auth.ID / auth_index 三种形态出现。
//
// 令牌形态被显式拒绝：sidecar 会落盘，凭据明文不该出现在那里；而令牌刷新即变，
// 天然不是稳定键（见 account_key.go 的口径说明）。拿不到稳定键时返回空串，
// 调用方据此放弃登记——宁可漏登记一个身份不明的账号，也不把凭据写进磁盘。
//
// [参数] authID：账号标识（可为文件名、UID、auth_index 任一形态）。
// [返回] 归一化后的键；输入为空或疑似令牌时返回空串。
// 最近修改时间：2026-12-13；改动原因：新增，并切断令牌形态入键。
func permanentBanKey(authID string) string {
	key := normalizeFailoverKey(authID)
	if key == "" {
		key = strings.TrimSpace(strings.ToLower(authID))
	}
	if !accountKeyAllowed(key) {
		return ""
	}
	return key
}

// markPermanentBanned 把账号登记进永久封禁内存集合。
//
// 同时写 sidecar，让该状态跨重启存活：永久封禁是硬事实，重启丢失会让被封账号
// 复活并反复消耗上游额度。
//
// [参数] authID：账号标识；model：触发封禁的上游模型名，可为空。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func markPermanentBanned(authID, model string) {
	key := permanentBanKey(authID)
	if key == "" {
		return
	}
	permanentBanMu.Lock()
	permanentBanned[key] = struct{}{}
	permanentBanMu.Unlock()
	failoverStateMarkPermanent(authID, model)
}

// clearPermanentBanned 清掉账号的永久封禁状态（内存 + sidecar）。
//
// 只在两种情形调用：账号被删除，或用户在面板显式清除永久封禁标记。
//
// sidecar 落盘失败会返回错误：内存集合已经清掉（路由排除已解除），但盘上
// 条目若没抹掉，插件下次重启会把它重新载入，被封账号再次被排除。用户显式
// 清除时必须能看到这个失败，不能让「点了没反应」被静默吞掉。
//
// [参数] authID：账号标识。
// [返回] sidecar 落盘错误；未命中条目时返回 nil。
// 最近修改时间：2026-12-13；改动原因：新增，落盘错误改为可观测。
func clearPermanentBanned(authID string) error {
	key := permanentBanKey(authID)
	if key == "" {
		return nil
	}
	permanentBanMu.Lock()
	delete(permanentBanned, key)
	permanentBanMu.Unlock()
	return failoverStateClearPermanent(authID)
}

// isPermanentBanned 判定账号是否处于永久封禁状态。
//
// 取 A 语义：人工启用不解除这里的排除，必须显式清除或重启插件。
//
// [参数] authID：账号标识。
// [返回] true 表示该账号被永久封禁，路由必须跳过。
// 最近修改时间：2026-12-13；改动原因：新增。
func isPermanentBanned(authID string) bool {
	key := permanentBanKey(authID)
	if key == "" {
		return false
	}
	permanentBanMu.RLock()
	_, ok := permanentBanned[key]
	permanentBanMu.RUnlock()
	if ok {
		return true
	}
	// 内存集合为空时回落到 sidecar：插件热重载后内存集合会由 sidecar 重新载入，
	// 但若载入尚未发生（首个请求早于载入），这里必须能直接读到真相源，
	// 否则被封账号会在第一次请求里被放行。
	return failoverStateIsPermanent(authID)
}

// permanentBanModel 返回账号被永久封禁时记录的模型名，供面板展示。
// [参数] authID：账号标识。
// [返回] 模型名；无记录时为空串。
// 最近修改时间：2026-12-13；改动原因：新增。
func permanentBanModel(authID string) string {
	entry, ok := failoverStateGet(authID)
	if !ok || !entry.Permanent {
		return ""
	}
	return entry.Model
}

// loadPermanentBansFromSidecar 在插件启动时把 sidecar 里的永久封禁条目载入内存集合。
//
// 必须在路由判据可用之前完成：否则重启后的第一个请求会放行一个被封账号。
// 由 main.go 的 init() 显式调用，不依赖任何后台循环——这正是退役探活后
// 「恢复不依赖后台循环」这一设计的落点。
//
// [参数] 无。
// [返回] 载入的条目数。
// 最近修改时间：2026-12-13；改动原因：新增。
func loadPermanentBansFromSidecar() int {
	ids := failoverStatePermanentIDs()
	if len(ids) == 0 {
		return 0
	}
	permanentBanMu.Lock()
	for _, key := range ids {
		permanentBanned[key] = struct{}{}
	}
	permanentBanMu.Unlock()
	return len(ids)
}
