// Package config loads and validates the minimax plugin configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/modelmeta"

	"gopkg.in/yaml.v3"
)

// Regions served by MiniMax. Keys only work against their own region.
const (
	RegionGlobal = "global"
	RegionCN     = "cn"
)

// Credential types. A subscription key belongs to an M Plan (formerly Coding
// Plan / Token Plan); an API key is billed pay-as-you-go from the balance.
const (
	KeyTypeSubscription = "subscription"
	KeyTypeAPI          = "api"
	// KeyTypeOAuth 是 OAuth 设备码登录授权账号；这类账号没有 API Key，
	// 凭 access_token 走签到等授权接口，不参与 API Key 转发。
	KeyTypeOAuth = "oauth"
)

// Usage-count semantics for the subscription remains endpoint. MiniMax
// acknowledged that current_*_usage_count reports the remaining count.
const (
	UsageCountRemaining = "remaining"
	UsageCountUsed      = "used"
)

// Defaults.
const (
	DefaultRegion           = RegionGlobal
	DefaultGlobalBaseURL    = "https://api.minimax.io"
	DefaultCNBaseURL        = "https://api.minimax.cn"
	DefaultModelPrefix      = "minimax"
	DefaultRefreshInterval  = 15 * time.Minute
	DefaultRequestTimeout   = 5 * time.Minute
	DefaultStreamIdle       = 5 * time.Minute
	DefaultMaxStream        = time.Hour
	DefaultMaxResponseBytes = int64(67108864) // 64 MiB
	// DefaultLowCreditDisableBelow 是硬禁用线默认值（20 点）。
	//
	// 取 20 而不是用户提的 100：2026-12-13 生产取证显示 49 个账号里 32 个
	// 余额已归零、只剩 16 个可用，池容量极小。硬禁用线抬到 100 会直接移除
	// 全部可用账号，造成无可用账号与 503。
	DefaultLowCreditDisableBelow = 20.0
	// DefaultCreditPreserveBelow 是保活线默认值（100 点）。
	//
	// 它承载用户「积分低于 100 就提前禁用」的意图，落点是降权让位而不是
	// 踢出池：低于该线的账号仍可路由，但正常档候选存在时整体让位。
	DefaultCreditPreserveBelow = 100.0
	// DefaultCreditReenableBelow 是恢复滞回线默认值（100 点）。
	//
	// 与保活线同值：签到每日可补 400~1000 积分（生产实测领取后余额由 0
	// 变 1000），回升到 100 是可达的；同时它与硬禁用线 20 形成回差，
	// 消除「刚被停用 → 下一轮立刻恢复 → 再 402 → 再停用」的振荡。
	DefaultCreditReenableBelow = 100.0
	// SubscriptionKeyPrefix is the observed M Plan key prefix. It only
	// decides the default type; an explicit type always wins.
	SubscriptionKeyPrefix = "sk-cp-"
)

// DefaultQuotaEndpoints are tried in order for subscription usage.
var DefaultQuotaEndpoints = []string{"/v1/token_plan/remains", "/v1/api/openplatform/coding_plan/remains"}

// DefaultPriority ranks subscription keys above pay-as-you-go keys, so CPA
// spends plan usage first and falls back to the balance while plans cool down.
var DefaultPriority = map[string]int{KeyTypeSubscription: 1, KeyTypeAPI: 0, KeyTypeOAuth: 0}

type ModelPrefix struct {
	Enabled bool
	Value   string
}

// APIKey is one configured credential. Type and Region are always resolved.
type APIKey struct {
	Name     string
	Value    string
	Type     string
	Region   string
	BaseURL  string // optional per-key override
	Priority int
}

type Catalog struct {
	Discover              bool
	RefreshInterval       time.Duration
	StaleWhileUnavailable bool
}

type Quota struct {
	UsageCount string
	Endpoints  []string
}

