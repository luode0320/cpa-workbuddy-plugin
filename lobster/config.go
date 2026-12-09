package main

import (
	"fmt"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	// providerName is the plugin id and the value CPA shows in /v1/models.
	providerName = "lobster-provider"
	// authFilePrefix is deliberately decoupled from providerName: auth files are
	// named "<prefix><uid>.json" and filtered by this exact prefix. Deriving it
	// from providerName would silently strand every credential after a rename.
	authFilePrefix = "lobster-"

	pluginVersion       = "0.3.0"
	pluginRepo          = "https://github.com/luode0320/cpa-workbuddy-plugin"
	defaultUpstreamBase = "https://lobsterai-server.youdao.com"
	defaultLoginPortal  = "https://lobsterai.youdao.com"
	// defaultClientVersion must track a build the portal still ships. The
	// official client is published at codown.youdao.com/lobsterai/official; the
	// 2026.11.30 package reports this exact string via app.getVersion().
	defaultClientVersion = "2026.11.30"
	// clientCapabilitiesHdr mirrors the desktop client capability bundle, read
	// verbatim from dist-electron/main.js of the 2026.11.30 build:
	//   ["virtual-models-v1", "kimi-k3-agentic-v1", "thinking-level-control-v1",
	//    "upstream-error-details-v1", "context-window-selection-v1"].join(",")
	// It is an attestation list, not a feature flag: sending a single stale token
	// marks the caller as a non-official client and can gate upstream behaviour.
	clientCapabilitiesHdr = "virtual-models-v1,kimi-k3-agentic-v1,thinking-level-control-v1,upstream-error-details-v1,context-window-selection-v1"
	// defaultChromeVersion is the Chromium build bundled by the official client
	// (found as Chrome/159.0.8154.6 in its renderer assets).
	defaultChromeVersion = "159.0.8154.6"
	// defaultCallbackPort is fixed (not random) so a container deployment can
	// publish the loopback port; 0 keeps the historical random-port behaviour.
	defaultCallbackPort     = 0
	defaultCallbackBindHost = "127.0.0.1"
	// defaultRefreshIntervalSecs is the host-side renewal cadence. 24h leaves 29
	// retry slots inside the ~30 day access token lifetime, so a run of failed
	// renewals still recovers long before the token expires.
	defaultRefreshIntervalSecs = 24 * 60 * 60
	// minRefreshIntervalSecs rejects pathological configs that would make the
	// host hammer the upstream refresh endpoint.
	minRefreshIntervalSecs = 300
)

// featureConfig is the plugin-owned slice of plugins.configs.lobster-provider.
type featureConfig struct {
	UpstreamBase  string `yaml:"upstream_base"`
	LoginPortal   string `yaml:"login_portal"`
	ClientVersion string `yaml:"client_version"`
	// ClientCapabilities overrides the X-LobsterAI-Client-Capabilities
	// attestation. Empty means "use the bundle captured from the official
	// client"; the field exists so a future client release can be matched
	// without shipping a new plugin build.
	ClientCapabilities string `yaml:"client_capabilities"`
	// UserAgent overrides the outbound User-Agent. Empty means "derive the
	// Electron-style UA from client_version".
	UserAgent       string `yaml:"user_agent"`
	ProxyURL        string `yaml:"proxy_url"`
	ForceStream     *bool  `yaml:"force_stream"`
	RefreshSkew     string `yaml:"refresh_skew"`
	QuotaCacheSecs  int    `yaml:"quota_cache_seconds"`
	QuotaRefreshMin *int   `yaml:"quota_refresh_minutes"`
	CheckinAuto     *bool  `yaml:"checkin_auto"`
	CheckinInterval *int   `yaml:"checkin_interval_minutes"`
	// RefreshIntervalSecs is the renewal cadence handed to the host as
	// metadata["refresh_interval_seconds"]. The host's auto-refresh loop needs
	// this key to schedule a credential at all: lobster is not in the host's
	// refreshLeadFactories and exposes no RefreshEvaluator, so with the key
	// missing the credential is dropped from the refresh heap after its one-shot
	// NextRefreshAfter elapses and never gets refreshed again. Defaults to 24h;
	// values below the 300s floor are clamped up.
	RefreshIntervalSecs *int `yaml:"refresh_interval_seconds"`
	// CallbackPort / CallbackBindHost control the OAuth loopback listener.
	// Inside a container the default 127.0.0.1 is unreachable from the host
	// browser, so deployments set callback_bind_host: "0.0.0.0" plus a fixed
	// callback_port and publish that port in docker-compose.
	CallbackPort     int    `yaml:"callback_port"`
	CallbackBindHost string `yaml:"callback_bind_host"`
	// ExcludeModels hides (and refuses) specific upstream model ids so client
	// traffic that happens to request them cannot silently spend LobsterAI
	// credits. Supports an exact id or a trailing "*" prefix match.
	ExcludeModels []string `yaml:"exclude_models"`
	// AliasModels registers the listed upstream model ids under
	// "<alias_prefix><id>" instead of their bare id, so the bare id stays owned
	// by whichever other provider also serves it. The executor maps the alias
	// back to the real upstream id before forwarding.
	AliasModels    []string `yaml:"alias_models"`
	AliasPrefix    string   `yaml:"alias_prefix"`
	ModelCacheSecs int      `yaml:"model_cache_seconds"`
}

