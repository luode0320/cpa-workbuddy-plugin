package main

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// 本文件实现「上游会话锚点」：把同一客户端会话固定到同一条上游会话，并记录已发送
// 的用户轮次，供下一轮只发增量。
//
// 与 session_anchor.go 的分工：那张表按客户端会话键绑定账号，这张表绑定上游会话。
// 两张表的键不同，职责不重叠。
//
// 与 session_sticky.go 的分工：那张表按上游会话标识反查首轮账号，这张表主动维护
// 「会话键 + 账号 → 上游会话」的正向映射。
//
// 键必须带账号：同一个客户端会话键在不同账号上属于不同的上游会话，不带账号会把
// 不同用户的请求收敛到同一条上游会话上。

// upstreamSessionEnv 是上游会话复用的观测开关环境变量名。
//
// 取值 "1" 才启用上游会话复用与增量续接，默认关闭：真实链路探针未执行
// （缺本地凭据），续接行为的上游接受度尚未验证，默认开启等于拿生产流量试错。
const upstreamSessionEnv = "CPA_PLUGIN_DOUBAO_UPSTREAM_SESSION"

// upstreamSessionEnabled 判断上游会话复用是否启用。
//
// 只认 "1"：其余取值（含 "0"、"true"、空串）一律视为关闭，避免误设值让生产
// 悄悄进入未验证的续接路径。
// [参数] 无。
// [返回] 启用时返回 true。
// 最近修改时间：2026-12-17 05:00:00；改动原因：新增，续接行为的观测开关。
func upstreamSessionEnabled() bool {
	return strings.TrimSpace(os.Getenv(upstreamSessionEnv)) == "1"
}

// upstreamSessionDecision 描述本轮请求对上游会话锚点的处理决定。
type upstreamSessionDecision struct {
	// SessionKey 是客户端会话键。
	SessionKey string
	// AuthID 是本次执行账号标识。
	AuthID string
	// Hit 表示命中了可用的上游会话锚点，可以续接。
	Hit bool
	// Entry 是命中的锚点记录；未命中时是零值。
	Entry upstreamSessionEntry
	// UserTurns 是客户端本轮带来的用户轮次总数。
	UserTurns int
	// Eligible 表示本轮参与上游会话管理。
	//
	// 它与 Hit 不同：Eligible 为真表示「本轮要按上游会话锚点的口径处理」，
	// Hit 为真表示「本轮命中了可续接的锚点」。开关关闭、视频形态、客户端自带
	// 续接点这几种情况下 Eligible 为假，请求完全走原路径。
	Eligible bool
	// SkipReason 说明本轮为什么不启用锚点，供日志与用例断言。
	SkipReason string
}

