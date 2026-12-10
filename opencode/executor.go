// executor.go owns the outbound inference path: pick the model's native wire
// protocol, translate the client payload into it, build the per-protocol URL
// and headers, then run the non-stream call.
//
// Streaming lives in executor_stream.go; the two share prepareUpstreamRequest so
// translation and header rules cannot drift between paths.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type rpcExecutorRequest struct {
	pluginapi.ExecutorRequest
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcExecutorHTTPRequest struct {
	pluginapi.ExecutorHTTPRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// preparedUpstreamCall is everything the two transport paths need after
// translation. Keeping originalRequest alongside translatedReq is what lets the
// response translator reconstruct the client's expectations.
type preparedUpstreamCall struct {
	baseModel       string
	suffix          string
	hasSuffix       bool
	spec            goModelSpec
	clientFormat    sdktranslator.Format
	wireFormat      sdktranslator.Format
	originalRequest []byte
	translatedReq   []byte
	upstreamURL     string
	upstreamHeaders http.Header
}

func handleExecutorExecute(raw []byte) ([]byte, error) {
	var req rpcExecutorRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	resp, errExec := executeNonStream(context.Background(), req)
	if errExec != nil {
		return nil, errExec
	}
	return okEnvelope(resp)
}

func handleExecutorCountTokens(_ []byte) ([]byte, error) {
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: []byte(`{"input_tokens":0,"total_tokens":0}`),
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	})
}

// handleExecutorHTTPRequest serves the host's generic passthrough call, e.g. a
// client fetching /v1/models through this provider.
func handleExecutorHTTPRequest(raw []byte) ([]byte, error) {
	var req rpcExecutorHTTPRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	token, orgID := extractAuthCredentials(req.StorageJSON, req.Attributes)
	headers := cloneHTTPHeader(req.Headers)
	if headers == nil {
		headers = make(http.Header)
	}
	if token != "" && headers.Get("Authorization") == "" {
		headers.Set("Authorization", "Bearer "+token)
	}
	if orgID != "" && headers.Get("x-opencode-org-id") == "" {
		headers.Set("x-opencode-org-id", orgID)
	}
	if headers.Get("x-opencode-session") == "" {
		headers.Set("x-opencode-session", resolveSessionHeader(req.Headers, nil))
	}
	headers.Set("User-Agent", currentConfig().UserAgent)
	resp, errHTTP := doHostHTTP(req.HostCallbackID, req.Method, req.URL, headers, req.Body)
	if errHTTP != nil {
		return nil, errHTTP
	}
	return okEnvelope(pluginapi.ExecutorHTTPResponse{
		StatusCode: resp.StatusCode,
		Body:       resp.Body,
		Headers:    resp.Headers,
	})
}

