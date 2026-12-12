package main

import (
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// providerName is the plugin id and the value CPA shows in /v1/models.
	providerName = "lobster-provider"
	// authFilePrefix is deliberately decoupled from providerName: auth files are
	// named "<prefix><uid>.json" and filtered by this exact prefix. Deriving it
	// from providerName would silently strand every credential after a rename.
	authFilePrefix = "lobster-"

	pluginVersion = "0.4.1"
	pluginRepo    = "https://github.com/luode0320/cpa-workbuddy-plugin"
	// defaultNoteRefreshJitterPct is the per-account spread applied to the
	// background note refresh cadence when note_refresh_jitter_percent is unset.
	defaultNoteRefreshJitterPct = 20
	defaultUpstreamBase         = "https://lobsterai-server.youdao.com"
	defaultLoginPortal          = "https://lobsterai.youdao.com"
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
	// legacyDefaultChromeVersion is kept only so the test that guards the old
	// synthesised UA can assert it is gone; nothing sends it any more.
	// (found as Chrome/159.0.8154.6 in its renderer assets).
	legacyDefaultChromeVersion = "159.0.8154.6"
	// defaultCallbackPort is fixed (not random) so a container deployment can
	// publish the loopback port; 0 keeps the historical random-port behaviour.
	defaultCallbackPort     = 0
	defaultCallbackBindHost = "127.0.0.1"
	// defaultRefreshIntervalSecs is the host-side renewal cadence. 8h leaves ~90
	// retry slots inside the ~30 day access token lifetime, so a run of failed
	// renewals still recovers long before the token expires.
	defaultRefreshIntervalSecs = 8 * 60 * 60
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
	// NoteRefreshMin is the background credit-note refresh cadence in minutes.
	// Unset defaults to 180; 0 disables the background refresher. Kept separate
	// from quota_refresh_minutes so the manual refresh cache TTL and the
	// upstream-traffic cadence can be tuned independently.
	NoteRefreshMin *int `yaml:"note_refresh_minutes"`
	// NoteRefreshJitterPct is the random spread applied per account, as a
	// percentage of the cadence (default 20). Negative disables the spread.
	NoteRefreshJitterPct *int `yaml:"note_refresh_jitter_percent"`
	// NoteRefreshRetryMin is the first back-off step for an account whose last
	// refresh failed (default 30, floor 5). It doubles per consecutive failure
	// up to the configured cadence.
	NoteRefreshRetryMin *int `yaml:"note_refresh_retry_minutes"`
	// ModelRefreshMin is the model-catalog refresh cadence in minutes. Unset
	// uses the historical one hour; 0 pins the plugin to the static table and
	// never polls the catalog. Sub-hour values are only useful for debugging a
	// catalog change and are clamped to modelRefreshFloor.
	ModelRefreshMin *int  `yaml:"model_refresh_minutes"`
	CheckinAuto     *bool `yaml:"checkin_auto"`
	CheckinInterval *int  `yaml:"checkin_interval_minutes"`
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

// userAgent returns the outbound User-Agent, or "" when none should be sent.
//
// The default is empty on purpose. An earlier build synthesised an
// Electron-shaped UA from the values this plugin could observe (package name,
// app version, Chromium build) and left the Electron token out because it could
// not be verified. That shape does not exist in the wild: a real Electron UA
// always carries Electron/<version>, so the string identified the caller as a
// hand-assembled client more loudly than an absent header would. No upstream
// evidence shows the identity headers are checked at all, so the risk-minimal
// side is the neutral one: send nothing unless user_agent pins a captured value.
func (c featureConfig) userAgent() string {
	return strings.TrimSpace(c.UserAgent)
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
		return 480
	}
	if *c.CheckinInterval < 5 {
		return 5
	}
	return *c.CheckinInterval
}

// quotaRefreshMinutes is the manual "refresh credits" cache TTL used by the
// management endpoints (/accounts without refresh=1, /credits). It no longer
// drives anything upstream: the background note refresher has its own cadence
// (noteRefreshMinutes) and only calls upstream when the stored note disagrees
// with the last observed balance.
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

// noteRefreshMinutes is the background credit-note refresh cadence.
//
// It is deliberately sparser than quotaRefreshMinutes: every tick that reaches
// upstream is a credentialed GET /api/user/profile-summary per account, and
// steady periodic credentialed traffic is exactly the pattern upstream abuse
// controls watch (see CHANGELOG 0.4.0). An unset value defaults to 180 minutes;
// 0 or a negative value disables the background refresher entirely.
func (c featureConfig) noteRefreshMinutes() int {
	if c.NoteRefreshMin == nil {
		return 180
	}
	if *c.NoteRefreshMin <= 0 {
		return 0
	}
	return *c.NoteRefreshMin
}

// noteRefreshJitter returns the per-account random spread applied to the
// background cadence. Accounts refreshed in lockstep produce one synchronized
// burst every interval, which is far more recognisable than the same requests
// spread out. An unset value defaults to 20% of the cadence; a negative value
// disables the spread.
func (c featureConfig) noteRefreshJitter() time.Duration {
	base := time.Duration(c.noteRefreshMinutes()) * time.Minute
	if base <= 0 {
		return 0
	}
	pct := defaultNoteRefreshJitterPct
	if c.NoteRefreshJitterPct != nil {
		if *c.NoteRefreshJitterPct < 0 {
			return 0
		}
		pct = *c.NoteRefreshJitterPct
	}
	if pct > 100 {
		pct = 100
	}
	return time.Duration(float64(base) * float64(pct) / 100.0)
}

// noteRefreshRetryMinutes is the first back-off step after a failed account.
func (c featureConfig) noteRefreshRetryMinutes() int {
	if c.NoteRefreshRetryMin == nil {
		return 30
	}
	if *c.NoteRefreshRetryMin < 5 {
		return 5
	}
	return *c.NoteRefreshRetryMin
}