// decideUpstreamSession 判定本轮请求能否复用上游会话锚点。
//
// 判定顺序（先排除不能用的场景，再看锚点是否连续）：
//
//  1. 开关关闭：真实链路未验证，默认不启用。
//  2. 没有会话键或账号：锚点表键拼不出来。
//  3. 视频形态：视频链路两段式的请求形态不能改。
//  4. samantha 通道：该通道没有 section_id / message_index，接不住续接。
//  5. 客户端自带续接点：那是视频两段式或客户端自己的续接语义，优先按原路径走。
//  6. 锚点未命中或不连续：本轮走全量历史并新建上游会话。
//
// 第 5 条只有一个例外：锚点命中且客户端带的就是本插件上轮回传的那条上游会话。
// 那种情况下客户端只是把上一轮的会话 id 原样送回来，续接语义仍由锚点决定；
// 一律按原路径走会让锚点永远命中不了，功能等于没做。
//
// [参数] sessionKey: 客户端会话键；authID: 执行账号标识；userTurns: 客户端带来的
// 用户轮次总数；mode: 生成模式；resume: 客户端自带续接点；samantha: 本轮是否会走
// samantha 免签名通道。
// [返回] 锚点处理决定。
// 最近修改时间：2026-12-17 05:00:00；改动原因：新增，上游会话续接的入口判定。
// 最近修改时间：2026-12-17 11:20:00；改动原因：客户端回传本插件上轮的会话 id 时
// 仍按锚点续接，否则锚点永远命中不了。
func decideUpstreamSession(sessionKey, authID string, userTurns int, mode generationMode, resume resumePoint, samantha bool) upstreamSessionDecision {
	decision := upstreamSessionDecision{
		SessionKey: strings.TrimSpace(sessionKey),
		AuthID:     anchorAuthKey(authID),
		UserTurns:  userTurns,
	}

	// 1. 开关关闭：续接行为的上游接受度尚未验证，默认不启用。
	if !upstreamSessionEnabled() {
		decision.SkipReason = "switch_off"
		return decision
	}
	// 2. 键拼不出来：没有会话信号或没有账号，锚点表无法定位。
	if decision.SessionKey == "" || decision.AuthID == "" {
		decision.SkipReason = "no_session_key"
		return decision
	}
	// 3. 视频形态：两段式请求形态不能改。
	if mode.Kind == "video" || mode.Skill == skillVideoGen {
		decision.SkipReason = "video"
		return decision
	}
	// 4. samantha 通道：接不住三段续接点。
	if samantha {
		decision.SkipReason = "samantha"
		return decision
	}

	// 5. 查锚点：命中且连续才续接，否则本轮全量历史并新建上游会话。
	entry, hasAnchor := lookupUpstreamSession(decision.SessionKey, decision.AuthID)

	// 6. 客户端自带续接点：优先按原路径走。
	//
	// 例外是「锚点命中且客户端带的就是本插件上轮回传的那条上游会话」：
	// 那不是客户端自己的续接语义，而是上一轮结果的原样回传。
	if !resume.isZero() {
		if !hasAnchor || !strings.EqualFold(strings.TrimSpace(resume.ConversationID), strings.TrimSpace(entry.conversationID)) {
			decision.SkipReason = "client_resume"
			return decision
		}
	}

	// 7. 到这一步本轮参与上游会话管理：无论是否命中锚点，成功后都要记账。
	decision.Eligible = true

	if !hasAnchor {
		decision.SkipReason = "no_anchor"
		return decision
	}
	if !upstreamSessionUsable(entry, userTurns) {
		decision.SkipReason = "not_continuous"
		return decision
	}
	decision.Hit = true
	decision.Entry = entry
	return decision
}

// commitUpstreamSession 在请求成功后提交上游会话锚点。
//
// 只在成功后提交：失败的请求没有真正建立上游会话，记进去会让下一轮拿着一条
// 不存在的会话去续接。
//
// 失败时清锚点：续接报错的请求可能已经把上游会话带偏，留着旧锚点会让下一轮
// 继续用同一条坏会话。此时清掉，下一轮自然回退全量历史并重建锚点。
//
// [参数] decision: 本轮锚点决定；authID: 实际执行成功的账号标识；result: 本轮
// 上游返回的聚合结果；localConversationID: 本轮实际发出去的本地会话标识；
// userTurns: 本轮客户端带来的用户轮次总数。
// [返回] 无。
// 最近修改时间：2026-12-17 05:00:00；改动原因：新增，锚点只在成功后提交。
func commitUpstreamSession(decision upstreamSessionDecision, authID string, result *completionResult, localConversationID string, userTurns int) {
	if decision.SessionKey == "" {
		return
	}
	authID = anchorAuthKey(authID)
	if authID == "" {
		return
	}

	// 1. 失败路径：清掉旧锚点，下一轮回退全量历史。
	if result == nil {
		clearUpstreamSession(decision.SessionKey, authID)
		logUpstreamSessionEvent("fallback", decision.SessionKey, authID, "request_failed_anchor_cleared")
		return
	}

	// 2. 成功路径：写入新的上游会话锚点。
	//
	// 命中续接时 conversationID 与 localConversationID 沿用旧值（同一轮上游会话），
	// 续接点取本轮返回的新值；未命中时取本轮新建的会话。
	entry := upstreamSessionEntry{
		conversationID:      result.ConversationID,
		localConversationID: localConversationID,
		sentUserTurns:       userTurns,
		lastSectionID:       result.SectionID,
		lastMessageIndex:    result.MessageIndex,
	}
	if decision.Hit && decision.Entry.conversationID != "" {
		entry.conversationID = decision.Entry.conversationID
	}
	if decision.Hit && decision.Entry.localConversationID != "" {
		entry.localConversationID = decision.Entry.localConversationID
	}
	rememberUpstreamSession(decision.SessionKey, authID, entry)
	if decision.Hit {
		logUpstreamSessionEvent("commit", decision.SessionKey, authID, "resumed")
		return
	}
	logUpstreamSessionEvent("commit", decision.SessionKey, authID, "created")
}

