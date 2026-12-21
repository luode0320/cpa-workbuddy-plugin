// headers.go 定义上游请求头名称常量、指纹结构与请求头写入函数。
package main

import (
	"net/http"
	"strings"
)

const (
	// headerClientName 是客户端名称请求头。
	headerClientName = "x-client-name"
	// headerClientPlatform 是桌面平台请求头。
	headerClientPlatform = "x-client-platform"
	// headerClientVersion 是客户端版本请求头。
	headerClientVersion = "x-client-version"
	// headerClientOSVersion 是客户端系统版本请求头。
	headerClientOSVersion = "x-client-os-version"
	// headerClientChannel 是发布渠道请求头。
	headerClientChannel = "x-client-channel"
	// headerClientDeviceID 是设备标识请求头。
	headerClientDeviceID = "x-client-device-id"
	// headerSessionID 是会话标识请求头。
	headerSessionID = "X-RACCOON-Session-ID"
	// headerTurnID 是轮次标识请求头。
	headerTurnID = "X-RACCOON-Turn-ID"
	// headerTitle 是会话标题请求头。
	headerTitle = "X-RACCOON-Title"
	// headerCallKind 是调用类型请求头。
	headerCallKind = "X-RACCOON-Call-Kind"
	// defaultCallKind 是调用类型缺省值。
	defaultCallKind = "chat"
)

// fingerprint 是上游客户端指纹配置，全部字段由插件配置驱动。
type fingerprint struct {
	// ClientName 对应请求头 x-client-name。
	ClientName string
	// ClientVersion 对应请求头 x-client-version。
	ClientVersion string
	// OSVersion 对应请求头 x-client-os-version。
	OSVersion string
	// DesktopPlatform 对应请求头 x-client-platform。
	DesktopPlatform string
	// Channel 对应请求头 x-client-channel。
	Channel string
	// DeviceIDPrefix 对应请求头 x-client-device-id 的缺省回退值。
	DeviceIDPrefix string
}

// fingerprintFromConfig 把插件配置转换为指纹结构。
// [参数] cfg：插件配置快照。
// [返回] fingerprint：对应的指纹结构。
// 最近修改时间：2026-12-21；改动原因：TASK-02 新增指纹结构与配置转换。
func fingerprintFromConfig(cfg pluginConfig) fingerprint {
	return fingerprint{
		ClientName:      cfg.ClientName,
		ClientVersion:   cfg.ClientVersion,
		OSVersion:       cfg.OSVersion,
		DesktopPlatform: cfg.DesktopPlatform,
		Channel:         cfg.Channel,
		DeviceIDPrefix:  cfg.DeviceIDPrefix,
	}
}

// currentFingerprint 返回当前已加载配置对应的指纹快照。
// [参数] 无。
// [返回] fingerprint：指纹结构。
// 最近修改时间：2026-12-21；改动原因：TASK-02 提供读取当前指纹的入口。
func currentFingerprint() fingerprint {
	return fingerprintFromConfig(loadedPluginConfig())
}

// applyClientHeaders 把客户端指纹写入请求头；deviceID 为空时回退到指纹中的设备前缀。
// [参数] req：目标请求；fp：指纹结构；deviceID：按账号派生的设备标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现 6 个客户端请求头写入。
func applyClientHeaders(req *http.Request, fp fingerprint, deviceID string) {
	if req == nil {
		return
	}
	if deviceID == "" {
		deviceID = fp.DeviceIDPrefix
	}
	req.Header.Set(headerClientName, fp.ClientName)
	req.Header.Set(headerClientPlatform, fp.DesktopPlatform)
	req.Header.Set(headerClientVersion, fp.ClientVersion)
	req.Header.Set(headerClientOSVersion, fp.OSVersion)
	req.Header.Set(headerClientChannel, fp.Channel)
	req.Header.Set(headerClientDeviceID, deviceID)
}

// applySessionHeaders 把会话相关请求头写入请求；callKind 为空时使用缺省值 chat。
// [参数] req：目标请求；sessionID：会话标识；turnID：轮次标识；title：会话标题；callKind：调用类型。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-02 实现 4 个会话请求头写入。
func applySessionHeaders(req *http.Request, sessionID, turnID, title, callKind string) {
	if req == nil {
		return
	}
	if callKind == "" {
		callKind = defaultCallKind
	}
	req.Header.Set(headerSessionID, sessionID)
	req.Header.Set(headerTurnID, turnID)
	req.Header.Set(headerTitle, encodeHeaderTitle(title))
	req.Header.Set(headerCallKind, callKind)
}

// encodeHeaderTitle 把标题中的非可见 ASCII 字节做百分号编码，保证请求头值合法。
// [参数] title：原始标题。
// [返回] string：可安全写入请求头的标题。
// 最近修改时间：2026-12-21；改动原因：TASK-02 对齐 EXT-01 的 latinTitle 编码行为。
func encodeHeaderTitle(title string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(title))
	for i := 0; i < len(title); i++ {
		c := title[i]
		if c >= 0x20 && c < 0x7f {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}
