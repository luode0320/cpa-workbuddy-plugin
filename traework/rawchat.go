// rawchat.go 实现 Trae 新对话端点 /api/ide/v2/llm_raw_chat 的请求构造。
//
// 背景（2026-12-22 生产实证）：旧端点 /api/agent/v3/llm_utils_chat 对所有账号
// 返回 HTTP 200 + SSE event:error code 4011（限流文案），与版本码高低、UA、
// 设备号形态均无关；同账号同 token 改走 /api/ide/v2/llm_raw_chat，并携带目录
// model_detail_list 中的 __dev 模型名、config_source=1 与新版协议头即可恢复
// 正常 SSE 输出。上游参考实现见 dsh-our-free-model issues/1178。
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// llmRawChatPath 是 Trae 新对话端点路径。
	llmRawChatPath = "/api/ide/v2/llm_raw_chat"
	// traeRawIdeVersion 是 raw_chat v2 已验证的 IDE 协议版本。
	traeRawIdeVersion = "3.4.28"
	// traeRawIdeVersionCode 是 raw_chat v2 对应的 IDE 版本代码。
	traeRawIdeVersionCode = "20261130"
	// traeRawCatalogRefreshInterval 是 raw 模型名缺失时刷新目录的最小间隔。
	traeRawCatalogRefreshInterval = 30 * time.Second
)

// traeRawModelNames 记录 小写 config_name → 目录 model_detail_list 中的 __dev 模型名。
// 只在目录刷新时写入；未命中时由 ensureTraeRawModelName 节流回源补齐。
var traeRawModelNames sync.Map

// traeRawCatalogRefreshMu 串行化目录刷新，避免并发请求同时触发全量目录拉取。
var (
	traeRawCatalogRefreshMu   sync.Mutex
	traeRawCatalogLastRefresh time.Time
)

// traeRequestSpec 是一次上游请求的最终形态（地址、请求头、请求体）。
type traeRequestSpec struct {
	URL        string          // 完整上游 URL。
	Headers    http.Header     // 最终请求头。
	Body       []byte          // 已序列化的请求体。
	AgentV3    bool            // true 表示响应是 agent-v3 SSE，需要回译为 SOLO 风格 SSE。
	KnownTools map[string]bool // 客户端声明的工具名集合（不含 client_ 前缀），供工具名回译。
}

// rawDevModelName 从目录 model_detail_list 中提取 __dev 档位的 model_name。
// [参数] details：上游 model_detail_list 明细。
// [返回] 以 __dev 结尾的模型名；不存在时返回空串（不猜测 config_name+"__dev"）。
// 最近修改时间：2026-12-22；改动原因：新增，raw_chat 需使用目录声明的真实档位名。
func rawDevModelName(details []traeModelDetailItem) string {
	for _, item := range details {
		name := strings.TrimSpace(item.ModelName)
		if strings.HasSuffix(name, "__dev") {
			return name
		}
	}
	return ""
}

// traeRawModelForConfig 查询 config_name 对应的 raw_chat 模型名。
// [参数] configName：目录登记的精确 config_name。
// [返回] 已登记的 __dev 模型名；未登记时返回空串。
// 最近修改时间：2026-12-22；改动原因：新增，供请求构造决定是否走 raw_chat。
func traeRawModelForConfig(configName string) string {
	key := strings.ToLower(strings.TrimSpace(configName))
	if key == "" {
		return ""
	}
	value, ok := traeRawModelNames.Load(key)
	if !ok {
		return ""
	}
	name, _ := value.(string)
	return strings.TrimSpace(name)
}

// storeTraeRawModelName 登记 config_name → __dev 模型名映射。
// [参数] configName：目录登记的精确 config_name；rawModelName：__dev 模型名。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，目录合并时同步写入 raw 映射。
func storeTraeRawModelName(configName, rawModelName string) {
	key := strings.ToLower(strings.TrimSpace(configName))
	raw := strings.TrimSpace(rawModelName)
	if key == "" || raw == "" {
		return
	}
	traeRawModelNames.Store(key, raw)
}

