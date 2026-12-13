package main

import (
	"encoding/json"
	"strings"
	"time"
)

// 本文件实现豆包账号导入的载荷解析。
//
// 背景（2026-12-13 根因）：导出侧一直是完整的——生产导出的每个账号都带
// 真实 s_v_web_id（设备指纹）、ms_token（请求签名令牌）、Cookie 快照与
// device_id / web_id / web_tab_id / bot_id 设备标识四元组。丢字段发生在导入侧：
// 旧实现只把 Cookie header 交给落盘逻辑，s_v_web_id 仅从 Cookie 内查找
// （而生产账号的 cookie_header 并不含该字段，必然落空）、ms_token 与 Cookie
// 快照直接丢弃、device_id 重新派生、web_tab_id 随机生成、bot_id 硬编码。
// 更严重的是这份残缺内容会经 host.auth.save 覆盖宿主那份完整文件——
// 于是「导出后再导入」恰好把可用账号降级成缺 fp / 缺 ms_token 的账号：
// 缺 fp 上游回 710022004，缺 ms_token 上游回 710022002。
//
// 本文件的核心约束是「不伪造、不降级」：
//   - 真实指纹与签名令牌只可原样保留，不可根据其它字段拼造或随机替代；
//   - 线上已有账号更新更近时保留线上状态，导入不得让可用账号变得不可用；
//   - 导入值优先于派生默认值，派生默认值只兜底真正缺失的字段。
//
// 解析以「原始 JSON 值」为基准而非结构体：结构体字段是白名单，宿主写入的
// 未知字段会在结构体往返中丢失，Cookie 快照的 http.Cookie 也只会剩下四个
// 被挑出来的字段。导入必须保留原始值，落盘时才能既保住宿主未知字段，
// 又保住导出文件里的指纹与令牌。

// importCredential 是一次导入请求里携带的完整凭据快照。
//
// 它对应导出文件里的一个 credential 节点（面板会把导出包装拆成逐条 credential
// 对象再提交），字段与 StoredAuth 对齐但只保留导入需要的那些。
type importCredential struct {
	// CookieHeader 是浏览器 Cookie 头原文，必需字段。
	CookieHeader string
	// Label 是备注名，可空。
	Label string
	// SVWebID 是设备指纹（浏览器 tea SDK 生成的 s_v_web_id）。
	SVWebID string
	// MsToken 是请求签名必需的风控令牌。
	MsToken string
	// DeviceID / WebID / WebTabID 是设备级标识三件套。
	DeviceID string
	WebID    string
	WebTabID string
	// BotID 是上游机器人标识。
	BotID string
	// CookiesRaw 是 Cookie 快照的**原始 JSON 值**，不做结构化拆解。
	//
	// 快照元素的 Cookie 字段是 http.Cookie 的序列化形态，含路径、域、过期时间、
	// 安全标记等一整组字段，逐字段挑拣会丢掉 HttpOnly / SameSite / Secure
	// 之类影响上游判定与回放语义的属性。这里保留原始片段，落盘时原样写回。
	// 为 nil 表示本次导入不携带快照；是空数组则表示携带了空快照。
	CookiesRaw any
	// Disabled 是账号停用状态。
	Disabled bool
	// HasDisabled 标记导入源是否携带了 disabled 键。
	//
	// 必须区分「键缺失」与「显式 false」：前者说明导入源根本没这个字段，
	// 新建账号时不应凭空写入；后者是导入源明确声明账号未停用。
	// 若只用一个 bool 承载，建新账号时会把「未携带」误判成「显式未停用」。
	HasDisabled bool
	// CreatedAt / UpdatedAt 是账号元信息时间戳（RFC3339）。
	CreatedAt string
	UpdatedAt string
	// LastRenewAt 是会话最近一次成功换发的时间。
	LastRenewAt string
	// AuthInvalid 标记上游明确判定会话失效。
	AuthInvalid bool
	// HasAuthInvalid 标记导入源是否携带了 auth_invalid 键（语义同 HasDisabled）。
	HasAuthInvalid bool
	// HasSnapshot 标记本次导入是否携带了 Cookie 快照。
	//
	// 缺失与「携带但为空」必须区分：前者说明导入源根本没有快照（纯 Cookie 粘贴），
	// 此时线上快照应当保留；后者说明导入源明确给出了空快照，按导入处理。
	HasSnapshot bool
	// ExplicitLogin 标记这次导入是否来自「用户显式重新登录」这一动作。
	//
	// 该标记决定会话组是否允许被覆盖：显式重新登录意味着用户刚在浏览器里
	// 重新登录，Cookie 必然是新的，必须允许写入；导出回灌则相反，线上
	// 账号可能已经被续期链路刷新过，用旧导出覆盖会把可用会话换成过期会话。
	ExplicitLogin bool
}

