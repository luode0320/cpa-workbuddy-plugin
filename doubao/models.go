package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

// 本文件负责直连模型目录解析、稳定别名生成、按账号缓存与 /chat/completion 请求体构造。

// modelIDPrefix 是对外模型名的前缀。
const modelIDPrefix = "doubao/"

// referenceCreated 是目录条目的固定创建时间。
//
// 用固定值而非 time.Now()：该字段参与客户端缓存判定，每次轮询都变化会让
// 客户端误以为模型目录在不停更新。
const referenceCreated = 1767225600 // 2026-01-01T00:00:00Z

// directEffortLevels 是上游推理强度档位，下标加一即接口数字档位。
var directEffortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// directModel 是直连模型目录条目，携带请求所需的模型主键、模式与推理档位。
type directModel struct {
	ID               string
	Name             string
	IsDefault        bool
	Efforts          []string
	DefaultEffort    string
	Available        bool
	ItemID           string
	ModelItemKey     string
	ModelExtraParams map[string]any
	ModeID           string
	AgentMode        string
}

// directModelCacheEntry 是单个账号的模型目录缓存。
type directModelCacheEntry struct {
	models    []directModel
	expiresAt time.Time
}

var (
	// directModelCacheMu 保护模型目录缓存。
	directModelCacheMu sync.Mutex
	// directModelCache 按账号标识缓存模型目录。
	directModelCache = make(map[string]*directModelCacheEntry)
	// directLastModelCatalog 保存最近一次成功模型目录，供静态目录兜底。
	directLastModelCatalog []directModel
)

// normalizeModelName 归一化客户端传入的模型名。
//
// 处理三类常见写法：大小写差异、"doubao/" 前缀、":latest" 后缀。
// [参数] requested: 原始模型名。
// [返回] 去掉前缀与后缀的裸别名。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用模型名归一入口。
func normalizeModelName(requested string) string {
	name := strings.TrimSpace(requested)
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimSuffix(name, ":latest")
	return name
}

// directEffortNumber 把推理强度名称转成接口数字档位。
// [参数] effort: 档位名称。
// [返回] 1 至 7 的数字档位；无法识别时返回 0。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 CLI 推理档位编码。
func directEffortNumber(effort string) int {
	name := strings.ToLower(strings.TrimSpace(effort))
	for i, item := range directEffortLevels {
		if name == item {
			return i + 1
		}
	}
	switch name {
	case "extra-high", "extra high":
		return 6
	}
	return 0
}

// directEffortFromNumber 把接口数字档位转成推理强度名称。
// [参数] value: JSON 数字值。
// [返回] 档位名称；越界时返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模型档位解析。
func directEffortFromNumber(value any) string {
	level, ok := directCodeInt(value)
	if !ok || level < 1 || level > int64(len(directEffortLevels)) {
		return ""
	}
	return directEffortLevels[level-1]
}

// directSameID 比较两个标识值是否相同。
// [参数] left: 左值；right: 右值。
// [返回] 均非空且文本相等时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模型与模式标识比较。
func directSameID(left, right any) bool {
	leftText := strings.TrimSpace(directCodeText(left))
	rightText := strings.TrimSpace(directCodeText(right))
	return leftText != "" && rightText != "" && leftText == rightText
}

// directStringifyExtraParams 把模型额外参数转成字符串值对象。
// [参数] raw: 上游原始参数对象。
// [返回] 键值均为字符串的参数对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 CLI 参数序列化口径。
func directStringifyExtraParams(raw any) map[string]any {
	out := map[string]any{}
	obj := directAsMap(raw)
	if obj == nil {
		return out
	}
	for key, value := range obj {
		switch typed := value.(type) {
		case string:
			out[key] = typed
		case json.Number:
			out[key] = typed.String()
		case float64:
			out[key] = strconv.FormatFloat(typed, 'f', -1, 64)
		case bool:
			if typed {
				out[key] = "true"
			} else {
				out[key] = "false"
			}
		}
	}
	return out
}

