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

func TestReadProbeStreamCollectsContent(t *testing.T) {
	got, err := readProbeStream(strings.NewReader(okStream), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Content != "pong" {
		t.Fatalf("content = %q, want %q", got.Content, "pong")
	}
	if got.ChunkCount != 3 {
		t.Fatalf("chunk count = %d, want 3", got.ChunkCount)
	}
}

// Reasoning models stream reasoning_content first and keep content empty until
// the budget is spent on thinking, so a probe must still see them as alive.
func TestReadProbeStreamCollectsReasoning(t *testing.T) {
	stream := `data: {"choices":[{"delta":{"role":"assistant","content":"","reasoning_content":"The user"}}]}
data: {"choices":[{"delta":{"content":"","reasoning_content":" just said hi"},"finish_reason":null}]}
`
	got, err := readProbeStream(strings.NewReader(stream), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Content != "" {
		t.Fatalf("content should stay empty, got %q", got.Content)
	}
	if got.Reasoning != "The user just said hi" {
		t.Fatalf("reasoning = %q", got.Reasoning)
	}
	if got.ChunkCount != 2 {
		t.Fatalf("chunk count = %d, want 2", got.ChunkCount)
	}
}

func TestReadProbeStreamSurfacesUpstreamError(t *testing.T) {
	// A business rejection must not be reported as an empty but successful probe.
	stream := "data: {\"code\":40201,\"message\":\"insufficient credit\"}\n"
	got, err := readProbeStream(strings.NewReader(stream), probeMaxPreview)
	if err == nil {
		t.Fatal("upstream error frame was swallowed")
	}
	if got.ChunkCount != 0 {
		t.Fatalf("error frame must not count as a chunk, got %d", got.ChunkCount)
	}
}

func TestReadProbeStreamHonoursLengthCap(t *testing.T) {
	long := "data: {\"choices\":[{\"delta\":{\"content\":\"" + strings.Repeat("x", 300) + "\"}}]}\n"
	got, err := readProbeStream(strings.NewReader(long), 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got.Content) != 50 {
		t.Fatalf("content length = %d, want 50", len(got.Content))
	}
}

func TestReadProbeStreamToleratesJunkLines(t *testing.T) {
	// Event names, blank keep-alives and non-JSON noise must be skipped, not fatal.
	stream := ": keep-alive\n\nevent: message\ndata: not-json\ndata: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n"
	got, err := readProbeStream(strings.NewReader(stream), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Content != "ok" {
		t.Fatalf("content = %q, want ok", got.Content)
	}
}

func TestReadProbeStreamEmptyStreamReportsNoChunks(t *testing.T) {
	// The caller turns a zero-chunk stream into a failure; this test pins the
	// signal so the guard cannot regress.
	got, err := readProbeStream(strings.NewReader("data: [DONE]\n"), probeMaxPreview)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.ChunkCount != 0 {
		t.Fatalf("chunk count = %d, want 0", got.ChunkCount)
	}
}

func TestClampPreviewKeepsRuneBoundary(t *testing.T) {
	// Chinese text is 3 bytes per rune; a naive byte cut would emit invalid UTF-8.
	s := strings.Repeat("积", 10) // 30 bytes
	got := clampPreview(s, 5)
	if len(got) != 3 {
		t.Fatalf("clamped length = %d, want 3 (one full rune)", len(got))
	}
	if !strings.HasPrefix(s, got) {
		t.Fatalf("clamped value is not a prefix of the source: %q", got)
	}
}

func TestDeltaFieldHandlesUglyPayloads(t *testing.T) {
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
		if got := deltaField(c.in, "content"); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
