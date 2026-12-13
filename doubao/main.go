package main

/*
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

static int wb_call_host(cliproxy_host_api* api, const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	return api->call(api->host_ctx, method, request, request_len, response);
}

static void wb_free_host_buffer(cliproxy_host_api* api, void* ptr, size_t len) {
	api->free_buffer(ptr, len);
}

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	providerName  = "doubao-provider"
	pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/Doubao.png"
)

var (
	// version 当前插件版本号。本地构建兜底值，发布流水线用 -ldflags "-X main.version=<v>" 覆盖。
	version      = "1.4.0"
	hostAPI      *C.cliproxy_host_api
	hostAPIMu    sync.RWMutex
	activeConfig atomic.Value
)

func init() {
	activeConfig.Store(defaultConfig())
}

func main() {}

// Config 是插件运行配置。
type Config struct {
	// TimeoutSeconds 非流式上游请求超时（秒）。
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
	// StreamTimeoutSeconds 流式上游请求超时（秒）；流式生成耗时较长，单独配置。
	StreamTimeoutSeconds int `yaml:"stream_timeout_seconds" json:"stream_timeout_seconds"`
	// ModelCacheSecs 模型目录缓存时长（秒）。
	ModelCacheSecs int `yaml:"model_cache_seconds" json:"model_cache_seconds"`
	// VideoPollTimeoutSeconds 确认轮等待视频产物的总时长（秒）。
	//
	// 只作用于视频回灌，与上面两个对话超时互不影响：视频是异步产物，出片要
	// 1~5 分钟，用对话超时去卡它只会把正常的片子卡死。
	VideoPollTimeoutSeconds int `yaml:"video_poll_timeout_seconds" json:"video_poll_timeout_seconds"`
	// VideoCreationWaitSeconds 等待上游落下第一个创作块的上限（秒）。
	//
	// 同样是视频专属。上游拒答时照样返回 conversation_id，形态与正常首轮一样，
	// 只能靠「消息链里到底有没有 2074 块」来区分「在渲染」和「根本没开始」。
	VideoCreationWaitSeconds int `yaml:"video_creation_wait_seconds" json:"video_creation_wait_seconds"`
	// KeepaliveEnabled 是否在空闲期定时刷新 msToken。
	//
	// 默认开启：msToken 只有「上游响应头」这一个来源，不主动发请求就永远拿不到
	// 新值。保活只是一次只读偏好查询，不消耗对话额度，代价远低于「账号闲置到
	// 令牌状态不明」。确实不想产生任何额外流量的实例可以显式关掉。
	KeepaliveEnabled bool `yaml:"keepalive_enabled" json:"keepalive_enabled"`
	// KeepaliveIntervalSeconds 保活间隔（秒）。
	//
	// 只在 KeepaliveEnabled 为真时生效；<=0 时回落到默认 30 分钟。
	KeepaliveIntervalSeconds int `yaml:"keepalive_interval_seconds" json:"keepalive_interval_seconds"`
	// RenewIntervalSeconds 会话续期间隔（秒）。
	// 默认 8 小时；<=0 时回落到默认值。
	RenewIntervalSeconds int `yaml:"renew_interval_seconds" json:"renew_interval_seconds"`
	// AccountMaxInflight 同一账号的最大在途上游请求数。
	//
	// 上游按「同一账号 + 同一设备」判访问频率，并发 2 以上会互相干扰。
	// <=0 时回落到默认 1。
	AccountMaxInflight int `yaml:"account_max_inflight" json:"account_max_inflight"`
	// AccountMinIntervalMs 同一账号两次上游发起的最小间隔（毫秒）。
	//
	// 与在途上限配合：上限管「同时几个」，本项管「串行时也不能挨太近」。
	// <0 时按 0 处理（不限制间隔），未配置时回落默认 2000。
	AccountMinIntervalMs int `yaml:"account_min_interval_ms" json:"account_min_interval_ms"`
	// RateLimitBackoffSeconds 收到「当前服务访问频繁」后该账号的软退避时长（秒）。
	//
	// 独立于 failover 的阶梯冷却：频率判定是可自愈的短时现象，用固定窗口比
	// 60s×次数封顶 10 分钟的阶梯更准。<=0 时回落到默认 60。
	RateLimitBackoffSeconds int `yaml:"rate_limit_backoff_seconds" json:"rate_limit_backoff_seconds"`
	// WorkBotID 工作模式会话机器人标识；空表示用内置默认值。
	WorkBotID string `yaml:"work_bot_id" json:"work_bot_id"`
	// WorkModeID 工作模式编号；3 是上游「工作任务」模式。
	WorkModeID string `yaml:"work_mode_id" json:"work_mode_id"`
	// WorkReasoningEffort 工作模式推理档位（0-4，4 最高）。
	WorkReasoningEffort string `yaml:"work_reasoning_effort" json:"work_reasoning_effort"`
	// WorkMemoryProfile 工作模式记忆档位，必须与 WorkTotalWindow 配套。
	WorkMemoryProfile string `yaml:"work_memory_profile" json:"work_memory_profile"`
	// WorkTotalWindow 工作模式上下文窗口大小。
	WorkTotalWindow string `yaml:"work_total_window" json:"work_total_window"`
	// WorkEnableSandbox 是否启用上游沙箱；headless 环境必须关闭。
	WorkEnableSandbox bool `yaml:"work_enable_sandbox" json:"work_enable_sandbox"`
	// WorkWorkspace 工作模式工作目录；空表示不启用本地目录映射。
	WorkWorkspace string `yaml:"work_workspace" json:"work_workspace"`
	// DialogEndpoint 是对话请求使用的上游端点族。
	//
	// 两个取值："chat" 走 /chat/completion（需 msToken + a_bogus 签名，支持三段
	// 续接点与 chat_ability）、"samantha" 走 /samantha/chat/completion（免签名，
	// 但只能新建会话，不支持视频确认轮的三段续接）。
	//
	// 为什么必须是显式配置而不是「有模型选型就自动切」：开源实现
	// doujie-oauth go/doubao.go:118-123 用 hasSelection 自动切 chat，结果是
	// 用户以为在用 samantha 免签名通道、实际每次都被切到需要外部签名器的 chat
	// 通道（该仓库 go/dispatch.go:72 自述 chat "usually needs an external signer"）。
	// 隐式切换会让「为什么还是失败」变成无法从配置推断的问题，因此本插件要求
	// 调用方显式选择。
	//
	// 视频请求永远走 chat，与本项无关。
	DialogEndpoint string `yaml:"dialog_endpoint" json:"dialog_endpoint"`
	// DialogDeepThink 是对话通道是否开启深度思考。
	//
	// samantha 通道把深度思考表达为 completion_option.use_deep_think + 档位字符串，
	// 与工作模式的 need_deep_think=10001 不是同一套字段，故单独配置。
	DialogDeepThink bool `yaml:"dialog_deep_think" json:"dialog_deep_think"`
}

// defaultConfig 返回插件默认配置。
// [参数] 无。
// [返回] 带默认值的配置结构。
// 最近修改时间：2026-12-13 18:10:00；改动原因：会话续期间隔默认改为 8 小时。
func defaultConfig() Config {
	return Config{
		TimeoutSeconds:           120,
		StreamTimeoutSeconds:     600,
		ModelCacheSecs:           300,
		VideoPollTimeoutSeconds:  360,
		VideoCreationWaitSeconds: 120,
		KeepaliveEnabled:         true,
		KeepaliveIntervalSeconds: defaultKeepaliveIntervalSeconds,
		RenewIntervalSeconds:     28800,
		AccountMaxInflight:       defaultAccountMaxInflight,
		AccountMinIntervalMs:     defaultAccountMinIntervalMs,
		RateLimitBackoffSeconds:  defaultRateLimitBackoffSeconds,
		WorkBotID:                defaultBotID,
		WorkModeID:               defaultWorkModeID,
		WorkReasoningEffort:      defaultWorkReasoningEffort,
		WorkMemoryProfile:        defaultWorkMemoryProfile,
		WorkTotalWindow:          defaultWorkTotalWindow,
		DialogEndpoint:           defaultDialogEndpoint,
		DialogDeepThink:          false,
	}
}

// currentConfig 读取当前生效配置，未初始化时回退默认值。
// [参数] 无。
// [返回] 当前配置。
// 最近修改时间：2026-10-17；改动原因：新增，配置读取入口。
func currentConfig() Config {
	if cfg, ok := activeConfig.Load().(Config); ok {
		return cfg
	}
	return defaultConfig()
}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	hostAPIMu.Lock()
	hostAPI = host
	hostAPIMu.Unlock()

	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}

	var requestBytes []byte
	if request != nil && requestLen > 0 {
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}

	raw, err := handleMethod(C.GoString(method), requestBytes)
	if err != nil {
		// 凭证级错误原样透传：重新包装成普通 plugin_error 会丢掉
		// CredentialScoped 与 RetryAfterSeconds，宿主就看不出这次失败是
		// 账号级还是请求级，冷却与换号全按普通失败处理。
		writeResponse(response, errorEnvelopeOf(err))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, length C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
	_ = length
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	// 1. 先停保活协程：它每轮都会读宿主 API 与账号目录，宿主已经在卸载插件，
	//    让它在释放后继续跑只会拿到「宿主 API 不可用」并刷日志。
	stopKeepalive()
	stopRenewLoop()
	stopCooldownProbeLoop()

	hostAPIMu.Lock()
	hostAPI = nil
	hostAPIMu.Unlock()
}

// hostCall 通过宿主导出的 C 函数指针表发起一次 RPC 调用。
// [参数] method: 宿主方法名；request: JSON 请求体，可为空。
// [返回] 宿主返回的原始字节与错误。
// 最近修改时间：2026-10-17；改动原因：新增，宿主流式 RPC 桥入口。
func hostCall(method string, request []byte) ([]byte, error) {
	hostAPIMu.RLock()
	api := hostAPI
	hostAPIMu.RUnlock()

	if api == nil || api.call == nil {
		return nil, fmt.Errorf("宿主 API 不可用")
	}

	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))

	var cReq unsafe.Pointer
	var reqLen C.size_t
	if len(request) > 0 {
		cReq = C.CBytes(request)
		defer C.free(cReq)
		reqLen = C.size_t(len(request))
	}

	var resp C.cliproxy_buffer
	rc := C.wb_call_host(api, cMethod, (*C.uint8_t)(cReq), reqLen, &resp)
	var out []byte
	if resp.ptr != nil && resp.len > 0 {
		out = C.GoBytes(resp.ptr, C.int(resp.len))
	}
	if resp.ptr != nil && api.free_buffer != nil {
		C.wb_free_host_buffer(api, resp.ptr, resp.len)
	}
	if rc != 0 {
		return out, fmt.Errorf("宿主调用 %s 返回 %d", method, int(rc))
	}
	return out, nil
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	ModelProvider         bool                         `json:"model_provider"`
	AuthProvider          bool                         `json:"auth_provider"`
	Executor              bool                         `json:"executor"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
	Scheduler             bool                         `json:"scheduler"`
	ManagementAPI         bool                         `json:"management_api"`
	UsagePlugin           bool                         `json:"usage_plugin"`
	ThinkingApplier       bool                         `json:"thinking_applier"`
}

// doubaoRegistration 返回插件注册元数据与能力声明。
// [参数] 无。
// [返回] 注册结构。
// 最近修改时间：2026-11-22 00:20:00；改动原因：补齐视频等待与空闲保活四项配置声明，此前只在插件内生效、面板看不到。
func doubaoRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             providerName,
			Version:          version,
			Author:           "Sliverkiss (cpa-workbuddy-plugin)",
			GitHubRepository: "https://github.com/luode0320/cpa-workbuddy-plugin",
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{Name: "timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "非流式上游请求超时（秒）。"},
				{Name: "stream_timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "流式上游请求超时（秒）。"},
				{Name: "model_cache_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "模型目录缓存时长（秒）。"},
				{Name: "video_poll_timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "确认轮等待视频产物的总时长（秒），只作用于视频回灌。"},
				{Name: "video_creation_wait_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "等待上游落下第一个创作块的上限（秒），超时即判定未开始渲染。"},
				{Name: "keepalive_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "是否在空闲期定时刷新 msToken。"},
				{Name: "keepalive_interval_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "空闲保活间隔（秒），默认 1800。"},
				{Name: "renew_interval_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "会话续期间隔（秒），默认 28800。"},
				{Name: "account_max_inflight", Type: pluginapi.ConfigFieldTypeInteger, Description: "同一账号的最大在途上游请求数，默认 1。"},
				{Name: "account_min_interval_ms", Type: pluginapi.ConfigFieldTypeInteger, Description: "同一账号两次上游发起的最小间隔（毫秒），默认 2000。"},
				{Name: "rate_limit_backoff_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "被判访问频繁后该账号的软退避时长（秒），默认 60。"},
				{Name: "work_bot_id", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式 bot_id；为空时用账号上的 bot_id。"},
				{Name: "work_mode_id", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式 mode_id（工作任务为 3）。"},
				{Name: "work_reasoning_effort", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式默认推理档位（0-4，4 最高）。"},
				{Name: "work_memory_profile", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式默认记忆档位（如 300k_230）。"},
				{Name: "work_total_window", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式默认上下文窗口（如 300000）。"},
				{Name: "work_enable_sandbox", Type: pluginapi.ConfigFieldTypeBoolean, Description: "是否声明本地沙箱；无人值守部署必须为 false，否则请求会挂到超时。"},
				{Name: "work_workspace", Type: pluginapi.ConfigFieldTypeString, Description: "工作模式工作目录；留空表示不声明本地目录。"},
				{Name: "dialog_endpoint", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{dialogEndpointChat, dialogEndpointSamantha}, Description: "对话端点族：chat 走 /chat/completion（需签名，支持续接）；samantha 走 /samantha/chat/completion（免签名，仅新建会话）。视频始终走 chat。"},
				{Name: "dialog_deep_think", Type: pluginapi.ConfigFieldTypeBoolean, Description: "对话通道是否开启深度思考（仅 samantha 通道生效）。"},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeOAuth,
			ExecutorInputFormats:  []string{"openai", "claude", "openai-response"},
			ExecutorOutputFormats: []string{"openai", "claude", "openai-response"},
			Scheduler:             true,
			ManagementAPI:         true,
			UsagePlugin:           false,
			ThinkingApplier:       true,
		},
	}
}

// handleMethod 按宿主方法名分发插件能力。
// [参数] method: 宿主方法名；request: 原始 JSON 请求体。
// [返回] 信封 JSON 与错误。
// 最近修改时间：2026-10-17；改动原因：新增，方法分发表（骨架期仅注册与管理 API 落地）。
func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if err := configurePlugin(request); err != nil {
			return nil, err
		}
		return okEnvelope(doubaoRegistration())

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

	case pluginabi.MethodModelRegister, pluginabi.MethodModelStatic:
		return modelStatic(request)

	case pluginabi.MethodModelForAuth:
		return modelForAuth(request)

	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})

	case pluginabi.MethodExecutorExecute:
		return executorExecute(request)

	case pluginabi.MethodExecutorExecuteStream:
		return executorExecuteStream(request)

	case pluginabi.MethodManagementRegister:
		var regReq pluginapi.ManagementRegistrationRequest
		if err := json.Unmarshal(request, &regReq); err == nil && regReq.BasePath != "" {
			setManagementBasePath(regReq.BasePath)
		}
		return okEnvelope(managementRegistration())

	case pluginabi.MethodManagementHandle:
		return handleManagement(request)

	case pluginabi.MethodSchedulerPick:
		return handleSchedulerPick(request)

	case pluginabi.MethodThinkingIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})

	case pluginabi.MethodThinkingApply:
		return handleThinkingApply(request)

	default:
		return errorEnvelope("unknown_method", "unknown_method: "+method), nil
	}
}

// configOverride 是宿主下发的 YAML 解码中间结构。
//
// 为什么不直接用 Config 解码：keepalive_enabled 的默认值是 true，而 Go 的
// bool 零值是 false，直接用 Config 会把「配置里没写这个键」误判成「用户显式
// 关掉」，一 reconfigure 就把默认值冲掉。指针才能区分「没写」与「写了 false」。
// 数值项仍用值类型：它们的零值本来就代表「没写」，由默认值兜底。
type configOverride struct {
	TimeoutSeconds           int    `yaml:"timeout_seconds"`
	StreamTimeoutSeconds     int    `yaml:"stream_timeout_seconds"`
	ModelCacheSecs           int    `yaml:"model_cache_seconds"`
	VideoPollTimeoutSeconds  int    `yaml:"video_poll_timeout_seconds"`
	VideoCreationWaitSeconds int    `yaml:"video_creation_wait_seconds"`
	KeepaliveEnabled         *bool  `yaml:"keepalive_enabled"`
	KeepaliveIntervalSeconds int    `yaml:"keepalive_interval_seconds"`
	RenewIntervalSeconds     int    `yaml:"renew_interval_seconds"`
	AccountMaxInflight       int    `yaml:"account_max_inflight"`
	AccountMinIntervalMs     int    `yaml:"account_min_interval_ms"`
	RateLimitBackoffSeconds  int    `yaml:"rate_limit_backoff_seconds"`
	WorkBotID                string `yaml:"work_bot_id"`
	WorkModeID               string `yaml:"work_mode_id"`
	WorkReasoningEffort      string `yaml:"work_reasoning_effort"`
	WorkMemoryProfile        string `yaml:"work_memory_profile"`
	WorkTotalWindow          string `yaml:"work_total_window"`
	WorkEnableSandbox        bool   `yaml:"work_enable_sandbox"`
	WorkWorkspace            string `yaml:"work_workspace"`
	DialogEndpoint           string `yaml:"dialog_endpoint"`
	DialogDeepThink          *bool  `yaml:"dialog_deep_think"`
}

// configurePlugin 解析宿主下发的 YAML 配置并更新运行期配置。
//
// 数值项按「>0 才覆盖」处理，保证缺省键保留默认值，无关项热更新不会把超时
// 与缓存窗口冲成 0。字符串项按「非空才覆盖」处理。布尔项走指针或直接赋值：
// 布尔项只有 work_enable_sandbox 一项，直接赋值以支持显式 false。
// [参数] raw: 宿主 reconfigure 载荷，config_yaml 为 base64 解码后的 YAML 字节。
// [返回] 解析错误。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增账号闸门三项的覆盖逻辑。
func configurePlugin(raw []byte) error {
	var req struct {
		ConfigYAML []byte `json:"config_yaml"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}

	cfg := defaultConfig()
	if len(req.ConfigYAML) > 0 {
		var decoded configOverride
		if err := yaml.Unmarshal(req.ConfigYAML, &decoded); err != nil {
			return err
		}
		// 1. 只有给了才覆盖，缺省键保留默认值。
		if decoded.TimeoutSeconds > 0 {
			cfg.TimeoutSeconds = decoded.TimeoutSeconds
		}
		if decoded.StreamTimeoutSeconds > 0 {
			cfg.StreamTimeoutSeconds = decoded.StreamTimeoutSeconds
		}
		if decoded.ModelCacheSecs > 0 {
			cfg.ModelCacheSecs = decoded.ModelCacheSecs
		}
		if decoded.VideoPollTimeoutSeconds > 0 {
			cfg.VideoPollTimeoutSeconds = decoded.VideoPollTimeoutSeconds
		}
		if decoded.VideoCreationWaitSeconds > 0 {
			cfg.VideoCreationWaitSeconds = decoded.VideoCreationWaitSeconds
		}
		if decoded.KeepaliveIntervalSeconds > 0 {
			cfg.KeepaliveIntervalSeconds = decoded.KeepaliveIntervalSeconds
		}
		if decoded.KeepaliveEnabled != nil {
			cfg.KeepaliveEnabled = *decoded.KeepaliveEnabled
		}
		if decoded.RenewIntervalSeconds > 0 {
			cfg.RenewIntervalSeconds = decoded.RenewIntervalSeconds
		}
		if decoded.AccountMaxInflight > 0 {
			cfg.AccountMaxInflight = decoded.AccountMaxInflight
		}
		if decoded.AccountMinIntervalMs > 0 {
			cfg.AccountMinIntervalMs = decoded.AccountMinIntervalMs
		}
		if decoded.RateLimitBackoffSeconds > 0 {
			cfg.RateLimitBackoffSeconds = decoded.RateLimitBackoffSeconds
		}
		if decoded.WorkBotID != "" {
			cfg.WorkBotID = decoded.WorkBotID
		}
		if decoded.WorkModeID != "" {
			cfg.WorkModeID = decoded.WorkModeID
		}
		if decoded.WorkReasoningEffort != "" {
			cfg.WorkReasoningEffort = decoded.WorkReasoningEffort
		}
		if decoded.WorkMemoryProfile != "" {
			cfg.WorkMemoryProfile = decoded.WorkMemoryProfile
		}
		if decoded.WorkTotalWindow != "" {
			cfg.WorkTotalWindow = decoded.WorkTotalWindow
		}
		if decoded.WorkWorkspace != "" {
			cfg.WorkWorkspace = decoded.WorkWorkspace
		}
		if decoded.DialogEndpoint != "" {
			// 非法取值回落到 chat 而不是报错：本项只影响走哪条通道，
			// 因一个拼写错误让整份配置加载失败会连带把其它已生效项打回默认值。
			if normalized, ok := normalizeDialogEndpoint(decoded.DialogEndpoint); ok {
				cfg.DialogEndpoint = normalized
			} else {
				log.Printf("[doubao] unknown dialog_endpoint %q, falling back to %s", decoded.DialogEndpoint, dialogEndpointChat)
				cfg.DialogEndpoint = dialogEndpointChat
			}
		}
		// 指针字段：只有显式出现在配置里才覆盖，缺省保留原有默认值。
		// 用值字段会无法区分「配了 false」与「没配」，前者是合法配置。
		if decoded.DialogDeepThink != nil {
			cfg.DialogDeepThink = *decoded.DialogDeepThink
		}
		cfg.WorkEnableSandbox = decoded.WorkEnableSandbox
	}

	// 2. 整体替换运行期配置，热更新立即对后续请求生效。
	activeConfig.Store(cfg)

	// 3. 配置落地之后再重建定时器：先启后配会让新协程读到旧间隔。
	restartKeepalive(cfg)
	startRenewLoop(time.Duration(cfg.RenewIntervalSeconds) * time.Second)
	// 4. 恢复探测循环：冷却到期后主动探一次，探通即放回路由。
	//    周期固定，不随配置变化，因此重建而非重启。
	startCooldownProbeLoop()
	// 5. 额度刷新循环：周期固定，同样重建。快照让面板打开即见数据，
	//    后台负责把快照刷新鲜。
	startQuotaRefreshLoop()
	return nil
}

// okEnvelope 包装成功信封。
//
// 信封结构用 pluginabi.Envelope：宿主就是按这个结构解析插件响应的，自定义结构
// 会在跨进程序列化时丢掉宿主要用的字段。
// [参数] v: 任意可序列化结果。
// [返回] 信封 JSON 与序列化错误。
// 最近修改时间：2026-12-12 22:20:00；改动原因：改用 pluginabi.Envelope，透传宿主契约字段。
func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: result})
}

// errorEnvelope 构造错误信封（不返回 error，供分发表直接回写）。
//
// 错误对象用 pluginabi.Error：宿主从它读 HTTPStatus、RetryAfterSeconds 与
// CredentialScoped 三个字段，决定这次失败该冷却整个凭据还是只冷一个模型。
// [参数] code: 错误码；message: 错误说明。
// [返回] 信封 JSON。
// 最近修改时间：2026-12-12 22:20:00；改动原因：改用 pluginabi.Error，透传凭证级字段。
func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: pluginabi.NewError(code, message)})
	return raw
}

// errorEnvelopeOf 把任意错误包装成错误信封，保留宿主契约字段。
//
// 错误本身是 pluginabi.Error 时原样保留它的 HTTPStatus、RetryAfterSeconds 与
// CredentialScoped；其它错误按普通失败处理，状态码取 500。
// [参数] err: 待包装的错误。
// [返回] 信封 JSON。
// 最近修改时间：2026-12-12 22:40:00；改动原因：新增，凭证级错误字段透传。
func errorEnvelopeOf(err error) []byte {
	var abiErr *pluginabi.Error
	if errors.As(err, &abiErr) && abiErr != nil {
		raw, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: abiErr})
		return raw
	}
	return errorEnvelope("plugin_error", err.Error())
}

// pluginabiErrorOf 从错误里取出宿主契约的错误对象。
//
// 流式路径用它把凭证级字段塞进 host.stream.emit 的 error_detail；
// 非契约错误返回 nil，调用方退回纯文本上报。
// [参数] err: 待提取的错误。
// [返回] 宿主契约错误对象；不是契约错误时返回 nil。
// 最近修改时间：2026-12-12 23:10:00；改动原因：新增，流式路径复用同一份错误对象。
func pluginabiErrorOf(err error) *pluginabi.Error {
	var abiErr *pluginabi.Error
	if errors.As(err, &abiErr) {
		return abiErr
	}
	return nil
}

// writeResponse 把响应字节写入宿主提供的缓冲区。
// [参数] response: 宿主缓冲区指针；raw: 响应字节。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，C ABI 回写出口。
func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}