// directModelOptionOf 把菜单模型项展开成直连模型条目。
// [参数] item: 模型项；mode: 所属模式；defaultID: 默认模型标识；rememberedEffort: 会话记住的推理档位。
// [返回] 模型条目；标识为空时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 modelOptionOf 解析逻辑。
func directModelOptionOf(item, mode map[string]any, defaultID, rememberedEffort string) *directModel {
	if item == nil {
		return nil
	}
	itemID := strings.TrimSpace(directCodeText(item["item_id"]))
	modelItemKey := strings.TrimSpace(directCodeText(item["model_item_key"]))
	id := modelItemKey
	if id == "" {
		id = itemID
	}
	if id == "" {
		return nil
	}
	extraParams := directStringifyExtraParams(item["model_extra_params"])
	efforts := make([]string, 0)
	effortConfig := directAsMap(item["reasoning_effort_config"])
	if effortConfig != nil {
		for _, option := range directAsSlice(effortConfig["option_list"]) {
			if name := directEffortFromNumber(directAsMap(option)["level"]); name != "" {
				if !directEffortInList(name, efforts) {
					efforts = append(efforts, name)
				}
			}
		}
	}
	defaultEffort := ""
	if effortConfig != nil {
		defaultEffort = directEffortFromNumber(effortConfig["default_level"])
	}
	if defaultEffort == "" || !directEffortInList(defaultEffort, efforts) {
		if len(efforts) > 0 {
			defaultEffort = efforts[0]
		} else {
			defaultEffort = ""
		}
	}
	if rememberedEffort != "" && directEffortInList(rememberedEffort, efforts) {
		defaultEffort = rememberedEffort
	}
	name := strings.TrimSpace(directString(item["name"]))
	if itemID == "9" {
		name = "Auto"
	} else if name == "" {
		name = id
	}
	available := true
	if subscribe := directAsMap(item["subscribe_config"]); subscribe != nil {
		if needUpgrade, ok := subscribe["need_upgrade"].(bool); ok && needUpgrade {
			available = false
		}
	}
	modeID := ""
	agentModeRaw := item["agent_mode"]
	if mode != nil {
		if value, exists := mode["mode_id"]; exists && value != nil {
			modeID = strings.TrimSpace(directCodeText(value))
		}
		if value, exists := mode["agent_mode"]; exists && value != nil {
			agentModeRaw = value
		}
	}
	return &directModel{
		ID:               id,
		Name:             name,
		IsDefault:        defaultID != "" && directSameID(id, defaultID),
		Efforts:          efforts,
		DefaultEffort:    defaultEffort,
		Available:        available,
		ItemID:           itemID,
		ModelItemKey:     modelItemKey,
		ModelExtraParams: extraParams,
		ModeID:           modeID,
		AgentMode:        strings.TrimSpace(directCodeText(agentModeRaw)),
	}
}

// directEffortInList 判断推理档位是否在可选列表里。
// [参数] effort: 档位名称；efforts: 可选列表。
// [返回] 存在时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，默认档位校验。
func directEffortInList(effort string, efforts []string) bool {
	for _, item := range efforts {
		if item == effort {
			return true
		}
	}
	return false
}

// directFindModelByRef 按引用在模型列表里查找默认模型。
// [参数] models: 模型列表；ref: 字符串或含 model_item_key/item_id 的对象。
// [返回] 命中的模型；没有命中时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 default_model 引用解析。
func directFindModelByRef(models []*directModel, ref any) *directModel {
	if ref == nil {
		return nil
	}
	if refObj, ok := ref.(map[string]any); ok {
		if key := strings.TrimSpace(directCodeText(refObj["model_item_key"])); key != "" {
			for _, model := range models {
				if model != nil && model.ID == key {
					return model
				}
			}
		}
		if itemID := strings.TrimSpace(directCodeText(refObj["item_id"])); itemID != "" {
			for _, model := range models {
				if model != nil && model.ItemID == itemID {
					return model
				}
			}
		}
		return nil
	}
	text := strings.TrimSpace(directCodeText(ref))
	if text == "" {
		return nil
	}
	for _, model := range models {
		if model != nil && model.ID == text {
			return model
		}
	}
	for _, model := range models {
		if model != nil && model.ItemID == text {
			return model
		}
	}
	return nil
}

// directSupportMatches 判断模式支持模型项是否匹配菜单模型项。
// [参数] support: 支持模型项；itemKey: 模型主键；itemID: 模型编号。
// [返回] 命中时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，support_models 过滤。
func directSupportMatches(support any, itemKey, itemID string) bool {
	supportObj := directAsMap(support)
	if supportObj != nil {
		supportKey := strings.TrimSpace(directCodeText(supportObj["model_item_key"]))
		supportItemID := strings.TrimSpace(directCodeText(supportObj["item_id"]))
		if supportKey != "" {
			return directSameID(supportKey, itemKey)
		}
		if supportItemID != "" {
			return directSameID(supportItemID, itemID)
		}
	}
	scalar := strings.TrimSpace(directCodeText(support))
	if scalar == "" {
		return false
	}
	return scalar == itemKey || scalar == itemID
}

