package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 本文件实现工作模式（agent_mode=1）模型的动态发现。
//
// 工作模式的可选模型不在 /alice/basic/launch 的 model_list 里，而在
// /alice/slot/action_bar_v3/brief_list 的 entry_list[].active_switch_conf：
// 每条模型项带 model_item_key、可读名与记忆档位，正好是工作模式请求需要的三件套。
// 因此该端点能让新增模型自动出现，不必每次改静态别名表。

const (
	// workModelDiscoveryPath 是承载工作模式模型菜单的业务端点。
	workModelDiscoveryPath = "/alice/slot/action_bar_v3/brief_list"

	// workLaunchPath 是取 assistant_bot_id 的启动端点。
	workLaunchPath = "/alice/user/launch"

	// workModelDiscoveryTTL 是工作模式模型菜单的缓存时长。
	workModelDiscoveryTTL = 10 * time.Minute
)

// workMenuEntry 是菜单里的一条模型记录。
type workMenuEntry struct {
	// ModelItemKey 是上游模型主键，工作模式请求三处都要用它。
	// 上游该字段既有字符串也有数字形态，用 catalogFlexString 兼容。
	ModelItemKey catalogFlexString `json:"model_item_key"`
	// ItemID 是菜单条目 ID，模型键无法派生别名时作为兜底。
	// 2026-12-12 生产实测该字段是数字；声明成 string 会让整份菜单解析失败。
	ItemID catalogFlexString `json:"item_id"`
	// Name 是菜单展示名（如 GLM 5.4）。
	Name string `json:"name"`
	// SubTitleName 是菜单副标题，用作模型说明。
	SubTitleName string `json:"sub_title_name"`
	// ModelExtraParams 承载记忆档位与上下文窗口。
	ModelExtraParams json.RawMessage `json:"model_extra_params"`
	// ReasoningEffortConfig 承载推理档位表；档位表可空，旧版菜单只给默认档位。
	ReasoningEffortConfig *catalogReasoningConfig `json:"reasoning_effort_config"`
	// SubscribeConfig 标记该模型是否需要升级套餐才能用。
	SubscribeConfig *struct {
		NeedUpgrade bool `json:"need_upgrade"`
	} `json:"subscribe_config"`
}

// workModelExtra 是 model_extra_params 的取值。
// 两个字段上游都出现过字符串与数字两种形态，统一用 catalogFlexString 兼容。
type workModelExtra struct {
	MemoryProfile catalogFlexString `json:"memory_profile"`
	TotalWindow   catalogFlexString `json:"total_window_size"`
}

// workModeGroup 是菜单里的一种模式及其模型列表。
type workModeGroup struct {
	AgentMode int `json:"agent_mode"`
	// ModeID 是模式编号；上游同样出现过数字形态（2026-12-12 实测）。
	ModeID    catalogFlexString `json:"mode_id"`
	ModelList struct {
		ItemList []workMenuEntry `json:"item_list"`
	} `json:"model_list"`
}

// workMenuConf 是菜单配置，新旧两种形态并存。
type workMenuConf struct {
	UseMenuConfV2 bool `json:"use_menu_conf_v2"`
	MenuConf      struct {
		ItemList []workMenuEntry `json:"item_list"`
	} `json:"menu_conf"`
	MenuConfV2 struct {
		ModeList struct {
			ItemList []workModeGroup `json:"item_list"`
		} `json:"mode_list"`
		ModelList struct {
			ItemList []workMenuEntry `json:"item_list"`
		} `json:"model_list"`
	} `json:"menu_conf_v2"`
}

// workBriefResponse 是 brief_list 的最小响应结构。
type workBriefResponse struct {
	Code int `json:"code"`
	Data struct {
		EntryList []struct {
			ActiveSwitchConf *workMenuConf `json:"active_switch_conf"`
		} `json:"entry_list"`
	} `json:"data"`
}

// workLaunchResponse 是 launch 的最小响应结构。
type workLaunchResponse struct {
	Code int `json:"code"`
	Data struct {
		AssistantBotID json.Number `json:"assistant_bot_id"`
	} `json:"data"`
}

// workModelBucket 是单个账号的工作模式目录缓存。
//
// 分桶的原因是目录由账号的菜单权限决定：全局单份缓存会让后拉取的账号覆盖
// 前一个账号的目录，两个账号的目录互相污染，宿主看到的目录随请求顺序抖动。
type workModelBucket struct {
	// aliases 是该账号最近一次成功拉取的工作模式模型目录。
	aliases []modelAlias
	// fetchedAt 是该目录的拉取时刻。
	fetchedAt time.Time
	// lastErr 是该账号上一次失败的错误；非空且未过期时直接复用，不再打上游。
	lastErr error
	// errAt 是该错误的记录时刻。
	errAt time.Time
	// inflight 是该账号的单飞通道：同一账号的并发刷新只放一个请求出去，
	// 不同账号各有一根，互不等待。
	inflight chan struct{}
}

