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

// check-in schedule: every 4 hours starting at 00:00 local time.
var checkinHours = []int{0, 4, 8, 12, 16, 20}

// plugin-level config decoded from plugin.register/reconfigure config_yaml.
var (
	checkinAuto   = true // enabled by default
	checkinAutoMu sync.RWMutex

	// usageReportURL / usageReportKey: POST NDJSON to CPA-Manager-Plus
	// /v0/management/usage/import (only path that reaches request monitoring;
	// c-shared plugins cannot use host usage.DefaultManager/redisqueue).
	//
	// Resolution order (community-style, like codex-auth-importer env injection):
	//  1) plugins.configs.workbuddy.usage_report_* in config.yaml
	//  2) env USAGE_REPORT_URL / USAGE_REPORT_KEY / CPAMP_ADMIN_KEY
	//  3) secret files (docker secrets / bind-mount), e.g. /run/secrets/cpamp_admin_key
	// Default URL targets the compose service name of CPA-Manager-Plus.
	usageReportURL = defaultUsageReportURL
	usageReportKey = ""
	usageReportMu  sync.RWMutex

	// managementAPIKey: plugin-layer auth for /v0/management/plugins/workbuddy/*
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
// [参数] raw：宿主流式下发的 config_yaml 原文。
// [返回] 无。
// 最近修改时间：2026-10-24；改动原因：成长中心重新接入，恢复 growth_auto 解析（默认开启）。
func configure(raw []byte) {
	// Parse config without holding any lock (fixes nested-lock hazard).
	nextCheckinAuto := true
	nextGrowthAuto := true
	nextLifecycleAuto := false
	// scheduler default: session (per-conversation round-robin). Explicit
	// scheduler_mode in config_yaml overrides it; unknown values fall back to
	// this default (NOT off) so multi-account deployments get spread routing
	// out of the box.
	nextSchedulerMode := schedulerModeSession
	nextKeepaliveAuto := true
	nextMgmtKey := ""
	// failover default: enabled. Explicit account_failover: false disables the
	// whole cooldown mechanism (pre-failover behavior).
	nextFailoverEnabled := true
	// failover_disable_min_count: 写盘禁用的连续失败门限，默认 3。
	// 填 1 等价于恢复「首次失败即禁用」的历史行为。
	nextFailoverDisableMinCount := defaultFailoverDisableMinCount
	// failover_disable_enabled: 失败即写盘禁用（含配套的禁用探活）总开关。
	// 默认 false：失败只走内存阶梯冷却，不把账号摘出宿主路由。
	nextFailoverDisableEnabled := false
	nextMinRoutableCredits := defaultMinRoutableCredits
	nextLowCreditDisableBelow := defaultLowCreditDisableBelow
	// credit_abundance_*: session 模式新会话分配的积分充裕度分档下限。
	// 缺键时保持当前值，避免一次无关重载把已有覆盖悄悄抹掉。
	nextCreditAbundanceHigh, nextCreditAbundanceMedium := loadedCreditAbundanceThresholds()
	creditAbundanceSeen := false
	// client_version: 人工钉死上报给上游的客户端版本号。留空表示交给每日
	// 自动更新；填合法三段版本号则固定使用该值（见 client_version.go）。
	nextClientVersion := ""

	// rotation_*: 连续使用轮换。默认开启，四个键里任何一个缺失都回落到默认值，
	// 存量配置里没有这些键时按默认值生效。
	nextRotationEnabled := defaultRotationEnabled
	nextRotationServeMinutes := defaultRotationServeMinutes
	nextRotationCooldownMinutes := defaultRotationCooldownMinutes
	nextRotationIdleResetMinutes := defaultRotationIdleResetMinutes

	// slow_*: 慢速账号冷却。同为六键全缺回落默认值，存量配置无这些键时按默认生效。
	nextSlowAccountEnabled := defaultSlowAccountEnabled
	nextSlowTTFTRatioX10 := defaultSlowTTFTRatioX10
	nextSlowWindowMinutes := defaultSlowWindowMinutes
	nextSlowMinSamples := defaultSlowMinSamples
	nextSlowCooldownMinutes := defaultSlowCooldownMinutes
	nextSlowMinTTFTMs := defaultSlowMinTTFTMs
	nextSlowMinPoolSize := defaultSlowMinPoolSize

	// context_char_budget: 上下文字符预算。0 表示关闭裁剪（全量透传）。
	// 这是裁剪链路的唯一应急开关：一旦裁剪在上游引发协议性 400，
	// 运维填 0 即可在不回滚版本的前提下立刻恢复旧的全量透传行为。
	// 缺键时保持当前值，避免无关的重载把已有覆盖悄悄抹掉。
	nextContextCharBudget := loadedContextCharBudget()
	contextBudgetSeen := false

	// context_keep_head_messages / context_keep_tail_messages: 裁剪时始终保留的
	// 头尾消息条数。缺键时保持当前值，避免无关的重载把已有覆盖悄悄抹掉。
	nextContextKeepHead := loadedContextKeepHeadMessages()
	contextKeepHeadSeen := false
	nextContextKeepTail := loadedContextKeepTailMessages()
	contextKeepTailSeen := false

	// dsh_fingerprint_neutralize: DSH 客户端指纹中和。默认开启；关闭后只保留
	// 品牌词改写，用于上游撤销该风控规则后的快速回退（见 keyword_neutralize.go）。
	nextDSHFingerprintNeutralize := dshFingerprintNeutralizeOn()

	// retry_on_4xx: per-request account-failover budget. Applied ONLY when
	// the key is present in config_yaml: a valid value is clamped to
	// [0, 10] and applied; an unparseable value resets to the default 10.
	// An absent key keeps the current budget so an unrelated reconfigure
	// never silently lifts a `retry_on_4xx: 0` kill switch.
	nextRetryOn4xx := retryOn4xxDefault
	retryOn4xxSeen := false

	cfgURL, cfgKey := "", ""
	// cpa_management_*：调用宿主管理 API 的地址与密钥，用于把禁用状态写进宿主
	// 路由真相源（见 cpa_disable_sync.go）。密钥留空时该通道整体不启用，
	// 禁用仍走原有的写盘路径。
	cfgCPAMgmtURL, cfgCPAMgmtKey := "", ""
	if len(raw) > 0 {
		var req struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &req); err == nil {
			lines := strings.Split(string(req.ConfigYAML), "\n")
			for i, line := range lines {
				line = strings.TrimSpace(line)
				line = normalizeConfigKeyLine(line)
				if strings.HasPrefix(line, "checkin_auto:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "checkin_auto:"))
					nextCheckinAuto = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "growth_auto:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "growth_auto:"))
					v = strings.Trim(v, "\"'")
					nextGrowthAuto = v == "true" || v == "1" || v == "yes" || v == "on"
				}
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
				if strings.HasPrefix(line, "failover_disable_min_count:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "failover_disable_min_count:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 1 {
						nextFailoverDisableMinCount = n
					}
				}
				if strings.HasPrefix(line, "failover_disable_enabled:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "failover_disable_enabled:"))
					v = strings.Trim(v, "\"'")
					nextFailoverDisableEnabled = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "scheduler_mode:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "scheduler_mode:"))
					v = strings.Trim(v, "\"'")
					if v == schedulerModeCredits {
						nextSchedulerMode = schedulerModeCredits
					} else if v == schedulerModeSession {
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
				if strings.HasPrefix(line, "credit_abundance_high:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "credit_abundance_high:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.ParseInt(v, 10, 64); err == nil {
						nextCreditAbundanceHigh = n
						if !creditAbundanceSeen {
							nextCreditAbundanceMedium, _ = loadedCreditAbundanceThresholds()
						}
						creditAbundanceSeen = true
					}
				}
				if strings.HasPrefix(line, "credit_abundance_medium:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "credit_abundance_medium:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.ParseInt(v, 10, 64); err == nil {
						nextCreditAbundanceMedium = n
						if !creditAbundanceSeen {
							nextCreditAbundanceHigh, _ = loadedCreditAbundanceThresholds()
						}
						creditAbundanceSeen = true
					}
				}
				if strings.HasPrefix(line, "low_credit_disable_below:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "low_credit_disable_below:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
						nextLowCreditDisableBelow = n
					}
				}
				if strings.HasPrefix(line, "rotation_enabled:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "rotation_enabled:"))
					v = strings.Trim(v, "\"'")
					nextRotationEnabled = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "rotation_serve_minutes:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "rotation_serve_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextRotationServeMinutes = n
					}
				}
				if strings.HasPrefix(line, "rotation_cooldown_minutes:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "rotation_cooldown_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextRotationCooldownMinutes = n
					}
				}
				if strings.HasPrefix(line, "rotation_idle_reset_minutes:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "rotation_idle_reset_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextRotationIdleResetMinutes = n
					}
				}
				if strings.HasPrefix(line, "slow_account_enabled:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_account_enabled:"))
					v = strings.Trim(v, "\"'")
					nextSlowAccountEnabled = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "dsh_fingerprint_neutralize:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "dsh_fingerprint_neutralize:"))
					v = strings.Trim(v, "\"'")
					nextDSHFingerprintNeutralize = v == "true" || v == "1" || v == "yes" || v == "on"
				}
				if strings.HasPrefix(line, "slow_ttft_ratio_x10:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_ttft_ratio_x10:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowTTFTRatioX10 = n
					}
				}
				if strings.HasPrefix(line, "slow_window_minutes:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_window_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowWindowMinutes = n
					}
				}
				if strings.HasPrefix(line, "slow_min_samples:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_samples:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowMinSamples = n
					}
				}
				if strings.HasPrefix(line, "slow_cooldown_minutes:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_cooldown_minutes:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						nextSlowCooldownMinutes = n
					}
				}
				if strings.HasPrefix(line, "slow_min_ttft_ms:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_ttft_ms:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextSlowMinTTFTMs = n
					}
				}
				if strings.HasPrefix(line, "slow_min_pool_size:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "slow_min_pool_size:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextSlowMinPoolSize = n
					}
				}
				if strings.HasPrefix(line, "context_char_budget:") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_char_budget:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						nextContextCharBudget = n
						contextBudgetSeen = true
					}
				}
				if strings.HasPrefix(line, "context_keep_head_messages:") {
					// 裁剪时始终保留的最前消息条数。首轮通常是 system 提示与核心需求。
					// <=0 忽略（保持当前值），避免误配成 0 把头部保留关掉。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_keep_head_messages:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil {
						nextContextKeepHead = n
						contextKeepHeadSeen = true
					}
				}
				if strings.HasPrefix(line, "context_keep_tail_messages:") {
					// 裁剪时始终保留的最近消息条数。最近几轮承载当前任务语境。
					// <=0 忽略（保持当前值），避免误配成 0 把尾部保留关掉。
					v := strings.TrimSpace(strings.TrimPrefix(line, "context_keep_tail_messages:"))
					v = strings.Trim(v, "\"'")
					if n, err := strconv.Atoi(v); err == nil {
						nextContextKeepTail = n
						contextKeepTailSeen = true
					}
				}
			if strings.HasPrefix(line, "retry_on_4xx:") {
				retryOn4xxSeen = true
				if n, ok := parseRetryOn4xxLine(line); ok {
					nextRetryOn4xx = clampRetryOn4xx(n)
				}
			}
			if strings.HasPrefix(line, "client_version:") {
				v := strings.TrimSpace(strings.TrimPrefix(line, "client_version:"))
				nextClientVersion = clientVersionFromConfig(strings.Trim(v, "\"'"))
			}
			if strings.HasPrefix(line, "models:") {
					// models 是 YAML 列表：整行冒号后的内容按 JSON 解析后
					// 交给 parseModelsConfig（显式配置优先于动态获取与
					// 静态默认，见 models.go）。
					// 兼容两种面板落盘形态：
					// ① 单行/多行 pretty-print JSON（`models: [...]` /
					//    `models: [\n  {...},\n  {...}\n]`）——按括号配对
					//    收集后续行直到闭合再整体解析；
					// ② 宿主把 JSON 数组序列化回 YAML block sequence
					//    （`models:` 换行逐行 `- key: value`）——回退到
					//    parseModelsYAMLBlock 按缩进收集条目。
					if j := strings.Index(line, ":"); j >= 0 {
						rest := strings.TrimSpace(line[j+1:])
						if v, ok := parseModelsValue(lines, i, rest); ok {
							parseModelsConfig(v)
						} else if v, ok := parseModelsYAMLBlock(lines, i+1, indentOf(lines[i])); ok {
							parseModelsConfig(v)
						}
					}
				}
			}
		}
	}

	// Apply each setting under its own lock — no nesting.
	checkinAutoMu.Lock()
	checkinAuto = nextCheckinAuto
	checkinAutoMu.Unlock()

	growthAutoMu.Lock()
	growthAuto = nextGrowthAuto
	growthAutoMu.Unlock()

	lifecycleAutoMu.Lock()
	lifecycleAuto = nextLifecycleAuto
	lifecycleAutoMu.Unlock()

	setFailoverEnabled(nextFailoverEnabled)

	setFailoverDisableMinCount(nextFailoverDisableMinCount)

	setFailoverDisableEnabled(nextFailoverDisableEnabled)

	schedulerModeMu.Lock()
	schedulerMode = nextSchedulerMode
	schedulerModeMu.Unlock()

	keepaliveAutoMu.Lock()
	keepaliveAuto = nextKeepaliveAuto
	keepaliveAutoMu.Unlock()

	minRoutableCreditsMu.Lock()
	minRoutableCredits = nextMinRoutableCredits
	minRoutableCreditsMu.Unlock()

	// 积分充裕度分档写回。只在配置里真的出现该键时才覆盖：缺键时保持当前值，
	// 让用户手工设过的阈值不会被一次无关重载重置。
	if creditAbundanceSeen {
		setCreditAbundanceThresholds(nextCreditAbundanceHigh, nextCreditAbundanceMedium)
	}

	// 两条阈值必须保持「禁用线 < 保活线」的合法关系：配反时以保活线为准，
	// 把禁用线压到它下面——宁可少禁几个号，也不能让「高于保活线却被禁用」
	// 这种自相矛盾的状态出现。
	if nextLowCreditDisableBelow > nextMinRoutableCredits && nextMinRoutableCredits > 0 {
		nextLowCreditDisableBelow = nextMinRoutableCredits
	}
	lowCreditDisableBelowMu.Lock()
	lowCreditDisableBelow = nextLowCreditDisableBelow
	lowCreditDisableBelowMu.Unlock()

	// 轮换配置写回。serve/cooldown 为 0 时 loadedRotationConfig 会把 enabled
	// 降级为 false，因此这里不需要额外校验，避免两处判断分叉。
	rotationEnabledMu.Lock()
	rotationEnabled = nextRotationEnabled
	rotationEnabledMu.Unlock()

	rotationConfigMu.Lock()
	rotationServeMinutes = nextRotationServeMinutes
	rotationCooldownMinutes = nextRotationCooldownMinutes
	rotationIdleResetMinutes = nextRotationIdleResetMinutes
	rotationConfigMu.Unlock()

	// 上下文预算写回。只在配置里真的出现该键时才覆盖：缺键时保持当前值，
	// 让「运维手工填 0 关闭裁剪」不会被一次无关的重载悄悄打开。
	if contextBudgetSeen {
		prevBudget := loadedContextCharBudget()
		setContextCharBudget(nextContextCharBudget)
		if prevBudget != nextContextCharBudget {
			log.Printf("[workbuddy] context budget applied: chars=%d (0 = 关闭裁剪)", nextContextCharBudget)
		}
	}

	// 头尾保留条数写回。同样只在配置里出现该键时才覆盖，<=0 的值由 setter 忽略。
	if contextKeepHeadSeen {
		prevHead := loadedContextKeepHeadMessages()
		setContextKeepHeadMessages(nextContextKeepHead)
		if prevHead != loadedContextKeepHeadMessages() {
			log.Printf("[workbuddy] context keep head applied: messages=%d", loadedContextKeepHeadMessages())
		}
	}
	if contextKeepTailSeen {
		prevTail := loadedContextKeepTailMessages()
		setContextKeepTailMessages(nextContextKeepTail)
		if prevTail != loadedContextKeepTailMessages() {
			log.Printf("[workbuddy] context keep tail applied: messages=%d", loadedContextKeepTailMessages())
		}
	}

	// 慢速冷却配置写回。窗口/样本数/冷却为 0 时 loadedSlowConfig 会把 enabled
	// 降级为 false，因此这里只拦截非正值，避免两处判断分叉。
	slowAccountEnabledMu.Lock()
	prevSlowEnabled := slowAccountEnabled
	slowAccountEnabled = nextSlowAccountEnabled
	slowAccountEnabledMu.Unlock()

	slowConfigMu.Lock()
	prevSlowRatio := slowTTFTRatioX10
	prevSlowWindow := slowWindowMinutes
	prevSlowMinSamples := slowMinSamples
	prevSlowCooldown := slowCooldownMinutes
	prevSlowMinTTFT := slowMinTTFTMs
	prevSlowMinPool := slowMinPoolSize
	slowTTFTRatioX10 = nextSlowTTFTRatioX10
	slowWindowMinutes = nextSlowWindowMinutes
	slowMinSamples = nextSlowMinSamples
	slowCooldownMinutes = nextSlowCooldownMinutes
	slowMinTTFTMs = nextSlowMinTTFTMs
	slowMinPoolSize = nextSlowMinPoolSize
	slowConfigMu.Unlock()

	// DSH 指纹中和开关写回。只在真正变化时留痕：这条日志是排查
	// 「规则是否被配置误关」的第一现场，但重载频繁，不能每次都打。
	prevDSHNeutralize := dshFingerprintNeutralizeOn()
	setDSHFingerprintNeutralize(nextDSHFingerprintNeutralize)
	if prevDSHNeutralize != nextDSHFingerprintNeutralize {
		log.Printf("[workbuddy] dsh fingerprint neutralize: enabled=%v", nextDSHFingerprintNeutralize)
	}

	// 配置变更留痕：慢速判定参数直接决定「哪些号被判慢」，线上误判的第一
	// 排查动作就是核对参数；没有这条日志时只能靠外部接口反推，且无法知道
	// 是谁在什么时候把阈值改成了多少。只在真正变化时打印，避免重载刷屏。
	if prevSlowEnabled != nextSlowAccountEnabled || prevSlowRatio != nextSlowTTFTRatioX10 ||
		prevSlowWindow != nextSlowWindowMinutes || prevSlowMinSamples != nextSlowMinSamples ||
		prevSlowCooldown != nextSlowCooldownMinutes || prevSlowMinTTFT != nextSlowMinTTFTMs ||
		prevSlowMinPool != nextSlowMinPoolSize {
		log.Printf("[workbuddy] slow config applied: enabled=%v ratio=%.1fx window=%dm min_samples=%d cooldown=%dm min_ttft=%dms min_pool=%d",
			nextSlowAccountEnabled, float64(nextSlowTTFTRatioX10)/10, nextSlowWindowMinutes,
			nextSlowMinSamples, nextSlowCooldownMinutes, nextSlowMinTTFTMs, nextSlowMinPoolSize)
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
		log.Printf("[workbuddy] cpa management sync %s (url=%s)", state, curURL)
	} else if nowConfigured {
		if curURL, _ := loadedCPAManagement(); curURL != prevCPAMgmtURL {
			log.Printf("[workbuddy] cpa management sync url changed: %s", curURL)
		}
	}

	// 客户端版本：先应用人工钉死值，再启动每日自动检查（钉死时自动更新会让位）。
	setPinnedClientVersion(nextClientVersion)
	startClientVersionUpdater()

	ensureScheduler()

	// Drop a non-blocking tick request so a freshly (re)configured plugin
	// refreshes the fleet immediately rather than after a full interval.
	// Reconfigure storms collapse onto one tick via requestWatchdogTick's
	// buffered chan cap 1.
	requestWatchdogTick()

	// Per-request retry-on-4xx budget: applied under its own lock so
	// executor loops reading it (loadedRetryOn4xx) stay atomic. Only when
	// the key was present — absent keeps the current budget (kill-switch
	// safety).
	if retryOn4xxSeen {
		setRetryOn4xx(nextRetryOn4xx)
	}

	// Shared usage feed for the standalone token-usage-tracker plugin.
	// Parses usage_feed_* fields from the same config_yaml. Non-fatal by
	// design: a failure only disables the feed, never chat.
	configureUsageFeed(raw)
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

