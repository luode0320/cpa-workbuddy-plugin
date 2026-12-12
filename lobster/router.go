package main

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 路由模块负责把客户端请求的模型别名锁定到 lobster-provider。
//
// 背景：宿主把同名客户端模型合并成跨 provider 的候选池，再按凭据级
// priority 的最高档筛选。lobster 凭据没有 priority（等价于 0），因此
// deepseek-v4.1-flash、free 这类与其它 provider 同名的模型在选路阶段
// 就被剔除，lobster 永远不会被尝试。插件自带的 alias_prefix 只能改客户端
// 可见名，属于换名字而不是修路由。
//
// 宿主提供的 ModelRouter 能力可以在模型到 provider 的解析之前给出决策，
// 并把执行 provider 锁定为唯一值，从而绕开同名候选池竞争。宿主侧是只读的
// 第三方模块，所有改动都落在本插件内。

// hostAliasTable 保存宿主下发的 OAuth 别名表与排除清单，按 provider 频道分组。
//
// 别名表随宿主配置变化，来源有三个：auth.parse、model.for_auth 和
// model.static，三者都会下发最新快照，因此这里以最后一次收到的为准。
var hostAliasTable struct {
	sync.RWMutex
	byChannel    map[string][]pluginapi.ModelAlias
	excludedByCh map[string][]string
}

// rememberHostAliases 用宿主下发的配置摘要刷新本地快照。
//
// [参数] summary 宿主配置摘要，OAuthModelAlias 按 provider 频道分组，
// ExcludedModels 为宿主侧隐藏的模型。
// [返回] 无。
// 最近修改时间：2026-12-13 02:40:00；改动原因：新增 ModelRouter 路由需要
// 知道本 provider 拥有的别名，才能只认领属于自己的那部分。
func rememberHostAliases(summary pluginapi.HostConfigSummary) {
	out := make(map[string][]pluginapi.ModelAlias, len(summary.OAuthModelAlias))
	excluded := make(map[string][]string, len(summary.ExcludedModels))
	for channel, aliases := range summary.OAuthModelAlias {
		key := strings.ToLower(strings.TrimSpace(channel))
		if key == "" {
			continue
		}
		clean := make([]pluginapi.ModelAlias, 0, len(aliases))
		for _, alias := range aliases {
			name := strings.TrimSpace(alias.Name)
			value := strings.TrimSpace(alias.Alias)
			if name == "" || value == "" {
				continue
			}
			clean = append(clean, pluginapi.ModelAlias{Name: name, Alias: value})
		}
		if len(clean) == 0 {
			continue
		}
		out[key] = clean
	}
	for channel, models := range summary.ExcludedModels {
		key := strings.ToLower(strings.TrimSpace(channel))
		if key == "" {
			continue
		}
		clean := make([]string, 0, len(models))
		for _, model := range models {
			if trimmed := strings.TrimSpace(model); trimmed != "" {
				clean = append(clean, trimmed)
			}
		}
		if len(clean) == 0 {
			continue
		}
		excluded[key] = clean
	}
	// 整体替换：宿主清空别名表时，旧快照必须一起失效，否则会认领已被删除的别名。
	hostAliasTable.Lock()
	hostAliasTable.byChannel = out
	hostAliasTable.excludedByCh = excluded
	hostAliasTable.Unlock()
}

// hostAliasesFor 返回指定 provider 频道的别名列表。
//
// [参数] channel provider 频道，例如 lobster-provider。
// [返回] 该频道下的别名列表；没有快照时返回 nil。
// 最近修改时间：2026-12-13 02:40:00；改动原因：路由决策需要按频道取别名。
func hostAliasesFor(channel string) []pluginapi.ModelAlias {
	key := strings.ToLower(strings.TrimSpace(channel))
	if key == "" {
		return nil
	}
	hostAliasTable.RLock()
	defer hostAliasTable.RUnlock()
	aliases := hostAliasTable.byChannel[key]
	if len(aliases) == 0 {
		return nil
	}
	out := make([]pluginapi.ModelAlias, len(aliases))
	copy(out, aliases)
	return out
}

