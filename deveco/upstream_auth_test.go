package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestExchangeTempTokenRejectsEmptyBody 验证票据被拒（200 空体）时报可定位原因。
func TestExchangeTempTokenRejectsEmptyBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	defer resetConfigForTest()

	_, err := newClient(cfg).exchangeTempToken(context.Background(), "some-temp-token")
	if err == nil {
		t.Fatal("exchangeTempToken must fail on empty body")
	}
	msg := err.Error()
	if !strings.Contains(msg, "empty body") || !strings.Contains(msg, "中国站") {
		t.Errorf("error must explain empty body and station mismatch, got %q", msg)
	}
}

// TestExchangeTempTokenRejectsNonJWTPayload 验证非 JWT 正文保留原有判据并带上长度。
func TestExchangeTempTokenRejectsNonJWTPayload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("not-a-jwt"))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	setConfigForTest(cfg)
	defer resetConfigForTest()

	_, err := newClient(cfg).exchangeTempToken(context.Background(), "some-temp-token")
	if err == nil {
		t.Fatal("exchangeTempToken must fail on non-jwt body")
	}
	msg := err.Error()
	if !strings.Contains(msg, "non-jwt payload") || !strings.Contains(msg, "len=9") {
		t.Errorf("error must keep non-jwt reason and include length, got %q", msg)
	}
}
