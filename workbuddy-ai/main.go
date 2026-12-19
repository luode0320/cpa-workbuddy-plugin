// Package main implements the WorkBuddy AI (International) CLIProxyAPI dynamic plugin.
//
// workbuddy-ai wraps WorkBuddy AI (www.workbuddy.ai) as a cliproxy provider:
// it performs the native WorkBuddy AI web OAuth login flow, refreshes access
// tokens, queries trial packages / credits, and forwards OpenAI-compatible chat
// completion requests to the upstream /v2/chat/completions endpoint.
//
// Built with -buildmode=c-shared and exports the cliproxy C ABI entry points.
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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	providerName      = "workbuddy-ai-provider"
	pluginDisplayName = "WorkBuddy AI"
	authFileName      = "workbuddyai.json"
	pluginLogoURL     = "https://raw.githubusercontent.com/DGZSbot/ai-icon/refs/heads/main/WorkBuddy.png"

	// Upstream endpoints strictly pinned to workbuddy.ai
	upstreamBase  = "https://www.workbuddy.ai"
	originReferer = "https://www.workbuddy.ai"

	// ideNameHeaderValue 是 X-IDE-Name 的取值，同时也是 User-Agent 的品牌前缀
	// （上游形态为 `${X-IDE-Name}/${版本}`，见 client_version.go）。
	ideNameHeaderValue = "WorkBuddy"

	endpointAuthState    = upstreamBase + "/v2/plugin/auth/state?platform=CLI"
	endpointLoginAcct    = upstreamBase + "/v2/plugin/login/account?state="
	endpointAuthToken    = upstreamBase + "/v2/plugin/auth/token?state="
	endpointTokenRefresh = upstreamBase + "/v2/plugin/auth/token/refresh"
	endpointChat         = upstreamBase + "/v2/chat/completions"
	endpointModels       = upstreamBase + "/v3/config"

	loginTTL = 5 * time.Minute
)

type loginCtx struct {
	client  *http.Client
	expires time.Time
}

var (
	hostAPI        *C.cliproxy_host_api
	loginStates    sync.Map
	httpClientOnce sync.Once
	sharedClient   *http.Client
)

const loginStatesPruneInterval = time.Minute

func init() {
	// 登记本实例所有权标记：宿主热重载不调用 plugin_shutdown，旧实例的常驻
	// 循环会一直跑下去，各循环用 retireIfSuperseded 自行退出（见 instance_guard.go）。
	claimPluginInstance()
	// 永久封禁（11140）的跨重启记忆由 sidecar 承担，载入点在这里：必须在任何
	// 路由判据可用之前完成，否则重启后的第一个请求会放行一个被封账号。
	if n := loadPermanentBansFromSidecar(); n > 0 {
		log.Printf("[workbuddy-ai] loaded %d permanently banned accounts from sidecar", n)
	}
	// 存量清理：退役前的 sidecar 条目记录的是「写盘禁用」，那条链路已不存在，
	// 启动时把它们从文件里物理删掉，避免磁盘上长期留着失效的「禁用账本」。
	if n := cleanupRetiredFailoverStateEntries(); n > 0 {
		log.Printf("[workbuddy-ai] failover sidecar cleanup: removed %d retired entries from disk", n)
	}
	// 启动错峰：避免多个插件在同一时刻拉起后台循环形成内存与请求峰值。
	goAfterStartupJitter(watchdogLoop)
	// 禁用探活：每 10 分钟串行遍历被本机制禁用的账号，回放失败模型，成功即解除禁用。
	// 冷却本身不再探测（cooldown_probe.go 已移除），见 failover_disable.go。
	goAfterStartupJitter(failoverProbeLoop)
	// 外部启用对账：每 2 分钟把「用户已手动启用」同步回插件侧（含盘上陈旧标记），
	// 否则手动启用的号最长 10 分钟仍被排除。
	goAfterStartupJitter(failoverReconcileLoop)
	// 积分扫描：每小时串行刷新全部账号（不区分启用/禁用），写 sidecar 后
	// 逐个跑三档分级检查。与 watchdog 分工：watchdog 管探活，本循环管积分。
	// 首轮带抖动，避免六个插件同刻对齐形成整点尖峰。
	goAfterStartupJitter(creditSweepLoop)
	go func() {
		ticker := time.NewTicker(loginStatesPruneInterval)
		defer ticker.Stop()
		for range ticker.C {
			now := time.Now()
			loginStates.Range(func(key, value any) bool {
				if lc, ok := value.(*loginCtx); ok && now.After(lc.expires) {
					loginStates.Delete(key)
				}
				return true
			})
		}
	}()
}

