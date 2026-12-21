package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// handleMethod 把一次宿主 RPC 分派到对应处理器。
//
// 当前接通注册、标识、模型注册、认证解析与刷新、登录、执行器、配额、管理与调度九类方法，
// 其余方法返回明确的未实现错误，待对应周期落地后逐个接入。
//
// [参数] method 方法名；request 请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-21 05:40:00；改动原因：接入 scheduler.pick 分派。
func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		loadConfig(registrationConfigYAML(request))
		ensureScheduler()
		return okEnvelope(pluginRegistration())

	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return okEnvelope(map[string]any{"ok": true})

	case pluginabi.MethodModelStatic:
		return handleStaticModels()
	case pluginabi.MethodModelForAuth:
		return handleModelsForAuth(request)

	case pluginabi.MethodAuthIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})
	case pluginabi.MethodAuthParse:
		return handleParseAuth(request)
	case pluginabi.MethodAuthRefresh:
		return handleRefreshAuth(request)
	case pluginabi.MethodAuthLoginStart:
		return handleStartLogin(request)
	case pluginabi.MethodAuthLoginPoll:
		return handlePollLogin(request)

	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})
	case pluginabi.MethodExecutorExecute:
		return handleExecExecute(request)
	case pluginabi.MethodExecutorExecuteStream:
		return handleExecStream(request)

	case pluginabi.MethodQuotaIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})
	case pluginabi.MethodQuotaDescribe:
		return handleQuotaDescribe()
	case pluginabi.MethodQuotaFetch:
		return handleQuotaFetch(request)

	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistration())
	case pluginabi.MethodManagementHandle:
		return handleManagement(request)

	case pluginabi.MethodSchedulerPick:
		return handleSchedulerPick(request)

	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// registrationConfigYAML 取出宿主下发的插件配置块。
//
// 宿主把配置编码成 Go 的 []byte，线上形态要么是 base64 字符串，要么是原始 JSON 字符串。
//
// [参数] request 宿主请求字节。
// [返回] []byte YAML 字节；无配置时为 nil。
// 最近修改时间：2026-12-20 20:30:00；改动原因：新增插件配置提取。
func registrationConfigYAML(request []byte) []byte {
	if len(request) == 0 {
		return nil
	}
	var payload struct {
		ConfigYAML string `json:"config_yaml"`
	}
	if err := json.Unmarshal(request, &payload); err != nil {
		return request
	}
	raw := strings.TrimSpace(payload.ConfigYAML)
	if raw == "" {
		return nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return decoded
	}
	return []byte(raw)
}
