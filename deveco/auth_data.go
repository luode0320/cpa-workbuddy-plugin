package main

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// toAuthData 把凭据包装成宿主认识的形态。
//
// [参数] sa 解析后的凭据。
// [返回] pluginapi.AuthData：交给宿主的凭据记录。
// 最近修改时间：2026-12-14 03:20:00；改动原因：移除 refresh_interval_seconds，避免宿主按小时级节奏触发真换票。
//
// access_token / refresh_token 是宿主 authHasRefreshCredential 读取的键，
// 它们同时启用宿主的 401 兜底续期，并让凭据列表渲染到期列。
//
// 为什么这里不下发 refresh_interval_seconds：
// 宿主读到该键后会把凭据按这个间隔排进自动续期堆，
// 每次到期都会真的调一次插件的 RefreshAuth。
// 而插件入口按「保住宿主 401 应急续期」的要求必须无条件换票，
// 两者相乘的结果是「每小时真换一张票」，
// 与「每 8 小时至少主动续一次、其余时间不空打上游」的口径直接冲突。
// 与已上线的 workbuddy/traework 同构：宿主只在 401 时来，
// 主动续期由插件自己的 keepaliveDue 按 refreshed_at 驱动。
//
// 代价与对策：宿主刷新成功后会把 NextRefreshAfter 清零，
// 而 deveco 不在宿主 refreshLeadFactories 里、也没暴露 RefreshEvaluator，
// 凭据会从自动续期堆里掉出去、不再被宿主定时询问。
// 这不影响续期本身——主动续期由插件自有循环负责，
// 401 应急路径由宿主按需触发，两者都不依赖这条调度键。
func toAuthData(sa *storedAuth) pluginapi.AuthData {
	storage, _ := json.Marshal(sa)
	uid := strings.TrimSpace(sa.Account.UID)
	if uid == "" {
		uid = "default"
	}
	fileName := authFilePrefix + uid + ".json"
	metadata := map[string]any{
		"type":     providerName,
		"uid":      uid,
		"name":     sa.Account.Name,
		"nickname": sa.Account.Nickname,
		"note":     sa.Note,
	}
	if token := strings.TrimSpace(sa.Auth.AccessToken); token != "" {
		metadata["access_token"] = token
	}
	if token := strings.TrimSpace(sa.Auth.JWTToken); token != "" {
		metadata["refresh_token"] = token
	}
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		metadata["expires_at"] = exp
	} else if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
		metadata["expires_at"] = exp
	}
	// refreshed_at 同步进 metadata：宿主落盘时会把 metadata 合并进物理文件，
	// 顶层键因此能在重启后继续存活，主动续期判定不会因为换进程而丢失基准。
	if sa.RefreshedAt > 0 {
		metadata["refreshed_at"] = sa.RefreshedAt
	}
	return pluginapi.AuthData{
		Provider:         providerName,
		ID:               fileName,
		FileName:         fileName,
		Label:            strings.TrimSpace(sa.displayName()),
		StorageJSON:      storage,
		Metadata:         metadata,
		NextRefreshAfter: nextRefreshAfterWithBackoff(renewScheduleParams{Auth: sa, AuthID: fileName}),
	}
}

// nextRefreshAfter 告诉宿主何时再次调用续期。
//
// [参数] sa 解析后的凭据。
// [返回] time.Time：下次续期的时刻。
// 最近修改时间：2026-12-14 04:35:00；改动原因：改为判定粒度，换票节奏交给 keepaliveDue。
//
// 这个时刻是「宿主多久来问一次」，不是「多久换一次票」：
// 宿主 refresh 成功后会把 NextRefreshAfter 清零，下一轮重新回到 metadata 的
// refresh_interval_seconds，因此真正的换票节奏只能由插件侧的 keepaliveDue 决定。
// 无法续期的凭据（缺 jwtToken）被排到远期，避免宿主空转。
// 连续续期失败时的退避叠加在固定节奏之上，见 nextRefreshAfterWithBackoff。
func nextRefreshAfter(sa *storedAuth) time.Time {
	now := time.Now().UTC()
	if sa == nil {
		return now.Add(24 * time.Hour)
	}
	if strings.TrimSpace(sa.Auth.JWTToken) == "" {
		return now.Add(30 * 24 * time.Hour)
	}
	return now.Add(keepaliveCheckInterval)
}

// isDevEcoAuthEntry 判断一条宿主凭据记录是否属于本插件。
//
// 文件名前缀是唯一可靠判据：老凭据可能没有 type/provider 字段，
// 此时 EqualFold("", providerName) 会把它们误排除。
func isDevEcoAuthEntry(e pluginapi.HostAuthFileEntry) bool {
	if strings.EqualFold(strings.TrimSpace(e.Provider), providerName) ||
		strings.EqualFold(strings.TrimSpace(e.Type), providerName) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.Name)), authFilePrefix)
}
