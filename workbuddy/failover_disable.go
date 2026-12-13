// failover_disable.go 承载「本机制拥有的 auth 文档顶层键」的解析与搬运。
//
// 2026-12-13 整体退役写盘禁用与禁用探活：本文件原先把「账号上游失败」落成宿主
// 认识的禁用状态（写盘 `disabled: true`），并靠每 10 分钟一轮的禁用探活裁决恢复。
// 该链路已整体退役，原因见 accountFailover.go 文件头。
//
// 本文件保留的部分：
//   - parseFailoverAuthDoc：解析本机制关心的顶层键（归属判据 permanent /
//     manual / exhausted / low_credit 的互不干扰仍依赖它）；
//   - 标记搬运（carryFailoverKeysIntoMetadata / failoverMarkersFromMap /
//     failoverMarkersFromJSON / putFailoverMarkersIntoExtra）：宿主重建 auth 文档
//     时只保留白名单键，permanent 标记不在白名单里，不搬运就会被抹掉；
//   - failoverDocLock：permanent 标记写盘仍需要按物理文档串行化。
//
// 与既有 `manual_disable` / `exhausted_disable` / `low_credit_disable` 的边界
// （本文件最重要的约束）：本机制只认领自己写的标记，从不覆盖也不解除其它机制
// 的禁用。归属判据随本文件的删除而收敛到 credit_disable.go 等既有流程。
//
// 最近修改时间：2026-10-21；改动原因：新增，并改为与阶梯冷却双写。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用与探活，保留标记解析与搬运。
package main

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"
)

const (
	// failoverConfirmTimeout 是写盘后等待宿主吸收该状态的时限。watcher 无去抖，
	// 正常毫秒级完成；超时说明宿主侧没读到这个状态（路径异常、文件不在监听目录、
	// 或该记录根本没有物理文件），必须告警——否则「写了就算禁了」会把失效隐藏起来。
	failoverConfirmTimeout = 3 * time.Second

	// failoverPermanentKey 标记「账号级永久封禁」：上游明确返回 11140 时写入。
	//
	// 2026-12-13 退役写盘禁用后，它不再与 failover_disable 配对出现，而是独立
	// 表达「凭据已被上游封死」这一硬事实。路由排除由 permanent_ban.go 承担，
	// 本键只负责跨宿主回写存活（宿主重建 auth 文档时只保留白名单键）。
	// 2026-11-09 生产实测：被封禁账号 33d23f97 在 60 分钟内被探活 66 次，
	// 全部返回 403 11140，纯属浪费上游调用。
	failoverPermanentKey = "failover_permanent"
)

var (
	// 宿主读写注入点：生产路径使用真实实现，单测替换为内存假宿主。
	// 与 active_ping.go 的 sendActivePingWorkbuddyFn 保持同一种注入形态。
	failoverNowFn          = time.Now
	failoverWaitConfirmed  = waitAuthDisabledState
	failoverListFn         = hostAuthList
	failoverGetPhysicalFn  = hostAuthGetPhysical
	failoverResolveIndexFn = resolveAuthIndexAndID
	failoverPersistFn      = persistAuthDirect

	// failoverDocLocksMu 保护 failoverDocLocks 这张按物理文档分片的锁表。
	failoverDocLocksMu sync.Mutex
	// failoverDocLocks 按 auth_index 分片串行化「读盘 → 判状态 → 写盘」这段
	// 读改写。permanent 标记写盘需要它：宿主重建 auth 文档会丢掉非白名单顶层键，
	// 同一账号可能有多个记账入口解析到同一个物理文件，不串行化会各写一次。
	failoverDocLocks = make(map[string]*sync.Mutex)
)

// failoverAuthDoc 是物理 auth 文档里与本机制相关的顶层状态快照。
type failoverAuthDoc struct {
	// disabled 是宿主路由判据读取的顶层 disabled 字段。
	disabled bool
	// failoverDisable 是本机制的所有权标记。
	failoverDisable bool
	// failoverModel 是禁用时写入的失败模型名。
	failoverModel string
	// manualDisable 是用户的禁用意图，恢复时必须让位，绝不解除。
	manualDisable bool
	// exhaustedDisable 是生命周期额度耗尽的自动禁用标记：由 4 小时签到
	// reconcile 在额度恢复时解除，本机制不得抢占它的恢复职责。
	exhaustedDisable bool
	// lowCreditDisable 是硬积分线的自动禁用标记：由积分分级检查负责恢复，
	// 同样不属于本机制。
	lowCreditDisable bool
	// permanent 标记上游账号级永久封禁（11140）：探活必须跳过。
	permanent bool
}