// parseModelsYAMLBlock 解析宿主管理面板把 JSON 数组序列化回 YAML 的 block
// sequence 形态：
//
//	models:
//	  - context: 2000000
//	    id: hy4-preview
//	    max_tokens: 20000
//	    name: Hy4 preview
//	  - context: 2000000
//	    id: hy3
//
// 输出与 json.Unmarshal 到 []any 的产物同构（元素为 map[string]any，标量
// 字段转 int64/float64/bool/string/nil），可直接交给 parseModelsConfig。
// 无任何可识别条目时返回 ok=false（调用方保持现状）。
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

// normalizeConfigKeyLine 去除键名两端的引号，兼容宿主持久化产生的引号键形态。
// 宿主管理 API 写回配置时保留 YAML 引号样式（如 "checkin_auto": false），下发
// 插件的 config_yaml 会原样带引号；裸前缀匹配会静默忽略这类行，导致开关
// 无法生效（0.16.2 修复）。仅处理冒号前的键名，值部分原样保留。
// [参数] line：已 TrimSpace 的配置行。
// [返回] 键名去引号后的行；非引号键形态原样返回。
// 最近修改时间：2026-10-16 02:30:00 修复带引号键解析（0.16.2）
func normalizeConfigKeyLine(line string) string {
	// 1. 仅处理引号开头的键（YAML 引号键的唯一形态）
	if !strings.HasPrefix(line, "\"") && !strings.HasPrefix(line, "'") {
		return line
	}
	// 2. 定位键名闭合引号，且其后必须紧跟冒号才算键
	q := line[0]
	end := strings.IndexByte(line[1:], q)
	if end < 0 {
		return line
	}
	end++
	rest := line[end+1:]
	if !strings.HasPrefix(rest, ":") {
		return line
	}
	return line[1:end] + rest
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
