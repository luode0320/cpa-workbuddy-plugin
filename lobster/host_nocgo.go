//go:build !cgo

package main

// Non-cgo build fallback.
//
// CI's test matrix runs "go test ./..." without a C toolchain, so the cgo
// bridge in main.go (host RPC table, c-shared exports) is not compiled there.
// This file supplies the same seams in pure Go so the package still builds and
// tests can drive the real call sites: host RPC fails with the same "host API
// unavailable" error the cgo path returns before cliproxy_plugin_init, and the
// envelope helpers are the ones main.go would otherwise export.
// It is never part of a released artifact: the release build is
// -buildmode=c-shared with CGO_ENABLED=1.

import (
	"encoding/json"
	"fmt"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// hostAPI mirrors the cgo host table for the guards in log.go and main.go: with
// no host attached both stay nil, so structured logging is skipped and every
// RPC reports "host API unavailable".
type cgoHostAPI struct {
	call interface{}
}

var hostAPI *cgoHostAPI

// hostCall reports that no host RPC table is attached, mirroring the cgo
// implementation's behaviour before cliproxy_plugin_init.
func hostCall(method string, _ []byte) ([]byte, error) {
	return nil, fmt.Errorf("host API unavailable")
}

// streamEmit / streamEmitError / streamClose forward chunks to the host-owned
// stream. Without a host every call fails, which is what the callers already
// treat as "downstream is gone".
func streamEmit(streamID string, payload []byte) error {
	if streamID == "" {
		return fmt.Errorf("no stream id")
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID, "payload": payload})
	_, err := hostCall(pluginabi.MethodHostStreamEmit, body)
	return err
}

func streamEmitError(streamID, message string) {
	if streamID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID, "error": message})
	_, _ = hostCall(pluginabi.MethodHostStreamEmit, body)
}

func streamClose(streamID string) {
	if streamID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"stream_id": streamID})
	_, _ = hostCall(pluginabi.MethodHostStreamClose, body)
}

// envelope helpers duplicated from main.go (cgo-only under CGO_ENABLED=1).

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	return raw
}

// main mirrors the cgo entry point so this pure-Go seam builds as a package main
// under CGO_ENABLED=0 (the cgo main.go is excluded there). Never ships: the
// release build is -buildmode=c-shared with CGO_ENABLED=1, where this file is excluded.
func main() {}