// workModelCache 缓存工作模式模型菜单，按账号分桶。
//
// 成功结果按账号缓存 workModelDiscoveryTTL；失败结果按 catalogFailureTTL
// 负缓存，避免宿主每次轮询模型列表都把同一个失败请求重打一遍上游。
type workModelCache struct {
	// mu 保护本结构的全部字段。
	mu sync.Mutex
	// aliases 是各账号桶合并出的目录快照，供宿主目录合并读取。
	aliases []modelAlias
	// inflight 是当前刷新批次的通道：非空表示此刻有账号正在刷新目录。
	//
	// 它只表达「有账号正在刷新」这一个事实，不承担跨账号的协调职责：各账号的
	// 单飞由桶内通道承担，不同账号的刷新互不阻塞。保留这个字段是为了让既有
	// 用例能直接断言「单飞标记已释放」。
	inflight chan struct{}
	// buckets 是按归一化账号分桶的目录缓存。
	buckets map[string]*workModelBucket
}

var workAliasCache workModelCache

// workBriefEndpointOverride 是工作模式菜单端点的测试覆盖点；非空时优先使用。
var workBriefEndpointOverride string

// workLaunchEndpointOverride 是启动端点的测试覆盖点；非空时优先使用。
var workLaunchEndpointOverride string

// swapWorkBriefEndpoint 临时覆盖菜单端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-11-27 23:32:00；改动原因：新增，避免测试打真实上游。
func swapWorkBriefEndpoint(endpoint string) func() {
	prev := workBriefEndpointOverride
	workBriefEndpointOverride = endpoint
	return func() { workBriefEndpointOverride = prev }
}

// swapWorkLaunchEndpoint 临时覆盖启动端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-11-27 23:32:00；改动原因：新增，避免测试打真实上游。
func swapWorkLaunchEndpoint(endpoint string) func() {
	prev := workLaunchEndpointOverride
	workLaunchEndpointOverride = endpoint
	return func() { workLaunchEndpointOverride = prev }
}

// workBriefTarget 返回菜单端点地址，测试覆盖点优先。
// [参数] sa: 账号。
// [返回] 完整 URL。
// 最近修改时间：2026-11-27 23:33:00；改动原因：新增，收敛端点选择。
func workBriefTarget(sa *StoredAuth) string {
	if workBriefEndpointOverride != "" {
		return workBriefEndpointOverride
	}
	return endpointURL(sa, workModelDiscoveryPath, nil)
}

// workLaunchTarget 返回启动端点地址，测试覆盖点优先。
// [参数] sa: 账号。
// [返回] 完整 URL。
// 最近修改时间：2026-11-27 23:33:00；改动原因：新增，收敛端点选择。
func workLaunchTarget(sa *StoredAuth) string {
	if workLaunchEndpointOverride != "" {
		return workLaunchEndpointOverride
	}
	return endpointURL(sa, workLaunchPath, nil)
}

// discoverWorkModels 拉取指定账号的工作模式模型菜单。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] 模型别名列表与错误。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，让工作模式模型随上游菜单自动更新。
func discoverWorkModels(sa *StoredAuth, timeout time.Duration) ([]modelAlias, error) {
	if sa == nil {
		return nil, fmt.Errorf("账号为空")
	}
	if timeout <= 0 {
		timeout = modelDiscoveryTimeout
	}

	// 1. 先取 assistant_bot_id：菜单端点必须带它，缺失会返回空列表。
	botID, errBot := fetchAssistantBotID(sa, timeout)
	if errBot != nil {
		return nil, errBot
	}

	// 2. 用 bot_id 拉取菜单。
	body, errMarshal := json.Marshal(map[string]string{"language_code": "zh", "bot_id": botID})
	if errMarshal != nil {
		return nil, fmt.Errorf("构造菜单请求体失败：%w", errMarshal)
	}
	raw, errFetch := postWorkEndpointURL(sa, workBriefTarget(sa), body, timeout)
	if errFetch != nil {
		return nil, errFetch
	}

	var out workBriefResponse
	if errUnmarshal := json.Unmarshal(raw, &out); errUnmarshal != nil {
		return nil, fmt.Errorf("菜单解析失败：%w", errUnmarshal)
	}
	if out.Code != 0 {
		return nil, &upstreamError{Code: out.Code, Message: fmt.Sprintf("菜单端点返回业务错误 %d", out.Code)}
	}
	aliases := workAliasesFromMenu(out)
	if len(aliases) == 0 {
		return nil, fmt.Errorf("菜单没有返回工作模式模型")
	}
	return aliases, nil
}

