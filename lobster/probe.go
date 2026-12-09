package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode/utf8"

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
	probeMaxLines = 400
	// probeMaxTokens leaves room for reasoning-only models: with a very small
	// budget the whole allowance is spent on reasoning_content, content stays
	// empty, and a healthy model looks like an empty answer.
	probeMaxTokens = 128
)

// probeRead is what one probe extracted from the stream.
type probeRead struct {
	Content      string
	Reasoning    string
	ChunkCount   int
	FinishReason string
}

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
		"max_tokens": probeMaxTokens,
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

	read, errRead := readProbeStream(rc, probeMaxPreview)
	if errRead != nil {
		return map[string]any{
			"ok":         false,
			"auth_index": authIndex,
			"model":      model,
			"upstream":   upstreamModel,
			"status":     status,
			"latency_ms": latency,
			"horizon_ms": time.Since(started).Milliseconds(),
			"error":      wrapUpstreamError(errRead).Error(),
		}
	}
	if read.ChunkCount == 0 {
		// A stream that ends without a single chunk is a silent upstream failure,
		// not a successful empty answer.
		return map[string]any{
			"ok":         false,
			"auth_index": authIndex,
			"model":      model,
			"upstream":   upstreamModel,
			"status":     status,
			"latency_ms": latency,
			"error":      "上游返回空流（没有任何分片），请检查模型是否被该账号允许",
		}
	}
	preview := read.Content
	reasoningOnly := false
	if strings.TrimSpace(preview) == "" && strings.TrimSpace(read.Reasoning) != "" {
		// Reasoning models spend the budget on reasoning_content first; that still
		// proves the credential and model route work.
		preview = read.Reasoning
		reasoningOnly = true
	}
	return map[string]any{
		"ok":             true,
		"auth_index":     authIndex,
		"model":          model,
		"upstream":       upstreamModel,
		"status":         status,
		"latency_ms":     latency,
		"chunks":         read.ChunkCount,
		"reasoning_only": reasoningOnly,
		"finish_reason":  read.FinishReason,
		"preview":        preview,
	}
}

// readProbeStream reads just enough of the SSE stream to prove the model
// answered. It returns on the first upstream error frame so a business failure is
// reported instead of being mistaken for an empty success.
func readProbeStream(r io.Reader, maxLen int) (probeRead, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)

	var out probeRead
	var content, reasoning strings.Builder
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
			return out, errUpstream
		}
		out.ChunkCount++
		content.WriteString(deltaField(obj, "content"))
		reasoning.WriteString(deltaField(obj, "reasoning_content"))
		if fr := finishReason(obj); fr != "" {
			out.FinishReason = fr
		}
		if content.Len() >= maxLen {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return out, err
	}
	out.Content = clampPreview(content.String(), maxLen)
	out.Reasoning = clampPreview(reasoning.String(), maxLen)
	return out, nil
}

// clampPreview trims a collected fragment to the reply budget without splitting
// a multi-byte rune.
func clampPreview(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// deltaField pulls one streamed field out of a chat.completion.chunk. Reasoning
// models emit reasoning_content before content, so both are needed to prove life.
func deltaField(obj map[string]any, field string) string {
	delta, _ := firstChoice(obj)["delta"].(map[string]any)
	if delta == nil {
		return ""
	}
	value, _ := delta[field].(string)
	return value
}

// finishReason reports the chunk's finish_reason when it carries one.
func finishReason(obj map[string]any) string {
	value, _ := firstChoice(obj)["finish_reason"].(string)
	return value
}

// firstChoice returns choices[0] or an empty map, so callers need no nil dance.
func firstChoice(obj map[string]any) map[string]any {
	choices, _ := obj["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	first, _ := choices[0].(map[string]any)
	return first
}