// parseDirectActionBarModels 解析 brief_list 响应为模型目录。
// [参数] payload: 响应 JSON 对象。
// [返回] 模型条目列表。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐官方 CLI 模型菜单解析。
func parseDirectActionBarModels(payload map[string]any) []directModel {
	root := directAsMap(payload["data"])
	if root == nil {
		root = payload
	}
	entryList := directAsSlice(root["entry_list"])
	if len(entryList) == 0 {
		if nested := directAsMap(root["data"]); nested != nil {
			entryList = directAsSlice(nested["entry_list"])
		}
	}
	var conf map[string]any
	for _, item := range entryList {
		entry := directAsMap(item)
		if entry == nil {
			continue
		}
		actionType, _ := directCodeInt(entry["action_type"])
		if actionType != 11 {
			continue
		}
		active := directAsMap(entry["active_switch_conf"])
		if active == nil {
			continue
		}
		switchType, _ := directCodeInt(active["switch_type"])
		actionBarKey := directString(entry["action_bar_key"])
		hasMenuV2 := active["menu_conf_v2"] != nil
		hasMenuLegacy := active["menu_conf"] != nil
		if switchType == 1 || actionBarKey == "coco_deep_thinking" || hasMenuV2 || hasMenuLegacy {
			conf = active
			break
		}
	}
	if conf == nil {
		return nil
	}
	if useV2, _ := conf["use_menu_conf_v2"].(bool); useV2 {
		menu := directAsMap(conf["menu_conf_v2"])
		if menu == nil {
			menu = map[string]any{}
		}
		modes := directAsSlice(directAsMap(menu["mode_list"])["item_list"])
		modeMap := directAsMap(menu["default_select_mode_map"])
		var preferredIDs []string
		for _, key := range []string{"new_office", "office"} {
			if entry := directAsMap(modeMap[key]); entry != nil {
				if id := strings.TrimSpace(directCodeText(entry["mode_id"])); id != "" {
					preferredIDs = append(preferredIDs, id)
				}
			}
		}
		var mode map[string]any
		for _, id := range preferredIDs {
			for _, candidate := range modes {
				modeMapItem := directAsMap(candidate)
				if modeMapItem != nil && directSameID(modeMapItem["mode_id"], id) {
					mode = modeMapItem
					break
				}
			}
			if mode != nil {
				break
			}
		}
		if mode == nil {
			for _, candidate := range modes {
				modeMapItem := directAsMap(candidate)
				if modeMapItem != nil && directSameID(modeMapItem["mode_id"], "0") {
					mode = modeMapItem
					break
				}
			}
		}
		if mode == nil {
			for _, candidate := range modes {
				modeMapItem := directAsMap(candidate)
				if modeMapItem == nil {
					continue
				}
				if agentMode, ok := directCodeInt(modeMapItem["agent_mode"]); ok && agentMode == 1 {
					mode = modeMapItem
					break
				}
			}
		}
		if mode == nil && len(modes) > 0 {
			mode = directAsMap(modes[0])
		}
		useModeModelList, _ := menu["use_mode_model_list"].(bool)
		var rawModels []any
		if useModeModelList && mode != nil {
			rawModels = directAsSlice(directAsMap(mode["model_list"])["item_list"])
		}
		if rawModels == nil {
			rawModels = directAsSlice(directAsMap(menu["model_list"])["item_list"])
		}
		if rawModels == nil {
			rawModels = []any{}
		}
		if !useModeModelList && mode != nil {
			supportModels := directAsSlice(mode["support_models"])
			if len(supportModels) > 0 {
				filtered := make([]any, 0, len(rawModels))
				for _, rawItem := range rawModels {
					item := directAsMap(rawItem)
					itemKey := ""
					itemID := ""
					if item != nil {
						itemKey = strings.TrimSpace(directCodeText(item["model_item_key"]))
						itemID = strings.TrimSpace(directCodeText(item["item_id"]))
					}
					for _, support := range supportModels {
						if directSupportMatches(support, itemKey, itemID) {
							filtered = append(filtered, rawItem)
							break
						}
					}
				}
				rawModels = filtered
			}
		}
		modeKey := "0"
		if mode != nil {
			if key := strings.TrimSpace(directCodeText(mode["mode_id"])); key != "" {
				modeKey = key
			}
		}
		switchMemory := directAsMap(conf["switch_memory_v2"])
		if switchMemory == nil {
			switchMemory = directAsMap(root["switch_memory_v2"])
		}
		if switchMemory == nil {
			switchMemory = map[string]any{}
		}
		defaultRefs := make([]any, 0, 4)
		if selectMap := directAsMap(switchMemory["default_select_model_by_mode_id"]); selectMap != nil {
			if ref, exists := selectMap[modeKey]; exists && ref != nil {
				defaultRefs = append(defaultRefs, ref)
			}
		}
		if mode != nil && mode["default_model"] != nil {
			defaultRefs = append(defaultRefs, mode["default_model"])
		}
		if selectMap := directAsMap(menu["default_select_model_by_mode_id"]); selectMap != nil {
			if ref, exists := selectMap[modeKey]; exists && ref != nil {
				defaultRefs = append(defaultRefs, ref)
			}
		}
		if menu["default_model"] != nil {
			defaultRefs = append(defaultRefs, menu["default_model"])
		}
		rememberedEffort := directEffortFromNumber(switchMemory["default_reasoning_effort"])
		models := make([]*directModel, 0, len(rawModels))
		for _, rawItem := range rawModels {
			if model := directModelOptionOf(directAsMap(rawItem), mode, "", rememberedEffort); model != nil {
				models = append(models, model)
			}
		}
		var defaultModel *directModel
		for _, ref := range defaultRefs {
			if defaultModel = directFindModelByRef(models, ref); defaultModel != nil {
				break
			}
		}
		if defaultModel == nil && len(models) > 0 {
			defaultModel = models[0]
		}
		if defaultModel != nil {
			defaultModel.IsDefault = true
		}
		return directModelListWithoutNil(models)
	}
	legacyConf := directAsMap(conf["menu_conf"])
	if legacyConf == nil {
		return nil
	}
	legacyItems := directAsSlice(legacyConf["item_list"])
	models := make([]*directModel, 0, len(legacyItems))
	for _, item := range legacyItems {
		if model := directModelOptionOf(directAsMap(item), nil, "", ""); model != nil {
			models = append(models, model)
		}
	}
	out := directModelListWithoutNil(models)
	if len(out) > 0 {
		hasDefault := false
		for i := range out {
			if out[i].IsDefault {
				hasDefault = true
				break
			}
		}
		if !hasDefault {
			out[0].IsDefault = true
		}
	}
	return out
}

