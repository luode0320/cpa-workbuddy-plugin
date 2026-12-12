package plugin

import (
	"bytes"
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

// priorityValue 承载凭据文件里的 priority 字段。
//
// 形态口径必须与宿主一致：宿主 sdk/cliproxy/auth/priority.go 的
// ApplyAuthPriorityMetadata 只接受 JSON 数字与可 strconv.Atoi 的字符串，
// 其余形态一律忽略。若这里用裸 *int，数字字符串（"30"）会让整份凭据
// Unmarshal 失败，ParseAuth 随即返回 invalid JSON，账号在宿主侧直接消失——
// 代价远大于优先级本身，因此这里自定义反序列化。
//
// Raw 保存原始字节，写回时原样保留用户手写的形态（字符串仍写字符串）。
type priorityValue struct {
	// Raw 是 priority 字段的原始 JSON 字节。
	Raw json.RawMessage
	// Value 是按宿主口径解析出的优先级值，仅在 Set 为真时有效。
	Value int
	// Set 表示 Value 是否有效；形态非法时为假，等同宿主「忽略该值」。
	Set bool
}

// UnmarshalJSON 记录原始字节并按宿主口径解析；形态非法时不报错，
// 避免一条脏 priority 让整份凭据解析不了。
func (p *priorityValue) UnmarshalJSON(data []byte) error {
	p.Raw = append(json.RawMessage(nil), bytes.TrimSpace(data)...)
	p.Value, p.Set = parsePriorityRaw(p.Raw)
	return nil
}

// MarshalJSON 原样写回原始字节，保持用户文件的形态不变。
func (p priorityValue) MarshalJSON() ([]byte, error) {
	raw := bytes.TrimSpace(p.Raw)
	if len(raw) == 0 {
		return []byte("null"), nil
	}
	return raw, nil
}

// parsePriorityRaw 按宿主 ApplyAuthPriorityMetadata 的口径解析 priority。
// [参数] raw：priority 字段的原始 JSON 字节。
// [返回] 优先级值与是否有效；宿主会忽略的形态一律返回 false。
// 数字与字符串口径不同：数字按 int(float64) 截断，字符串按 strconv.Atoi 解析，
// 因此数字 30.5 得到 30，而字符串 "30.5" 无法 Atoi，被判为无效。
func parsePriorityRaw(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return 0, false
		}
		value, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil {
			return 0, false
		}
		return value, true
	case 't', 'f', 'n', '[', '{':
		return 0, false
	default:
		var number float64
		if err := json.Unmarshal(trimmed, &number); err != nil {
			return 0, false
		}
		return int(number), true
	}
}

// boolValue 承载凭据文件里的 disabled 字段。
//
// 宿主写出的永远是布尔，但用户可能手写字符串形态；用裸 bool 会让整份凭据
// Unmarshal 失败，账号在宿主侧直接消失。宿主 pluginhost 的 parseBoolValue
// 同样接受可 strconv.ParseBool 的字符串，这里与之一致。
type boolValue bool

// UnmarshalJSON 接受布尔与可 strconv.ParseBool 的字符串，其余按未停用处理。
func (b *boolValue) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	var flag bool
	if err := json.Unmarshal(trimmed, &flag); err == nil {
		*b = boolValue(flag)
		return nil
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		if parsed, errParse := strconv.ParseBool(strings.TrimSpace(text)); errParse == nil {
			*b = boolValue(parsed)
		}
		return nil
	}
	return nil
}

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
	// Priority 是用户通过面板设定的调度优先级；nil 表示从未设定，按类型默认值走。
	// 必须建模在本结构体里：它是导入、续期、迁移等所有整文件重写路径的序列化
	// 载体，未建模字段会在重写时被静默擦除（2026-12-12 优先级归零即此因）。
	// 指针类型保证「未设定」与「显式设为 0」可区分；非法形态等同未设定。
	Priority *priorityValue `json:"priority,omitempty"`
	// Disabled 同理必须建模，否则「导出再导入」一次就会把停用账号全部复活。
	// 用 boolValue 容忍字符串形态，避免非法形态让整份凭据解析失败。
	Disabled boolValue `json:"disabled,omitempty"`
	// LowCreditDisable 系列是积分耗尽自动禁用机制的归属标记。
	// 必须建模在本结构体里：令牌续期走整文件重写（saveOAuthRecord -> json.Marshal），
	// 未建模字段会被静默擦除，账号会变成 disabled:true 但归属标记丢失，
	// 从此再也不会被自动恢复（与 priority 被擦除是同一类问题）。
	LowCreditDisable      bool    `json:"low_credit_disable,omitempty"`
	LowCreditDisableBelow float64 `json:"low_credit_disable_below,omitempty"`
	LowCreditDisableAt    string  `json:"low_credit_disable_at,omitempty"`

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