// fetchAssistantBotID 取账号的 assistant_bot_id。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] bot_id 与错误。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，菜单端点依赖该标识。
func fetchAssistantBotID(sa *StoredAuth, timeout time.Duration) (string, error) {
	raw, errFetch := postWorkEndpointURL(sa, workLaunchTarget(sa), []byte("{}"), timeout)
	if errFetch != nil {
		return "", errFetch
	}
	var out workLaunchResponse
	if errUnmarshal := json.Unmarshal(raw, &out); errUnmarshal != nil {
		return "", fmt.Errorf("启动端点解析失败：%w", errUnmarshal)
	}
	botID := strings.TrimSpace(out.Data.AssistantBotID.String())
	if botID == "" {
		botID = defaultBotID
	}
	return botID, nil
}

// postWorkEndpointURL 向工作模式业务端点发起一次 JSON POST。
// [参数] sa: 账号；target: 完整端点 URL；body: 请求体；timeout: 超时。
// [返回] 响应体与错误。
// 最近修改时间：2026-11-27 23:32:00；改动原因：改为接收完整 URL，便于测试覆盖端点。
func postWorkEndpointURL(sa *StoredAuth, target string, body []byte, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(body)))
	if errReq != nil {
		return nil, fmt.Errorf("构造请求失败：%w", errReq)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Accept", "application/json")
	applyUpstreamHeaders(req)

	client, jar := newUpstreamClient(sa, timeout)
	ticket, errTicket := acquireUpstream(ctx, sa.AuthID, upstreamKindProbe)
	if errTicket != nil {
		return nil, errTicket
	}
	var gateErr error
	defer func() {
		releaseUpstream(ticket, gateErr)
	}()

	resp, errDo := client.Do(req)
	if errDo != nil {
		gateErr = errDo
		return nil, fmt.Errorf("请求上游失败：%w", errDo)
	}
	defer resp.Body.Close()
	defer func() {
		_ = jar.persist(sa)
	}()

	raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if errRead != nil {
		gateErr = errRead
		return nil, fmt.Errorf("读取响应失败：%w", errRead)
	}
	if resp.StatusCode != http.StatusOK {
		gateErr = &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode),
		}
		return nil, gateErr
	}
	return raw, nil
}

// workAliasesFromMenu 从菜单响应里提取工作模式模型并转成别名。
// [参数] resp: 菜单响应。
// [返回] 别名列表（按展示名排序，按 model_item_key 去重）。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，菜单到别名的转换。
func workAliasesFromMenu(resp workBriefResponse) []modelAlias {
	seen := make(map[string]struct{})
	out := make([]modelAlias, 0, 16)
	for _, entry := range resp.Data.EntryList {
		conf := entry.ActiveSwitchConf
		if conf == nil {
			continue
		}
		// 1. 旧形态：菜单项直接平铺，无模式分组。
		if !conf.UseMenuConfV2 {
			for _, item := range conf.MenuConf.ItemList {
				appendWorkAlias(&out, seen, item, 1)
			}
			continue
		}
		// 2. 新形态：按模式分组，只取 agent_mode=1 的工作模式。
		for _, group := range conf.MenuConfV2.ModeList.ItemList {
			if group.AgentMode != 1 {
				continue
			}
			for _, item := range group.ModelList.ItemList {
				appendWorkAlias(&out, seen, item, group.AgentMode)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].ID) < strings.ToLower(out[j].ID)
	})
	return out
}