// hasCookieSnapshot 判断本次导入是否携带了 Cookie 快照。
// [参数] 无。
// [返回] 携带时返回 true。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，区分快照缺失与空快照。
func (c *importCredential) hasCookieSnapshot() bool {
	return c != nil && c.HasSnapshot
}

// parseImportCredential 从 JSON 对象节点解析导入凭据快照。
//
// 只认平铺的标量字段；cookies 快照按原始 JSON 值保留。解析不到
// cookie_header 时返回 nil，表示该节点不是凭据节点。
// [参数] node: 待解析的 JSON 对象（map[string]any）。
// [返回] 凭据快照；不是凭据节点时返回 nil。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，导入载荷的结构化解析。
func parseImportCredential(node map[string]any) *importCredential {
	if node == nil {
		return nil
	}
	header := strings.TrimSpace(textFieldOf(node, "cookie_header"))
	if header == "" {
		header = strings.TrimSpace(textFieldOf(node, "cookie"))
	}
	if header == "" {
		return nil
	}

	out := &importCredential{
		CookieHeader: header,
		Label:        strings.TrimSpace(textFieldOf(node, "label")),
		SVWebID:      strings.TrimSpace(textFieldOf(node, "s_v_web_id")),
		MsToken:      strings.TrimSpace(textFieldOf(node, "ms_token")),
		DeviceID:     strings.TrimSpace(textFieldOf(node, "device_id")),
		WebID:        strings.TrimSpace(textFieldOf(node, "web_id")),
		WebTabID:     strings.TrimSpace(textFieldOf(node, "web_tab_id")),
		BotID:        strings.TrimSpace(textFieldOf(node, "bot_id")),
		CreatedAt:    strings.TrimSpace(textFieldOf(node, "created_at")),
		UpdatedAt:    strings.TrimSpace(textFieldOf(node, "updated_at")),
		LastRenewAt:  strings.TrimSpace(textFieldOf(node, "last_renew_at")),
	}
	// 状态标记区分「键缺失」与「显式 false」：键缺失时导入源未表态，
	// 不应替它写下状态；显式 false 才是导入源声明账号可用。
	if _, exists := node["disabled"]; exists {
		out.HasDisabled = true
		out.Disabled = boolFieldOf(node, "disabled")
	}
	if _, exists := node["auth_invalid"]; exists {
		out.HasAuthInvalid = true
		out.AuthInvalid = boolFieldOf(node, "auth_invalid")
	}
	if snapshot, ok := node["cookies"]; ok {
		out.HasSnapshot = true
		out.CookiesRaw = snapshot
	}
	return out
}

// textFieldOf 读取 JSON 对象里的字符串字段。
// [参数] node: JSON 对象；key: 字段名。
// [返回] 字段值；不是字符串时返回空串。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，标量字段读取。
func textFieldOf(node map[string]any, key string) string {
	if node == nil {
		return ""
	}
	if s, ok := node[key].(string); ok {
		return s
	}
	return ""
}

// boolFieldOf 读取 JSON 对象里的布尔字段。
// [参数] node: JSON 对象；key: 字段名。
// [返回] 字段值；不是布尔时返回 false。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，布尔字段读取。
func boolFieldOf(node map[string]any, key string) bool {
	if node == nil {
		return false
	}
	if b, ok := node[key].(bool); ok {
		return b
	}
	return false
}