func main() {}

// -----------------------------------------------------------------------------
// C ABI exports
// -----------------------------------------------------------------------------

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

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {}

// -----------------------------------------------------------------------------
// Host calls
// -----------------------------------------------------------------------------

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

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		configure(request)
		return okEnvelope(wbRegistration())
	case pluginabi.MethodModelStatic:
		return handleModelStatic(request)
	case pluginabi.MethodModelForAuth:
		return handleModelForAuth(request)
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
	case pluginabi.MethodExecutorCountTokens:
		return okEnvelope(pluginapi.ExecutorResponse{Payload: []byte(`{"input_tokens":0}`)})
	case pluginabi.MethodManagementRegister:
		var regReq pluginapi.ManagementRegistrationRequest
		if err := json.Unmarshal(request, &regReq); err == nil {
			if regReq.BasePath != "" {
				setManagementBasePath(regReq.BasePath)
			}
		}
		return okEnvelope(managementRegistration())
	case pluginabi.MethodManagementHandle:
		return handleManagement(request)
	case pluginabi.MethodSchedulerPick:
		return handleSchedulerPick(request)
	case pluginabi.MethodUsageHandle:
		return handleUsage(request)
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// -----------------------------------------------------------------------------
// Registration & models
// -----------------------------------------------------------------------------

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// HTTPStatus 是上游失败对应的 HTTP 状态码，供宿主 statusCodeFromError 识别。
	// 宿主只认 StatusCode() int 数字接口，纯文本错误恒得 0：400 因此被当作可
	// 重试错误，导致同一请求在账号池内逐个轮转（生产实测 20 个账号全覆盖）。
	HTTPStatus int `json:"http_status,omitempty"`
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
	FrontendAuthProvider  bool                         `json:"frontend_auth_provider"`
	Executor              bool                         `json:"executor"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
	Scheduler             bool                         `json:"scheduler"`
	ManagementAPI         bool                         `json:"management_api"`
	UsagePlugin           bool                         `json:"usage_plugin"`
}

var version = "1.0.3"

func wbRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             pluginDisplayName,
			Version:          version,
			Author:           "luode0320 (based on workbuddy by Sliverkiss/lovingfish)",
			GitHubRepository: "https://github.com/luode0320/cpa-workbuddy-plugin",
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{Name: "checkin_auto", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用自动签到（每4小时一次，本地时间 00:00/04:00/08:00/12:00/16:00/20:00，默认开启）。"},
				{Name: "lifecycle_auto", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用后台备注维护与历史「额度耗尽禁用」标记的解禁（默认关闭）；额度耗尽本身不会禁用账号。"},
				{Name: "token_keepalive", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用 access-token 自动刷新，防止 Keycloak 离线会话过期（默认开启）：每小时一个续期检查点，距上次成功续期满 keepalive_interval_hours（默认 8 小时，实际刷新间隔稳定在 7~8 小时）或 access token 临近过期（24 小时内）时刷新。"},
				{Name: "keepalive_interval_hours", Type: pluginapi.ConfigFieldTypeInteger, Description: "主动续期的承诺间隔（小时，默认 8）：距上次成功续期满这个时长即续期一次，不等令牌临近过期。实际刷新间隔 = 该值减去 1 小时（判定每小时一次），所以填 8 时实际间隔稳定在 7~8 小时。填 0 使用缺省值；超过 8 会被夹到 8（每 8 小时至少主动续一次是红线，配置不能突破）；调小更激进（刷得更早、上游调用更多）。"},
				{Name: "context_char_budget", Type: pluginapi.ConfigFieldTypeInteger, Description: "上下文字符预算（默认 0 = 关闭裁剪，全量透传）：填正数才启用——超预算时裁掉最旧的中间历史并保留 system、首轮与最近尾条。建议 290000（约 512KB 请求体）。填 0 立即恢复全量透传。"},
				{Name: "context_keep_head_messages", Type: pluginapi.ConfigFieldTypeInteger, Description: "上下文裁剪时保留的头部消息条数（默认保留 system 与首轮对话），<=0 由内部忽略。"},
				{Name: "context_keep_tail_messages", Type: pluginapi.ConfigFieldTypeInteger, Description: "上下文裁剪时保留的尾部最近消息条数，<=0 由内部忽略。"},
				{Name: "dsh_fingerprint_neutralize", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用 DSH 客户端指纹中和（默认开启）：DeepSeek-Harness 客户端会往 system/assistant 注入 @ 文件引用说明段，上游命中即回 400/code 11128。开启后把该段锚点改写为 (at)，user/tool 消息一字不动。上游撤销该风控规则后可填 false 关闭。"},
				{Name: "models", Type: pluginapi.ConfigFieldTypeArray, Description: "可选模型列表。每个条目可包含 id、name、alias、context、max_tokens、enabled、reasoning 字段；配置后优先于自动获取的模型列表。"},
				{Name: "scheduler_mode", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{schedulerModeSession, schedulerModeCredits, schedulerModeOff}, Description: "多账号选择策略：session（按会话轮询，同一会话 1 小时内固定同一账号；默认）／credits（面板指定的固定账号）／off（交给内置逻辑）。"},
				{Name: "failover_disable_min_count", Type: pluginapi.ConfigFieldTypeInteger, Description: "写盘禁用的连续失败门限，默认 3：同一账号连续失败达到该次数才写盘禁用。前两次失败只走内存冷却（数分钟内自愈）。填 1 恢复「首次失败即禁用」的旧行为；拥堵类失败（6004 模型级限流 / 6021 渠道满载）不受此项影响，永不禁用。"},
				{Name: "rotation_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用连续使用轮换（默认开启）：单个账号连续承流达到 rotation_serve_minutes 后主动让位，进入 rotation_cooldown_minutes 冷却，后续请求改由其它账号承接。与 priority 不同，该机制在请求入口换号，已绑定会话同样生效；关闭填 false。"},
				{Name: "rotation_serve_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "单账号连续承流多少分钟后让位（默认 60）。仅在 rotation_enabled 开启时生效；填 0 等同关闭轮换。"},
				{Name: "rotation_cooldown_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "轮换让位后停留在冷却的时长（默认 60）。仅在 rotation_enabled 开启时生效；填 0 等同关闭轮换。"},
				{Name: "rotation_idle_reset_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "连续使用的中断阈值（默认 10）：账号距上次使用超过该时长即视为新一轮，重新计时，避免零散流量被误判为持续负载。"},
				{Name: "client_version", Type: pluginapi.ConfigFieldTypeString, Description: "可选：钉死 User-Agent 里上报给上游的产品版本号。留空时每天自动从官方发布源拉取最新版本；填如 2.174.0 则固定使用该值、不再自动更新。注意 X-IDE-Version 头固定为 0.0.0，不受此项影响。"},
				{Name: "usage_report_url", Type: pluginapi.ConfigFieldTypeString, Description: "可选：覆盖 CPAMP 用量上报地址（默认 http://cpa-manager-plus:18317/v0/management/usage/import；也可用环境变量 USAGE_REPORT_URL）。"},
				{Name: "usage_report_key", Type: pluginapi.ConfigFieldTypeString, Description: "可选：覆盖 CPAMP 管理密钥。优先从环境变量 CPAMP_ADMIN_KEY / USAGE_REPORT_KEY 或密钥文件 /run/secrets/cpamp_admin_key 自动探测。"},
				{Name: "cpa_management_url", Type: pluginapi.ConfigFieldTypeString, Description: "可选：CPA 宿主管理 API 地址，默认 http://127.0.0.1:8317。仅当宿主管理端口非默认时才需要填。"},
				{Name: "cpa_management_key", Type: pluginapi.ConfigFieldTypeString, Description: "可选：CPA 宿主管理密钥。填写后，失败禁用会改为调用宿主 auth-files/status 接口写入路由真相源，宿主选择器才能真正跳过该账号。留空则沿用旧的直写物理文件路径。也可用环境变量 WB_CPA_MANAGEMENT_KEY。"},
				{Name: "usage_feed_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "将每次请求的 token 用量追加写入共享 NDJSON 数据流，供 token-usage-tracker 插件消费（默认开启）。"},
				{Name: "usage_feed_path", Type: pluginapi.ConfigFieldTypeString, Description: "可选：共享用量数据流路径（默认 CLIProxyAPI根目录/data/token-usage-feed.ndjson）。必须与 token-usage-tracker 的 usage_feed_path 保持一致。"},
				{Name: "slow_account_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用慢速账号冷却（默认开启）：某账号在某个模型上的首字延迟中位数显著高于同池同模型水平时，在该模型上进入冷却并让出流量。慢是性能问题不是故障，只走内存冷却，到期自动恢复，不写盘禁用。"},
				{Name: "slow_ttft_ratio_x10", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速判定倍数阈值 ×10（默认 25 即 2.5 倍）：账号首字延迟中位数达到同池基准的该倍数即判慢。必须大于 10。"},
				{Name: "slow_window_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "首字延迟样本统计窗口（默认 15 分钟）：只统计窗口内的成功请求样本。"},
				{Name: "slow_min_samples", Type: pluginapi.ConfigFieldTypeInteger, Description: "参与慢速判定所需的最小样本数（默认 5）：样本不足时不判定，避免单条毛刺误伤。"},
				{Name: "slow_cooldown_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速冷却时长（默认 10 分钟）：到期自动恢复，无需探活。"},
				{Name: "slow_min_ttft_ms", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速判定的绝对下限毫秒（默认 3000）：低于该值一律不判慢，避免全池都快时相对放大误伤；填 0 表示不设下限。"},
				{Name: "slow_min_pool_size", Type: pluginapi.ConfigFieldTypeInteger, Description: "账号池准入下限（默认 20）：账号总数（启用 + 停用）须严格大于该值才触发慢速判定。池子太小时下四分位基线退化，两个账号里任一次抖动就会让其中一个被判慢、互相顶替。"},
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
			ManagementAPI:         true,
			Scheduler:             true,
			UsagePlugin:           true,
		},
	}
}

const dynamicModelsCacheTTL = 5 * time.Minute

// dynamicModelsFailCacheTTL 是模型发现「全部账号尝试失败」后的负缓存窗口：
// 窗口内动态发现入口直接返回 nil，不再逐账号重扫。上游失败若不设负缓存，
// 会被宿主每次 auth 重写触发的 model.for_auth 放大成 N+1 请求风暴（生产 OOM 主因）。
//
// 窗口按账号分片（见 dynamicModelsFails）：单账号 token 过期不应让全池账号
// 一起放弃发现——那会让宿主把所有账号的模型一并注销（生产 2026-12-03 事故）。
const dynamicModelsFailCacheTTL = 5 * time.Minute

// dynamicModelsCache 保存「最近一次成功的模型列表」，按账号分片。
//
// 按账号分片存储（key = AuthID）：模型清单是账号级事实，不同账号的上游可用
// 模型可能不同（额度、地域、灰度）。共用一份全局缓存会让一个账号的失败
// 污染全池，进而触发宿主按账号注销模型。
//
// 失败时不清空 models：宿主在 model.for_auth 拿到空列表时会注销该账号登记的
// 全部模型（sdk/cliproxy/service_models.go 的 unregisterModelsForAuthFenced），
// 表现为 /v1/models 里模型整体消失、客户端报 "unknown provider for model"。
// 因此此处保留上一次成功的结果作为兜底（stale-while-error）。
var dynamicModelsCache struct {
	sync.RWMutex
	byAccount map[string]*dynamicModelsCacheEntry
}

// dynamicModelsCacheEntry 保存单个账号最近一次模型发现的结果。
type dynamicModelsCacheEntry struct {
	models  []pluginapi.ModelInfo
	fetched time.Time
}

// dynamicModelsFails 记录各账号最近一次发现失败的时间，用于负缓存（防风暴）。
// 分账号存放，避免一个账号失败连带全池放弃发现。
var dynamicModelsFails struct {
	sync.RWMutex
	byAccount map[string]time.Time
}

// dynamicModelsCacheKey 归一化账号标识，作为模型缓存与负缓存的键。
// [参数] authID：宿主传入的账号标识
// [返回] 归一化后的缓存键
// 最近修改时间 2026-12-03（新增：模型缓存按账号分片）
func dynamicModelsCacheKey(authID string) string {
	return strings.ToLower(strings.TrimSpace(authID))
}

// dynamicModelsAggregateKey 是无账号上下文写入时使用的聚合缓存键。
const dynamicModelsAggregateKey = "__aggregate__"

var modelAliasCache struct {
	sync.RWMutex
	byAlias map[string]string
}

// storedAuth is the on-disk shape of a workbuddy-ai credential.
type storedAuth struct {
	Auth    storedTokens  `json:"auth"`
	Account storedAccount `json:"account"`
	// RefreshedAt 是最近一次令牌续期成功的时间（unix 秒），落在文档顶层。
	// keepalive 用它实现「距上次成功续期满 keepaliveActiveInterval 即主动续期」。
	RefreshedAt int64 `json:"refreshedAt,omitempty"`
}

type storedTokens struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"`
	Domain       string `json:"domain"`
}