// appendWorkAlias 把一条菜单模型追加为别名，重复键跳过。
// [参数] out: 结果切片；seen: 已收录的键；item: 菜单项；agentMode: 该模式编号。
// [返回] 无。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，单条菜单模型转换。
func appendWorkAlias(out *[]modelAlias, seen map[string]struct{}, item workMenuEntry, agentMode int) {
	if agentMode != 1 {
		return
	}
	key := strings.TrimSpace(item.ModelItemKey.String())
	if key == "" {
		return
	}
	// 需要升级套餐的模型不出现在目录里：选它只会换来一次付费墙错误。
	if item.SubscribeConfig != nil && item.SubscribeConfig.NeedUpgrade {
		return
	}
	name := strings.TrimSpace(item.Name)

	// 1. 派生稳定 ID：契约表优先，避免上游改版后客户端模型名漂移。
	id := stableCatalogModelID(key, strings.TrimSpace(item.ItemID.String()), name)
	if id == "" {
		id = workAliasID(name, key)
	}
	if _, dupID := seen[id]; dupID {
		return
	}
	seen[id] = struct{}{}

	var extra workModelExtra
	if len(item.ModelExtraParams) > 0 {
		if errExtra := json.Unmarshal(item.ModelExtraParams, &extra); errExtra != nil {
			// 额外参数解析失败只丢档位，不影响模型键可用。
			extra = workModelExtra{}
		}
	}
	alias := modelAlias{
		ID:            id,
		DisplayName:   name,
		Description:   workAliasDescription(name),
		ModelItemKey:  key,
		MemoryProfile: strings.TrimSpace(extra.MemoryProfile.String()),
		TotalWindow:   strings.TrimSpace(extra.TotalWindow.String()),
		Version:       catalogKeyVersion(key),
	}
	if alias.DisplayName == "" {
		alias.DisplayName = alias.ID
	}
	if subtitle := strings.TrimSpace(item.SubTitleName); subtitle != "" {
		alias.Description = subtitle
	}

	// 2. 归一推理档位：菜单给了档位表就完整带上，否则只带默认档位。
	levels, names, defaultLevel := catalogEffortConfig(item.ReasoningEffortConfig)
	alias.EffortLevels = levels
	alias.EffortNames = names
	if defaultLevel > 0 {
		alias.ReasoningEffort = strconv.Itoa(defaultLevel)
	} else if len(levels) > 0 {
		alias.ReasoningEffort = strconv.Itoa(levels[len(levels)-1])
	}
	*out = append(*out, alias)
}

// workAliasID 由展示名派生对外别名；名字含中文时退回模型键。
// [参数] name: 菜单展示名；key: 上游模型键。
// [返回] 对外别名。
// 最近修改时间：2026-11-27 23:38:00；改动原因：中文名不再派生出与既有别名冲突的片段。
func workAliasID(name, key string) string {
	// 1. 中文名（如「豆包 2.1 Pro」）直接取模型键，避免派生出 2.1-pro 这类冲突片段。
	for _, r := range name {
		if r >= 0x4E00 && r <= 0x9FFF {
			return strings.TrimPrefix(key, "person-")
		}
	}

	// 2. 纯拉丁名按小写、空格转连字符派生。
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" {
		id = strings.TrimPrefix(key, "person-")
	}
	return id
}

// workAliasDescription 生成菜单模型的说明。
// [参数] name: 菜单展示名。
// [返回] 说明文本。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，说明随上游菜单动态生成。
func workAliasDescription(name string) string {
	if strings.TrimSpace(name) == "" {
		return "上游模型菜单项。"
	}
	return fmt.Sprintf("%s，由上游模型菜单实时提供。", name)
}

// cachedWorkModels 返回工作模式模型别名，命中缓存时直接复用。
//
// 缓存按账号分桶：每个账号一份目录，互不覆盖；当前执行账号没有缓存时实时拉取。
// [参数] sa: 账号；force: true 表示忽略缓存强制刷新。
// [返回] 别名列表与错误。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，按账号缓存菜单结果。
// 最近修改时间：2026-12-17 16:30:00；改动原因：按账号分桶，后拉账号不再覆盖前一个账号的目录。
func cachedWorkModels(sa *StoredAuth, force bool) ([]modelAlias, error) {
	if sa == nil {
		return nil, fmt.Errorf("账号为空")
	}

	// 1. 先看失败负缓存：同一账号刚失败过就不要再打上游。
	//
	// 顺序必须在成功缓存之前：刷新失败时旧目录仍保留，若先命中成功缓存，
	// 负缓存永远不生效，宿主的模型列表轮询会每秒重打一次上游。
	if errRecent := workModelsRecentFailure(sa.AuthID, force); errRecent != nil {
		return nil, errRecent
	}
	// 2. 成功缓存。
	if cached, ok := workModelsCached(sa.AuthID, force); ok {
		return cached, nil
	}

	// 3. 单飞：同一账号的并发刷新只放一个请求出去，其余等它落缓存。
	//
	// 单飞按账号分桶：不同账号各有各的通道，互不等待。原先的全局单飞会让
	// 一个账号的刷新把其它账号的刷新一起堵住。
	release, leader := workModelsAcquireFetch(sa.AuthID)
	if !leader {
		<-release
		if cached, ok := workModelsCached(sa.AuthID, false); ok {
			return cached, nil
		}
		if errRecent := workModelsRecentFailure(sa.AuthID, false); errRecent != nil {
			return nil, errRecent
		}
		return nil, fmt.Errorf("菜单刷新协调失败")
	}

	aliases, errDiscover := discoverWorkModels(sa, modelDiscoveryTimeout)
	workModelsStoreFetch(sa.AuthID, aliases, errDiscover)
	return aliases, errDiscover
}

