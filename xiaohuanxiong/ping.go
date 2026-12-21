// ping.go 实现面板“测试”按钮的单账号流式探活：首帧有效输出即刻返回并异步关闭响应体。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// activePingTimeout 是单次活泼探活的总超时时间。
	activePingTimeout = 30 * time.Second
	// activePingPrompt 是探活请求的用户消息内容。
	activePingPrompt = "ping"
	// activePingTitle 是探活请求的会话标题。
	activePingTitle = "ping"
	// activePingMaxTokens 是探活请求的最大输出 token 数，只需首帧输出。
	activePingMaxTokens = 1
	// activePingSessionPrefix 是探活会话标识前缀。
	activePingSessionPrefix = "xhx-ping-"
)

// handleTestActive 处理面板发起的单账号手动活跃测试请求。
// [参数] req：宿主管理请求，Body 含 auth_index（可兼容 auth_id）与可选 model。
// [返回] map[string]any：成功或失败结果描述。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现探活管理入口。
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		AuthID    string `json:"auth_id"`
		Model     string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &body)
	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		authIndex = strings.TrimSpace(body.AuthID)
	}
	if authIndex == "" {
		return map[string]any{"error": "auth_index is required"}
	}
	sa, err := findAuthForActiveTest(authIndex)
	if err != nil || sa == nil {
		return map[string]any{"error": fmt.Sprintf("账号凭据不存在: %s", authIndex)}
	}
	return handleTestActiveWithAuth(sa, authIndex, strings.TrimSpace(body.Model))
}

// findAuthForActiveTest 按 auth_index 在物理 auth 文件列表中定位对应凭据。
// [参数] authIndex：面板传入的账号标识、文件名或文件名主体。
// [返回] *storedAuth：命中的凭据文档；error：未找到时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 为探活提供本地凭据查找。
func findAuthForActiveTest(authIndex string) (*storedAuth, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, fmt.Errorf("empty auth index")
	}
	matches := func(sa *storedAuth, path string) bool {
		if sa == nil {
			return false
		}
		uid := strings.TrimSpace(sa.UserID)
		if uid != "" && (uid == authIndex || sanitizeAuthUID(uid) == authIndex) {
			return true
		}
		if path != "" {
			base := filepath.Base(path)
			if base == authIndex || strings.TrimSuffix(base, ".json") == authIndex {
				return true
			}
		}
		fileName := authFileNameFor(sa)
		return fileName == authIndex || strings.TrimSuffix(fileName, ".json") == authIndex
	}
	files, err := listAuthFiles()
	if err == nil {
		for _, path := range files {
			sa, loadErr := loadAuthFile(path)
			if loadErr != nil {
				continue
			}
			if matches(sa, path) {
				if sa.FilePath == "" {
					sa.FilePath = path
				}
				return sa, nil
			}
		}
	}
	// 兼容 auth_index 直接是文件名或文件路径的调用，同时拒绝路径穿越片段。
	if !strings.ContainsAny(authIndex, "/\\") && authIndex != ".." {
		if dir := currentAuthDir(); dir != "" {
			candidate := filepath.Join(dir, authIndex)
			if !strings.HasSuffix(strings.ToLower(candidate), ".json") {
				candidate += ".json"
			}
			if sa, loadErr := loadAuthFile(candidate); loadErr == nil && matches(sa, candidate) {
				return sa, nil
			}
		}
	}
	return nil, fmt.Errorf("auth not found: %s", authIndex)
}

