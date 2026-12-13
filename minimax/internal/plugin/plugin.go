package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
)

// ProviderID is the single provider key served by this plugin.
//
// 历史上这里是 "minimax"，与 CPA 原生 openai-compatibility 里常见的同名条目
// （name: "minimax"）撞车：宿主 sdk/cliproxy/service_executors.go 的
// hasNativeOpenAICompatExecutorConfig 只看两条，命中任一就为这个 provider 保留
// 原生 compat executor 并跳过插件 executor 的注册 ——
//   1. 凭据属性 Attributes["base_url"] 非空；
//   2. 属性/Provider 推导出的候选名与 config.yaml 里某条 openai-compatibility
//      的 name 相等。
// 因此本插件改用独立 provider 名，与原生条目彻底分开；对外模型前缀仍由
// config.DefaultModelPrefix（"minimax"）决定，客户端看到的模型名不变。
const ProviderID = "minimax-oauth"

// LegacyProviderID 是本插件 <= 0.2.19 写进凭据文件的 type/provider 值。
// 存量凭据（生产 4 个 OAuth 账号）里仍是它，ParseAuth 必须继续认，
// 否则改 ID 当刻这些账号会因 Handled=false 直接失效。
const LegacyProviderID = "minimax"

// pluginName is the identifier used for configuration and management routes.
// 本仓库迁移后插件 ID 统一为 minimax-provider（模型前缀仍为 minimax）。
const pluginName = "minimax-provider"

// pluginDisplayName is the human-readable name exposed in registration metadata.
const pluginDisplayName = "MiniMax"

// authIDPrefix starts stable auth IDs derived from the key digest.
const authIDPrefix = "minimax-key-"

// githubRepoURL satisfies the host's validPlugin gate (host.go
// validPlugin rejects empty Metadata.GitHubRepository).
//
// 取仓库根地址，不带插件子目录：宿主面板把它渲染成「插件仓库」链接，
// 而 github.com/luode0320/cpa-workbuddy-plugin/minimax 并不是一个仓库
// （实测 HTTP 404），会点开即 404。仓库内其余插件（copilot/coze/glm/
// workbuddy/traework 等 15 个）统一用这个根地址，本插件此前误把它与 Go
// module 路径 github.com/luode0320/cpa-workbuddy-plugin/minimax 混为一谈。
const githubRepoURL = "https://github.com/luode0320/cpa-workbuddy-plugin"

// pluginLogoURL 是面板与插件列表使用的图标地址。
// 与仓库内其它插件一致，改为本仓库自托管的 PNG（assets/icons 下），
// 不依赖第三方图床，避免外链失效或在宿主里显示空白。
const pluginLogoURL = "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/MiniMax.png"

// pluginVersion 由 main 包在启动时通过 SetVersion 注入（CI 用 -ldflags -X main.version 写入）。
var pluginVersion = "0.0.0-dev"

// SetVersion 由 main 包调用，保证注册元数据与面板展示的版本号一致。
// [参数] v：构建版本号，空值时不覆盖默认值。
func SetVersion(v string) {
	if trimmed := strings.TrimSpace(v); trimmed != "" {
		pluginVersion = trimmed
	}
}

// registerRefreshTimeout bounds ONLY the synchronous initial/reconfigure
// refreshOnce so a slow catalog cannot block host startup/reconfigure for a
// full request-timeout (default 5m). On expiry registration proceeds per
// FR-002 empty/stale semantics; the ticker retries at refresh-interval with
// the full request-timeout.
const registerRefreshTimeout = 10 * time.Second

// Manager owns dispatcher state (config snapshot, catalog manager, refresh
// loop) and routes every RPC method. Safe for concurrent HandleCall use.
type Manager struct {
	bridge *HostBridge // immutable after NewManager

	// lifeMu serializes whole register/reconfigure/shutdown sequences so
	// their stop-wait-install steps cannot interleave into orphaned tickers.
	lifeMu     sync.Mutex
	drainMu    sync.Mutex
	workMu     sync.Mutex
	work       sync.WaitGroup
	quiescing  bool
	workCtx    context.Context
	cancelWork context.CancelFunc

	mu       sync.RWMutex
	cfg      config.Config
	mgr      *catalog.Manager
	authDirs []string // Last host-reported credential directories; guarded by mu.
	// stop/done manage the one background refresh goroutine; both nil
	// when no loop is running.
	stop chan struct{}
	done chan struct{}
	// autoStop/autoDone 管理授权保活定时器，空闲时均为 nil。
	autoStop chan struct{}
	autoDone chan struct{}
	// snapshotStop/snapshotDone 管理面板快照落盘定时器，空闲时均为 nil。
	snapshotStop chan struct{}
	snapshotDone chan struct{}
	// creditStop/creditDone 管理积分耗尽自动禁用扫描任务，空闲时均为 nil。
	creditStop chan struct{}
	creditDone chan struct{}
}

