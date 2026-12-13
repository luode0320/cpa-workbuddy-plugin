package main

// model_discovery_views.go 负责单份模型视图的抓取与重试。
//
// 最近修改时间：2026-12-14 01:20:00；改动原因：拆分单视图抓取逻辑。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// fetchViewWithRetry 按 pluginVersion 前缀拉取一份模型视图，失败时有限重试。
//
// [参数] ctx 上下文；req 本次抓取输入。
// [返回] []modelConfigEntryWithGroup 模型配置；error 失败原因。
// 最近修改时间：2026-12-14 00:40:00；改动原因：参数收敛到结构体。
func (c *client) fetchViewWithRetry(ctx context.Context, req modelViewRequest) ([]modelConfigEntryWithGroup, error) {
	var lastErr error
	for attempt := 0; attempt < modelDiscoveryRetryCount; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		entries, err := c.fetchViewOnce(ctx, req)
		if err == nil {
			return entries, nil
		}
		lastErr = err
		logWarn("model view fetch failed", map[string]any{
			"plugin_version": req.Prefix,
			"attempt":        attempt + 1,
			"error":          truncate(err.Error(), 200),
		})
	}
	return nil, lastErr
}

// fetchViewOnce 按 pluginVersion 前缀拉取一份模型视图。
//
// [参数] ctx 上下文；req 本次抓取输入。
// [返回] []modelConfigEntryWithGroup 模型配置；error 失败原因。
// 最近修改时间：2026-12-14 00:40:00；改动原因：参数收敛到结构体。
func (c *client) fetchViewOnce(ctx context.Context, req modelViewRequest) ([]modelConfigEntryWithGroup, error) {
	query := fmt.Sprintf("localVersion=0&pluginVersion=%s", req.Prefix)
	requestCtx, cancel := context.WithTimeout(ctx, modelDiscoveryTimeout)
	defer cancel()
	raw, err := c.doJSON(requestCtx, jsonRequest{
		Method: "GET",
		URL:    c.baseURL + modelConfigPath + "?" + query,
		Auth:   req.SA,
	})
	if err != nil {
		return nil, err
	}
	var payload modelConfigPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("modelConfig parse: %w", err)
	}
	entries := collectInnerModelEntries(payload)
	if len(entries) == 0 {
		return nil, fmt.Errorf("modelConfig returned no inner models")
	}
	return entries, nil
}

// collectInnerModelEntries 收集所有内层分组里的模型配置。
//
// 只取内层托管模型，不取第三方 provider 的外层模型清单。
//
// [参数] payload 上游响应骨架。
// [返回] 收集到的模型配置列表。
// 最近修改时间：2026-12-13 23:00:00；改动原因：新增，只取内层分组模型。
func collectInnerModelEntries(payload modelConfigPayload) []modelConfigEntryWithGroup {
	out := make([]modelConfigEntryWithGroup, 0, 8)
	for _, inner := range payload.Body.InnerModels {
		group := strings.TrimSpace(inner.GroupName)
		for _, entry := range inner.ModelConfigs {
			out = append(out, modelConfigEntryWithGroup{Group: group, Entry: entry})
		}
	}
	return out
}
