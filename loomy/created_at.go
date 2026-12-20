package main

import "time"

// timeNowRFC3339 返回当前时间的 RFC3339 字符串，供凭据与日志统一时区口径。
//
// [参数] 无。
// [返回] string 当前时间的 RFC3339 文本。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 时间格式化辅助。
func timeNowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// resolveCreatedAt 决定账号的创建时间：优先已有值，其次 JWT auth_time，最后当前时间。
//
// [参数] sa 类型化凭据；token 可选的 JWT 令牌。
// [返回] string 创建时间（RFC3339）。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 创建时间解析。
func resolveCreatedAt(sa *StoredAuth, token string) string {
	if sa != nil && sa.CreatedAt != "" {
		return sa.CreatedAt
	}
	if token != "" {
		if t, ok := decodeJWTAuthTime(token); ok {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return timeNowRFC3339()
}