type storedAccount struct {
	UID          string `json:"uid"`
	EnterpriseID string `json:"enterpriseId"`
	Nickname     string `json:"nickname"`
}

type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type tokenData struct {
	AccessToken      string `json:"accessToken"`
	RefreshToken     string `json:"refreshToken"`
	ExpiresIn        int64  `json:"expiresIn"`
	RefreshExpiresIn int64  `json:"refreshExpiresIn"`
	Domain           string `json:"domain"`
}

type accountData struct {
	UID          string `json:"uid"`
	EnterpriseID string `json:"enterpriseId"`
	Nickname     string `json:"nickname"`
}

type authStateData struct {
	State   string `json:"state"`
	AuthURL string `json:"authUrl"`
}

func parseStored(raw []byte) (*storedAuth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	var sa storedAuth
	if _, nested := probe["auth"]; nested {
		if err := json.Unmarshal(raw, &sa); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
	} else if isThirdPartyStored(probe) {
		// 第三方导出的账号记录 {"auth_raw":{...},"profile_raw":{...}}。
		sa = parseThirdPartyStored(raw)
	} else {
		var flat struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
			RefreshedAt  int64  `json:"refreshedAt"`
		}
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		sa.Auth = storedTokens{AccessToken: flat.AccessToken, RefreshToken: flat.RefreshToken, ExpiresAt: flat.ExpiresAt, Domain: flat.Domain}
		sa.Account = storedAccount{UID: flat.UID, EnterpriseID: flat.EnterpriseID, Nickname: flat.Nickname}
		sa.RefreshedAt = flat.RefreshedAt
	}
	if sa.Auth.AccessToken == "" {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	if sa.Auth.Domain == "" {
		sa.Auth.Domain = "www.workbuddy.ai"
	}
	return &sa, nil
}

