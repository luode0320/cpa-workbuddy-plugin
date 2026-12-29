// upstream.go implements the Trae SOLO llm_utils_chat call with account-level
// failover. The request format is ported from the verified gateway prototype
// (trae-gateway-go/internal/gateway/upstream.go, itself a port of
// trae-solo-local-api/src/trae-client.js llmUtilsChat), and failure
// classification follows workbuddy-provider (accountFailover.go).
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const (
	llmUtilsChatPath = "/api/agent/v3/llm_utils_chat"
	// soloWorkLite is the SOLO-aligned queue pool used by real Trae traffic.
	soloWorkLite = "solo_work_lite"
	inlineChat   = "inline_chat"
	maxBodyBytes = 4 << 20 // 4 MiB non-streamed body cap
	// streamDefaultMaxTokens 是流式请求缺省 max_tokens。客户端不传时上游
	// Trae 会给极小上限，导致 solo 长任务（如 qwen3.8-max 分析项目）刚开口
	// 就 done，故必须由插件补一个缺省值。
	// 2026-11-07 按社区共识改造后，该常量只作用于「客户端未传」的场景；
	// 客户端显式传值一律原样透传，不再经过任何自适应计算或地板抬升。
	streamDefaultMaxTokens int64 = 128000
)

// UpstreamError carries the upstream HTTP status and truncated body so the
// executor can render a client-appropriate error.
type UpstreamError struct {
	Status int
	Body   string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream HTTP %d: %s", e.Status, e.Body)
}

// buildTraeAuthHeaders builds the request headers for one account. The set
// mirrors trae-solo-local-api buildCommonHeaders/buildStreamHeaders: token,
// device identity, app id, tracing, IDE version metadata.
func buildTraeAuthHeaders(a *traeAuth) http.Header {
	cfg := loadedConfig()
	h := http.Header{}
	token := ""
	if a != nil {
		token = a.Token
	}
	traceID := randomHex(16) // 32 hex chars
	requestID := randomUUID()
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	// CRITICAL: the upstream WAF rate-limits clients whose User-Agent is not a
	// recognized client (Go-http-client/1.1 or empty -> HTTP 200 with
	// event:error code 4011 "exceeded the rate limit"). Verified A/B: only
	// UA "node" passes. Keep the reference UA unless the upstream relaxes it.
	h.Set("User-Agent", "node")
	h.Set("Authorization", "Cloud-IDE-JWT "+token)
	h.Set("X-Cloudide-Token", token)
	h.Set("x-app-id", cfg.AppID)
	h.Set("x-app-version", "default")
	h.Set("x-ide-version", ideVersion())
	h.Set("x-ide-version-code", ideVersionCode())
	h.Set("x-app-version-code", ideVersionCode())
	h.Set("x-custom-trace-id", traceID)
	h.Set("x-flow-traceparent", "04-"+traceID+"-"+randomHex(8)+"-01")
	h.Set("x-device-brand", cfg.DeviceModel)
	h.Set("x-device-cpu", "Intel")
	if a != nil && a.DeviceID != "" {
		h.Set("x-device-id", a.DeviceID)
	}
	if a != nil && a.MachineID != "" {
		h.Set("x-machine-id", a.MachineID)
	}
	h.Set("x-os-version", cfg.OSVersion)
	h.Set("x-device-type", cfg.OSName)
	h.Set("x-ide-version-type", "stable")
	h.Set("request-traffic-type", "prod")
	if a != nil && a.UserID != "" {
		h.Set("x-uid", a.UserID)
	}
	h.Set("X-Request-ID", requestID)
	h.Set("X-Trae-Request-ID", requestID)
	return h
}

// ideVersionCode returns the configured code or today's YYYYMMDD (the SOLO
// client convention, e.g. 20260827).
// ideVersionCode 返回 x-app-version-code / x-ide-version-code 的取值。
//
// 上游按该数值做灰度：实测 20260401 只回 42 条目录、>=20260901 才回完整目录，
// 且取值必须是纯整数（带点的版本号会被 400 bad request 拒绝）。因此缺省值固定为
// 与 ideVersion 1.107.1 对齐的 20260901，而不是随当天日期漂移——日期值会与
// 版本号不自洽，可能被判定为非真机客户端。
func ideVersionCode() string {
	cfg := loadedConfig()
	if cfg.IDEVersionCode != "" {
		return cfg.IDEVersionCode
	}
	return "20260901"
}