// directModelListWithoutNil 去掉空条目并转成值切片。
// [参数] models: 指针切片。
// [返回] 值切片。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，解析结果收口。
func directModelListWithoutNil(models []*directModel) []directModel {
	out := make([]directModel, 0, len(models))
	for _, model := range models {
		if model != nil {
			out = append(out, *model)
		}
	}
	return out
}

// modelAliasForDirect 根据稳定展示名生成对外别名。
// [参数] entry: 模型条目。
// [返回] 别名标识（不含 doubao/ 前缀）。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用稳定别名规则。
func modelAliasForDirect(entry directModel) string {
	base := strings.TrimSpace(entry.Name)
	if base == "" {
		base = strings.TrimSpace(entry.ID)
	}
	base = strings.ToLower(base)
	replacer := strings.NewReplacer(
		" ", "-", "\t", "-", "_", "-", "/", "-", "\\", "-", ":", "-",
		"(", "-", ")", "-", "（", "-", "）", "-",
	)
	alias := replacer.Replace(base)
	for strings.Contains(alias, "--") {
		alias = strings.ReplaceAll(alias, "--", "-")
	}
	alias = strings.Trim(alias, "-")
	if alias == "" {
		alias = "model"
	}
	return alias
}

// resolveDirectModel 把客户端模型名解析为模型条目。
// [参数] requested: 客户端模型名；catalog: 当前模型目录。
// [返回] 命中的模型与是否成功。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，支持别名、展示名、编号与模型主键匹配。
func resolveDirectModel(requested string, catalog []directModel) (directModel, bool) {
	if strings.TrimSpace(requested) == "" {
		for _, entry := range catalog {
			if entry.IsDefault {
				return entry, true
			}
		}
		if len(catalog) > 0 {
			return catalog[0], true
		}
		return directModel{}, false
	}
	name := normalizeModelName(requested)
	if name == "" {
		return directModel{}, false
	}
	for _, entry := range catalog {
		key := strings.TrimSpace(entry.ModelItemKey)
		if strings.EqualFold(name, modelAliasForDirect(entry)) ||
			strings.EqualFold(name, strings.TrimSpace(entry.ID)) ||
			strings.EqualFold(name, strings.TrimSpace(entry.Name)) ||
			strings.EqualFold(name, strings.TrimSpace(entry.ItemID)) ||
			(key != "" && strings.EqualFold(name, key)) {
			return entry, true
		}
	}
	return directModel{}, false
}

// directCatalogueModels 把最近一次成功模型目录转换为宿主模型结构。
// [参数] 无。
// [返回] 宿主模型列表；尚无成功目录时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，供模型静态与按账号入口读取。
func directCatalogueModels() []pluginapi.ModelInfo {
	directModelCacheMu.Lock()
	catalog := append([]directModel(nil), directLastModelCatalog...)
	directModelCacheMu.Unlock()
	if len(catalog) == 0 {
		return nil
	}
	return modelInfosFromDirectCatalog(catalog)
}

