package main

import (
	"encoding/json"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleParseAuth 解析宿主下发的凭据文件。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 解析失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 凭据解析入口。
//
// 非本插件的凭据必须回 Handled=false 而不是报错，否则会打断宿主对其它
// provider 的凭据认领流程。
func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.RawJSON)
	if err != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: toAuthData(sa)})
}