// prepareUpstreamRequest normalises the model, translates the payload into the
// model's wire protocol, applies thinking controls, and builds the URL and
// auth headers. Any failure here is returned before a network call is made.
func prepareUpstreamRequest(req rpcExecutorRequest, stream bool) (preparedUpstreamCall, error) {
	baseModel, suffix, hasSuffix := splitModelThinkingSuffix(strings.TrimSpace(req.Model))
	baseModel = strings.TrimPrefix(baseModel, "models/")
	if idx := strings.LastIndex(baseModel, "/"); idx >= 0 {
		baseModel = baseModel[idx+1:]
	}
	spec := lookupModelSpec(baseModel)

	clientFormatStr := strings.ToLower(strings.TrimSpace(firstNonEmpty(req.Format, req.SourceFormat, "openai")))
	clientFormat := normalizeTranslatorFormat(clientFormatStr)
	wireFormat := normalizeTranslatorFormat(string(spec.Protocol))

	sourcePayload := req.Payload
	if len(sourcePayload) == 0 {
		sourcePayload = req.OriginalRequest
	}
	originalRequest := req.OriginalRequest
	if len(originalRequest) == 0 {
		originalRequest = sourcePayload
	}

	translated := bytes.Clone(sourcePayload)
	if clientFormat != wireFormat {
		env := sdktranslator.TranslateRequestEnvelope(context.Background(), clientFormat, wireFormat, sdktranslator.RequestEnvelope{
			Format: clientFormat,
			Model:  baseModel,
			Stream: stream,
			Body:   sourcePayload,
		})
		// v7 SDK 的 TranslateRequestEnvelope 不返回 error（v8 才在 RequestEnvelope
		// 上带 Err 字段），翻译失败表现为 Body 为空，此时保留原始请求体继续转发，
		// 由上游给出权威报错，避免把翻译层问题伪装成插件内部错误。
		if len(env.Body) > 0 {
			translated = env.Body
		}
	}

	translated = finalizeWirePayload(translated, spec, baseModel, suffix, hasSuffix, stream)

	token, orgID := extractAuthCredentials(req.StorageJSON, req.AuthAttributes)
	if token == "" {
		return preparedUpstreamCall{}, statusError{
			code:       "unauthorized",
			message:    "OpenCode Go credential has no access token or API key",
			httpStatus: http.StatusUnauthorized,
		}
	}

	cfg := currentConfig()
	upstreamURL := buildUpstreamEndpointURL(cfg.InferenceBaseURL, spec.Protocol, baseModel, stream)

	headers := http.Header{
		"Authorization":      []string{"Bearer " + token},
		"Content-Type":       []string{"application/json"},
		"User-Agent":         []string{cfg.UserAgent},
		"x-opencode-session": []string{resolveSessionHeader(req.Headers, req.Metadata)},
	}
	if orgID != "" {
		headers.Set("x-opencode-org-id", orgID)
	}
	if stream {
		headers.Set("Accept", "text/event-stream")
	} else {
		headers.Set("Accept", "application/json")
	}
	if spec.Protocol == wireProtocolAnthropic {
		headers.Set("anthropic-version", "2023-06-01")
		headers.Set("anthropic-beta", "interleaved-thinking-2025-05-14")
	}

	return preparedUpstreamCall{
		baseModel:       baseModel,
		suffix:          suffix,
		hasSuffix:       hasSuffix,
		spec:            spec,
		clientFormat:    clientFormat,
		wireFormat:      wireFormat,
		originalRequest: originalRequest,
		translatedReq:   translated,
		upstreamURL:     upstreamURL,
		upstreamHeaders: headers,
	}, nil
}

// finalizeWirePayload applies the per-protocol housekeeping the host expects:
// pin the model id, force the stream flag, strip fields the upstream rejects.
func finalizeWirePayload(payload []byte, spec goModelSpec, baseModel, suffix string, hasSuffix, stream bool) []byte {
	out := bytes.Clone(payload)
	switch spec.Protocol {
	case wireProtocolChatCompletions:
		out, _ = sjson.SetBytes(out, "model", baseModel)
		out, _ = sjson.SetBytes(out, "stream", stream)
		if stream {
			out, _ = sjson.SetBytes(out, "stream_options.include_usage", true)
		} else {
			out, _ = sjson.DeleteBytes(out, "stream_options")
		}
		if hasSuffix {
			out = applyChatThinkingSuffix(out, spec, suffix)
		}
	case wireProtocolResponses:
		out, _ = sjson.SetBytes(out, "model", baseModel)
		out, _ = sjson.SetBytes(out, "stream", stream)
		// The upstream keeps no response store, so these two would 4xx.
		out, _ = sjson.DeleteBytes(out, "previous_response_id")
		out, _ = sjson.DeleteBytes(out, "prompt_cache_retention")
		if hasSuffix {
			out = applyResponsesThinkingSuffix(out, spec, suffix)
		}
	case wireProtocolAnthropic:
		out, _ = sjson.SetBytes(out, "model", baseModel)
		out, _ = sjson.SetBytes(out, "stream", stream)
		if !gjson.GetBytes(out, "max_tokens").Exists() {
			maxTok := spec.MaxOutput
			if maxTok <= 0 || maxTok > 64000 {
				maxTok = 32000
			}
			out, _ = sjson.SetBytes(out, "max_tokens", maxTok)
		}
		if hasSuffix {
			out = applyAnthropicThinkingSuffix(out, spec, suffix)
		}
	case wireProtocolGemini:
		// Gemini takes the model from the URL path, not the body.
		out, _ = sjson.DeleteBytes(out, "model")
		if hasSuffix {
			out = applyGeminiThinkingSuffix(out, spec, suffix)
		}
	}
	return out
}

