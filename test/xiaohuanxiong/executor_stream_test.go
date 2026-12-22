package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxExecutorStorage 构造仅用于本地断言的凭据存储 JSON，不携带真实凭据。
// [参数] t：测试上下文；uid：账号标识。
// [返回] []byte：凭据存储 JSON 字节。
// 最近修改时间：2026-12-21；改动原因：TASK-04 新增执行器测试凭据夹具。
func xhxExecutorStorage(t *testing.T, uid string) []byte {
	t.Helper()
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": uid,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	return xhxMustJSON(t, map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    token,
		"user_id":         uid,
		"device_id":       "device-" + uid,
		"office_identity": "personal",
	})
}

// xhxNumberField 读取 JSON 对象中的数值字段并断言其为数值类型。
// [参数] t：测试上下文；obj：JSON 对象；key：字段名。
// [返回] float64：字段值。
// 最近修改时间：2026-12-21；改动原因：TASK-04 简化捕获请求体的数值断言。
func xhxNumberField(t *testing.T, obj map[string]any, key string) float64 {
	t.Helper()
	value, ok := obj[key].(float64)
	if !ok {
		t.Fatalf("字段 %s 期望数值类型，实际: %T %v", key, obj[key], obj[key])
	}
	return value
}

// xhxWritePingAuth 在临时 auth 目录写入探活测试账号凭据文件。
// [参数] t：测试上下文；dir：临时 auth 目录；uid：账号标识。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 为探活测试准备隔离账号文件。
func xhxWritePingAuth(t *testing.T, dir, uid string) {
	t.Helper()
	path := filepath.Join(dir, authFileNameFor(&storedAuth{UserID: uid}))
	if err := os.WriteFile(path, xhxExecutorStorage(t, uid), 0o600); err != nil {
		t.Fatalf("写入测试 auth 文件失败: %v", err)
	}
}

// TestModelSpecAndClamp 断言模型规格表与 max_tokens 三组裁决结果。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖 TEST-04 的 clamp 三组断言。
func TestModelSpecAndClamp(t *testing.T) {
	specCases := []struct {
		model         string
		contextWindow int64
		maxOutput     int64
		reasoningMax  int64
	}{
		{"sn-deepseek-v4-1-flash-1214", 1000000, 100000, 100000},
		{"sn-sensenova-6-9-flash", 1000000, 100000, 100000},
		{"sn-sensenova-6-8-flash-lite", 262144, 65536, 65536},
		{"sn-minimax-m4", 1000000, 262144, 262144},
	}
	for _, tc := range specCases {
		spec, ok := defaultModelSpecFor(tc.model)
		if !ok {
			t.Fatalf("模型 %s 应命中兜底规格表", tc.model)
		}
		if spec.contextWindow != tc.contextWindow || spec.maxOutputTokens != tc.maxOutput || spec.reasoningMaxOutputTokens != tc.reasoningMax {
			t.Fatalf("模型 %s 规格不符: %+v", tc.model, spec)
		}
	}
	if _, ok := defaultModelSpecFor("probe-invalid-model"); ok {
		t.Fatalf("未知模型不应命中兜底规格表")
	}
	deepseek, _ := defaultModelSpecFor("sn-deepseek-v4-1-flash-1214")
	if got := clampMaxTokens(8192, deepseek, true); got != 100000 {
		t.Fatalf("8192 思考模式期望抬升到 100000，实际 %d", got)
	}
	if got := clampMaxTokens(8192, deepseek, false); got != 8192 {
		t.Fatalf("8192 非思考模式期望保持 8192，实际 %d", got)
	}
	if got := clampMaxTokens(999999, deepseek, false); got != 100000 {
		t.Fatalf("999999 期望截断到 100000，实际 %d", got)
	}
	if got := clampMaxTokens(0, deepseek, false); got != 100000 {
		t.Fatalf("未传值期望取规格上限 100000，实际 %d", got)
	}
	if got := clampMaxTokens(0, deepseek, true); got != 100000 {
		t.Fatalf("思考模式未传值期望取规格上限 100000，实际 %d", got)
	}
	if got := clampMaxTokens(300000, deepseek, true); got != 100000 {
		t.Fatalf("超过抬升门槛的请求值期望截断到 100000，实际 %d", got)
	}

	reqLift := map[string]any{"max_tokens": float64(8192)}
	if got := normalizeMaxTokensInPlace(reqLift, deepseek, true); got != 100000 {
		t.Fatalf("normalizeMaxTokensInPlace 思考抬升期望 100000，实际 %d", got)
	}
	if value, ok := reqLift["max_tokens"].(int64); !ok || value != 100000 {
		t.Fatalf("请求体写回的 max_tokens 不符合预期: %#v", reqLift["max_tokens"])
	}
	reqClamp := map[string]any{"max_tokens": float64(999999)}
	if got := normalizeMaxTokensInPlace(reqClamp, deepseek, false); got != 100000 {
		t.Fatalf("normalizeMaxTokensInPlace 截断期望 100000，实际 %d", got)
	}
	reqEmpty := map[string]any{}
	if got := normalizeMaxTokensInPlace(reqEmpty, deepseek, false); got != 100000 {
		t.Fatalf("normalizeMaxTokensInPlace 未传值期望 100000，实际 %d", got)
	}
	reqAlias := map[string]any{"max_completion_tokens": float64(4096)}
	if got := normalizeMaxTokensInPlace(reqAlias, deepseek, false); got != 4096 {
		t.Fatalf("max_completion_tokens 别名翻译期望 4096，实际 %d", got)
	}
	if _, exists := reqAlias["max_completion_tokens"]; exists {
		t.Fatalf("别名 max_completion_tokens 应被删除")
	}
	reqBoth := map[string]any{"max_tokens": float64(2048), "max_completion_tokens": float64(4096)}
	if got := normalizeMaxTokensInPlace(reqBoth, deepseek, false); got != 2048 {
		t.Fatalf("显式 max_tokens 应优先于别名，实际 %d", got)
	}
}

