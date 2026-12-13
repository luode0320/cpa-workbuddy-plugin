package main

// model_discovery.go 处理上游动态模型发现。
//
// 上游按 pluginVersion 前缀返回不同的模型视图；发现过程并行取多份视图，
// 合并去重后只公布内层托管模型。
//
// 最近修改时间：2026-12-13 23:50:00；改动原因：合并时按模型 id 去重。

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	// modelDiscoveryTimeout 是单次模型清单请求的超时。
	modelDiscoveryTimeout = 4 * time.Second

	// modelDiscoveryRetryCount 是单视图的最大尝试次数。
	modelDiscoveryRetryCount = 2
)

// modelConfigEntryWithGroup 是一条上游模型配置及其所属分组。
type modelConfigEntryWithGroup struct {
	// Group 是内层分组名。
	Group string
	// Entry 是模型配置本体。
	Entry modelConfigEntry
}

// modelViewResult 是一份模型视图的抓取结果。
type modelViewResult struct {
	// Entries 是该视图返回的模型配置。
	Entries []modelConfigEntryWithGroup
	// Err 是该视图的失败原因；成功时为 nil。
	Err error
}

// fetchModels 拉取动态模型清单（双视图合并）。
//
// [参数] ctx 上下文；sa 用于鉴权的凭据。
// [返回] []modelSpec 模型清单；error 失败原因。
// 最近修改时间：2026-12-13 23:50:00；改动原因：新增动态模型发现。
func (c *client) fetchModels(ctx context.Context, sa *storedAuth) ([]modelSpec, error) {
	// 1. 并行拉取两份模型视图。
	views := c.fetchBothViews(ctx, sa)
	if views.Alt.Err != nil {
		logWarn("alternate model view unavailable", map[string]any{
			"error": truncate(views.Alt.Err.Error(), 200),
		})
	}
	// 2. CLI 视图失败时直接返回错误。
	if views.CLI.Err != nil {
		return nil, views.CLI.Err
	}
	// 3. 按模型 id 合并去重，CLI 视图优先。
	entries := make([]modelConfigEntryWithGroup, 0, len(views.CLI.Entries)+len(views.Alt.Entries))
	entries = append(entries, views.CLI.Entries...)
	entries = append(entries, views.Alt.Entries...)
	seen := make(map[string]struct{}, len(entries))
	specs := make([]modelSpec, 0, len(entries))
	for _, item := range entries {
		spec := specFromGroupEntry(item.Group, item.Entry)
		if spec.modelID == "" {
			continue
		}
		if _, dup := seen[spec.modelID]; dup {
			continue
		}
		seen[spec.modelID] = struct{}{}
		specs = append(specs, spec)
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("modelConfig returned no usable models")
	}
	return specs, nil
}

// modelViewsResult 是两路模型视图的抓取结果。
type modelViewsResult struct {
	// CLI 是 CLI 视图的结果。
	CLI modelViewResult
	// Alt 是备用视图的结果。
	Alt modelViewResult
}

// modelViewRequest 是一次模型视图抓取的全部输入。
type modelViewRequest struct {
	// SA 是用于鉴权的凭据。
	SA *storedAuth
	// Prefix 是 pluginVersion 前缀，决定上游返回哪一份模型视图。
	Prefix string
}

// modelViewSlot 是一路模型视图的抓取槽位。
type modelViewSlot struct {
	// Request 是该路的抓取输入。
	Request modelViewRequest
	// Result 是该路的抓取结果。
	Result modelViewResult
	// Wait 是等待该路抓取完成的等待组。
	Wait *sync.WaitGroup
}

// fetchBothViews 并行拉取 CLI 视图与备用视图。
//
// [参数] ctx 上下文；sa 凭据。
// [返回] modelViewsResult：两路视图各自的抓取结果。
// 最近修改时间：2026-12-14 01:10:00；改动原因：并行任务改用具名方法。
func (c *client) fetchBothViews(ctx context.Context, sa *storedAuth) modelViewsResult {
	cliSlot := modelViewSlot{Request: modelViewRequest{
		SA:     sa,
		Prefix: "CLI." + currentConfig().clientVersion(),
	}}
	altSlot := modelViewSlot{Request: modelViewRequest{
		SA:     sa,
		Prefix: "IDE." + currentConfig().clientVersion(),
	}}
	var wg sync.WaitGroup
	wg.Add(2)
	cliSlot.Wait = &wg
	altSlot.Wait = &wg
	go c.fetchViewSlot(ctx, &cliSlot)
	go c.fetchViewSlot(ctx, &altSlot)
	wg.Wait()
	return modelViewsResult{CLI: cliSlot.Result, Alt: altSlot.Result}
}

// fetchViewSlot 抓取一路模型视图并把结果写回槽位。
//
// [参数] ctx 上下文；slot 本路槽位。
// [返回] 无。
// 最近修改时间：2026-12-14 01:15:00；改动原因：参数收敛到槽位结构体。
func (c *client) fetchViewSlot(ctx context.Context, slot *modelViewSlot) {
	defer slot.Wait.Done()
	slot.Result.Entries, slot.Result.Err = c.fetchViewWithRetry(ctx, slot.Request)
}
