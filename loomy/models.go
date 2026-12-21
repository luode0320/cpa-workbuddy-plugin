package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// modelDisplayName 返回对外展示的模型名。
//
// [参数] m 上游模型描述。
// [返回] string 展示名，缺省回落为模型 id。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型展示名。
func modelDisplayName(m gatewayModel) string {
	if name := strings.TrimSpace(m.Name); name != "" && name != m.ID {
		return name
	}
	return modelID(m.ID)
}

// modelID 把上游模型 id 加上路由前缀。
//
// [参数] raw 上游模型 id。
// [返回] string 带前缀的模型 id。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型前缀。
func modelID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, modelPrefix) {
		return raw
	}
	return modelPrefix + raw
}

// stripModelPrefix 去掉路由前缀，返回上游识别的模型 id。
//
// [参数] model 宿主下发的模型 id。
// [返回] string 上游模型 id。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型前缀剥离。
func stripModelPrefix(model string) string {
	model = strings.TrimSpace(model)
	return strings.TrimPrefix(model, modelPrefix)
}

// toModelInfos 把上游模型清单转成宿主模型条目。
//
// [参数] models 上游模型清单。
// [返回] []pluginapi.ModelInfo 宿主模型条目。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型注册转换。
func toModelInfos(models []gatewayModel) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		full := modelID(m.ID)
		if modelExcluded(full) {
			continue
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         full,
			Object:                     "model",
			OwnedBy:                    providerName,
			Type:                       "llm",
			DisplayName:                modelDisplayName(m),
			Name:                       m.ID,
			Description:                "Loomy 托管模型",
			SupportedGenerationMethods: []string{"chat"},
			ContextLength:              m.ContextLength,
			MaxCompletionTokens:        m.MaxOutput,
			UserDefined:                true,
		})
	}
	return out
}

// widestCachedModelList 返回最完整的一份已缓存造型清单。
//
// 宿主从 model.static 建全局模型表，该接口没有凭据上下文，
// 因此取所有凭据缓存里最长的一份作为对外公布清单。
//
// [参数] 无。
// [返回] []gatewayModel 模型清单；bool 是否有可用缓存。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 静态模型清单来源。
func widestCachedModelList() ([]gatewayModel, bool) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	var best []gatewayModel
	for _, entry := range modelCaches {
		entry.mu.Lock()
		if len(entry.models) > len(best) {
			best = entry.models
		}
		entry.mu.Unlock()
	}
	if len(best) == 0 {
		return nil, false
	}
	return best, true
}

// discoverWithAnyAuth 用第一个可用凭据做一次真实模型发现。
//
// [参数] ctx 上下文。
// [返回] []gatewayModel 模型清单；失败时为空。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 冷启动模型发现。
func discoverWithAnyAuth(ctx context.Context) []gatewayModel {
	entries, err := hostAuthList()
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.Disabled || e.AuthIndex == "" {
			continue
		}
		raw, errGet := hostAuthGet(e.AuthIndex)
		if errGet != nil {
			continue
		}
		sa, errParse := parseStored(raw)
		if errParse != nil || sa.Session == "" {
			continue
		}
		if list, errFetch := fetchModels(ctx, sa.Session, false); errFetch == nil && len(list) > 0 {
			return list
		}
	}
	return nil
}

// modelsForAuth 返回某个凭据可见的模型清单。
//
// [参数] ctx 上下文；sa 凭据。
// [返回] []gatewayModel 模型清单；失败时为空。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 凭据级模型清单。
func modelsForAuth(ctx context.Context, sa *StoredAuth) []gatewayModel {
	if sa == nil || strings.TrimSpace(sa.Session) == "" {
		return nil
	}
	list, err := fetchModels(ctx, sa.Session, false)
	if err != nil || len(list) == 0 {
		if cached, ok := widestCachedModelList(); ok {
			return cached
		}
		return nil
	}
	return list
}

// staticCatalog 解析对外公布的模型清单。
//
// 顺序：实时缓存 -> 一次真实发现 -> 已缓存的最宽清单 -> 空。
// [参数] ctx 上下文。
// [返回] []gatewayModel 模型清单。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 静态模型清单解析。
func staticCatalog(ctx context.Context) []gatewayModel {
	if list, ok := widestCachedModelList(); ok {
		return list
	}
	if list := discoverWithAnyAuth(ctx); len(list) > 0 {
		return list
	}
	if list, ok := widestCachedModelList(); ok {
		return list
	}
	return nil
}

// handleStaticModels 提供 provider 的静态模型清单。
//
// [参数] 无。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型注册入口。
func handleStaticModels() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   toModelInfos(staticCatalog(ctx)),
	})
}

// handleModelsForAuth 提供某个凭据的模型清单。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型注册入口。
func handleModelsForAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return okEnvelope(pluginapi.ModelResponse{
			Provider: providerName,
			Models:   toModelInfos(staticCatalog(ctx)),
		})
	}
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   toModelInfos(modelsForAuth(context.Background(), sa)),
	})
}

// handleModelsForPanel 返回面板测试弹窗需要的账号级模型清单。
//
// 与宿主注册的 handleModelsForAuth 不同，这里接收面板传入的 auth_id，
// 复用 modelsForAuth 的凭据级缓存与最宽缓存回落；auth_id 为空或账号
// 级发现失败时回落到 staticCatalog，保证测试弹窗仍有可选项。
//
// [参数] authID 账号文件名（可带或不带 .json）。
// [返回] map[string]any 回包对象，models 为带路由前缀的模型 id 列表。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增面板测试弹窗模型清单接口。
func handleModelsForPanel(authID string) map[string]any {
	ensurePool()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var list []gatewayModel
	if rec := pool.find(strings.TrimSpace(authID)); rec != nil {
		list = modelsForAuth(ctx, rec.Auth)
	}
	if len(list) == 0 {
		list = staticCatalog(ctx)
	}
	models := make([]string, 0, len(list))
	for _, m := range list {
		full := modelID(m.ID)
		if full == "" || modelExcluded(full) {
			continue
		}
		models = append(models, full)
	}
	return map[string]any{"models": models, "count": len(models)}
}