type Config struct {
	Models           []ModelOverride
	Region           string
	BaseURL          string
	regionExplicit   bool // 区分显式配置的 region 与默认值
	baseURLDefaulted bool // distinguish a region-derived default from a shared override
	ModelPrefix      ModelPrefix
	APIKeys          []APIKey
	Catalog          Catalog
	Protocols        map[string]ProtocolOverride // endpoints for every model; switches live on models
	Quota            Quota
	AllowHTTP        bool
	// RequestTimeout bounds a whole non-streaming request, or a stream's
	// opening until the upstream event stream is confirmed, error bodies
	// included.
	RequestTimeout time.Duration
	// StreamIdleTimeout bounds the silence between upstream stream chunks;
	// each chunk restarts it.
	StreamIdleTimeout time.Duration
	// MaxStreamDuration bounds one stream's whole lifetime, opening included.
	MaxStreamDuration time.Duration
	MaxResponseBytes  int64
	// LowCreditDisableBelow 是硬禁用线：积分低于该值写盘停用账号。
	// nil 表示「未配置」，回落到 DefaultLowCreditDisableBelow。
	LowCreditDisableBelow *float64
	// CreditPreserveBelow 是保活线：低于该值但不低于硬禁用线的账号降权让位。
	// nil 表示「未配置」。
	CreditPreserveBelow *float64
	// CreditReenableBelow 是恢复滞回线：被停用账号须回升到该值以上才恢复。
	// nil 表示「未配置」。
	CreditReenableBelow *float64
}

type ModelOverride struct {
	Name string `yaml:"name"`
	// Alias replaces the upstream name in the published model ID; the
	// model prefix still applies. Requests still send Name upstream.
	Alias string `yaml:"alias"`
	// Protocols patches the built-in protocol set, keyed by protocol: an
	// entry switches its protocol on unless Enabled is false, and a
	// non-empty Endpoint overrides the global path.
	Protocols          map[string]ProtocolOverride `yaml:"protocols"`
	modelmeta.Metadata `yaml:",inline"`
}

// ProtocolOverride is one protocols entry.
type ProtocolOverride struct {
	Enabled  *bool  `yaml:"enabled"`
	Endpoint string `yaml:"endpoint"`
}

// IsEnabled reports whether the entry switches its protocol on.
func (p ProtocolOverride) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

// rawConfig mirrors the YAML shape; pointer fields distinguish "unset"
// (apply default) from explicitly-set values including "" (validate as-is).
// Host-owned plugin controls are accepted alongside plugin settings.
type rawConfig struct {
	Enabled     *bool                       `yaml:"enabled"`
	Priority    int                         `yaml:"priority"`
	Store       map[string]any              `yaml:"store"`
	Models      []ModelOverride             `yaml:"models"`
	Region      *string                     `yaml:"region"`
	BaseURL     *string                     `yaml:"base-url"`
	ModelPrefix rawPrefix                   `yaml:"model-prefix"`
	APIKeys     []rawAPIKey                 `yaml:"api-keys"`
	Catalog     rawCatalog                  `yaml:"catalog"`
	Protocols   map[string]ProtocolOverride `yaml:"protocols"`
	Quota       struct {
		UsageCount *string  `yaml:"usage-count"`
		Endpoints  []string `yaml:"endpoints"`
	} `yaml:"quota"`
	AllowHTTP        bool    `yaml:"allow-http"`
	RequestTimeout   *string `yaml:"request-timeout"`
	StreamIdle       *string `yaml:"stream-idle-timeout"`
	MaxStream        *string `yaml:"max-stream-duration"`
	MaxResponseBytes *int64  `yaml:"max-response-bytes"`
	// LowCreditDisableBelow 是硬禁用线：积分低于该值写盘停用账号。
	LowCreditDisableBelow *float64 `yaml:"low-credit-disable-below"`
	// CreditPreserveBelow 是保活线（降权线）：积分介于硬禁用线与保活线之间的
	// 账号仍可路由，但正常档候选存在时整体让位。
	CreditPreserveBelow *float64 `yaml:"credit-preserve-below"`
	// CreditReenableBelow 是恢复滞回线：被本机制停用的账号必须回升到该值
	// 以上才允许恢复。
	CreditReenableBelow *float64 `yaml:"credit-reenable-below"`
}

type rawPrefix struct {
	Enabled *bool   `yaml:"enabled"`
	Value   *string `yaml:"value"`
}

type rawAPIKey struct {
	Name     string  `yaml:"name"`
	Value    string  `yaml:"value"`
	Type     string  `yaml:"type"`
	Region   string  `yaml:"region"`
	BaseURL  *string `yaml:"base-url"`
	Priority *int    `yaml:"priority"`
}

type rawCatalog struct {
	Discover              *bool   `yaml:"discover"`
	RefreshInterval       *string `yaml:"refresh-interval"`
	StaleWhileUnavailable *bool   `yaml:"stale-while-unavailable"`
}

var validProtocols = map[string]bool{"chat-completions": true, "messages": true, "responses": true}

