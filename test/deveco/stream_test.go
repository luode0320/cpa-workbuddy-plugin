package main

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// SSE 分帧与终止契约（2026-12-13）。
//
// 判据：上游网关在发完终止信号后不会主动关连接（Keep-Alive 复用）。
// 扫描器读到终止帧必须立即 break，否则会死等在闲置连接上，
// 表现为“模型早已输出完毕，客户端一直转圈”。

// blockingReader 在第一次读到内容后永久阻塞，模拟 Keep-Alive 闲置连接。
type blockingReader struct {
	payload []byte
	off     int
	blocked bool
}

// Read 实现 io.Reader：读完 payload 后返回阻塞，模拟上游不关连接。
func (r *blockingReader) Read(p []byte) (int, error) {
	if r.off < len(r.payload) {
		n := copy(p, r.payload[r.off:])
		r.off += n
		return n, nil
	}
	if !r.blocked {
		r.blocked = true
		return 0, nil
	}
	select {}
}

// TestScanStreamFramesStopsAtDone 验证读到 [DONE] 立即停止扫描。
// 若实现用 continue 而不是 break，本用例会挂死并触发测试超时。
func TestScanStreamFramesStopsAtDone(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{"content":"b"}}]}` + "\n\n" +
		"data: [DONE]\n\n"
	reader := &blockingReader{payload: []byte(payload)}
	done := make(chan []string, 1)
	go func() {
		done <- scanStreamFrames(reader)
	}()
	select {
	case frames := <-done:
		if len(frames) != 2 {
			t.Fatalf("frames = %d, want 2", len(frames))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scanStreamFrames did not stop at [DONE] (Keep-Alive hang)")
	}
}

// TestScanStreamFramesStopsAtDoneEvent 验证 event: done 也终止扫描。
// 官方客户端两种终止形态都出现过，只认其中一种会漏。
func TestScanStreamFramesStopsAtDoneEvent(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" +
		"event: done\n\n"
	reader := &blockingReader{payload: []byte(payload)}
	done := make(chan []string, 1)
	go func() {
		done <- scanStreamFrames(reader)
	}()
	select {
	case frames := <-done:
		if len(frames) != 1 {
			t.Fatalf("frames = %d, want 1", len(frames))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scanStreamFrames did not stop at event: done")
	}
}

// TestScanStreamFramesSkipsEmptyDelta 验证空值 delta 字段被清理。
// 严格 OpenAI 客户端会拒绝空 content 字段。
func TestScanStreamFramesSkipsEmptyDelta(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"","role":"assistant"}}],"usage":null}` + "\n\n"
	frames := scanStreamFrames(strings.NewReader(payload))
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	if strings.Contains(frames[0], "null") {
		t.Errorf("frame must not carry null fields: %s", frames[0])
	}
}

// TestScanStreamFramesEmitsErrorFrame 验证业务错误帧被包成错误帧输出。
func TestScanStreamFramesEmitsErrorFrame(t *testing.T) {
	payload := "data: " + `{"code":403,"message":"quota exceeded"}` + "\n\n"
	frames := scanStreamFrames(strings.NewReader(payload))
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	if !strings.Contains(frames[0], "error") {
		t.Errorf("frame must carry an error object: %s", frames[0])
	}
}

// TestStripDataPrefix 验证 SSE 前缀剥离。
func TestStripDataPrefix(t *testing.T) {
	cases := map[string]string{
		"data: abc":      "abc",
		"data:data: abc": "abc",
		"abc":            "abc",
		"  data: abc  ":  "abc",
	}
	for in, want := range cases {
		if got := stripDataPrefix(in); got != want {
			t.Errorf("stripDataPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCleanChunkJSONKeepsContent 验证正常正文不被清理掉。
func TestCleanChunkJSONKeepsContent(t *testing.T) {
	in := `{"choices":[{"delta":{"content":"hi"}}]}`
	out := cleanChunkJSON(in)
	if !strings.Contains(out, "hi") {
		t.Errorf("cleanChunkJSON dropped content: %s", out)
	}
}

// TestCleanChunkJSONNonJSONPassthrough 验证非 JSON 帧原样返回。
func TestCleanChunkJSONNonJSONPassthrough(t *testing.T) {
	if got := cleanChunkJSON("plain text"); got != "plain text" {
		t.Errorf("cleanChunkJSON = %q, want passthrough", got)
	}
}

// TestModelFromStreamBody 验证从请求体取模型 id。
// 取不到时必须返回空串，不能返回 "null" 之类的字面量。
func TestModelFromStreamBody(t *testing.T) {
	if got := modelFromStreamBody([]byte(`{"model":"GLM-5.3"}`)); got != "GLM-5.3" {
		t.Errorf("model = %q, want GLM-5.3", got)
	}
	if got := modelFromStreamBody([]byte("bad json")); got != "" {
		t.Errorf("model = %q, want empty", got)
	}
	if got := modelFromStreamBody([]byte(`{"model":"  "}`)); got != "" {
		t.Errorf("model = %q, want empty", got)
	}
}

// TestErrorFrameShape 验证错误帧是合法的 SSE 帧。
func TestErrorFrameShape(t *testing.T) {
	frame := errorFrame(errors.New("boom"))
	if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") {
		t.Errorf("frame shape wrong: %q", frame)
	}
	if !strings.Contains(frame, "boom") {
		t.Errorf("frame must carry the message: %q", frame)
	}
}

// TestReadLimitedTruncates 验证大正文被截断。
// 1 MiB 上限防止上游异常响应把内存打满。
func TestReadLimitedTruncates(t *testing.T) {
	big := strings.NewReader(strings.Repeat("a", 2*1024*1024))
	got, err := readLimited(big)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("readLimited: %v", err)
	}
	if len(got) > 1024*1024 {
		t.Errorf("read %d bytes, want <= 1 MiB", len(got))
	}
}