// ideVersion returns the configured IDE version, or the version auto-detected
// from the installed client's manifest.json (config override wins).
func ideVersion() string {
	cfg := loadedConfig()
	if cfg.IDEVersion != "" {
		return cfg.IDEVersion
	}
	if v := DetectIDEVersion(); v != "" {
		return v
	}
	return "1.107.1" // 与 ideVersionCode 的 20260901 对齐，见开源实测：版本码决定灰度档位
}

// buildTraePayload converts a normalized chat request into the Trae
// llm_utils_chat body. Key rule (verified): when config_name is set, do NOT
// add agent_type/device_id/ide_version — the server returns 4023 "model is
// unknown". tools/toolChoice 是已按上游 schema 规整的形态（见
// traeToolsFromOpenAI / normalizeTraeToolChoice）；toolChoice 为 "none" 时调用方
// 已删除 tools 并置空串，本函数不再兜底。
func buildTraePayload(messages []map[string]any, model string, stream bool, maxTokens int, temperature, topP *float64, tools []map[string]any, toolChoice string) map[string]any {
	fn, configName := resolveModelOptions(model)
	payload := map[string]any{
		"messages": messages,
		"function": fn,
		"stream":   stream,
	}
	if configName != "" {
		payload["config_name"] = configName
		payload["model"] = configName
	}
	if len(tools) > 0 {
		payload["tools"] = tools
	}
	if toolChoice != "" {
		payload["tool_choice"] = toolChoice
	}
	// 客户端显式传入时原样透传；流式未传时补 trae 缺省值；非流式未传
	// 保持不设该字段（沿用既有语义）。
	// 2026-11-07 按社区共识改造：删除 computeAdaptiveMaxTokens（推理模式放宽、
	// 统一上限截断、最低地板抬升），显式值不再被任何逻辑改写。
	// 历史教训：旧实现无条件 applyMaxTokensFloor，把显式小值抬回 32768——
	// 非流式 max_tokens=2000 实测透传 32768、生成 11203 tokens、耗时 72 秒。
	if maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	} else if stream {
		payload["max_tokens"] = int(streamDefaultMaxTokens)
	}
	if temperature != nil {
		payload["temperature"] = *temperature
	}
	if topP != nil {
		payload["top_p"] = *topP
	}
	return payload
}

