package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const pluginLogoURL = "https://lobsterai.youdao.com/portal/lobsterai-logo.png"

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

type registrationCapability struct {
	ModelProvider         bool                         `json:"model_provider"`
	AuthProvider          bool                         `json:"auth_provider"`
	Executor              bool                         `json:"executor"`
	QuotaProvider         bool                         `json:"quota_provider"`
	ManagementAPI         bool                         `json:"management_api"`
	ModelRouter           bool                         `json:"model_router"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "Lobster",
			Version:          pluginVersion,
			Author:           "luode0320 (protocol research: xinxinshuhao-create/lobsterai2api)",
			GitHubRepository: pluginRepo,
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{
					Name:        "upstream_base",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "LobsterAI API 基址（默认 https://lobsterai-server.youdao.com）。",
				},
				{
					Name:        "login_portal",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "浏览器登录入口（默认 https://lobsterai.youdao.com）。",
				},
				{
					Name:        "client_version",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "上报给上游的桌面客户端版本（默认 2026.11.30，与官方最新构建一致）；上游发新版时同步调高。",
				},
				{
					Name:        "client_capabilities",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "X-LobsterAI-Client-Capabilities 的取值（逗号分隔，留空使用官方客户端的能力包）。上游改版后可在此覆盖，无需重新发版。",
				},
				{
					Name:        "user_agent",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "出站 User-Agent（留空按 Electron 默认形态由 client_version 推导）。抓到官方客户端 UA 后可在此精确覆盖。",
				},
				{
					Name:        "proxy_url",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "插件级上游代理（留空沿用宿主全局代理）。",
				},
				{
					Name:        "force_stream",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Description: "始终以 SSE 请求上游；LobsterAI 拒绝非流式请求（默认 true）。",
				},
				{
					Name:        "quota_refresh_minutes",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Description: "后台刷新每账号积分并写回备注的周期（默认 30，0 关闭）。",
				},
				{
					Name:        "checkin_auto",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Description: "自动领取每日签到积分（+100/天，默认 true）。",
				},
				{
					Name:        "checkin_interval_minutes",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Description: "当日未签到时重试的间隔（默认 480 即 8 小时，最小 5）。",
				},
				{
					Name:        "callback_port",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Description: "OAuth 回调固定端口（默认 0 = 随机）。容器部署建议固定并发布同名端口。",
				},
				{
					Name:        "callback_bind_host",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "OAuth 回调监听地址（默认 127.0.0.1；容器内需改为 0.0.0.0 才能被宿主机访问）。",
				},
				{
					Name:        "alias_models",
					Type:        pluginapi.ConfigFieldTypeArray,
					Description: "需要加前缀暴露的模型 id；避免裸 id 与其它 provider 冲突。",
				},
				{
					Name:        "alias_prefix",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "别名前缀（默认 lobster-）。",
				},
				{
					Name:        "exclude_models",
					Type:        pluginapi.ConfigFieldTypeArray,
					Description: "隐藏并拒绝转发的模型 id（精确或尾部 * 前缀），防止客户端流量消耗龙虾积分。",
				},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider: true,
			AuthProvider:  true,
			Executor:      true,
			QuotaProvider: true,
			ManagementAPI: true,
			// model_router 让宿主在模型到 provider 的解析之前询问本插件，
			// 由本插件把与其它 provider 同名的别名锁定到 lobster-provider，
			// 绕开宿主按凭据 priority 筛选后把本插件剔除的同名候选池竞争。
			ModelRouter:           true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeBoth,
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
		},
	}
}

// handleMethod dispatches one host RPC call to its handler.
func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		loadConfig(registrationConfigYAML(request))
		// Reconfigure must not discard runtime state: the persisted check-in
		// guard and the panel toggle are applied on top of the delivered YAML.
		applyPersistedState()
		startNoteRefresher()
		startCheckinScheduler()
		return okEnvelope(pluginRegistration())

	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		closeAllLoginSessions()
		return okEnvelope(map[string]any{"ok": true})

	case pluginabi.MethodModelStatic:
		return handleStaticModels(request)
	case pluginabi.MethodModelForAuth:
		return handleModelsForAuth(request)
	case pluginabi.MethodModelRoute:
		return handleModelRoute(request)

	case pluginabi.MethodAuthIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})
	case pluginabi.MethodAuthParse:
		return handleParseAuth(request)
	case pluginabi.MethodAuthLoginStart:
		return handleStartLogin(request)
	case pluginabi.MethodAuthLoginPoll:
		return handlePollLogin(request)
	case pluginabi.MethodAuthRefresh:
		return handleRefreshAuth(request)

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

	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// registrationConfigYAML extracts the plugin-owned config block delivered on
// plugin.register / plugin.reconfigure. The host encodes the field as a Go
// []byte, so the wire value is either a base64 string or a raw JSON string.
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

// ---------------------------------------------------------------------------
// Quota provider
// ---------------------------------------------------------------------------

func handleQuotaDescribe() ([]byte, error) {
	return okEnvelope(pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{providerName},
		DisplayName:        "LobsterAI Credits",
	})
}

func handleQuotaFetch(raw []byte) ([]byte, error) {
	var req pluginapi.QuotaFetchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	quota, err := newClient(currentConfig()).fetchQuota(ctx, sa)
	if err != nil {
		return nil, err
	}
	return okEnvelope(quotaResponse(quota))
}

// quotaResponse normalizes the credit balance into the CPA quota contract.
func quotaResponse(q *quotaSummary) pluginapi.QuotaFetchResponse {
	total := 0.0
	if q != nil {
		total = q.TotalCreditsRemaining
	}
	remaining := 0.0
	if total > 0 {
		remaining = 1
	}
	resp := pluginapi.QuotaFetchResponse{
		Summary: []pluginapi.QuotaMetric{{
			Key:   "credits_remaining",
			Label: "剩余积分",
			Value: total,
			Unit:  "credits",
		}},
		Groups: []pluginapi.QuotaGroup{{
			DisplayName: "LobsterAI",
			Buckets: []pluginapi.QuotaBucket{{
				Window:            "account",
				RemainingFraction: remaining,
				Description:       "账户可用积分",
			}},
		}},
	}
	if q != nil && len(q.CreditItems) > 0 {
		for _, item := range q.CreditItems {
			resp.Summary = append(resp.Summary, pluginapi.QuotaMetric{
				Key:   "credit_" + sanitizeKey(firstNonEmpty(item.Label, item.Type)),
				Label: firstNonEmpty(item.Label, item.Type),
				Value: item.CreditsRemaining,
				Unit:  "credits",
			})
		}
	}
	return resp
}

func sanitizeKey(in string) string {
	out := make([]rune, 0, len(in))
	for _, r := range in {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			out = append(out, r)
		case r == '_' || r == '-':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
