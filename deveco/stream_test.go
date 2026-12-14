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

// 逐帧回调与首帧时机契约（2026-12-14）。
//
// 判据：生产实测 225 条成功请求的 ttft/latency 比值 100% >= 0.97
// （p50 = 0.9987），说明首帧被缓冲到上游流结束才发出。
// 修复后首帧必须在上游流仍打开时送达。

// lineReader 每次 Read 返回一整行 SSE 帧，之后阻塞直到 release。
//
// 它模拟上游「先吐一帧、再思考、再吐下一帧」的真实形态：
// 一个 SSE 帧在 TCP 上通常整段到达，不会逐字节交错。
// 第一行可读、后续行不可读，正是区分「读到即回调」
// 与「读完整个流才回调」的决定性条件：
// 旧实现在这里必然卡到超时。
type lineReader struct {
	lines    []string
	idx      int
	release  chan struct{}
	released bool
}

// Read 实现 io.Reader：逐行返回；第一行之后阻塞等 release。
func (r *lineReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.lines) {
		return 0, io.EOF
	}
	if r.idx > 0 && !r.released {
		select {
		case <-r.release:
			r.released = true
		case <-time.After(10 * time.Second):
			return 0, io.EOF
		}
	}
	line := r.lines[r.idx]
	r.idx++
	n := copy(p, []byte(line))
	return n, nil
}

// TestStreamFramesEmitsFirstFrameBeforeStreamEnds 验证首帧在上游流结束前就送达。
//
// 这是 TTFT 修复的核心回归用例：若实现仍在读完整个流后才回调，
// 它会一直等第二行（lineReader 在那里阻塞），
// 本用例会在首帧通道上超时失败。
func TestStreamFramesEmitsFirstFrameBeforeStreamEnds(t *testing.T) {
	reader := &lineReader{
		lines: []string{
			"data: " + `{"choices":[{"delta":{"content":"first"}}]}` + "\n\n",
			"data: " + `{"choices":[{"delta":{"content":"second"}}]}` + "\n\n",
			"data: [DONE]\n\n",
		},
		release: make(chan struct{}),
	}

	got := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = streamFrames(reader, func(frame string) bool {
			select {
			case got <- frame:
			default:
			}
			return true
		})
	}()

	select {
	case frame := <-got:
		if !strings.Contains(frame, "first") {
			t.Fatalf("first frame = %q, want content 'first'", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first frame was not emitted before the upstream stream ended")
	}

	// 释放剩余内容，让 goroutine 正常结束。
	close(reader.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("streamFrames did not finish after release")
	}
}

// TestStreamFramesStopsOnEmitFalse 验证回调返回 false 时停止读取。
// 下游断开后必须立刻停止读上游，不能继续占用连接。
func TestStreamFramesStopsOnEmitFalse(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{"content":"b"}}]}` + "\n\n"
	count := 0
	if err := streamFrames(strings.NewReader(payload), func(frame string) bool {
		count++
		return false
	}); err != nil {
		t.Fatalf("streamFrames returned %v, want nil (emit false is a normal stop)", err)
	}
	if count != 1 {
		t.Fatalf("emitted %d frames, want 1 (emit false must stop reading)", count)
	}
}

// TestScanStreamFramesStillCollectsAllFrames 验证同步收集路径行为不变。
// 该路径仍需收齐全部分片后返回，供宿主不持有流 id 时使用。
func TestScanStreamFramesStillCollectsAllFrames(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{"content":"b"}}]}` + "\n\n" +
		"data: [DONE]\n\n"
	frames := scanStreamFrames(strings.NewReader(payload))
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2", len(frames))
	}
}

// truncatingReader 先吐出若干正常帧，再返回 io.ErrUnexpectedEOF，
// 模拟上游连接被切断、只吐了一半就断开的形态。
type truncatingReader struct {
	payload []byte
	off     int
}

