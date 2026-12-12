package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleQuotaDescribe 声明本插件支持的配额查询。
//
// [参数] 无。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 05:40:00；改动原因：新增配额提供者。
func handleQuotaDescribe() ([]byte, error) {
	return okEnvelope(pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{providerName},
		DisplayName:        "DevEco Code Quota",
	})
}

// handleQuotaFetch 返回某凭据的配额快照。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 05:40:00；改动原因：新增配额提供者。
func handleQuotaFetch(raw []byte) ([]byte, error) {
	var req pluginapi.QuotaFetchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := newClient(currentConfig()).fetchQuota(ctx, sa)
	if err != nil {
		return nil, err
	}
	return okEnvelope(quotaResponse(snapshot))
}

// quotaResponse 把配额快照转成宿主的配额契约。
//
// [参数] snapshot 配额快照。
// [返回] pluginapi.QuotaFetchResponse：配额回包。
// 最近修改时间：2026-12-13 05:40:00；改动原因：新增配额提供者。
//
// 配额键是上游内部模型名（如 DeepSeek_4_1_Flash），与对外 model_id 不同名，
// 这里原样展示上游键，避免映射错配让用户误读额度归属。
func quotaResponse(snapshot *quotaSnapshot) pluginapi.QuotaFetchResponse {
	resp := pluginapi.QuotaFetchResponse{}
	if snapshot == nil {
		return resp
	}
	buckets := make([]pluginapi.QuotaBucket, 0, len(snapshot.Models))
	for _, usage := range snapshot.Models {
		remaining, total := 0.0, usage.Total
		if total > 0 {
			remaining = usage.Remaining / total
		}
		buckets = append(buckets, pluginapi.QuotaBucket{
			Window:            fmt.Sprintf("%dh", snapshot.PeriodHours),
			RemainingFraction: remaining,
			ResetTime:         snapshot.NextResetTime,
			Description:       fmt.Sprintf("%s 剩余 %d/%d", usage.Name, int64(usage.Remaining), int64(total)),
		})
		resp.Summary = append(resp.Summary, pluginapi.QuotaMetric{
			Key:   "remaining_" + sanitizeKey(usage.Name),
			Label: usage.Name,
			Value: usage.Remaining,
			Unit:  "tokens",
		})
	}
	resp.Groups = []pluginapi.QuotaGroup{{
		DisplayName: "DevEco Code",
		Buckets:     buckets,
	}}
	return resp
}

// sanitizeKey 把模型名压成可作为 JSON 键的形态。
//
// [参数] in 原始名。
// [返回] string：合法键。
// 最近修改时间：2026-12-13 05:40:00；改动原因：新增配额键清洗。
func sanitizeKey(in string) string {
	out := make([]rune, 0, len(in))
	for _, r := range in {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			out = append(out, r)
		case r == '_' || r == '-':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