// resetTraeRawModelNames 清空全局 raw 模型名映射，供测试隔离使用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，避免测试用例间全局状态污染。
func resetTraeRawModelNames() {
	traeRawModelNames.Range(func(key, _ any) bool {
		traeRawModelNames.Delete(key)
		return true
	})
}

// traeCatalogFunctionForConfig 查询目录记录的模型通道。
// [参数] configName：目录登记的精确 config_name。
// [返回] 该模型上架的 function；未记录时返回空串。
// 最近修改时间：2026-12-22；改动原因：新增，raw_chat 的通道头必须与目录声明一致。
func traeCatalogFunctionForConfig(configName string) string {
	key := strings.ToLower(strings.TrimSpace(configName))
	if key == "" {
		return ""
	}
	value, ok := traeModelFunctions.Load(key)
	if !ok {
		return ""
	}
	fn, _ := value.(string)
	return strings.TrimSpace(fn)
}

// isTraeChatDeviceID15 判定字符串是否为 15 位纯数字设备号。
// [参数] s：待判定字符串。
// [返回] 符合 /^\d{15}$/ 时返回 true。
// 最近修改时间：2026-12-22；改动原因：新增，对齐 raw_chat 对话端点设备号契约。
func isTraeChatDeviceID15(s string) bool {
	if len(s) != 15 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isTraeLowerHex64 判定字符串是否为 64 位小写十六进制机器码。
// [参数] s：待判定字符串。
// [返回] 符合 /^[0-9a-f]{64}$/ 时返回 true。
// 最近修改时间：2026-12-22；改动原因：新增，对齐 raw_chat 机器指纹契约。
func isTraeLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// traeChatIdentitySeed 返回派生对话设备身份使用的种子：uid 优先，
// 缺 uid 时使用 JSON.stringify([machineId, deviceId])。
// [参数] a：Trae 账号凭据（可为 nil）。
// [返回] 身份种子字符串。
// 最近修改时间：2026-12-22；改动原因：新增，复刻上游 traeChatIdentitySeed 语义。
func traeChatIdentitySeed(a *traeAuth) string {
	if a == nil {
		return ""
	}
	if uid := strings.TrimSpace(a.UserID); uid != "" {
		return uid
	}
	machineID := strings.TrimSpace(a.MachineID)
	deviceID := strings.TrimSpace(a.DeviceID)
	raw, err := json.Marshal([]string{machineID, deviceID})
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// seededTraeStream 生成基于 SHA-256 的确定性伪随机字节流。
// [参数] seed：身份种子；salt：用途分隔盐；nbytes：需要的字节数。
// [返回] 长度恰为 nbytes 的确定性字节流。
// 最近修改时间：2026-12-22；改动原因：新增，复刻上游 SHA256(salt:seed || counterBE32) 算法。
func seededTraeStream(seed, salt string, nbytes int) []byte {
	if nbytes <= 0 {
		return nil
	}
	prefix := []byte(salt + ":" + seed)
	out := make([]byte, 0, nbytes)
	for counter := uint32(0); len(out) < nbytes; counter++ {
		h := sha256.New()
		_, _ = h.Write(prefix)
		var counterBytes [4]byte
		binary.BigEndian.PutUint32(counterBytes[:], counter)
		_, _ = h.Write(counterBytes[:])
		sum := h.Sum(nil)
		for _, b := range sum {
			if len(out) >= nbytes {
				break
			}
			out = append(out, b)
		}
	}
	return out
}

// deriveTraeChatDeviceID15 从身份种子派生 15 位数字设备号（seededDigits(15, seed, "devid")）。
// [参数] seed：身份种子。
// [返回] 15 位纯数字字符串。
// 最近修改时间：2026-12-22；改动原因：新增，满足 raw_chat 端点的设备号形态要求。
func deriveTraeChatDeviceID15(seed string) string {
	bs := seededTraeStream(seed, "devid", 15)
	var b strings.Builder
	b.Grow(len(bs))
	for _, v := range bs {
		b.WriteByte(byte('0' + v%10))
	}
	return b.String()
}

// traeChatDeviceID 返回 raw_chat 请求使用的 X-Device-Id：已是 15 位数字则原样保留，
// 否则基于账号身份派生稳定 15 位数字。
// [参数] a：Trae 账号凭据（可为 nil）。
// [返回] 15 位纯数字设备号。
// 最近修改时间：2026-12-22；改动原因：新增，替代旧端点直接透传 16 位原始设备号。
func traeChatDeviceID(a *traeAuth) string {
	raw := ""
	if a != nil {
		raw = strings.TrimSpace(a.DeviceID)
	}
	if isTraeChatDeviceID15(raw) {
		return raw
	}
	return deriveTraeChatDeviceID15(traeChatIdentitySeed(a))
}

// traeChatMachineID 返回 raw_chat 请求使用的 X-Machine-Id：已是 64 位小写 hex 则保留，
// 否则基于账号身份生成稳定 sha256 hex。
// [参数] a：Trae 账号凭据（可为 nil）。
// [返回] 64 位小写十六进制机器码。
// 最近修改时间：2026-12-22；改动原因：新增，保证机器指纹符合上游原始身份形态。
func traeChatMachineID(a *traeAuth) string {
	raw := ""
	if a != nil {
		raw = strings.ToLower(strings.TrimSpace(a.MachineID))
	}
	if isTraeLowerHex64(raw) {
		return raw
	}
	sum := sha256.Sum256([]byte("trae-chat-machine:" + traeChatIdentitySeed(a)))
	return hex.EncodeToString(sum[:])
}

// buildTraeRawChatHeaders 构造 raw_chat 请求头：在现有认证头基础上补充
// X-Ide-Token、raw 协议版本与版本码、通道头、派生设备身份。
// [参数] a：Trae 账号凭据；channel：模型目录声明的 function 通道。
// [返回] raw_chat 请求头集合。
// 最近修改时间：2026-12-22；改动原因：新增，旧端点 4011 后改走新对话端点。
func buildTraeRawChatHeaders(a *traeAuth, channel string) http.Header {
	h := buildTraeAuthHeaders(a)
	token := ""
	if a != nil {
		token = a.Token
	}
	h.Set("X-Ide-Token", token)
	h.Set("x-ide-version", traeRawIdeVersion)
	h.Set("x-ide-version-code", traeRawIdeVersionCode)
	h.Set("x-app-version-code", traeRawIdeVersionCode)
	h.Set("X-Plugin-Channel", "desktop")
	h.Set("X-App-Function", channel)
	h.Set("X-Ide-Function", channel)
	h.Set("x-device-id", traeChatDeviceID(a))
	h.Set("x-machine-id", traeChatMachineID(a))
	return h
}

// payloadStringField 从上游请求体读取字符串字段并去除首尾空白。
// [参数] payload：请求体键值表；key：字段名。
// [返回] 字符串字段值；缺省或非字符串时返回空串。
// 最近修改时间：2026-12-22；改动原因：新增，统一提取 config_name / function。
func payloadStringField(payload map[string]any, key string) string {
	if v, ok := payload[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// ensureTraeRawModelName 在 raw 模型名缺失时按最小间隔回源刷新一次模型目录。
// 刷新失败静默忽略，调用方仍按既有旧端点逻辑兜底。
// [参数] a：Trae 账号凭据；payload：即将发往上流的请求体。
// [返回] 无。
// 最近修改时间：2026-12-22；改动原因：新增，避免插件热重载后首次请求缺少目录映射。
func ensureTraeRawModelName(a *traeAuth, payload map[string]any) {
	configName := payloadStringField(payload, "config_name")
	if configName == "" || traeRawModelForConfig(configName) != "" {
		return
	}
	if a == nil || strings.TrimSpace(a.Token) == "" {
		return
	}
	traeRawCatalogRefreshMu.Lock()
	defer traeRawCatalogRefreshMu.Unlock()
	if traeRawModelForConfig(configName) != "" {
		return
	}
	if !traeRawCatalogLastRefresh.IsZero() && time.Since(traeRawCatalogLastRefresh) < traeRawCatalogRefreshInterval {
		return
	}
	traeRawCatalogLastRefresh = time.Now()
	_, _ = fetchTraeModels(a)
}

// buildTraeRequestSpec 根据 payload 选择官方 agent-v3 主通道、raw_chat 或旧端点，并产出最终请求形态。
//
// 选择规则：payload 带精确 config_name（模型目录已解析）时一律走官方
// /api/agent/v3/create_agent_task 主通道（补 X-Helios / X-Medusa 准入头与
// ≥16 项 available_tool_list，响应由 traeAgentV3SSEReader 回译为 SOLO SSE）；
// 无精确模型名（auto / 空）时保留旧 llm_utils_chat 请求形态兜底（响应已是
// SOLO 风格 SSE，无需回译）。raw_chat 分支保留为无 config_name 但目录命中
// raw 模型的历史兜底路径。原始 payload 不会被修改。
// [参数] a：Trae 账号凭据；payload：buildTraePayload 生成的上游请求体；apiHost：上游根地址（空则取配置）。
// [返回] traeRequestSpec：最终请求地址、请求头与请求体；error：请求体序列化失败。
// 最近修改时间：2026-12-29；改动原因：raw_chat / llm_utils_chat 均 4011/403，
// 切换官方 create_agent_task 主通道。
func buildTraeRequestSpec(a *traeAuth, payload map[string]any, apiHost string) (traeRequestSpec, error) {
	if strings.TrimSpace(apiHost) == "" {
		apiHost = apiHostFor(a)
	}
	host := strings.TrimRight(apiHost, "/")
	configName := payloadStringField(payload, "config_name")
	function := payloadStringField(payload, "function")

	if configName != "" {
		body := buildTraeAgentV3Body(payload, a)
		raw, err := json.Marshal(body)
		if err != nil {
			return traeRequestSpec{}, fmt.Errorf("marshal agent-v3 payload: %w", err)
		}
		if len(raw) > traeAgentV3BodyBudgetBytes {
			// 超过上游 create_agent_task 实测体量闸门时去掉 variables 的重复副本，
			// query / user_input / messages 仍保留完整历史，不截断内容。
			slimTraeAgentV3Body(body)
			if slim, serr := json.Marshal(body); serr == nil {
				raw = slim
			}
		}
		return traeRequestSpec{
			URL:        host + traeAgentV3CreatePath,
			Headers:    traeAgentV3Headers(a),
			Body:       raw,
			AgentV3:    true,
			KnownTools: agentV3KnownTools(payload),
		}, nil
	}

	rawModel := ""
	channel := function
	rawModel = traeRawModelForConfig(configName)
	if rawModel != "" {
		if recorded := traeCatalogFunctionForConfig(configName); recorded != "" {
			channel = recorded
		}
	}
	if rawModel != "" && channel != "" {
		body := make(map[string]any, len(payload)+5)
		for k, v := range payload {
			body[k] = v
		}
		body["function"] = channel
		body["model_name"] = rawModel
		body["config_source"] = 1
		body["session_id"] = randomUUID()
		body["stream"] = true
		raw, err := json.Marshal(body)
		if err != nil {
			return traeRequestSpec{}, fmt.Errorf("marshal raw_chat payload: %w", err)
		}
		return traeRequestSpec{
			URL:     host + llmRawChatPath,
			Headers: buildTraeRawChatHeaders(a, channel),
			Body:    raw,
		}, nil
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return traeRequestSpec{}, fmt.Errorf("marshal payload: %w", err)
	}
	return traeRequestSpec{
		URL:     host + llmUtilsChatPath,
		Headers: buildTraeAuthHeaders(a),
		Body:    raw,
	}, nil
}