// NewManager returns a dispatcher whose outbound traffic flows through bridge.
func NewManager(bridge *HostBridge) *Manager {
	return &Manager{bridge: bridge}
}

// HandleCall dispatches one RPC method and returns envelope bytes. Handler
// failures travel inside the envelope; a recovered panic becomes a
// "plugin_error" envelope so the host process never dies with us.
func (m *Manager) HandleCall(method string, request []byte) (resp []byte, err error) {
	debugTrace("handle method=%s request_bytes=%d", method, len(request))
	defer func() {
		// Defensive: host-boundary panics are goroutine-contained (see
		// HostBridge.callWithTimeout); this guards future handler bugs.
		if r := recover(); r != nil {
			resp = ErrEnvelope("plugin_error", fmt.Sprintf("internal error handling %s", method))
			err = nil
		}
	}()
	if method == pluginabi.MethodPluginRegister || method == pluginabi.MethodPluginReconfigure {
		m.resumeAfterQuiesce()
	}
	if method != pluginabi.MethodPluginShutdown && method != pluginabi.MethodPluginQuiesce {
		m.workMu.Lock()
		if m.quiescing {
			m.workMu.Unlock()
			return ErrEnvelope("plugin_quiescing", "plugin is stopping"), nil
		}
		m.initWorkContextLocked()
		m.work.Add(1)
		m.workMu.Unlock()
		defer m.work.Done()
	}
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return m.handleLifecycle(request)
	case pluginabi.MethodModelStatic:
		return m.handleModels()
	case pluginabi.MethodModelForAuth:
		return m.handleModelsForAuth(request)
	case pluginabi.MethodPluginQuiesce:
		return m.handleQuiesce(false)
	case pluginabi.MethodPluginShutdown:
		return m.handleShutdown()
	case pluginabi.MethodExecutorExecute:
		return m.handleExecute(request)
	case pluginabi.MethodExecutorExecuteStream:
		return m.handleExecuteStream(request)
	case pluginabi.MethodAuthIdentifier:
		return okEnvelope(map[string]string{"identifier": ProviderID}), nil
	case pluginabi.MethodAuthParse:
		var req pluginapi.AuthParseRequest
		if json.Unmarshal(request, &req) != nil {
			return ErrEnvelope("invalid_request", "malformed auth parse request body"), nil
		}
		m.mu.RLock()
		cfg := m.cfg
		m.mu.RUnlock()
		resp, err := (authProvider{cfg: cfg}).ParseAuth(context.Background(), req)
		if err != nil {
			return ErrEnvelope("auth_failure", err.Error()), nil
		}
		debugTrace("auth parse response provider=%s id=%s attr_api_key_present=%t storage_json_bytes=%d", resp.Auth.Provider, resp.Auth.ID, strings.TrimSpace(resp.Auth.Attributes["api_key"]) != "", len(resp.Auth.StorageJSON))
		return okEnvelope(resp), nil
	case pluginabi.MethodAuthLoginStart:
		var req struct {
			pluginapi.AuthLoginStartRequest
		}
		if json.Unmarshal(request, &req) != nil {
			return ErrEnvelope("invalid_request", "malformed auth login request body"), nil
		}
		// 区域优先级：请求 metadata.region（面板选择）> 显式配置 region > 国内版。
		region := ""
		if v, ok := req.Metadata["region"]; ok {
			region = strings.TrimSpace(fmt.Sprint(v))
		}
		m.mu.RLock()
		if region == "" {
			region = m.cfg.LoginRegion()
		}
		m.mu.RUnlock()
		startResp, startErr := m.startDeviceLogin(m.workContext(), region, m.hostDoFunc())
		if startErr != nil {
			return ErrEnvelope("auth_failure", startErr.Error()), nil
		}
		return okEnvelope(startResp), nil
	case pluginabi.MethodAuthLoginPoll:
		var req struct{ pluginapi.AuthLoginPollRequest }
		if json.Unmarshal(request, &req) != nil {
			return ErrEnvelope("invalid_request", "malformed auth poll request body"), nil
		}
		pollResp, pollErr := m.pollDeviceLogin(m.workContext(), req.State, m.hostDoFunc())
		if pollErr != nil {
			return ErrEnvelope("auth_failure", pollErr.Error()), nil
		}
		return okEnvelope(pollResp), nil
	case pluginabi.MethodAuthRefresh:
		var req struct{ pluginapi.AuthRefreshRequest }
		if json.Unmarshal(request, &req) != nil {
			return ErrEnvelope("invalid_request", "malformed auth refresh request body"), nil
		}
		resp, err := (authProvider{}).RefreshAuth(context.Background(), req.AuthRefreshRequest)
		if err != nil {
			return ErrEnvelope("auth_failure", err.Error()), nil
		}
		return okEnvelope(resp), nil
	case pluginabi.MethodQuotaIdentifier:
		return okEnvelope(map[string]string{"identifier": ProviderID}), nil
	case pluginabi.MethodQuotaDescribe:
		return okEnvelope(pluginapi.QuotaDescribeResponse{SupportedProviders: []string{ProviderID}, DisplayName: "MiniMax"}), nil
	case pluginabi.MethodQuotaFetch:
		var req struct {
			pluginapi.QuotaFetchRequest
			HostCallbackID string `json:"host_callback_id,omitempty"`
		}
		if json.Unmarshal(request, &req) != nil {
			return ErrEnvelope("invalid_request", "malformed quota request"), nil
		}
		result, err := m.FetchQuota(withHostCallbackScope(m.workContext(), req.HostCallbackID), req.QuotaFetchRequest)
		if err != nil {
			return ErrEnvelope("quota_failure", err.Error()), nil
		}
		return okEnvelope(result), nil
	case pluginabi.MethodQuotaReset:
		return ErrEnvelope("unsupported", "MiniMax does not support quota resets"), nil
	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(map[string]string{"identifier": ProviderID}), nil
	case pluginabi.MethodExecutorCountTokens:
		return m.handleCountTokens(request)
	case pluginabi.MethodManagementRegister:
		return m.handleManagementRegister(request)
	case pluginabi.MethodManagementHandle:
		return m.handleManagement(request)
	case pluginabi.MethodSchedulerPick:
		return m.handleSchedulerPick(request)
	case pluginabi.MethodExecutorHTTPRequest:
		return classEnvelope(&errclass.Error{
			Class:   errclass.ClassUnsupported,
			Message: fmt.Sprintf("%s endpoint is not supported by minimax", pluginabi.MethodExecutorHTTPRequest),
		}), nil
	default:
		return ErrEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// lifecycleRequest mirrors rpcLifecycleRequest: config_yaml is base64.
// The request's schema_version is decoded-and-ignored; registration echoes
// pluginabi.SchemaVersion.
type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

type capabilities struct {
	ModelProvider         bool                         `json:"model_provider"`
	AuthProvider          bool                         `json:"auth_provider"`
	Executor              bool                         `json:"executor"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope,omitempty"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
	QuotaProvider         bool                         `json:"quota_provider"`
	ManagementAPI         bool                         `json:"management_api"`
	// Scheduler 声明本插件接管宿主调度：按积分余额决定账号优先级。
	// 宿主全局只有一个调度槽，多插件同时声明时按 priority 排序取第一个。
	Scheduler bool `json:"scheduler"`
	// SchedulerAcrossPriorities 让宿主把全部 priority 档的候选交给调度器。
	// 不开的话宿主只下发最高档候选，积分排序会被 priority 分层挡住。
	SchedulerAcrossPriorities bool `json:"scheduler_across_priorities,omitempty"`
}

type registrationResult struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  capabilities       `json:"capabilities"`
}

// pluginConfigFields describes settings that management clients can discover
// through the registration metadata.
func pluginConfigFields() []pluginapi.ConfigField {
	return []pluginapi.ConfigField{
		{
			Name:        "api-keys",
			Type:        pluginapi.ConfigFieldTypeArray,
			Description: "MiniMax keys (`- value: ...`, optional `name`, `type: subscription|api`, `region: global|cn`, `base-url`, `priority`). Subscription (M Plan) keys default to priority 1 and API keys to 0, so plans are used first. Supports ${ENV_VAR} expansion.",
		},
		{
			Name:        "region",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Default region for keys without one: global (api.minimax.io) or cn (api.minimax.cn). Default: global.",
		},
		{
			Name:        "base-url",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Shared upstream host override. Defaults to the key region (global: https://api.minimax.io, cn: https://api.minimax.cn); api-keys[].base-url overrides it. A trailing /v1 or /anthropic is dropped.",
		},
		{
			Name:        "model-prefix",
			Type:        pluginapi.ConfigFieldTypeObject,
			Description: "Client-facing model ID prefix configuration (`enabled: bool`, `value: string`, default minimax).",
		},
		{
			Name:        "catalog",
			Type:        pluginapi.ConfigFieldTypeObject,
			Description: "Model discovery (`discover: bool`, `refresh-interval: string`, `stale-while-unavailable: bool`). Built-in models are always published.",
		},
		{Name: "models", Type: pluginapi.ConfigFieldTypeArray, Description: "Model declarations and metadata overrides using CPA provider fields: name, alias (published model name; the prefix still applies), display-name, max-context-length, input-modalities, output-modalities, thinking; plus description, max-tokens, and protocols (`chat-completions|messages|responses: {enabled, endpoint}`)."},
		{
			Name:        "protocols",
			Type:        pluginapi.ConfigFieldTypeObject,
			Description: "Endpoint paths for every model, keyed by protocol (`chat-completions|messages|responses: {endpoint: /path}`). Switch protocols per model under models[].protocols.",
		},
		{
			Name:        "quota",
			Type:        pluginapi.ConfigFieldTypeObject,
			Description: "Subscription usage query (`usage-count: remaining|used`, `endpoints: [paths]`). Default endpoints: /v1/token_plan/remains, then /v1/api/openplatform/coding_plan/remains.",
		},
		{
			Name:        "request-timeout",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Upstream request timeout: a whole non-streaming request, or opening a stream (default: 5m).",
		},
		{
			Name:        "stream-idle-timeout",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Max silence between upstream stream chunks; each chunk restarts it (default: 5m).",
		},
		{
			Name:        "max-stream-duration",
			Type:        pluginapi.ConfigFieldTypeString,
			Description: "Max lifetime of one stream, opening included (default: 1h).",
		},
		{
			Name:        "max-response-bytes",
			Type:        pluginapi.ConfigFieldTypeInteger,
			Description: "Max response size in bytes; streams count all chunks (default: 67108864).",
		},
		{
			Name:        "allow-http",
			Type:        pluginapi.ConfigFieldTypeBoolean,
			Description: "Allow plain http:// base URLs for local testing/mocking (default: false).",
		},
		{
			Name:        "low-credit-disable-below",
			Type:        pluginapi.ConfigFieldTypeNumber,
			Description: "Hard disable line: OAuth accounts whose credit balance is below this value are disabled on disk (default: 20). Must not be negative; must be <= credit-preserve-below.",
		},
		{
			Name:        "credit-preserve-below",
			Type:        pluginapi.ConfigFieldTypeNumber,
			Description: "Preserve line: accounts below this value but at or above the hard disable line stay routable but yield to healthy accounts during scheduling (default: 100). Must be >= low-credit-disable-below.",
		},
		{
			Name:        "credit-reenable-below",
			Type:        pluginapi.ConfigFieldTypeNumber,
			Description: "Re-enable hysteresis line: a disabled account is only restored once its credit reaches this value and a live probe succeeds (default: 100). Must be >= credit-preserve-below.",
		},
	}
}

func registrationEnvelope() []byte {
	formats := []string{"openai", "claude", "openai-response", "gemini"}
	return okEnvelope(registrationResult{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             pluginDisplayName,
			Version:          pluginVersion,
			Author:           "dillonzq",
			GitHubRepository: githubRepoURL,
			Logo:             pluginLogoURL,
			ConfigFields:     pluginConfigFields(),
		},
		Capabilities: capabilities{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    pluginapi.ExecutorModelScopeOAuth,
			ExecutorInputFormats:  formats,
			ExecutorOutputFormats: formats,
			QuotaProvider:         true,
			ManagementAPI:         true,
			Scheduler:             true,
			// 积分排序必须跨 priority 档才有意义：宿主默认只把最高 priority
			// 档的候选交给调度器，用户手工设的低 priority 账号永远看不到积分。
			SchedulerAcrossPriorities: true,
		},
	})
}

// handleLifecycle implements plugin.register / plugin.reconfigure: load
// config, refresh the catalog once, publish state, restart the refresh
// loop. Registration succeeds even when the initial refresh fails (FR-002).
func (m *Manager) handleLifecycle(request []byte) ([]byte, error) {
	var req lifecycleRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return ErrEnvelope("invalid_request", "malformed lifecycle request body"), nil
	}
	cfg, err := config.Load(req.ConfigYAML)
	if err != nil {
		debugTrace("lifecycle config_error=%s", err.Error())
		return ErrEnvelope("invalid_config", err.Error()), nil
	}
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	debugTrace("lifecycle config_loaded key_count=%d prefix_enabled=%t prefix=%s", len(cfg.APIKeys), cfg.ModelPrefix.Enabled, cfg.ModelPrefix.Value)
	ctx, cancel := context.WithTimeout(m.workContext(), registerRefreshTimeout)
	defer cancel()
	// An empty key list registers idle: no credential writes, discovery,
	// refresh loop or published models; adding keys later resumes them.
	configured := len(cfg.APIKeys) > 0
	if configured {
		if err := m.materializeAuthRecords(ctx, cfg); err != nil {
			return ErrEnvelope("auth_materialization_failed", err.Error()), nil
		}
	}
	// A nil *HostBridge must not enter the interface as a typed nil, or
	// catalog's nil-client guard never fires and Refresh panics inside Do.
	var client catalog.HostClient
	if m.bridge != nil {
		client = m.bridge
	}
	mgr := catalog.New(cfg, client)
	var refreshErr error
	if configured {
		refreshErr = refreshOnce(m.workContext(), mgr, m.bridge, registerRefreshTimeout, cfg)
	}
	debugTrace("lifecycle refresh_complete model_count=%d refresh_error=%t", len(mgr.Models()), refreshErr != nil)

	// Retire any running loop and wait for its exit outside m.mu: a mid-refresh
	// tick must never stall readers holding RLock (F4). lifeMu keeps the
	// stop-wait-install sequence atomic against other lifecycles.
	if oldDone := m.closeStop(); oldDone != nil {
		<-oldDone
	}
	if oldAutoDone := m.closeOAuthAutoTask(); oldAutoDone != nil {
		<-oldAutoDone
	}
	if oldSnapshotDone := m.closePanelSnapshotTask(); oldSnapshotDone != nil {
		<-oldSnapshotDone
	}
	if oldCreditDone := m.closeCreditDisableTask(); oldCreditDone != nil {
		<-oldCreditDone
	}

	m.mu.Lock()
	m.cfg = cfg
	// FR-002 stale-while-unavailable: a failed refresh must neither wipe a
	// non-empty previous snapshot nor keep the OLD manager, whose stored cfg
	// would pin the old base-url/catalog-url/protocols/prefix so ticks
	// fetched the old URL with the new config's keys forever (F5). The NEW
	// manager is adopted unconditionally; when a previous snapshot exists
	// AND the NEW config keeps stale-while-unavailable enabled, it is
	// seeded into the new one and rebuilt with the NEW config. Carry raw
	// entries even when the old config routed none of them, so the new
	// config can restore them during an outage. Under fail-closed
	// (stale-while-unavailable:false) no seed happens — same as the ticker
	// failure path — so a reconfigure during an outage serves nothing until
	// a refresh succeeds, honoring the operator's policy on BOTH paths.
	if refreshErr != nil && cfg.Catalog.StaleWhileUnavailable && m.mgr != nil {
		mgr.SeedFrom(m.mgr)
	}
	// Idle installs no catalog, so built-in and declared models are neither
	// published nor routable: execution and token counting fail before any
	// upstream request, including for manual records.
	m.mgr = nil
	if configured {
		m.mgr = mgr
	}
	stop, done := make(chan struct{}), make(chan struct{})
	m.stop, m.done = stop, done
	autoStop, autoDone := make(chan struct{}), make(chan struct{})
	m.autoStop, m.autoDone = autoStop, autoDone
	snapshotStop, snapshotDone := make(chan struct{}), make(chan struct{})
	m.snapshotStop, m.snapshotDone = snapshotStop, snapshotDone
	creditStop, creditDone := make(chan struct{}), make(chan struct{})
	m.creditStop, m.creditDone = creditStop, creditDone
	interval := cfg.Catalog.RefreshInterval
	m.mu.Unlock()

	// 1. 注册即载入磁盘快照，使面板首次打开直接读到持久化数据。
	ensurePanelCacheLoaded()
	m.startRefreshLoop(cfg, mgr, interval, stop, done)
	m.startOAuthAutoTask(autoStop, autoDone)
	m.startPanelSnapshotTask(snapshotStop, snapshotDone)
	m.startCreditDisableTask(creditStop, creditDone)
	// 2. 存量凭据的 provider 名迁移必须异步：它要经宿主 host.auth.save 回调
	// 重新解析并注册模型，同步执行会在宿主等待本次注册返回时反向回调插件。
	m.startLegacyAuthMigration()
	// Install the new membership first: a cleanup failure must not keep the
	// old configuration. Files left by a failed cleanup are retried on reload.
	cleanupCtx, cancelCleanup := context.WithTimeout(m.workContext(), registerRefreshTimeout)
	defer cancelCleanup()
	if err := m.cleanupAuthRecords(cleanupCtx, cfg); err != nil && m.bridge != nil {
		_ = m.bridge.Log("warn", "MiniMax credential cleanup incomplete; reload to retry and check the auth directory for *.minimax-cleanup-* files", map[string]any{"reason": err.Error()})
	}
	return registrationEnvelope(), nil
}

// materializeAuthRecords makes CPA-visible auth files idempotently. Existing
// records are discovered through CPA so their host-managed metadata is never
// overwritten. The full key digest is non-secret and independent of config
// ordering. Records of removed keys are deleted later by cleanupAuthRecords.
func (m *Manager) materializeAuthRecords(ctx context.Context, cfg config.Config) error {
	if m.bridge == nil {
		return nil
	}
	if err := m.bridge.waitAuthWrite(ctx); err != nil {
		return err
	}
	entries, err := m.bridge.AuthList(ctx)
	if err != nil {
		return fmt.Errorf("list existing auth records: %w", err)
	}
	m.rememberAuthDirs(entries)
	existing := make(map[string]struct{}, len(entries)*2)
	for _, entry := range entries {
		// Before the auth manager is ready, v8 lists disk files without IDs.
		// Recover identity from those host-reported paths to avoid duplicates
		// when a credential has a readable filename.
		if (isOwnProvider(entry.Provider) || isOwnProvider(entry.Type)) && !strings.HasPrefix(entry.ID, authIDPrefix) {
			// An unreadable record cannot be matched to a key; skip it rather
			// than fail registration, at worst saving one duplicate record.
			if key := readAuthRecordKey(entry.Path); key != "" {
				existing[credentialID(key)] = struct{}{}
			}
		}
		if name := strings.TrimSpace(entry.Name); name != "" {
			existing[name] = struct{}{}
		}
		if id := strings.TrimSpace(entry.ID); id != "" {
			existing[id] = struct{}{}
		}
	}
	for _, key := range cfg.APIKeys {
		id := credentialID(key.Value)
		name := id + ".json"
		if _, ok := existing[id]; ok {
			continue
		}
		if _, ok := existing[name]; ok {
			continue
		}
		label := accountLabel(cfg, key.Value, "", key)
		name = availableAuthName(label, existing)
		record, err := json.Marshal(authRecord{
			Type: ProviderID, ID: id, Label: label, APIKey: key.Value, Region: key.Region, KeyType: key.Type, BaseURL: key.BaseURL,
		})
		if err != nil {
			return fmt.Errorf("build auth record")
		}
		if err := m.bridge.AuthSave(ctx, pluginapi.HostAuthSaveRequest{
			Name: name, JSON: record,
		}); err != nil {
			return err
		}
		existing[id] = struct{}{}
		existing[name] = struct{}{}
		debugTrace("auth materialized id=%s file=%s", id, name)
	}
	return nil
}

// handleModels 实现 model.static：返回上一次成功的模型快照。
// keyless idle 不发布模型，保持既有空语义。
// [返回] 成功 envelope，空目录返回空列表。
// 最近修改时间：2026-12-11 18:10:00；改动原因：拆分 model.static 与 model.for_auth。
func (m *Manager) handleModels() ([]byte, error) {
	m.mu.RLock()
	mgr := m.mgr
	m.mu.RUnlock()
	var records []catalog.ModelRecord
	if mgr != nil {
		records = mgr.Models()
	}
	return okEnvelope(pluginapi.ModelResponse{Provider: ProviderID, Models: modelInfosFromRecords(records)}), nil
}

// handleModelsForAuth 实现 model.for_auth：按请求账号发布内置与声明模型，
// 宿主据此把模型登记到该 AuthID，原生「支持的模型」弹窗才有可选模型。
// [参数] request：宿主账号级模型请求（含 AuthID）。
// [返回] 成功 envelope；无 AuthID 时回退静态视图，解析失败时返回空列表。
// 最近修改时间：2026-12-11 19:00:00；改动原因：优先复用动态目录，keyless 时用已加载配置兜底供授权账号弹窗显示。
func (m *Manager) handleModelsForAuth(request []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return okEnvelope(pluginapi.ModelResponse{Provider: ProviderID, Models: []pluginapi.ModelInfo{}}), nil
	}
	if strings.TrimSpace(req.AuthID) == "" {
		return m.handleModels()
	}
	m.mu.RLock()
	mgr, cfg := m.mgr, m.cfg
	m.mu.RUnlock()
	// 有动态目录时沿用它；无 key 空闲状态下用已加载配置解析内置与声明模型，供授权账号弹窗显示。
	records := []catalog.ModelRecord{}
	if mgr != nil {
		records = mgr.Models()
	} else {
		records = catalog.New(cfg, nil).Models()
	}
	return okEnvelope(pluginapi.ModelResponse{Provider: ProviderID, Models: modelInfosFromRecords(records)}), nil
}

// modelInfosFromRecords 把归一化目录记录映射为宿主模型信息。
// [参数] records：可路由的目录记录，nil 表示无模型。
// [返回] 映射后的模型信息，始终返回非 nil 切片。
// 最近修改时间：2026-12-11 18:10:00；改动原因：从 handleModels 抽出供两条路径复用。
func modelInfosFromRecords(records []catalog.ModelRecord) []pluginapi.ModelInfo {
	models := make([]pluginapi.ModelInfo, 0, len(records))
	for _, rec := range records {
		models = append(models, pluginapi.ModelInfo{
			ID:                        rec.PublicID,
			Object:                    "model",
			OwnedBy:                   ProviderID,
			DisplayName:               rec.DisplayName,
			Description:               rec.Description,
			ContextLength:             rec.ContextLimit,
			MaxCompletionTokens:       rec.OutputLimit,
			SupportedInputModalities:  rec.InputModes,
			SupportedOutputModalities: rec.OutputModes,
			Thinking:                  rec.Thinking,
			UserDefined:               rec.UserDefined,
		})
	}
	return models
}

// Work admission and cancellation share one lock: after quiescing is set,
// no new producer can race a zero-count Wait. Async stream pumps transfer
// ownership before the admitted executor handler releases its count.
func (m *Manager) initWorkContextLocked() {
	if m.workCtx == nil {
		m.workCtx, m.cancelWork = context.WithCancel(context.Background())
	}
}
func (m *Manager) workContext() context.Context {
	m.workMu.Lock()
	defer m.workMu.Unlock()
	m.initWorkContextLocked()
	return m.workCtx
}

func (m *Manager) handleShutdown() ([]byte, error) { return m.handleQuiesce(true) }

// resumeAfterQuiesce re-admits work when the host registers a quiesced plugin
// again, which CPA does to roll back a failed hot reload. drainMu orders the
// reset after any in-progress quiesce has finished waiting for work.
func (m *Manager) resumeAfterQuiesce() {
	m.drainMu.Lock()
	defer m.drainMu.Unlock()
	m.workMu.Lock()
	defer m.workMu.Unlock()
	if m.quiescing {
		m.quiescing = false
		m.workCtx, m.cancelWork = nil, nil
	}
}

func (m *Manager) handleQuiesce(shutdown bool) ([]byte, error) {
	m.drainMu.Lock()
	defer m.drainMu.Unlock()
	m.workMu.Lock()
	m.initWorkContextLocked()
	m.quiescing = true
	m.cancelWork()
	m.workMu.Unlock()
	// Do not hold lifeMu while waiting: an admitted reconfigure may need it
	// to exit. Its HTTP operations already see the canceled work context.
	m.work.Wait()
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if done := m.closeStop(); done != nil {
		<-done
	}
	if autoDone := m.closeOAuthAutoTask(); autoDone != nil {
		<-autoDone
	}
	if snapshotDone := m.closePanelSnapshotTask(); snapshotDone != nil {
		<-snapshotDone
	}
	if creditDone := m.closeCreditDisableTask(); creditDone != nil {
		<-creditDone
	}
	if m.bridge != nil {
		// The host closes HTTP resources before shutdown. Never return over a
		// live FFI frame, even when a broken non-HTTP callback refuses to exit:
		// Unix frees host_api and dlclose's immediately after this export.
		m.bridge.inFlight.Wait()
	}
	if shutdown {
		m.mu.Lock()
		m.cfg, m.mgr = config.Config{}, nil
		m.mu.Unlock()
	}
	return okEnvelope(struct{}{}), nil
}

// readAuthRecordKey returns the trimmed api_key of a local auth file, or ""
// when the path is not absolute or the file is unreadable or has no key.
func readAuthRecordKey(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var record struct {
		APIKey string `json:"api_key"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return ""
	}
	return strings.TrimSpace(record.APIKey)
}

