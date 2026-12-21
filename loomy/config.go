package main

import (
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	// providerName 是插件 id，也是 CPA 在 /v1/models 里展示的 provider 键。
	providerName = "loomy-provider"
	// authFilePrefix 与 providerName 解耦：凭据文件名是 "<prefix><uid>.json"，
	// 宿主按前缀过滤。从 providerName 派生会在改名时静默搁浅全部凭据。
	authFilePrefix = "loomy-"
	// modelPrefix 是模型路由前缀，用户请求里的模型 id 带这个前缀。
	modelPrefix = "loomy/"

	pluginVersion = "0.1.8"
	pluginRepo    = "https://github.com/luode0320/cpa-workbuddy-plugin"
	// pluginLogoURL 是插件在 CPA 管理中心展示的图标地址，走仓库自托管 assets/icons。
	pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/Loomy.png"

	// defaultUpstreamBase 是 Loomy 网关基址。
	defaultUpstreamBase = "https://loomyad.xunfei.cn/api/v1"
	// defaultAccountBase 是 Loomy 工作区账号服务基址，cookie 换票走这里。
	defaultAccountBase = "https://loomy.xunfei.cn"
	// defaultModelCacheSecs 是动态模型清单的缓存时长，30 分钟。
	defaultModelCacheSecs = 30 * 60
	// defaultRequestTimeoutSecs 是普通上游调用的超时。
	defaultRequestTimeoutSecs = 120
	// defaultResponseHeaderTimeoutSecs 是等待上游响应头的超时。
	defaultResponseHeaderTimeoutSecs = 180
)

// featureConfig 是插件自己拥有的配置切片，对应 plugins.configs.loomy-provider。
type featureConfig struct {
	// UpstreamBase 是 Loomy 网关基址，留空用默认值。
	UpstreamBase string `yaml:"upstream_base"`
	// AccountBase 是 Loomy 工作区账号服务基址。
	AccountBase string `yaml:"account_base"`
	// ProxyURL 是插件级上游代理，留空沿用宿主全局代理。
	ProxyURL string `yaml:"proxy_url"`
	// UserAgent 是出站 UA，留空用内置形态。
	UserAgent string `yaml:"user_agent"`
	// ModelCacheSecs 是动态模型清单缓存时长（秒），0 表示每次回源。
	ModelCacheSecs *int `yaml:"model_cache_seconds"`
	// RequestTimeoutSecs 是上游调用超时（秒）。
	RequestTimeoutSecs *int `yaml:"request_timeout_seconds"`
	// ResponseHeaderTimeoutSecs 是等待上游响应头的超时（秒）。
	ResponseHeaderTimeoutSecs *int `yaml:"response_header_timeout_seconds"`
	// ExcludeModels 是拒绝暴露与转发的模型 id（精确或尾部 * 前缀）。
	ExcludeModels []string `yaml:"exclude_models"`
}

var (
	cfgMu     sync.RWMutex
	activeCfg = defaultFeatureConfig()
)

// defaultFeatureConfig 返回出厂默认配置。
func defaultFeatureConfig() featureConfig {
	return featureConfig{
		UpstreamBase: defaultUpstreamBase,
		AccountBase:  defaultAccountBase,
	}
}

// currentConfig 返回当前生效配置快照。
func currentConfig() featureConfig {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return activeCfg
}

// loadConfig 解析宿主在 plugin.register / plugin.reconfigure 下发的配置。
// 解析失败保留上一份配置，避免一次畸形 YAML 打断已工作的凭据。
//
// [参数] raw 宿主下发的 YAML 配置字节。
// [返回] 无。
// 最近修改时间：2026-12-20 20:30:00；改动原因：新增 Loomy 插件配置加载。
func loadConfig(raw []byte) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	next := featureConfig{}
	if err := yaml.Unmarshal(raw, &next); err != nil {
		return
	}
	cfgMu.Lock()
	activeCfg = next
	cfgMu.Unlock()
}

// upstreamBase 返回生效的网关基址，留空回落到默认值。
func (c featureConfig) upstreamBase() string {
	if v := strings.TrimSpace(c.UpstreamBase); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultUpstreamBase
}

// accountBase 返回生效的账号服务基址，留空回落到默认值。
func (c featureConfig) accountBase() string {
	if v := strings.TrimSpace(c.AccountBase); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultAccountBase
}

// modelCacheSeconds 返回生效的模型缓存时长（秒）。
func (c featureConfig) modelCacheSeconds() int {
	if c.ModelCacheSecs != nil {
		if *c.ModelCacheSecs <= 0 {
			return 0
		}
		return *c.ModelCacheSecs
	}
	return defaultModelCacheSecs
}

// requestTimeoutSeconds 返回生效的上游调用超时（秒）。
func (c featureConfig) requestTimeoutSeconds() int {
	if c.RequestTimeoutSecs != nil && *c.RequestTimeoutSecs > 0 {
		return *c.RequestTimeoutSecs
	}
	return defaultRequestTimeoutSecs
}

// responseHeaderTimeoutSeconds 返回生效的响应头等待超时（秒）。
func (c featureConfig) responseHeaderTimeoutSeconds() int {
	if c.ResponseHeaderTimeoutSecs != nil && *c.ResponseHeaderTimeoutSecs > 0 {
		return *c.ResponseHeaderTimeoutSecs
	}
	return defaultResponseHeaderTimeoutSecs
}

// modelExcluded 判定模型 id 是否被插件配置排除。
func modelExcluded(model string) bool {
	model = strings.TrimSpace(strings.ToLower(model))
	if model == "" {
		return false
	}
	for _, rule := range currentConfig().ExcludeModels {
		rule = strings.TrimSpace(strings.ToLower(rule))
		if rule == "" {
			continue
		}
		if strings.HasSuffix(rule, "*") {
			if strings.HasPrefix(model, strings.TrimSuffix(rule, "*")) {
				return true
			}
			continue
		}
		if model == rule {
			return true
		}
	}
	return false
}