// 取 30 分钟，与 session_anchor.go 的 sessionAnchorTTL 同量级：上游会话自身也会
// 过期，再长只会让表在内存里堆无效条目。
var upstreamSessionTTL = 30 * time.Minute

// upstreamSessionEntry 是一条「会话键 + 账号 → 上游会话」的锚点记录。
type upstreamSessionEntry struct {
	// conversationID 是上游分配的会话 id。
	conversationID string
	// localConversationID 是本地生成的会话标识，随请求体透传给上游。
	//
	// 它必须固定：上游按这个标识把请求认到同一条会话上，每轮换新值会让上游
	// 认不出历史，请求退化成孤立的新消息。
	localConversationID string
	// sentUserTurns 是已经发给上游的用户轮次，含工具返回。
	//
	// 它是增量切片的基准：下一轮只发编号大于它的轮次。
	sentUserTurns int
	// lastSectionID 是上一条回复所在分节 id。
	lastSectionID string
	// lastMessageIndex 是上一条提问在会话中的序号。
	lastMessageIndex int64
	// expiresAt 是锚点失效时刻。
	expiresAt time.Time
}

var (
	// upstreamSessionMu 保护 upstreamSessionTable。
	upstreamSessionMu sync.Mutex
	// upstreamSessionTable 是「会话键 + 账号」到上游会话锚点的映射。
	upstreamSessionTable = map[string]upstreamSessionEntry{}
)

// upstreamSessionKey 拼出锚点表的键。
//
// 账号参与键的构造：不带账号会把不同账号上的同名字会话收敛到同一条上游会话。
// [参数] sessionKey: 客户端会话键；authID: 执行账号标识。
// [返回] 锚点表键；会话键为空时返回空串。
// 最近修改时间：2026-12-17 03:20:00；改动原因：新增，锚点表键构造。
func upstreamSessionKey(sessionKey, authID string) string {
	sessionKey = strings.TrimSpace(sessionKey)
	authID = anchorAuthKey(authID)
	if sessionKey == "" || authID == "" {
		return ""
	}
	return sessionKey + "|" + authID
}

// lookupUpstreamSession 查上游会话锚点。
//
// 命中但已过期时顺手删掉条目并返回空串：过期条目留在表里只会在下次写入时被清理，
// 但删除能让「此刻没有可用锚点」这件事保持单一来源。
// [参数] sessionKey: 客户端会话键；authID: 执行账号标识。
// [返回] 锚点记录与是否命中。
// 最近修改时间：2026-12-17 03:20:00；改动原因：新增，上游会话锚点查询。
func lookupUpstreamSession(sessionKey, authID string) (upstreamSessionEntry, bool) {
	key := upstreamSessionKey(sessionKey, authID)
	if key == "" {
		return upstreamSessionEntry{}, false
	}

	upstreamSessionMu.Lock()
	defer upstreamSessionMu.Unlock()

	entry, ok := upstreamSessionTable[key]
	if !ok {
		return upstreamSessionEntry{}, false
	}
	if time.Now().After(entry.expiresAt) {
		delete(upstreamSessionTable, key)
		return upstreamSessionEntry{}, false
	}
	return entry, true
}

// rememberUpstreamSession 记录上游会话锚点。
//
// 写入只在请求成功后调用：失败的请求没有真正建立上游会话，记进去会让下一轮
// 拿着一条不存在的会话去续接。
// [参数] sessionKey: 客户端会话键；authID: 执行账号标识；entry: 锚点记录，
// expiresAt 由本函数按 upstreamSessionTTL 重算。
// [返回] 无。
// 最近修改时间：2026-12-17 03:20:00；改动原因：新增，上游会话锚点写入。
func rememberUpstreamSession(sessionKey, authID string, entry upstreamSessionEntry) {
	key := upstreamSessionKey(sessionKey, authID)
	if key == "" {
		return
	}

	upstreamSessionMu.Lock()
	defer upstreamSessionMu.Unlock()

	// 顺手清过期条目：这张表只在请求路径上写，没有独立清理协程。
	now := time.Now()
	for k, item := range upstreamSessionTable {
		if now.After(item.expiresAt) {
			delete(upstreamSessionTable, k)
		}
	}
	entry.expiresAt = now.Add(upstreamSessionTTL)
	upstreamSessionTable[key] = entry
}