// startRefreshLoop spawns the single background ticker goroutine over the
// caller-supplied stop/done pair (already stored under m.mu) and the served
// catalog manager. The loop captures its own cfg/mgr/bridge snapshot so
// it never contends on m.mu; reconfigure swaps state and restarts the loop.
func (m *Manager) startRefreshLoop(cfg config.Config, mgr *catalog.Manager, interval time.Duration, stop, done chan struct{}) {
	if len(cfg.APIKeys) == 0 {
		close(done) // Idle: nothing to refresh without a discovery key.
		return
	}
	// F4: tick refresh contexts derive from stopCtx so close(stop) aborts
	// an in-flight Refresh immediately instead of leaving lifeMu held until
	// the old config's request-timeout expires. The watcher goroutine is
	// required because the loop body blocks inside refreshOnce while a tick
	// runs and cannot select on stop itself.
	stopCtx, cancel := context.WithCancel(m.workContext())
	go func() {
		<-stop
		cancel()
	}()
	go func() {
		ticker := time.NewTicker(interval)
		defer close(done)
		defer ticker.Stop()
		defer cancel()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				func() {
					defer func() {
						// CGO bridge calls can panic; a tick must never
						// take the host process down.
						if r := recover(); r != nil && m.bridge != nil {
							_ = m.bridge.Log("error", "catalog refresh panicked", nil)
						}
					}()
					refreshOnce(stopCtx, mgr, m.bridge, cfg.RequestTimeout, cfg)
				}()
			}
		}
	}()
}

