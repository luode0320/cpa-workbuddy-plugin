package main

import (
	"fmt"
	"net/http"
	"time"
)

// probeExpiry 探测凭据是否已到期，并在到期时标记 auth_invalid。
//
// 上游不发 refresh token，无法续期；到期只能探测并标记，由面板提示重登。
//
// [参数] name 凭据文件名；auth 类型化凭据；client 可选的 HTTP 客户端。
// [返回] bool 是否已标记为失效；error 探测失败原因。
// 最近修改时间：2026-12-20 21:40:00；改动原因：新增 Loomy 到期探测。
func probeExpiry(name string, auth *StoredAuth, client *http.Client) (bool, error) {
	if auth == nil {
		return false, fmt.Errorf("nil auth")
	}
	if !authTokenExpired(auth) && auth.Status != "auth_invalid" {
		return false, nil
	}
	auth.Status = "auth_invalid"
	if authDir != "" {
		raw, err := buildAuthFileJSON(auth, false)
		if err != nil {
			return true, err
		}
		if err := writeAuthFileDirect(authDir, name, raw); err != nil {
			return true, err
		}
	}
	_ = client
	return true, nil
}

// markAuthInvalid 把账号状态标为失效并落盘。
//
// [参数] name 凭据文件名；auth 类型化凭据；reason 失效原因。
// [返回] error 落盘失败原因。
// 最近修改时间：2026-12-20 21:40:00；改动原因：新增 Loomy 失效标记。
func markAuthInvalid(name string, auth *StoredAuth, reason string) error {
	if auth == nil {
		return fmt.Errorf("nil auth")
	}
	auth.Status = "auth_invalid"
	auth.Note = reason
	if authDir == "" {
		return nil
	}
	raw, err := buildAuthFileJSON(auth, false)
	if err != nil {
		return err
	}
	return writeAuthFileDirect(authDir, name, raw)
}

// isAuthInvalid 判断账号是否已被标记失效。
//
// [参数] auth 类型化凭据。
// [返回] bool 是否失效。
// 最近修改时间：2026-12-20 21:40:00；改动原因：新增 Loomy 失效状态判断。
func isAuthInvalid(auth *StoredAuth) bool {
	return auth != nil && auth.Status == "auth_invalid"
}

// nowRFC3339 返回当前时间的 RFC3339 文本。
//
// [参数] 无。
// [返回] string 时间文本。
// 最近修改时间：2026-12-20 21:40:00；改动原因：新增时间格式化辅助。
func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}
