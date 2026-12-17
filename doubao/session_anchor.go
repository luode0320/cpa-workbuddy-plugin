package main

import (
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// 本文件从 traework/session_auth.go 移植会话键提取逻辑。
// 来源路径：traework/session_auth.go，移植日期：2026-12-17。
// 移植原因：doubao 与 traework 是两个独立 module 的 package main，Go 不可互导。
// 复制边界：仅函数体与阈值常量，保留原取证注释。
//
// 本文件同时承载「会话键 → 账号」绑定表：同一客户端会话优先稳定落在同一账号，
// 绑定优先于负载平摊；绑定账号不可用时才回退平摊并重绑。
//
// 与 session_sticky.go 的分工：那张表按上游会话标识绑定账号，锚点表按客户端会话键
// 绑定账号，两张表的键来源不同，不互相替代。

const (
	// executionSessionIDMetadataKey 是宿主下发的执行会话标识元数据键。
	//
	// 与 traework/session_auth.go 的同名常量保持一致：两处读的是宿主写入的同一个键。
	executionSessionIDMetadataKey = "execution_session_id"
	// derivedSessionIDMetadataKey 是宿主派生的会话身份元数据键。
	derivedSessionIDMetadataKey = "derived_session_id"
)

// 会话键命中层级：只描述「命中哪一级信号」，用于探针打印与用例断言。
const (
	// sessionKeyLevelNone 表示没有取到任何会话信号。
	sessionKeyLevelNone = "none"
	// sessionKeyLevelExecution 表示命中第一级：宿主下发的执行会话标识。
	sessionKeyLevelExecution = "execution"
	// sessionKeyLevelHeader 表示命中第二级：客户端显式会话头。
	sessionKeyLevelHeader = "header"
	// sessionKeyLevelDerived 表示命中第三级：宿主派生的会话身份。
	sessionKeyLevelDerived = "derived"
)

// minSessionEntropyChars 是会话键参与路由所需的最小信息量。
//
// 只有 1 个字符的会话标识没有身份意义，却会被当成「同一个会话」：生产实测
// 全量流量都带着 X-Session-ID: 1，于是所有客户端在 1 小时粘性窗口里被折叠成
// 同一个会话，选号退化成「钉死在一个账号上」，按负载平摊完全失效。
// [参数] 无。
// [返回] 最小字符数。
// 最近修改时间：2026-11-10；改动原因：新增，见 parseSessionKeyEntropy 的取证说明。
const minSessionEntropyChars = 4

// normalizeSessionID 校验并裁剪原始会话标识。
//
// 对齐宿主 session.NormalizeExplicitID 契约：可打印字符、最长 256 字节；
// 含控制字符或超长的值一律拒绝，不做「截断后继续用」的降级。
// [参数] raw: 原始会话标识。
// [返回] 归一化后的标识；不合法时返回空串。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，移植自 traework/session_auth.go。
func normalizeSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 256 {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return raw
}

// sessionHeaderValue 取指定会话头的第一个归一化值。
//
// 头名大小写不敏感；只接受可打印且非空的值。
// [参数] headers: 请求头集合；name: 目标头名。
// [返回] 归一化后的头值；没有可用值时返回空串。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，移植自 traework/session_auth.go。
func sessionHeaderValue(headers map[string][]string, name string) string {
	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}
		for _, value := range values {
			if id := normalizeSessionID(value); id != "" {
				return id
			}
		}
	}
	return ""
}

// lowEntropySessionID 判定会话标识的信息量是否不足以支撑会话绑定。
//
// 判据只有两条，都来自「这个值不可能是真实的会话身份」：
//  1. 长度小于 minSessionEntropyChars（"1"、"0"、"s1"）；
//  2. 全是同一个字符（"aaaa"、"0000"）。
//
// 纯数字的合法会话 id（如 "123456"）刻意放行：长度本身已经足够区分，误杀会把
// 正常绑定一起关掉。
// [参数] id: 已归一化的会话标识。
// [返回] true 表示该标识信息量过低，应剔除后回退到后续信号。
// 最近修改时间：2026-11-10；改动原因：新增，避免单一弱标识把全量流量折成一个会话。
func lowEntropySessionID(id string) bool {
	if len(id) < minSessionEntropyChars {
		return true
	}
	first := id[0]
	for i := 1; i < len(id); i++ {
		if id[i] != first {
			return false
		}
	}
	return true
}

