package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

func TestQuotaErrorBecomesClassifiedFault(t *testing.T) {
	wrapped := wrapUpstreamError(&apiError{Code: 40201, Message: "免费额度已用完"})

	var fault *pluginFault
	if !errors.As(wrapped, &fault) {
		t.Fatalf("wrapUpstreamError did not return a *pluginFault: %T", wrapped)
	}
	if fault.status != 402 {
		t.Fatalf("status = %d, want 402", fault.status)
	}
	if fault.code != "credential_quota" {
		t.Fatalf("code = %q, want credential_quota", fault.code)
	}
	if got := fault.Error(); got != "insufficient_credit: upstream code=40201 msg=免费额度已用完" {
		t.Fatalf("message = %q", got)
	}
}

func TestQuotaFaultEnvelopeCarriesHTTPStatus(t *testing.T) {
	raw, ok := faultEnvelope(quotaFault(&apiError{Code: 40200, Message: "积分不足"}))
	if !ok {
		t.Fatal("faultEnvelope reported no fault")
	}
	var env pluginabi.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.OK {
		t.Fatal("envelope must be ok=false")
	}
	if env.Error == nil {
		t.Fatal("envelope carries no error")
	}
	if env.Error.HTTPStatus != 402 {
		t.Fatalf("http_status = %d, want 402", env.Error.HTTPStatus)
	}
	if env.Error.Code != "credential_quota" {
		t.Fatalf("code = %q", env.Error.Code)
	}
}

func TestUnclassifiedErrorKeepsLegacyEnvelope(t *testing.T) {
	if _, ok := faultEnvelope(fmt.Errorf("network down")); ok {
		t.Fatal("plain error must not be rendered as a classified fault")
	}
	if _, ok := faultEnvelope(nil); ok {
		t.Fatal("nil error must not be rendered as a classified fault")
	}
}

func TestModelDeniedIsNotQuota(t *testing.T) {
	err := &apiError{Code: 40301, Message: "模型不可见"}
	if isQuotaError(err) {
		t.Fatal("40301 must not be classified as quota")
	}
	wrapped := wrapUpstreamError(err)
	var fault *pluginFault
	if errors.As(wrapped, &fault) {
		t.Fatalf("40301 must not become a pluginFault, got %+v", fault)
	}
}
