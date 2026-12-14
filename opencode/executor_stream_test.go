// executor_stream_test.go pins the streaming teardown order.
//
// The client treats the terminal frame as the end of the response and closes
// its side immediately, which cancels the host's request context. If the
// plugin still has slow work to do between the last frame and the downstream
// close, that cancel lands first and the host records the request as failed
// with HTTP 499 -- even though the client already received a complete
// answer and logged a successful completion.
//
// Persisting the usage snapshot is exactly that slow work: it marshals every
// recent event and rewrites the file, which takes tens of milliseconds.
// Production impact was a systematic false failure on the opencode provider.
// The fix closes the downstream stream first and records usage afterwards.
package main

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

// TestStreamClosesDownstreamBeforeCommittingUsage pins the teardown order.
//
// The observable contract: when the downstream close reaches the host, the
// usage event for this request must not have been recorded yet. The host
// records the request as failed when its context is already canceled at that
// point, so the usage write must not sit between the last frame and the
// close.
func TestStreamClosesDownstreamBeforeCommittingUsage(t *testing.T) {
	resetUsageForTest()

	previous := hostCallHook
	t.Cleanup(func() { hostCallHook = previous })

	// The host hands the plugin raw bytes inside a JSON envelope, so a []byte
	// field arrives base64-encoded. The mock has to follow that wire format
	// or the plugin decodes garbage instead of the upstream frame.
	upstreamFrame := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"opencode\":{\"billing_source\":\"go\",\"allowance\":0.25,\"tokens\":{\"input\":7,\"output\":3}}}}\n\n"

	var eventsAtClose int
	readSeen := 0
	hostCallHook = func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostHTTPStreamRead:
			readSeen++
			if readSeen == 1 {
				// The upstream reports allowance inside usage.opencode; without
				// it there is nothing to commit and the order is unobservable.
				encoded := base64.StdEncoding.EncodeToString([]byte(upstreamFrame))
				return json.RawMessage(`{"payload":"` + encoded + `"}`), nil
			}
			return json.RawMessage(`{"done":true}`), nil
		case pluginabi.MethodHostStreamEmit:
			return json.RawMessage(`{}`), nil
		case pluginabi.MethodHostStreamClose:
			usageMu.RLock()
			eventsAtClose = len(usageEvents)
			usageMu.RUnlock()
			req, ok := payload.(rpcStreamCloseRequest)
			if !ok {
				t.Fatalf("unexpected close payload type %T", payload)
			}
			if req.Error != "" {
				t.Errorf("downstream close reported an error %q on a clean stream", req.Error)
			}
			return json.RawMessage(`{}`), nil
		case pluginabi.MethodHostHTTPStreamClose:
			return json.RawMessage(`{}`), nil
		case pluginabi.MethodHostLog:
			return json.RawMessage(`{}`), nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	}

	requestBody := []byte(`{"model":"deepseek-v4.1-flash","stream":true}`)
	prepared := preparedUpstreamCall{
		baseModel:       "deepseek-v4.1-flash",
		clientFormat:    sdktranslator.FormatOpenAIResponse,
		wireFormat:      sdktranslator.FormatOpenAI,
		originalRequest: requestBody,
		translatedReq:   requestBody,
	}
	forwardUpstreamStream("opencode-provider-me@example.com.json", prepared, "up-1", "down-1")

	if eventsAtClose != 0 {
		t.Fatalf("usage was committed before the downstream close: %d event(s) already recorded", eventsAtClose)
	}

	usageMu.RLock()
	total := len(usageEvents)
	usageMu.RUnlock()
	if total != 1 {
		t.Fatalf("usage event count = %d, want 1 recorded after the stream ended", total)
	}
}