// headerSessionPrefix 给显式会话头加命名空间前缀，避免不同客户端标识相撞。
// [参数] header: 会话头名。
// [返回] 命名空间前缀。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，移植自 traework/session_auth.go。
func headerSessionPrefix(header string) string {
	switch header {
	case "X-Claude-Code-Session-Id":
		return "claude:"
	case "Session-Id", "Session_id":
		return "codex:"
	case "X-Session-ID":
		return "header:"
	case "X-Session-Affinity":
		return "affinity:"
	case "X-Client-Request-Id":
		return "clientreq:"
	default:
		return "header:"
	}
}

// extractSessionKeyFromSources 按优先级链从请求头与元数据中提取会话键。
//
// 调度侧 SchedulerPickRequest.Options 与执行侧 ExecutorRequest 都把这两组信号
// 平铺暴露，同一条优先级链因此可以在 pick → execute 两侧复用。
//
// 优先级（信号强度从高到低）：
//  1. 显式执行会话元数据（如 Codex websocket call id）
//  2. 显式客户端会话头（Claude Code / Codex / Responses / OpenCode）
//  3. 宿主派生的会话身份（会话根节点的稳定哈希）
//
// 头优先于派生身份：宿主 session.Enrich 在调度之前运行，显式信号不会被重新派生
// （其元数据保持为空），因此头信号胜过派生回落。
//
// 与 traework 原实现的刻意偏离：原实现只对头部值判弱熵，元数据分支不判。
// 这里把弱熵门槛统一作用到标识本体，否则 "execution:1" 加前缀后长度达标，
// 弱标识会绕过门槛 —— 这正是本轮要根治的「请求不固定在同账号同会话」现象。
// [参数] headers: 请求头集合；metadata: 宿主下发的元数据。
// [返回] 会话键与命中层级；没有可用会话信号时返回空串与 sessionKeyLevelNone。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，移植自 traework/session_auth.go 并统一弱熵门槛。
func extractSessionKeyFromSources(headers map[string][]string, metadata map[string]any) (string, string) {
	// 1. 第一级：宿主下发的执行会话标识。
	if v, ok := metadata[executionSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" && !lowEntropySessionID(id) {
			return "execution:" + id, sessionKeyLevelExecution
		}
	}
	// 2. 第二级：客户端显式会话头。
	//
	// 弱标识必须剔除而不是采信：生产全量请求都带 X-Session-ID: 1，若照收就会把
	// 所有客户端折叠成同一个会话，选号退化成钉死单一账号。剔除后继续沿优先级链
	// 往下找，实在没有强信号就返回空串，由调度层按负载平摊。
	for _, header := range []string{
		"X-Claude-Code-Session-Id", "Session-Id", "Session_id",
		"X-Session-ID", "X-Session-Affinity", "X-Client-Request-Id",
	} {
		sid := sessionHeaderValue(headers, header)
		if sid == "" || lowEntropySessionID(sid) {
			continue
		}
		return headerSessionPrefix(header) + sid, sessionKeyLevelHeader
	}
	// 3. 第三级：宿主派生的会话身份。
	if v, ok := metadata[derivedSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" && !lowEntropySessionID(id) {
			return "derived:" + id, sessionKeyLevelDerived
		}
	}
	return "", sessionKeyLevelNone
}

var (
	// sessionProbeMu 保护 sessionProbeLogged。
	sessionProbeMu sync.Mutex
	// sessionProbeLogged 记录已经打印过的探针组合，避免每个请求重复刷日志。
	sessionProbeLogged = map[string]struct{}{}
)

