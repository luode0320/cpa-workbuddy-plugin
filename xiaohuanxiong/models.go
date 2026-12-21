// models.go 提供宿主 model.static、model.for_auth 与面板 /models 查询的模型数据输出。
// 模型 id 主来源是上游动态目录，兜底表只在上游不可达且无缓存时使用。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// modelObjectType 是宿主 ModelInfo.Object 的固定取值。
	modelObjectType = "model"
	// modelTypeChat 是模型能力家族与生成方法名的固定取值。
	modelTypeChat = "chat"
	// modelModalityText 是文本模态名；目录缺图片与工具键时只暴露文本输入输出。
	modelModalityText = "text"
	// modelQueryAuthIndexKey 是面板模型查询的账号查询参数名。
	modelQueryAuthIndexKey = "auth_index"
)

// fallbackModelIDs 是上游模型目录不可达且无缓存时的静态兜底模型 ID 列表。
// 模型列表主来源是上游动态目录，本表只保留实测默认模型作最后兜底，日常不得作为主数据源。
var fallbackModelIDs = []string{defaultExecutorModel}

// fallbackModelDefs 构造兜底模型条目，规格取自 max_tokens.go 的前缀兜底表。
// [参数] 无。
// [返回] []modelEntry：兜底模型条目列表。
// 最近修改时间：2026-12-21；改动原因：TASK-05 提供上游不可达时的模型兜底。
func fallbackModelDefs() []modelEntry {
	defs := make([]modelEntry, 0, len(fallbackModelIDs))
	for _, id := range fallbackModelIDs {
		def := modelEntry{ID: id, Name: id}
		if spec, ok := defaultModelSpecFor(id); ok {
			def.ContextWindow = spec.contextWindow
			def.MaxTokens = spec.maxOutputTokens
		}
		defs = append(defs, def)
	}
	return defs
}

// modelInfoFromDef 把缓存条目转换为宿主 ModelInfo；缺工具与图片键时按不支持处理。
// [参数] def：模型条目。
// [返回] pluginapi.ModelInfo：宿主模型信息。
// 最近修改时间：2026-12-21；改动原因：TASK-05 输出宿主模型静态与按账号模型列表。
func modelInfoFromDef(def modelEntry) pluginapi.ModelInfo {
	info := pluginapi.ModelInfo{
		ID:                         def.ID,
		Object:                     modelObjectType,
		OwnedBy:                    providerName,
		Type:                       modelTypeChat,
		DisplayName:                firstNonEmptyString(def.Name, def.ID),
		Name:                       def.ID,
		Description:                def.Description,
		InputTokenLimit:            def.ContextWindow,
		OutputTokenLimit:           def.MaxTokens,
		ContextLength:              def.ContextWindow,
		MaxCompletionTokens:        def.MaxTokens,
		SupportedGenerationMethods: []string{modelTypeChat},
		SupportedInputModalities:   []string{modelModalityText},
		SupportedOutputModalities:  []string{modelModalityText},
	}
	if def.Thinking != nil && def.Thinking.Supported {
		info.Thinking = &pluginapi.ThinkingSupport{
			ZeroAllowed:    def.Thinking.CanDisable,
			DynamicAllowed: def.Thinking.Managed,
			Levels:         append([]string(nil), def.Thinking.DisplayLevels...),
		}
	}
	return info
}

// modelInfosFromDefs 批量把模型条目转换为宿主 ModelInfo。
// [参数] defs：模型条目列表。
// [返回] []pluginapi.ModelInfo：宿主模型信息列表。
// 最近修改时间：2026-12-21；改动原因：TASK-05 统一模型响应组装。
func modelInfosFromDefs(defs []modelEntry) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(defs))
	for _, def := range defs {
		out = append(out, modelInfoFromDef(def))
	}
	return out
}

// modelMaxTokensFor 返回模型输出上限：优先目录 params.max_tokens，缺失时回退前缀兜底规格表。
// [参数] def：模型条目。
// [返回] int64：输出上限（tokens）。
// 最近修改时间：2026-12-21；改动原因：TASK-05 满足 TEST-05 的 max_tokens 上限回退口径。
func modelMaxTokensFor(def modelEntry) int64 {
	if def.MaxTokens > 0 {
		return def.MaxTokens
	}
	if spec, ok := defaultModelSpecFor(def.ID); ok {
		return spec.maxOutputTokens
	}
	return defaultMaxOutputTokens
}

// modelContextWindowFor 返回模型上下文窗口：优先目录 params.context_window，缺失时回退规格表。
// [参数] def：模型条目。
// [返回] int64：上下文窗口上限（tokens）。
// 最近修改时间：2026-12-21；改动原因：TASK-05 为面板模型查询补齐上下文窗口字段。
func modelContextWindowFor(def modelEntry) int64 {
	if def.ContextWindow > 0 {
		return def.ContextWindow
	}
	if spec, ok := defaultModelSpecFor(def.ID); ok {
		return spec.contextWindow
	}
	return defaultContextWindow
}