// modelInfosFromDirectCatalog 把直连模型目录转换为宿主模型条目。
// [参数] catalog: 模型目录。
// [返回] 宿主模型列表。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模型展示字段与档位转换。
func modelInfosFromDirectCatalog(catalog []directModel) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(catalog))
	seen := make(map[string]struct{}, len(catalog))
	for _, entry := range catalog {
		alias := modelAliasForDirect(entry)
		id := modelIDPrefix + alias
		if _, dup := seen[strings.ToLower(id)]; dup {
			continue
		}
		seen[strings.ToLower(id)] = struct{}{}
		description := "通过豆包直连接口调用"
		if entry.IsDefault {
			description = "豆包直连默认模型"
		}
		info := pluginapi.ModelInfo{
			ID:          id,
			Object:      "model",
			Created:     referenceCreated,
			OwnedBy:     providerName,
			Type:        "chat",
			DisplayName: entry.Name,
			Name:        alias,
			Description: description,
		}
		levels := make([]string, 0, len(entry.Efforts))
		for _, effort := range entry.Efforts {
			if effort == "none" {
				continue
			}
			levels = append(levels, effort)
		}
		if len(levels) > 0 {
			info.Thinking = &pluginapi.ThinkingSupport{Levels: levels}
		}
		out = append(out, info)
	}
	return out
}

// testableModelIDs 返回面板可选模型 id 列表。
// [参数] 无。
// [返回] 模型 id 列表；尚无成功目录时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：模型来源改为直连目录。
func testableModelIDs() []string {
	models := directCatalogueModels()
	out := make([]string, 0, len(models))
	for _, model := range models {
		out = append(out, model.ID)
	}
	return out
}

// testableModelDetails 返回面板可选模型的展示信息。
// [参数] 无。
// [返回] 每项含 id / name / description。
// 最近修改时间：2027-01-03 10:00:00；改动原因：模型来源改为直连目录。
func testableModelDetails() []map[string]any {
	models := directCatalogueModels()
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		out = append(out, map[string]any{
			"id":          model.ID,
			"name":        model.DisplayName,
			"description": model.Description,
			"default":     strings.Contains(model.Description, "默认模型"),
		})
	}
	return out
}

// filterExcludedModels 剔除宿主 oauth-excluded-models 中为本插件列出的模型。
// [参数] models: 已解析的模型列表；host: 宿主配置摘要。
// [返回] 过滤后的列表；未配置排除项时原样返回入参。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用排除语义。
func filterExcludedModels(models []pluginapi.ModelInfo, host pluginapi.HostConfigSummary) []pluginapi.ModelInfo {
	if len(host.ExcludedModels) == 0 {
		return models
	}
	excluded := host.ExcludedModels[providerName]
	if len(excluded) == 0 {
		for channel, list := range host.ExcludedModels {
			if strings.EqualFold(strings.TrimSpace(channel), providerName) {
				excluded = list
				break
			}
		}
	}
	if len(excluded) == 0 {
		return models
	}
	excludeSet := make(map[string]struct{}, len(excluded))
	for _, m := range excluded {
		excludeSet[strings.ToLower(strings.TrimSpace(m))] = struct{}{}
	}
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		if _, skip := excludeSet[strings.ToLower(m.ID)]; skip {
			continue
		}
		out = append(out, m)
	}
	return out
}

// refreshDirectModelCatalogWithClient 按账号缓存并刷新直连模型目录。
// [参数] ctx: 上下文；client: 直连客户端；auth: 账号；force: 是否绕过缓存。
// [返回] 模型列表与错误；刷新失败且存在上次成功目录时返回兜底列表与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连模型目录缓存与兜底。
func refreshDirectModelCatalogWithClient(ctx context.Context, client *directClient, auth *StoredAuth, force bool) ([]directModel, error) {
	if auth == nil {
		return nil, fmt.Errorf("账号为空")
	}
	if client == nil {
		client = directClientFactory()
	}
	key := strings.TrimSpace(auth.AuthID)
	if key == "" {
		key = strings.TrimSpace(auth.CookieHeader)
	}
	ttl := time.Duration(currentConfig().ModelCacheSecs) * time.Second
	if ttl <= 0 {
		ttl = 300 * time.Second
	}
	now := time.Now()
	directModelCacheMu.Lock()
	entry := directModelCache[key]
	if entry != nil && !force && now.Before(entry.expiresAt) {
		cached := append([]directModel(nil), entry.models...)
		directModelCacheMu.Unlock()
		return cached, nil
	}
	var fallback []directModel
	if entry != nil {
		fallback = append([]directModel(nil), entry.models...)
	}
	directModelCacheMu.Unlock()

	device := directDeviceForAccount(auth)
	models, errFetch := client.fetchDirectModels(ctx, auth.CookieHeader, device)
	if errFetch != nil {
		if len(fallback) > 0 {
			return fallback, fmt.Errorf("刷新模型目录失败，已使用上次成功目录：%w", errFetch)
		}
		return nil, errFetch
	}
	directModelCacheMu.Lock()
	directModelCache[key] = &directModelCacheEntry{models: append([]directModel(nil), models...), expiresAt: now.Add(ttl)}
	directLastModelCatalog = append([]directModel(nil), models...)
	directModelCacheMu.Unlock()
	return models, nil
}

