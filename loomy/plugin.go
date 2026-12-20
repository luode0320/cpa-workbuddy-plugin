package main

import (
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// identifierResponse 是标识类接口的回包。
type identifierResponse struct {
	Identifier string `json:"identifier"`
}

// registrationCapability 声明本插件提供的宿主集成点。
type registrationCapability struct {
	ModelProvider         bool                         `json:"model_provider"`
	AuthProvider          bool                         `json:"auth_provider"`
	Executor              bool                         `json:"executor"`
	QuotaProvider         bool                         `json:"quota_provider"`
	ManagementAPI         bool                         `json:"management_api"`
	Scheduler             bool                         `json:"scheduler"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
}

// registration 是插件向宿主登记的元数据。
type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

// pluginConfigFields 是插件向宿主声明的配置项。
//
// [参数] 无。
// [返回] []pluginapi.ConfigField 配置项清单。
// 最近修改时间：2026-12-20 20:30:00；改动原因：新增 Loomy 插件配置项声明。
func pluginConfigFields() []pluginapi.ConfigField {
	return []pluginapi.ConfigField{
		{
			Name:        "upstream_base",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Loomy 网关基址（默认 https://loomyad.xunfei.cn/api/v1）。",
		},
		{
			Name:        "account_base",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Loomy 工作区账号服务基址（默认 https://loomy.xunfei.cn）。",
		},
		{
			Name:        "proxy_url",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "插件级上游代理（留空沿用宿主全局代理）。",
		},
		{
			Name:        "user_agent",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "出站 User-Agent（留空使用内置形态）。",
		},
		{
			Name:        "model_cache_seconds",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "动态模型清单缓存时长（秒，默认 1800，0 表示每次回源）。",
		},
		{
			Name:        "request_timeout_seconds",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "上游调用超时（秒，默认 120）。",
		},
		{
			Name:        "response_header_timeout_seconds",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "等待上游响应头的超时（秒，默认 180）。",
		},
	}
}

// pluginRegistration 返回本插件的登记信息。
//
// [参数] 无。
// [返回] registration：登记信息。
// 最近修改时间：2026-12-21 01:10:00；改动原因：Metadata 补 Logo 字段，管理中心展示图标。
func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "Loomy",
			Version:          pluginVersion,
			Author:           "luode0320",
			GitHubRepository: pluginRepo,
			Logo:             pluginLogoURL,
			ConfigFields:     pluginConfigFields(),
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			QuotaProvider:         true,
			ManagementAPI:         true,
			Scheduler:             true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeBoth,
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
		},
	}
}