var (
	cfgMu      sync.RWMutex
	activeCfg  = defaultFeatureConfig()
	loginState sync.Map // state -> *loginSession
)

func defaultFeatureConfig() featureConfig {
	return featureConfig{
		UpstreamBase:     defaultUpstreamBase,
		LoginPortal:      defaultLoginPortal,
		ClientVersion:    defaultClientVersion,
		ForceStream:      boolPtr(true),
		CallbackPort:     defaultCallbackPort,
		CallbackBindHost: defaultCallbackBindHost,
	}
}

func boolPtr(v bool) *bool { return &v }

// loadConfig parses the plugin-owned configuration delivered on plugin.register
// and plugin.reconfigure. An unparsable document keeps the previous settings.
func loadConfig(raw []byte) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	next := featureConfig{}
	if err := yaml.Unmarshal(raw, &next); err != nil {
		logWarn("config parse failed, keeping previous configuration", map[string]any{"error": err.Error()})
		return
	}
	cfgMu.Lock()
	activeCfg = next
	cfgMu.Unlock()
	logInfo("plugin config loaded", map[string]any{
		"raw_bytes":      len(raw),
		"upstream_base":  next.upstreamBase(),
		"client_version": next.clientVersion(),
		"exclude_models": next.ExcludeModels,
		"checkin_auto":   next.checkinAuto(),
		"quota_minutes":  next.quotaRefreshMinutes(),
		"refresh_secs":   next.refreshIntervalSeconds(),
		"callback":       next.callbackBindHost(),
	})
}

// modelExcluded reports whether the model id must not be served by this plugin.
func modelExcluded(model string) bool {
	model = strings.TrimSpace(strings.ToLower(model))
	if model == "" {
		return false
	}
	for _, rule := range currentConfig().ExcludeModels {
		rule = strings.TrimSpace(strings.ToLower(rule))
		if rule == "" {
			continue
		}
		if strings.HasSuffix(rule, "*") {
			if strings.HasPrefix(model, strings.TrimSuffix(rule, "*")) {
				return true
			}
			continue
		}
		if model == rule {
			return true
		}
	}
	return false
}

// aliasFor returns the client-visible id for an upstream model, or the model
// itself when it is not aliased.
func aliasFor(model string) string {
	if !aliasableModel(model) {
		return model
	}
	return currentConfig().aliasPrefix() + model
}

// resolveUpstreamModel reverses aliasFor: a client-visible alias maps back to
// the real upstream model id.
func resolveUpstreamModel(model string) string {
	model = strings.TrimSpace(model)
	prefix := currentConfig().aliasPrefix()
	if prefix == "" || !strings.HasPrefix(model, prefix) {
		return model
	}
	base := strings.TrimPrefix(model, prefix)
	if aliasableModel(base) {
		return base
	}
	return model
}

func aliasableModel(model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	for _, m := range currentConfig().AliasModels {
		if strings.EqualFold(strings.TrimSpace(m), model) {
			return true
		}
	}
	return false
}

func (c featureConfig) aliasPrefix() string {
	if v := strings.TrimSpace(c.AliasPrefix); v != "" {
		return v
	}
	return "lobster-"
}

func currentConfig() featureConfig {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return activeCfg
}

// refreshIntervalSeconds is the renewal cadence advertised to the host through
// credential metadata. It must stay comfortably below the upstream access token
// lifetime so a few consecutive failures still land before expiry.
func refreshIntervalSeconds() int {
	return currentConfig().refreshIntervalSeconds()
}