// refreshDirectModelCatalog 刷新指定账号的直连模型目录。
// [参数] ctx: 上下文；auth: 账号。
// [返回] 模型列表与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，使用默认客户端刷新目录。
func refreshDirectModelCatalog(ctx context.Context, auth *StoredAuth) ([]directModel, error) {
	return refreshDirectModelCatalogWithClient(ctx, directClientFactory(), auth, false)
}

// forceRefreshDirectModelCatalog 绕过缓存强制刷新指定账号模型目录。
// [参数] ctx: 上下文；auth: 账号。
// [返回] 模型列表与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，面板强制刷新入口。
func forceRefreshDirectModelCatalog(ctx context.Context, auth *StoredAuth) ([]directModel, error) {
	return refreshDirectModelCatalogWithClient(ctx, directClientFactory(), auth, true)
}

// resetDirectModelCache 清空模型目录缓存（仅测试使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，避免测试间缓存串扰。
func resetDirectModelCache() {
	directModelCacheMu.Lock()
	defer directModelCacheMu.Unlock()
	directModelCache = make(map[string]*directModelCacheEntry)
	directLastModelCatalog = nil
}

// modelStatic 响应 model.register / model.static。
// [参数] request: 宿主请求体。
// [返回] 信封 JSON 与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，静态目录为空时尝试用首个可用账号刷新。
func modelStatic(request []byte) ([]byte, error) {
	var req pluginapi.StaticModelRequest
	if len(request) > 0 {
		_ = json.Unmarshal(request, &req)
	}
	models := directCatalogueModels()
	if len(models) == 0 {
		if accounts, errList := listAllAuthFiles(); errList == nil {
			for _, account := range accounts {
				if account == nil || account.Disabled || !storedAuthUsable(account) {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				catalog, errRefresh := refreshDirectModelCatalog(ctx, account)
				cancel()
				if errRefresh == nil && len(catalog) > 0 {
					models = modelInfosFromDirectCatalog(catalog)
				}
				break
			}
		}
	}
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   filterExcludedModels(models, req.Host),
	})
}

// modelForAuth 响应 model.for_auth。
// [参数] request: 宿主请求体。
// [返回] 信封 JSON 与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：按账号刷新直连模型目录后返回模型列表。
func modelForAuth(request []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if len(request) > 0 {
		_ = json.Unmarshal(request, &req)
	}
	models := directCatalogueModels()
	if sa, errAuth := authForModelRequest(&req); errAuth == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		catalog, errRefresh := refreshDirectModelCatalog(ctx, sa)
		cancel()
		if errRefresh == nil && len(catalog) > 0 {
			models = modelInfosFromDirectCatalog(catalog)
		} else if errRefresh != nil {
			log.Printf("[doubao] 账号 %s 模型目录刷新失败：%v", sa.AuthID, errRefresh)
			if len(models) == 0 {
				if fallback := directCatalogueModels(); len(fallback) > 0 {
					models = fallback
				}
			}
		}
	}
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   filterExcludedModels(models, req.Host),
	})
}

// authForModelRequest 从宿主请求中解析出要查询模型的账号。
// [参数] req: 宿主按账号请求。
// [返回] 账号与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：账号解析改为直连账号结构。
func authForModelRequest(req *pluginapi.AuthModelRequest) (*StoredAuth, error) {
	if req == nil {
		return nil, fmt.Errorf("请求为空")
	}
	if len(req.StorageJSON) > 0 {
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal == nil && storedAuthUsable(&sa) {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(req.AuthID, ".json")
			}
			return &sa, nil
		}
	}
	authID := strings.TrimSuffix(strings.TrimSpace(req.AuthID), ".json")
	if authID == "" {
		return nil, fmt.Errorf("缺少账号标识")
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, errList
	}
	for _, account := range accounts {
		if account.AuthID == authID {
			return account, nil
		}
	}
	return nil, fmt.Errorf("账号不存在：%s", authID)
}

// handleModelsQuery 返回面板可选的直连模型列表。
// [参数] req: 宿主管理请求。
// [返回] 含 models 数组的结果对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：按 auth_index 刷新账号模型目录后返回列表。
func handleModelsQuery(req pluginapi.ManagementRequest) map[string]any {
	authID := strings.TrimSpace(req.Query.Get("auth_index"))
	if authID == "" {
		authID = extractAuthID(req.Body)
	}
	if authID != "" {
		if accounts, errList := listAllAuthFiles(); errList == nil {
			if sa := findAccountByID(accounts, authID); sa != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_, _ = refreshDirectModelCatalog(ctx, sa)
				cancel()
			}
		}
	}
	return map[string]any{
		"models": testableModelDetails(),
	}
}

