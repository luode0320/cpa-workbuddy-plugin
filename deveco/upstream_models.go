package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// modelConfigPath 是动态模型清单端点。
const modelConfigPath = "/codeGenie/modelConfig"

// modelConfigPayload 是 modelConfig 的响应骨架。
//
// 实测结构：body.inner_models[].model_configs[]，条目里没有 model_name，
// 展示名需要从 model_id 派生。
type modelConfigPayload struct {
	Body struct {
		InnerModels []struct {
			ModelConfigs []modelConfigEntry `json:"model_configs"`
		} `json:"inner_models"`
	} `json:"body"`
}

// modelConfigEntry 是一条上游模型配置。
type modelConfigEntry struct {
	ModelID         string   `json:"model_id"`
	ContextWindow   int64    `json:"context_window"`
	OutputTokens    int64    `json:"output"`
	InputModalities []string `json:"input_modalities"`
	ThinkingMode    string   `json:"thinking_mode"`
	ToolCallMode    string   `json:"tool_call_mode"`
}

// fetchModels 拉取动态模型清单。
//
// [参数] ctx 上下文；sa 用于鉴权的凭据。
// [返回] []modelSpec 模型清单；error 失败原因。
// 最近修改时间：2026-12-13 04:45:00；改动原因：新增动态模型发现。
func (c *client) fetchModels(ctx context.Context, sa *storedAuth) ([]modelSpec, error) {
	query := url.Values{}
	query.Set("localVersion", "0")
	query.Set("pluginVersion", "CLI."+currentConfig().clientVersion())
	raw, err := c.doJSON(ctx, jsonRequest{
		Method: http.MethodGet,
		URL:    c.baseURL + modelConfigPath + "?" + query.Encode(),
		Auth:   sa,
	})
	if err != nil {
		return nil, err
	}
	var payload modelConfigPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("modelConfig parse: %w", err)
	}
	specs := make([]modelSpec, 0, 8)
	for _, inner := range payload.Body.InnerModels {
		for _, entry := range inner.ModelConfigs {
			spec := specFromEntry(entry)
			if spec.modelID == "" {
				continue
			}
			specs = append(specs, spec)
		}
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("modelConfig returned no usable models")
	}
	return specs, nil
}

// specFromEntry 把一条上游配置转成内部模型描述。
//
// [参数] entry 上游模型配置。
// [返回] modelSpec：内部模型描述。
// 最近修改时间：2026-12-13 04:45:00；改动原因：新增动态模型发现。
func specFromEntry(entry modelConfigEntry) modelSpec {
	modelID := strings.TrimSpace(entry.ModelID)
	if modelID == "" {
		return modelSpec{}
	}
	contextLength := entry.ContextWindow
	if contextLength <= 0 {
		contextLength = 131072
	}
	outputLimit := entry.OutputTokens
	if outputLimit <= 0 {
		outputLimit = 8192
	}
	return modelSpec{
		modelID:       modelID,
		displayName:   modelID,
		contextLength: contextLength,
		outputLimit:   outputLimit,
		modalities:    entry.InputModalities,
	}
}

// fetchQuota 拉取账号配额快照。
//
// [参数] ctx 上下文；sa 用于鉴权的凭据。
// [返回] *quotaSnapshot 配额快照；error 失败原因。
// 最近修改时间：2026-12-13 04:45:00；改动原因：新增配额查询。
//
// 实测配额按上游内部模型名统计（如 DeepSeek_4_1_Flash），
// 与对外 model_id（如 DeepSeek-V4.1-Flash-1017）不同名，面板原样展示上游键。
func (c *client) fetchQuota(ctx context.Context, sa *storedAuth) (*quotaSnapshot, error) {
	raw, err := c.postChatJSON(ctx, sa, quotaPath, []byte("{}"))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			UserHourly struct {
				Enabled       bool                       `json:"enabled"`
				NextResetTime string                     `json:"nextResetTime"`
				PeriodHours   int                        `json:"periodHours"`
				Usage         map[string]quotaModelUsage `json:"usage"`
			} `json:"userHourly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("queryUsageQuota parse: %w", err)
	}
	if payload.Code != 0 && payload.Code != 200 {
		return nil, fmt.Errorf("queryUsageQuota code=%d message=%s", payload.Code, truncate(payload.Message, 120))
	}
	snapshot := &quotaSnapshot{
		Enabled:       payload.Data.UserHourly.Enabled,
		PeriodHours:   payload.Data.UserHourly.PeriodHours,
		NextResetTime: payload.Data.UserHourly.NextResetTime,
		Models:        make([]quotaModelUsage, 0, len(payload.Data.UserHourly.Usage)),
		FetchedAt:     time.Now().UTC(),
	}
	for key, usage := range payload.Data.UserHourly.Usage {
		usage.Name = key
		snapshot.Models = append(snapshot.Models, usage)
	}
	sortQuotaUsage(snapshot.Models)
	return snapshot, nil
}

// quotaPath 是配额查询端点。
const quotaPath = "/sse/codeGenie/queryUsageQuota"

// quotaSnapshot 是一次配额查询的结果。
type quotaSnapshot struct {
	Enabled       bool
	PeriodHours   int
	NextResetTime string
	Models        []quotaModelUsage
	FetchedAt     time.Time
}

// quotaModelUsage 是单个模型在周期内的用量。
type quotaModelUsage struct {
	Name      string  `json:"name"`
	Total     float64 `json:"total"`
	Used      float64 `json:"used"`
	Remaining float64 `json:"remaining"`
}

// sortQuotaUsage 按名称排序，让面板每次渲染顺序稳定。
//
// [参数] models 用量列表。
// [返回] 无。
// 最近修改时间：2026-12-13 04:45:00；改动原因：新增配额查询。
func sortQuotaUsage(models []quotaModelUsage) {
	for i := 0; i < len(models)-1; i++ {
		for j := i + 1; j < len(models); j++ {
			if models[j].Name < models[i].Name {
				models[i], models[j] = models[j], models[i]
			}
		}
	}
}
