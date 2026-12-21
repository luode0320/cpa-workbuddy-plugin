package main

import (
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 本文件负责两件事：
//
//  1. 网关级瞬态（上游 5xx）在闸门打开期间直接以可读错误返回，不再打到上游；
//  2. 上游失败的对外文案。502 的正文是 nginx 生成的整段 HTML 错误页，
//     客户端（New-API、各类 SDK）拿到后无法解析，用户侧只能看到一串尖括号标签。
//
// 闸门与模型级冷却的分工：
//   - 模型级冷却（cooldown.go）处理「某账号某模型不可用」；
//   - 全局闸门（cooldown_global.go）处理「上游网关整体瞬时不可用」。
//     后者对整池账号同时成立，不该记到任何单个账号上。

const (
	// msgUpstreamTransient 是网关级瞬时故障的对外文案。
	msgUpstreamTransient = "上游网关瞬时不可用，请稍后重试"
	// gateRejectCode 是调度层拒绝取号时回给宿主的拒绝码。
	gateRejectCode = "deveco_upstream_transient"
)

// gatedReply 描述一次被闸门拦下的请求回包。
type gatedReply struct {
	// Raw 是要原样回给宿主的回包字节。
	Raw []byte
}

// gateReply 判断本次请求是否应被全局闸门拦下。
//
// [参数] req 宿主执行请求；streamID 流 id，非空表示流式路径。
// [返回] *gatedReply 回包描述；nil 表示未被拦下，调用方应照常请求上游。
// 最近修改时间：2026-12-21 21:10:00；改动原因：502 期间不再把整池账号挨个打一遍。
func gateReply(req pluginapi.ExecutorRequest, streamID string) *gatedReply {
	if !globalTransientActive() {
		return nil
	}
	message := gateMessage()
	logInfo("request short-circuited by the upstream gateway gate", map[string]any{
		"model":  resolveModelForLog(req),
		"stream": strings.TrimSpace(streamID) != "",
	})
	if strings.TrimSpace(streamID) != "" {
		// 流式路径必须在回包之后才推进错误帧并关流：hostCall 是同步 RPC，
		// 在宿主还阻塞于 execute_stream 时重入回调会互相等待。
		// 与 pumpStream 保持同一形态——异步发错误帧再关流。
		go func() {
			streamEmitError(streamID, message)
			streamClose(streamID)
		}()
		encoded, err := okEnvelope(executorStreamResponse{Headers: sseHeaders()})
		if err != nil {
			return nil
		}
		return &gatedReply{Raw: encoded}
	}
	return &gatedReply{Raw: errorEnvelope("upstream_transient", message, globalTransientStatus())}
}

// gateMessage 生成闸门拦下时的错误文案。
//
// [参数] 无。
// [返回] string：带剩余等待时间的可读文案。
// 最近修改时间：2026-12-21 21:10:00；改动原因：502 期间不再把整池账号挨个打一遍。
func gateMessage() string {
	remaining := globalTransientRemaining()
	seconds := int(remaining.Seconds())
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%s（HTTP %d，约 %d 秒后恢复）", msgUpstreamTransient, globalTransientStatus(), seconds)
}