// hostExcludedModels 返回指定 provider 频道被宿主隐藏的模型。
//
// [参数] channel provider 频道，例如 lobster-provider。
// [返回] 被排除的模型名列表；没有快照时返回 nil。
// 最近修改时间：2026-12-13 02:40:00；改动原因：被宿主排除的上游模型
// 不应再被本插件的路由认领。
func hostExcludedModels(channel string) []string {
	key := strings.ToLower(strings.TrimSpace(channel))
	if key == "" {
		return nil
	}
	hostAliasTable.RLock()
	defer hostAliasTable.RUnlock()
	excluded := hostAliasTable.excludedByCh[key]
	if len(excluded) == 0 {
		return nil
	}
	out := make([]string, len(excluded))
	copy(out, excluded)
	return out
}

// splitThinkingSuffix 拆出模型名里的 thinking 后缀。
//
// 与宿主 internal/thinking.ParseSuffix 的语义保持一致：取最后一个左括号，
// 且整串必须以右括号结尾，否则视为没有后缀。宿主按同一个规则判定基名，
// 插件必须一致，否则带后缀的客户端请求匹配不到别名表。
//
// [参数] model 客户端请求的模型名。
// [返回] 基名、后缀原文与是否带后缀。
// 最近修改时间：2026-12-13 02:40:00；改动原因：别名匹配需要去掉 thinking 后缀。
func splitThinkingSuffix(model string) (base string, suffix string, hasSuffix bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", "", false
	}
	lastOpen := strings.LastIndex(model, "(")
	if lastOpen == -1 || !strings.HasSuffix(model, ")") {
		return model, "", false
	}
	return strings.TrimSpace(model[:lastOpen]), model[lastOpen+1 : len(model)-1], true
}

// routeDecision 是一次路由判定的结果。
//
// 拆成独立结构是为了让判定逻辑可以在不触碰宿主 RPC 的前提下被单元测试覆盖。
type routeDecision struct {
	// Handled 表示插件给出了路由决策。
	Handled bool
	// ClientModel 是交给宿主的客户端可见模型名，必须是凭据注册时使用的别名。
	ClientModel string
	// UpstreamModel 是别名对应的上游模型名，仅用于诊断。
	UpstreamModel string
	// Reason 是诊断原因。
	Reason string
}

// decideRoute 依据宿主别名表和本插件的模型目录判定路由。
//
// [参数] requestedModel 客户端请求的模型名，可能带 thinking 后缀。
// [返回] 路由判定结果。
// 最近修改时间：2026-12-13 02:40:00；改动原因：新增 ModelRouter 路由，
// 需要一个纯函数承载认领哪个别名、还原成哪个上游模型的判定。
func decideRoute(requestedModel string) routeDecision {
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return routeDecision{}
	}

	// 1. thinking 后缀是客户端可见模型名的一部分，别名匹配必须用基名，
	//    否则 deepseek-v4.1-flash(high) 这类请求匹配不到别名表。
	baseModel, rawSuffix, hasSuffix := splitThinkingSuffix(model)
	if baseModel == "" {
		baseModel = model
	}

	// 2. 只认领本 provider 频道下的别名。其它频道的别名属于别的 provider，
	//    认领它们会把流量从正确的 provider 抢走。
	aliases := hostAliasesFor(providerName)
	if len(aliases) == 0 {
		return routeDecision{}
	}

	// 3. 在别名表里找客户端请求名对应的上游模型。
	upstream := ""
	for _, alias := range aliases {
		if !strings.EqualFold(strings.TrimSpace(alias.Alias), baseModel) {
			continue
		}
		candidate := strings.TrimSpace(alias.Name)
		if candidate == "" {
			continue
		}
		upstream = candidate
		break
	}
	if upstream == "" {
		return routeDecision{}
	}

	// 4. 别名同时被其它频道声明时不争抢。宿主会把同名客户端模型合并成
	//    跨 provider 候选池，多方同时声明时抢走会把流量从别的 provider 抢走，
	//    也会让本插件承担对方模型的额度消耗。
	if rival := rivalChannelForAlias(baseModel); rival != "" {
		return routeDecision{
			Handled: false,
			Reason:  "alias " + baseModel + " is also declared by " + rival,
		}
	}

	// 5. 只有本插件确实能服务的上游模型才认领。别名指向一个本插件不提供的
	//    模型时，放手让宿主按原有逻辑选路，比强行路由到失败更安全。
	if !lobsterServesModel(upstream) {
		return routeDecision{
			Handled: false,
			Reason:  "alias upstream model " + upstream + " is not served by lobster",
		}
	}

	// 6. 目标模型必须是客户端可见别名：宿主按注册模型名给凭据分片，
	//    填上游源模型会命中空分片导致选路失败。thinking 后缀一并保留。
	clientModel := baseModel
	if hasSuffix && rawSuffix != "" {
		clientModel = baseModel + "(" + rawSuffix + ")"
	}

	return routeDecision{
		Handled:       true,
		ClientModel:   clientModel,
		UpstreamModel: upstream,
		Reason:        "lobster alias claimed for provider " + providerName,
	}
}