// firstAvailableAuth 返回本地 auth 目录中第一个未禁用的可用账号凭据，供静态模型列表拉取上游目录。
// [参数] 无。
// [返回] *storedAuth：可用账号凭据；无可用账号时返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-05 为 model.static 提供本地账号来源。
func firstAvailableAuth() *storedAuth {
	files, err := listAuthFiles()
	if err != nil {
		return nil
	}
	for _, path := range files {
		sa, loadErr := loadAuthFile(path)
		if loadErr != nil || sa == nil || sa.Disabled {
			continue
		}
		if strings.TrimSpace(sa.AccessToken) == "" {
			continue
		}
		return sa
	}
	return nil
}

// resolveCatalogDefsForAuth 返回账号的模型条目，失败时记录日志并回退兜底模型列表。
// [参数] sa：账号凭据，可为 nil。
// [返回] []modelEntry：模型条目列表。
// 最近修改时间：2026-12-21；改动原因：TASK-05 统一模型列表的上游失败兜底。
func resolveCatalogDefsForAuth(sa *storedAuth) []modelEntry {
	if sa == nil {
		return fallbackModelDefs()
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	entries, _, err := catalogModelsForAuth(ctx, sa)
	if err != nil || len(entries) == 0 {
		if err != nil {
			log.Printf("[%s] model catalog unavailable for %s, using fallback models: %s", providerName, catalogAccountKey(sa), redactErrorMessage(err.Error()))
		}
		return fallbackModelDefs()
	}
	return entries
}

// handleModelStatic 处理宿主 model.static 请求，返回当前可用模型列表。
// [参数] raw：宿主静态模型请求 JSON。
// [返回] []byte：统一响应封包；error：请求解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-05 实现宿主 model.static 处理。
func handleModelStatic(raw []byte) ([]byte, error) {
	var req pluginapi.StaticModelRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.Host.AuthDir) != "" {
		setAuthDir(req.Host.AuthDir)
	}
	defs := resolveCatalogDefsForAuth(firstAvailableAuth())
	return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: modelInfosFromDefs(defs)})
}

// modelRequestAuth 从 model.for_auth 请求解析账号凭据，优先 StorageJSON，缺失时按 AuthID 查找本地文件。
// [参数] req：宿主按账号模型请求。
// [返回] *storedAuth：解析出的账号凭据；无法解析时返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-05 兼容宿主内联凭据与本地账号查找两条来源。
func modelRequestAuth(req pluginapi.AuthModelRequest) *storedAuth {
	if len(bytes.TrimSpace(req.StorageJSON)) > 0 {
		if sa, err := parseStoredAuth(req.StorageJSON); err == nil && sa != nil && strings.TrimSpace(sa.AccessToken) != "" {
			return sa
		}
	}
	if id := strings.TrimSpace(req.AuthID); id != "" {
		if sa, err := findAuthForActiveTest(id); err == nil && sa != nil {
			return sa
		}
	}
	return nil
}

// handleModelForAuth 处理宿主 model.for_auth 请求，按账号返回模型列表。
// [参数] raw：宿主按账号模型请求 JSON。
// [返回] []byte：统一响应封包；error：请求解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-05 实现宿主 model.for_auth 处理。
func handleModelForAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.Host.AuthDir) != "" {
		setAuthDir(req.Host.AuthDir)
	}
	defs := resolveCatalogDefsForAuth(modelRequestAuth(req))
	return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: modelInfosFromDefs(defs)})
}

// handleModelsQuery 返回指定账号当前可用模型列表与 max_tokens 上限，供面板模型测试弹窗选择。
// [参数] req：管理请求，query 或 Body 中的 auth_index 指定账号。
// [返回] map[string]any：{models:[{model_name,max_tokens,...}]}；缺少账号或账号不存在时返回 {error}。
// 最近修改时间：2026-12-21；改动原因：TASK-05 实现面板 /models 管理查询处理。
func handleModelsQuery(req pluginapi.ManagementRequest) map[string]any {
	authIndex := ""
	for _, key := range []string{modelQueryAuthIndexKey, "authIndex", "auth_id"} {
		if vals := req.Query[key]; len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
			authIndex = strings.TrimSpace(vals[0])
			break
		}
	}
	if authIndex == "" && len(bytes.TrimSpace(req.Body)) > 0 {
		var body struct {
			AuthIndex string `json:"auth_index"`
			AuthID    string `json:"auth_id"`
		}
		if err := json.Unmarshal(req.Body, &body); err == nil {
			authIndex = firstNonEmptyString(body.AuthIndex, body.AuthID)
		}
	}
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	if sa == nil {
		return map[string]any{"error": fmt.Sprintf("未找到账号凭据: %s", authIndex)}
	}
	defs := resolveCatalogDefsForAuth(sa)
	items := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		items = append(items, map[string]any{
			"model_name":      def.ID,
			"id":              def.ID,
			"name":            firstNonEmptyString(def.Name, def.ID),
			"description":     def.Description,
			"max_tokens":      modelMaxTokensFor(def),
			"context_window":  modelContextWindowFor(def),
			"supports_tools":  def.SupportsTools,
			"supports_images": def.SupportsImages,
		})
	}
	return map[string]any{"models": items}
}