// logSessionKeyProbe 打印一次会话信号探针结果。
//
// 只打元数据键名集合与命中层级，绝不打取值：会话标识可能含用户可识别信息，
// 落进容器日志就等于泄漏。
// [参数] side: 观测侧标识（scheduler 或 executor）；metadata: 宿主下发的元数据；
// level: 本次命中的层级。
// [返回] 无。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，验证宿主运行期是否下发可用会话标识。
func logSessionKeyProbe(side string, metadata map[string]any, level string) {
	// 1. 同一侧同一层级只打第一次：探针是确认运行期信号用的，不需要每次请求都刷。
	marker := side + "/" + level
	sessionProbeMu.Lock()
	if _, seen := sessionProbeLogged[marker]; seen {
		sessionProbeMu.Unlock()
		return
	}
	sessionProbeLogged[marker] = struct{}{}
	sessionProbeMu.Unlock()

	log.Printf("[session-anchor] 探针 side=%s level=%s metadata_keys=%s",
		side, level, strings.Join(metadataKeyNames(metadata), ","))
}

// metadataKeyNames 列出元数据的键名集合。
//
// 只取键名不取取值：键名是结构信息，取值是会话标识本身。
// [参数] metadata: 宿主下发的元数据，允许为 nil。
// [返回] 排序后的键名列表。
// 最近修改时间：2026-12-17 02:15:00；改动原因：新增，探针只暴露键名集合。
func metadataKeyNames(metadata map[string]any) []string {
	if len(metadata) == 0 {
		return nil
	}
	names := make([]string, 0, len(metadata))
	for key := range metadata {
		names = append(names, key)
	}
	sort.Strings(names)
	return names
}

// sessionAnchorTTL 是会话锚点绑定的有效期。
//
// 取 30 分钟：与 session_sticky.go 的 sessionStickyTTL 同量级，覆盖真实的人机
// 间隔；上游会话自身也会过期，再长只会让表在内存里堆无效条目。
var sessionAnchorTTL = 30 * time.Minute

// sessionAnchorEntry 是一条「会话键 → 账号」绑定记录。
type sessionAnchorEntry struct {
	// authID 是该会话键绑定的账号标识。
	authID string
	// expiresAt 是绑定失效时刻。
	expiresAt time.Time
}

var (
	// sessionAnchorMu 保护 sessionAnchorTable。
	sessionAnchorMu sync.Mutex
	// sessionAnchorTable 是会话键 → 绑定的映射。
	sessionAnchorTable = map[string]sessionAnchorEntry{}
)

// rememberSessionAnchor 记录会话键与账号的绑定。
//
// 存的是归一化后的账号键（去 .json 后缀、转小写）：调度侧的宿主候选 ID 带后缀，
// 执行侧的本地账号标识不带，两侧要能对上同一个绑定。
//
// [参数] sessionKey: 会话键；authID: 本次实际选中的账号标识。
// [返回] 无。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，会话键到账号的绑定表。
func rememberSessionAnchor(sessionKey, authID string) {
	sessionKey = strings.TrimSpace(sessionKey)
	authID = anchorAuthKey(authID)
	if sessionKey == "" || authID == "" {
		return
	}

	sessionAnchorMu.Lock()
	defer sessionAnchorMu.Unlock()

	// 顺手清过期条目：这张表只在请求路径上写，没有独立清理协程，靠写时顺带扫一遍。
	now := time.Now()
	for key, entry := range sessionAnchorTable {
		if now.After(entry.expiresAt) {
			delete(sessionAnchorTable, key)
		}
	}
	sessionAnchorTable[sessionKey] = sessionAnchorEntry{authID: authID, expiresAt: now.Add(sessionAnchorTTL)}
}

// lookupSessionAnchor 查会话键绑定的账号。
// [参数] sessionKey: 会话键。
// [返回] 绑定的账号标识；没有绑定或已过期时返回空串。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，会话键到账号的绑定表。
func lookupSessionAnchor(sessionKey string) string {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return ""
	}

	sessionAnchorMu.Lock()
	defer sessionAnchorMu.Unlock()

	entry, ok := sessionAnchorTable[sessionKey]
	if !ok {
		return ""
	}
	if time.Now().After(entry.expiresAt) {
		delete(sessionAnchorTable, sessionKey)
		return ""
	}
	return entry.authID
}

