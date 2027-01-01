package main

import (
	"strings"
	"testing"
)

func TestPumpTraeStreamAttemptDisablePseudoGatePassesShortDone(t *testing.T) {
	sse := "event: output\ndata: {\"response\":\"OK, done.\"}\n\nevent: done\ndata: {}\n\n"
	emitted := 0
	result := pumpTraeStreamAttempt(strings.NewReader(sse), traeStreamPumpContext{
		Model:             "deepseek-v4.1-flash",
		StatusCode:        200,
		InputChars:        30000,
		DisablePseudoGate: true,
	}, "req-no-retry", func(payload []byte) error {
		emitted++
		return nil
	})
	if result.Err != nil {
		t.Fatalf("unexpected err: %v", result.Err)
	}
	if result.Pseudo {
		t.Fatalf("expected Pseudo=false when DisablePseudoGate=true")
	}
	if !result.Emitted || emitted == 0 {
		t.Fatalf("expected immediate emit, got emitted=%v count=%d", result.Emitted, emitted)
	}
	if !result.GateOpenedAt.IsZero() {
		t.Fatalf("expected zero GateOpenedAt when gate disabled, got %v", result.GateOpenedAt)
	}
}

func TestPumpTraeStreamAttemptPseudoGateStillActiveWhenRetryAllowed(t *testing.T) {
	sse := "event: output\ndata: {\"response\":\"OK, done.\"}\n\nevent: done\ndata: {}\n\n"
	emitted := 0
	result := pumpTraeStreamAttempt(strings.NewReader(sse), traeStreamPumpContext{
		Model:      "deepseek-v4.1-flash",
		StatusCode: 200,
		InputChars: 30000,
	}, "req-with-retry", func(payload []byte) error {
		emitted++
		return nil
	})
	if !result.Pseudo {
		t.Fatalf("expected Pseudo=true when DisablePseudoGate=false")
	}
	if result.Emitted || emitted != 0 {
		t.Fatalf("expected buffered suppression, got emitted=%v count=%d", result.Emitted, emitted)
	}
}
