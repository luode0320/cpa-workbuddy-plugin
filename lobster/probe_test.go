package main

import (
	"strings"
	"testing"
)

const okStream = `data: {"choices":[{"delta":{"role":"assistant"}}]}
data: {"choices":[{"delta":{"content":"po"}}]}
data: {"choices":[{"delta":{"content":"ng"}}]}
data: [DONE]
`

func TestFirstContentPreviewCollectsDelta(t *testing.T) {
	got, err := firstContentPreview(strings.NewReader(okStream), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "pong" {
		t.Fatalf("preview = %q, want %q", got, "pong")
	}
}

func TestFirstContentPreviewSurfacesUpstreamError(t *testing.T) {
	// A business rejection must not be reported as an empty but successful probe.
	stream := "data: {\"code\":40201,\"message\":\"insufficient credit\"}\n"
	got, err := firstContentPreview(strings.NewReader(stream), probeMaxPreview)
	if err == nil {
		t.Fatal("upstream error frame was swallowed")
	}
	if got != "" {
		t.Fatalf("preview should stay empty, got %q", got)
	}
}

func TestFirstContentPreviewHonoursLengthCap(t *testing.T) {
	long := "data: {\"choices\":[{\"delta\":{\"content\":\"" + strings.Repeat("x", 300) + "\"}}]}\n"
	got, err := firstContentPreview(strings.NewReader(long), 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 50 {
		t.Fatalf("preview length = %d, want 50", len(got))
	}
}

func TestFirstContentPreviewToleratesJunkLines(t *testing.T) {
	// Event names, blank keep-alives and non-JSON noise must be skipped, not fatal.
	stream := ": keep-alive\n\nevent: message\ndata: not-json\ndata: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n"
	got, err := firstContentPreview(strings.NewReader(stream), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "ok" {
		t.Fatalf("preview = %q, want ok", got)
	}
}

func TestDeltaContentHandlesUglyPayloads(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want string
	}{
		{"no choices", map[string]any{}, ""},
		{"empty choices", map[string]any{"choices": []any{}}, ""},
		{"no delta", map[string]any{"choices": []any{map[string]any{"text": "x"}}}, ""},
		{"content not string", map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": 1}}}}, ""},
		{"normal", map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "hi"}}}}, "hi"},
	}
	for _, c := range cases {
		if got := deltaContent(c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
