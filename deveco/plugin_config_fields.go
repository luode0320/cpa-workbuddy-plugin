package main

import (
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// pluginConfigFields 是插件向宿主声明的配置项。
//
// 拆成独立函数是为了把 pluginRegistration 的长度压到 80 行以内：
// 配置项是纯声明式数据，与登记信息不是同一类内容。
//
// 最近修改时间：2026-12-14 00:00:00；改动原因：新增余额守卫与模型冷却配置。
func pluginConfigFields() []pluginapi.ConfigField {
	return []pluginapi.ConfigField{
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
			Name:        "response_header_timeout_seconds",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "等待上游响应头的超时（秒，默认 180）。长上下文请求首帧可能超过 60 秒。",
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
		{
			Name:        "balance_guard_enabled",
			Type:        pluginapi.ConfigFieldTypeBoolean,
			Description: "是否启用余额耗尽自动禁用与额度回升自动恢复（默认开启）。",
		},
		{
			Name:        "balance_check_interval_seconds",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "余额轮询周期（秒，默认 600，最小 60）。",
		},
		{
			Name:        "model_cooldown_enabled",
			Type:        pluginapi.ConfigFieldTypeBoolean,
			Description: "是否启用模型级失败冷却（默认开启，冷却状态只存内存）。",
		},
		{
			Name:        "thinking_mode",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "思考开关注入策略：auto（默认，不注入，由上游决定）/ on（注入 enabled）/ off（不注入）。",
		},
		{
			Name:        "cpa_management_url",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "宿主管理 API 地址（默认 http://127.0.0.1:8317），用于把禁用状态写进路由真相源。",
		},
		{
			Name:        "cpa_management_key",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "宿主管理 API 密钥。留空则只做物理文件写盘，不调用管理 API。",
		},
	}
}
