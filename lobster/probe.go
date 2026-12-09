package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// probeTimeout bounds a single model probe so a hung upstream cannot pin a
	// management request open.
	probeTimeout = 45 * time.Second
	// probePrompt is intentionally tiny: the point is to prove the credential and
	// model route work, not to measure quality.
	probePrompt = "ping"
	// probeMaxPreview caps how much of the answer travels back to the panel.
	probeMaxPreview = 120
	// probeMaxLines caps how much of the SSE stream a probe consumes before it
	// stops reading and closes the connection.
	probeMaxLines = 200
)

// handleTestActive sends one minimal streaming completion through a specific
// credential, mirroring the host's "active ping" semantics. It is deliberately
// side-effect free: a failed probe must not cool the credential, rewrite the
// model-denied note, or refresh tokens (a refresh can rotate the refresh token,
// which would strand the stored copy if the probe then failed).
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		Model     string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &body)

	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"ok": false, "error": "auth_index is required"}
	}
	raw, err := hostAuthGet(authIndex)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "auth_index": authIndex}
	}
	sa, err := parseStored(raw)
	if err != nil {
		return map[string]any{"ok": false, "error": "解析凭据失败: " + err.Error(), "auth_index": authIndex}
	}

	model := strings.TrimSpace(body.Model)
	if model == "" {
		specs := modelsForAuth(context.Background(), sa)
		if len(specs) == 0 {
			return map[string]any{"ok": false, "error": "该账号没有可用模型", "auth_index": authIndex}
		}
		model = specs[0].modelID
	}
	upstreamModel := resolveUpstreamModel(model)

	payload, err := json.Marshal(map[string]any{
		"model":      upstreamModel,
		"stream":     true,
		"max_tokens": 16,
		"messages": []map[string]any{
			{"role": "user", "content": probePrompt},
		},
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	started := time.Now()
	rc, status, errStream := newClient(currentConfig()).chatStream(ctx, sa, payload)
	latency := time.Since(started).Milliseconds()
	if errStream != nil {
		return map[string]any{
			"ok":         false,
			"auth_index": authIndex,
			"model":      model,
			"upstream":   upstreamModel,
			"status":     status,
			"latency_ms": latency,
			"error":      wrapUpstreamError(errStream).Error(),
		}
	}
	defer rc.Close()

	preview, errRead := firstContentPreview(rc, probeMaxPreview)
	if errRead != nil {
		return map[string]any{
			"ok":         false,
			"auth_index": authIndex,
			"model":      model,
			"upstream":   upstreamModel,
			"status":     status,
			"latency_ms": latency,
			"error":      wrapUpstreamError(errRead).Error(),
		}
	}
	return map[string]any{
		"ok":         true,
		"auth_index": authIndex,
		"model":      model,
		"upstream":   upstreamModel,
		"status":     status,
		"latency_ms": latency,
		"preview":    preview,
	}
}

// firstContentPreview reads just enough of the SSE stream to prove the model
// answered. It returns on the first upstream error frame so a business failure is
// reported instead of being mistaken for an empty success.
func firstContentPreview(r io.Reader, maxLen int) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)

	var text strings.Builder
	for lines := 0; scanner.Scan() && lines < probeMaxLines; lines++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "event:") {
			continue
		}
		payload := stripDataPrefix(line)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var obj map[string]any
		if json.Unmarshal([]byte(payload), &obj) != nil {
			continue
		}
		if errUpstream := sseErrorFromChunk(obj); errUpstream != nil {
			return text.String(), errUpstream
		}
		text.WriteString(deltaContent(obj))
		if text.Len() >= maxLen {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return text.String(), err
	}
	preview := text.String()
	if len(preview) > maxLen {
		preview = preview[:maxLen]
	}
	return preview, nil
}

// deltaContent pulls the streamed text out of one chat.completion.chunk.
func deltaContent(obj map[string]any) string {
	choices, _ := obj["choices"].([]any)
	if len(choices) == 0 {
		return ""
	}
	first, _ := choices[0].(map[string]any)
	if first == nil {
		return ""
	}
	delta, _ := first["delta"].(map[string]any)
	if delta == nil {
		return ""
	}
	content, _ := delta["content"].(string)
	return content
}