// workModelCacheKey 归一化账号标识，作为目录缓存的桶键。
//
// 归一化口径与锚点表一致（去空白、去 .json 后缀、转小写）：宿主侧候选 ID 与
// 插件侧本地账号标识形态不同，不归一化会把同一个账号拆成两个桶，目录仍然互相覆盖。
// [参数] authID: 账号标识。
// [返回] 归一化后的桶键；输入为空时返回空串。
// 最近修改时间：2026-12-17 16:30:00；改动原因：新增，桶键归一化。
func workModelCacheKey(authID string) string {
	return anchorAuthKey(authID)
}

// workModelsCached 读取成功缓存。
// [参数] authID: 账号标识；force: true 时忽略缓存。
// [返回] 缓存的别名副本与是否命中。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，从 cachedWorkModels 抽出便于单飞复用。
// 最近修改时间：2026-12-17 16:30:00；改动原因：改为按账号分桶读取。
func workModelsCached(authID string, force bool) ([]modelAlias, bool) {
	if force {
		return nil, false
	}
	key := workModelCacheKey(authID)
	workAliasCache.mu.Lock()
	defer workAliasCache.mu.Unlock()
	bucket, ok := workAliasCache.buckets[key]
	if !ok || bucket == nil || len(bucket.aliases) == 0 {
		return nil, false
	}
	if time.Since(bucket.fetchedAt) >= workModelDiscoveryTTL {
		return nil, false
	}
	out := make([]modelAlias, len(bucket.aliases))
	copy(out, bucket.aliases)
	return out, true
}

// workModelsRecentFailure 读取失败负缓存。
// [参数] authID: 账号标识；force: true 时忽略负缓存（用户主动刷新要重试）。
// [返回] 未过期的上次错误；无负缓存时返回 nil。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，失败也要缓存，避免轮询打爆上游。
// 最近修改时间：2026-12-17 16:30:00；改动原因：改为按账号分桶读取。
func workModelsRecentFailure(authID string, force bool) error {
	if force {
		return nil
	}
	key := workModelCacheKey(authID)
	workAliasCache.mu.Lock()
	defer workAliasCache.mu.Unlock()
	bucket, ok := workAliasCache.buckets[key]
	if !ok || bucket == nil || bucket.lastErr == nil {
		return nil
	}
	if time.Since(bucket.errAt) >= catalogFailureTTL {
		return nil
	}
	return bucket.lastErr
}

// workModelsAcquireFetch 取得账号级单飞权。
//
// 单飞按账号分桶：同一账号的并发刷新只放一个请求出去，不同账号互不阻塞。
// 全局批次通道只表达「此刻有账号正在刷新目录」，不承担跨账号的协调职责。
// [参数] authID: 账号标识。
// [返回] leader 为 true 时 release 供自己调用；否则阻塞在 release 上等结果。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，避免并发刷新重复打上游。
// 最近修改时间：2026-12-17 16:30:00；改动原因：改为账号级单飞，并保留全局批次通道形态。
func workModelsAcquireFetch(authID string) (chan struct{}, bool) {
	key := workModelCacheKey(authID)
	workAliasCache.mu.Lock()
	defer workAliasCache.mu.Unlock()
	if workAliasCache.buckets == nil {
		workAliasCache.buckets = map[string]*workModelBucket{}
	}
	bucket, ok := workAliasCache.buckets[key]
	if !ok || bucket == nil {
		bucket = &workModelBucket{}
		workAliasCache.buckets[key] = bucket
	}

	// 1. 该账号已有刷新在飞：后到的等待同一条通道。
	if bucket.inflight != nil {
		return bucket.inflight, false
	}

	// 2. 该账号没有刷新在飞：占一条通道。
	done := make(chan struct{})
	bucket.inflight = done
	// 3. 登记进全局批次：批次通道只表达「此刻有账号正在刷新目录」。
	if workAliasCache.inflight == nil {
		workAliasCache.inflight = make(chan struct{})
	}
	return done, true
}

