package main

// 本文件承载与宿主桥无关的纯 Go 定义：插件常量、RPC 方法分派、信封结构与其序列化。
// 它不含 `import "C"`，因此 CGO_ENABLED=0 时依然参与编译；cgo 专用的东西
// （hostCall、writeResponse、cliproxy_plugin_* 导出）保留在 main.go，
// 由 host_nocgo.go 在无 C 工具链时补齐。

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	providerName  = "traework-provider"
	authFileName  = "traework.json"
	pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/TraeWork.png"

	// checkinRefreshInterval bounds how often the dashboard lazily refreshes
	// credits for accounts without a cached snapshot.
	checkinRefreshInterval = 5 * time.Minute
)

// -----------------------------------------------------------------------------
// Method dispatch
// -----------------------------------------------------------------------------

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
		// Trae has no plugin-driven OAuth; see login.go for why we must
		// return a valid state (empty state trips the host's
		// "invalid oauth state" guard) plus a data: guide page.
		return handleStartLogin(request)
	case pluginabi.MethodAuthLoginPoll:
		return handlePollLogin(request)
	case pluginabi.MethodAuthRefresh:
		// Token refresh is a P1 follow-up (ExchangeToken currently 404s for
		// fresh tokens); treat as no-op success.
		return okEnvelope(map[string]any{"ok": true, "refreshed": false})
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

// toAuthDataOpts builds AuthData for a parsed traework credential.
func toAuthDataOpts(a *traeAuth, disabled bool) pluginapi.AuthData {
	storage, _ := json.Marshal(a)
	id := providerName
	fileName := authFileName
	if a != nil {
		if uid := sanitizeUIDForFileName(a.UserID); uid != "" {
			id = uid
			fileName = "traework-" + uid + ".json"
		}
	}
	label := a.Nickname
	if label == "" {
		label = a.UserID
	}
	if label == "" {
		label = providerName
	}
	meta := map[string]any{
		"type":     providerName,
		"provider": providerName,
		"logo":     pluginLogoURL,
		"disabled": disabled,
	}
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

// -----------------------------------------------------------------------------
// Auth parse (paste credential from storage.json)
// -----------------------------------------------------------------------------

func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	// Ownership check (CPA native contract): only claim files whose declared
	// type matches us — or whose filename carries our prefix.
	var probeType struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(req.RawJSON, &probeType)
	declared := strings.ToLower(strings.TrimSpace(probeType.Type))
	if declared != "" && declared != providerName {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	if declared == "" {
		routed := strings.EqualFold(strings.TrimSpace(req.Provider), providerName)
		prefixed := strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.FileName)), providerName+"-")
		if !routed && !prefixed {
			return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
		}
	}
	a, err := parseTraeAuth(req.RawJSON)
	if err != nil {
		// Not a traework credential; let the host try other providers.
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	// CRITICAL: echo back the host-provided FileName AND leave ID empty so
	// CPA derives ID from the file path (prevents duplicate auth records).
	ad := toAuthDataOpts(a, parseDisabledFromAuthJSON(req.RawJSON))
	ad.ID = ""
	if fn := strings.TrimSpace(req.FileName); fn != "" {
		ad.FileName = fn
	}
	// 盘上本机制的顶层键必须随这次回传一起交回宿主：宿主吸收文件后，会用我们
	// 给出的 StorageJSON + Metadata 反向重建物理文档，不回传就抹掉标记。
	carryFailoverKeysIntoMetadata(ad.Metadata, req.RawJSON)
	return okEnvelope(pluginapi.AuthParseResponse{
		Handled: true,
		Auth:    ad,
	})
}

// -----------------------------------------------------------------------------
// Shared HTTP clients
// -----------------------------------------------------------------------------

var (
	httpClientOnce sync.Once
	sharedClient   *http.Client

	// streamHTTPClientOnce / streamClient 是流式直连专用客户端（无整体超时），
	// 与 sharedClient（120s 整体超时）分离：桥降级直连长推理时不被整体超时掐断。
	//
	// streamHTTPClientMu 串行化「构造」与「重建」：单次尝试预算
	// （host_bridge_open_timeout_seconds）是 transport 上的静态字段，配置热更新后
	// 必须重建客户端才能生效。sync.Once 不能在并发 Do 中被重置，所以两者共用
	// 同一把锁，保证重置时没有 goroutine 正停在 Do 里。
	streamHTTPClientOnce sync.Once
	streamClient         *http.Client
	streamHTTPClientMu   sync.Mutex
)

