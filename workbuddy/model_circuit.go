// model_circuit.go 处理上游「请求被拦截」（11128）的记账落点。
//
// 历史沿革：本文件最初实现的是独立的模型级熔断状态机——跨 3 个账号命中
// 11128 后在该 provider × 模型上打开 60 秒闸门，闸门期间所有请求直接短路。
// 该设计解决了「整池轮转后才失败」的时间损耗，但留下一个缺口：熔断只是拒绝
// 请求，并不改变路由，被拦截的账号仍会被宿主选中，用户依旧每次都要等一个
// 失败往返。
//
// 现方案（2026-10-20 重构 + 2026-12-13 退役写盘禁用）：不再维护独立的熔断状态，
// 11128 走与其它失败相同的记账落点（classifyUpstreamFailure 返回
// failureScopeAuthModel），该落点只写账号×模型冷却阶梯。路由层
// isAuthModelCoolingDown 会跳过冷却中的账号×模型，冷却到期自动回路由。
//
// 本文件只保留「一次 11128 命中该记到哪」这个判定，状态全部交给 accountFailover。
// 11140 账号级永久封禁是唯一的例外：它不是冷却（不会自动恢复），
// 由 markPermanentBan → permanent_ban.go 承担独立判据与持久化。
//
// 最近修改时间：2026-10-21；改动原因：冷却探活移除，注释对齐冷却+禁用双写口径。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用与探活，11128 只写模型级冷却。
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
)

// noteModelBlockedHit 记录一次 11128 命中，写入账号×模型级冷却阶梯。
//
// 与历史 noteModelCircuitHit 的差异：不再维护跨账号聚合与 blockedTill，
// 而是直接调用与其它失败相同的记账落点 recordFailureScoped。这样：
//  1. 冷却阶梯（10 分钟起、每次 +10 分钟、上限 60 分钟）对 11128 同样生效；
//  2. 只冷却命中的那个模型，不牵连同账号其它模型；
//  3. 路由与换号通过 isAuthModelCoolingDown 自动跳过，不需要额外的全局闸门；
//     冷却到期即自动回路由，不依赖任何后台循环。
//
// 渠道级拦截（11128 + unapproved channel）不在此列：见 noteUpstreamBlockHit。
//
// [参数] authID：命中的账号标识；model：已归一化的上游模型名。
// [返回] true 表示已写入冷却。
// 最近修改时间：2026-10-21；改动原因：注释对齐双写与恢复通道变更。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，只写模型级冷却。
func noteModelBlockedHit(authID, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	return recordFailureScoped(authID, model, failureScopeAuthModel)
}

// noteUpstreamBlockHit 是 11128 的统一记账入口，按正文区分「渠道级」与
// 「账号×模型级」。
//
// 为什么把区分放在这里而不是各调用点：main.go 与 stream.go 共有三处 11128
// 分支，任何一处漏判都会重新打开「一次请求摘光全池」的口子。让调用点只传
// 原始 status/body，判据集中在本函数，新增调用点无法绕过。
//
// [参数] authID：命中的账号标识；model：已归一化的上游模型名；
// status：上游 HTTP 状态码；body：上游响应正文。
// [返回] true 表示已按账号×模型记账；渠道级拦截返回 false 且不产生任何状态。
// 最近修改时间：2026-11-07；改动原因：新增，渠道级拦截不再惩罚账号。
func noteUpstreamBlockHit(authID, model string, status int, body string) bool {
	// 账号级永久封禁（11140）：凭据已被上游封死，冷却到期也无济于事。
	// 写入独立 permanent 标记，由路由排除该号（退役探活后不再依赖回放跳过）。
	if isPermanentBanError(status, body) {
		// 11140：凭据被上游封死，冷却对它无效——必须走永久封禁通道。
		markPermanentBan(authID, model)
		return noteModelBlockedHit(authID, model)
	}
	if isChannelBlockError(status, body) {
		// 渠道级拦截：同一个进程内换号必然重演，不记冷却、不禁用。
		// 只留一条可检索的日志，便于把「客户端渠道被拒」与「账号坏了」分开。
		log.Printf("[workbuddy] channel-level block (11128 unapproved channel): auth=%s model=%s",
			authID, strings.TrimSpace(model))
		return false
	}
	return noteModelBlockedHit(authID, model)
}