// commonHeaders 填充所有上游请求的通用头。
//
// User-Agent 使用每日更新的产品版本号；X-IDE-Version 是另一套语义，固定发
// 0.0.0（独立客户端没有宿主 IDE 版本），详见 client_version.go。
//
// [参数] req：待填充的 HTTP 请求。
// [返回] 无。
// 最近修改时间：2026-10-24；改动原因：UA 改为上游真实形态 `WorkBuddy/<版本>`，并补 X-IDE-Version。
func commonHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", originReferer)
	req.Header.Set("Referer", originReferer+"/")
	req.Header.Set("User-Agent", currentUserAgent())
	req.Header.Set("X-IDE-Version", currentIDEVersionHeader())
}

func upstreamBaseFor(sa *storedAuth) string {
	return upstreamBase
}

func endpointChatFor(sa *storedAuth) string {
	return upstreamBase + "/v2/chat/completions"
}

func endpointTokenRefreshFor(sa *storedAuth) string {
	return upstreamBase + "/v2/plugin/auth/token/refresh"
}

func endpointModelsFor(sa *storedAuth) string {
	return upstreamBase + "/v3/config"
}

// backendHeaders 为聊天补全请求注入鉴权、使用端标识与来源头。
// [参数] req: 待填充的 HTTP 请求; sa: 账号凭据对象。
// [返回] 无。
// 最近修改时间：2026-10-11 21:05:00 补使用端标识头，使上游记录 client 字段为 WorkBuddy
func backendHeaders(req *http.Request, sa *storedAuth) {
	commonHeaders(req)
	// 为每次上游调用补齐会话追踪头，避免国际版返回 11128。
	req.Header.Set("X-Conversation-ID", newConversationTraceID())
	requestID := newConversationTraceID()
	req.Header.Set("X-Conversation-Request-ID", requestID)
	req.Header.Set("X-Conversation-Message-ID", newConversationTraceID())
	req.Header.Set("X-Root-Request-ID", requestID)
	if sa.Auth.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+sa.Auth.AccessToken)
	} else {
		req.Header.Set("X-No-Authorization", "1")
	}
	if sa.Account.UID != "" {
		req.Header.Set("X-User-Id", sa.Account.UID)
	} else {
		req.Header.Set("X-No-User-Id", "1")
	}
	if sa.Account.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", sa.Account.EnterpriseID)
	} else {
		req.Header.Set("X-No-Enterprise-Id", "1")
	}
	req.Header.Set("X-Domain", "www.workbuddy.ai")
	req.Header.Set("X-Product", "SaaS")
	// 使用端标识：声明请求来自 WorkBuddy 客户端，供上游记录 client / agentPurpose 字段。
	// X-IDE-Version 已在 commonHeaders 中填充（固定 0.0.0，与 UA 版本号语义不同）。
	req.Header.Set("X-IDE-Type", ideNameHeaderValue)
	req.Header.Set("X-IDE-Name", ideNameHeaderValue)
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("Origin", originReferer)
	req.Header.Set("Referer", originReferer+"/")
}