// buildUpstreamEndpointURL maps a wire protocol onto its native path. The
// Gemini streaming path needs alt=sse to emit server-sent events.
func buildUpstreamEndpointURL(baseURL string, proto wireProtocol, modelID string, stream bool) string {
	baseURL = strings.TrimRight(baseURL, "/")
	switch proto {
	case wireProtocolResponses:
		return baseURL + "/openai/v1/responses"
	case wireProtocolAnthropic:
		return baseURL + "/anthropic/v1/messages"
	case wireProtocolGemini:
		action := "generateContent"
		if stream {
			action = "streamGenerateContent?alt=sse"
		}
		return fmt.Sprintf("%s/google/v1beta/models/%s:%s", baseURL, modelID, action)
	default:
		return baseURL + "/openai/v1/chat/completions"
	}
}

func executeNonStream(ctx context.Context, req rpcExecutorRequest) (pluginapi.ExecutorResponse, error) {
	if errGuard := guardRejectAuth(req.AuthID); errGuard != nil {
		return pluginapi.ExecutorResponse{}, errGuard
	}
	prepared, errPrep := prepareUpstreamRequest(req, false)
	if errPrep != nil {
		return pluginapi.ExecutorResponse{}, errPrep
	}
	httpResp, errHTTP := doHostHTTP(req.HostCallbackID, http.MethodPost, prepared.upstreamURL, prepared.upstreamHeaders, prepared.translatedReq)
	if errHTTP != nil {
		return pluginapi.ExecutorResponse{}, errHTTP
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return pluginapi.ExecutorResponse{}, statusError{
			code:       "upstream_error",
			message:    extractUpstreamErrorMessage(httpResp.StatusCode, httpResp.Body),
			httpStatus: httpResp.StatusCode,
		}
	}

	recordUsagePayload(req.AuthID, prepared.baseModel, prepared.spec.Protocol, httpResp.Body)

	outPayload := bytes.Clone(httpResp.Body)
	if prepared.wireFormat != prepared.clientFormat {
		var param any
		outPayload = sdktranslator.TranslateNonStream(
			ctx,
			prepared.wireFormat,
			prepared.clientFormat,
			prepared.baseModel,
			prepared.originalRequest,
			prepared.translatedReq,
			httpResp.Body,
			&param,
		)
	}
	return pluginapi.ExecutorResponse{
		Payload: outPayload,
		Headers: httpResp.Headers,
	}, nil
}

// extractUpstreamErrorMessage digs the human-readable cause out of an upstream
// error body. Falls back to the raw body so an unknown shape is still visible.
func extractUpstreamErrorMessage(status int, body []byte) string {
	if msg := strings.TrimSpace(gjson.GetBytes(body, "error.message").String()); msg != "" {
		return msg
	}
	if msg := strings.TrimSpace(gjson.GetBytes(body, "message").String()); msg != "" {
		return msg
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
		if len(trimmed) > 2048 {
			trimmed = trimmed[:2048] + "..."
		}
		return trimmed
	}
	return fmt.Sprintf("OpenCode Go upstream returned HTTP %d", status)
}

func normalizeTranslatorFormat(format string) sdktranslator.Format {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "claude", "anthropic", "anthropic-messages":
		return sdktranslator.FormatClaude
	case "codex", "openai-response", "responses", "response":
		return sdktranslator.FormatOpenAIResponse
	case "gemini", "google":
		return sdktranslator.FormatGemini
	default:
		return sdktranslator.FormatOpenAI
	}
}

func cloneHTTPHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vals := range h {
		out[k] = append([]string(nil), vals...)
	}
	return out
}

var _ = pluginabi.MethodExecutorExecute
