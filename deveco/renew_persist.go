package main

import (
	"encoding/json"
	"fmt"
	"time"
)

// persistRenewedCredential 把换票结果落盘。
//
// 落盘策略是「保留原有顶层键，只改 token 与 refreshedAt」：
// 凭据文件里的 disabled、note、自有归属键都是运营侧状态，
// 整份反序列化再重新编码会把它们按默认值抹掉，
// 用户手工禁用的账号会被一次后台续期静默解封。
//
// 未改动的键用 json.RawMessage 原样保留，
// 保证凭据文件除了受管键之外逐字不变。
//
// [参数] authIndex 凭据索引；sa 换票后的凭据。
// [返回] error 落盘失败原因。
// 最近修改时间：2026-12-14 05:40:00；改动原因：新增，续期结果落盘。
func persistRenewedCredential(authIndex string, sa *storedAuth) error {
	if sa == nil {
		return fmt.Errorf("renew persist: nil credential")
	}
	record, err := hostAuthGetRecord(authIndex)
	if err != nil {
		return fmt.Errorf("renew persist: host.auth.get: %w", err)
	}
	if len(record.JSON) == 0 {
		return fmt.Errorf("renew persist: credential %s has no payload", authIndex)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(record.JSON, &obj); err != nil {
		return fmt.Errorf("renew persist: decode credential: %w", err)
	}
	authRaw, err := json.Marshal(sa.Auth)
	if err != nil {
		return fmt.Errorf("renew persist: encode auth: %w", err)
	}
	obj["auth"] = authRaw
	refreshedRaw, err := json.Marshal(sa.RefreshedAt)
	if err != nil {
		return fmt.Errorf("renew persist: encode refreshedAt: %w", err)
	}
	obj["refreshedAt"] = refreshedRaw
	// 删除陈旧的 refresh_interval_seconds：
	// 0.3.x 之前的版本把它设为 1200（20 分钟），宿主读到后会把凭据
	// 按 20 分钟排进自动续期堆，每次到期都真调一次插件换票。
	// 新版本不再下发这个键，但物理文件里旧的值还在，
	// 不删掉的话重启后宿主仍会按旧节奏空打上游。
	delete(obj, "refresh_interval_seconds")
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return fmt.Errorf("renew persist: encode credential: %w", err)
	}
	if err := writeAuthFileAtomic(record.Path, out); err != nil {
		return fmt.Errorf("renew persist: %w", err)
	}
	return nil
}

// refreshedAtFromRaw 读取凭据原里的 refreshedAt 时间戳。
//
// [参数] raw 凭据原文。
// [返回] int64：refreshedAt 秒时间戳；缺失或非法时为 0。
// 最近修改时间：2026-12-14 05:40:00；改动原因：新增，续期基准读取。
func refreshedAtFromRaw(raw []byte) int64 {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return 0
	}
	value, ok := obj["refreshedAt"]
	if !ok {
		return 0
	}
	var ts int64
	if err := json.Unmarshal(value, &ts); err != nil {
		return 0
	}
	return ts
}

// refreshedAtText 把 refreshedAt 渲染成可读时刻，供面板与日志使用。
//
// [参数] ts 秒时间戳。
// [返回] string：RFC3339 时刻；ts 为 0 时返回空串。
// 最近修改时间：2026-12-14 05:40:00；改动原因：新增，续期基准展示。
func refreshedAtText(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).Format(time.RFC3339)
}

