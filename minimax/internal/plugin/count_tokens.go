package plugin

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/protocol"
)

// countTokensFields are the Messages fields a native count request keeps;
// generation controls such as max_tokens and stream are dropped. Converted
// requests are already shaped by apix.
var countTokensFields = []string{"model", "messages", "system", "tools", "tool_choice", "thinking"}

// countTokensDo 发起一次计数请求，授权账号被拒绝时续期一次并重发。
// [参数] ctx：调用上下文；bridge：宿主桥；url：计数端点；res：已解析的执行；body：计数请求体。
// [返回] 上游响应；网络层失败时返回错误。
// 最近修改时间：2026-12-12 01:42:00；改动原因：新增，授权账号令牌失效时要能续期重试。
func (m *Manager) countTokensDo(ctx context.Context, bridge *HostBridge, url string, res *resolvedExecution, body []byte) (pluginapi.HTTPResponse, error) {
	send := func(key string) (pluginapi.HTTPResponse, error) {
		return bridge.Do(ctx, pluginapi.HTTPRequest{
			Method:  http.MethodPost,
			URL:     url,
			Headers: upstreamAuthHeaders(catalog.RouteMessages, key),
			Body:    body,
		})
	}
	resp, err := send(res.key)
	if err != nil || res.oauth == nil || !isOAuthRejected(resp.StatusCode) {
		return resp, err
	}
	refreshed, ok := m.renewOAuthTokenForRetry(ctx, *res.oauth)
	if !ok {
		return resp, nil
	}
	res.key = refreshed.AccessToken
	return send(res.key)
}

// handleCountTokens implements executor.count_tokens on models served
// through Messages. apix converts Claude, Google and Responses count requests
// to the MiniMax Messages counter and its {"input_tokens":N} reply back to the
// client's format. Chat Completions has no counting protocol.
func (m *Manager) handleCountTokens(request []byte) ([]byte, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return ErrEnvelope("invalid_request", "malformed executor request body"), nil
	}
	res, failEnv := m.resolveExecution(req)
	if res == nil {
		return failEnv, nil
	}
	// 授权账号只走 Messages 端点，res.route 已固定为账号网关路径。
	target, ok := res.rec.Target(catalog.RouteMessages)
	if !ok && res.oauth == nil {
		return classEnvelope(&errclass.Error{Class: errclass.ClassUnsupported, Message: "token counting requires a Messages model"}), nil
	}
	if res.oauth != nil {
		target = res.route
	}
	converter, eErr := protocol.NewCountTokens(req.inputFormat(), req.outputFormat())
	if eErr != nil {
		return classEnvelope(eErr), nil
	}
	body := req.effectivePayload()
	if converter.Native() {
		if body, eErr = normalizeNativeMessages(body); eErr != nil {
			return classEnvelope(eErr), nil
		}
	}
	body, eErr = converter.ConvertRequest(res.rec.UpstreamID, body)
	if eErr != nil {
		return classEnvelope(eErr), nil
	}
	if converter.Native() {
		// apix keeps native bytes apart from the model; the counter rejects
		// generation controls such as max_tokens and stream.
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
			return classEnvelope(errclass.Translation("malformed count_tokens request")), nil
		}
		kept := make(map[string]json.RawMessage, len(countTokensFields))
		for _, field := range countTokensFields {
			if raw, ok := doc[field]; ok {
				kept[field] = raw
			}
		}
		body, _ = json.Marshal(kept)
	}
	ctx, cancel := context.WithTimeout(withHostCallbackScope(m.workContext(), req.HostCallbackID), res.cfg.RequestTimeout)
	defer cancel()
	// The counter sits below the Messages endpoint:
	// /anthropic/v1/messages/count_tokens by default.
	counter := catalog.Target{Protocol: catalog.RouteMessages, EndpointPath: target.EndpointPath + "/count_tokens"}
	// 授权账号的令牌可能已被上游作废，失败时续期一次并重发。
	resp, err := m.countTokensDo(ctx, m.bridge, counter.URL(res.baseURL), res, body)
	if err != nil {
		return classEnvelope(errclass.FromNetwork(err)), nil
	}
	if resp.StatusCode >= 400 {
		return classEnvelope(errclass.UpstreamStatusError(resp.StatusCode, resp.Body)), nil
	}
	if eErr := errclass.BaseRespError(resp.Body); eErr != nil {
		return classEnvelope(eErr), nil
	}
	var counted struct {
		InputTokens *int64 `json:"input_tokens"`
	}
	if json.Unmarshal(resp.Body, &counted) != nil || counted.InputTokens == nil {
		return classEnvelope(errclass.UpstreamFallback("count_tokens response has no input_tokens")), nil
	}
	// Only the count crosses back: MiniMax replies may also carry base_resp.
	countBody, _ := json.Marshal(map[string]int64{"input_tokens": *counted.InputTokens})
	out, eErr := converter.ConvertResponse(resp.StatusCode, countBody)
	if eErr != nil {
		return classEnvelope(eErr), nil
	}
	return okEnvelope(pluginapi.ExecutorResponse{Payload: out}), nil
}