// TestCopyUpstreamSSEStopsOnDone 断言 mock 写完 [DONE] 后挂起时 copyUpstreamSSE 仍在 1 秒内返回。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖 [DONE] 即断不阻塞断言。
func TestCopyUpstreamSSEStopsOnDone(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, sseContentType)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	resp, err := newExecutorStreamClient().Get(server.URL)
	if err != nil {
		t.Fatalf("请求 mock 上游失败: %v", err)
	}
	defer resp.Body.Close()
	var chunks []string
	start := time.Now()
	err = copyUpstreamSSE(context.Background(), nil, resp.Body, func(payload []byte) error {
		chunks = append(chunks, string(payload))
		return nil
	})
	elapsed := time.Since(start)
	if !errorsIs(err, errStreamDone) {
		t.Fatalf("遇到 [DONE] 期望返回 errStreamDone，实际: %v", err)
	}
	if elapsed >= time.Second {
		t.Fatalf("遇到 [DONE] 后返回耗时 %v，超过 1 秒", elapsed)
	}
	if len(chunks) != 1 || !strings.Contains(chunks[0], "\"content\":\"hi\"") {
		t.Fatalf("流式分片断言不符: %v", chunks)
	}
}

// TestCopyUpstreamSSEErrorFrames 断言 HTTP 200 下 event: error 与内嵌 error 帧均判为失败。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖错误事件判定断言。
func TestCopyUpstreamSSEErrorFrames(t *testing.T) {
	if !spotErrorEvent("error", nil) {
		t.Fatalf("event: error 应判定为错误事件")
	}
	if spotErrorEvent("", []byte(`{"choices":[]}`)) {
		t.Fatalf("正常 choices 帧不应判定为错误")
	}
	if !spotErrorEvent("", []byte(`{"error":{"message":"积分不足"}}`)) {
		t.Fatalf("内嵌 error 帧应判定为错误")
	}
	eventStream := "event: error\ndata: {\"error\":{\"code\":1000007,\"message\":\"积分不足\"}}\n\n"
	err := copyUpstreamSSE(context.Background(), nil, strings.NewReader(eventStream), nil)
	if err == nil || errorsIs(err, errStreamDone) {
		t.Fatalf("event: error 期望返回非哨兵错误，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "积分不足") {
		t.Fatalf("错误文案应包含上游 message，实际: %v", err)
	}
	inlineStream := "data: {\"error\":{\"message\":\"积分不足\"}}\n\n"
	err = copyUpstreamSSE(context.Background(), nil, strings.NewReader(inlineStream), nil)
	if err == nil || errorsIs(err, errStreamDone) {
		t.Fatalf("内嵌 error 帧期望返回非哨兵错误，实际: %v", err)
	}
	doneStream := "event: done\ndata: {\"choices\":[]}\n\n"
	if err := copyUpstreamSSE(context.Background(), nil, strings.NewReader(doneStream), nil); !errorsIs(err, errStreamDone) {
		t.Fatalf("event: done 期望返回 errStreamDone，实际: %v", err)
	}
}

// TestExecutorStreamUsagePassthrough 断言同步流式链路完整走通且 usage 子对象原样透传。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖垂直切片与 usage 透传断言。
func TestExecutorStreamUsagePassthrough(t *testing.T) {
	const (
		roleFrame    = `{"id":"chatcmpl-test","object":"chat.completion.chunk","created":1700000000,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`
		contentFrame = `{"id":"chatcmpl-test","object":"chat.completion.chunk","created":1700000000,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":null}]}`
		usageFrame   = `{"id":"chatcmpl-test","object":"chat.completion.chunk","created":1700000000,"model":"sn-deepseek-v4-1-flash-1214","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8,"completion_tokens_details":{"reasoning_tokens":2,"text_tokens":1},"prompt_tokens_details":{"cached_tokens":4,"text_tokens":5,"image_tokens":0}}}`
	)
	bodies := make(chan map[string]any, 1)
	headersCh := make(chan http.Header, 1)
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatCompletionsPath {
			t.Errorf("上游路径不符合预期: %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("解析上游请求体失败: %v", err)
		}
		bodies <- body
		headersCh <- r.Header.Clone()
		w.Header().Set(headerContentType, sseContentType)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: "+roleFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+contentFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+usageFrame+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	payload := xhxMustJSON(t, map[string]any{
		"model":    "sn-deepseek-v4-1-flash-1214",
		"messages": []map[string]any{{"role": "user", "content": "你好"}},
	})
	reqRaw := xhxMustJSON(t, executorStreamRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model:       "sn-deepseek-v4-1-flash-1214",
		Payload:     payload,
		StorageJSON: xhxExecutorStorage(t, "uid-stream"),
		Metadata:    map[string]any{metadataRequestPath: streamChatCompletionsPath},
	}})
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorExecuteStream, reqRaw)
	var res streamResponse
	xhxDecodeResult(t, env, &res)
	if res.Headers.Get(headerContentType) != sseContentType {
		t.Fatalf("流式响应 Content-Type 不符合预期: %v", res.Headers)
	}
	if len(res.Chunks) != 3 {
		t.Fatalf("期望 3 个流式分片（[DONE] 被吞掉），实际 %d", len(res.Chunks))
	}
	foundUsage := false
	for _, chunk := range res.Chunks {
		text := string(chunk.Payload)
		if strings.HasPrefix(text, streamFrameDataPrefix) {
			t.Fatalf("原生入口分片不应带 data: 前缀: %s", text)
		}
		if strings.Contains(text, "completion_tokens_details") {
			foundUsage = true
			if !strings.Contains(text, `"completion_tokens_details":{"reasoning_tokens":2,"text_tokens":1}`) {
				t.Fatalf("completion_tokens_details 未原样透传: %s", text)
			}
			if !strings.Contains(text, `"prompt_tokens_details":{"cached_tokens":4,"text_tokens":5,"image_tokens":0}`) {
				t.Fatalf("prompt_tokens_details 未原样透传: %s", text)
			}
		}
	}
	if !foundUsage {
		t.Fatalf("流式分片缺少 usage 帧")
	}
	body := <-bodies
	if body["model"] != "sn-deepseek-v4-1-flash-1214" {
		t.Fatalf("上游请求 model 不符合预期: %v", body["model"])
	}
	if body["stream"] != true {
		t.Fatalf("上游请求 stream 应为 true: %v", body["stream"])
	}
	if xhxNumberField(t, body, "max_tokens") != 100000 {
		t.Fatalf("上游请求 max_tokens 期望 100000，实际 %v", body["max_tokens"])
	}
	opts, _ := body["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("上游请求 stream_options.include_usage 应为 true: %v", body["stream_options"])
	}
	headers := <-headersCh
	if auth := headers.Get(headerAuthorization); !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("缺少 Bearer 认证头: %q", auth)
	}
	if headers.Get(headerSessionID) == "" || headers.Get(headerTurnID) == "" {
		t.Fatalf("缺少会话或轮次请求头: %v", headers)
	}
	if headers.Get(headerOrgCode) != "" {
		t.Fatalf("个人号不应携带 X-Org-Code: %v", headers.Get(headerOrgCode))
	}
}