// workModelsStoreFetch 写回一次刷新结果并释放单飞权。
// [参数] authID: 账号标识；aliases: 成功结果；errDiscover: 失败原因。
// [返回] 无。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，成功与失败分别落缓存。
// 最近修改时间：2026-12-17 16:30:00；改动原因：写入落到账号桶，并重建宿主目录的合并视图。
func workModelsStoreFetch(authID string, aliases []modelAlias, errDiscover error) {
	key := workModelCacheKey(authID)
	workAliasCache.mu.Lock()
	defer workAliasCache.mu.Unlock()
	if workAliasCache.buckets == nil {
		workAliasCache.buckets = map[string]*workModelBucket{}
	}
	bucket, ok := workAliasCache.buckets[key]
	if !ok || bucket == nil {
		bucket = &workModelBucket{}
		workAliasCache.buckets[key] = bucket
	}

	done := bucket.inflight
	bucket.inflight = nil
	// 1. 失败不清空既有成功缓存：旧目录仍可用，比空目录强。
	if errDiscover != nil {
		bucket.lastErr = errDiscover
		bucket.errAt = time.Now()
	} else {
		bucket.aliases = aliases
		bucket.fetchedAt = time.Now()
		bucket.lastErr = nil
		bucket.errAt = time.Time{}
	}

	// 2. 重建宿主目录的合并视图：各账号的目录按模型键去重后合并。
	workAliasCache.aliases = workModelMergedAliasesLocked()

	// 3. 释放批次通道：没有任何账号在刷新时关掉它。
	//
	// 判定看各桶还有没有在飞的刷新：批次通道本身不参与等待，等待由账号级通道承担。
	if !workModelAnyInflightLocked() {
		if workAliasCache.inflight != nil {
			close(workAliasCache.inflight)
			workAliasCache.inflight = nil
		}
	}
	if done != nil {
		close(done)
	}
}

// workModelAnyInflightLocked 判断是否还有账号正在刷新目录。
// [参数] 无。
// [返回] 还有账号在刷新时返回 true。
// 最近修改时间：2026-12-17 16:30:00；改动原因：新增，批次释放判定。
func workModelAnyInflightLocked() bool {
	for _, bucket := range workAliasCache.buckets {
		if bucket != nil && bucket.inflight != nil {
			return true
		}
	}
	return false
}

// workModelMergedAliasesLocked 合并各账号桶的目录，供宿主目录读取。
//
// 合并语义与既有目录合并保持一致：按 model_item_key 去重，先出现的优先。
// 桶按账号键排序后合并，保证同一批目录每次合并出的顺序一致，宿主看到的目录
// 不会因为 map 遍历顺序随机而抖动。
// [参数] 无。
// [返回] 合并后的别名列表。
// 最近修改时间：2026-12-17 16:30:00；改动原因：新增，分桶后的目录合并视图。
func workModelMergedAliasesLocked() []modelAlias {
	keys := make([]string, 0, len(workAliasCache.buckets))
	for key := range workAliasCache.buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	merged := make([]modelAlias, 0, 16)
	seen := make(map[string]struct{}, 16)
	for _, key := range keys {
		bucket := workAliasCache.buckets[key]
		if bucket == nil {
			continue
		}
		for _, alias := range bucket.aliases {
			modelKey := strings.TrimSpace(alias.ModelItemKey)
			if modelKey != "" {
				if _, dup := seen[modelKey]; dup {
					continue
				}
				seen[modelKey] = struct{}{}
			}
			merged = append(merged, alias)
		}
	}
	return merged
}

// refreshWorkModels 尝试刷新工作模式菜单缓存。
//
// 刷新失败只记日志，目录继续用静态别名兜底，不阻断模型列表可用性。
// [参数] sa: 账号。
// [返回] 无。
// 最近修改时间：2026-11-27 23:30:00；改动原因：新增，目录刷新入口。
func refreshWorkModels(sa *StoredAuth) {
	if _, errRefresh := cachedWorkModels(sa, false); errRefresh != nil {
		log.Printf("[doubao] 工作模式菜单刷新失败：%v", errRefresh)
	}
}

// workModelsSnapshot 返回当前缓存的工作模式模型（无缓存时为空）。
//
// 返回的是各账号桶合并出的宿主可见目录：分桶只改缓存结构，宿主看到的目录
// 语义不变（仍是一份合并视图），面板不会因为分桶而少条目。
// [参数] 无。
// [返回] 别名列表副本。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，供目录合并读取缓存。
// 最近修改时间：2026-12-17 16:30:00；改动原因：改为返回分桶后的合并视图。
func workModelsSnapshot() []modelAlias {
	workAliasCache.mu.Lock()
	defer workAliasCache.mu.Unlock()
	if len(workAliasCache.aliases) == 0 {
		return nil
	}
	out := make([]modelAlias, len(workAliasCache.aliases))
	copy(out, workAliasCache.aliases)
	return out
}

