package main

// thinking_rpc.go 实现宿主 thinking.apply 方法的 RPC 编解码。
//
// 解码方式与宿主测试桩一致：宿主把 pluginapi.ThinkingApplyRequest 内嵌进
// rpcThinkingApplyRequest 后直接 json.Marshal，插件侧一次 json.Unmarshal 即可，
// 不存在二次 base64。宿主包在 Envelope 里的 Result 才是本函数要解的载荷。
//
// 宿主对 applier 出错或返回空 body 的处理是回退原 body、不向上报错，
// 因此这里返回错误不会让请求失败，只会让思考配置不生效。

import (
	"encoding/json"
	"fmt"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// handleThinkingApply 处理宿主的思考应用请求。
//
// [参数] request: 宿主下发的 JSON 请求体。
// [返回] 含改写后请求体的信封 JSON 与错误。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，thinking.apply 方法接入。
func handleThinkingApply(request []byte) ([]byte, error) {
	var req pluginapi.ThinkingApplyRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("解析思考应用请求失败：%w", err)
	}

	resp, err := (&thinkingApplier{}).ApplyThinking(nil, req)
	if err != nil {
		return nil, err
	}
	return okEnvelope(resp)
}
