// session_auth.go 实现调度侧的会话粘性绑定、会话键提取与过期清理（DEC-07）。
package main

import (
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// executionSessionIDMetadataKey 是宿主执行会话标识元数据键。
	executionSessionIDMetadataKey = "execution_session_id"
	// derivedSessionIDMetadataKey 是宿主派生会话标识元数据键。
	derivedSessionIDMetadataKey = "derived_session_id"
	// sessionIDMaxLen 是会话标识允许的最大字节数。
	sessionIDMaxLen = 256
)

// sessionHeaderNames 是显式会话请求头的优先级顺序。
var sessionHeaderNames = []string{
	"X-Claude-Code-Session-Id",
	"Session-Id",
	"Session_id",
	"X-Session-ID",
	"X-Session-Affinity",
	"X-Client-Request-Id",
}

var (
	// sessionStickinessTTL 是会话绑定有效期，默认 1 小时，变量便于测试缩短。
	sessionStickinessTTL = time.Hour
	// sessionAuthMu 保护 sessionBindings 与 sessionRR。
	sessionAuthMu sync.RWMutex
	// sessionBindings 把会话键映射到绑定的账号标识。
	sessionBindings = make(map[string]sessionAuthBinding)
	// sessionRR 是新会话平摊到账号时的轮转计数。
	sessionRR uint64
	// sessionNow 是可替换的当前时间源，供测试注入。
	sessionNow = time.Now
)

// sessionAuthBinding 描述一个会话到账号的粘性绑定。
type sessionAuthBinding struct {
	// AuthID 是绑定的账号标识。
	AuthID string
	// ExpiresAt 是绑定过期时间。
	ExpiresAt time.Time
}

// normalizeSessionID 清洗会话标识，拒绝超长与含控制字符的取值。
// [参数] raw：原始会话标识。
// [返回] string：清洗后的会话标识，非法时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 对齐宿主会话标识清洗口径。
func normalizeSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > sessionIDMaxLen {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return raw
}

// sessionHeaderValue 返回指定请求头的首个合法取值，头名比较忽略大小写。
// [参数] headers：请求头映射；name：待查找的头名。
// [返回] string：合法取值，缺失时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 从调度请求头提取会话标识。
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

// headerSessionPrefix 返回显式会话请求头对应的命名空间前缀。
// [参数] header：会话请求头名。
// [返回] string：命名空间前缀。
// 最近修改时间：2026-12-21；改动原因：TASK-10 避免不同客户端会话标识碰撞。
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

// extractSessionKeyFromSources 从请求头与元数据按优先级提取稳定会话键。
// [参数] headers：请求头映射；metadata：宿主元数据。
// [返回] string：会话键，无会话信号时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现调度与会话粘性共用的会话键提取。
func extractSessionKeyFromSources(headers map[string][]string, metadata map[string]any) string {
	if v, ok := metadata[executionSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" {
			return "execution:" + id
		}
	}
	for _, header := range sessionHeaderNames {
		if sid := sessionHeaderValue(headers, header); sid != "" {
			return headerSessionPrefix(header) + sid
		}
	}
	if v, ok := metadata[derivedSessionIDMetadataKey].(string); ok {
		if id := normalizeSessionID(v); id != "" {
			return "derived:" + id
		}
	}
	return ""
}

// extractSessionKey 从调度选择请求中提取会话键。
// [参数] req：宿主调度选择请求。
// [返回] string：会话键，无会话信号时为空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 让调度侧复用会话键提取链。
func extractSessionKey(req pluginapi.SchedulerPickRequest) string {
	return extractSessionKeyFromSources(req.Options.Headers, req.Options.Metadata)
}

// pickSessionAuth 为一次调度选择账号：同一会话键优先复用未过期绑定，新会话优先分给未绑定账号。
// [参数] sessionKey：会话键，空串表示无会话信号；candidates：已过滤且按优先级排序的候选账号标识。
// [返回] string：选中的账号标识，候选为空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现 DEC-07 的会话粘性调度。
func pickSessionAuth(sessionKey string, candidates []string) string {
	usable := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, id := range candidates {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		usable = append(usable, id)
	}
	if len(usable) == 0 {
		return ""
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return usable[0]
	}
	now := sessionNow()
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()
	// 1. 未过期的绑定且账号仍可用时直接复用。
	if b, ok := sessionBindings[sessionKey]; ok && now.Before(b.ExpiresAt) {
		if _, live := seen[b.AuthID]; live {
			return b.AuthID
		}
	}
	// 2. 惰性清理过期绑定，避免长期运行后映射无限增长。
	for key, b := range sessionBindings {
		if !now.Before(b.ExpiresAt) {
			delete(sessionBindings, key)
		}
	}
	// 3. 新会话优先分给尚未被其他会话占用的账号，否则轮转平摊。
	bound := make(map[string]struct{}, len(sessionBindings))
	for key, b := range sessionBindings {
		if key != sessionKey {
			bound[b.AuthID] = struct{}{}
		}
	}
	next := ""
	for _, id := range usable {
		if _, used := bound[id]; !used {
			next = id
			break
		}
	}
	if next == "" {
		next = usable[int(sessionRR%uint64(len(usable)))]
		sessionRR++
	}
	sessionBindings[sessionKey] = sessionAuthBinding{AuthID: next, ExpiresAt: now.Add(sessionStickinessTTL)}
	return next
}

// evictSessionBindingsForAuth 删除绑定到指定账号的全部会话绑定。
// [参数] authID：账号标识。
// [返回] int：被删除的绑定数量。
// 最近修改时间：2026-12-21；改动原因：TASK-10 在账号失败进入冷却时驱逐会话绑定。
func evictSessionBindingsForAuth(authID string) int {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return 0
	}
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()
	evicted := 0
	for key, b := range sessionBindings {
		if b.AuthID == authID {
			delete(sessionBindings, key)
			evicted++
		}
	}
	return evicted
}

// pruneSessionBindings 清理全部过期会话绑定。
// [参数] 无。
// [返回] int：被清理的绑定数量。
// 最近修改时间：2026-12-21；改动原因：TASK-10 提供过期绑定清理入口。
func pruneSessionBindings() int {
	now := sessionNow()
	sessionAuthMu.Lock()
	defer sessionAuthMu.Unlock()
	removed := 0
	for key, b := range sessionBindings {
		if !now.Before(b.ExpiresAt) {
			delete(sessionBindings, key)
			removed++
		}
	}
	return removed
}