// Load decodes YAML, expands ${VAR} references in api-key values only,
// applies defaults, and validates. Unknown settings are rejected. Decode
// errors never echo decoded node values — a malformed entry (e.g. a
// bare-scalar API key) must not leak into the invalid_config envelope the
// host logs.
func Load(yamlBytes []byte) (Config, error) {
	var raw rawConfig
	decoder := yaml.NewDecoder(bytes.NewReader(yamlBytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		if n := regexp.MustCompile(`line (\d+)`).FindStringSubmatch(err.Error()); n != nil {
			return Config{}, fmt.Errorf("decode config: invalid YAML structure near line %s", n[1])
		}
		return Config{}, fmt.Errorf("decode config: invalid YAML structure")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("decode config: expected one YAML document")
	}
	region, ok := NormalizeRegion(orDefault(raw.Region, DefaultRegion))
	if !ok {
		return Config{}, fmt.Errorf("region: must be %q or %q", RegionGlobal, RegionCN)
	}
	keys := make([]APIKey, len(raw.APIKeys))
	for i, k := range raw.APIKeys {
		value := strings.TrimSpace(expandEnv(k.Value))
		keyRegion := region
		if strings.TrimSpace(k.Region) != "" {
			if keyRegion, ok = NormalizeRegion(k.Region); !ok {
				return Config{}, fmt.Errorf("api-keys[%d].region: must be %q or %q", i, RegionGlobal, RegionCN)
			}
		}
		keyType, ok := ResolveKeyType(value, k.Type)
		// api-keys 代表真实 API Key；oauth 只出现在登录授权账号的凭据文件里。
		if !ok || keyType == KeyTypeOAuth {
			return Config{}, fmt.Errorf("api-keys[%d].type: must be %q or %q", i, KeyTypeSubscription, KeyTypeAPI)
		}
		baseURL := ""
		if k.BaseURL != nil {
			baseURL = normalizeBaseURL(*k.BaseURL)
			if err := validateURL(fmt.Sprintf("api-keys[%d].base-url", i), baseURL, raw.AllowHTTP); err != nil {
				return Config{}, err
			}
		}
		keys[i] = APIKey{BaseURL: baseURL, Value: value, Name: strings.TrimSpace(k.Name), Type: keyType, Region: keyRegion, Priority: orDefault(k.Priority, DefaultPriority[keyType])}
	}
	refreshInterval, err := parseDuration("catalog.refresh-interval", raw.Catalog.RefreshInterval, DefaultRefreshInterval)
	if err != nil {
		return Config{}, err
	}
	requestTimeout, err := parsePositiveDuration("request-timeout", raw.RequestTimeout, DefaultRequestTimeout)
	if err != nil {
		return Config{}, err
	}
	streamIdle, err := parsePositiveDuration("stream-idle-timeout", raw.StreamIdle, DefaultStreamIdle)
	if err != nil {
		return Config{}, err
	}
	maxStream, err := parsePositiveDuration("max-stream-duration", raw.MaxStream, DefaultMaxStream)
	if err != nil {
		return Config{}, err
	}
	c := Config{
		Models:           raw.Models,
		Region:           region,
		regionExplicit:   regionExplicit(raw.Region),
		BaseURL:          normalizeBaseURL(orDefault(raw.BaseURL, defaultBaseURL(region))),
		baseURLDefaulted: raw.BaseURL == nil,
		ModelPrefix: ModelPrefix{
			Enabled: orDefault(raw.ModelPrefix.Enabled, true),
			Value:   orDefault(raw.ModelPrefix.Value, DefaultModelPrefix),
		},
		APIKeys: keys,
		Catalog: Catalog{
			Discover:              orDefault(raw.Catalog.Discover, true),
			RefreshInterval:       refreshInterval,
			StaleWhileUnavailable: orDefault(raw.Catalog.StaleWhileUnavailable, true),
		},
		Protocols: raw.Protocols,
		Quota: Quota{
			UsageCount: strings.ToLower(strings.TrimSpace(orDefault(raw.Quota.UsageCount, UsageCountRemaining))),
			Endpoints:  raw.Quota.Endpoints,
		},
		AllowHTTP:             raw.AllowHTTP,
		RequestTimeout:        requestTimeout,
		StreamIdleTimeout:     streamIdle,
		MaxStreamDuration:     maxStream,
		MaxResponseBytes:      orDefault(raw.MaxResponseBytes, DefaultMaxResponseBytes),
		LowCreditDisableBelow: raw.LowCreditDisableBelow,
		CreditPreserveBelow:   raw.CreditPreserveBelow,
		CreditReenableBelow:   raw.CreditReenableBelow,
	}
	if c.Quota.Endpoints == nil {
		c.Quota.Endpoints = slices.Clone(DefaultQuotaEndpoints)
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// NormalizeRegion maps accepted region spellings to RegionGlobal or RegionCN.
func NormalizeRegion(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "global", "intl", "international", "io":
		return RegionGlobal, true
	case "cn", "china", "mainland":
		return RegionCN, true
	}
	return "", false
}

// ResolveKeyType returns the credential type. An empty declaration detects
// subscription keys by their observed prefix and defaults to an API key.
func ResolveKeyType(key, declared string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(declared)) {
	case "":
		if strings.HasPrefix(strings.TrimSpace(key), SubscriptionKeyPrefix) {
			return KeyTypeSubscription, true
		}
		return KeyTypeAPI, true
	case "subscription", "plan", "m-plan", "token-plan", "coding-plan":
		return KeyTypeSubscription, true
	case "api", "pay-as-you-go", "payg":
		return KeyTypeAPI, true
	case "oauth", "login", "device-code":
		return KeyTypeOAuth, true
	}
	return "", false
}

// LoginRegion 返回登录授权使用的区域。
// [返回] 已显式配置的区域；未配置时返回空串，由 OAuth 流程回落到国内版。
// 最近修改时间：2026-12-11 14:10:00；改动原因：登录默认区域不再继承 API Key 的 global 默认。
func (c Config) LoginRegion() string {
	if c.regionExplicit {
		return c.Region
	}
	return ""
}

// regionExplicit 判断 YAML 是否显式声明了非空 region。
// [参数] raw：原始 region 指针，nil 表示未配置。
// [返回] 显式声明时为 true。
// 最近修改时间：2026-12-11 14:10:00；改动原因：新增，供登录区域回落判断。
func regionExplicit(raw *string) bool {
	return raw != nil && strings.TrimSpace(*raw) != ""
}

// UpstreamBaseURL resolves a key override, then an explicit shared base-url,
// then the default host for the credential's region.
func (c Config) UpstreamBaseURL(key APIKey) string {
	if key.BaseURL != "" {
		return key.BaseURL
	}
	region, ok := NormalizeRegion(key.Region)
	if !ok {
		region = c.Region
	}
	if c.BaseURL != "" && (!c.baseURLDefaulted || region == c.Region) {
		return c.BaseURL
	}
	return defaultBaseURL(region)
}

// QuotaBaseURL uses the documented website host for subscription usage.
// Explicit upstream overrides still apply, including proxy deployments.
func (c Config) QuotaBaseURL(key APIKey) string {
	if key.BaseURL != "" || (c.BaseURL != "" && !c.baseURLDefaulted) {
		return c.UpstreamBaseURL(key)
	}
	region, ok := NormalizeRegion(key.Region)
	if !ok {
		region = c.Region
	}
	if region == RegionCN {
		return "https://www.minimax.cn"
	}
	return "https://www.minimax.io"
}

func defaultBaseURL(region string) string {
	if region == RegionCN {
		return DefaultCNBaseURL
	}
	return DefaultGlobalBaseURL
}

// NormalizeCredentialBaseURL validates and normalizes a persisted key override.
func NormalizeCredentialBaseURL(raw string, allowHTTP bool) (string, error) {
	base := normalizeBaseURL(raw)
	if err := validateURL("base_url", base, allowHTTP); err != nil {
		return "", err
	}
	return base, nil
}

// Key returns the configured entry for a key value.
func (c Config) Key(value string) (APIKey, bool) {
	for _, k := range c.APIKeys {
		if k.Value == value {
			return k, true
		}
	}
	return APIKey{}, false
}

// normalizeBaseURL drops trailing slashes and a trailing /v1 or /anthropic:
// endpoint paths carry their own prefixes.
func normalizeBaseURL(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	for _, suffix := range []string{"/v1", "/anthropic"} {
		base = strings.TrimSuffix(base, suffix)
	}
	return base
}

// PublicID returns the client-facing model ID.
func PublicID(c Config, upstreamID string) string {
	if c.ModelPrefix.Enabled {
		return c.ModelPrefix.Value + "/" + upstreamID
	}
	return upstreamID
}

// validate checks a decoded config after defaults and ${VAR} expansion.
// API-key values must be non-empty, unique and free of CR/LF, because each
// value is sent as an upstream header. Errors name the field and never echo
// a key value.
func (c Config) validate() error {
	if err := validateProtocols("protocols", c.Protocols, false); err != nil {
		return err
	}
	seenModels := map[string]bool{}
	seenAliases := map[string]bool{}
	for i, model := range c.Models {
		if strings.TrimSpace(model.Name) == "" || seenModels[model.Name] {
			return fmt.Errorf("models[%d].name: must be non-empty and unique", i)
		}
		seenModels[model.Name] = true
		if model.Alias != "" {
			if strings.TrimSpace(model.Alias) != model.Alias || seenAliases[model.Alias] {
				return fmt.Errorf("models[%d].alias: must be unique without surrounding whitespace", i)
			}
			seenAliases[model.Alias] = true
		}
		if model.Context != nil && *model.Context < 0 || model.Output != nil && *model.Output < 0 {
			return fmt.Errorf("models[%d]: token limits must be non-negative", i)
		}
		if model.Thinking != nil {
			t := model.Thinking
			if t.Min != nil && *t.Min < 0 || t.Max != nil && *t.Max < 0 || t.Min != nil && t.Max != nil && *t.Min > *t.Max {
				return fmt.Errorf("models[%d].thinking: invalid budget range", i)
			}
		}
		if err := validateProtocols(fmt.Sprintf("models[%d].protocols", i), model.Protocols, true); err != nil {
			return err
		}
	}
	if err := validateURL("base-url", c.BaseURL, c.AllowHTTP); err != nil {
		return err
	}
	seen := make(map[string]bool, len(c.APIKeys))
	for i, k := range c.APIKeys {
		if k.Value == "" {
			return fmt.Errorf("api-keys[%d].value: expanded to empty", i)
		}
		if strings.ContainsAny(k.Value, "\r\n") {
			return fmt.Errorf("api-keys[%d]: headers must not contain newlines", i)
		}
		if seen[k.Value] {
			return fmt.Errorf("api-keys: duplicate key values are not allowed")
		}
		seen[k.Value] = true
	}
	if c.Catalog.RefreshInterval < time.Minute {
		return fmt.Errorf("catalog.refresh-interval: must be at least 1m")
	}
	if c.MaxResponseBytes <= 0 {
		return fmt.Errorf("max-response-bytes: must be positive")
	}
	if c.ModelPrefix.Enabled && !validPrefix(c.ModelPrefix.Value) {
		return fmt.Errorf("model-prefix.value: invalid provider-ID characters %q", c.ModelPrefix.Value)
	}
	if c.Quota.UsageCount != UsageCountRemaining && c.Quota.UsageCount != UsageCountUsed {
		return fmt.Errorf("quota.usage-count: must be %q or %q", UsageCountRemaining, UsageCountUsed)
	}
	for i, endpoint := range c.Quota.Endpoints {
		if !strings.HasPrefix(endpoint, "/") {
			return fmt.Errorf("quota.endpoints[%d]: must start with /", i)
		}
	}
	// 积分三条线的次序必须成立，否则档位语义失效。
	if _, err := ResolveCreditThresholds(c.LowCreditDisableBelow, c.CreditPreserveBelow, c.CreditReenableBelow); err != nil {
		return err
	}
	return nil
}

// validateProtocols checks one protocols map. Only model entries may switch
// a protocol; global entries set paths.
func validateProtocols(field string, protocols map[string]ProtocolOverride, switchable bool) error {
	for _, name := range slices.Sorted(maps.Keys(protocols)) {
		p := protocols[name]
		if !validProtocols[name] {
			return fmt.Errorf("%s: unsupported protocol %q", field, name)
		}
		if p.Enabled != nil && !switchable {
			return fmt.Errorf("%s.%s: only endpoint is allowed; switch protocols under models[].protocols", field, name)
		}
		if p.Endpoint != "" && !strings.HasPrefix(p.Endpoint, "/") {
			return fmt.Errorf("%s.%s.endpoint: must start with /", field, name)
		}
	}
	return nil
}

func validateURL(name, raw string, allowHTTP bool) error {
	if raw == "" {
		return fmt.Errorf("%s: must not be empty", name)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: invalid URL", name)
	}
	if u.Scheme == "" || u.Host == "" {
		// Echo only scheme://host — the configured string may embed
		// userinfo credentials (https://user:key@host).
		return fmt.Errorf("%s: invalid URL %s://%s", name, u.Scheme, u.Host)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%s: must not contain query, fragment, or userinfo", name)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return fmt.Errorf("%s: http scheme requires allow-http", name)
		}
	default:
		return fmt.Errorf("%s: unsupported scheme %q; use https", name, u.Scheme)
	}
	return nil
}