// handleTestActive 对单个账号发起一次真实文本请求。
// [参数] req: 宿主管理请求（body 含 auth_index 与可选 model）。
// [返回] 含 ok、说明与 duration_ms 的结果对象。
// 最近修改时间：2027-01-03 13:00:00；改动原因：补充真实请求耗时 duration_ms。
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	authID := strings.TrimSpace(extractAuthID(req.Body))
	if authID == "" {
		return map[string]any{"ok": false, "error": errMsgAuthIDRequired}
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return map[string]any{"ok": false, "error": errList.Error()}
	}
	sa := findAccountByID(accounts, strings.TrimSuffix(authID, ".json"))
	if sa == nil {
		sa = findAccountByID(accounts, authID)
	}
	if sa == nil {
		return map[string]any{"ok": false, "error": errMsgAccountNotFound}
	}
	model := strings.TrimSpace(gjson.GetBytes(req.Body, "model").String())
	storage, _ := json.Marshal(sa)
	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{"role": "user", "content": "你好，请回复确认。"},
		},
	}
	body, _ := json.Marshal(payload)
	execReq := pluginapi.ExecutorRequest{
		AuthID:          sa.AuthID,
		StorageJSON:     storage,
		Model:           model,
		Format:          "openai",
		SourceFormat:    "openai",
		Payload:         body,
		OriginalRequest: body,
	}
	raw, errExec := json.Marshal(execReq)
	if errExec != nil {
		return map[string]any{"ok": false, "error": errExec.Error()}
	}
	started := time.Now()
	out, errExec := executorExecute(raw)
	durationMs := time.Since(started).Milliseconds()
	if errExec != nil {
		return map[string]any{"ok": false, "error": errExec.Error(), "duration_ms": durationMs}
	}
	return map[string]any{"ok": true, "result": json.RawMessage(out), "duration_ms": durationMs}
}

// directWorkspaceDir 返回请求体 general_task_param 使用的工作目录。
// [参数] 无。
// [返回] 当前进程工作目录；获取失败时返回 "."。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 CLI 请求体 workspace 字段。
func directWorkspaceDir() string {
	if wd, errGetwd := os.Getwd(); errGetwd == nil && strings.TrimSpace(wd) != "" {
		return wd
	}
	return "."
}

// directJSONString 把值编码为 JSON 字符串。
// [参数] value: 待编码值。
// [返回] JSON 文本；编码失败时返回 "{}"。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，嵌套 JSON 字符串字段构造。
func directJSONString(value any) string {
	raw, errMarshal := json.Marshal(value)
	if errMarshal != nil {
		return "{}"
	}
	return string(raw)
}