// sessionAnchorCandidateUsable 判断锚点绑定的账号此刻是否仍可承载流量。
//
// 判定口径与 handleSchedulerPick 的候选剔除保持一致：账号级冷却、凭证级风控冷却、
// 模型级冷却三类都要算。少判一类就会出现「绑定命中了一个正在冷却的号」，请求打过去
// 必然失败，而失败会把这个号也冷却掉。
//
// .json 后缀必须先剥掉：冷却账本与风控账本记的都是插件侧本地账号标识（不带后缀），
// 宿主候选 ID 带后缀，直接拿去查账本会查不到，冷却中的号会被误判成可用。
// [参数] authID: 候选账号标识（宿主形态，可能带 .json 后缀）；model: 模型名，可为空。
// [返回] true 表示该账号此刻可用。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，绑定命中前的可用性复核。
func sessionAnchorCandidateUsable(authID, model string) bool {
	authID = strings.TrimSuffix(strings.TrimSpace(authID), ".json")
	if authID == "" {
		return false
	}
	if isAccountCoolingDown(authID) || riskCooldownActive(authID) {
		return false
	}
	if model != "" && isAuthModelCoolingDown(authID, model) {
		return false
	}
	return true
}

// pickAccountForSession 按会话键选号：绑定优先，平摊兜底。
//
// 绑定命中且账号可用时直接复用该账号，不再看承载次数 —— 这是本轮的核心诉求：
// 同一客户端会话要稳定落在同一账号，避免上下文被拆到不同号上。
//
// 绑定缺失、过期或账号已不可用时回退到按承载次数平摊，并把选中的新账号重绑到
// 该会话键，重绑后同一会话的后续请求仍会回到同一个号。
//
// [参数] sessionKey: 会话键，空串表示没有会话信号；candidates: 宿主下发的可用候选；
// model: 本次请求的模型名，用于模型级冷却判定，可为空。
// [返回] 选中的账号标识与是否成功。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，绑定优先于负载平摊。
func pickAccountForSession(sessionKey string, candidates []string, model string) (string, bool) {
	if len(candidates) == 0 {
		return "", false
	}

	// 1. 没有会话信号：直接按承载次数平摊，不建立绑定。
	if strings.TrimSpace(sessionKey) == "" {
		return pickByLeastServing(candidates)
	}

	// 2. 绑定命中且账号此刻可用：直接复用，不看承载次数。
	//
	// 返回的是候选列表里的原始形态（可能带 .json 后缀），宿主只认自己下发的
	// 那个 ID；返回归一化形态会让宿主判成 unknown auth id。
	bound := lookupSessionAnchor(sessionKey)
	if bound != "" {
		if raw, ok := matchCandidate(candidates, bound); ok && sessionAnchorCandidateUsable(raw, model) {
			return raw, true
		}
	}

	// 3. 绑定缺失、过期或账号已不可用：回退平摊并重绑。
	picked, ok := pickByLeastServing(candidates)
	if !ok {
		return "", false
	}
	rememberSessionAnchor(sessionKey, picked)
	return picked, true
}

// matchCandidate 在候选列表里找出归一化后与 authID 一致的那个候选。
//
// 宿主下发的候选 ID 可能带 .json 后缀，而本地账号标识不带，比较时按归一化形态
// 对齐，否则同一个账号会被当成两个，绑定命中会被误判成落空。返回原始形态，
// 让调用方直接回给宿主。
// [参数] candidates: 候选账号标识列表；authID: 待查找的账号标识（归一化形态）。
// [返回] 命中的候选原始标识与是否命中。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，候选比对时的标识归一化。
func matchCandidate(candidates []string, authID string) (string, bool) {
	target := anchorAuthKey(authID)
	if target == "" {
		return "", false
	}
	for _, candidate := range candidates {
		if anchorAuthKey(candidate) == target {
			return candidate, true
		}
	}
	return "", false
}

// anchorAuthKey 归一化账号标识，作为锚点表与候选比对的键。
//
// 大小写、首尾空白与 .json 后缀都不敏感：宿主侧候选 ID 与插件侧本地账号标识
// 形态不同，不归一化会把同一个账号拆成两份，绑定因此永远命中不了。
// [参数] authID: 账号标识。
// [返回] 归一化后的键；输入为空时返回空串。
// 最近修改时间：2026-12-17 02:20:00；改动原因：新增，锚点键归一化。
func anchorAuthKey(authID string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(authID), ".json"))
}