// closeStop signals a running loop to exit and clears the stop/done pair.
// It returns the loop's done channel — nil when no loop was running — and
// the CALLER waits on it after this returns, never while holding m.mu (F4).
func (m *Manager) closeStop() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop == nil {
		return nil
	}
	done := m.done
	close(m.stop)
	m.stop, m.done = nil, nil
	return done
}

// refreshOnce runs one bounded catalog refresh. Catalog refresh is not a client
// request, so it uses the discovery key only (discoveryKey) and has no client
// selection, rotation, cooldown, or retry state. parent bounds-and-cancels
// the attempt: the lifecycle path passes the manager work context plus
// registerRefreshTimeout; ticker ticks pass the loop's stop-derived context
// plus the full request-timeout, so close(stop) aborts an in-flight tick
// (F4). On failure it logs a warn via host.log — error text is a redacted
// category label from the catalog package, never key material (FR-011).
func refreshOnce(parent context.Context, mgr *catalog.Manager, bridge *HostBridge, timeout time.Duration, cfg config.Config) error {
	// Fallback: configured materialization input is catalog-only; CPA client
	// authentication remains owned by its AuthProvider and CPA.
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	key := discoveryKey(cfg)
	err := mgr.Refresh(ctx, cfg.UpstreamBaseURL(key), key.Value)
	if err != nil {
		if bridge != nil {
			_ = bridge.Log("warn", "catalog refresh failed", map[string]any{"error": err.Error()})
		}
		return err
	}
	// FR-010: surface normalization diagnostics with the post-refresh log.
	warnings := mgr.Warnings()
	if bridge == nil {
		return nil
	}
	if uns := mgr.Unsupported(); len(uns) > 0 {
		parts := make([]string, len(uns))
		for i, u := range uns {
			parts[i] = fmt.Sprintf("%q: %s", u.UpstreamID, u.Reason)
		}
		fields := map[string]any{"models": strings.Join(parts, ", ")}
		if len(warnings) > 0 {
			fields["warnings"] = strings.Join(warnings, "; ")
		}
		_ = bridge.Log("warn", "unsupported models excluded from routable catalog", fields)
	} else if len(warnings) > 0 {
		_ = bridge.Log("warn", "catalog normalization warnings",
			map[string]any{"warnings": strings.Join(warnings, "; ")})
	}
	return nil
}