// clearUpstreamSession 清掉某个会话键 + 账号的上游会话锚点。
//
// 回退路径要用它：锚点不连续时必须丢掉旧锚点重建，否则下一轮还会拿旧锚点去续接，
// 续接的上下文与实际已发内容对不上。
// [参数] sessionKey: 客户端会话键；authID: 执行账号标识。
// [返回] 无。
// 最近修改时间：2026-12-17 03:25:00；改动原因：新增，回退时丢弃旧锚点。
func clearUpstreamSession(sessionKey, authID string) {
	key := upstreamSessionKey(sessionKey, authID)
	if key == "" {
		return
	}

	upstreamSessionMu.Lock()
	defer upstreamSessionMu.Unlock()
	delete(upstreamSessionTable, key)
}

// upstreamSessionUsable 判断锚点能否用于本轮。
//
// 连续性判据只有一条：客户端这一轮带来的用户轮次必须比锚点记录的已发送轮次更多。
// 不更多意味着两种情况：客户端没带新内容（不该续接），或者客户端重发了旧历史
// （锚点与客户端对不上）。两种情况都必须回退全量历史，续接只会把上下文接错位置。
//
// [参数] entry: 命中的锚点记录；currentUserTurns: 本轮客户端消息里的用户轮次。
// [返回] true 表示该锚点可以用于续接。
// 最近修改时间：2026-12-17 04:10:00；改动原因：新增，锚点连续性判定。
func upstreamSessionUsable(entry upstreamSessionEntry, currentUserTurns int) bool {
	if strings.TrimSpace(entry.conversationID) == "" {
		return false
	}
	if strings.TrimSpace(entry.localConversationID) == "" {
		return false
	}
	return currentUserTurns > entry.sentUserTurns
}

// commitUpstreamSessionOnResult 在本轮请求结束后提交上游会话锚点。
//
// 提交口径有三条：
//
//  1. 只在请求成功后写入。失败的请求没有真正建立上游会话，记进去会让下一轮
//     拿着一条不存在的会话去续接。
//  2. 失败时清掉旧锚点。续接报错的请求可能已经把上游会话带偏，留着旧锚点会让
//     下一轮继续用同一条坏会话；清掉后下一轮自然回退全量历史并重建。
//  3. 已发送轮次记的是累计值：客户端带来的轮次总数（不是切片后发出的条数），
//     因为上游已经收到过前几轮，下一轮的切片基准必须从累计值算。
//
// [参数] resume: 本次请求的续接点，上游会话状态随它传递；sa: 本次执行账号；
// result: 本轮上游返回的聚合结果，失败时为 nil。
// [返回] 无。
// 最近修改时间：2026-12-17 06:00:00；改动原因：新增，锚点提交与失败回退。
func commitUpstreamSessionOnResult(resume resumePoint, sa *StoredAuth, result *completionResult) {
	state := resume.UpstreamSession
	if !state.Decision.Eligible {
		return
	}
	authID := ""
	if sa != nil {
		authID = sa.AuthID
	}
	commitUpstreamSession(state.Decision, authID, result, state.LocalConversationID, state.Decision.UserTurns)
}

// upstreamSessionFingerprint 取会话键的短指纹。
//
// 只用于日志：会话键可能含用户可识别信息，落进容器日志就等于泄漏。
// [参数] sessionKey: 客户端会话键。
// [返回] 十六进制短指纹；会话键为空时返回空串。
// 最近修改时间：2026-12-17 04:10:00；改动原因：新增，日志只写指纹。
func upstreamSessionFingerprint(sessionKey string) string {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(sessionKey))
	return hex.EncodeToString(sum[:])[:8]
}

// logUpstreamSessionEvent 打印一条上游会话锚点事件。
//
// 日志只写会话键指纹与账号标识，不写会话键原值，也不写上游会话 id。
// [参数] event: 事件名（命中、回退、写入等）；sessionKey: 客户端会话键；
// authID: 执行账号标识；detail: 补充说明，允许为空。
// [返回] 无。
// 最近修改时间：2026-12-17 04:10:00；改动原因：新增，锚点命中与回退需要可观测。
func logUpstreamSessionEvent(event, sessionKey, authID, detail string) {
	if detail != "" {
		log.Printf("[upstream-session] %s fingerprint=%s auth=%s detail=%s",
			event, upstreamSessionFingerprint(sessionKey), anchorAuthKey(authID), detail)
		return
	}
	log.Printf("[upstream-session] %s fingerprint=%s auth=%s",
		event, upstreamSessionFingerprint(sessionKey), anchorAuthKey(authID))
}