// ownsAuthRecord 判断一条凭据是否归本插件管。
//
// 新凭据的 type/provider 是当前的 ProviderID；0.2.19 及更早写入的是
// LegacyProviderID（"minimax"），存量账号必须继续被接管，否则改 provider 名
// 当刻这些账号会被判 Handled=false 而从宿主凭据池里消失。
//
// [参数] reqProvider：宿主传入的 provider；typeValue/recordProvider：凭据文件字段。
// [返回] 归本插件管返回 true。
func ownsAuthRecord(reqProvider, typeValue, recordProvider string) bool {
	if reqProvider != "" && !isOwnProvider(reqProvider) {
		return false
	}
	return isOwnProvider(typeValue) || isOwnProvider(recordProvider)
}

// isOwnProvider 判断 provider 名是否归本插件，包含改名前写入的 LegacyProviderID。
func isOwnProvider(name string) bool {
	return name == ProviderID || name == LegacyProviderID
}

// isAPIKeyAuthAttrs 判断这组属性是否来自 API Key 记录（区别于登录授权账号）。
//
// API Key 记录带 api_key 且 key_type 不是 oauth；它的 base_url 是用户配置的真实
// 上游端点，刷新时必须原样保留。登录授权账号没有 api_key，其 base_url 只是历史
// 遗留的派生值，需要清理。
func isAPIKeyAuthAttrs(attrs map[string]string) bool {
	if attrs == nil {
		return false
	}
	if strings.TrimSpace(attrs["api_key"]) == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(attrs["key_type"]), config.KeyTypeOAuth)
}

func (p authProvider) ParseAuth(_ context.Context, req pluginapi.AuthParseRequest) (pluginapi.AuthParseResponse, error) {
	debugTrace("auth parse request provider=%s file=%s raw_bytes=%d", req.Provider, req.FileName, len(req.RawJSON))
	var raw authParsePayload
	if err := json.Unmarshal(req.RawJSON, &raw); err != nil {
		if req.Provider == ProviderID {
			return pluginapi.AuthParseResponse{}, fmt.Errorf("minimax auth record has invalid JSON")
		}
		return pluginapi.AuthParseResponse{}, nil
	}
	if !ownsAuthRecord(req.Provider, raw.Type, raw.Provider) {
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
		// 属性层不写 base_url。宿主 sdk/cliproxy/service_executors.go 的
		// hasNativeOpenAICompatExecutorConfig 第一步就是「凭据带 base_url 即返回
		// true」，一旦为 true 就会为该 provider 保留原生 OpenAI-compat executor
		// 并跳过本插件的 executor 注册，请求被发往 baseURL+"/chat/completions"。
		// 0.2.18 起写入的 base_url 正是这条判定的第一个触发点；本插件拼装上游端点
		// 本就不依赖它（见 executor.go 按 region 自行推导账号网关）。
		Attributes: map[string]string{
			"region":   region,
			"key_type": config.KeyTypeOAuth,
			"priority": strconv.Itoa(config.DefaultPriority[config.KeyTypeOAuth]),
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
	// 登录授权账号不再回填 base_url：推理端点由本插件按区域自行拼装，而属性层
	// 一旦带 base_url 就会让宿主为同名 provider 保留原生 OpenAI-compat executor
	// 并跳过本插件 executor（见 auth.go parseOAuthRecord 注释）。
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
	// 续期必须把属性里遗留的 base_url 摘掉。0.2.18~0.2.19 为绕过 401 曾主动写入
	// 它，而宿主 hasNativeOpenAICompatExecutorConfig 的第一步就是「凭据带
	// base_url 即返回 true」，命中后为该 provider 保留原生 OpenAI-compat
	// executor 并跳过本插件的 executor 注册。存量凭据经续期后属性会被重新材料化，
	// 因此这里做一次清理，让老账号随续期自动回到插件执行路径。
	// 注意：API Key 记录的 base_url 是用户配置的真实上游，必须原样保留。
	attrs := req.Attributes
	if isOwnProvider(req.AuthProvider) && !isAPIKeyAuthAttrs(attrs) {
		if _, has := attrs["base_url"]; has {
			merged := make(map[string]string, len(attrs))
			for k, v := range attrs {
				if k == "base_url" {
					continue
				}
				merged[k] = v
			}
			attrs = merged
		}
	}
	// Provider 必须回写为当前 ProviderID。宿主 adapters_executors.go 的 Refresh
	// 只在插件返回的 Provider 为空时才回填旧值，否则直接采用插件给的值；
	// 若这里原样透传旧名 "minimax"，续期后凭据的 Provider 仍是旧名，
	// executorKeyFromAuth 照旧把它路由到原生 openai-compatibility executor。
	// 非本插件的 provider 一律原样透传，不越界改动别人的凭据。
	provider := req.AuthProvider
	if isOwnProvider(provider) {
		provider = ProviderID
	}
	return pluginapi.AuthRefreshResponse{Auth: pluginapi.AuthData{Provider: provider, ID: req.AuthID, StorageJSON: req.StorageJSON, Metadata: req.Metadata, Attributes: attrs}}, nil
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
