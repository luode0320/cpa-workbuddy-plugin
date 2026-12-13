package main

import (
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// pluginLogoURL 是插件在管理中心展示的图标地址。
const pluginLogoURL = "https://developer.huawei.com/favicon.ico"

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

// pluginRegistration 返回本插件的登记信息。
//
// [参数] 无。
// [返回] registration：登记信息。
// 最近修改时间：2026-12-13 04:35:00；改动原因：新增 DevEco 插件登记。
func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "DevEco Code",
			Version:          pluginVersion,
			Author:           "luode0320",
			GitHubRepository: pluginRepo,
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{
					Name:        "upstream_base",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "华为 DevEco 网关基址（默认 https://cn.devecostudio.huawei.com）。",
				},
				{
					Name:        "app_id",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "DevEco 应用 id（默认 1008，与官方客户端一致）。",
				},
				{
					Name:        "client_version",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "上报给模型清单接口的 CLI 版本号（默认 0.2.6）。",
				},
				{
					Name:        "user_agent",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "出站 User-Agent（留空使用内置 Chrome 形态）。",
				},
				{
					Name:        "proxy_url",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "插件级上游代理（留空沿用宿主全局代理）。",
				},
				{
					Name:        "callback_port",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Description: "授权回调固定端口（默认 0 = 随机）。容器部署建议固定并发布同名端口。",
				},
				{
					Name:        "callback_bind_host",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "授权回调监听地址（默认 127.0.0.1；容器内需改为 0.0.0.0）。",
				},
				{
					Name:        "refresh_interval_seconds",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Description: "凭据续期节奏（秒，默认 1200，最小 300）。",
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
					Name:        "exclude_models",
					Type:        pluginapi.ConfigFieldTypeArray,
					Description: "隐藏并拒绝转发的模型 id（精确或尾部 * 前缀）。",
				},
				{
					Name:        "public_base_url",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "用户浏览器可访问的插件公网基址（如 https://cpa.example.com）；授权入口按它拼地址。",
				},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			QuotaProvider:         true,
			ManagementAPI:         true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeBoth,
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
		},
	}
}