// -----------------------------------------------------------------------------
// Registration payload types
// -----------------------------------------------------------------------------

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type streamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

type registrationCapability struct {
	ModelProvider         bool                          `json:"model_provider"`
	AuthProvider          bool                          `json:"auth_provider"`
	FrontendAuthProvider  bool                          `json:"frontend_auth_provider"`
	Executor              bool                          `json:"executor"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                      `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                      `json:"executor_output_formats,omitempty"`
	Scheduler             bool                          `json:"scheduler"`
	ManagementAPI         bool                          `json:"management_api"`
	UsagePlugin           bool                          `json:"usage_plugin"`
}

// -----------------------------------------------------------------------------
// Registration payloads
// -----------------------------------------------------------------------------

// version is injected at build time via -ldflags "-X main.version=...".
var version = "1.0.11"

func wbRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             providerName,
			Version:          version,
			Author:           "luode (based on qoderwork-provider by Sliverkiss)",
			GitHubRepository: "https://github.com/luode0320/cpa-workbuddy-plugin",
			Logo:             pluginLogoURL,
			ConfigFields: []pluginapi.ConfigField{
				{Name: "api_host", Type: pluginapi.ConfigFieldTypeString, Description: "上游 llm_utils_chat 服务地址（默认 https://trae-api-cn.mchost.guru）。"},
				{Name: "app_id", Type: pluginapi.ConfigFieldTypeString, Description: "x-app-id 请求头取值（默认共享的 Trae 客户端 ID）。"},
				{Name: "scheduler_mode", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{schedulerModeSession, schedulerModeCredits, schedulerModeOff}, Description: "多账号选择策略：session（按会话轮询，同一会话 1 小时内固定同一账号；默认）／credits（插件按面板活跃账号选择健康账号）／off（交给内置逻辑）。"},
				{Name: "checkin_auto", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用自动签到（每4小时一次，本地时间 00:00/04:00/08:00/12:00/16:00/20:00，默认开启）。"},
				{Name: "models", Type: pluginapi.ConfigFieldTypeArray, Description: "可选模型列表。每个条目可为模型 id 字符串或 {id, name, ...} 对象；未配置时使用内置默认列表。"},
				{Name: "retry_on_4xx", Type: pluginapi.ConfigFieldTypeString, Description: "账号级 4xx 时每次请求的换号重试预算（0-10，默认 10）。"},
				{Name: "failover_disable_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "失败写盘禁用总开关（默认 false = 关闭）。关闭时上游失败只写内存阶梯冷却：账号在冷却窗口内让位，到期自动恢复，不会写 disabled、不会退出路由；历史遗留的失败禁用会在启动后自动解除。填 true 恢复「连续失败达门限写盘禁用 + 10 分钟探活恢复」的旧行为。"},
				{Name: "failover_disable_min_count", Type: pluginapi.ConfigFieldTypeInteger, Description: "写盘禁用的连续失败门限，默认 3（仅在 failover_disable_enabled: true 时生效）：同一账号连续失败达到该次数才写盘禁用。前两次失败只走内存冷却（数分钟内自愈）。填 1 恢复「首次失败即禁用」的旧行为；拥堵类失败（6004 模型级限流 / 6021 渠道满载）不受此项影响，永不禁用。"},
				{Name: "management_key", Type: pluginapi.ConfigFieldTypeString, Description: "可选：管理类接口的 Bearer 密钥（纵深防御；留空则信任宿主中间件）。"},
				{Name: "usage_report_url", Type: pluginapi.ConfigFieldTypeString, Description: "可选：CPAMP 用量上报地址（NDJSON）。"},
				{Name: "usage_report_key", Type: pluginapi.ConfigFieldTypeString, Description: "可选：用量上报使用的 CPAMP 管理密钥。"},
				{Name: "cpa_management_url", Type: pluginapi.ConfigFieldTypeString, Description: "可选：CPA 宿主管理 API 地址，默认 http://127.0.0.1:8317。仅当宿主管理端口非默认时才需要填。"},
				{Name: "cpa_management_key", Type: pluginapi.ConfigFieldTypeString, Description: "可选：CPA 宿主管理密钥。填写后，失败禁用／低额禁用／额度耗尽禁用会改为调用宿主 auth-files/status 接口写入路由真相源。留空则沿用旧的直写物理文件路径。也可用环境变量 WB_CPA_MANAGEMENT_KEY。"},
				{Name: "usage_feed_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "将每次请求的 token 用量追加写入共享 NDJSON 数据流，供 token-usage-tracker 插件消费（默认开启）。"},
				{Name: "usage_feed_path", Type: pluginapi.ConfigFieldTypeString, Description: "可选：共享用量数据流路径（默认 <CLIProxyAPI 根目录>/data/token-usage-feed.ndjson）。必须与 token-usage-tracker 的 usage_feed_path 保持一致。"},
				{Name: "token_keepalive", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用 token 保号刷新（默认开启）：每小时一个续期检查点，距上次成功续期满 keepalive_interval_hours（默认 8 小时，实际刷新间隔稳定在 7~8 小时）或 access token 临近过期（24 小时内）时通过 ExchangeToken 自动续期；刷新令牌失效的账号仅记录过期备注不停用（停用需面板手动操作），路由层靠失败冷却自动避开。"},
			{Name: "keepalive_interval_hours", Type: pluginapi.ConfigFieldTypeInteger, Description: "主动续期的承诺间隔（小时，默认 8）：距上次成功续期满这个时长即续期一次，不等令牌临近过期。实际刷新间隔 = 该值减去 1 小时（判定每小时一次），所以填 8 时实际间隔稳定在 7~8 小时。填 0 使用缺省值；超过 8 会被夹到 8（每 8 小时至少主动续一次是红线，配置不能突破）；调小更激进（刷得更早、上游调用更多）。"},
				{Name: "lifecycle_auto", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用积分生命周期巡检（默认关闭）：账号积分耗尽（remain<=0）自动停用并标记 exhausted_disable；每 4 小时签到刷新积分，恢复>0 自动重新启用；手动停用（manual_disable）永不自动覆盖。"},
				{Name: "auth_flag_guard", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用禁用标记守护（默认开启）：每 5 分钟核对已停用账号的物理文件，若宿主自动刷新重建时抹掉了 disabled 标记则自动写回，防止停用账号悄悄回到路由池。"},
				{Name: "device_model", Type: pluginapi.ConfigFieldTypeString, Description: "设备指纹-机型（x-device-brand）。一般无需修改；仅在账号频繁触发设备风控时才考虑调整。"},
				{Name: "os_version", Type: pluginapi.ConfigFieldTypeString, Description: "设备指纹-系统版本（x-os-version）。一般无需修改。"},
				{Name: "os_name", Type: pluginapi.ConfigFieldTypeString, Description: "设备指纹-系统类型（x-device-type）。一般无需修改。"},
				{Name: "ide_version", Type: pluginapi.ConfigFieldTypeString, Description: "客户端版本（x-ide-version）。一般无需修改；留空时自动读取已安装版本。"},
				{Name: "ide_version_code", Type: pluginapi.ConfigFieldTypeString, Description: "客户端版本号（YYYYMMDD 形态）。一般无需修改；留空时自动生成当日值。"},
				{Name: "min_routable_credits", Type: pluginapi.ConfigFieldTypeInteger, Description: "保活线（默认 20 点）：剩余积分低于该值但高于禁用线的账号打「保活」标，仍可路由但排在正常号之后。填 0 关闭保活降级。"},
				{Name: "credit_abundance_high", Type: pluginapi.ConfigFieldTypeInteger, Description: "积分充裕档下限（默认 70）：session 模式新会话优先分配给剩余积分高于该值的账号。Trae 是日额度模型（每号每天签到约 100），默认按日额度的 70% 取值；按累计额度取大值会导致全池同档、分档失效。"},
				{Name: "credit_abundance_medium", Type: pluginapi.ConfigFieldTypeInteger, Description: "积分中等档下限（默认 30）：剩余介于该值与充裕档下限之间时，仅在充裕档账号全部满载后承接新会话；低于该值退化为溢出档，最后才被选中。"},
				{Name: "low_credit_disable_below", Type: pluginapi.ConfigFieldTypeInteger, Description: "积分硬禁用线（默认 10 点）：刷新积分时发现剩余低于该值就写盘停用该账号，积分回升到线上后由下一轮刷新自动解禁。填 0 关闭新增禁用（已禁的号仍会自动解禁）。注意：禁用线高于保活线（min_routable_credits，默认 20）时保活档不再出现——低于禁用线的号直接停用，而不是降级排序；若想保留「禁用线以上、保活线以下」的降级区间，请把禁用线调到保活线之下。"},
				{Name: "stream_direct_forced", Type: pluginapi.ConfigFieldTypeBoolean, Description: "强制流式请求走插件直连，跳过宿主 host.http.do_stream 桥（默认 false）。仅用于对照实验：生产默认走宿主桥，插件连接池配置对它无效。"},
				{Name: "host_bridge_open_timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "open 单次尝试预算（秒，默认 6）。上游自身处理只要 1~1.6s，但响应头会随机被链路压住 20~110s，且卡住是连接级的——换新连接重发几乎立刻恢复（同 body 对照：单次干等 p90/max=80.7s；6~8s 预算+重发 p90/max=11.7s）。因此本项决定「多久判定这条连接废了」，总耗时上界≈预算×stream_open_max_attempts。填 0 或缺省保持当前值。"},
				{Name: "stream_open_max_attempts", Type: pluginapi.ConfigFieldTypeInteger, Description: "open 重试环的最大尝试次数（默认 3）。第 1 次走宿主桥（保留 request-log），第 2..N 次走插件直连（可被真正中断）；上游已给出 4xx/5xx 结论时不重试。最坏总耗时≈单次预算×本项（默认 6s×3=18s）。填 0 或缺省保持当前值。"},
				{Name: "context_char_budget", Type: pluginapi.ConfigFieldTypeInteger, Description: "请求上下文字符预算（默认 0 = 关闭裁剪，全量透传）：填正数才启用——超预算时裁掉最旧的历史，永远保留 system、首轮与最近 20 条；被裁的 tool 调用会成对清理。取值受「请求体大小决定首字卡顿暴露面」约束（实测 >10s 占比：128KB 0/9、512KB 1/9、810KB 4/9），建议 290000（约 512KB 请求体）；1177600 约 512k token / 2042KB，已远超实测最高档。填 0 恢复全量透传。"},
				{Name: "rotation_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用连续使用轮换（默认开启）：单个账号连续承流达到 rotation_serve_minutes 后主动让位，进入 rotation_cooldown_minutes 冷却，后续请求改由其它账号承接。已在会话粘性绑定中的会话同样生效；关闭填 false。"},
				{Name: "rotation_serve_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "单账号连续承流多少分钟后让位（默认 60）。仅在 rotation_enabled 开启时生效；填 0 等同关闭轮换。"},
				{Name: "rotation_cooldown_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "轮换让位后停留在冷却的时长（默认 60）。仅在 rotation_enabled 开启时生效；填 0 等同关闭轮换。"},
				{Name: "rotation_idle_reset_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "连续使用的中断阈值（默认 10）：账号距上次使用超过该时长即视为新一轮，重新计时，避免零散流量被误判为持续负载。"},
				{Name: "slow_account_enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "启用慢速账号冷却（默认开启）：某账号在某个模型上的首字延迟中位数显著高于同池同模型水平时，在该模型上进入冷却并让出流量。慢是性能问题不是故障，只走内存冷却，到期自动恢复，不写盘禁用。"},
				{Name: "slow_ttft_ratio_x10", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速判定倍数阈值 ×10（默认 25 即 2.5 倍）：账号首字延迟中位数达到同模型全池基准的该倍数即判慢。必须大于 10。"},
				{Name: "slow_window_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "首字延迟样本统计窗口（默认 15 分钟）：只统计窗口内的成功请求样本。"},
				{Name: "slow_min_samples", Type: pluginapi.ConfigFieldTypeInteger, Description: "参与慢速判定所需的最小样本数（默认 5）：样本不足时不判定，避免单条毛刺误伤。"},
				{Name: "slow_cooldown_minutes", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速冷却时长（默认 10 分钟）：到期自动恢复，无需探活。"},
				{Name: "slow_min_ttft_ms", Type: pluginapi.ConfigFieldTypeInteger, Description: "慢速判定的绝对下限毫秒（默认 3000）：低于该值一律不判慢，避免全池都快时相对放大误伤；填 0 表示不设下限。"},
				{Name: "slow_min_pool_size", Type: pluginapi.ConfigFieldTypeInteger, Description: "账号池准入下限（默认 10）：账号总数（启用 + 停用）须严格大于该值才触发慢速判定。池子太小时下四分位基线退化，两个账号里任一次抖动就会让其中一个被判慢、互相顶替。"},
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

// -----------------------------------------------------------------------------
// Envelopes
// -----------------------------------------------------------------------------

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// HTTPStatus 供宿主 statusCodeFromError 识别失败类别；缺该字段时恒得 0，
	// 宿主会把任何失败都当成可重试，从而逐个凭据轮转。
	HTTPStatus int `json:"http_status,omitempty"`
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

func errorEnvelope(code, message string) []byte {
	status := envelopeHTTPStatusForError(message)
	envelopeMessage := message
	if isTraeAccessRejected(0, message) {
		envelopeMessage = traeRequestScopedErrorBody(message)
	}
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{
		Code:       code,
		Message:    envelopeMessage,
		HTTPStatus: status,
	}})
	return raw
}

// traeRequestScopedErrorBody 将 U002 访问拒绝包装成宿主可识别的请求级错误 JSON。
// 宿主的非流式路径优先读取 http_status；流式路径只拿到纯文本 error，
// 需要 error.code 命中 invalid_request_error 才会停止账号/模型冷却与凭据轮转。
// [参数] message：已脱敏的失败文本。
// [返回] 标准 OpenAI 请求级错误 JSON；序列化失败时原样返回 message。
// 最近修改时间：2026-12-29；改动原因：新增，防止 U002 403 触发宿主 30 分钟冷却。
func traeRequestScopedErrorBody(message string) string {
	raw, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    "invalid_request_error",
			"type":    "invalid_request_error",
			"message": message,
		},
	})
	if err != nil {
		return message
	}
	return string(raw)
}

// envelopeHTTPStatusForError 决定失败信封对外携带的 HTTP 状态码。
//
// 宿主 statusCodeFromError 只认 StatusCode() int 数字接口，纯文本错误恒得 0，
// isRequestInvalidError 判否后逐个凭据重试。请求级与模型级失败据此带上 400，
// 让宿主按请求级故障处理，不再换凭据。
// [参数] message：失败信封的错误文本。
// [返回] 请求级/模型级失败返回 400；其余返回 0，保持既有行为。
// 最近修改时间：2026-11-08 21:00:00；改动原因：新增，堵住单请求扇出整池。
func envelopeHTTPStatusForError(message string) int {
	if isTraeAccessRejected(0, message) {
		return httpStatusBadRequest
	}
	if isRequestShapeErrorBody(message) || isModelLevelFailure(message) {
		return httpStatusBadRequest
	}
	// 插件自身的换号预算耗尽是终局信号：本插件已把所有候选账号试过一遍，
	// 宿主再换一轮凭据只会把同一个失败在整池重放（生产实测单请求换遍 8 个账号）。
	if isAccountPoolExhausted(message) {
		return httpStatusBadRequest
	}
	// 内容审核拦截是请求级终局：同一段对话换号重试必然重演，
	// 必须让客户端拿到明确错误而不是看似成功的截断响应。
	if isContentModerationFailure(message) {
		return httpStatusBadRequest
	}
	return 0
}
