// Package main 实现 shangtang（Xiaohuanxiong）CLIProxyAPI 动态插件。
//
// shangtang 插件把 xiaohuanxiong.com 包装成 cliproxy 的 provider：负责账号登录、
// 令牌刷新、积分快照、续期签到、失败冷却与对话转发，并对外提供管理接口与面板。
// 本文件负责 cgo 导出、宿主方法分派与插件注册声明。
//
// 使用 -buildmode=c-shared 构建并导出 cliproxy C ABI 入口。
package main

/*
#include <stdint.h>
#include <stdlib.h>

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
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	// providerName 是插件在宿主侧的 provider 标识，同时决定管理路由前缀。
	// 必须与插件 ID（宿主注册的 plugin id）保持逐字一致，宿主按插件 ID 挂载管理路由与资源路由前缀。
	providerName = "shangtang-provider"
	// pluginDisplayName 是注册元数据中展示给运维人员的名称。
	pluginDisplayName = "shangtang"
	// pluginVersion 与同目录 VERSION 文件保持同一版本号。
	pluginVersion = "0.1.5"
	// pluginRepositoryURL 是插件源码仓库地址，写入注册元数据。
	pluginRepositoryURL = "https://github.com/luode0320/cpa-workbuddy-plugin"
	// pluginLogoURL 是插件在 CPA 管理中心展示的图标地址，走仓库自托管 assets/icons。
	pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/Shangtang.png"
)

// pluginConfig 是宿主经 config_yaml 下发的插件级配置。
type pluginConfig struct {
	// ClientName 对应上游请求头 x-client-name。
	ClientName string `yaml:"client_name"`
	// ClientVersion 对应上游请求头 x-client-version。
	ClientVersion string `yaml:"client_version"`
	// OSVersion 对应上游请求头 x-client-os-version。
	OSVersion string `yaml:"os_version"`
	// DesktopPlatform 对应上游请求头 x-client-platform。
	DesktopPlatform string `yaml:"desktop_platform"`
	// Channel 对应上游请求头 x-client-channel。
	Channel string `yaml:"channel"`
	// DeviceIDPrefix 是上游请求头 x-client-device-id 的前缀。
	DeviceIDPrefix string `yaml:"device_id_prefix"`
	// KeepaliveIntervalHours 是作者配置的主动续期间隔（小时），缺省 8，经 clampKeepaliveInterval 夹取。
	KeepaliveIntervalHours int `yaml:"keepalive_interval_hours"`
	// KeepaliveAuto 是自动续期开关，缺省 true。
	KeepaliveAuto *bool `yaml:"keepalive_auto"`
}

var (
	hostAPI *C.cliproxy_host_api

	pluginConfigMu  sync.RWMutex
	pluginConfigNow pluginConfig
)

// main 是 -buildmode=c-shared 构建要求的空入口。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 建立插件骨架。
func main() {}

// cliproxy_plugin_init 是宿主加载插件时调用的初始化入口，绑定宿主回调并回填 ABI 函数表。
// [参数] host：宿主能力结构体指针；plugin：插件回填的函数表指针。
// [返回] C.int：0 表示初始化成功，1 表示参数缺失。
// 最近修改时间：2026-12-21；改动原因：TASK-01 对齐 workbuddy-ai 的 cgo 导出形态建立入口。
//
//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	hostAPI = host
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

// cliproxyPluginCall 是宿主发起 RPC 的统一入口，负责解码请求并写回响应。
// [参数] method：宿主方法名；request/requestLen：请求字节；response：响应缓冲区。
// [返回] C.int：0 表示已写入响应，1 表示方法缺失或处理失败。
// 最近修改时间：2026-12-21；改动原因：TASK-01 建立宿主 RPC 统一入口。
//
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
	raw, errHandle := handleMethod(C.GoString(method), requestBytes)
	if errHandle != nil {
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

// cliproxyPluginFree 释放插件响应缓冲区。
// [参数] ptr：待释放内存；len：内存长度（未使用，保持 ABI 一致）。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 对齐宿主 ABI 释放入口。
//
//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

// cliproxyPluginShutdown 是宿主卸载插件时的回调，当前无资源需要释放。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 对齐宿主 ABI 卸载入口。
//
//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {}

// hostCall 调用宿主提供的 RPC 方法。
// [参数] method：宿主方法名；request：请求字节。
// [返回] []byte：宿主响应字节；error：宿主不可用或调用失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-01 建立宿主调用桥。
func hostCall(method string, request []byte) ([]byte, error) {
	if hostAPI == nil || hostAPI.call == nil {
		return nil, fmt.Errorf("host API unavailable")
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
	rc := C.wb_call_host(hostAPI, cMethod, (*C.uint8_t)(cReq), reqLen, &resp)
	var out []byte
	if resp.ptr != nil && resp.len > 0 {
		out = C.GoBytes(resp.ptr, C.int(resp.len))
	}
	if resp.ptr != nil && hostAPI.free_buffer != nil {
		C.wb_free_host_buffer(hostAPI, resp.ptr, resp.len)
	}
	if rc != 0 {
		return out, fmt.Errorf("host call %s returned %d", method, int(rc))
	}
	return out, nil
}

// handleMethod 按宿主方法名分派到注册声明、配置重载、auth、executor、调度或默认未知方法分支。
// [参数] method：宿主方法名；request：请求 JSON 字节。
// [返回] []byte：响应 JSON；error：处理失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-14 增加 management.register 与 management.handle 两个管理方法分派。
func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		configure(request)
		return okEnvelope(xhxRegistration())
	// 5 个宿主 auth 方法分派：auth.identifier、auth.parse、auth.login.start、auth.login.poll 与 auth_refresh（auth.refresh）。
	case pluginabi.MethodAuthIdentifier:
		return handleAuthIdentifier(request)
	case pluginabi.MethodAuthParse:
		return handleAuthParse(request)
	case pluginabi.MethodAuthLoginStart:
		return handleStartLogin(request)
	case pluginabi.MethodAuthLoginPoll:
		return handlePollLogin(request)
	case pluginabi.MethodAuthRefresh:
		return handleRefreshAuth(request)
	// 2 个宿主模型方法分派：model.static 与 model.for_auth。
	case pluginabi.MethodModelStatic:
		return handleModelStatic(request)
	case pluginabi.MethodModelForAuth:
		return handleModelForAuth(request)
	// 4 个宿主 executor 方法分派：executor.identifier、executor.execute、executor.execute_stream 与 executor.count_tokens。
	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(executorIdentifier())
	case pluginabi.MethodExecutorExecute:
		return handleExecExecute(request)
	case pluginabi.MethodExecutorExecuteStream:
		return handleExecStream(request)
	case pluginabi.MethodExecutorCountTokens:
		return handleCountTokens(request)
	// 2 个宿主管理方法分派：management.register 与 management.handle。
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistration())
	case pluginabi.MethodManagementHandle:
		return handleManagement(request)
	// 1 个宿主调度方法分派：scheduler.pick。
	case pluginabi.MethodSchedulerPick:
		return handleSchedulerPick(request)
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// envelope 是宿主 RPC 的统一响应封包。
type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

// envelopeError 描述失败响应的错误码与说明。
type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

// registration 是 plugin.register 返回的注册声明。
type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
	Resources     []registrationResource `json:"resources,omitempty"`
}

// registrationResource 描述插件对外暴露的浏览器可访问资源条目。
type registrationResource struct {
	// Path 是资源在宿主资源路由中的子路径。
	Path string `json:"path"`
	// Type 是资源响应的内容类型。
	Type string `json:"type"`
}

// registrationCapability 声明插件向宿主提供的能力开关。
type registrationCapability struct {
	ModelProvider         bool                         `json:"model_provider"`
	AuthProvider          bool                         `json:"auth_provider"`
	FrontendAuthProvider  bool                         `json:"frontend_auth_provider"`
	Executor              bool                         `json:"executor"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
	Scheduler             bool                         `json:"scheduler"`
	ManagementAPI         bool                         `json:"management_api"`
}

// xhxRegistration 构造 shangtang 插件的注册声明，含 8 项能力键、8 个配置字段与 panel 资源条目。
// [参数] 无。
// [返回] registration：宿主注册声明结构体。
// 最近修改时间：2026-12-21；改动原因：TASK-11 在注册声明资源列表加入 panel 条目。
func xhxRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             pluginDisplayName,
			Version:          pluginVersion,
			Author:           "luode0320",
			GitHubRepository: pluginRepositoryURL,
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{Name: "client_name", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-name 的取值（客户端名称）。"},
				{Name: "client_version", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-version 的取值（客户端版本号）。"},
				{Name: "os_version", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-os-version 的取值（客户端系统版本）。"},
				{Name: "desktop_platform", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-platform 的取值（桌面平台标识）。"},
				{Name: "channel", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-channel 的取值（发布渠道）。"},
				{Name: "device_id_prefix", Type: pluginapi.ConfigFieldTypeString, Description: "上游请求头 x-client-device-id 的前缀，按账号稳定生成设备标识。"},
				{Name: "keepalive_interval_hours", Type: pluginapi.ConfigFieldTypeInteger, Description: "主动续期的承诺间隔（小时，默认 8）：填 0 使用缺省值，超过 8 夹到 8。"},
				{Name: "keepalive_auto", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用自动续期（默认开启）。"},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			AuthProvider:          true,
			FrontendAuthProvider:  false,
			Executor:              true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeOAuth,
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
			Scheduler:             true,
			ManagementAPI:         true,
		},
		Resources: []registrationResource{
			{Path: panelResourcePath, Type: panelContentType},
		},
	}
}

// defaultPluginConfig 返回指纹配置的零值缺省表，字段全部可由 ConfigFields 覆盖。
// [参数] 无。
// [返回] pluginConfig：默认配置（续期间隔缺省 8 小时、自动续期缺省开启）。
// 最近修改时间：2026-12-21；改动原因：TASK-08 为续期配置补上缺省值。
func defaultPluginConfig() pluginConfig {
	auto := true
	return pluginConfig{
		KeepaliveIntervalHours: int(defaultKeepaliveActiveInterval / time.Hour),
		KeepaliveAuto:          &auto,
	}
}

// configure 解析宿主下发的 config_yaml 并保存为当前插件配置。
// [参数] raw：宿主生命周期请求 JSON，config_yaml 字段为 YAML 原文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 实现 plugin.register 与 plugin.reconfigure 的配置保存。
func configure(raw []byte) {
	next := defaultPluginConfig()
	if len(raw) > 0 {
		var req struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &req); err == nil && len(req.ConfigYAML) > 0 {
			// 1. 解析 YAML 失败时保留缺省值，避免半解析配置污染指纹。
			parsed := defaultPluginConfig()
			if err := yaml.Unmarshal(req.ConfigYAML, &parsed); err == nil {
				next = parsed
			}
		}
	}
	pluginConfigMu.Lock()
	pluginConfigNow = next
	pluginConfigMu.Unlock()
	// 2. 把续期配置落到续期状态，间隔经 clampKeepaliveInterval 夹取（DEC-05）。
	applyKeepaliveConfig(next)
}

// applyKeepaliveConfig 把解析后的插件配置同步到续期状态，间隔按小时换算后夹取。
// [参数] cfg：最近一次解析得到的插件配置。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 在 plugin.reconfigure 解析后调用 clampKeepaliveInterval。
func applyKeepaliveConfig(cfg pluginConfig) {
	interval := time.Duration(cfg.KeepaliveIntervalHours) * time.Hour
	auto := true
	if cfg.KeepaliveAuto != nil {
		auto = *cfg.KeepaliveAuto
	}
	setKeepaliveConfig(clampKeepaliveInterval(interval), auto)
}

// loadedPluginConfig 读取当前插件配置快照。
// [参数] 无。
// [返回] pluginConfig：最近一次 register 或 reconfigure 保存的配置。
// 最近修改时间：2026-12-21；改动原因：TASK-01 提供重载后回读配置的入口。
func loadedPluginConfig() pluginConfig {
	pluginConfigMu.RLock()
	defer pluginConfigMu.RUnlock()
	return pluginConfigNow
}

// writeResponse 把响应字节写入宿主的 ABI 缓冲区。
// [参数] resp：响应缓冲区指针；data：待写入字节。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-01 对齐 workbuddy-ai 的响应写出形态。
func writeResponse(resp *C.cliproxy_buffer, data []byte) {
	if resp == nil || len(data) == 0 {
		return
	}
	resp.ptr = C.CBytes(data)
	resp.len = C.size_t(len(data))
}

// okEnvelope 把结果序列化为 ok 为 true 的响应封包。
// [参数] v：结果对象。
// [返回] []byte：封包 JSON；error：序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-01 建立统一成功响应形态。
func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

// errorEnvelope 构造 ok 为 false 的错误响应封包。
// [参数] code：错误码；msg：错误说明。
// [返回] []byte：封包 JSON。
// 最近修改时间：2026-12-21；改动原因：TASK-01 建立统一失败响应形态。
func errorEnvelope(code, msg string) []byte {
	b, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: msg}})
	return b
}