// shouldKeepOnlineSession 判断导入是否应当保留线上已有的会话组。
//
// 判据是线上账号的 updated_at：线上比导入更新时，说明线上账号在导入之后
// 仍被续期或保活链路刷新过（cookie 会话已经滚动），此时用旧导出覆盖会把
// 可用会话换成过期会话——正是「再次导入导致账号失效」的第二重原因。
//
// 显式重新登录是唯一的例外：用户刚在浏览器里重新登录，Cookie 必然比线上
// 更新，此时不覆盖就等于让用户白登录一次。
// [参数] online: 线上账号；imported: 导入快照。
// [返回] 应保留线上会话组时返回 true。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，会话组不降级判定。
func shouldKeepOnlineSession(online *StoredAuth, imported *importCredential) bool {
	if online == nil || imported == nil {
		return false
	}
	if imported.ExplicitLogin {
		// 显式重新登录：Cookie 是新鲜的，必须允许覆盖线上会话。
		return false
	}
	if strings.TrimSpace(online.CookieHeader) == "" {
		return false
	}
	onlineTime := parseAuthTime(online.UpdatedAt)
	importedTime := parseAuthTime(imported.UpdatedAt)
	if onlineTime.IsZero() || importedTime.IsZero() {
		// 时间不可比时保守保留线上：宁可少更新也不覆盖可用会话。
		return true
	}
	return onlineTime.After(importedTime)
}

// parseAuthTime 解析账号时间戳，失败时返回零值时间。
// [参数] raw: RFC3339 时间戳，可空。
// [返回] 解析出的时间；解析失败时返回零值时间。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，时间戳比较。
func parseAuthTime(raw string) time.Time {
	text := strings.TrimSpace(raw)
	if text == "" {
		return time.Time{}
	}
	parsed, errParse := time.Parse(time.RFC3339, text)
	if errParse != nil {
		return time.Time{}
	}
	return parsed
}

// importCredentialFromBody 从请求体字节里定位凭据节点并解析快照。
//
// 请求体不是合法 JSON 时返回 nil：裸 Cookie 文本由 extractImportPayload 处理，
// 那条路径本来就没有兄弟字段可读。
// [参数] body: 请求体字节。
// [返回] 凭据快照；未找到时返回 nil。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，请求体字节到凭据节点的入口。
func importCredentialFromBody(body []byte) *importCredential {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return nil
	}
	var probe any
	if errUnmarshal := json.Unmarshal([]byte(text), &probe); errUnmarshal != nil {
		return nil
	}
	return importCredentialFromJSON(probe, 0)
}

// importCredentialFromJSON 在任意 JSON 值里定位凭据节点并解析快照。
//
// 递归下钻时按 cookie / cookie_header / raw / json / credential / accounts 的
// 顺序查找；命中含 cookie_header 的 map 节点后，就在**同一个节点**读取兄弟
// 字段（指纹、令牌、设备标识、快照、状态）。这是修复的核心：旧实现只从
// 包装外层取 Cookie，兄弟字段被整层丢掉。
// [参数] v: 待查找的值；depth: 当前递归深度（上限 4，防环）。
// [返回] 凭据快照；未找到时返回 nil。
// 最近修改时间：2026-12-13 23:15:00；改动原因：新增，凭据节点定位。
func importCredentialFromJSON(v any, depth int) *importCredential {
	if depth > 4 {
		return nil
	}
	switch typed := v.(type) {
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return nil
		}
		// 字符串里可能嵌着 JSON（导出文件被整体粘贴时就是这种形态）。
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			var inner any
			if json.Unmarshal([]byte(text), &inner) == nil {
				return importCredentialFromJSON(inner, depth+1)
			}
		}
		return nil
	case map[string]any:
		if cred := parseImportCredential(typed); cred != nil {
			return cred
		}
		for _, key := range []string{"json", "credential", "cookie_header", "cookie", "accounts", "auth", "account", "raw", "text"} {
			child, exists := typed[key]
			if !exists {
				continue
			}
			if cred := importCredentialFromJSON(child, depth+1); cred != nil {
				return cred
			}
		}
		return nil
	case []any:
		for _, child := range typed {
			if cred := importCredentialFromJSON(child, depth+1); cred != nil {
				return cred
			}
		}
		return nil
	}
	return nil
}
