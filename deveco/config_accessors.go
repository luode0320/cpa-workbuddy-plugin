package main

import (
	"strings"
	"time"
)

// upstreamBase 返回华为网关基址（去掉尾部斜杠）。
//
// [参数] 无。
// [返回] string：网关基址。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) upstreamBase() string {
	if v := strings.TrimSpace(c.UpstreamBase); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultUpstreamBase
}

// appID 返回 DevEco 应用 id。
//
// [参数] 无。
// [返回] string：应用 id。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) appID() string {
	if v := strings.TrimSpace(c.AppID); v != "" {
		return v
	}
	return defaultAppID
}

// clientVersion 返回上报给模型清单接口的 CLI 版本号。
//
// [参数] 无。
// [返回] string：CLI 版本号。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) clientVersion() string {
	if v := strings.TrimSpace(c.ClientVersion); v != "" {
		return v
	}
	return defaultClientVersion
}

// userAgent 返回出站 UA；留空时用内置 Chrome 形态。
//
// [参数] 无。
// [返回] string：User-Agent。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) userAgent() string {
	if v := strings.TrimSpace(c.UserAgent); v != "" {
		return v
	}
	return defaultUserAgent
}

// proxyURL 返回插件级代理地址。
//
// [参数] 无。
// [返回] string：代理地址，空串表示不单独设置。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) proxyURL() string {
	return strings.TrimSpace(c.ProxyURL)
}

// callbackBindHost 返回回环监听地址。
//
// [参数] 无。
// [返回] string：监听地址。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) callbackBindHost() string {
	if v := strings.TrimSpace(c.CallbackBindHost); v != "" {
		return v
	}
	return defaultCallbackBindHost
}

// callbackPort 返回固定回调端口，0 表示随机端口。
//
// [参数] 无。
// [返回] int：端口号。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) callbackPort() int {
	if c.CallbackPort < 0 || c.CallbackPort > 65535 {
		return 0
	}
	return c.CallbackPort
}

// refreshIntervalSeconds 返回交给宿主的续期节奏。
//
// [参数] 无。
// [返回] int：秒数。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) refreshIntervalSeconds() int {
	if c.RefreshIntervalSecs == nil {
		return defaultRefreshIntervalSecs
	}
	if *c.RefreshIntervalSecs < minRefreshIntervalSecs {
		return minRefreshIntervalSecs
	}
	return *c.RefreshIntervalSecs
}

// modelCacheSeconds 返回动态模型清单缓存时长。
//
// [参数] 无。
// [返回] int：秒数，0 表示不缓存。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) modelCacheSeconds() int {
	if c.ModelCacheSecs == nil {
		return defaultModelCacheSecs
	}
	if *c.ModelCacheSecs < 0 {
		return 0
	}
	return *c.ModelCacheSecs
}

// publicBaseURL 返回用户浏览器可访问的插件公网基址。
//
// [参数] 无。
// [返回] string：公网基址，留空时为空串。
// 最近修改时间：2026-12-13 14:20:00；改动原因：新增，供桥接页地址选择用户可访问 origin。
func (c featureConfig) publicBaseURL() string {
	return strings.TrimSpace(c.PublicBaseURL)
}

// requestTimeout 返回上游调用超时时长。
//
// [参数] 无。
// [返回] time.Duration：超时时长。
// 最近修改时间：2026-12-13 02:40:00；改动原因：拆分配置访问器以满足单文件 200 行基线。
func (c featureConfig) requestTimeout() time.Duration {
	if c.RequestTimeoutSecs == nil {
		return defaultRequestTimeoutSecs * time.Second
	}
	if *c.RequestTimeoutSecs <= 0 {
		return defaultRequestTimeoutSecs * time.Second
	}
	return time.Duration(*c.RequestTimeoutSecs) * time.Second
}

// thinkingMode 返回思考开关的注入策略。
//
// 留空或无法识别时回落到 auto：插件不干预思考开关，由上游自行决定。
//
// [参数] 无。
// [返回] string：注入策略，取值为 thinkingModeAuto / thinkingModeOn 之一。
// 最近修改时间：2026-12-14 02:40:00；改动原因：新增，思考注入改为可配置。
func (c featureConfig) thinkingMode() string {
	switch strings.ToLower(strings.TrimSpace(c.ThinkingMode)) {
	case thinkingModeOn:
		return thinkingModeOn
	case thinkingModeOff, thinkingModeAuto:
		return thinkingModeAuto
	default:
		return thinkingModeAuto
	}
}

// responseHeaderTimeout 返回等待上游响应头的超时时长。
//
// 该值必须大于上游网关的首字节容忍时间，否则慢请求会在拿到响应前被掐断。
// 留空或畸形值都回落到出厂默认，不放大成无上限等待。
//
// [参数] 无。
// [返回] time.Duration：响应头超时时长。
// 最近修改时间：2026-12-14 02:30:00；改动原因：新增，修复 60 秒硬编码截断慢请求。
func (c featureConfig) responseHeaderTimeout() time.Duration {
	if c.ResponseHeaderTimeoutSecs == nil {
		return defaultResponseHeaderTimeoutSecs * time.Second
	}
	if *c.ResponseHeaderTimeoutSecs <= 0 {
		return defaultResponseHeaderTimeoutSecs * time.Second
	}
	return time.Duration(*c.ResponseHeaderTimeoutSecs) * time.Second
}
