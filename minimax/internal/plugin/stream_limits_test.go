package plugin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
)

const (
	limitChunk  = `data: {"id":"c1","object":"chat.completion.chunk","model":"chat-model","choices":[{"index":0,"delta":{"content":"x"}}]}` + "\n\n"
	limitFinish = `data: {"id":"c1","object":"chat.completion.chunk","model":"chat-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
)

// tickingUpstream serves one content chunk every interval. After chunks
// reads it finishes the stream; chunks < 0 streams until closed.
func tickingUpstream(interval time.Duration, chunks int) func(string, []byte) ([]byte, error) {
	var reads atomic.Int64
	var closed atomic.Bool
	return wrapWithCatalog(testCatalogJSON, func(method string, _ []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPDoStream:
			return hostOK(hostStreamStartResp{StatusCode: http.StatusOK, StreamID: "up-tick"}), nil
		case pluginabi.MethodHostHTTPStreamRead:
			if closed.Load() {
				return hostOK(hostStreamReadResp{Done: true}), nil
			}
			time.Sleep(interval)
			if n := reads.Add(1); chunks >= 0 && n > int64(chunks) {
				return hostOK(hostStreamReadResp{Payload: []byte(limitFinish), Done: true}), nil
			}
			return hostOK(hostStreamReadResp{Payload: []byte(limitChunk)}), nil
		case pluginabi.MethodHostHTTPStreamClose:
			closed.Store(true)
			return hostOK(map[string]any{}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	})
}

// runLimitedStream registers with extraYAML, runs one stream to completion,
// and returns the initial envelope and the downstream close payload.
func runLimitedStream(t *testing.T, extraYAML string, responder func(string, []byte) ([]byte, error)) (pluginabi.Envelope, string) {
	t.Helper()
	f := &fakeCaller{}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	f.responder = responder
	if _, err := m.HandleCall("plugin.register", lifecycleRequestBody(testValidYAML+extraYAML)); err != nil {
		t.Fatalf("register: %v", err)
	}
	resp, err := m.HandleCall("executor.execute_stream",
		execStreamReqBody("minimax/chat-model", "openai", []byte(ccRequestBody), "down-limit"))
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	env := decodeEnv(t, resp)
	m.bridge.WaitForInFlight(5 * time.Second)
	downCloses := f.callsOf(pluginabi.MethodHostStreamClose)
	if !env.OK {
		if len(downCloses) != 0 {
			t.Fatalf("failed open must not close a downstream stream: %v", downCloses)
		}
		return env, ""
	}
	if len(downCloses) != 1 {
		t.Fatalf("downstream closes = %d, want 1", len(downCloses))
	}
	return env, string(downCloses[0].payload)
}

func TestExecuteStreamActiveStreamOutlivesRequestTimeout(t *testing.T) {
	// The stream lasts several times request-timeout but never goes quiet
	// for stream-idle-timeout, so it must complete normally.
	_, closePayload := runLimitedStream(t,
		"request-timeout: 30ms\nstream-idle-timeout: 1s\nmax-stream-duration: 10s\n",
		tickingUpstream(10*time.Millisecond, 15))
	if strings.Contains(closePayload, `"error"`) {
		t.Fatalf("active stream closed with error: %s", closePayload)
	}
}

func TestExecuteStreamIdleTimeoutRestartsOnEachChunk(t *testing.T) {
	// Chunks arrive every 20ms against a 60ms idle limit for ~200ms total.
	_, closePayload := runLimitedStream(t,
		"stream-idle-timeout: 60ms\n",
		tickingUpstream(20*time.Millisecond, 10))
	if strings.Contains(closePayload, `"error"`) {
		t.Fatalf("stream with regular chunks closed with error: %s", closePayload)
	}
}

func TestExecuteStreamMaxDurationEndsActiveStream(t *testing.T) {
	start := time.Now()
	_, closePayload := runLimitedStream(t,
		"stream-idle-timeout: 1s\nmax-stream-duration: 80ms\n",
		tickingUpstream(10*time.Millisecond, -1))
	if !strings.Contains(closePayload, "stream exceeded max-stream-duration") {
		t.Fatalf("close payload = %s, want max-stream-duration error", closePayload)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("max-stream-duration enforced after %v", elapsed)
	}
}

func TestExecuteStreamOpenTimeout(t *testing.T) {
	responder := wrapWithCatalog(testCatalogJSON, func(method string, _ []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPDoStream:
			time.Sleep(150 * time.Millisecond)
			return hostOK(hostStreamStartResp{StatusCode: http.StatusOK, StreamID: "up-slow"}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	})
	env, _ := runLimitedStream(t, "request-timeout: 30ms\nstream-idle-timeout: 10s\n", responder)
	if env.OK || env.Error == nil {
		t.Fatalf("want error envelope, got %+v", env)
	}
	if env.Error.Code != string(errclass.ClassNetwork) || !env.Error.Retryable ||
		!strings.Contains(env.Error.Message, "stream did not open within request-timeout") {
		t.Fatalf("envelope error = %+v", env.Error)
	}
}

func TestExecuteStreamErrorBodyReadUnderOpeningLimits(t *testing.T) {
	// HTTP errors and 200 JSON errors are both still opening. A stalled body
	// read must report the limit, even if the status alone is non-retryable.
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		for _, tc := range []struct {
			name string
			yaml string
			want error
		}{
			{"request-timeout", "request-timeout: 30ms\nmax-stream-duration: 10s\n", errStreamOpenTimeout},
			{"max-stream-duration", "request-timeout: 10s\nmax-stream-duration: 30ms\n", errMaxStreamDuration},
		} {
			t.Run(http.StatusText(status)+"/"+tc.name, func(t *testing.T) {
				var once sync.Once
				unblocked := make(chan struct{})
				responder := wrapWithCatalog(testCatalogJSON, func(method string, _ []byte) ([]byte, error) {
					switch method {
					case pluginabi.MethodHostHTTPDoStream:
						return hostOK(hostStreamStartResp{
							StatusCode: status,
							Headers:    http.Header{"Content-Type": []string{"application/json"}},
							StreamID:   "up-error-stall",
						}), nil
					case pluginabi.MethodHostHTTPStreamRead:
						<-unblocked
						return hostOK(hostStreamReadResp{Done: true}), nil
					case pluginabi.MethodHostHTTPStreamClose:
						once.Do(func() { close(unblocked) })
						return hostOK(map[string]any{}), nil
					default:
						return hostOK(map[string]any{}), nil
					}
				})
				start := time.Now()
				env, _ := runLimitedStream(t, tc.yaml+"stream-idle-timeout: 10s\n", responder)
				if env.OK || env.Error == nil {
					t.Fatalf("want error envelope, got %+v", env)
				}
				if env.Error.Code != string(errclass.ClassNetwork) || !env.Error.Retryable ||
					!strings.Contains(env.Error.Message, tc.want.Error()) {
					t.Fatalf("envelope error = %+v, want retryable %v", env.Error, tc.want)
				}
				if elapsed := time.Since(start); elapsed > 2*time.Second {
					t.Fatalf("stalled error body read took %v", elapsed)
				}
			})
		}
	}
}

func TestStreamStopMessage(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{errStreamOpenTimeout, "stream did not open within request-timeout"},
		{errStreamIdleTimeout, "stream exceeded stream-idle-timeout"},
		{errMaxStreamDuration, "stream exceeded max-stream-duration"},
		{nil, "stream canceled"},
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(tc.cause)
		if got := streamStopMessage(ctx); got != tc.want {
			t.Errorf("cause %v: message = %q, want %q", tc.cause, got, tc.want)
		}
	}
}

func newTestLimits(idle time.Duration) (*streamLimits, context.Context) {
	ctx, cancel := context.WithCancelCause(context.Background())
	return startStreamLimits(cancel, config.Config{
		RequestTimeout:    time.Hour,
		StreamIdleTimeout: idle,
		MaxStreamDuration: time.Hour,
	}), ctx
}

func TestStreamLimitsLateOpenTimerIgnoredAfterOpen(t *testing.T) {
	l, ctx := newTestLimits(time.Hour)
	defer l.stop()
	if err := l.opened(ctx); err != nil {
		t.Fatal(err)
	}
	l.openExpired() // a callback already running when the stream opened
	if err := context.Cause(ctx); err != nil {
		t.Fatalf("open timer canceled an opened stream: %v", err)
	}
}

func TestStreamLimitsRejectsCanceledOpening(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expire func(*streamLimits)
		want   error
	}{
		{"request-timeout", (*streamLimits).openExpired, errStreamOpenTimeout},
		{"max-stream-duration", (*streamLimits).maxDurationExpired, errMaxStreamDuration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, ctx := newTestLimits(time.Hour)
			defer l.stop()
			// The host returned success, but a limit fired before the executor
			// could accept that result. This must remain an opening failure.
			tc.expire(l)
			if err := l.opened(ctx); !errors.Is(err, tc.want) {
				t.Fatalf("opening error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestStreamLimitsLateMaxDurationTimerIgnoredAfterStop(t *testing.T) {
	l, ctx := newTestLimits(time.Hour)
	l.stop()
	l.maxDurationExpired() // a callback already running when the stream stopped
	if err := context.Cause(ctx); err != nil {
		t.Fatalf("max-duration timer canceled a stopped stream: %v", err)
	}
}

func TestStreamLimitsIdleExcludesDownstreamDelivery(t *testing.T) {
	l, ctx := newTestLimits(30 * time.Millisecond)
	defer l.stop()
	if err := l.opened(ctx); err != nil {
		t.Fatal(err)
	}
	l.readStarted()
	l.readDone(true)
	time.Sleep(80 * time.Millisecond) // delivering the chunk downstream
	if err := context.Cause(ctx); err != nil {
		t.Fatalf("idle limit fired while no read was waiting: %v", err)
	}
	l.readStarted() // the chunk restarts the limit for this wait
	l.idleExpired() // a stale callback must not cancel a fresh wait
	if err := context.Cause(ctx); err != nil {
		t.Fatalf("stale idle callback canceled a fresh wait: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if err := context.Cause(ctx); !errors.Is(err, errStreamIdleTimeout) {
		t.Fatalf("cause = %v, want idle timeout", err)
	}
}

func TestStreamLimitsEmptyReadKeepsIdleDeadline(t *testing.T) {
	l, ctx := newTestLimits(60 * time.Millisecond)
	defer l.stop()
	if err := l.opened(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for context.Cause(ctx) == nil && time.Now().Before(deadline) {
		l.readStarted()
		time.Sleep(10 * time.Millisecond)
		l.readDone(false) // reads without data are not activity
	}
	if err := context.Cause(ctx); !errors.Is(err, errStreamIdleTimeout) {
		t.Fatalf("cause = %v, want idle timeout", err)
	}
}

func TestExecuteStreamSlowDownstreamIsNotUpstreamIdle(t *testing.T) {
	// Each emit takes longer than stream-idle-timeout while the upstream
	// always has the next chunk ready.
	upstream := tickingUpstream(0, 4)
	responder := func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostStreamEmit {
			time.Sleep(60 * time.Millisecond)
		}
		return upstream(method, payload)
	}
	_, closePayload := runLimitedStream(t, "stream-idle-timeout: 30ms\n", responder)
	if strings.Contains(closePayload, `"error"`) {
		t.Fatalf("slow downstream closed the stream with error: %s", closePayload)
	}
}