func (c featureConfig) refreshIntervalSeconds() int {
	if c.RefreshIntervalSecs == nil {
		return defaultRefreshIntervalSecs
	}
	if *c.RefreshIntervalSecs < minRefreshIntervalSecs {
		return minRefreshIntervalSecs
	}
	return *c.RefreshIntervalSecs
}

func (c featureConfig) upstreamBase() string {
	if v := strings.TrimSpace(c.UpstreamBase); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultUpstreamBase
}

func (c featureConfig) loginPortal() string {
	if v := strings.TrimSpace(c.LoginPortal); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultLoginPortal
}

func (c featureConfig) clientVersion() string {
	if v := strings.TrimSpace(c.ClientVersion); v != "" {
		return v
	}
	return defaultClientVersion
}

// clientCapabilities returns the X-LobsterAI-Client-Capabilities value. The
// official client sends a comma-joined bundle; a subset is a detectable
// deviation, so the default reproduces the captured list verbatim.
func (c featureConfig) clientCapabilities() string {
	if v := strings.TrimSpace(c.ClientCapabilities); v != "" {
		return v
	}
	return clientCapabilitiesHdr
}

// userAgent returns the outbound User-Agent. The official client never sets one,
// so Electron's default applies:
//
//	Mozilla/5.0 (<os>) AppleWebKit/537.36 (KHTML, like Gecko)
//	<package name>/<app version> Chrome/<chromium> Electron/<electron> Safari/537.36
//
// We reproduce that shape with the values we can verify from the shipped package
// (name "lobsterai", app version, Chromium build). The Electron token is omitted
// rather than invented: an unknown-but-plausible Electron version is a worse
// signal than a missing one, and user_agent can pin it exactly once captured.
func (c featureConfig) userAgent() string {
	if v := strings.TrimSpace(c.UserAgent); v != "" {
		return v
	}
	return fmt.Sprintf(
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) lobsterai/%s Chrome/%s Safari/537.36",
		c.clientVersion(), defaultChromeVersion,
	)
}

func (c featureConfig) forceStream() bool {
	if c.ForceStream == nil {
		return true
	}
	return *c.ForceStream
}

func (c featureConfig) proxyURL() string {
	return strings.TrimSpace(c.ProxyURL)
}

// callbackBindHost defaults to loopback. Container deployments override it to
// 0.0.0.0 so the published port reaches the listener.
func (c featureConfig) callbackBindHost() string {
	if v := strings.TrimSpace(c.CallbackBindHost); v != "" {
		return v
	}
	return defaultCallbackBindHost
}

// callbackPort returns the fixed OAuth callback port, or 0 for a random port.
func (c featureConfig) callbackPort() int {
	if c.CallbackPort < 0 || c.CallbackPort > 65535 {
		return 0
	}
	return c.CallbackPort
}

// setCheckinAuto flips the auto check-in switch and persists it to the plugin
// state document. config.yaml is not rewritten (the host owns that file and
// would restore its value on the next reconfigure); the persisted switch is
// applied on top of it by applyPersistedState.
func setCheckinAuto(enabled bool) {
	cfgMu.Lock()
	activeCfg.CheckinAuto = boolPtr(enabled)
	cfgMu.Unlock()
	persistCheckinAuto(enabled)
	logInfo("auto check-in toggled", map[string]any{"enabled": enabled})
}

// checkinAuto reports whether the background daily check-in is enabled.
// Unset defaults to enabled; 0/false disables it.
func (c featureConfig) checkinAuto() bool {
	if c.CheckinAuto == nil {
		return true
	}
	return *c.CheckinAuto
}

// checkinIntervalMinutes is the retry cadence while today's reward is unclaimed.
func (c featureConfig) checkinIntervalMinutes() int {
	if c.CheckinInterval == nil {
		return 30
	}
	if *c.CheckinInterval < 5 {
		return 5
	}
	return *c.CheckinInterval
}

// quotaRefreshMinutes is the background credit-note refresh cadence.
// An unset value defaults to 30 minutes; 0 or a negative value disables it.
func (c featureConfig) quotaRefreshMinutes() int {
	if c.QuotaRefreshMin == nil {
		return 30
	}
	if *c.QuotaRefreshMin <= 0 {
		return 0
	}
	return *c.QuotaRefreshMin
}
