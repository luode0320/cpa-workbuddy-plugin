package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// activePingTimeout 是探活请求的整体上限。
//
// 探活必须秒级返回：上游思考型模型会先吐思维链再给正文，
// 非流式请求要等整段生成结束才返回，面板上就是 5~15 秒的假死。
const activePingTimeout = 60 * time.Second

// sendActivePing 对指定账号发起一次流式探活。
//
// [参数] sa 凭据；model 模型 id。
// [返回] string：首个有效输出片段；error 失败原因。
// 最近修改时间：2026-12-13 09:40:00；改动原因：新增流式首包即停探活。
//
// 探活走流式端点并在收到首个有效输出帧时立刻返回，
// 不等 [DONE]、不等整段思维链结束。
func sendActivePing(sa *storedAuth, model string) (string, error) {
	if sa == nil {
		return "", fmt.Errorf("凭据为空")
	}
	payload, err := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []map[string]any{{"role": "user", "content": "ping"}},
		"max_tokens": 16,
		"stream":     true,
	})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), activePingTimeout)
	defer cancel()
	upstream := newClient(currentConfig())
	stream, err := upstream.postChatStream(ctx, sa, payload)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	defer releaseUpstreamSession(upstream, sa, model)
	return firstStreamOutput(stream)
}

// firstStreamOutput 读取上游 SSE，返回首个有效输出片段。
//
// [参数] stream 上游流。
// [返回] string：首个有效输出片段；error 失败原因。
// 最近修改时间：2026-12-13 09:40:00；改动原因：新增流式首包即停探活。
//
// HTTP 200 不代表账号可用：上游把配额耗尽、排队、模型无效等业务错误
// 放在 SSE 帧里返回。收到首个有效输出前必须先把错误帧识别出来，
// 否则会把死号误报成活跃成功。
func firstStreamOutput(stream io.Reader) (string, error) {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "done") {
				break
			}
			if strings.Contains(lower, "error") {
				return "", fmt.Errorf("upstream error event")
			}
			continue
		}
		payload := stripDataPrefix(line)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		if err := decodeStreamError(payload); err != nil {
			return "", err
		}
		if content := streamChunkContent(payload); content != "" {
			return content, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("upstream returned no usable output frame")
}

// streamChunkContent 取出 SSE 帧里的正文或思考片段。
//
// [参数] payload 一帧的 JSON 正文。
// [返回] string：片段内容；该帧没有内容时为空串。
// 最近修改时间：2026-12-13 09:40:00；改动原因：新增流式首包即停探活。
//
// 思考型模型的第一帧往往只有 reasoning_content，正文随后才到；
// 两者都能证明账号与模型可用。
func streamChunkContent(payload string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(payload), &obj) != nil {
		return ""
	}
	choices, ok := obj["choices"].([]any)
	if !ok || len(choices) == 0 {
		return ""
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return ""
	}
	delta, _ := choice["delta"].(map[string]any)
	for _, key := range []string{"content", "reasoning_content"} {
		if v, ok := delta[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	message, _ := choice["message"].(map[string]any)
	if v, ok := message["content"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return ""
}

// handleTestActive 对指定账号发起一次最小推理探测。
//
// [参数] req 管理请求。
// [返回] map[string]any：探测结果。
// 最近修改时间：2026-12-13 09:40:00；改动原因：探活改为流式首包即停，拦截 HTTP 200 业务错误帧。
//
// 探测走真实上游但只请求极短的输出，用来判断账号是否真的可用，
// 不写任何状态。
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		Model     string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := credentialsForAuth(authIndex)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		specs := modelsForAuth(context.Background(), sa)
		if len(specs) == 0 {
			return map[string]any{"error": "no model available"}
		}
		model = specs[0].modelID
	}
	start := time.Now()
	reply, err := sendActivePing(sa, model)
	if err != nil {
		return map[string]any{
			"ok":      false,
			"model":   model,
			"error":   truncate(err.Error(), 200),
			"elapsed": time.Since(start).Round(time.Millisecond).String(),
		}
	}
	return map[string]any{
		"ok":      true,
		"model":   model,
		"reply":   truncate(reply, 120),
		"elapsed": time.Since(start).Round(time.Millisecond).String(),
	}
}