func okEnvelope(result any) []byte {
	raw, _ := json.Marshal(result)
	out, _ := json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
	return out
}

func ErrEnvelope(code, message string) []byte {
	out, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: &pluginabi.Error{Code: code, Message: message}})
	return out
}

// Use a readable filename because management clients may show it instead of Label.
func availableAuthName(label string, existing map[string]struct{}) string {
	base := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, label)
	base = strings.Trim(base, "-")
	if base == "" {
		base = "MiniMax"
	}
	runes := []rune(base)
	if len(runes) > 80 {
		base = string(runes[:80])
	}
	// Device basenames remain reserved when followed by .json on Windows.
	// Escape on all platforms so credential names stay portable.
	if isWindowsDeviceName(base) {
		base = "MiniMax-" + base
	}
	name := base + ".json"
	for n := 2; ; n++ {
		collision := false
		for existingName := range existing {
			if strings.EqualFold(name, existingName) {
				collision = true
				break
			}
		}
		if !collision {
			return name
		}
		name = fmt.Sprintf("%s-%d.json", base, n)
	}
}

// base has already been sanitized: no dots, spaces, or superscript digits.
// https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file
func isWindowsDeviceName(base string) bool {
	upper := strings.ToUpper(base)
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(upper) == 4 && (upper[:3] == "COM" || upper[:3] == "LPT") && upper[3] >= '1' && upper[3] <= '9'
}

// discoveryKey picks the key for model discovery: the first pay-as-you-go
// key, whose access to /v1/models is documented, else the first key.
func discoveryKey(cfg config.Config) config.APIKey {
	for _, key := range cfg.APIKeys {
		if key.Type == config.KeyTypeAPI {
			return key
		}
	}
	return cfg.APIKeys[0]
}