// traeToolsFromOpenAI 把 OpenAI tools 定义转成 Trae llm_utils_chat 可接受形态。
// 取证事实（2026-09-03 直连）：上游 FunctionDefinition.parameters 是 string
// 强类型——客户端 SDK 常发 object，直接上行会 400 "cannot unmarshal object
// into Go struct field FunctionDefinition.tools.function.parameters of type
// string"，必须序列化为 JSON 字符串。非 function 类型与畸形条目直接剔除。
// [参数] tools: 客户端请求中的 OpenAI tools 数组。
// [返回] 规整后的工具定义数组（parameters 恒为字符串）。
// 最近修改时间：2026-09-03；改动原因：P0-②——tools 上行 schema 适配。
func traeToolsFromOpenAI(tools []map[string]any) []map[string]any {
	if len(tools) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		typ, _ := t["type"].(string)
		if !strings.EqualFold(strings.TrimSpace(typ), "function") {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := fn["name"].(string)
		if strings.TrimSpace(name) == "" {
			continue
		}
		// 深拷贝一层，避免改写调用方持有的 map。
		f := map[string]any{}
		for k, v := range fn {
			f[k] = v
		}
		switch p := f["parameters"].(type) {
		case string:
			// 已是字符串，原样保留。
		case map[string]any:
			raw, err := json.Marshal(p)
			if err != nil {
				continue
			}
			f["parameters"] = string(raw)
		default:
			// nil 或畸形 parameters：补空 object schema，避免上游反序列化失败。
			f["parameters"] = `{"type":"object","properties":{}}`
		}
		out = append(out, map[string]any{"type": "function", "function": f})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeTraeToolChoice 把 OpenAI tool_choice（string 或 object）转成上游
// 接受的字符串形态。取证：上游 tool_choice 强类型 string，object 直发会被
// 反序列化拒绝。语义对齐 workbuddy normalizeToolsInPlace：
//   - "auto"/"required" → 原样字符串；
//   - {"type":"function","function":{"name":...}} → 函数名；缺名回落 "auto"；
//   - "none"（字符串或对象）→ 返回 suppress=true，调用方必须删除 tools
//     （上游实测：tool_choice:none 带非空 tools 时仍会输出 tool_calls）；
//   - 其它未知形态 → 返回 suppress=true（删除该字段最安全）。
//
// [参数] tc: 客户端请求的 tool_choice 原始值（可为 nil）。
// [返回] choice: 规范化后的字符串（空串表示不设置）；suppress: 是否要求删除 tools。
// 最近修改时间：2026-09-03；改动原因：P0-①——tool_choice 上行 schema 适配。
func normalizeTraeToolChoice(tc any) (choice string, suppress bool) {
	switch v := tc.(type) {
	case nil:
		return "", false
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		switch s {
		case "none":
			return "", true
		case "auto", "required":
			return s, false
		default:
			// 函数名字符串形态（上游 tool_choice 支持函数名）。
			return strings.TrimSpace(v), false
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		switch strings.ToLower(strings.TrimSpace(typ)) {
		case "none":
			return "", true
		case "auto", "required":
			return strings.ToLower(strings.TrimSpace(typ)), false
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			name = strings.TrimSpace(name)
			if name == "" {
				return "auto", false
			}
			return name, false
		default:
			return "", true
		}
	default:
		// 数字/数组等畸形值：不设置并抑制 tools，避免上游反序列化失败。
		return "", true
	}
}

// resolveModelOptions 把客户端模型名映射到 SOLO 队列池与精确 config_name。
// 未知名称仍按 config_name 透传，空值或 auto 使用通用 inline_chat 池；
// 部分客户端短 ID 保持稳定，由别名表映射到 Trae 提供的品牌化 config_name。
//
// [参数] model: 客户端传入的模型 ID。
// [返回] Trae 功能池与上游精确 config_name。
// 最近修改时间：2026-08-30 02:55:11；改动原因：兼容 Seed 短 ID，同时保持精确模型 ID 和 auto 的既有语义。
func resolveModelOptions(model string) (fn, configName string) {
	if model == "" || model == "auto" {
		return inlineChat, ""
	}
	if upstream, ok := traeConfigNameAliases[model]; ok {
		model = upstream
	}
	// 模型目录合并时记录了每个模型的上架通道（chat_v3 / solo_agent）。
	// 聊天必须走同一通道，拿未上架通道的模型去问会回 4001。
	// 查表用小写键，回填必须用目录登记的原值：客户端可能按品牌大小写传
	// （MiniMax-M3.1-Flash），上游只认 config_name 的原始写法。
	if value, ok := traeModelFunctions.Load(strings.ToLower(model)); ok {
		if recorded, _ := value.(string); recorded != "" {
			return recorded, canonicalTraeConfigName(model)
		}
	}
	return soloWorkLite, canonicalTraeConfigName(model)
}

// canonicalTraeConfigName 把客户端模型名还原成目录登记的精确 config_name。
//
// 模型目录对外同时暴露 config_name（ID）与品牌展示名（Name），客户端可能用
// 任一形态请求；上游只认 config_name 的原始大小写，其它写法一律回
// "the param is invalid"。
// [参数] model：客户端传入的模型名（可能大小写不一致）。
// [返回] 目录中登记的精确 config_name；目录未收录时原样返回。
// 最近修改时间：2026-11-08 19:10:00；改动原因：新增，堵住大小写不一致导致的全池轮询。
func canonicalTraeConfigName(model string) string {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return model
	}
	if v, ok := traeCanonicalModelNames.Load(key); ok {
		if name, _ := v.(string); name != "" {
			return name
		}
	}
	return model
}

// traeConfigNameAliases 把稳定的客户端短 ID 映射到 get_detail_param 返回的精确 config_name。
// Seed 短 ID 若直接发往上游，会被 SSE 业务错误 4001 以参数无效拒绝。
var traeConfigNameAliases = map[string]string{
	"seed-evolving":  "Doubao-Seed-Evolving",
	"seed-2.1-pro":   "Doubao-Seed-2.1-Pro",
	"seed-2.1-turbo": "Doubao-Seed-2.1-Turbo",
}

// apiHostFor resolves the upstream llm_utils_chat host. credential.Host is
// deliberately ignored — it is an auth-domain host with no /api/agent/v3/*
// routes (verified 404 TLB in the prototype). The config default is
// defaultChatAPIHost (trae-api-cn.mchost.guru); do NOT point it at
// api.trae.cn — that host only serves check-in/points routes and 404s
// (TLB) on llm_utils_chat.
func apiHostFor(a *traeAuth) string {
	_ = a
	return strings.TrimRight(loadedConfig().APIHost, "/")
}

// modelKeyFromPayload 从已构造的上游负载中取归一化模型键，供账号×模型级记账使用。
//
// payload 由 buildTraePayload 生成：有精确 config_name 时同时写入 config_name 与
// model；auto 或空模型时两者都缺省，此时返回空串退化为账号级记账。
//
// [参数] payload：即将发往上游的请求体。
// [返回] 归一化后的上游模型名；无模型维度时为空串。
// 最近修改时间：2026-10-19 01:20:00；改动原因：新增，供 callLLM 记账带模型维度。
func modelKeyFromPayload(payload map[string]any) string {
	if v, ok := payload["config_name"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := payload["model"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// callLLM 通过宿主普通 HTTP 桥执行需要完整响应体的 llm_utils_chat 请求。
// [参数] a: Trae 账号；payload: 上游请求体；authID: 故障核算使用的账号标识。
// [返回] hostHTTPResponse: 完整缓冲响应；error: 请求构造、传输或 HTTP 状态错误。
// 最近修改时间：2026-12-22；改动原因：改走 raw_chat 新端点，保留模型维度记账。
func callLLM(a *traeAuth, payload map[string]any, authID string) (*hostHTTPResponse, error) {
	// 1. 进跑道即记一笔在跑请求，函数返回时归还。非流式请求的槽位占用时长
	// 就等于这次调用的时长，所以用 defer 与函数生命周期严格对齐。
	releaseLoad := accountLoadAcquire(authID)
	defer releaseLoad()

	// 2. 精确模型名走 agent-v3 主通道，不需要 raw_chat 的 __dev 目录映射；
	//    无 config_name 时才按节流回源一次，由 buildTraeRequestSpec 决定旧端点兜底。
	if payloadStringField(payload, "config_name") == "" {
		ensureTraeRawModelName(a, payload)
	}
	spec, err := buildTraeRequestSpec(a, payload, apiHostFor(a))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, spec.URL, bytes.NewReader(spec.Body))
	if err != nil {
		return nil, err
	}
	req.Header = spec.Headers
	modelKey := modelKeyFromPayload(payload)
	resp, err := hostHTTPDo(req)
	if err != nil {
		// Transport error counts as an account-level failure (status 0).
		noteAccountFailureForModel(authID, modelKey, 0, err.Error())
		return nil, fmt.Errorf("llm_utils_chat transport: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body := truncateRedacted(string(resp.Body), 300)
		noteAccountFailureForModel(authID, modelKey, resp.StatusCode, string(resp.Body))
		return nil, &UpstreamError{Status: resp.StatusCode, Body: body}
	}
	if spec.AgentV3 {
		// agent-v3 事件形态（thought/tool_call/turn_completion）需回译为下游
		// 消费者既有 SOLO 形态（output/token_usage/done/error）。
		resp.Body = translateTraeAgentV3Bytes(resp.Body, spec.KnownTools)
	}
	// HTTP 2xx 只代表传输成功，SSE 业务终止必须由调用方收到 done 后确认。
	return resp, nil
}

// callLLMStream 通过宿主流桥打开 llm_utils_chat，并保留响应体的实时读取能力。
// [参数] a: Trae 账号；payload: 上游请求体；authID: 故障核算使用的账号标识；hostCallbackID: CPA 异步执行的 callback 标识。
// [返回] hostHTTPStream: 实时响应流；statusCode: HTTP 状态码；error: 请求构造、传输或非 2xx 错误。
// 最近修改时间：2026-12-22；改动原因：改走 raw_chat 新端点，保留模型维度记账。
func callLLMStream(a *traeAuth, payload map[string]any, authID, hostCallbackID string) (*hostHTTPStream, int, error) {
	// 1. 复用同步路径的请求构造；精确模型名走 agent-v3，不需要 raw 目录回源。
	if payloadStringField(payload, "config_name") == "" {
		ensureTraeRawModelName(a, payload)
	}
	spec, err := buildTraeRequestSpec(a, payload, apiHostFor(a))
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequest(http.MethodPost, spec.URL, bytes.NewReader(spec.Body))
	if err != nil {
		return nil, 0, err
	}
	req.Header = spec.Headers
	modelKey := modelKeyFromPayload(payload)

	// 2. 打开前先记一笔在跑请求：上游的并行槽位从打开动作开始就被占用，
	// 记账点必须与它对齐，否则调度层看到的负载永远滞后一个请求。
	releaseLoad := accountLoadAcquire(authID)

	// 3. 非 2xx 响应读取有限正文后关闭流，沿用现有账号故障分类与脱敏错误结构。
	stream, statusCode, _, err := hostHTTPDoStream(req, hostCallbackID)
	if err != nil {
		releaseLoad()
		noteAccountFailureForModel(authID, modelKey, 0, err.Error())
		return nil, 0, fmt.Errorf("llm_utils_chat stream transport: %w", err)
	}
	if statusCode < 200 || statusCode >= 300 {
		defer stream.Close()
		defer releaseLoad()
		body, readErr := io.ReadAll(io.LimitReader(newHostStreamReader(stream), maxBodyBytes))
		if readErr != nil {
			noteAccountFailureForModel(authID, modelKey, statusCode, readErr.Error())
			return nil, statusCode, fmt.Errorf("read llm_utils_chat error body: %w", readErr)
		}
		noteAccountFailureForModel(authID, modelKey, statusCode, string(body))
		return nil, statusCode, &UpstreamError{Status: statusCode, Body: truncateRedacted(string(body), 300)}
	}
	if spec.AgentV3 {
		// 流式读取时把 agent-v3 SSE 实时回译为 SOLO SSE，下游 pump/collect 无需感知通道差异。
		knownTools := spec.KnownTools
		stream.sseTransform = func(r io.Reader) io.Reader {
			return newTraeAgentV3SSEReader(r, knownTools)
		}
	}
	// 成功打开的流把归还动作挂到 Close 上：计数覆盖整条流的读取期，
	// 与上游并行槽位的实际占用时长一致。
	stream.releaseAccountLoad = releaseLoad
	return stream, statusCode, nil
}

// ---------- SSE scanning (ported from the prototype) ----------

// sseEvent is one parsed SSE event (event name + data payload).
type sseEvent struct {
	Event string
	Data  string
}

// scanSSE 逐行扫描 SSE 流，并把 event 字段关联到后续 data 字段。
//
// [参数] r: 上游 SSE 字节流；fn: 每条 data 事件的处理函数；hasPayload: 报告当前是否已累积可交付业务事件的判定函数（可为 nil）。
// [返回] error: 事件处理失败、零内容空响应或无可交付内容时返回错误；已有可交付内容的上游断流按截断正常返回 nil。
// 最近修改时间：2026-08-31 15:20:00；改动原因：读错误型断流（RST/unexpected EOF）若已有可交付内容，应与干净 EOF 同款兜底收尾，不再中断并丢弃已生成内容。
var errTraeStreamDone = fmt.Errorf("trae: stream done")

// idleFlushFn 是 scanSSE 的空闲放行回调。
//
// 触发时机：一次 r.Read 返回 n>0 但当前批次没有产生任何 data 事件之后
// （即上游只送了心跳/注释/半个帧），以及一次成功的读之后仍未配对到 data 行时。
// 目的只有一个：让「闸门已持有缓冲、但上游长时间不发新事件」的场景有机会放行，
// 而不是把首字一直压到下一个事件到达。
type idleFlushFn func() error

// scanSSEWithIdle 在 scanSSE 基础上增加空闲回调：每完成一个读批次的解析后
// 调用一次 onIdle（可为 nil）。回调返回 errorTraeStreamDone 视为正常终止。
//
// [参数] r：上游 SSE 字节流；fn：每条 data 事件的处理函数；
//
//	hasPayload：报告当前是否已累积可交付业务事件（可为 nil）；
//	onIdle：读批次结束后的空闲回调（可为 nil）。
//
// [返回] 同 scanSSE。
// 最近修改时间：2026-11-11；改动原因：新增，堵住「上游空闲期间闸门无法放行」。
func scanSSEWithIdle(r io.Reader, fn func(ev sseEvent) error, hasPayload func() bool, onIdle idleFlushFn) error {
	return scanSSE(r, fn, hasPayload, onIdle)
}

// scanSSE 是事件扫描主体。onIdle 为可选参数：不传等价于历史行为（无空闲放行），
// 这样既有的 4 个调用点无需改动，新调用点按需传入回调。
func scanSSE(r io.Reader, fn func(ev sseEvent) error, hasPayload func() bool, idle ...idleFlushFn) error {
	var onIdle idleFlushFn
	if len(idle) > 0 {
		onIdle = idle[0]
	}
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 16*1024)
	event := ""
	for {
		// 1. 累积任意读取分片；EOF 前的残留字节按最后一条完整行处理，避免终止事件因缺少换行被丢弃。
		n, err := r.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err == io.EOF && len(buf) > 0 {
			buf = append(buf, '\n')
		}

		// 2. 逐行解析 event 与 data；只有 data 行才会触发回调，孤立 event 残片不会伪造业务事件。
		for {
			idx := bytes.IndexByte(buf, '\n')
			if idx < 0 {
				break
			}
			line := strings.TrimRight(string(buf[:idx]), "\r")
			buf = buf[idx+1:]
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			switch {
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(line[len("event:"):])
			case strings.HasPrefix(line, "data:"):
				data := strings.TrimSpace(line[len("data:"):])
				ev := sseEvent{Event: event, Data: data}
				if event == "" {
					ev.Event = "message"
				}
				if err := fn(ev); err != nil {
					if err == errTraeStreamDone {
						return nil
					}
					return err
				}
			default:
				// 注释、retry 和 id 行不参与当前业务事件转换。
			}
		}

		// 2.5 读批次结束后的空闲放行：上游可能只发了心跳/注释/半个帧，
		//     或干脆长时间不发新事件。此时本批次不会产生任何 data 回调，
		//     闸门的「持有超时」判据（原本只在 output 回调里算）就永远算不到，
		//     首字会被压到下一个事件到达。生产实测（2026-11-11）：
		//     minimax-m3.1-flash 出现过 gate_ms=19850 / ttft_ms=10001 的样本
		//     ——首字其实早已到达，客户端却多等了 19.8 秒。
		if onIdle != nil {
			if idleErr := onIdle(); idleErr != nil {
				if idleErr == errTraeStreamDone {
					return nil
				}
				return idleErr
			}
		}

		// 3. 完成当前读取批次后再处理终止或读取错误，确保 n > 0 与 EOF 同时返回时不会丢数据。
		if err == io.EOF {
			return nil
		}
		if err != nil {
			// 上游中途断流：读错误（RST / unexpected EOF / 桥接错误）时，只要已经收到可交付
			// 的业务内容，就按截断正常收尾——保留已生成内容，交由 classify 补 length 结束，
			// 而不是把内容连同错误一起丢弃导致 IDE 侧中断且无下文。零内容才让读错误致命。
			if hasPayload != nil && hasPayload() {
				return nil
			}
			return err
		}
	}
}

// normalizeOutput parses an "output" event's JSON into text / reasoning /
// tool_calls fragments. Both legacy ({response}) and 2026-05 formats
// ({type:text, content}) are handled (port of normalizeLlmUtilsChunk).
// tool_calls is only returned when it carries a real payload: the upstream
// pads most events with tool_calls:null (and occasionally []), which must not
// count as a tool-call signal.
func normalizeOutput(data string) (text, reasoning string, toolCalls json.RawMessage) {
	var chunk map[string]any
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return "", "", nil
	}
	if s, _ := chunk["response"].(string); s != "" {
		if !strings.HasPrefix(s, "Building prompt:") && !strings.HasPrefix(s, "Completed building prompt") {
			text += s
		}
	}
	if s, _ := chunk["content"].(string); s != "" {
		text += s
	}
	if s, _ := chunk["reasoning_content"].(string); s != "" {
		reasoning += s
	}
	if s, _ := chunk["reasoning"].(string); s != "" {
		reasoning += s
	}
	if tc, ok := chunk["tool_calls"]; ok && tc != nil {
		if raw, err := json.Marshal(tc); err == nil {
			s := string(raw)
			if s != "null" && s != "[]" {
				toolCalls = raw
			}
		}
	}
	return text, reasoning, toolCalls
}

// streamErrData 从 SSE event:error 负载中提取错误描述。
// [参数] data: event:error 的 data JSON 字符串。
// [返回] “code: message” 或单独 message；非错误形态返回空串。
// 最近修改时间：2026-12-22；改动原因：兼容数字型 code，保持 4011 等业务码可被分类。
func streamErrData(data string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		return ""
	}
	if msg, _ := m["message"].(string); msg != "" {
		switch code := m["code"].(type) {
		case string:
			if code != "" {
				return code + ": " + msg
			}
		case float64:
			return strconv.FormatFloat(code, 'f', -1, 64) + ": " + msg
		}
		return msg
	}
	return ""
}

// ---------- small helpers ----------

func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", 2*n)
	}
	return hex.EncodeToString(b)
}
