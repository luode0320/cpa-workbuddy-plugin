package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现 CPA executor 接入入口：按账号结构解析请求并走直连上游。
//
// 宿主的 RPC 是「请求/响应」形态而非长连接：流式请求带 stream_id，插件通过
// host.stream.emit 逐帧回推，最后 host.stream.close 收尾。

// errReadAccountsFailed 是账号池读取失败的统一文案。
const errReadAccountsFailed = "读取账号失败：%w"

// errNoSendableText 是请求既没有可发送文本时的拒绝错误。
var errNoSendableText = errors.New("请求中没有可发送的文本内容")

// errDirectAuthMissing 是请求账号缺少有效登录 Cookie 时的错误。
var errDirectAuthMissing = errors.New("缺少账号标识或账号存储中没有可用登录 Cookie")

// streamResponse 是 executor.execute_stream 的响应信封。
type streamResponse struct {
	// Headers 是宿主需要先回给客户端的响应头。
	Headers http.Header `json:"headers,omitempty"`
	// Chunks 是同步收集模式下的帧列表（无 stream_id 时使用）。
	Chunks []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executorStreamRequest 是宿主下发的流式执行请求。
type executorStreamRequest struct {
	pluginapi.ExecutorRequest
	// StreamID 是宿主用于接收帧的流标识。
	StreamID string `json:"stream_id,omitempty"`
}

// chatRequest 是本插件读取的 OpenAI 请求字段。
type chatRequest struct {
	// Model 是客户端请求的模型名。
	Model string `json:"model"`
	// Messages 是消息数组原文。
	Messages json.RawMessage `json:"messages"`
	// Tools 是客户端声明的可用工具清单原文。
	Tools json.RawMessage `json:"tools,omitempty"`
	// ToolChoice 是客户端对工具选择的约束，"none" 表示本轮禁止调用。
	ToolChoice json.RawMessage `json:"tool_choice,omitempty"`
	// ReasoningEffort 是客户端传入的推理强度提示。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Stream 表示客户端是否要求流式返回。
	Stream bool `json:"stream"`
	// openaiBody 是翻译后的 OpenAI 形态请求体原文。
	openaiBody []byte
}

// resolveExecutionAuth 解析本次请求应使用的账号。
//
// 优先用宿主下发的凭据快照；没有快照时按 AuthID 在本地池中定位。
// [参数] req: 宿主执行请求。
// [返回] 账号与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：账号结构改为直连 Cookie 与设备字段。
func resolveExecutionAuth(req *pluginapi.ExecutorRequest) (*StoredAuth, error) {
	if req == nil {
		return nil, fmt.Errorf("执行请求为空")
	}
	if len(req.StorageJSON) > 0 {
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal == nil && storedAuthUsable(&sa) {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(req.AuthID, ".json")
			}
			return &sa, nil
		}
	}

	authID := strings.TrimSuffix(strings.TrimSpace(req.AuthID), ".json")
	if authID == "" {
		return nil, errDirectAuthMissing
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, fmt.Errorf(errReadAccountsFailed, errList)
	}
	for _, account := range accounts {
		if account.Disabled {
			continue
		}
		if account.AuthID == authID {
			return account, nil
		}
	}
	return nil, fmt.Errorf("账号 %s 不存在或已停用", authID)
}

// executorExecute 处理非流式推理请求。
// [参数] raw: 宿主请求 JSON。
// [返回] 含客户端格式响应的信封 JSON 与错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：执行入口改走直连流式对话并聚合结果。
func executorExecute(raw []byte) ([]byte, error) {
	input, errDecode := decodeDirectExecutorRequest(raw)
	if errDecode != nil {
		return nil, normalizeExecutorError(errDecode)
	}
	out, errExec := executorExecuteDirect(input)
	if errExec != nil {
		markDirectAuthInvalidOnLoginError(input.sa, errExec)
		return nil, normalizeExecutorError(errExec)
	}
	return out, nil
}

// normalizeExecutorError 统一把执行入口错误映射为宿主契约错误并保留重试秒数。
// [参数] err: 执行入口错误。
// [返回] 映射后的错误；nil 输入返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：执行入口统一错误出口改为直连错误映射。
func normalizeExecutorError(err error) error {
	return mapDirectError(err)
}