// newConversationTraceID 生成独立的 UUID v4，不携带账号或凭据信息。
func newConversationTraceID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	var probeType struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(req.RawJSON, &probeType)
	declared := strings.ToLower(strings.TrimSpace(probeType.Type))
	if declared != "" && declared != providerName && declared != "workbuddy-ai" {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if declared == "" {
		routed := strings.EqualFold(strings.TrimSpace(req.Provider), providerName) || strings.EqualFold(strings.TrimSpace(req.Provider), "workbuddy-ai")
		prefixed := strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.FileName)), authFilePrefix)
		if !routed && !prefixed {
			return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
		}
	}
	sa, err := parseStored(req.RawJSON)
	if err != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	ad := toAuthDataOpts(sa, nil, parseDisabledFromAuthJSON(req.RawJSON))
	// 盘上本机制的顶层键必须随这次回传一起交回宿主：宿主吸收文件后，会用我们
	// 给出的 StorageJSON + Metadata 反向重建物理文档，不回传就抹掉标记，
	// 10 分钟禁用探活将再也认不出「这个号是本机制禁用的」。
	carryFailoverKeysIntoMetadata(ad.Metadata, req.RawJSON)
	ad.ID = ""
	if fn := strings.TrimSpace(req.FileName); fn != "" {
		ad.FileName = fn
	}
	return okEnvelope(pluginapi.AuthParseResponse{
		Handled: true,
		Auth:    ad,
	})
}

