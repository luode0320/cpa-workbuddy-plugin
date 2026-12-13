package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// 本文件实现「活跃实例自检」，防止已退役的插件实例继续改账号禁用状态。
//
// 为什么必须有它（2026-11-08 生产实证）：宿主热重载时只把旧实例标记为
// retired，并不会调用它的 plugin.shutdown——shutdown 只在 Unload / ShutdownAll
// 时才触发。旧实例的余额轮询器于是继续存活，并按它自己那份编译期的旧判据
// 把账号重新禁用，直接引发连续 503。
//
// 防御方式：写盘前向宿主问一次「当前活跃的 deveco-provider 是哪个 .so」，
// 路径里的版本号不是自己就整轮放弃写盘。宿主查不到自身条目时放行：
// 未知不等于已退役。

const (
	// activeGuardPathPrefix 是宿主 plugins 列表里 path 字段的插件文件名前缀。
	//
	// 路径形如 plugins/linux/amd64/deveco-provider-v0.1.5.so，
	// 这里只取到版本号之前的稳定部分，避免不同平台的目录差异。
	activeGuardPathPrefix = "deveco-provider-v"
	// activeGuardVersionSuffix 是版本号在 .so 文件名里的分隔后缀。
	activeGuardVersionSuffix = ".so"
)

// activeGuardFetch 是自检函数的注入点，供单测替换。
//
// 生产实现会真发一次宿主请求；单测换成假实现即可覆盖
// 「已退役」与「仍是活跃实例」两条分支，不需要宿主环境。
var activeGuardFetch = fetchHostActivePluginPath

// hostPluginEntry 是宿主 GET /v0/management/plugins 返回的单条插件信息。
//
// 只取本文件需要的字段：id 用于定位自身条目，path 用于比对版本。
type hostPluginEntry struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// fetchHostActivePluginPath 查询宿主当前活跃的 deveco-provider 插件路径。
//
// [参数] 无。
// [返回] 宿主返回的 path 字段；查不到或出错时返回空串。
// 最近修改时间：2026-12-13 21:10:00；改动原因：新增退役实例自检的数据来源。
func fetchHostActivePluginPath() string {
	url, key := loadedCPAManagement()
	if key == "" {
		return ""
	}
	req, errBuild := http.NewRequest(http.MethodGet, url+"/v0/management/plugins", nil)
	if errBuild != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, errDo := hostHTTPDO(req)
	if errDo != nil || resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var payload struct {
		Plugins []hostPluginEntry `json:"plugins"`
	}
	if errUnmarshal := json.Unmarshal(resp.Body, &payload); errUnmarshal != nil {
		return ""
	}
	for _, entry := range payload.Plugins {
		if entry.ID == providerName {
			return entry.Path
		}
	}
	return ""
}

// activeInstanceIsCurrent 判断当前实例是否仍是宿主认可的活跃实例。
//
// 判据是「宿主报告的 path 里的版本号 == 自己编译期的版本号」。
// 宿主查不到自身条目时返回 true：宁可放行也不要在宿主接口异常时
// 把所有账号的禁用状态卡住不动。
//
// [参数] 无。
// [返回] bool：true 表示可以继续写盘。
// 最近修改时间：2026-12-13 21:10:00；改动原因：新增退役实例写盘防护。
func activeInstanceIsCurrent() bool {
	hostPath := activeGuardFetch()
	if strings.TrimSpace(hostPath) == "" {
		return true
	}
	return strings.Contains(hostPath, activeGuardPathPrefix+pluginVersion+activeGuardVersionSuffix)
}

// ensureActiveInstanceBeforeWrite 在写盘前做一次活跃实例自检。
//
// 返回 false 时调用方必须放弃本轮所有写盘动作（禁用、解禁、标记更新）。
//
// [参数] 无。
// [返回] bool：true 表示当前实例仍是活跃实例，可以写盘。
// 最近修改时间：2026-12-13 21:10:00；改动原因：新增，热重载后旧实例不得写盘。
func ensureActiveInstanceBeforeWrite() bool {
	if activeInstanceIsCurrent() {
		return true
	}
	logWarn("plugin instance is retired, skipping this round of auth file writes", map[string]any{
		"version": pluginVersion,
	})
	return false
}

// describeActiveGuardState 返回自检状态的诊断文本，供面板与日志使用。
//
// [参数] 无。
// [返回] string：人类可读的状态描述。
// 最近修改时间：2026-12-13 21:10:00；改动原因：新增，诊断辅助。
func describeActiveGuardState() string {
	hostPath := activeGuardFetch()
	if strings.TrimSpace(hostPath) == "" {
		return fmt.Sprintf("unknown (host did not report deveco-provider path, instance version %s)", pluginVersion)
	}
	if activeInstanceIsCurrent() {
		return fmt.Sprintf("active (host path %s)", hostPath)
	}
	return fmt.Sprintf("retired (host path %s, instance version %s)", hostPath, pluginVersion)
}