// TestExecutorStreamCrossFormatFrames 断言跨格式入口分片带 data: 前缀，原生入口不带。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖跨格式流式分片前缀断言。
func TestExecutorStreamCrossFormatFrames(t *testing.T) {
	if clientNeedsSSEFrame(map[string]any{metadataRequestPath: streamChatCompletionsPath}) {
		t.Fatalf("/v1/chat/completions 入口不应补写前缀")
	}
	if clientNeedsSSEFrame(map[string]any{metadataRequestPath: streamCompletionsPath}) {
		t.Fatalf("/v1/completions 入口不应补写前缀")
	}
	if !clientNeedsSSEFrame(map[string]any{metadataRequestPath: "/v1/messages"}) {
		t.Fatalf("跨格式入口应补写 data: 前缀")
	}
	if !clientNeedsSSEFrame(nil) {
		t.Fatalf("缺少元数据时应按跨格式处理")
	}
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, sseContentType)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n")
	}))
	payload := xhxMustJSON(t, map[string]any{
		"model":    "sn-deepseek-v4-1-flash-1214",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	reqRaw := xhxMustJSON(t, executorStreamRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model:       "sn-deepseek-v4-1-flash-1214",
		Payload:     payload,
		StorageJSON: xhxExecutorStorage(t, "uid-cross"),
		Metadata:    map[string]any{metadataRequestPath: "/v1/messages"},
	}})
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorExecuteStream, reqRaw)
	var res streamResponse
	xhxDecodeResult(t, env, &res)
	if len(res.Chunks) != 1 {
		t.Fatalf("期望 1 个流式分片，实际 %d", len(res.Chunks))
	}
	if !strings.HasPrefix(string(res.Chunks[0].Payload), streamFrameDataPrefix) {
		t.Fatalf("跨格式分片应带 data: 前缀: %s", string(res.Chunks[0].Payload))
	}
}

