package main

import (
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	// providerName 是插件 id，也是 CPA 在 /v1/models 里展示的 provider 键。
	providerName = "deveco-provider"
	// authFilePrefix 与 providerName 解耦：凭据文件名是 "<prefix><uid>.json"，
	// 宿主按前缀过滤。从 providerName 派生会在改名时静默搁浅全部凭据。
	authFilePrefix = "deveco-"

	pluginVersion = "0.3.1"
	pluginRepo    = "https://github.com/luode0320/cpa-workbuddy-plugin"

	// defaultUpstreamBase 是华为 DevEco Code 的 MaaS 网关基址（官方二进制硬编码常量）。
	defaultUpstreamBase = "https://cn.devecostudio.huawei.com"
	// defaultAppID 是官方二进制硬编码的 DevEco 应用 id。
	defaultAppID = "1008"
	// defaultCallbackPort 对齐官方客户端的默认回调端口；0 表示随机端口。
	defaultCallbackPort = 0
	// defaultCallbackBindHost 默认只监听本机回环地址。
	defaultCallbackBindHost = "127.0.0.1"
	// defaultClientVersion 是上报给上游的 CLI 插件版本号，
	// 官方二进制用 CLI.<version> 形态请求模型清单。
	defaultClientVersion = "0.2.6"
	// defaultRefreshIntervalSecs 是交给宿主的续期节奏。
	// access token 有效期未实测，取保守值：宁可多续几次也不让凭据静默过期。
	defaultRefreshIntervalSecs = 20 * 60
	// minRefreshIntervalSecs 拒绝会让宿主高频打上游的畸形配置。
	minRefreshIntervalSecs = 300
	// defaultModelCacheSecs 是动态模型清单的缓存时长。
	defaultModelCacheSecs = 30 * 60
	// defaultRequestTimeoutSecs 是普通上游调用的超时。
	defaultRequestTimeoutSecs = 120
	// defaultResponseHeaderTimeoutSecs 是等待上游响应头的超时。
	//
	// 取 180 秒而非 60 秒：生产实测华为网关在 61 秒起会返回 502，
	// 而慢请求（长上下文 + 思考推理）首帧常在 60~220 秒。
	// 60 秒的响应头超时会把这些请求在拿到响应之前就掐断，
	// 让本可以成功的请求变成「timeout awaiting response headers」。
	defaultResponseHeaderTimeoutSecs = 180
	// defaultBalanceCheckIntervalSecs 是余额轮询周期。
	//
	// 取值与实施计划一致（900 秒）：上游配额按小时窗口刷新，
	// 轮询比刷新窗口更密只会多打上游、不会更早发现额度变化。
	defaultBalanceCheckIntervalSecs = 15 * 60
	// minBalanceCheckIntervalSecs 拒绝会让上游高频被打的畸形轮询配置。
	minBalanceCheckIntervalSecs = 60
)

// featureConfig 是插件自己拥有的配置切片，对应 plugins.configs.deveco-provider。
type featureConfig struct {
	// UpstreamBase 是华为网关基址，留空用官方默认值。
	UpstreamBase string `yaml:"upstream_base"`
	// AppID 是 DevEco 应用 id，正常无需修改。
	AppID string `yaml:"app_id"`
	// ClientVersion 是上报给模型清单接口的 CLI 版本号。
	ClientVersion string `yaml:"client_version"`
	// UserAgent 是出站 UA，留空用内置 Chrome 形态。
	UserAgent string `yaml:"user_agent"`
	// ProxyURL 是插件级上游代理，留空沿用宿主全局代理。
	ProxyURL string `yaml:"proxy_url"`
	// CallbackPort 是 OAuth 回环监听端口，0 表示随机。
	CallbackPort int `yaml:"callback_port"`
	// CallbackBindHost 是回环监听地址，容器内需改为 0.0.0.0。
	CallbackBindHost string `yaml:"callback_bind_host"`
	// RefreshIntervalSecs 是交给宿主的续期节奏（秒）。
	RefreshIntervalSecs *int `yaml:"refresh_interval_seconds"`
	// ModelCacheSecs 是动态模型清单缓存时长（秒）。
	ModelCacheSecs *int `yaml:"model_cache_seconds"`
	// RequestTimeoutSecs 是上游调用超时（秒）。
	RequestTimeoutSecs *int `yaml:"request_timeout_seconds"`
	// ResponseHeaderTimeoutSecs 是等待上游响应头的超时（秒）。
	ResponseHeaderTimeoutSecs *int `yaml:"response_header_timeout_seconds"`
	// ExcludeModels 是拒绝暴露与转发的模型 id（精确或尾部 * 前缀）。
	ExcludeModels []string `yaml:"exclude_models"`
	// PublicBaseURL 是用户浏览器可访问的插件公网基址，留空则回退观测到的外部 origin。
	PublicBaseURL string `yaml:"public_base_url"`
	// BalanceGuardEnabled 控制是否启用余额耗尽自动禁用与恢复。
	BalanceGuardEnabled *bool `yaml:"balance_guard_enabled"`
	// BalanceCheckIntervalSecs 是余额轮询周期（秒）。
	BalanceCheckIntervalSecs *int `yaml:"balance_check_interval_seconds"`
	// ModelCooldownEnabled 控制是否启用模型级失败冷却。
	ModelCooldownEnabled *bool `yaml:"model_cooldown_enabled"`
	// ThinkingMode 控制插件是否注入思考开关。
	//
	// 取值 auto（默认，不注入）/ on（注入 enabled）/ off（不注入）。
	ThinkingMode string `yaml:"thinking_mode"`
	// CPAManagementURL 是宿主管理 API 地址，留空用默认值。
	CPAManagementURL string `yaml:"cpa_management_url"`
	// CPAManagementKey 是宿主管理 API 密钥，留空则不做管理 API 同步。
	CPAManagementKey string `yaml:"cpa_management_key"`
}

var (
	cfgMu     sync.RWMutex
	activeCfg = defaultFeatureConfig()
)

// defaultFeatureConfig 返回出厂默认配置。
func defaultFeatureConfig() featureConfig {
	return featureConfig{
		UpstreamBase:     defaultUpstreamBase,
		AppID:            defaultAppID,
		ClientVersion:    defaultClientVersion,
		CallbackPort:     defaultCallbackPort,
		CallbackBindHost: defaultCallbackBindHost,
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
func loadConfig(raw []byte) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	next := featureConfig{}
	if err := yaml.Unmarshal(raw, &next); err != nil {
		logWarn("config parse failed, keeping previous configuration", map[string]any{"error": err.Error()})
		return
	}
	cfgMu.Lock()
	activeCfg = next
	cfgMu.Unlock()
	logInfo("plugin config loaded", map[string]any{
		"upstream_base":  next.upstreamBase(),
		"app_id":         next.appID(),
		"client_version": next.clientVersion(),
		"callback":       next.callbackBindHost(),
	})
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