func validPrefix(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if i == 0 && !alnum {
			return false
		}
		if !alnum && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func parseDuration(name string, p *string, def time.Duration) (time.Duration, error) {
	if p == nil {
		return def, nil
	}
	d, err := time.ParseDuration(*p)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration", name)
	}
	return d, nil
}

func parsePositiveDuration(name string, p *string, def time.Duration) (time.Duration, error) {
	d, err := parseDuration(name, p, def)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s: must be positive", name)
	}
	return d, nil
}

func orDefault[T any](p *T, def T) T {
	if p != nil {
		return *p
	}
	return def
}

// CreditThresholds 是解析后的三条积分线。
//
// [参数] Disable：硬禁用线；Preserve：保活线；Reenable：恢复滞回线。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增。
type CreditThresholds struct {
	Disable  float64
	Preserve float64
	Reenable float64
}

// ResolveCreditThresholds 把配置里的三条线解析成生效阈值。
//
// 未配置（nil）时回落到默认值。显式配置按「线即阈值」解释，语义是：
//   - 硬禁用线 0：积分为 0 的账号也会被停用（0 积分确实没有额度）；
//   - 保活线 0：不存在保活档（低于 0 才算保活，而积分为负会被解析成未知），
//     等价于不做降权让位；
//   - 恢复线 0：积分回升到 0 即可恢复，滞回回差随之消失。
//
// 三条线是「线」不是「开关」：要关闭某一档的机制，用并列的三条线把该档
// 区间压到不可达（例如保活线与硬禁用线配成同值，保活档即不可达），
// 不要靠 0 或负值表达「关闭」——负值会被本函数的校验直接拒绝。
//
// 三条线的次序必须成立，否则档位语义失效：
//   - 硬禁用线不得为负；
//   - 保活线必须不低于硬禁用线，否则保活档不可达；
//   - 恢复线必须不低于保活线，否则账号还在保活档时就被放回路由。
//
// [参数] disable：硬禁用线配置；preserve：保活线配置；reenable：恢复线配置。
// [返回] 生效阈值；配置非法时返回错误。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增，阈值解析与校验唯一入口。
func ResolveCreditThresholds(disable, preserve, reenable *float64) (CreditThresholds, error) {
	out := CreditThresholds{
		Disable:  DefaultLowCreditDisableBelow,
		Preserve: DefaultCreditPreserveBelow,
		Reenable: DefaultCreditReenableBelow,
	}
	if disable != nil {
		out.Disable = *disable
	}
	if preserve != nil {
		out.Preserve = *preserve
	}
	if reenable != nil {
		out.Reenable = *reenable
	}
	if out.Disable < 0 {
		return CreditThresholds{}, fmt.Errorf("low-credit-disable-below: must not be negative")
	}
	if out.Preserve < out.Disable {
		return CreditThresholds{}, fmt.Errorf("credit-preserve-below: must be >= low-credit-disable-below")
	}
	if out.Reenable < out.Preserve {
		return CreditThresholds{}, fmt.Errorf("credit-reenable-below: must be >= credit-preserve-below")
	}
	return out, nil
}

// CreditThresholdValues 返回当前配置的生效阈值。
//
// 配置非法时回落到默认阈值：阈值配错不该让插件整体起不来，
// 但也不该悄悄改变判据，因此这里用默认值并在加载期报错。
// [参数] c：插件配置。
// [返回] 生效阈值。
// 最近修改时间：2026-12-14 00:20:00；改动原因：新增。
func (c Config) CreditThresholdValues() CreditThresholds {
	out, err := ResolveCreditThresholds(c.LowCreditDisableBelow, c.CreditPreserveBelow, c.CreditReenableBelow)
	if err != nil {
		return CreditThresholds{
			Disable:  DefaultLowCreditDisableBelow,
			Preserve: DefaultCreditPreserveBelow,
			Reenable: DefaultCreditReenableBelow,
		}
	}
	return out
}

// envRef matches only the documented ${NAME} form, so a literal "$" inside a
// key is kept instead of being expanded like os.ExpandEnv's bare $NAME.
var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandEnv(value string) string {
	return envRef.ReplaceAllStringFunc(value, func(ref string) string {
		return os.Getenv(ref[2 : len(ref)-1])
	})
}
