package main

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// inviteCodePattern 匹配 6 位邀请码。
var inviteCodePattern = regexp.MustCompile(`^[A-Za-z0-9]{6}$`)

// errInviteInput 表示邀请码绑定入参不合法。
var errInviteInput = errors.New("需要账号和 6 位邀请码")

// errInviteUsed 表示账号已使用过邀请码。
var errInviteUsed = errors.New("该账号已经用过邀请码（每个账号只能用一次）")

// parseInviteCodes 从邀请码响应里取出主邀请码与用量。
//
// [参数] d 网关 data 对象。
// [返回] string 邀请码；int 已用次数；int 上限。
// 最近修改时间：2026-12-21 00:05:00；改动原因：新增 Loomy 邀请码解析。
func parseInviteCodes(d map[string]any) (string, int, int) {
	list, _ := d["list"].([]any)
	code := ""
	used, max := 0, 0
	for _, it := range list {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		raw, _ := m["inviteCode"].(string)
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		status, _ := m["status"].(string)
		if code == "" || status == "active" {
			code = raw
			used = int(toFloat(m["usedCount"]))
			max = int(toFloat(m["maxUses"]))
		}
	}
	return code, used, max
}

// bindInviteCode 为一个账号绑定邀请码。
//
// 每个账号只能用一次邀请码，已激活的账号直接拒绝，不重复下发绑定请求。
//
// [参数] authID 账号文件名；code 6 位邀请码。
// [返回] bool 是否绑定成功；error 失败原因。
// 最近修改时间：2026-12-21 06:10:00；改动原因：邀请码绑定前按需刷新账号池。
func bindInviteCode(authID, code string) (bool, error) {
	trimmed := strings.TrimSpace(code)
	if strings.TrimSpace(authID) == "" || !inviteCodePattern.MatchString(trimmed) {
		return false, errInviteInput
	}
	ensurePool()
	rec := pool.find(authID)
	if rec == nil {
		return false, errors.New("account not found")
	}
	if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
		return false, errEmptySession
	}
	if d, err := gatewayCall(context.Background(), http.MethodGet, activationPath, rec.Auth.Session, nil); err == nil && d["activated"] == true {
		return false, errInviteUsed
	}
	upper := strings.ToUpper(trimmed)
	d, err := gatewayCall(context.Background(), http.MethodPost, activationPath, rec.Auth.Session, map[string]any{
		"inviteCode": upper,
		"deviceId":   rec.Auth.DeviceID,
	})
	if err != nil {
		return false, err
	}
	invalidateActivity("")
	resetPointsCache()
	invalidateUsage(rec.Name)
	return d["activated"] == true || d["alreadyActivated"] == true, nil
}