// TestExecutorExecuteAggregatesCompletion 断言一次性执行把 SSE 聚合为 chat.completion 并完成思考抬升。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖聚合响应与请求体构造断言。
func TestExecutorExecuteAggregatesCompletion(t *testing.T) {
	const (
		roleFrame      = `{"id":"chatcmpl-agg","created":1700000001,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`
		reasoningFrame = `{"id":"chatcmpl-agg","created":1700000001,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"reasoning_content":"思考"},"finish_reason":null}]}`
		textFrame      = `{"id":"chatcmpl-agg","created":1700000001,"model":"sn-deepseek-v4-1-flash-1214","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":"stop"}]}`
		usageFrame     = `{"id":"chatcmpl-agg","created":1700000001,"model":"sn-deepseek-v4-1-flash-1214","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8,"completion_tokens_details":{"reasoning_tokens":2,"text_tokens":1},"prompt_tokens_details":{"cached_tokens":4,"text_tokens":5,"image_tokens":0}}}`
	)
	bodies := make(chan map[string]any, 1)
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("解析上游请求体失败: %v", err)
		}
		bodies <- body
		w.Header().Set(headerContentType, sseContentType)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: "+roleFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+reasoningFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+textFrame+"\n\n")
		_, _ = io.WriteString(w, "data: "+usageFrame+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	payload := xhxMustJSON(t, map[string]any{
		"model":            "sn-deepseek-v4-1-flash-1214",
		"messages":         []map[string]any{{"role": "user", "content": "你好"}},
		"max_tokens":       float64(8192),
		"reasoning_effort": "high",
	})
	reqRaw := xhxMustJSON(t, pluginapi.ExecutorRequest{
		Model:       "sn-deepseek-v4-1-flash-1214",
		Payload:     payload,
		StorageJSON: xhxExecutorStorage(t, "uid-exec"),
	})
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorExecute, reqRaw)
	var res struct {
		Payload []byte      `json:"Payload"`
		Headers http.Header `json:"Headers"`
	}
	xhxDecodeResult(t, env, &res)
	if res.Headers.Get(headerContentType) != jsonContentType {
		t.Fatalf("一次性响应 Content-Type 不符合预期: %v", res.Headers)
	}
	var completion map[string]any
	if err := json.Unmarshal(res.Payload, &completion); err != nil {
		t.Fatalf("解析聚合响应失败: %v，原文: %s", err, string(res.Payload))
	}
	if completion["object"] != "chat.completion" {
		t.Fatalf("聚合响应 object 不符合预期: %v", completion["object"])
	}
	if completion["model"] != "sn-deepseek-v4-1-flash-1214" {
		t.Fatalf("聚合响应 model 不符合预期: %v", completion["model"])
	}
	choices, _ := completion["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("聚合响应 choices 数量不符合预期: %v", completion["choices"])
	}
	choice, _ := choices[0].(map[string]any)
	if choice["finish_reason"] != "stop" {
		t.Fatalf("聚合响应 finish_reason 不符合预期: %v", choice["finish_reason"])
	}
	message, _ := choice["message"].(map[string]any)
	if message["role"] != "assistant" || message["content"] != "你好" || message["reasoning_content"] != "思考" {
		t.Fatalf("聚合响应 message 不符合预期: %v", message)
	}
	usage, _ := completion["usage"].(map[string]any)
	if usage["total_tokens"] != float64(8) {
		t.Fatalf("聚合响应 usage 不符合预期: %v", usage)
	}
	completionDetails, _ := usage["completion_tokens_details"].(map[string]any)
	if completionDetails["reasoning_tokens"] != float64(2) || completionDetails["text_tokens"] != float64(1) {
		t.Fatalf("聚合响应 completion_tokens_details 不符合预期: %v", completionDetails)
	}
	promptDetails, _ := usage["prompt_tokens_details"].(map[string]any)
	if promptDetails["cached_tokens"] != float64(4) || promptDetails["image_tokens"] != float64(0) {
		t.Fatalf("聚合响应 prompt_tokens_details 不符合预期: %v", promptDetails)
	}
	body := <-bodies
	if xhxNumberField(t, body, "max_tokens") != 100000 {
		t.Fatalf("思考模式 8192 期望抬升到 100000，实际 %v", body["max_tokens"])
	}
	if body["stream"] != true {
		t.Fatalf("上游请求 stream 应为 true: %v", body["stream"])
	}
	opts, _ := body["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("上游请求 stream_options.include_usage 应为 true: %v", body["stream_options"])
	}
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != thinkingTypeEnabled {
		t.Fatalf("deepseek 思考档位应归一为 thinking enabled: %v", body["thinking"])
	}
	if _, exists := body["reasoning_effort"]; exists {
		t.Fatalf("归一后不应保留 reasoning_effort 字段")
	}
}

