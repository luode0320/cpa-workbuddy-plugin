package main

import (
	"encoding/json"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// logInfo 推送一条 info 级结构化日志。日志失败不打断请求处理。
func logInfo(message string, fields map[string]any) {
	logWith("info", message, fields)
}

// logWarn 推送一条 warn 级结构化日志。日志失败不打断请求处理。
func logWarn(message string, fields map[string]any) {
	logWith("warn", message, fields)
}

// logWith 把结构化日志行交给宿主日志接口。
//
// [参数] level 日志级别；message 日志正文；fields 结构化字段。
// [返回] 无。
// 最近修改时间：2026-12-13 02:45:00；改动原因：新增 DevEco 插件日志通道。
func logWith(level, message string, fields map[string]any) {
	if hostAPI == nil || hostAPI.call == nil {
		return
	}
	body, err := json.Marshal(map[string]any{
		"level":   level,
		"message": message,
		"fields":  fields,
	})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostLog, body)
}
