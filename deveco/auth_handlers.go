package main

import (
	"encoding/json"
	"fmt"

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

// handleStartLogin 拒绝宿主通用「添加账号」入口。
//
// 华为把 tempToken 回投到用户浏览器的 loopback 端口；远程部署下插件监听的
// 端口与用户本机不通，这条路径必然超时失败（原始反馈的根因）。授权改由
// 插件面板完成：用户发起授权后从浏览器复制 tempToken 粘贴回面板，服务器
// 侧完成换票与落盘。loopback 子系统保留给本地部署场景，但不再由此入口触发。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 引导信息。
// 最近修改时间：2026-12-13 08:50:00；改动原因：原生入口不再监听不可达的 loopback。
func handleStartLogin(raw []byte) ([]byte, error) {
	return nil, fmt.Errorf("DevEco 授权请在管理中心 → DevEco 面板完成：发起授权后从浏览器复制 tempToken 并粘贴提交")
}
