package main

import (
	"encoding/json"
	"fmt"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// buildAuthFileJSON 构造 host.auth.save 的落盘正文。
//
// [参数] sa 解析后的凭据；disabled 是否禁用。
// [返回] []byte 落盘正文；error 序列化失败原因。
// 最近修改时间：2026-12-14 04:40:00；改动原因：保留 refreshedAt 顶层键，避免续期基准在导入/登录后丢失。
//
// 正文必须是「顶层元数据 + 嵌套 auth/account」形态：宿主据 type/provider 认领，
// parseStored 据 auth 键走嵌套分支，两边都靠这一层结构对齐。
//
// refreshedAt 必须显式带出：这个函数是白名单式构造，只挑要落的键，
// 不带它就会在导入或重新登录后丢掉续期基准，
// 主动续期判定会误判成「从未续期过」而立刻多刷一次。
func buildAuthFileJSON(sa *storedAuth, disabled bool) ([]byte, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil storedAuth")
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		return nil, err
	}
	var nested map[string]any
	if err := json.Unmarshal(raw, &nested); err != nil {
		return nil, err
	}
	payload := map[string]any{
		"type":     providerName,
		"provider": providerName,
		"logo":     pluginLogoURL,
		"disabled": disabled,
		"note":     sa.Note,
		"auth":     nested["auth"],
		"account":  nested["account"],
	}
	if sa.RefreshedAt > 0 {
		payload["refreshedAt"] = sa.RefreshedAt
	}
	return json.Marshal(payload)
}

// hostAuthSaveJSON 通过宿主保存一个认证文件。
//
// [参数] name 文件名；raw 文件正文。
// [返回] error 保存失败原因。
// 最近修改时间：2026-12-13 06:40:00；改动原因：新增面板授权登录落盘。
func hostAuthSaveJSON(name string, raw []byte) error {
	if name == "" {
		return fmt.Errorf("empty auth file name")
	}
	body, err := json.Marshal(pluginapi.HostAuthSaveRequest{Name: name, JSON: raw})
	if err != nil {
		return err
	}
	rawEnv, err := hostCall(pluginabi.MethodHostAuthSave, body)
	if err != nil {
		return fmt.Errorf("host.auth.save: %w", err)
	}
	if _, err := unwrapHostResult(rawEnv); err != nil {
		return fmt.Errorf("host.auth.save: %w", err)
	}
	return nil
}

// existingAuthDisabled 读取同名凭据当前的禁用状态。
//
// [参数] name 凭据文件名。
// [返回] bool：是否已禁用；没有同名凭据时为 false。
// 最近修改时间：2026-12-13 06:40:00；改动原因：新增面板授权登录落盘。
//
// 重新登录同一个账号时不能把宿主上已禁用的标记抹掉：
// 禁用是运营侧意图，续期和重登都不应替用户重新启用。
func existingAuthDisabled(name string) bool {
	entries, err := hostAuthList()
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name == name {
			return entry.Disabled
		}
	}
	return false
}
