// config.go owns the traework plugin configuration. Values are parsed from
// config_yaml on every configure()/reconfigure (MethodPluginRegister /
// MethodPluginReconfigure) and read under RW locks so a concurrent
// reconfigure is safe. Missing keys keep the previous value (kill-switch
// safe — mirrors qoderwork/workbuddy convention).
package main

import (
	"encoding/json"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

// traeConfig holds the runtime-tunable knobs for the TraeWork upstream.
type traeConfig struct {
	// APIHost is the upstream llm_utils_chat host (CN default).
	APIHost string
	// AppID is the x-app-id header (shared Trae client id default).
	AppID string
	// DeviceModel / OSVersion / OSName populate the device fingerprint
	// headers (x-device-brand / x-os-version / x-device-type).
	DeviceModel string
	OSVersion   string
	OSName      string
	// IDEVersion overrides the auto-detected client version; empty lets
	// DetectIDEVersion read the installed manifest.
	IDEVersion string
	// IDEVersionCode overrides the daily YYYYMMDD code.
	IDEVersionCode string
	// SchedulerMode: "off" (defer to built-in) or "credits" (plugin picks).
	SchedulerMode string
	// CheckinAuto enables the auto check-in loop (every 4 hours local).
	CheckinAuto bool
	// ActivePingEnabled controls the scheduled active ping probe (default true).
	ActivePingEnabled bool
	// ActivePingIntervalMinutes overrides defaultActivePingInterval when > 0.
	ActivePingIntervalMinutes int
	// RawIDEVersion overrides x-ide-version for /api/ide/v2/llm_raw_chat.
	RawIDEVersion string
	// RawIDEVersionCode overrides x-ide-version-code / x-app-version-code for raw_chat.
	RawIDEVersionCode string
	// ManagementKey optional defence-in-depth Bearer key for mutating routes.
	ManagementKey string
	// UsageReportURL / UsageReportKey optional CPAMP usage-import endpoint.
	UsageReportURL string
	UsageReportKey string
	// CPAManagementURL / CPAManagementKey 用于调用宿主管理 API，把禁用状态
	// 写进宿主路由真相源（MySQL 存储下直写物理文件会被 persist 覆盖）。
	CPAManagementURL string
	CPAManagementKey string
}

// Defaults mirror the verified gateway configuration (trae-gateway-go).
// The two hosts have different route sets and MUST NOT share one default:
//   - defaultChatAPIHost: llm_utils_chat lives on trae-api-cn.mchost.guru
//     (api.trae.cn has no /api/agent/v3/* routes — TLB 404, verified).
//   - defaultAPIHost: check-in/points routes live on api.trae.cn
//     (checkin_credits/* 404s on mchost.guru, verified 2026-08-30).
//
// Stored credentials normally carry their own host — defaults are only the
// fallback when neither config nor credential carries one.
const (
	defaultChatAPIHost   = "https://trae-api-cn.mchost.guru"
	defaultAPIHost       = "https://api.trae.cn"
	defaultAppID         = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	defaultDeviceModel   = "83DG"
	defaultOSName        = "windows"
	defaultOSVersion     = "Windows 11 Pro"
	defaultCheckinAuto   = true
	schedulerModeOff     = "off"
	schedulerModeCredits = "credits"
	schedulerModeSession = "session"
)

var (
	cfgMu   sync.RWMutex
	traeCfg = defaultTraeConfig()
)

func defaultTraeConfig() *traeConfig {
	return &traeConfig{
		// APIHost is consumed only by the chat path (apiHostFor); the
		// check-in path resolves via checkinHost() -> defaultAPIHost.
		APIHost:           defaultChatAPIHost,
		AppID:             defaultAppID,
		DeviceModel:       defaultDeviceModel,
		OSName:            defaultOSName,
		OSVersion:         defaultOSVersion,
		SchedulerMode:     schedulerModeSession,
		CheckinAuto:       defaultCheckinAuto,
		ActivePingEnabled: true,
	}
}

func loadedConfig() traeConfig {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return *traeCfg
}

// configure parses the host's config_yaml payload. The wire format carries
// config_yaml as []byte (JSON-encoded as base64), so the field MUST be []byte
// — json auto-decodes it back to the raw YAML text. A string/RawMessage field
// would receive the base64 blob undecoded and silently fail every line parse.
func configure(raw []byte) {
	var req struct {
		ConfigYAML []byte `json:"config_yaml"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return
	}
	lines := yamlLines(req.ConfigYAML)

	// 宿主管理面板把面板数组字段序列化回 YAML block sequence 的 models
	// 形态（`models:` 换行逐行 `- key: value`）在 yamlLines 去缩进后无法
	// 识别，这里用原始行先行应用；单行/多行 JSON 形态仍由 applyConfigLines
	// 的 case "models" 解析（block 形态 rest 为空，JSON 路径自然跳过，二者
	// 互补不重复）。
	parseModelsYAMLConfig(req.ConfigYAML)

	// 共享 usage feed（token-usage-tracker 插件消费）。解析 usage_feed_*
	// 字段，与 workbuddy 侧对齐；非致命：失败只禁用 feed，不影响聊天。
	// 自带 usageFeedMu 锁，必须在 cfgMu.Lock() 之外调用，避免锁序死锁。
	configureUsageFeed(req.ConfigYAML)

	cfgMu.Lock()
	defer cfgMu.Unlock()
	applyConfigLines(traeCfg, lines)
	// cpa_management_*: 宿主管理 API 地址与密钥。密钥缺失时通道不启用，
	// 禁用/恢复继续走写盘兜底（行为与旧版一致）。
	prevConfigured := cpaDisableSyncConfigured()
	prevURL, _ := loadedCPAManagement()
	setCPAManagement(traeCfg.CPAManagementURL, cpaManagementSecretResolver(traeCfg.CPAManagementKey))
	if nowConfigured := cpaDisableSyncConfigured(); nowConfigured != prevConfigured {
		// 只打印是否启用，绝不打印密钥本身。
		state := "disabled"
		if nowConfigured {
			state = "enabled"
		}
		curURL, _ := loadedCPAManagement()
		log.Printf("[traework] cpa management sync %s (url=%s)", state, curURL)
	} else if nowConfigured {
		if curURL, _ := loadedCPAManagement(); curURL != prevURL {
			log.Printf("[traework] cpa management sync url changed: %s", curURL)
		}
	}
}

// yamlLines converts the config_yaml bytes into trimmed, comment-stripped
// lines.
func yamlLines(raw []byte) []string {
	var out []string
	for _, ln := range strings.Split(string(raw), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// applyConfigLines applies one YAML-style "key: value" line at a time.
// Unknown keys are ignored (forward compatibility); a parse failure for a
// known key logs once and keeps the previous value.
func applyConfigLines(cfg *traeConfig, lines []string) {
	// rotation 默认沿用包级默认值；只在键真实出现时才覆盖。
	// 这不是多余的布尔标志：缺少它时，任何一次不含轮换键的 reconfigure（例如
	// 用户只改了 scheduler_mode）都会把显式配置的 rotation_enabled: false
	// 用默认值 true 冲回去，等于开关失效。
	nextRotationEnabled := defaultRotationEnabled
	nextRotationServe := defaultRotationServeMinutes
	nextRotationCooldown := defaultRotationCooldownMinutes
	nextRotationIdle := defaultRotationIdleResetMinutes
	rotationSeen := false

	// 慢速冷却同理：只在键真实出现时覆盖，避免无关 reconfigure 冲掉显式关闭。
	nextSlowEnabled := defaultSlowAccountEnabled
	nextSlowRatio := defaultSlowTTFTRatioX10
	nextSlowWindow := defaultSlowWindowMinutes
	nextSlowMinSamples := defaultSlowMinSamples
	nextSlowCooldown := defaultSlowCooldownMinutes
	nextSlowMinTTFT := defaultSlowMinTTFTMs
	nextSlowMinPool := defaultSlowMinPoolSize
	slowSeen := false

	for i, ln := range lines {
		key, val, ok := splitYAMLKey(ln)
		if !ok {
			continue
		}
		switch key {
		case "api_host":
			if v := strings.TrimSpace(val); v != "" {
				cfg.APIHost = strings.TrimRight(v, "/")
			}
		case "app_id":
			if v := strings.TrimSpace(val); v != "" {
				cfg.AppID = v
			}
		case "device_model":
			if v := strings.TrimSpace(val); v != "" {
				cfg.DeviceModel = v
			}
		case "os_version":
			if v := strings.TrimSpace(val); v != "" {
				cfg.OSVersion = v
			}
		case "os_name":
			if v := strings.TrimSpace(val); v != "" {
				cfg.OSName = v
			}
		case "ide_version":
			if v := strings.TrimSpace(val); v != "" {
				cfg.IDEVersion = v
			}
		case "ide_version_code":
			if v := strings.TrimSpace(val); v != "" {
				cfg.IDEVersionCode = v
			}
		case "min_routable_credits":
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil && n >= 0 {
				setMinRoutableCredits(n)
			}
		case "credit_abundance_high":
			// 充裕档下限（默认 70，按日额度 100 的 70%）：剩余高于该值优先接新会话。
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
				_, medium := loadedCreditAbundanceThresholds()
				setCreditAbundanceThresholds(n, medium)
			}
		case "credit_abundance_medium":
			// 中等档下限（默认 30）：介于该值与充裕档之间时，充裕档忙满后才承接。
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
				high, _ := loadedCreditAbundanceThresholds()
				setCreditAbundanceThresholds(high, n)
			}
		case "low_credit_disable_below":
			// 0 = 关闭（默认）。负值同样按 0 处理：这是笔误，不能当成「不配置」
			// 保留上一次的值（那会让用户以为已经关掉、实际仍在按旧阈值禁用）。
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
				setLowCreditDisableBelow(n)
			}
		case "scheduler_mode":
			v := strings.TrimSpace(val)
			if v == schedulerModeOff || v == schedulerModeCredits || v == schedulerModeSession {
				cfg.SchedulerMode = v
				setSchedulerMode(v)
			} else {
				log.Printf("[traework] config: ignored invalid scheduler_mode %q", v)
			}
		case "checkin_auto":
			if b, ok := parseYAMLBool(val); ok {
				cfg.CheckinAuto = b
			}
		case "active_ping_enabled":
			if b, ok := parseYAMLBool(val); ok {
				cfg.ActivePingEnabled = b
			}
		case "active_ping_interval_minutes":
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				cfg.ActivePingIntervalMinutes = n
			}
		case "raw_ide_version":
			if v := strings.TrimSpace(val); v != "" {
				cfg.RawIDEVersion = v
			}
		case "raw_ide_version_code":
			if v := strings.TrimSpace(val); v != "" {
				cfg.RawIDEVersionCode = v
			}
		case "management_key":
			if v := strings.TrimSpace(val); v != "" {
				cfg.ManagementKey = v
			}
			setManagementKey(cfg.ManagementKey)
		case "cpa_management_url":
			// 宿主管理 API 地址，默认 127.0.0.1:8317；空值回落默认。
			cfg.CPAManagementURL = strings.TrimSpace(val)
		case "cpa_management_key":
			// 宿主管理密钥：配置后禁用/恢复改走宿主 auth-files/status 接口。
			cfg.CPAManagementKey = strings.TrimSpace(val)
		case "usage_report_url":
			if v := strings.TrimSpace(val); v != "" {
				cfg.UsageReportURL = v
			}
			setUsageReport(cfg.UsageReportURL, cfg.UsageReportKey)
		case "usage_report_key":
			if v := strings.TrimSpace(val); v != "" {
				cfg.UsageReportKey = v
			}
			setUsageReport(cfg.UsageReportURL, cfg.UsageReportKey)
		case "models":
			// models is a YAML list; the raw value was already stripped of
			// quotes, so re-parse the whole line's JSON when possible.
			// 兼容面板/编辑器把单行 JSON 自动美化成多行 pretty-print
			// 的场景：单行解析失败时跨行收集直到括号闭合再解析。
			if j := strings.Index(ln, ":"); j >= 0 {
				if v, ok := parseModelsValue(lines, i, strings.TrimSpace(ln[j+1:])); ok {
					parseModelsConfig(v)
				}
			}
		case "retry_on_4xx":
			if n, ok := parseRetryOn4xxLine(ln); ok {
				setRetryOn4xx(clampRetryOn4xx(n))
			}
		case "failover_disable_min_count":
			// 缺省键保持当前值：无关 reconfigure 不得把显式设过的门限重置回默认，
			// 与 retry_on_4xx 的 kill-switch 安全口径一致。
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				setFailoverDisableMinCount(n)
			}
		case "failover_disable_enabled":
			// 失败写盘禁用总开关，默认 false（只保留错误冷却）。
			// 缺省键保持当前值：未出现该键的 reconfigure 不得把显式开启冲回默认关闭。
			if b, ok := parseYAMLBool(val); ok {
				setFailoverDisableEnabled(b)
			}
		case "token_keepalive":
			if b, ok := parseYAMLBool(val); ok {
				setKeepaliveEnabled(b)
			}
		case "keepalive_interval_hours":
			// 主动续期的承诺间隔（小时）。非正数视为缺省，由 keepaliveActiveInterval
			// 回落；解析失败保持当前值，不用坏配置冲掉已生效的间隔。
			// 超过 8 小时的值由 keepaliveActiveInterval 夹到 8 小时（用户口径的
			// 「每 8 小时至少主动续一次」是红线，配置不能突破）。
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				setKeepaliveIntervalHours(n)
			}
		case "lifecycle_auto":
			if b, ok := parseYAMLBool(val); ok {
				setLifecycleEnabled(b)
			}
		case "auth_flag_guard":
			if b, ok := parseYAMLBool(val); ok {
				setGuardEnabled(b)
			}
		case "rotation_enabled":
			rotationSeen = true
			if b, ok := parseYAMLBool(val); ok {
				nextRotationEnabled = b
			}
		case "rotation_serve_minutes":
			rotationSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				nextRotationServe = n
			}
		case "rotation_cooldown_minutes":
			rotationSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				nextRotationCooldown = n
			}
		case "rotation_idle_reset_minutes":
			rotationSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				nextRotationIdle = n
			}
		case "stream_direct_forced":
			if b, ok := parseYAMLBool(val); ok {
				setStreamDirectForce(b)
			}
		case "slow_account_enabled":
			slowSeen = true
			if b, ok := parseYAMLBool(val); ok {
				nextSlowEnabled = b
			}
		case "slow_ttft_ratio_x10":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				nextSlowRatio = n
			}
		case "slow_window_minutes":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				nextSlowWindow = n
			}
		case "slow_min_samples":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				nextSlowMinSamples = n
			}
		case "slow_cooldown_minutes":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				nextSlowCooldown = n
			}
		case "slow_min_ttft_ms":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				nextSlowMinTTFT = n
			}
		case "slow_min_pool_size":
			slowSeen = true
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				nextSlowMinPool = n
			}
		case "host_bridge_open_timeout_seconds":
			// open **单次尝试**预算（秒）。上游拥塞表现为「响应头迟迟不到」，
			// 且换连接重发即可绕开，所以这个旋钮决定「多久判定这一条连接废了」，
			// 最终总耗时 ≈ 预算 × 尝试次数。默认 6s。
			// 缺省键保持当前值（kill-switch 安全），非正数忽略。
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				setHostBridgeOpenTimeout(time.Duration(n) * time.Second)
			}
		case "stream_open_max_attempts":
			// open 重试环的最大尝试次数。第 1 次走宿主桥，其余走直连。
			// 默认 3：最坏总耗时 ≈ 3 × 预算，残余全卡概率 ≈ 0.44^3。
			// 缺省键保持当前值，非正数忽略。
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				setStreamOpenMaxAttempts(n)
			}
		case "context_char_budget":
			// 请求上下文字符预算：超预算时裁掉最旧历史，把输入压回可控区间。
			// 对齐官方 SOLO 客户端的上下文压缩行为；填 0 关闭裁剪（全量透传）。
			// 缺省键保持当前值，负数忽略。
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				setContextCharBudget(n)
			}
		}
	}
	// 每次 configure 都整套写入：四个键互为配套，分开写会让「serve 改了、
	// cooldown 还是旧值」的中间态出现在判定里。未出现任何轮换键时跳过，
	// 保住 reconfigure 不冲掉显式关闭的语义（见函数头 nextRotation* 注释）。
	if rotationSeen {
		setLoadedRotationConfig(nextRotationEnabled, nextRotationServe, nextRotationCooldown, nextRotationIdle)
	}
	// 慢速冷却同理整套写入：六个键共同决定判定结果，分开写会留下
	// 「阈值改了、窗口还是旧值」的中间态。未出现任何 slow 键时跳过，
	// 避免一次无关 reconfigure 把显式关闭冲回默认开启。
	if slowSeen {
		setLoadedSlowConfig(nextSlowEnabled, nextSlowRatio, nextSlowWindow, nextSlowMinSamples, nextSlowCooldown, nextSlowMinTTFT, nextSlowMinPool)
	}
}

// parseModelsValue 解析 config_yaml 中 `models:` 的 JSON 值，兼容面板/编辑器
// 把单行 JSON 自动美化成多行 pretty-print 的场景（如
// `models: [\n  {...},\n  {...}\n]`）。单行解析失败时按括号配对收集后续行
// 直到 JSON 闭合，再整体解析。无法闭合或解析失败时返回 ok=false（调用方
// 保持现状，与"全非法条目保持现状"语义一致）。
// [参数] lines：config_yaml 全部分行；i：models: 所在行下标；
//
//	rest：该行冒号后的内容（已 TrimSpace）
//
// [返回] (解析出的 JSON 值, 是否成功)
// 最近修改时间 2026-08-28（新增多行 JSON 兼容）
func parseModelsValue(lines []string, i int, rest string) (any, bool) {
	var b strings.Builder
	b.WriteString(rest)
	depth, inStr, esc, closed := 0, false, false, false
	scan := func(s string) {
		for _, r := range s {
			if inStr {
				if esc {
					esc = false
					continue
				}
				if r == '\\' {
					esc = true
					continue
				}
				if r == '"' {
					inStr = false
				}
				continue
			}
			switch r {
			case '"':
				inStr = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					closed = true
				}
			}
		}
	}
	scan(rest)
	for j := i + 1; j < len(lines) && !closed; j++ {
		line := strings.TrimSpace(lines[j])
		if line == "" {
			continue
		}
		b.WriteString(line)
		scan(line)
	}
	if !closed {
		return nil, false
	}
	var v any
	if err := json.Unmarshal([]byte(b.String()), &v); err != nil {
		return nil, false
	}
	return v, true
}

// parseModelsYAMLConfig 在 configure 早期用原始 YAML 行识别宿主把 JSON
// 数组序列化回 YAML block sequence 的 models 形态并应用。该形态形如：
//
//	models:
//	  - context: 2000000
//	    id: hy4-preview
//	    max_tokens: 20000
//	    name: Hy4 preview
//
// 与 applyConfigLines 的 JSON 路径互补：只处理 models: 行 rest 为空的
// block 形态，JSON 形态（单行/多行）交给 applyConfigLines 解析。
func parseModelsYAMLConfig(raw []byte) {
	rawLines := strings.Split(string(raw), "\n")
	for i, line := range rawLines {
		if strings.TrimSpace(line) == "models:" {
			if v, ok := parseModelsYAMLBlock(rawLines, i+1, indentOf(line)); ok {
				parseModelsConfig(v)
			}
			return
		}
	}
}

// parseModelsYAMLBlock 解析宿主管理面板把 JSON 数组序列化回 YAML 的 block
// sequence 形态（models: 换行逐行 `- key: value`）。输出与 json.Unmarshal
// 到 []any 的产物同构（元素为 map[string]any，标量字段转
// int64/float64/bool/string/nil），可直接交给 parseModelsConfig。无任何
// 可识别条目时返回 ok=false（调用方保持现状）。
// [参数] lines：config_yaml 原始分行（保留缩进）；start：models: 下一行下标；
//
//	baseIndent：models: 行的空格缩进数（block 内容必须更深）
//
// [返回] (条目列表, 是否成功)
// 最近修改时间 2026-08-29（新增 YAML block sequence 兼容，实证宿主
// config_store 把面板 JSON 数组序列化为该形态）
func parseModelsYAMLBlock(lines []string, start, baseIndent int) (any, bool) {
	var out []any
	first := -1
	for j := start; j < len(lines); j++ {
		ind := indentOf(lines[j])
		trimmed := strings.TrimSpace(lines[j])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if ind <= baseIndent {
			return nil, false
		}
		if strings.HasPrefix(trimmed, "- ") {
			first = j
			break
		}
		return nil, false
	}
	if first < 0 {
		return nil, false
	}
	dashIndent := indentOf(lines[first])
	cur := map[string]any{}
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
		}
	}
	for j := first; j < len(lines); j++ {
		ind := indentOf(lines[j])
		trimmed := strings.TrimSpace(lines[j])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && ind == dashIndent {
			flush()
			cur = map[string]any{}
			if k, v, ok := splitYAMLPair(trimmed[2:]); ok {
				cur[k] = parseYAMLScalar(v)
			}
			continue
		}
		if ind <= baseIndent || ind <= dashIndent {
			break
		}
		if k, v, ok := splitYAMLPair(trimmed); ok {
			cur[k] = parseYAMLScalar(v)
		}
	}
	flush()
	return out, len(out) > 0
}

// indentOf 返回行首空格数（YAML block 缩进，tab 不计入）。
func indentOf(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

// splitYAMLPair 按第一个冒号切分 "key: value"，返回 (key, value)。
func splitYAMLPair(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	j := strings.Index(s, ":")
	if j <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(s[:j]), strings.TrimSpace(s[j+1:]), true
}

// parseYAMLScalar 把 YAML 标量值转为与 json.Unmarshal 同构的类型
// （int64/float64/bool/string/nil），保证 parseModelsConfig 的 JSON 通道
// 后续处理一致。
func parseYAMLScalar(v string) any {
	v = strings.TrimSpace(v)
	if v == "" || v == "null" || v == "~" {
		return nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		return f
	}
	switch strings.ToLower(v) {
	case "true":
		return true
	case "false":
		return false
	}
	return strings.Trim(v, "\"'")
}

// splitYAMLKey splits "key: value" into (key, value). Returns ok=false for
// lines without a colon.
func splitYAMLKey(ln string) (key, val string, ok bool) {
	i := strings.Index(ln, ":")
	if i <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(strings.ToLower(ln[:i]))
	val = strings.TrimSpace(ln[i+1:])
	// Strip inline comments for scalar values.
	if j := strings.Index(val, "#"); j >= 0 && (j == 0 || val[j-1] == ' ') {
		val = strings.TrimSpace(val[:j])
	}
	val = strings.Trim(val, "\"'")
	return key, val, true
}

// parseYAMLBool accepts the common YAML boolean spellings.
func parseYAMLBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	}
	return false, false
}
