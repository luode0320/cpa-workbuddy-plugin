package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// authRecord is the persisted credential shape. region and key_type make a
// file self-describing, so credentials added through the management API work
// without a matching api-keys entry.
type authRecord struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Label   string `json:"label"`
	APIKey  string `json:"api_key"`
	Region  string `json:"region,omitempty"`
	KeyType string `json:"key_type,omitempty"`
	BaseURL string `json:"base_url,omitempty"`

	// 以下字段仅用于 OAuth 登录授权账号（key_type=oauth）：
	// 这类账号没有 API Key，凭 access token 访问模型与签到接口。
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	// RefreshedAt 是最近一次续期成功的时间，用于保证每天主动续期一次。
	RefreshedAt string `json:"refreshed_at,omitempty"`
	RealUserID  string `json:"real_user_id,omitempty"`
}

// credentialID is the stable, non-secret identity of a plugin-created record.
// Cleanup deletes only records whose stored ID matches their own key this way.
func credentialID(key string) string {
	digest := sha256.Sum256([]byte(key))
	return authIDPrefix + hex.EncodeToString(digest[:])
}

// authParsePayload 是凭据文件字段加上可选的 provider 声明，供 ParseAuth 解析。
type authParsePayload struct {
	authRecord
	Provider string `json:"provider"`
}

type authProvider struct{ cfg config.Config }

var _ pluginapi.AuthProvider = authProvider{}

func (authProvider) Identifier() string { return ProviderID }

func (p authProvider) ParseAuth(_ context.Context, req pluginapi.AuthParseRequest) (pluginapi.AuthParseResponse, error) {
	debugTrace("auth parse request provider=%s file=%s raw_bytes=%d", req.Provider, req.FileName, len(req.RawJSON))
	var raw authParsePayload
	if err := json.Unmarshal(req.RawJSON, &raw); err != nil {
		if req.Provider == ProviderID {
			return pluginapi.AuthParseResponse{}, fmt.Errorf("minimax auth record has invalid JSON")
		}
		return pluginapi.AuthParseResponse{}, nil
	}
	if (req.Provider != "" && req.Provider != ProviderID) || (raw.Type != ProviderID && raw.Provider != ProviderID) {
		return pluginapi.AuthParseResponse{Handled: false}, nil
	}
	key := strings.TrimSpace(raw.APIKey)
	if key == "" {
		// OAuth 登录授权账号没有 API Key。宿主保存凭据（host.auth.save）时会先
		// 调本方法解析，若这里按「缺少 api_key」拒绝，整次保存都会失败，
		// 用户只能看到一句「宿主拒绝了该凭据」。
		if token := strings.TrimSpace(raw.AccessToken); token != "" {
			return p.parseOAuthRecord(req, raw, token)
		}
		return pluginapi.AuthParseResponse{}, fmt.Errorf("minimax auth record has no api key")
	}
	if raw.ID == "" {
		raw.ID = req.FileName
	}
	entry, err := resolveCredential(p.cfg, key, raw.Region, raw.KeyType, raw.BaseURL)
	if err != nil {
		return pluginapi.AuthParseResponse{}, err
	}
	debugTrace("auth parse handled provider=%s file=%s id=%s region=%s key_type=%s api_key_length=%d", req.Provider, req.FileName, raw.ID, entry.Region, entry.Type, len(key))
	return pluginapi.AuthParseResponse{Handled: true, Auth: pluginapi.AuthData{
		Provider: ProviderID, ID: raw.ID, FileName: req.FileName, Label: accountLabel(p.cfg, key, raw.Label, entry), StorageJSON: req.RawJSON,
		// A file-level priority set through CPA still wins over this default.
		Attributes: map[string]string{"api_key": key, "region": entry.Region, "key_type": entry.Type, "priority": strconv.Itoa(entry.Priority), "base_url": entry.BaseURL},
	}}, nil
}