func toAuthData(sa *storedAuth) pluginapi.AuthData {
	return toAuthDataOpts(sa, nil, false)
}

func toAuthDataOpts(sa *storedAuth, cr *creditsSummary, disabled bool) pluginapi.AuthData {
	storage, _ := json.Marshal(sa)
	id := providerName
	fileName := authFileName
	if sa != nil {
		if uid := sanitizeUIDForFileName(sa.Account.UID); uid != "" {
			id = uid
			fileName = authFilePrefix + uid + ".json"
		}
	}
	label := labelForAuth(sa)
	meta := enrichAuthMetadata(sa, cr, disabled)
	return pluginapi.AuthData{
		Provider:    providerName,
		ID:          id,
		FileName:    fileName,
		Label:       label,
		Disabled:    disabled,
		StorageJSON: storage,
		Metadata:    meta,
	}
}

func handleExecExecute(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	upstreamModel := resolveUpstreamModel(req.Model, req.AuthAttributes)
	started := time.Now()
	authUID := ""
	if sa.Account.UID != "" {
		authUID = sa.Account.UID
	}
	accountLabel := strings.TrimSpace(sa.Account.Nickname)
	if accountLabel == "" {
		accountLabel = authUID
	}
	sessionKey := extractSessionKeyFromSources(req.Headers, req.Metadata)
	body := prepareUpstreamBody(req.Payload, req.OriginalRequest, sa, upstreamModel)
	reasoningEffort := reasoningEffortFromBody(body)

	budget := loadedRetryOn4xx()
	curSA := sa
	curBody := body
	var (
		completion    []byte
		completionErr error
		usedAuthID    = req.AuthID
	)

	initID := strings.TrimSpace(req.AuthID)
	if initID == "" && curSA != nil {
		initID = strings.TrimSpace(curSA.Auth.AccessToken)
		if initID == "" {
			initID = strings.TrimSpace(curSA.Account.UID)
		}
	}
	// 轮换让位与失败冷却共用同一个换号入口：账号连续承流满阈值后，
	// 新请求主动切到其它账号；已绑定的宿主会话同样在这一层被切走。
	rotationNow := time.Now()
	if initID != "" && (isAuthModelCoolingDown(initID, upstreamModel) ||
		(curSA != nil && curSA.Account.UID != "" && isAuthModelCoolingDown(curSA.Account.UID, upstreamModel)) ||
		rotationCoolingDown(initID, rotationNow) ||
		(curSA != nil && curSA.Account.UID != "" && rotationCoolingDown(curSA.Account.UID, rotationNow))) {
		if nextID, nextSA, hasNext := pickNextAuthForModel(initID, upstreamModel); hasNext && nextSA != nil {
			curSA = nextSA
			curBody = prepareUpstreamBody(req.Payload, req.OriginalRequest, curSA, upstreamModel)
			reasoningEffort = reasoningEffortFromBody(curBody)
			usedAuthID = nextID
			authUID = curSA.Account.UID
			accountLabel = strings.TrimSpace(curSA.Account.Nickname)
			if accountLabel == "" {
				accountLabel = authUID
			}
		}
	}

	// nonStreamTTFTNS 由 doExecuteOnce 带出：非流式路径的首字延迟，
	// 成功分支需要它上报慢速冷却样本。
	nonStreamTTFTNS := uint64(0)
	for attempt := 0; attempt <= budget; attempt++ {
		var attemptTTFT uint64
		completion, attemptTTFT, completionErr = doExecuteOnce(curBody, curSA, req.Model)
		nonStreamTTFTNS = attemptTTFT
		if completionErr == nil {
			authUID = curSA.Account.UID
			accountLabel = strings.TrimSpace(curSA.Account.Nickname)
			if accountLabel == "" {
				accountLabel = authUID
			}
			usedAuthID = strings.TrimSpace(curSA.Auth.AccessToken)
			if usedAuthID == "" {
				usedAuthID = strings.TrimSpace(curSA.Account.UID)
			}
			resetModelBlockedState(upstreamModel)
			break
		}
		// 11128：把命中的账号×模型写入冷却并禁用账号，立即停止本轮换号。
		// 上游拦截的是这个组合，其余账号大概率同样命中，继续换号只会把
		// 预算耗在一连串必败的往返上；恢复改由 10 分钟禁用探活裁决。
		statusCode := parseUpstreamStatusFromErr(completionErr)
		if isModelBlockedError(statusCode, completionErr.Error()) {
			currentID := strings.TrimSpace(curSA.Auth.AccessToken)
			if currentID == "" {
				currentID = strings.TrimSpace(curSA.Account.UID)
			}
			// 渠道级拦截（unapproved channel）不罚号，由 noteUpstreamBlockHit 分流。
			noteUpstreamBlockHit(currentID, upstreamModel, statusCode, completionErr.Error())
			break
		}
		if !shouldRotateOnUpstreamErr(statusCode, completionErr.Error()) || attempt >= budget || curSA == nil {
			break
		}
		currentID := strings.TrimSpace(curSA.Auth.AccessToken)
		if currentID == "" {
			currentID = strings.TrimSpace(curSA.Account.UID)
		}
		_, nextSA, hasNext := pickNextAuthForModel(currentID, upstreamModel)
		if !hasNext || nextSA == nil {
			break
		}
		curSA = nextSA
		curBody = prepareUpstreamBody(req.Payload, req.OriginalRequest, curSA, upstreamModel)
		reasoningEffort = reasoningEffortFromBody(curBody)
	}
	if completionErr != nil {
		publishUsage(req.Model, upstreamModel, authUID, started, usage.Detail{}, true, parseUpstreamStatusFromErr(completionErr), completionErr.Error(), reasoningEffort, 0, accountLabel, sessionKey)
		reconcileAfterExecutorErrorForModel(usedAuthID, upstreamModel, parseUpstreamStatusFromErr(completionErr), completionErr.Error())
		statusCode := parseUpstreamStatusFromErr(completionErr)
		if statusCode == 0 {
			noteAccountFailureForModel(usedAuthID, upstreamModel, 0, completionErr.Error())
		} else if statusCode == 200 {
			// 200 承载的失败帧没有可用状态码，按模型维度显式记账。
			noteSSEErrorFailure(usedAuthID, upstreamModel, completionErr.Error())
		}
		return nil, completionErr
	}
	publishUsage(req.Model, upstreamModel, authUID, started, usageDetailFromCompletion(completion), false, 0, "", reasoningEffort, nonStreamTTFTNS, accountLabel, sessionKey)
	invalidateAccountCredits(usedAuthID, authUID)
	resetAccountFailover(usedAuthID)
	// 慢速打点：真实成功才记样本，失败换号不计（错误耗时不是首字延迟）。
	noteSlowObservation(usedAuthID, upstreamModel, nonStreamTTFTNS)
	// 连续使用轮换：只在真实成功后推进计时；达到 serve 阈值时让位，
	// 使长时间承流的账号主动退出，把后续请求交给其它账号。
	noteRotationUsage(usedAuthID)
	return okEnvelope(pluginapi.ExecutorResponse{Payload: completion})
}

type streamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func handleExecStream(raw []byte) ([]byte, error) {
	var req executorStreamRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	upstreamModel := resolveUpstreamModel(req.Model, req.AuthAttributes)
	started := time.Now()
	authUID := ""
	if sa.Account.UID != "" {
		authUID = sa.Account.UID
	}
	accountLabel := strings.TrimSpace(sa.Account.Nickname)
	if accountLabel == "" {
		accountLabel = authUID
	}
	sessionKey := extractSessionKeyFromSources(req.Headers, req.Metadata)
	body := req.Payload
	if len(body) == 0 {
		body = req.OriginalRequest
	}
	body = prepareUpstreamBody(body, nil, sa, upstreamModel)
	reasoningEffort := reasoningEffortFromBody(body)

	headers := streamHeaders()
	sseFramed := clientNeedsSSEFrame(req.Metadata)

	if req.StreamID == "" {
		collector := &sseUsageCollector{}
		chunks, statusCode, errCollect := collectUpstreamStream(body, sa, sseFramed, collector, upstreamModel)
		if errCollect != nil {
			publishUsage(req.Model, upstreamModel, authUID, started, usage.Detail{}, true, statusCode, errCollect.Error(), reasoningEffort, collector.ttftNS(started), accountLabel, sessionKey)
			if statusCode == 0 {
				noteAccountFailureForModel(req.AuthID, upstreamModel, 0, errCollect.Error())
			} else if statusCode < 400 {
				// 200 承载的失败帧没有可用状态码，按模型维度显式记账。
				noteSSEErrorFailure(req.AuthID, upstreamModel, errCollect.Error())
			}
			return nil, errCollect
		}
		syncTTFTNS := collector.ttftNS(started)
		publishUsage(req.Model, upstreamModel, authUID, started, collector.detail(), false, 0, "", reasoningEffort, syncTTFTNS, accountLabel, sessionKey)
		invalidateAccountCredits(req.AuthID, authUID)
		resetAccountFailover(req.AuthID)
		// 慢速打点：真实成功才记样本，失败换号不计（错误耗时不是首字延迟）。
		noteSlowObservation(req.AuthID, upstreamModel, syncTTFTNS)
		noteRotationUsage(req.AuthID)
		return okEnvelope(streamResponse{Headers: headers, Chunks: chunks})
	}

	ctx, cancel := context.WithCancel(context.Background())
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointChatFor(sa), bytes.NewReader(body))
	if err != nil {
		cancel()
		streamEmitError(req.StreamID, err.Error())
		streamClose(req.StreamID)
		return okEnvelope(streamResponse{Headers: headers})
	}
	backendHeaders(httpReq, sa)
	go pumpUpstreamStream(httpReq, cancel, req.StreamID, sseFramed, req.Model, upstreamModel, authUID, started, req.AuthID, reasoningEffort, accountLabel, sessionKey)
	return okEnvelope(streamResponse{Headers: headers})
}

func writeResponse(resp *C.cliproxy_buffer, data []byte) {
	if resp == nil || len(data) == 0 {
		return
	}
	resp.ptr = C.CBytes(data)
	resp.len = C.size_t(len(data))
}

func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

func errorEnvelope(code, msg string) []byte {
	b, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: msg}})
	return b
}

func mustMarshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func labelForAuth(sa *storedAuth) string {
	if sa == nil {
		return ""
	}
	if sa.Account.Nickname != "" {
		return sa.Account.Nickname
	}
	if sa.Account.UID != "" {
		return sa.Account.UID
	}
	return "workbuddy-ai"
}
