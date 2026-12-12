package main

import (
	"encoding/json"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// streamEmit 把一个分片推入宿主拥有的流。
//
// [参数] streamID 宿主流 id；payload 分片字节。
// [返回] error 推送失败原因；非 nil 表示下游已断开。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增流式推送到宿主的通道。
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return errNoStreamID
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	if err != nil {
		return err
	}
	_, err = hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

// streamEmitError 把一个错误推给下游，用于流已经开始后的失败。
//
// [参数] streamID 宿主流 id；message 错误正文。
// [返回] 无。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增流式错误通道。
func streamEmitError(streamID, message string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID, "error": message})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamEmit, body)
}

// streamClose 关闭宿主拥有的流。
//
// [参数] streamID 宿主流 id。
// [返回] 无。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增流式关闭通道。
func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"stream_id": streamID})
	if err != nil {
		return
	}
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}