// Read 实现 io.Reader：吐完 payload 后报意外 EOF。
func (r *truncatingReader) Read(p []byte) (int, error) {
	if r.off >= len(r.payload) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, r.payload[r.off:])
	r.off += n
	return n, nil
}

// TestStreamFramesReportsTruncatedStream 验证上游流中途断开必须返回错误。
//
// 判据：生产实测华为网关会主动切断慢请求的连接
// （write tcp ... use of closed network connection，24 小时内多次）。
// 若这个错误被吞掉，这次请求会被记成成功：客户端拿到半截答案、
// 用量面板记成功、模型级冷却也不触发。
func TestStreamFramesReportsTruncatedStream(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"partial"}}]}` + "\n\n"
	reader := &truncatingReader{payload: []byte(payload)}
	emitted := 0
	err := streamFrames(reader, func(frame string) bool {
		emitted++
		return true
	})
	if err == nil {
		t.Fatal("streamFrames returned nil error for a truncated upstream stream")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error = %v, want io.ErrUnexpectedEOF", err)
	}
	if emitted != 1 {
		t.Fatalf("emitted %d frames, want 1 (partial output must still be forwarded)", emitted)
	}
}

// TestStreamFramesNormalCompletionReturnsNoError 验证正常结束不返回错误。
// 读到 [DONE] 属于正常终止，必须与「流被切断」区分开。
func TestStreamFramesNormalCompletionReturnsNoError(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" +
		"data: [DONE]\n\n"
	if err := streamFrames(strings.NewReader(payload), func(frame string) bool {
		return true
	}); err != nil {
		t.Fatalf("streamFrames returned %v, want nil for a normally terminated stream", err)
	}
}

// TestShouldFailEmptyStream 验证「上游零产出」判定的四种终止形态。
//
// 判据来源：宿主 readStreamBootstrap 只认「流关闭且零 payload」为 empty_stream，
// 与上游是否发过 [DONE] / event: done 无关；插件侧的记账必须与之对齐，
// 否则失败请求会被当成成功，把刚坏掉的账号记成健康。
//
// 判定只影响插件侧记账，不改变推给宿主的帧，因此这里只测判据本身。
func TestShouldFailEmptyStream(t *testing.T) {
	cases := []struct {
		name           string
		readErr        error
		emitted        int
		downstreamGone bool
		want           bool
	}{
		{
			name:    "零产出后正常关闭",
			readErr: nil,
			emitted: 0,
			want:    true,
		},
		{
			name:    "有输出后正常关闭",
			readErr: nil,
			emitted: 3,
			want:    false,
		},
		{
			name:           "下游客户端先断开",
			readErr:        nil,
			emitted:        0,
			downstreamGone: true,
			want:           false,
		},
		{
			name:    "读取中途出错",
			readErr: io.ErrUnexpectedEOF,
			emitted: 0,
			want:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldFailEmptyStream(tc.readErr, tc.emitted, tc.downstreamGone); got != tc.want {
				t.Fatalf("shouldFailEmptyStream(%v, %d, %v) = %v, want %v",
					tc.readErr, tc.emitted, tc.downstreamGone, got, tc.want)
			}
		})
	}
}

// TestClassifyFailureIgnoresEmptyStream 验证零产出错误不会被判成冷却类故障。
//
// 判据：生产实测 empty_stream 在 8 秒内命中 4 个不同凭据，呈现网关级故障；
// 而插件冷却是「账号 × 模型」粒度，把它判成瞬时或模型级会连带冻住健康账号。
// 因此 errUpstreamEmptyStream 的文案刻意不含任何冷却关键词，
// classifyFailure 必须返回 failureClassNone（recordExecutorOutcome 随之不做冷却）。
func TestClassifyFailureIgnoresEmptyStream(t *testing.T) {
	if got := classifyFailure(errUpstreamEmptyStream); got != failureClassNone {
		t.Fatalf("classifyFailure(errUpstreamEmptyStream) = %q, want %q", got, failureClassNone)
	}
}