// workModelUnassignedEnv 是未投放账号排除的开关环境变量名。
//
// 取值 "1" 才启用排除，默认关闭：本轮未取到未投放账号占比的真实数据
// （计划 GAP-D-001），排除动作的阈值与回滚分支只能靠用例保证，生产默认不改行为。
const workModelUnassignedEnv = "CPA_PLUGIN_DOUBAO_WORK_MODEL_EXCLUDE_UNASSIGNED"

// workModelUnassignedThreshold 是未投放账号占比超过该值时回滚为只告警。
//
// 阈值取 0.5：排除动作若把一半以上的账号都踢出候选集，说明判定口径本身
// 可能有问题（上游改版、投放策略调整），此时只告警更安全。
const workModelUnassignedThreshold = 0.5

// workModelUnassignedWindow 是未投放观测的有效期。
//
// 观测是时间敏感的：上游改版或账号被补投之后，旧命中不再成立，继续沿用
// 会把账号永久排除。窗口与降职观测窗口同量级（三十分钟），到期后旧命中
// 自动失效，需要重新命中才会再次被记为未投放。
const workModelUnassignedWindow = 30 * time.Minute

// workModelUnassignedCode 是上游表示「该账号未被投放到工作模式」的业务码。
//
// 它同时也是模型级冷却的判据（见 cooldown_model.go 的 classifyCooldownScope）：
// 该账号的工作模式通道不可用，但同账号的技能模式仍然可用。
const workModelUnassignedCode = -1

// workModelUnassignedEntry 是单个账号的未投放观测记录。
type workModelUnassignedEntry struct {
	// hits 是该账号命中未投放业务码的次数。
	hits int
	// updatedAt 是最后一次命中的时刻。
	updatedAt time.Time
}

// workModelUnassignedTable 记录各账号的未投放观测。
var (
	// workModelUnassignedMu 保护 workModelUnassignedState。
	workModelUnassignedMu sync.Mutex
	// workModelUnassignedState 是账号键到未投放观测记录的映射。
	workModelUnassignedState = map[string]workModelUnassignedEntry{}
)

// noteWorkModelUnassigned 记录一次「账号未被投放到工作模式」的事实。
//
// 落点是账号级而不是模型级：模型级冷却账本记的是「该账号的该模型不可用」，
// 那是某一个模型键的结论；「这个账号根本没被投放到工作模式」是账号级事实，
// 同一账号的所有工作模式模型都会打不通。两者混在一起会让统计口径失真。
//
// [参数] authID: 账号标识；code: 上游业务码；observedAt: 命中时刻。
// [返回] 无。
// 最近修改时间：2026-12-17 16:40:00；改动原因：新增，账号级未投放观测载体。
func noteWorkModelUnassigned(authID string, code int, observedAt time.Time) {
	if code != workModelUnassignedCode {
		return
	}
	key := workModelCacheKey(authID)
	if key == "" {
		return
	}
	workModelUnassignedMu.Lock()
	defer workModelUnassignedMu.Unlock()
	entry := workModelUnassignedState[key]
	entry.hits++
	entry.updatedAt = observedAt
	workModelUnassignedState[key] = entry
}

