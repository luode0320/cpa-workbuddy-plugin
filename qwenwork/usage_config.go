// usage_config.go decodes plugin config from config_yaml on every
// register/reconfigure call and resolves the CPAMP usage report URL/key.
// All plugin-level config lives here so the rest of the plugin reads
// consistent, lock-protected snapshots.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// plugin-level config decoded from plugin.register/reconfigure config_yaml.
var (
	// usageReportURL / usageReportKey: POST NDJSON to CPA-Manager-Plus
	// /v0/management/usage/import (only path that reaches request monitoring;
	// c-shared plugins cannot use host usage.DefaultManager/redisqueue).
	//
	// Resolution order (community-style, like codex-auth-importer env injection):
	//  1) plugins.configs.qwenwork.usage_report_* in config.yaml
	//  2) env USAGE_REPORT_URL / USAGE_REPORT_KEY / CPAMP_ADMIN_KEY
	//  3) secret files (docker secrets / bind-mount), e.g. /run/secrets/cpamp_admin_key
	// Default URL targets the compose service name of CPA-Manager-Plus.
	usageReportURL = defaultUsageReportURL
	usageReportKey = ""
	usageReportMu  sync.RWMutex

	// managementAPIKey: plugin-layer auth for /v0/management/plugins/qwenwork/*
	// write endpoints. When empty, plugin relies on host-side auth (CPA's
	// management middleware) — that's the historical default and stays
	// backward-compatible. When set via config_yaml management_key: or env
	// WB_MANAGEMENT_KEY, handleManagement enforces constant-time Bearer match
	// plus per-IP token-bucket rate limiting on mutating endpoints.
	managementAPIKey   = ""
	managementAPIKeyMu sync.RWMutex
)

// Default URL tries localhost first (works for both bare-metal and Docker
// host-network), falls back to Docker compose service name. The probe runs
// once at configure() time; a reachable endpoint wins.
//
// For users who run CPA Manager Plus on a different host/port, set
// usage_report_url in plugin config or env USAGE_REPORT_URL.
const defaultUsageReportURL = "http://127.0.0.1:18317/v0/management/usage/import"

const fallbackUsageReportURL = "http://cpa-manager-plus:18317/v0/management/usage/import"