// isPermanentBanError 判定上游是否返回「账号级永久封禁」。
//
// 只认 11140（request illegal + account blocked）。它与 11128 渠道级拦截、
// 6004 模型限流的区别：11140 表示凭据本身被封死，换模型、等冷却都无效。
// [参数] status：上游 HTTP 状态码；body：上游响应正文。
// [返回] true 表示账号已被永久封禁。
// 最近修改时间：2026-11-09 21:45:00；改动原因：新增，探活需跳过被封禁账号。
func isPermanentBanError(status int, body string) bool {
	if status != http.StatusForbidden && status != http.StatusBadRequest {
		return false
	}
	return strings.Contains(body, "11140")
}

// markPermanentBan 把账号标记为永久封禁。
//
// 2026-12-13 退役写盘禁用后，落点从「盘上 failover_permanent 标记 + 探活跳过」
// 改为「内存集合 + sidecar + 路由判据直接排除」（见 permanent_ban.go）：
// 探活已整体退役，不再有「靠探活跳过它」这条兜底，必须由路由层自己挡住。
//
// 仍然保留盘上 failover_permanent 标记写入：宿主重建 auth 文档时只保留白名单键，
// 该标记必须靠这条写盘路径跨宿主回写存活；sidecar 只覆盖插件自己的进程重启。
// 两处各管一段：sidecar 管插件重启，auth 文档标记管宿主回存。
//
// 取 A 语义：人工启用不解除排除，因为上游封禁不会因人工启用而消失。
//
// [参数] authID：账号标识；model：触发封禁的模型名，可为空。
// [返回] 无。
// 最近修改时间：2026-11-09 21:45:00；改动原因：新增。
// 最近修改时间：2026-12-13；改动原因：退役探活后改由 permanent_ban.go 承担路由排除。
func markPermanentBan(authID, model string) {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return
	}
	// 1. 内存 + sidecar：路由判据的直接来源，插件重启后由 sidecar 重新载入。
	markPermanentBanned(authID, model)
	// 2. auth 文档标记：跨宿主回存存活的那一份。
	writePermanentMarkerToAuthDoc(authID, model)
}

// writePermanentMarkerToAuthDoc 把 failover_permanent 标记写进物理 auth 文档。
//
// 写盘失败只记日志：内存 + sidecar 已经生效，路由排除不会因此失效；
// 这一份只是为了让宿主重建文档时不把标记抹掉。
//
// [参数] authID：账号标识；model：触发封禁的模型名，可为空。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，从 markPermanentBan 拆出。
func writePermanentMarkerToAuthDoc(authID, model string) {
	authIndex, _ := failoverResolveIndexFn(authID)
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return
	}
	lock := failoverDocLock(authIndex)
	lock.Lock()
	defer lock.Unlock()
	phys, err := failoverGetPhysicalFn(authIndex)
	if err != nil || phys == nil || len(phys.JSON) == 0 {
		return
	}
	var rawDoc map[string]any
	if err := json.Unmarshal(phys.JSON, &rawDoc); err != nil || rawDoc == nil {
		return
	}
	if rawDoc[failoverPermanentKey] == true {
		return
	}
	rawDoc[failoverPermanentKey] = true
	raw, errMarshal := json.Marshal(rawDoc)
	if errMarshal != nil {
		return
	}
	// 走 failoverPersistFn 而不是直接调 persistAuthDirect：前者是本机制的
	// 注入点，单测用假宿主替换它才能观察到写盘内容。直接调真实实现会让
	// 「标记有没有落到盘上」这件事在测试里完全不可见。
	if errPersist := failoverPersistFn(phys.Name, phys.Path, "", raw); errPersist == nil {
		log.Printf("[workbuddy] account marked permanently banned (11140): auth=%s model=%s",
			authID, strings.TrimSpace(model))
	}
}

// resetModelBlockedState 在一次成功请求后清理该模型的残留冷却。
//
// 冷却状态按账号×模型存储。单账号成功由 resetAccountFailover 整账号清空
// （它同时解除盘上禁用）；这里额外清空该模型在全部账号上的记录，是因为一次成功
// 已证明「该模型当前可用」，留着其它账号的旧冷却只会让已恢复的模型继续被跳过。
//
// [参数] model：已归一化的上游模型名。
// 最近修改时间：2026-10-22；改动原因：注释对齐实际调用路径（resetAccountFailover）。
func resetModelBlockedState(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	clearAuthModelCooldowns("", model)
}
