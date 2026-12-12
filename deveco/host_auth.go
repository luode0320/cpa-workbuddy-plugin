package main

import (
	"encoding/json"
	"fmt"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// rpcHostAuthGetResponse 是 host.auth.get 的结果体。
type rpcHostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

// unwrapHostResult 解开宿主回包信封。
//
// [参数] raw 宿主回包字节。
// [返回] json.RawMessage 结果体；error 失败原因。
// 最近修改时间：2026-12-13 05:35:00；改动原因：新增宿主回包解包。
func unwrapHostResult(raw []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode host envelope: %w", err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return nil, errHostReturnedNotOK
	}
	return env.Result, nil
}

// hostAuthList 返回宿主已知的本插件凭据。
//
// [参数] 无。
// [返回] []pluginapi.HostAuthFileEntry 凭据条目；error 失败原因。
// 最近修改时间：2026-12-13 05:35:00；改动原因：新增宿主凭据列表。
func hostAuthList() ([]pluginapi.HostAuthFileEntry, error) {
	rawEnv, err := hostCall(pluginabi.MethodHostAuthList, nil)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	// 宿主列表包含全部 provider，必须按本插件前缀过滤。
	out := make([]pluginapi.HostAuthFileEntry, 0, len(resp.Files))
	for _, entry := range resp.Files {
		if isDevEcoAuthEntry(entry) {
			out = append(out, entry)
		}
	}
	return out, nil
}

// hostAuthGetRecord 返回宿主凭据记录的完整信息（含文件路径）。
//
// [参数] authIndex 凭据索引。
// [返回] *rpcHostAuthGetResponse 记录；error 失败原因。
// 最近修改时间：2026-12-13 05:35:00；改动原因：新增宿主凭据读取。
func hostAuthGetRecord(authIndex string) (*rpcHostAuthGetResponse, error) {
	body, err := json.Marshal(pluginapi.HostAuthGetRequest{AuthIndex: authIndex})
	if err != nil {
		return nil, err
	}
	rawEnv, err := hostCall(pluginabi.MethodHostAuthGet, body)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp rpcHostAuthGetResponse
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// hostAuthGet 返回某凭据的 JSON 正文。
//
// [参数] authIndex 凭据索引。
// [返回] []byte 凭据正文；error 失败原因。
// 最近修改时间：2026-12-13 05:35:00；改动原因：新增宿主凭据读取。
func hostAuthGet(authIndex string) ([]byte, error) {
	record, err := hostAuthGetRecord(authIndex)
	if err != nil {
		return nil, err
	}
	if len(record.JSON) == 0 {
		return nil, fmt.Errorf("credential %s has no payload", authIndex)
	}
	return record.JSON, nil
}

// credentialsForAuth 读取并解析某凭据。
//
// [参数] authIndex 凭据索引。
// [返回] *storedAuth 凭据；error 失败原因。
// 最近修改时间：2026-12-13 05:35:00；改动原因：新增宿主凭据解析。
func credentialsForAuth(authIndex string) (*storedAuth, error) {
	raw, err := hostAuthGet(authIndex)
	if err != nil {
		return nil, err
	}
	return parseStored(raw)
}
