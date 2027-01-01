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
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	providerName  = "doubao-provider"
	pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/Doubao.png"

	// 命令行执行配置的默认取值。
	defaultPermissionMode     = "ask_always"
	permissionModeAskAlways   = "ask_always"
	permissionModeAskRisky    = "ask_risky"
	permissionModeAlwaysAllow = "always_allow"
	defaultCLITransport       = "stream-json"
	cliTransportStreamJSON    = "stream-json"
	cliTransportACP           = "acp"
	defaultMaxProcesses       = 4
	defaultWarmProcesses      = 2
	defaultIdleTimeoutMinutes = 30
	defaultMaxQueue           = 16
	defaultMaxOutputBytes     = 4194304
)

var (
	// version 当前插件版本号。本地构建兜底值，发布流水线用 -ldflags "-X main.version=<v>" 覆盖。
	version      = "2.0.0"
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
	// CLIPath 官方命令行程序路径；留空自动探测。
	CLIPath string `yaml:"cli_path" json:"cli_path"`
	// CLIWorkdir 命令行执行工作目录；留空使用插件状态目录下的空目录。
	CLIWorkdir string `yaml:"cli_workdir" json:"cli_workdir"`
	// PermissionMode 命令行权限模式；默认 ask_always。
	PermissionMode string `yaml:"permission_mode" json:"permission_mode"`
	// DefaultEffort 默认推理强度；留空使用模型默认档位。
	DefaultEffort string `yaml:"default_effort" json:"default_effort"`
	// MaxProcesses 单账号并发命令行进程上限。
	MaxProcesses int `yaml:"max_processes" json:"max_processes"`
	// WarmProcesses ACP 预热进程数。
	WarmProcesses int `yaml:"warm_processes" json:"warm_processes"`
	// IdleTimeoutMinutes 进程空闲回收时长（分钟）。
	IdleTimeoutMinutes int `yaml:"idle_timeout_minutes" json:"idle_timeout_minutes"`
	// MaxQueue 等待队列上限。
	MaxQueue int `yaml:"max_queue" json:"max_queue"`
	// MaxOutputBytes 单次输出字节上限。
	MaxOutputBytes int `yaml:"max_output_bytes" json:"max_output_bytes"`
	// CLITransport 命令行传输方式；默认 stream-json。
	CLITransport string `yaml:"cli_transport" json:"cli_transport"`
}

