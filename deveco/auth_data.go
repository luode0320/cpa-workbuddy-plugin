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
// 最近修改时间：2026-12-13 02:50:00；改动原因：新增 DevEco 凭据到宿主契约的转换。
//
// metadata 必须带齐续期调度键。宿主的自动续期循环按
// NextRefreshAfter -> RefreshEvaluator -> refresh_interval_seconds -> ProviderRefreshLead
// 顺序解析触发点；deveco 不在宿主 refreshLeadFactories 里，也没有暴露
// RefreshEvaluator，缺 refresh_interval_seconds 时第三步取不到、第四步返回 nil，
// 凭据会在一次性的 NextRefreshAfter 过期后直接从刷新堆里掉出去，再也不会被续期。
//
// access_token / refresh_token 是宿主 authHasRefreshCredential 读取的键，
// 它们同时启用宿主的 401 兜底续期，并让凭据列表渲染到期列。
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
		"disabled": false,
		"note":     sa.Note,
	}
	if token := strings.TrimSpace(sa.Auth.AccessToken); token != "" {
		metadata["access_token"] = token
	}
	if token := strings.TrimSpace(sa.Auth.JWTToken); token != "" {
		metadata["refresh_token"] = token
		metadata["refresh_interval_seconds"] = currentConfig().refreshIntervalSeconds()
	}
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		metadata["expires_at"] = exp
	} else if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
		metadata["expires_at"] = exp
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
// 最近修改时间：2026-12-13 02:50:00；改动原因：新增 DevEco 续期调度。
//
// access token 有效期未实测，因此调度不贴到期时间，而是按固定节奏续期：
// 每轮续期都会拿到新 token，即使上游给的期限比预期长也不影响正确性。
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
	return now.Add(time.Duration(currentConfig().refreshIntervalSeconds()) * time.Second)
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
