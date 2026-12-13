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
