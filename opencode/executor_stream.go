// executor_stream.go owns the streaming path. The host exposes upstream bodies
// as read/close handles rather than as a live connection, so this file drives
// the read loop and pushes translated frames back through stream.emit.
//
// Two details are easy to get wrong and both break clients:
//   - frames must be newline-terminated exactly once ("\n\n" per SSE frame);
//   - a translator that finalises on "data: [DONE]" needs that sentinel fed in
//     explicitly at end of stream, otherwise the client never sees completion.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

type rpcHostHTTPStreamResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers,omitempty"`
	StreamID   string      `json:"stream_id,omitempty"`
}

type rpcHostHTTPStreamReadResponse struct {
	Payload []byte `json:"payload,omitempty"`
	Error   string `json:"error,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

type rpcStreamEmitRequest struct {
	StreamID string `json:"stream_id"`
	Payload  []byte `json:"payload,omitempty"`
	Error    string `json:"error,omitempty"`
}

type rpcStreamCloseRequest struct {
	StreamID string `json:"stream_id"`
	Error    string `json:"error,omitempty"`
}

// errorStreamReadBudget bounds how many reads we do to recover an upstream
// error body before giving up. An error body is small; eight reads covers it.
const errorStreamReadBudget = 8

func handleExecutorExecuteStream(raw []byte) ([]byte, error) {
	var req rpcExecutorRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	streamID := strings.TrimSpace(req.StreamID)
	if streamID == "" {
		return nil, fmt.Errorf("stream_id is required for executor.execute_stream")
	}
	if errGuard := guardRejectAuth(req.AuthID); errGuard != nil {
		return nil, errGuard
	}

	upstreamStream, prepared, errStart := openUpstreamStream(req)
	if errStart != nil {
		return nil, errStart
	}

	// The read loop runs detached: the host has already returned once it gets
	// the response headers below.
	go forwardUpstreamStream(req.AuthID, prepared, upstreamStream.StreamID, streamID)

	return okEnvelope(map[string]any{
		"headers": http.Header{
			"Content-Type": []string{"text/event-stream; charset=utf-8"},
		},
	})
}

func openUpstreamStream(req rpcExecutorRequest) (rpcHostHTTPStreamResponse, preparedUpstreamCall, error) {
	prepared, errPrep := prepareUpstreamRequest(req, true)
	if errPrep != nil {
		return rpcHostHTTPStreamResponse{}, preparedUpstreamCall{}, errPrep
	}
	payload := map[string]any{
		"host_callback_id": req.HostCallbackID,
		"method":           http.MethodPost,
		"url":              prepared.upstreamURL,
		"headers":          prepared.upstreamHeaders,
		"body":             prepared.translatedReq,
	}
	raw, errCall := callHost(pluginabi.MethodHostHTTPDoStream, payload)
	if errCall != nil {
		return rpcHostHTTPStreamResponse{}, preparedUpstreamCall{}, errCall
	}
	var streamResp rpcHostHTTPStreamResponse
	if errUnmarshal := json.Unmarshal(raw, &streamResp); errUnmarshal != nil {
		return rpcHostHTTPStreamResponse{}, preparedUpstreamCall{}, errUnmarshal
	}
	if streamResp.StatusCode < 200 || streamResp.StatusCode >= 300 {
		errBody := readAndCloseErrorStream(streamResp.StreamID)
		return rpcHostHTTPStreamResponse{}, preparedUpstreamCall{}, statusError{
			code:       "upstream_error",
			message:    extractUpstreamErrorMessage(streamResp.StatusCode, errBody),
			httpStatus: streamResp.StatusCode,
		}
	}
	if strings.TrimSpace(streamResp.StreamID) == "" {
		return rpcHostHTTPStreamResponse{}, preparedUpstreamCall{}, fmt.Errorf("upstream stream opened with empty stream_id")
	}
	return streamResp, prepared, nil
}

// forwardUpstreamStream reads the upstream body line by line, translates when
// the client format differs from the wire format, and emits frames downstream.
func forwardUpstreamStream(authID string, prepared preparedUpstreamCall, httpStreamID, pluginStreamID string) {
	defer closeHostHTTPStream(httpStreamID)

	ctx := context.Background()
	needsTranslation := prepared.wireFormat != prepared.clientFormat
	var param any
	var pending []byte
	var usageSample openCodeUsageSample

	emit := func(chunk []byte) bool {
		if len(chunk) == 0 {
			return true
		}
		_, errEmit := callHost(pluginabi.MethodHostStreamEmit, rpcStreamEmitRequest{
			StreamID: pluginStreamID,
			Payload:  chunk,
		})
		return errEmit == nil
	}

	processLine := func(line []byte) bool {
		trimmed := bytes.TrimRight(line, "\r\n")
		observeStreamLineUsage(trimmed, &usageSample)
		if !needsTranslation {
			return emit(line)
		}
		if len(bytes.TrimSpace(trimmed)) == 0 {
			return true
		}
		frames := sdktranslator.TranslateStream(
			ctx,
			prepared.wireFormat,
			prepared.clientFormat,
			prepared.baseModel,
			prepared.originalRequest,
			prepared.translatedReq,
			trimmed,
			&param,
		)
		for _, frame := range frames {
			if !emit(terminateFrame(frame)) {
				return false
			}
		}
		return true
	}

	var streamErr string
	for {
		rawRead, errCall := callHost(pluginabi.MethodHostHTTPStreamRead, map[string]any{
			"stream_id": httpStreamID,
		})
		if errCall != nil {
			streamErr = errCall.Error()
			break
		}
		var readResp rpcHostHTTPStreamReadResponse
		if errUnmarshal := json.Unmarshal(rawRead, &readResp); errUnmarshal != nil {
			streamErr = errUnmarshal.Error()
			break
		}
		if len(readResp.Payload) > 0 {
			pending = append(pending, readResp.Payload...)
			for {
				idx := bytes.IndexByte(pending, '\n')
				if idx < 0 {
					break
				}
				line := append([]byte(nil), pending[:idx+1]...)
				pending = pending[idx+1:]
				if !processLine(line) {
					streamErr = "downstream stream closed"
					break
				}
			}
			if streamErr != "" {
				break
			}
		}
		if readResp.Error != "" {
			streamErr = readResp.Error
			break
		}
		if readResp.Done {
			break
		}
	}

	if streamErr == "" && len(pending) > 0 {
		_ = processLine(pending)
	}
	// Some upstreams end the body without an explicit sentinel; the client still
	// needs one to close the SSE iterator.
	if streamErr == "" && needsTranslation && prepared.wireFormat == sdktranslator.FormatOpenAI {
		frames := sdktranslator.TranslateStream(
			ctx,
			prepared.wireFormat,
			prepared.clientFormat,
			prepared.baseModel,
			prepared.originalRequest,
			prepared.translatedReq,
			[]byte("data: [DONE]"),
			&param,
		)
		for _, frame := range frames {
			_ = emit(terminateFrame(frame))
		}
	}

	// Close the downstream stream first, then record usage.
	//
	// The order matters. The client treats the terminal frame as the end of
	// the response and closes its side immediately, so any work between the
	// last frame and the close opens a window in which the next emit hits an
	// already-closed downstream stream. That surfaces as
	// "downstream stream closed", which the host records as a failed request
	// with HTTP 499, even though the client already received a complete
	// answer. Persisting usage can take tens of milliseconds (the snapshot
	// file holds every recent event), so doing it before the close turned
	// that window into a systematic false failure. Closing first keeps the
	// window at zero; the usage write happens after the client is done.
	_, _ = callHost(pluginabi.MethodHostStreamClose, rpcStreamCloseRequest{
		StreamID: pluginStreamID,
		Error:    streamErr,
	})

	commitUsage(authID, prepared.baseModel, usageSample)
}

// terminateFrame guarantees an SSE frame ends with exactly one blank-line
// separator; double-separating breaks strict clients.
func terminateFrame(frame []byte) []byte {
	if len(frame) == 0 {
		return frame
	}
	if bytes.HasSuffix(frame, []byte("\n\n")) {
		return frame
	}
	if bytes.HasSuffix(frame, []byte("\n")) {
		return append(frame, '\n')
	}
	return append(frame, '\n', '\n')
}

func readAndCloseErrorStream(httpStreamID string) []byte {
	if strings.TrimSpace(httpStreamID) == "" {
		return nil
	}
	defer closeHostHTTPStream(httpStreamID)
	var out []byte
	for i := 0; i < errorStreamReadBudget; i++ {
		raw, errCall := callHost(pluginabi.MethodHostHTTPStreamRead, map[string]any{
			"stream_id": httpStreamID,
		})
		if errCall != nil {
			break
		}
		var resp rpcHostHTTPStreamReadResponse
		if json.Unmarshal(raw, &resp) != nil {
			break
		}
		if len(resp.Payload) > 0 {
			out = append(out, resp.Payload...)
		}
		if resp.Done || resp.Error != "" || len(out) > 16384 {
			break
		}
	}
	return out
}

func closeHostHTTPStream(httpStreamID string) {
	if strings.TrimSpace(httpStreamID) == "" {
		return
	}
	_, _ = callHost(pluginabi.MethodHostHTTPStreamClose, map[string]any{
		"stream_id": httpStreamID,
	})
}