// TestExecutorUnknownModelNoUpstreamCall 断言未知模型在 execute 与 execute_stream 均本地报错且不失呼。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖未知模型本地报错与 mock 计数为 0 断言。
func TestExecutorUnknownModelNoUpstreamCall(t *testing.T) {
	var calls atomic.Int64
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	if model, _, err := resolveExecutorModel(executorModelAliasChat, nil); err != nil || model != defaultExecutorModel {
		t.Fatalf("raccoon-chat 别名应归一为默认模型: model=%s err=%v", model, err)
	}
	if model, _, err := resolveExecutorModel("", nil); err != nil || model != defaultExecutorModel {
		t.Fatalf("空模型应归一为默认模型: model=%s err=%v", model, err)
	}
	storage := xhxExecutorStorage(t, "uid-unknown")
	payload := xhxMustJSON(t, map[string]any{
		"model":    "probe-invalid-model",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	execReq := pluginapi.ExecutorRequest{
		Model:       "probe-invalid-model",
		Payload:     payload,
		StorageJSON: storage,
	}
	if _, err := handleMethod(pluginabi.MethodExecutorExecute, xhxMustJSON(t, execReq)); !errorsIs(err, errUnknownModel) {
		t.Fatalf("executor.execute 未知模型期望 errUnknownModel，实际: %v", err)
	}
	streamReq := executorStreamRequest{ExecutorRequest: execReq}
	if _, err := handleMethod(pluginabi.MethodExecutorExecuteStream, xhxMustJSON(t, streamReq)); !errorsIs(err, errUnknownModel) {
		t.Fatalf("executor.execute_stream 未知模型期望 errUnknownModel，实际: %v", err)
	}
	sa, err := parseStoredAuth(storage)
	if err != nil {
		t.Fatalf("解析测试凭据失败: %v", err)
	}
	if _, _, _, err := buildExecutorRequest(execReq, sa); !errorsIs(err, errUnknownModel) {
		t.Fatalf("buildExecutorRequest 未知模型期望 errUnknownModel，实际: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("未知模型不应外呼上游，实际调用 %d 次", calls.Load())
	}
}

// TestExecutorIdentifier 断言 executor.identifier 返回 xiaohuanxiong。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖 executorIdentifier 断言。
func TestExecutorIdentifier(t *testing.T) {
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorIdentifier, nil)
	var res identifierResponse
	xhxDecodeResult(t, env, &res)
	if providerName != "shangtang-provider" || res.Identifier != providerName {
		t.Fatalf("executor.identifier 期望 shangtang-provider，实际: %+v", res)
	}
	if !strings.Contains(string(env.Result), `"identifier":"shangtang-provider"`) {
		t.Fatalf("executor.identifier 响应原文不符合预期: %s", string(env.Result))
	}
}

// TestHandleCountTokensLocalOnly 断言 count_tokens 按四字符每 token 估算且不外呼上游。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖 token 估算与零外呼断言。
func TestHandleCountTokensLocalOnly(t *testing.T) {
	var calls atomic.Int64
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	if countTokensCharsPerToken != 4 {
		t.Fatalf("countTokensCharsPerToken 期望 4，实际 %d", countTokensCharsPerToken)
	}
	payload := []byte(`{"model":"sn-deepseek-v4-1-flash-1214","messages":[{"role":"user","content":"你好世界"}]}`)
	reqRaw := xhxMustJSON(t, pluginapi.ExecutorRequest{
		Model:   "sn-deepseek-v4-1-flash-1214",
		Payload: payload,
	})
	env := xhxCallEnvelope(t, pluginabi.MethodExecutorCountTokens, reqRaw)
	var res struct {
		Payload []byte      `json:"Payload"`
		Headers http.Header `json:"Headers"`
	}
	xhxDecodeResult(t, env, &res)
	var out struct {
		TotalTokens int `json:"total_tokens"`
	}
	if err := json.Unmarshal(res.Payload, &out); err != nil {
		t.Fatalf("解析 token 估算结果失败: %v，原文: %s", err, string(res.Payload))
	}
	want := (utf8.RuneCount(payload) + countTokensCharsPerToken - 1) / countTokensCharsPerToken
	if out.TotalTokens != want || want <= 0 {
		t.Fatalf("total_tokens 期望 %d，实际 %d", want, out.TotalTokens)
	}
	if calls.Load() != 0 {
		t.Fatalf("count_tokens 不应外呼上游，实际调用 %d 次", calls.Load())
	}
}

// TestActivePingRequestAndSuccess 断言探活请求体 stream 为 true、max_tokens 为 1 且首帧即返。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖探活请求体与首帧即返断言。
func TestActivePingRequestAndSuccess(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	uid := "uid-ping"
	xhxWritePingAuth(t, dir, uid)
	bodies := make(chan map[string]any, 1)
	release := make(chan struct{})
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies <- body
		w.Header().Set(headerContentType, sseContentType)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"p\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)
	start := time.Now()
	result := handleTestActive(pluginapi.ManagementRequest{Body: xhxMustJSON(t, map[string]any{
		"auth_index": uid,
		"model":      "sn-sensenova-6-9-flash",
	})})
	elapsed := time.Since(start)
	if elapsed >= 2*time.Second {
		t.Fatalf("探活首帧即返耗时过长: %v", elapsed)
	}
	if result["ok"] != true {
		t.Fatalf("探活期望成功，实际: %+v", result)
	}
	if _, hasError := result["error"]; hasError {
		t.Fatalf("探活成功时不应返回 error: %+v", result)
	}
	body := <-bodies
	if body["stream"] != true {
		t.Fatalf("探活请求 stream 应为 true: %v", body["stream"])
	}
	if xhxNumberField(t, body, "max_tokens") != 1 {
		t.Fatalf("探活请求 max_tokens 期望 1，实际 %v", body["max_tokens"])
	}
	opts, _ := body["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("探活请求 stream_options.include_usage 应为 true: %v", body["stream_options"])
	}
	if body["model"] != "sn-sensenova-6-9-flash" {
		t.Fatalf("探活请求 model 不符合预期: %v", body["model"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("探活请求 messages 数量不符合预期: %v", body["messages"])
	}
	firstMessage, _ := messages[0].(map[string]any)
	if firstMessage["role"] != upstreamMessageRoleUser || firstMessage["content"] != activePingPrompt {
		t.Fatalf("探活请求消息内容不符合预期: %v", firstMessage)
	}
}

// TestActivePingErrorEventFails 断言探活遇到 HTTP 200 下的 event: error 判为失败并覆盖参数校验分支。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖探活错误事件与管理入口断言。
func TestActivePingErrorEventFails(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	uid := "uid-ping-err"
	xhxWritePingAuth(t, dir, uid)
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, sseContentType)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: error\ndata: {\"error\":{\"code\":1000007,\"message\":\"积分不足\"}}\n\n")
	}))
	result := handleTestActive(pluginapi.ManagementRequest{Body: xhxMustJSON(t, map[string]any{"auth_index": uid})})
	if result["ok"] == true {
		t.Fatalf("event: error 不应判为成功: %+v", result)
	}
	errText, _ := result["error"].(string)
	if !strings.Contains(errText, "活跃测试失败") || !strings.Contains(errText, "积分不足") {
		t.Fatalf("探活失败文案不符合预期: %q", errText)
	}
	missing := handleTestActive(pluginapi.ManagementRequest{Body: []byte(`{}`)})
	if missing["error"] != "auth_index is required" {
		t.Fatalf("缺少 auth_index 期望固定错误，实际: %+v", missing)
	}
	notFound := handleTestActive(pluginapi.ManagementRequest{Body: xhxMustJSON(t, map[string]any{"auth_index": "uid-not-exist"})})
	notFoundText, _ := notFound["error"].(string)
	if !strings.Contains(notFoundText, "账号凭据不存在") {
		t.Fatalf("不存在的账号期望凭据不存在错误，实际: %+v", notFound)
	}
	if nilResult := handleTestActiveWithAuth(nil, "x", ""); nilResult["error"] != "账号凭据为空" {
		t.Fatalf("空凭据期望固定错误，实际: %+v", nilResult)
	}
}

// TestActivePingUnknownModel 断言探活指定未知模型时本地报错且 mock 上游计数为 0。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-04 覆盖探活未知模型零外呼断言。
func TestActivePingUnknownModel(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	uid := "uid-ping-unknown"
	xhxWritePingAuth(t, dir, uid)
	var calls atomic.Int64
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	result := handleTestActive(pluginapi.ManagementRequest{Body: xhxMustJSON(t, map[string]any{
		"auth_index": uid,
		"model":      "probe-invalid-model",
	})})
	errText, _ := result["error"].(string)
	if !strings.Contains(errText, "未知模型") {
		t.Fatalf("未知模型期望返回未知模型错误，实际: %+v", result)
	}
	if calls.Load() != 0 {
		t.Fatalf("未知模型不应外呼上游，实际调用 %d 次", calls.Load())
	}
}
