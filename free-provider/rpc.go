package main

// 本文件承载与宿主桥无关的纯 Go 逻辑：RPC 方法分发、错误码常量与标识响应。
// 它不含 `import "C"`，因此 CGO_ENABLED=0 时依然参与编译，桩文件（host_nocgo.go）
// 只需要补齐 host RPC 与信封辅助函数即可让整包测试通过。

import (
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func handleMethod(method string, requestJSON []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		configure(requestJSON)
		bootstrapAuthOnce()
		return marshalOKEnvelope(registration()), nil
	case pluginabi.MethodPluginQuiesce:
		return marshalOKEnvelope(struct{}{}), nil
	case pluginabi.MethodAuthIdentifier, pluginabi.MethodExecutorIdentifier:
		return marshalOKEnvelope(identifierResponse{Identifier: providerName}), nil
	case pluginabi.MethodAuthParse:
		return marshalOKEnvelope(handleParseAuth(requestJSON)), nil
	case pluginabi.MethodAuthRefresh:
		return marshalOKEnvelope(handleRefreshAuth(requestJSON)), nil
	case pluginabi.MethodModelStatic:
		return marshalOKEnvelope(handleStaticModels(requestJSON)), nil
	case pluginabi.MethodModelForAuth:
		return marshalOKEnvelope(handleModelsForAuth(requestJSON)), nil
	case pluginabi.MethodExecutorExecute:
		result, execErr := handleExecute(requestJSON)
		if execErr != nil {
			return marshalErrorEnvelopeFrom(execErr), nil
		}
		return marshalOKEnvelope(result), nil
	case pluginabi.MethodExecutorExecuteStream:
		return handleExecuteStream(requestJSON)
	case pluginabi.MethodExecutorCountTokens:
		return marshalErrorEnvelope("unsupported_method", "count_tokens is not supported by free-provider"), nil

	case pluginabi.MethodUsageHandle:
		if err := handleUsage(requestJSON); err != nil {
			return marshalErrorEnvelope("usage_log_failed", err.Error()), nil
		}
		return marshalOKEnvelope(struct{}{}), nil
	case pluginabi.MethodManagementRegister:
		payload, mgmtErr := handleManagementRoutes(requestJSON)
		if mgmtErr != nil {
			return marshalErrorEnvelope("management_register_failed", mgmtErr.Error()), nil
		}
		return marshalOKEnvelope(payload), nil
	case pluginabi.MethodManagementHandle:
		resp, mgmtErr := handleManagement(requestJSON)
		if mgmtErr != nil {
			return marshalErrorEnvelope("management_handle_failed", mgmtErr.Error()), nil
		}
		return marshalOKEnvelope(resp), nil
	default:
		return marshalErrorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

const (
	pluginErrorCode = "plugin_error"
)