// rivalChannelForAlias 返回同样声明了该别名的其它 provider 频道。
//
// [参数] alias 客户端可见的别名。
// [返回] 竞争频道名；没有其它频道声明时返回空串。
// 最近修改时间：2026-12-13 02:40:00；改动原因：多频道同时声明同一别名时
// 本插件不参与争抢，把流量留给既有归属。
func rivalChannelForAlias(alias string) string {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return ""
	}
	hostAliasTable.RLock()
	defer hostAliasTable.RUnlock()
	for channel, aliases := range hostAliasTable.byChannel {
		if channel == providerName {
			continue
		}
		for _, item := range aliases {
			if strings.EqualFold(strings.TrimSpace(item.Alias), alias) {
				return channel
			}
		}
	}
	return ""
}

// lobsterServesModel 判断本插件当前是否能提供该上游模型。
//
// [参数] model 上游模型名。
// [返回] true 表示本插件的服务目录覆盖该模型。
// 最近修改时间：2026-12-13 02:40:00；改动原因：避免把别名路由到本插件
// 不提供的模型上。
func lobsterServesModel(model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	// 1. 被插件配置排除的模型一律不认领。
	if modelExcluded(model) {
		return false
	}
	// 2. 宿主侧隐藏的上游模型同样不认领：宿主不会再为它注册凭据模型。
	if hostModelExcluded(model) {
		return false
	}
	// 3. 插件自带的 alias_prefix 会把上游模型改写成带前缀的可见名，
	//    此时上游模型名本身仍是真实模型，需要按可见名反查后再判断。
	if resolved := resolveUpstreamModel(model); resolved != model {
		model = resolved
	}
	// 4. 与宿主别名表里的上游模型名比对：别名表用的就是插件注册模型时
	//    使用的 provider-native id，两边同源。
	for _, alias := range hostAliasesFor(providerName) {
		if strings.EqualFold(strings.TrimSpace(alias.Name), model) {
			return true
		}
	}
	// 5. 回退到静态目录：静态表是上游目录的超集，冷启动阶段也能判定。
	for _, spec := range staticModels {
		if strings.EqualFold(spec.modelID, model) {
			return true
		}
	}
	return false
}

// hostModelExcluded 判断宿主是否已隐藏该上游模型。
//
// [参数] model 上游模型名。
// [返回] true 表示宿主侧对该频道隐藏了该模型。
// 最近修改时间：2026-12-13 02:40:00；改动原因：宿主隐藏的模型不能被路由认领。
func hostModelExcluded(model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	for _, excluded := range hostExcludedModels(providerName) {
		if strings.EqualFold(strings.TrimSpace(excluded), model) {
			return true
		}
	}
	return false
}

// handleModelRoute 响应宿主的模型路由请求。
//
// [参数] raw 宿主下发的路由请求 JSON。
// [返回] 路由决策响应。
// 最近修改时间：2026-12-13 02:40:00；改动原因：新增 ModelRouter 能力，
// 让宿主在模型到 provider 解析之前拿到本插件的路由决策。
func handleModelRoute(raw []byte) ([]byte, error) {
	var req pluginapi.ModelRouteRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	decision := decideRoute(req.RequestedModel)
	if !decision.Handled {
		return okEnvelope(pluginapi.ModelRouteResponse{
			Handled: false,
			Reason:  decision.Reason,
		})
	}
	return okEnvelope(pluginapi.ModelRouteResponse{
		Handled:    true,
		TargetKind: pluginapi.ModelRouteTargetProvider,
		// 目标 provider 必须是本插件的 provider key，宿主据此把执行锁定到
		// lobster-provider，不再进入跨 provider 的同名候选池。
		Target: providerName,
		// 目标模型是客户端可见别名，不是上游源模型。宿主按注册模型名给凭据
		// 分片，填源模型会命中空分片；宿主在执行期还会把别名反解回上游名。
		TargetModel: decision.ClientModel,
		Reason:      decision.Reason,
	})
}
