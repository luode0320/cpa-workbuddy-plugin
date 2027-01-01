package main

import (
	"encoding/json"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现 executor 的流式入口与宿主流标识解析。

// executorExecuteStream 处理流式推理请求。
// [参数] raw: 宿主请求 JSON。
// [返回] 含响应头的信封 JSON 与错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：流式执行入口错误统一经宿主契约映射出口返回。
func executorExecuteStream(raw []byte) ([]byte, error) {
	input, isCLI, errCLI := decodeCLIExecutorRequest(raw)
	if !isCLI {
		return nil, normalizeExecutorError(errCLIProfileRequired)
	}
	if errCLI != nil {
		return nil, normalizeExecutorError(errCLI)
	}
	out, errExec := executorExecuteStreamCLI(input, streamIDOf(raw, input.req))
	if errExec != nil {
		return nil, normalizeExecutorError(errExec)
	}
	return out, nil
}

// streamIDOf 取出宿主用于接收帧的流标识。
//
// stream_id 不在 pluginapi.ExecutorRequest 里（那是插件自己的信封字段），所以只能
// 从原始 JSON 里补一次最小解析。这里只解出这一个键，不碰 StorageJSON 等大字段。
// [参数] raw: 宿主请求 JSON；req: 已解析的宿主请求（可能为 nil）。
// [返回] 流标识，缺失时为空串。
// 最近修改时间：2026-11-21 13:32:00；改动原因：新增，替代对整份 raw 的二次解析。
func streamIDOf(raw []byte, req *pluginapi.ExecutorRequest) string {
	if req != nil && req.Metadata != nil {
		if v, ok := req.Metadata["stream_id"].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if len(raw) == 0 {
		return ""
	}
	var probe struct {
		StreamID string `json:"stream_id"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	return strings.TrimSpace(probe.StreamID)
}
