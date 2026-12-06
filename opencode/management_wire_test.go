package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// TestDecodeManagementRequestHostWireFormat locks the payload shape the host
// actually sends on management.handle.
//
// The previous hand-rolled request type used `Headers map[string]string` and
// `Query string`. The host sends multi-valued headers (JSON arrays) and a query
// object, so decoding failed with
//
//	json: cannot unmarshal array into Go struct field
//	managementRequest.headers of type string
//
// and the host reported it as an opaque 502. This test pins the real shape.
func TestDecodeManagementRequestHostWireFormat(t *testing.T) {
	payload := `{
		"method": "GET",
		"path": "/v0/management/plugins/opencode-provider/panel",
		"query": {"auth_index": ["abc"], "limit": ["10"]},
		"headers": {
			"Accept": ["text/html"],
			"X-Management-Base-Path": ["/v0/management"]
		},
		"body": null
	}`

	req, err := decodeManagementRequest([]byte(payload))
	if err != nil {
		t.Fatalf("decode failed on host wire format: %v", err)
	}
	if req.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", req.Method)
	}
	if got := req.Query.Get("auth_index"); got != "abc" {
		t.Errorf("auth_index = %q, want abc", got)
	}
	if got := req.Headers.Get("X-Management-Base-Path"); got != "/v0/management" {
		t.Errorf("base path header = %q, want /v0/management", got)
	}
	if got := queryAuthIndex(req); got != "abc" {
		t.Errorf("queryAuthIndex = %q, want abc", got)
	}
	if got := managementBasePathFrom(req); got != "/v0/management" {
		t.Errorf("managementBasePathFrom = %q, want /v0/management", got)
	}
}

// TestManagementResponseWireEnvelope guards the response direction end to end:
// the RPC envelope must carry the management response as a nested JSON object
// with array-valued headers, not as a base64 string and not as PascalCase keys.
func TestManagementResponseWireEnvelope(t *testing.T) {
	resp := mgmtJSONResponse(http.StatusOK, map[string]string{"status": "ok"})
	if ct := resp.Headers.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content type = %q", ct)
	}

	raw, err := okEnvelope(resp)
	if err != nil {
		t.Fatalf("encode envelope: %v", err)
	}
	var decoded struct {
		OK     bool `json:"ok"`
		Result struct {
			StatusCode int                 `json:"status_code"`
			Headers    map[string][]string `json:"headers"`
			Body       []byte              `json:"body"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("result is not a JSON object (base64 payload?): %v", err)
	}
	if !decoded.OK {
		t.Error("ok should be true")
	}
	if decoded.Result.StatusCode != http.StatusOK {
		t.Errorf("status_code = %d, want 200", decoded.Result.StatusCode)
	}
	if len(decoded.Result.Headers["Content-Type"]) != 1 {
		t.Errorf("Content-Type = %v, want single-element slice", decoded.Result.Headers["Content-Type"])
	}
	if len(decoded.Result.Body) == 0 {
		t.Error("body should not be empty")
	}
}

// TestOKEnvelopeKeepsPayloadInline is the regression lock for the plugin store
// once returning "MS4wLjM=" (base64 of "1.0.3") instead of "1.0.3".
func TestOKEnvelopeKeepsPayloadInline(t *testing.T) {
	raw, err := okEnvelope(map[string]string{"version": "1.0.3"})
	if err != nil {
		t.Fatalf("encode envelope: %v", err)
	}
	var decoded struct {
		Result struct {
			Version string `json:"version"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("result is not an inline object: %v", err)
	}
	if decoded.Result.Version != "1.0.3" {
		t.Fatalf("result.version = %q, want 1.0.3", decoded.Result.Version)
	}
}

// TestManagementRequestZeroValue keeps decode tolerant of an absent payload,
// which the host sends for registration-time probes.
func TestDecodeManagementRequestEmpty(t *testing.T) {
	req, err := decodeManagementRequest(nil)
	if err != nil {
		t.Fatalf("empty payload should decode without error: %v", err)
	}
	if req.Path != "" || req.Headers != nil {
		t.Errorf("zero value expected, got %+v", req)
	}
}

// TestManagementTypesComeFromSDK is a compile-time assertion that the aliases
// still point at the SDK types, so a future "cleanup" cannot reintroduce a
// locally invented wire format.
func TestManagementTypesComeFromSDK(t *testing.T) {
	var _ pluginapi.ManagementRequest = managementRequest{}
	var _ pluginapi.ManagementResponse = managementResponse{}
}

// TestQuotaRouteAcceptsMissingAuthIndex covers the panel's first paint, which
// asks for the aggregate quota before any account is selected. A 400 here left
// the dashboard empty even though buildQuotaView already knows how to aggregate.
//
// Note the path: the host owns /plugins/:id/quota (GetPluginQuota) and 400s on a
// missing auth_index before plugin routes run -- verified in production against
// workbuddy-provider, qoderwork-provider and glm-provider alike. Only
// /quota/overview actually reaches this plugin.
func TestQuotaRouteAcceptsMissingAuthIndex(t *testing.T) {
	setManagementBasePath("/v0/management")
	for _, path := range []string{
		"/v0/management/plugins/" + providerID + "/quota/overview",
		"/v0/management/plugins/" + providerID + "/usage",
		"/v0/management/plugins/" + providerID + "/accounts",
	} {
		payload, err := json.Marshal(map[string]any{
			"method":  "GET",
			"path":    path,
			"query":   map[string][]string{},
			"headers": map[string][]string{"X-Management-Base-Path": {"/v0/management"}},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		raw, err := handleManagement(payload)
		if err != nil {
			t.Fatalf("%s: handleManagement error: %v", path, err)
		}
		var env struct {
			OK     bool `json:"ok"`
			Result struct {
				StatusCode int `json:"status_code"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s: envelope decode: %v", path, err)
		}
		if !env.OK || env.Result.StatusCode != http.StatusOK {
			t.Errorf("%s: ok=%v status=%d, want ok=true status=200", path, env.OK, env.Result.StatusCode)
		}
	}
}