// configure decodes plugin config from the lifecycle request.
func configure(raw []byte) {
	// Parse config without holding any lock (fixes nested-lock hazard).
	nextLifecycleAuto := false
	// scheduler default: session (per-conversation round-robin). Explicit
	// scheduler_mode in config_yaml overrides it; unknown values fall back to
	// this default (NOT off) so multi-account deployments get spread routing
	// out of the box. Mirrors workbuddy-provider.
	nextSchedulerMode := schedulerModeSession
	nextKeepaliveAuto := true
	nextMgmtKey := ""
	// failover default: enabled. Explicit account_failover: false disables the
	// whole cooldown mechanism (pre-failover behavior).
	nextFailoverEnabled := true
	nextMinRoutableCredits := defaultMinRoutableCredits
	// retry_on_4xx: per-request account-failover budget. Applied ONLY when
	// the key is present in config_yaml: a valid value is clamped to
	// [0, 10] and applied; an unparseable value resets to the default 10.
	// An absent key keeps the current budget so an unrelated reconfigure
	// never silently lifts a `retry_on_4xx: 0` kill switch.
	// slow_*: 慢速账号冷却，六键全缺时保持当前值（存量配置无这些键）。
	nextSlowEnabled := defaultSlowAccountEnabled
	nextSlowRatio := defaultSlowTTFTRatioX10
	nextSlowWindow := defaultSlowWindowMinutes
	nextSlowMinSamples := defaultSlowMinSamples
	nextSlowCooldown := defaultSlowCooldownMinutes
	nextSlowMinTTFT := defaultSlowMinTTFTMs
	nextSlowMinPool := defaultSlowMinPoolSize
	nextSlowAbsolute := defaultSlowAbsoluteTTFTMs
	slowSeen := false

	nextRetryOn4xx := retryOn4xxDefault
	retryOn4xxSeen := false

	cfgURL, cfgKey := "", ""
	// cpa_management_*：调用宿主管理 API 的地址与密钥，用于把禁用状态写进宿主
	// 路由真相源（见 cpa_disable_sync.go）。密钥留空时该通道整体不启用。
	cfgCPAMgmtURL, cfgCPAMgmtKey := "", ""
	if len(raw) > 0 {
		var req struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &req); err == nil {
			for _, line := range strings.Split(string(req.ConfigYAML), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "lifecycle_auto:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "lifecycle_auto:"))
					v = strings.Trim(v, "\"'")
					nextLifecycleAuto = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "account_failover:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "account_failover:"))
					v = strings.Trim(v, "\"'")
					nextFailoverEnabled = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "scheduler_mode:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "scheduler_mode:"))
					v = strings.Trim(v, "\"'")
					// 三值都要识别：off 表示插件完全不参与路由（交还宿主内置
					// 调度），漏掉它会让用户显式配置的 off 被静默当成 session。
					switch v {
					case schedulerModeOff:
						nextSchedulerMode = schedulerModeOff
					case schedulerModeCredits:
						nextSchedulerMode = schedulerModeCredits
					case schedulerModeSession:
						nextSchedulerMode = schedulerModeSession
					}
				}
				if strings.HasPrefix(line, "usage_report_url:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "usage_report_url:"))
					cfgURL = strings.Trim(v, "\"'")
				}
				if strings.HasPrefix(line, "usage_report_key:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "usage_report_key:"))
					cfgKey = strings.Trim(v, "\"'")
				}
				if strings.HasPrefix(line, "management_key:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "management_key:"))
					nextMgmtKey = strings.Trim(v, "\"'")
				}
				if strings.HasPrefix(line, "cpa_management_url:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "cpa_management_url:"))
					cfgCPAMgmtURL = strings.Trim(v, "\"'")
				}
				if strings.HasPrefix(line, "cpa_management_key:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "cpa_management_key:"))
					cfgCPAMgmtKey = strings.Trim(v, "\"'")
				}
				if strings.HasPrefix(line, "token_keepalive:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "token_keepalive:"))
					v = strings.Trim(v, "\"'")
					nextKeepaliveAuto = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "min_routable_credits:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "min_routable_credits:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
						nextMinRoutableCredits = n
					}
				}
				if strings.HasPrefix(line, "retry_on_4xx:") {
					retryOn4xxSeen = true
					if n, ok := parseRetryOn4xxLine(line); ok {
						nextRetryOn4xx = clampRetryOn4xx(n)
					}
				}
				// slow_*: 慢速账号冷却。七个键共同决定判定结果，任一出现即整套写入；
				// 全缺时保持当前值，避免一次无关 reconfigure 把显式关闭冲回默认开启。
				if strings.HasPrefix(line, "slow_account_enabled:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_account_enabled:"))
					v = strings.Trim(v, "\"'")
					nextSlowEnabled = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "slow_ttft_ratio_x10:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_ttft_ratio_x10:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowRatio = n
					}
				}
				if strings.HasPrefix(line, "slow_window_minutes:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_window_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowWindow = n
					}
				}
				if strings.HasPrefix(line, "slow_min_samples:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_samples:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowMinSamples = n
					}
				}
				if strings.HasPrefix(line, "slow_cooldown_minutes:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_cooldown_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowCooldown = n
					}
				}
				if strings.HasPrefix(line, "slow_min_ttft_ms:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_ttft_ms:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextSlowMinTTFT = n
					}
				}
				if strings.HasPrefix(line, "slow_min_pool_size:") {
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_pool_size:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextSlowMinPool = n
					}
				}
				if strings.HasPrefix(line, "slow_absolute_ttft_ms:") {
					// 绝对慢判据：首字中位数超过该值即判慢，不看同池基线。
					// 用户口径「首字 >8s 肯定是异常」；填 0 关闭绝对判据。
					slowSeen = true
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_absolute_ttft_ms:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextSlowAbsolute = n
					}
				}
				if strings.HasPrefix(line, "context_char_budget:") {
					// 请求上下文字符预算：超预算时裁掉最旧历史，把输入压回可控区间。
					// 对齐官方客户端的上下文压缩行为；填 0 关闭裁剪（全量透传）。
					// 缺省键保持当前值（kill-switch 安全），负数忽略。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_char_budget:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						setContextCharBudget(n)
					}
				}
				if strings.HasPrefix(line, "context_keep_head_messages:") {
					// 裁剪时始终保留的最前消息条数。首轮通常是 system 提示与核心需求。
					// <=0 忽略（保持当前值），避免误配成 0 把头部保留关掉。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_keep_head_messages:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil {
						setContextKeepHeadMessages(n)
					}
				}
				if strings.HasPrefix(line, "context_keep_tail_messages:") {
					// 裁剪时始终保留的最近消息条数。最近几轮承载当前任务语境。
					// <=0 忽略（保持当前值），避免误配成 0 把尾部保留关掉。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_keep_tail_messages:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil {
						setContextKeepTailMessages(n)
					}
				}
				if strings.HasPrefix(line, "context_summary_enabled:") {
					// 「保留摘要」开关：官方同款语义——上下文被裁掉的语义以摘要
					// （<conversation-checkpoint> 消息）还回模型。默认开启；
					// 填 false 退回纯裁剪。缺省键保持当前值。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_summary_enabled:"))
					v = strings.Trim(v, "\"'")
					setContextSummaryEnabled(v == "true" || v == "1" || v == "yes" || v == "on")
				}
				if strings.HasPrefix(line, "context_summary_model:") {
					// 摘要使用的模型；留空表示沿用请求自身的模型。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_summary_model:"))
					setContextSummaryModel(strings.Trim(v, "\"'"))
				}
				if strings.HasPrefix(line, "context_summary_max_chars:") {
					// 注入回请求的摘要字符上限；<=0 忽略（保持当前值）。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_summary_max_chars:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						setContextSummaryMaxChars(n)
					}
				}
				if strings.HasPrefix(line, "models:") {
					// models 是 YAML 列表：整行冒号后的内容按 JSON 解析后
					// 交给 parseModelsConfig（显式配置优先于动态获取与
					// 静态默认，见 models.go；同步自 workbuddy-provider
					// 0.14.13）。
					if j := strings.Index(line, ":"); j >= 0 {
						rest := strings.TrimSpace(line[j+1:])
						var v any
						if err := json.Unmarshal([]byte(rest), &v); err == nil {
							parseModelsConfig(v)
						}
					}
				}
			}
		}
	}

	// Apply each setting under its own lock — no nesting.
	lifecycleAutoMu.Lock()
	lifecycleAuto = nextLifecycleAuto
	lifecycleAutoMu.Unlock()

	setFailoverEnabled(nextFailoverEnabled)

	// 慢速冷却配置整套写入：七个键共同决定判定结果，分开写会留下
	// 「阈值改了、窗口还是旧值」的中间态。未出现任何 slow 键时跳过，
	// 避免一次无关 reconfigure 把显式关闭冲回默认开启。
	if slowSeen {
		setLoadedSlowConfig(nextSlowEnabled, nextSlowRatio, nextSlowWindow, nextSlowMinSamples, nextSlowCooldown, nextSlowMinTTFT, nextSlowMinPool, nextSlowAbsolute)
	}

	schedulerModeMu.Lock()
	schedulerMode = nextSchedulerMode
	schedulerModeMu.Unlock()

	keepaliveAutoMu.Lock()
	keepaliveAuto = nextKeepaliveAuto
	keepaliveAutoMu.Unlock()

	minRoutableCreditsMu.Lock()
	minRoutableCredits = nextMinRoutableCredits
	minRoutableCreditsMu.Unlock()

	// Reconfigure storms collapse onto one tick via requestWatchdogTick's buffered chan cap 1.
	requestWatchdogTick()

	// retry_on_4xx: per-request account-failover budget, applied under its
	// own lock so the executor loops reading it (loadedRetryOn4xx) stay
	// atomic. Only when the key was present — absent keeps the current
	// budget (kill-switch safety).
	if retryOn4xxSeen {
		setRetryOn4xx(nextRetryOn4xx)
	}

	// management key: config_yaml > env > keep existing. Empty stays empty
	// (plugin-layer auth disabled, host middleware still guards).
	if nextMgmtKey == "" {
		nextMgmtKey = strings.TrimSpace(os.Getenv("WB_MANAGEMENT_KEY"))
	}
	managementAPIKeyMu.Lock()
	managementAPIKey = nextMgmtKey
	managementAPIKeyMu.Unlock()

	resolveUsageReport(cfgURL, cfgKey)

	// cpa_management_*: 宿主管理 API 地址与密钥。密钥缺失时通道不启用，
	// 禁用/恢复继续走写盘兜底（行为与旧版一致）。
	prevCPAMgmtConfigured := cpaDisableSyncConfigured()
	prevCPAMgmtURL, _ := loadedCPAManagement()
	setCPAManagement(cfgCPAMgmtURL, cpaManagementSecretResolver(cfgCPAMgmtKey))
	if nowConfigured := cpaDisableSyncConfigured(); nowConfigured != prevCPAMgmtConfigured {
		// 只打印是否启用，绝不打印密钥本身。
		state := "disabled"
		if nowConfigured {
			state = "enabled"
		}
		curURL, _ := loadedCPAManagement()
		log.Printf("[qwenwork] cpa management sync %s (url=%s)", state, curURL)
	} else if nowConfigured {
		if curURL, _ := loadedCPAManagement(); curURL != prevCPAMgmtURL {
			log.Printf("[qwenwork] cpa management sync url changed: %s", curURL)
		}
	}
	// Shared usage feed for the standalone token-usage-tracker plugin.
	// Parses usage_feed_* fields from the same config_yaml. Non-fatal by
	// design: a failure only disables the feed, never chat.
	// （同步自 workbuddy-provider）
	configureUsageFeed(raw)
	ensureScheduler()
}