// parseOAuthRecord 把 OAuth 登录授权账号解析成宿主可登记的账号。
// [参数] req：宿主解析请求；record：凭据文件字段；token：access_token。
// [返回] Handled=true 的解析响应；区域非法时返回错误。
// 最近修改时间：2026-12-11 15:40:00；改动原因：新增，OAuth 账号没有 API Key，此前被「缺少 api_key」判据挡在宿主保存之外。
func (p authProvider) parseOAuthRecord(req pluginapi.AuthParseRequest, record authParsePayload, token string) (pluginapi.AuthParseResponse, error) {
	region, ok := config.NormalizeRegion(orDefaultStr(record.Region, orDefaultStr(p.cfg.LoginRegion(), config.RegionCN)))
	if !ok {
		return pluginapi.AuthParseResponse{}, fmt.Errorf("minimax auth record has an unsupported region")
	}
	id := strings.TrimSpace(record.ID)
	if id == "" {
		id = oauthCredentialID(record.RealUserID, token)
	}
	label := orDefaultStr(record.Label, oauthAccountLabel(region, record.RealUserID))
	debugTrace("auth parse handled oauth provider=%s file=%s id=%s region=%s token_length=%d", req.Provider, req.FileName, id, region, len(token))
	return pluginapi.AuthParseResponse{Handled: true, Auth: pluginapi.AuthData{
		Provider: ProviderID, ID: id, FileName: req.FileName, Label: label, StorageJSON: req.RawJSON,
		Attributes: map[string]string{
			"region":   region,
			"key_type": config.KeyTypeOAuth,
			"priority": strconv.Itoa(config.DefaultPriority[config.KeyTypeOAuth]),
			// 宿主在为同名 provider 保留原生 OpenAI-compat executor 时，会按
			// executor 键把不带 base_url 的凭据路由过去并恒报 401
			// 「missing provider baseURL」，401 属终态未授权，整池各冷 30 分钟
			// （2026-12-12 生产实证）。这里显式给出账号网关端点，让凭据恒带
			// base_url；真正的推理请求仍由本插件拼装端点，与该值无关。
			"base_url": oauthAgentOrigin(region),
		},
	}}, nil
}

// resolveCredential merges the configured entry for a key over the record's
// own fields: configuration wins, then the record, then defaults.
func resolveCredential(cfg config.Config, key, region, keyType, baseURL string) (config.APIKey, error) {
	// 登录授权账号没有 API Key，key 为空串；此时不能按空值去匹配已配置的键。
	if entry, ok := cfg.Key(key); ok && strings.TrimSpace(key) != "" {
		return entry, nil
	}
	entry := config.APIKey{Value: key, Region: cfg.Region}
	if entry.Region == "" {
		entry.Region = config.DefaultRegion
	}
	if strings.TrimSpace(region) != "" {
		r, ok := config.NormalizeRegion(region)
		if !ok {
			return entry, fmt.Errorf("minimax auth record has an unsupported region")
		}
		entry.Region = r
	}
	t, ok := config.ResolveKeyType(key, keyType)
	if !ok {
		return entry, fmt.Errorf("minimax auth record has an unsupported key_type")
	}
	// 登录授权账号没有 base_url 属性；宿主在为同一 provider 名保留原生
	// OpenAI-compat executor 时（config.yaml 的 openai-compatibility 存在一条
	// name=minimax 的原生条目），会把不带 base_url 的凭据路由过去，直接 401
	// 「missing provider baseURL」并逐号冻结整池（2026-12-12 生产实证）。
	// 推理端点由本插件按区域自行拼装，这里补一个等价端点，保证凭据恒带 base_url。
	if baseURL == "" && t == config.KeyTypeOAuth {
		baseURL = oauthAgentOrigin(entry.Region)
	}
	if baseURL != "" {
		var err error
		entry.BaseURL, err = config.NormalizeCredentialBaseURL(baseURL, cfg.AllowHTTP)
		if err != nil {
			return entry, err
		}
	}
	entry.Type = t
	entry.Priority = config.DefaultPriority[t]
	return entry, nil
}