// handleTestActiveWithAuth 对指定账号发起一次流式活泼探活。
// [参数] sa：账号凭据；authIndex：用于日志的账号索引；model：调用方指定模型，为空时用默认模型。
// [返回] map[string]any：成功或失败结果描述。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现探活执行与结果回传。
func handleTestActiveWithAuth(sa *storedAuth, authIndex, model string) map[string]any {
	if sa == nil {
		return map[string]any{"error": "账号凭据为空"}
	}
	start := time.Now()
	chosenModel := strings.TrimSpace(model)
	if chosenModel == "" {
		chosenModel = defaultExecutorModel
	}
	upstreamModel, _, err := resolveExecutorModel(chosenModel, sa)
	if err != nil {
		return map[string]any{"error": fmt.Sprintf("未知模型: %s", chosenModel), "model": chosenModel}
	}
	if err := sendActivePing(sa, upstreamModel); err != nil {
		return map[string]any{
			"error": fmt.Sprintf("活跃测试失败 (模型: %s): %v", chosenModel, err),
			"model": chosenModel,
		}
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	key := firstNonEmptyString(strings.TrimSpace(sa.UserID), strings.TrimSpace(authIndex))
	log.Printf("[%s] manual active ping test success for %s with model %s (took %v)", providerName, key, chosenModel, elapsed)
	return map[string]any{
		"ok":      true,
		"model":   chosenModel,
		"elapsed": elapsed.String(),
		"message": fmt.Sprintf("活跃成功 (模型: %s, 耗时: %v)", chosenModel, elapsed),
	}
}

// sendActivePing 发送 stream 为 true 且 max_tokens 为 1 的探活请求，收到首个有效输出帧即成功返回。
// [参数] sa：账号凭据；upstreamModel：已校验的上游模型标识。
// [返回] error：上游失败、错误事件或未产出有效输出时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现首帧即返的流式探活。
func sendActivePing(sa *storedAuth, upstreamModel string) error {
	requestBody, err := json.Marshal(map[string]any{
		"model":          upstreamModel,
		"messages":       []map[string]any{{"role": upstreamMessageRoleUser, "content": activePingPrompt}},
		"stream":         true,
		"max_tokens":     activePingMaxTokens,
		"stream_options": map[string]any{"include_usage": true},
	})
	if err != nil {
		return err
	}
	deviceID := firstNonEmptyString(strings.TrimSpace(sa.DeviceID), deriveDeviceID(sa.UserID))
	info := sessionInfo{
		SessionID: activePingSessionPrefix + deviceID,
		TurnID:    newTurnID(),
		Title:     activePingTitle,
	}
	ctx, cancel := context.WithTimeout(context.Background(), activePingTimeout)
	defer cancel()
	httpReq, err := newUpstreamChatRequest(ctx, sa, requestBody, info)
	if err != nil {
		return err
	}
	resp, err := newExecutorStreamClient().Do(httpReq)
	if err != nil {
		return err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamErrorBodyLimit))
		_ = resp.Body.Close()
		return fmt.Errorf("upstream %d: %s", resp.StatusCode, redactErrorMessage(upstreamErrorMessage(resp.StatusCode, errBody)))
	}
	if err := scanActivePingFrame(resp.Body); err != nil {
		_ = resp.Body.Close()
		return err
	}
	// 收到首个有效输出帧后立即返回，并异步取消请求与关闭响应体。
	go func() {
		cancel()
		_ = resp.Body.Close()
	}()
	return nil
}

// scanActivePingFrame 逐行扫描探活响应，遇首个有效输出帧返回 nil，遇错误事件或提前结束返回错误。
// [参数] body：上游响应体读取器。
// [返回] error：失败原因；收到有效输出时为 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-04 实现探活首帧识别与错误事件拦截。
func scanActivePingFrame(body io.Reader) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), sseMaxLineBytes)
	eventName := ""
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ":") {
			continue
		}
		if strings.HasPrefix(line, sseEventPrefix) {
			value := strings.TrimSpace(line[len(sseEventPrefix):])
			if strings.EqualFold(value, sseDoneEvent) {
				return fmt.Errorf("upstream stream ended without content")
			}
			eventName = value
			continue
		}
		if !strings.HasPrefix(line, sseDataPrefix) {
			continue
		}
		payload := strings.TrimSpace(line[len(sseDataPrefix):])
		if payload == "" {
			continue
		}
		if payload == sseDoneMarker {
			return fmt.Errorf("upstream stream ended without content")
		}
		if strings.EqualFold(strings.TrimSpace(eventName), sseErrorEvent) || spotErrorEvent(eventName, []byte(payload)) {
			return fmt.Errorf("upstream stream error: %s", redactErrorMessage(sseErrorFrame([]byte(payload))))
		}
		eventName = ""
		if activePingHasOutput([]byte(payload)) {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("upstream stream read error: %w", err)
	}
	return fmt.Errorf("upstream stream ended without content")
}

// activePingHasOutput 判断单帧 JSON 是否包含有效输出（非空 content、思考内容或工具调用）。
// [参数] data：数据帧载荷字节。
// [返回] bool：存在有效输出时为 true；仅 role 帧返回 false。
// 最近修改时间：2026-12-21；改动原因：TASK-04 识别探活首帧有效输出。
func activePingHasOutput(data []byte) bool {
	var frame struct {
		Choices []struct {
			Delta   map[string]any `json:"delta"`
			Message map[string]any `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		return false
	}
	for _, choice := range frame.Choices {
		if delta := choice.Delta; delta != nil {
			if strings.TrimSpace(contentText(delta["content"])) != "" {
				return true
			}
			if strings.TrimSpace(contentText(delta["reasoning_content"])) != "" {
				return true
			}
			if strings.TrimSpace(contentText(delta["reasoning"])) != "" {
				return true
			}
			if calls, ok := delta["tool_calls"].([]any); ok && len(calls) > 0 {
				return true
			}
		}
		if message := choice.Message; message != nil {
			if strings.TrimSpace(contentText(message["content"])) != "" {
				return true
			}
			if strings.TrimSpace(contentText(message["reasoning_content"])) != "" {
				return true
			}
		}
	}
	return false
}