// resolveUsageReport fills usageReportURL/key from config → env → secret files.
// Mirrors community plugins that inject management keys via env/build (e.g.
// codex-auth-importer CODEX_AUTH_IMPORTER_MANAGEMENT_KEY), not plaintext CPA
// remote-management.secret-key (that field is bcrypt-hashed).
func resolveUsageReport(cfgURL, cfgKey string) {
	url := firstNonEmpty(
		strings.TrimSpace(cfgURL),
		strings.TrimSpace(os.Getenv("USAGE_REPORT_URL")),
		strings.TrimSpace(os.Getenv("CPAMP_USAGE_IMPORT_URL")),
	)
	if url == "" {
		url = probeUsageReportURL()
	}
	key := firstNonEmpty(
		strings.TrimSpace(cfgKey),
		strings.TrimSpace(os.Getenv("USAGE_REPORT_KEY")),
		strings.TrimSpace(os.Getenv("CPAMP_ADMIN_KEY")),
		strings.TrimSpace(os.Getenv("CPA_MANAGER_ADMIN_KEY")),
		readSecretFile(os.Getenv("USAGE_REPORT_KEY_FILE")),
		readSecretFile(os.Getenv("CPAMP_ADMIN_KEY_FILE")),
		readSecretFile(os.Getenv("CPA_MANAGER_ADMIN_KEY_FILE")),
		// docker compose secrets default path
		readSecretFile("/run/secrets/cpamp_admin_key"),
		readSecretFile("/run/secrets/cpamp-admin-key"),
		// optional bind-mounts used on this host
		readSecretFile("/CLIProxyAPI/secrets/cpamp-admin-key"),
		readSecretFile("/CLIProxyAPI/secrets/cpamp_admin_key"),
	)
	usageReportMu.Lock()
	usageReportURL = url
	usageReportKey = key
	usageReportMu.Unlock()
}

// probeUsageReportURL tries localhost first (bare-metal + Docker host-network),
// then Docker compose service name. Returns whichever responds; defaults to
// localhost if both fail (better to try localhost than an unreachable hostname).
func probeUsageReportURL() string {
	for _, candidate := range []string{defaultUsageReportURL, fallbackUsageReportURL} {
		if probeURL(candidate, 2*time.Second) {
			return candidate
		}
	}
	return defaultUsageReportURL
}

// probeURL does a quick HEAD/GET to check if the endpoint is reachable.
func probeURL(target string, timeout time.Duration) bool {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(target)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	// Any HTTP response (even 401) means the endpoint is reachable;
	// connection refused / DNS failure means not reachable.
	return resp.StatusCode > 0
}

func readSecretFile(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