// StartLogin 是 pluginapi.AuthProvider 的必需方法。
// 真正的设备码流程在 Manager.startDeviceLogin 中（需要宿主 HTTP 通道），
// 这里只做占位，保证接口满足；插件分派走 Manager 方法而非该占位。
func (authProvider) StartLogin(context.Context, pluginapi.AuthLoginStartRequest) (pluginapi.AuthLoginStartResponse, error) {
	return pluginapi.AuthLoginStartResponse{}, fmt.Errorf("minimax login must be started through the plugin manager")
}

// PollLogin 同 StartLogin，真正的轮询在 Manager.pollDeviceLogin。
func (authProvider) PollLogin(context.Context, pluginapi.AuthLoginPollRequest) (pluginapi.AuthLoginPollResponse, error) {
	return pluginapi.AuthLoginPollResponse{}, fmt.Errorf("minimax login must be polled through the plugin manager")
}

func (authProvider) RefreshAuth(_ context.Context, req pluginapi.AuthRefreshRequest) (pluginapi.AuthRefreshResponse, error) {
	debugTrace("auth refresh request provider=%s id=%s storage_json_bytes=%d attr_names=%v metadata_names=%v", req.AuthProvider, req.AuthID, len(req.StorageJSON), slices.Collect(maps.Keys(req.Attributes)), slices.Collect(maps.Keys(req.Metadata)))
	// 续期会带着宿主内存里的旧属性原样返回，而 base_url 是 0.2.18 才补进属性层的；
	// 存量凭据属性里没有它，若这里直接透传，旧凭据永远补不上，宿主会继续把它们
	// 路由给 compat executor 并恒报 401「missing provider baseURL」（2026-12-12 生产实证：
	// 热重载到 0.2.18 后属性仍为空，整池依旧不可用）。OAuth 账号的 base_url 由区域
	// 唯一确定，缺失时补齐，让存量凭据在续期后被重新材料化。
	attrs := req.Attributes
	if req.AuthProvider == ProviderID && strings.TrimSpace(attrs["base_url"]) == "" {
		region, ok := config.NormalizeRegion(orDefaultStr(attrs["region"], config.RegionCN))
		if !ok {
			region = config.RegionCN
		}
		merged := make(map[string]string, len(attrs)+1)
		for k, v := range attrs {
			merged[k] = v
		}
		merged["base_url"] = oauthAgentOrigin(region)
		attrs = merged
	}
	return pluginapi.AuthRefreshResponse{Auth: pluginapi.AuthData{Provider: req.AuthProvider, ID: req.AuthID, StorageJSON: req.StorageJSON, Metadata: req.Metadata, Attributes: attrs}}, nil
}

// accountLabel is presentation only. A configured name wins, then an existing
// label, then a generated "MiniMax <plan> [CN] [n]" label numbered within
// keys of the same kind in configuration order.
func accountLabel(cfg config.Config, key, existing string, entry config.APIKey) string {
	if configured, ok := cfg.Key(key); ok {
		if name := strings.TrimSpace(configured.Name); name != "" {
			return name
		}
	}
	if label := strings.TrimSpace(existing); label != "" {
		return label
	}
	base := defaultLabel(entry)
	count, position := 0, 0
	for _, k := range cfg.APIKeys {
		if strings.TrimSpace(k.Name) != "" || defaultLabel(k) != base {
			continue
		}
		count++
		if k.Value == key {
			position = count
		}
	}
	if count > 1 && position > 0 {
		return fmt.Sprintf("%s %d", base, position)
	}
	return base
}

func defaultLabel(entry config.APIKey) string {
	label := "MiniMax API"
	if entry.Type == config.KeyTypeSubscription {
		label = "MiniMax M Plan"
	}
	if entry.Region == config.RegionCN {
		label += " CN"
	}
	return label
}

// isOAuthRecord 判断一个凭据是否是登录授权账号。
// [参数] record：凭据记录。
// [返回] true 表示该账号只有 access_token、没有 API Key。
// 最近修改时间：2026-12-11 16:12:00；改动原因：新增，供额度刷新与账号检查分流授权账号。
func isOAuthRecord(record authRecord) bool {
	if strings.TrimSpace(record.KeyType) == config.KeyTypeOAuth {
		return true
	}
	return strings.TrimSpace(record.APIKey) == "" && strings.TrimSpace(record.AccessToken) != ""
}