// parseFailoverAuthDoc 从物理 auth JSON 里取出本机制关心的顶层键。
// 解析失败按「全空」处理，让调用方走保守分支（不认领、不覆盖）。
// 额度耗尽禁用（exhausted_disable）无需单独识别：它不带本机制标记，
// 已被 doc.failoverDisable 这一道判据排除在外。
// [参数] raw：宿主返回的物理 auth JSON 原文。
// [返回] 顶层状态快照。
// 最近修改时间：2026-10-21；改动原因：新增。
func parseFailoverAuthDoc(raw []byte) failoverAuthDoc {
	var m struct {
		Disabled         bool   `json:"disabled"`
		FailoverDisable  bool   `json:"failover_disable"`
		FailoverModel    string `json:"failover_disable_model"`
		ManualDisable    bool   `json:"manual_disable"`
		ExhaustedDisable bool   `json:"exhausted_disable"`
		LowCreditDisable bool   `json:"low_credit_disable"`
		Permanent        bool   `json:"failover_permanent"`
	}
	_ = json.Unmarshal(raw, &m)
	return failoverAuthDoc{
		disabled:         m.Disabled,
		failoverDisable:  m.FailoverDisable,
		failoverModel:    strings.TrimSpace(m.FailoverModel),
		manualDisable:    m.ManualDisable,
		exhaustedDisable: m.ExhaustedDisable,
		lowCreditDisable: m.LowCreditDisable,
		permanent:        m.Permanent,
	}
}

// carryFailoverKeysIntoMetadata 把宿主交给我们读取的那份文档里的本机制键，并入
// 我们要回传给宿主的 AuthData.Metadata。
//
// 为什么必须回传：宿主吸收 auth 文件后，用它拿到的 StorageJSON + Metadata 反向
// 重建物理文档（auth_provider.go mergedStorageJSON / filestore SaveTokenToFile）。
// 那份 Metadata 来自本插件 auth.parse 的白名单（type/provider/logo/note/disabled），
// 本机制的键不在其中，于是宿主每次回存都会把它们抹掉；disabled 因为在白名单里反而
// 存活，结果账号停在「宿主永久禁用、探活却再也找不到标记」的死角。本地端到端实测
// 到该丢失（禁用写盘成功且被宿主吸收，数分钟后盘上只剩 disabled:true）。
//
// [参数] meta：待补全的 Metadata，可为 nil（此时不做任何事）；source：宿主交来的
// 文档，接受物理 JSON 原文（[]byte）或其 Metadata 映射。
// 最近修改时间：2026-10-22；改动原因：新增，让标记经宿主回存通道存活。
func carryFailoverKeysIntoMetadata(meta map[string]any, source any) {
	if meta == nil {
		return
	}
	var doc map[string]any
	switch v := source.(type) {
	case []byte:
		if err := json.Unmarshal(v, &doc); err != nil {
			return
		}
	case map[string]any:
		doc = v
	default:
		return
	}
	for key, value := range failoverMarkersFromMap(doc) {
		meta[key] = value
	}
}

// failoverMarkersFromMap 从任意 map（盘上 JSON 解析结果、宿主回传的 Metadata）里
// 取出本机制拥有的顶层键。
//
// 2026-12-13 退役写盘禁用后，本机制拥有的顶层键只剩 failover_permanent
// （账号级永久封禁）。它必须被搬运：宿主重建 auth 文档时只保留白名单键
// （type/provider/logo/note/disabled/auth/account），permanent 标记不在其中，
// 一旦被抹掉，被封账号就会在下次宿主回存后复活并重新接流量。
//
// [参数] doc：键值映射，可为 nil。
// [返回] 需要搬运的键值；不带本机制标记时返回 nil。
// 最近修改时间：2026-10-22；改动原因：抽出自 JSON 与 Metadata 共用的取键逻辑。
// 最近修改时间：2026-12-13；改动原因：改为搬运 permanent 标记。
func failoverMarkersFromMap(doc map[string]any) map[string]any {
	if doc == nil {
		return nil
	}
	if doc[failoverPermanentKey] != true {
		return nil
	}
	return map[string]any{failoverPermanentKey: true}
}

// failoverMarkersFromJSON 取出盘上已有的本机制顶层键，供白名单重建文档时搬运。
//
// 为什么必须搬运：lifecycle 的 disableAuth / syncAuthNote 走 buildAuthFileJSON
// （白名单重建，只输出固定几个键 + extra）。若账号正被本机制禁用，重建会把
// failover_disable 抹掉——号仍是 disabled，但探活循环按标记挑候选，从此再也找不到
// 它，账号就永久卡在禁用态（静默遗忘）。搬运这三个键是唯一防线。
//
// [参数] raw：物理 auth JSON 原文。
// [返回] 需要并入 extra 的键值；账号不属于本机制时返回 nil。
// 最近修改时间：2026-10-21；改动原因：新增，防止整文件重建抹掉禁用标记。
func failoverMarkersFromJSON(raw []byte) map[string]any {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return failoverMarkersFromMap(doc)
}