// defaultConfig 返回插件默认配置。
// [参数] 无。
// [返回] 带默认值的配置结构。
// 最近修改时间：2027-01-01 20:30:00；改动原因：配置结构只保留命令行配置字段。
func defaultConfig() Config {
	return Config{
		TimeoutSeconds:       120,
		StreamTimeoutSeconds: 600,
		ModelCacheSecs:       300,
		CLIPath:              "",
		CLIWorkdir:           "",
		PermissionMode:       defaultPermissionMode,
		DefaultEffort:        "",
		MaxProcesses:         defaultMaxProcesses,
		WarmProcesses:        defaultWarmProcesses,
		IdleTimeoutMinutes:   defaultIdleTimeoutMinutes,
		MaxQueue:             defaultMaxQueue,
		MaxOutputBytes:       defaultMaxOutputBytes,
		CLITransport:         defaultCLITransport,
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
				{Name: "cli_path", Type: pluginapi.ConfigFieldTypeString, Description: "官方命令行程序路径；留空自动探测。"},
				{Name: "cli_workdir", Type: pluginapi.ConfigFieldTypeString, Description: "命令行执行工作目录；留空使用插件状态目录下的空目录。"},
				{Name: "permission_mode", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{permissionModeAskAlways, permissionModeAskRisky, permissionModeAlwaysAllow}, Description: "命令行权限模式，默认 ask_always。"},
				{Name: "default_effort", Type: pluginapi.ConfigFieldTypeString, Description: "默认推理强度；留空使用模型默认档位。"},
				{Name: "max_processes", Type: pluginapi.ConfigFieldTypeInteger, Description: "单账号并发命令行进程上限，默认 4。"},
				{Name: "warm_processes", Type: pluginapi.ConfigFieldTypeInteger, Description: "ACP 预热进程数，默认 2。"},
				{Name: "idle_timeout_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "进程空闲回收时长（分钟），默认 30。"},
				{Name: "max_queue", Type: pluginapi.ConfigFieldTypeInteger, Description: "等待队列上限，默认 16。"},
				{Name: "timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "非流式请求超时（秒）。"},
				{Name: "stream_timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "流式请求超时（秒）。"},
				{Name: "model_cache_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "模型目录缓存时长（秒）。"},
				{Name: "max_output_bytes", Type: pluginapi.ConfigFieldTypeInteger, Description: "单次输出字节上限，默认 4194304。"},
				{Name: "cli_transport", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{cliTransportStreamJSON, cliTransportACP}, Description: "命令行传输方式，默认 stream-json。"},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeOAuth,
			ExecutorInputFormats:  []string{"openai", "claude", "openai-response"},
			ExecutorOutputFormats: []string{"openai", "claude", "openai-response"},
			Scheduler:             false,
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
// 指针字段才能区分「没写」与「写了 0/false」；数值项按缺省保留默认值。
type configOverride struct {
	TimeoutSeconds       int    `yaml:"timeout_seconds"`
	StreamTimeoutSeconds int    `yaml:"stream_timeout_seconds"`
	ModelCacheSecs       int    `yaml:"model_cache_seconds"`
	CLIPath              string `yaml:"cli_path"`
	CLIWorkdir           string `yaml:"cli_workdir"`
	PermissionMode       string `yaml:"permission_mode"`
	DefaultEffort        string `yaml:"default_effort"`
	MaxProcesses         *int   `yaml:"max_processes"`
	WarmProcesses        *int   `yaml:"warm_processes"`
	IdleTimeoutMinutes   *int   `yaml:"idle_timeout_minutes"`
	MaxQueue             *int   `yaml:"max_queue"`
	MaxOutputBytes       int    `yaml:"max_output_bytes"`
	CLITransport         string `yaml:"cli_transport"`
}

// configurePlugin 解析宿主下发的 YAML 配置并更新运行期配置。
//
// 数值项按缺省保留默认值，字符串项按非空才覆盖。
// [参数] raw: 宿主 reconfigure 载荷，config_yaml 为 base64 解码后的 YAML 字节。
// [返回] 解析错误。
// 最近修改时间：2027-01-01 21:30:00；改动原因：补齐 max_processes 与 max_queue 合法性校验，非法值回落默认。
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
		if decoded.TimeoutSeconds > 0 {
			cfg.TimeoutSeconds = decoded.TimeoutSeconds
		}
		if decoded.StreamTimeoutSeconds > 0 {
			cfg.StreamTimeoutSeconds = decoded.StreamTimeoutSeconds
		}
		if decoded.ModelCacheSecs > 0 {
			cfg.ModelCacheSecs = decoded.ModelCacheSecs
		}
		if decoded.CLIPath != "" {
			cfg.CLIPath = decoded.CLIPath
		}
		if decoded.CLIWorkdir != "" {
			cfg.CLIWorkdir = decoded.CLIWorkdir
		}
		if decoded.DefaultEffort != "" {
			cfg.DefaultEffort = decoded.DefaultEffort
		}
		if decoded.PermissionMode != "" {
			switch decoded.PermissionMode {
			case permissionModeAskAlways, permissionModeAskRisky, permissionModeAlwaysAllow:
				cfg.PermissionMode = decoded.PermissionMode
			default:
				log.Printf("[doubao] unknown permission_mode %q, falling back to %s", decoded.PermissionMode, defaultPermissionMode)
				cfg.PermissionMode = defaultPermissionMode
			}
		}
		if decoded.CLITransport != "" {
			switch decoded.CLITransport {
			case cliTransportStreamJSON, cliTransportACP:
				cfg.CLITransport = decoded.CLITransport
			default:
				log.Printf("[doubao] unknown cli_transport %q, falling back to %s", decoded.CLITransport, defaultCLITransport)
				cfg.CLITransport = defaultCLITransport
			}
		}
		if decoded.MaxProcesses != nil {
			if *decoded.MaxProcesses > 0 {
				cfg.MaxProcesses = *decoded.MaxProcesses
			} else {
				log.Printf("[doubao] invalid max_processes %d, falling back to %d", *decoded.MaxProcesses, defaultMaxProcesses)
				cfg.MaxProcesses = defaultMaxProcesses
			}
		}
		if decoded.WarmProcesses != nil && *decoded.WarmProcesses >= 0 {
			cfg.WarmProcesses = *decoded.WarmProcesses
		}
		if decoded.IdleTimeoutMinutes != nil && *decoded.IdleTimeoutMinutes > 0 {
			cfg.IdleTimeoutMinutes = *decoded.IdleTimeoutMinutes
		}
		if decoded.MaxQueue != nil {
			if *decoded.MaxQueue >= 0 {
				cfg.MaxQueue = *decoded.MaxQueue
			} else {
				log.Printf("[doubao] invalid max_queue %d, falling back to %d", *decoded.MaxQueue, defaultMaxQueue)
				cfg.MaxQueue = defaultMaxQueue
			}
		}
		if decoded.MaxOutputBytes > 0 {
			cfg.MaxOutputBytes = decoded.MaxOutputBytes
		}
	}
	activeConfig.Store(cfg)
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
