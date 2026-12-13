package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// toModelInfos 把内部模型描述转成宿主模型条目。
//
// [参数] specs 模型清单。
// [返回] []pluginapi.ModelInfo：宿主模型条目。
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增模型注册转换。
func toModelInfos(specs []modelSpec) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(specs))
	for _, m := range specs {
		if modelExcluded(m.modelID) {
			continue
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                         m.modelID,
			Object:                     "model",
			OwnedBy:                    providerName,
			Type:                       "llm",
			DisplayName:                m.displayName,
			Name:                       m.modelID,
			Description:                "华为 DevEco Code 托管模型",
			SupportedGenerationMethods: []string{"chat"},
			ContextLength:              m.contextLength,
			MaxCompletionTokens:        m.outputLimit,
			Thinking:                   thinkingSupport(m),
			UserDefined:                true,
		})
	}
	return out
}

// thinkingSupport 描述一个模型的思考推理控制能力。
//
// 上游只接受「开 / 不开」两态，没有档位与预算概念，
// 因此这里只声明开关本身，不虚构档位。
//
// [参数] spec 模型描述。
// [返回] *pluginapi.ThinkingSupport：思考能力描述；不支持时为 nil。
// 最近修改时间：2026-12-13 19:40:00；改动原因：新增思考能力声明。
func thinkingSupport(spec modelSpec) *pluginapi.ThinkingSupport {
	if !spec.thinkingSupported {
		return nil
	}
	return &pluginapi.ThinkingSupport{
		ZeroAllowed: true,
	}
}

// widestCachedModels 返回最完整的一份未过期缓存清单。
//
// [参数] 无。
// [返回] []modelSpec 清单；ok 为 false 表示没有可用缓存。
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增静态清单解析。
//
// 宿主从 model.static 建全局模型表与可排除模型表，该接口没有凭据上下文，
// 因此返回最完整的一份实时清单才能让每个真实模型都可被选中。
func widestCachedModels() ([]modelSpec, bool) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	var best []modelSpec
	for _, entry := range modelCache {
		if len(entry.models) == 0 {
			continue
		}
		if len(entry.models) > len(best) {
			best = entry.models
		}
	}
	if len(best) == 0 {
		return nil, false
	}
	return best, true
}

// staticCatalog 解析对外公布的模型清单。
//
// [参数] ctx 上下文。
// [返回] []modelSpec 模型清单。
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增静态清单解析。
//
// 顺序是实时缓存 -> 一次真实发现 -> 兜底表。
// 少了中间那一步，冷启动的进程在别的代码路径填充缓存之前
// 只能公布过期的兜底表。
func staticCatalog(ctx context.Context) []modelSpec {
	if specs, ok := widestCachedModels(); ok {
		return specs
	}
	if specs := discoverWithAnyAuth(ctx); len(specs) > 0 {
		return specs
	}
	return staticModels
}

// discoverWithAnyAuth 用第一个可用凭据做一次真实发现。
//
// [参数] ctx 上下文。
// [返回] []modelSpec 模型清单；失败时为空。
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增静态清单解析。
func discoverWithAnyAuth(ctx context.Context) []modelSpec {
	entries, err := hostAuthList()
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !isDevEcoAuthEntry(e) || e.Disabled || e.AuthIndex == "" {
			continue
		}
		raw, errGet := hostAuthGet(e.AuthIndex)
		if errGet != nil {
			continue
		}
		sa, errParse := parseStored(raw)
		if errParse != nil {
			continue
		}
		if specs := modelsForAuth(ctx, sa); len(specs) > 0 {
			return specs
		}
	}
	return nil
}

// handleStaticModels 提供 provider 的静态模型清单。
//
// [参数] 无。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增模型注册入口。
//
// 优先实时发现，因为宿主从这里建全局模型表与可排除模型表。
// 预算压在宿主注册的耐心之内，慢的上游不能拖住插件登记。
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
// 最近修改时间：2026-12-13 05:05:00；改动原因：新增模型注册入口。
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