// putFailoverMarkersIntoExtra 把盘上已有的本机制键并入 extra 映射。
// [参数] extra：待补全的映射，可为 nil；raw：物理 auth JSON 原文。
// [返回] 合并后的映射（无标记时原样返回 extra）。
// 最近修改时间：2026-10-21；改动原因：新增。
func putFailoverMarkersIntoExtra(extra map[string]any, raw []byte) map[string]any {
	markers := failoverMarkersFromJSON(raw)
	if len(markers) == 0 {
		return extra
	}
	if extra == nil {
		extra = make(map[string]any, len(markers))
	}
	for k, v := range markers {
		extra[k] = v
	}
	return extra
}

// clearFailoverMarkersInDoc 从顶层键映射里删掉本机制的 permanent 标记。
//
// 只删自己的键，disabled 与其它顶层键一律不动：调用方明确只想清归属。
//
// [参数] doc：盘上 JSON 解析结果（原地修改）。
// [返回] true 表示确实删掉了至少一个键。
// 最近修改时间：2026-11-07；改动原因：新增，修复标记永不清除导致的探活死循环。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，只清 permanent 标记。
func clearFailoverMarkersInDoc(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	if _, ok := doc[failoverPermanentKey]; ok {
		delete(doc, failoverPermanentKey)
		return true
	}
	return false
}

// persistFailoverMarkersCleared 尽力把「本机制标记已解除」写回物理文档。
//
// 用途：用户在面板显式清除永久封禁标记后，必须把 failover_permanent 从盘上
// 一并抹掉，否则宿主下次回存重建文档时又会把它带回来。
//
// 写失败只记日志：标记清理是收敛性动作，失败最多让下一轮再清一次。
//
// [参数] phys：宿主交来的物理文档快照；nil 或不可解析时直接返回 false。
// [返回] true 表示盘上标记已清除。
// 最近修改时间：2026-11-07；改动原因：新增。
// 最近修改时间：2026-12-13；改动原因：改为承载 permanent 标记清理。
func persistFailoverMarkersCleared(phys *hostAuthPhysical) bool {
	if phys == nil || len(phys.JSON) == 0 {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(phys.JSON, &doc); err != nil || doc == nil {
		return false
	}
	if !clearFailoverMarkersInDoc(doc) {
		return true
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return false
	}
	if err := failoverPersistFn(phys.Name, phys.Path, "", raw); err != nil {
		log.Printf("[workbuddy] failover marker cleanup write failed: auth=%s err=%v", phys.Name, err)
		return false
	}
	return true
}

// confirmFailoverHostState 轮询宿主内存状态，确认这次写盘真的被吸收。
//
// 必须由调用方异步发起：宿主 watcher 正常是毫秒级，但 `host.auth.list` 一次 RPC
// 的代价与最长 3 秒的轮询绝不能压在正在失败的请求上——那会让「禁用」反而拖慢
// 用户等待。这里只做一件事：把「写了但宿主没读到」这一静默失效暴露到日志。
//
// wait 由调用方在派生子 goroutine 之前读取并传入，而不是在子 goroutine 里读全局
// 注入变量：否则单测在 Cleanup 里还原该变量时，会与仍在轮询的子 goroutine 形成
// 数据竞争（`go test -race` 实测报出）。
//
// [参数] wait：宿主状态确认函数；authIndex：宿主 auth_index；want：期望的 disabled 状态；
// authID、path：仅用于日志定位。
// [返回] true 表示宿主内存状态已与写入一致。
// 最近修改时间：2026-10-21；改动原因：注入函数改为参数传入，消除子 goroutine 的数据竞争。
func confirmFailoverHostState(wait func(string, bool, time.Duration) bool, authIndex string, want bool, authID, path string) bool {
	if !wait(authIndex, want, failoverConfirmTimeout) {
		log.Printf("[workbuddy] failover state NOT confirmed by host: want_disabled=%v auth=%s path=%s",
			want, authID, path)
		return false
	}
	return true
}

// failoverDocLock 取出（并按需创建）某个物理文档的读改写串行锁。
//
// 键用 auth_index 而不是账号标识：同一账号在宿主里可能以多种身份形态出现
// （文件名 ID、UID、auth_index），只有 auth_index 能唯一指向同一个物理文件。
//
// [参数] authIndex：宿主 auth_index，调用方保证非空。
// [返回] 该文档专属的互斥锁。
// 最近修改时间：2026-10-22；改动原因：新增，消除同一次失败的多入口重复写盘。
func failoverDocLock(authIndex string) *sync.Mutex {
	failoverDocLocksMu.Lock()
	defer failoverDocLocksMu.Unlock()
	lock, ok := failoverDocLocks[authIndex]
	if !ok {
		lock = &sync.Mutex{}
		failoverDocLocks[authIndex] = lock
	}
	return lock
}




