// buildDirectCompletionPayload 构造与官方豆包 CLI 同形的 /chat/completion 请求体。
// [参数] text: 完整提示词；model: 模型条目；effort: 推理强度；device: 设备参数；now: 当前时间。
// [返回] 请求体对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，对齐 agent_mode=2 的单轮无状态请求体。
func buildDirectCompletionPayload(text string, model directModel, effort string, device directDevice, now time.Time) map[string]any {
	itemID := strings.TrimSpace(model.ItemID)
	modelItemKey := strings.TrimSpace(model.ModelItemKey)
	if modelItemKey == "" {
		modelItemKey = strings.TrimSpace(model.ID)
	}
	extraParams := map[string]any{}
	for key, value := range model.ModelExtraParams {
		extraParams[key] = value
	}
	modeID := strings.TrimSpace(model.ModeID)
	agentMode := directAgentMode
	effortNum := directEffortNumber(effort)
	deepThink := "4"
	if itemID != "" {
		if parsed, errParse := strconv.Atoi(itemID); errParse == nil && parsed > 0 {
			deepThink = strconv.Itoa(parsed)
		}
	}
	deviceID := strings.TrimSpace(device.DeviceID)
	_, _, _, hostOS := directPlatformInfo()
	workspaceDir := directWorkspaceDir()
	localConversationID := "cli-" + strings.ReplaceAll(randomUUID(), "-", "")[:16]
	localMessageID := randomUUID()
	blockID := randomUUID()

	taskParam := map[string]any{
		"runtime_type":      2,
		"workspace":         workspaceDir,
		"sandbox_auth_type": 0,
		"local_device_id":   deviceID,
		"local_app_id":      directCLIAID,
	}
	taskInputJSON := `{"schema_version":1,"agents_md":{"state":2,"files":[]}}`
	generalTaskParam := map[string]any{
		"action":                  0,
		"thread_local_message_id": []string{localMessageID},
		"runtime_type":            2,
		"client_option": map[string]any{
			"enable_sandbox":     true,
			"sandbox_auth_type":  0,
			"os":                 hostOS,
			"shared_folder_path": []string{workspaceDir},
			"workspace":          workspaceDir,
		},
		"agent_task_param": taskParam,
		"agent_task_param_change": map[string]any{
			"runtime_changed":           false,
			"device_changed":            false,
			"sandbox_auth_type_changed": false,
		},
		"need_modify_conversation": false,
		"task_input_json":          taskInputJSON,
	}
	generalTaskParamJSON := directJSONString(generalTaskParam)
	conversationInitExt := map[string]any{"agent_task_param": directJSONString(taskParam)}
	if modelItemKey != "" {
		conversationInitExt["model_item_key"] = modelItemKey
	}
	if effortNum > 0 {
		conversationInitExt["reasoning_effort"] = strconv.Itoa(effortNum)
	}
	if modeID != "" {
		conversationInitExt["mode_id"] = modeID
	}
	messageExt := map[string]any{
		"is_acp":         "false",
		"use_deep_think": deepThink,
		"agent_mode":     agentMode,
	}
	if modeID != "" {
		messageExt["mode_id"] = modeID
	}
	if modelItemKey != "" {
		messageExt["model_item_key"] = modelItemKey
		messageExt["model_extra_params"] = directJSONString(extraParams)
	}
	if effortNum > 0 {
		messageExt["reasoning_effort"] = strconv.Itoa(effortNum)
	}
	messageExt["general_task_param"] = generalTaskParamJSON
	messageExt["sub_conv_firstmet_type"] = "1"
	messageExt["conversation_init_ext"] = directJSONString(conversationInitExt)
	extFilteredKeys := map[string]struct{}{
		"model_item_key": {}, "model_extra_params": {}, "reasoning_effort": {}, "mode_id": {},
		"conversation_mode": {}, "conversation_init_ext": {}, "no_replace_for_regen": {},
	}
	ext := map[string]any{}
	for key, value := range messageExt {
		if _, filtered := extFilteredKeys[key]; !filtered {
			ext[key] = value
		}
	}
	modelConfig := map[string]any{
		"model_item_key":     modelItemKey,
		"model_extra_params": extraParams,
	}
	if effortNum > 0 {
		modelConfig["reasoning_effort"] = effortNum
	}
	needDeepThink := 0
	if parsed, errParse := strconv.Atoi(deepThink); errParse == nil && parsed > 0 {
		needDeepThink = parsed
	}
	providerID := ""
	if value, ok := extraParams["provider_id"].(string); ok {
		providerID = value
	}
	effortText := ""
	if effortNum > 0 {
		effortText = strconv.Itoa(effortNum)
	}
	option := map[string]any{
		"send_message_scene":        "",
		"create_time_ms":            now.UnixMilli(),
		"collect_id":                "",
		"is_audio":                  false,
		"answer_with_suggest":       false,
		"tts_switch":                false,
		"need_deep_think":           needDeepThink,
		"agent_mode":                directAgentModeInt(),
		"click_clear_context":       false,
		"from_suggest":              false,
		"is_regen":                  false,
		"is_replace":                false,
		"is_from_click_option":      false,
		"is_from_click_softlink":    false,
		"disable_sse_cache":         false,
		"select_text_action":        "",
		"is_select_text":            false,
		"resend_for_regen":          false,
		"scene_type":                0,
		"unique_key":                localConversationID,
		"start_seq":                 0,
		"need_create_conversation":  true,
		"conversation_init_ext":     conversationInitExt,
		"regen_query_id":            []any{},
		"edit_query_id":             []any{},
		"regen_instruction":         "",
		"no_replace_for_regen":      false,
		"message_from":              0,
		"shared_app_name":           "",
		"shared_app_id":             "",
		"sse_recv_event_options":    map[string]any{"support_chunk_delta": true},
		"support_lazy_fetch_stream": true,
		"general_task_param":        generalTaskParam,
		"recovery_option": map[string]any{
			"is_recovery":            false,
			"req_create_time_sec":    now.Unix(),
			"append_sse_event_scene": 0,
		},
		"message_storage_type":        0,
		"related_deleted_message_ids": map[string]any{},
		"connector_info_list":         []any{},
		"model_config":                modelConfig,
		"aggregate_params": map[string]any{
			"conversation_mode": "",
			"mode_id":           modeID,
			"model_item_key":    modelItemKey,
			"agent_mode":        agentMode,
			"reasoning_effort":  effortText,
			"provider_id":       providerID,
		},
	}
	return map[string]any{
		"client_meta": map[string]any{
			"local_conversation_id": localConversationID,
			"conversation_id":       "",
			"bot_id":                directBotID,
			"last_section_id":       "",
			"last_message_index":    0,
			"local_permissions":     []any{},
		},
		"messages": []map[string]any{{
			"local_message_id": localMessageID,
			"content_block": []map[string]any{{
				"block_type": 10000,
				"block_id":   blockID,
				"parent_id":  "",
				"content": map[string]any{
					"text_block": map[string]any{"text": text},
				},
			}},
			"message_status": 0,
		}},
		"option":       option,
		"user_context": []any{},
		"ext":          ext,
	}
}

// directAgentModeInt 返回固定聊天模式的数字值。
// [参数] 无。
// [返回] agent_mode 数字值。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，请求体 option.agent_mode 使用整数。
func directAgentModeInt() int {
	value, _ := strconv.Atoi(directAgentMode)
	return value
}