// workModelUnassignedAccounts 列出在观测窗口内被判为未投放的账号。
//
// 判据是「在观测窗口内命中过未投放业务码」：单次命中就永久排除会把偶发误报
// 变成永久损失，因此窗口与判定口径都写死在本文件里，用例可复现。
//
// [参数] 无。
// [返回] 账号键列表（按字典序，保证输出稳定）。
// 最近修改时间：2026-12-17 16:40:00；改动原因：新增，未投放账号清单。
// 最近修改时间：2026-12-17 18:10:00；改动原因：加观测窗口，过期命中不再生效。
func workModelUnassignedAccounts() []string {
	workModelUnassignedMu.Lock()
	defer workModelUnassignedMu.Unlock()
	now := time.Now()
	out := make([]string, 0, len(workModelUnassignedState))
	for key, entry := range workModelUnassignedState {
		if entry.hits <= 0 {
			continue
		}
		// 观测窗口外的旧命中不再生效：上游补投或改版之后账号可能已恢复。
		if now.Sub(entry.updatedAt) >= workModelUnassignedWindow {
			continue
		}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// workModelUnassignedRatio 返回未投放账号在候选池中的占比。
//
// 分子分母都取交集口径：分子是「候选池里被判为未投放的账号数」，分母是
// 「候选池账号总数」。观测表里可能残留早已不在候选池中的账号（账号被删、
// 被停用），把它们算进分子会让占比失真到足以触发误回滚。
//
// [参数] candidateKeys: 候选池账号的归一化键列表。
// [返回] 占比，取值 0~1；候选池为空时返回 0。
// 最近修改时间：2026-12-17 16:40:00；改动原因：新增，占比统计。
// 最近修改时间：2026-12-17 18:10:00；改动原因：改为候选池交集口径。
func workModelUnassignedRatio(candidateKeys []string) float64 {
	if len(candidateKeys) == 0 {
		return 0
	}
	unassigned := make(map[string]struct{})
	for _, key := range workModelUnassignedAccounts() {
		unassigned[key] = struct{}{}
	}
	hit := 0
	for _, key := range candidateKeys {
		if _, ok := unassigned[key]; ok {
			hit++
		}
	}
	return float64(hit) / float64(len(candidateKeys))
}

// workModelExcludeUnassigned 判断是否应当把未投放账号排除出候选集。
//
// 两个前提都要满足才排除：
//  1. 排除开关已打开。默认关闭：本轮没有未投放占比的真实数据。
//  2. 占比不超过阈值。占比过高说明判定口径可能失灵，此时只告警不排除。
//
// [参数] candidateKeys: 候选池账号的归一化键列表。
// [返回] 排除时返回 true；只告警时返回 false。
// 最近修改时间：2026-12-17 16:40:00；改动原因：新增，排除判据与回滚分支。
// 最近修改时间：2026-12-17 18:10:00；改动原因：占比改为候选池交集口径。
func workModelExcludeUnassigned(candidateKeys []string) bool {
	if strings.TrimSpace(os.Getenv(workModelUnassignedEnv)) != "1" {
		return false
	}
	if len(candidateKeys) == 0 {
		return false
	}
	ratio := workModelUnassignedRatio(candidateKeys)
	if ratio > workModelUnassignedThreshold {
		log.Printf("[doubao] 未投放账号占比 %.2f 超过阈值 %.2f，本轮只告警不排除", ratio, workModelUnassignedThreshold)
		return false
	}
	return ratio > 0
}

// workModelExcludedAccounts 返回此刻真正被排除出候选集的账号清单。
//
// 三道闸依次生效：
//  1. 开关关闭：清单为空，账号照常进候选集。
//  2. 占比超阈值：清单为空，只告警不排除（判定口径可能失灵）。
//  3. 正常：返回候选池里被判为未投放的账号清单。
//
// [参数] candidateKeys: 候选池账号的归一化键列表。
// [返回] 被排除的账号键列表。
// 最近修改时间：2026-12-17 17:20:00；改动原因：新增，排除动作与观测事实分离。
// 最近修改时间：2026-12-17 18:10:00；改动原因：只返回候选池内的未投放账号。
func workModelExcludedAccounts(candidateKeys []string) []string {
	if !workModelExcludeUnassigned(candidateKeys) {
		return nil
	}
	unassigned := make(map[string]struct{})
	for _, key := range workModelUnassignedAccounts() {
		unassigned[key] = struct{}{}
	}
	out := make([]string, 0, len(unassigned))
	for _, key := range candidateKeys {
		if _, ok := unassigned[key]; ok {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// noteWorkModelUnassignedFromError 从一次上游失败里取业务码并记未投放观测。
//
// 业务码取自 upstreamError：只有该形态的错误才带业务码，其它错误（传输层
// 失败等）没有业务码，天然不构成「未投放」判定。
//
// 观测只对工作模式生效：业务码 -1 表示「该账号的工作模式通道未被投放」，
// 技能管线（agent_mode=2）走的是另一条上游通道，它返回 -1 说的是别的事。
// 把技能管线的 -1 记进工作模式观测表，会误伤同账号的工作模式通道。
//
// [参数] sa: 执行账号；mode: 本次请求的生成模式；err: 本次失败；observedAt: 命中时刻。
// [返回] 无。
// 最近修改时间：2026-12-17 16:40:00；改动原因：新增，失败到观测的接线。
// 最近修改时间：2026-12-17 18:10:00；改动原因：限定在工作模式作用域内观测。
func noteWorkModelUnassignedFromError(sa *StoredAuth, mode generationMode, err error, observedAt time.Time) {
	if sa == nil || err == nil {
		return
	}
	if !mode.WorkMode {
		return
	}
	_, code := classifyUpstreamError(err)
	noteWorkModelUnassigned(sa.AuthID, code, observedAt)
}

// resetWorkModelCache 清空工作模式模型缓存（供测试与账号切换使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-11-27 23:20:00；改动原因：新增，缓存复位入口。
// 最近修改时间：2026-12-17 16:30:00；改动原因：新增，账号桶与批次一并复位。
func resetWorkModelCache() {
	workAliasCache.mu.Lock()
	workAliasCache.aliases = nil
	workAliasCache.buckets = nil
	workAliasCache.inflight = nil
	workAliasCache.mu.Unlock()
}
