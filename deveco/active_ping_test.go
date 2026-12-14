package main

import (
	"strings"
	"testing"
	"time"
)

// 探活首包即停（2026-12-13）。
//
// 判据：面板“测试”按钮必须秒级返回，且 HTTP 200 不等于账号可用。
// 上游把配额耗尽、排队、模型无效等业务错误放在 SSE 帧里返回，
// 只看状态码会把死号误报成活跃成功。

// TestFirstStreamOutputReturnsFirstContent 验证首个有效输出帧立即返回。
func TestFirstStreamOutputReturnsFirstContent(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"pong"}}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{"content":"more"}}]}` + "\n\n" +
		"data: [DONE]\n\n"
	got, err := firstStreamOutput(strings.NewReader(payload))
	if err != nil {
		t.Fatalf("firstStreamOutput: %v", err)
	}
	if got != "pong" {
		t.Errorf("content = %q, want pong", got)
	}
}

// TestFirstStreamOutputAcceptsReasoning 验证思考片段也算有效输出。
// 思考型模型第一帧往往只有 reasoning_content，正文随后才到。
func TestFirstStreamOutputAcceptsReasoning(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"reasoning_content":"thinking"}}]}` + "\n\n"
	got, err := firstStreamOutput(strings.NewReader(payload))
	if err != nil {
		t.Fatalf("firstStreamOutput: %v", err)
	}
	if got != "thinking" {
		t.Errorf("content = %q, want thinking", got)
	}
}

// TestFirstStreamOutputRejectsBusinessError 验证 HTTP 200 下的业务错误被拒。
// 这是“假成功”的根因：账号配额耗尽时上游仍返回 200。
func TestFirstStreamOutputRejectsBusinessError(t *testing.T) {
	payload := "data: " + `{"code":403,"message":"quota exceeded"}` + "\n\n"
	if _, err := firstStreamOutput(strings.NewReader(payload)); err == nil {
		t.Fatal("want error for business error frame, got nil")
	}
}

// TestFirstStreamOutputRejectsErrorEvent 验证 event: error 被拒。
func TestFirstStreamOutputRejectsErrorEvent(t *testing.T) {
	payload := "event: error\ndata: " + `{"message":"boom"}` + "\n\n"
	if _, err := firstStreamOutput(strings.NewReader(payload)); err == nil {
		t.Fatal("want error for event: error, got nil")
	}
}

// TestFirstStreamOutputNoUsableFrame 验证无有效输出时报错而不是假成功。
func TestFirstStreamOutputNoUsableFrame(t *testing.T) {
	if _, err := firstStreamOutput(strings.NewReader("data: [DONE]\n\n")); err == nil {
		t.Fatal("want error for empty stream, got nil")
	}
}

// TestFirstStreamOutputStopsAtDone 验证读到终止帧即停止。
func TestFirstStreamOutputStopsAtDone(t *testing.T) {
	payload := "data: " + `{"choices":[{"delta":{"content":"ok"}}]}` + "\n\n" +
		"data: [DONE]\n\n" +
		"data: " + `{"choices":[{"delta":{"content":"late"}}]}` + "\n\n"
	got, err := firstStreamOutput(strings.NewReader(payload))
	if err != nil {
		t.Fatalf("firstStreamOutput: %v", err)
	}
	if got != "ok" {
		t.Errorf("content = %q, want ok", got)
	}
}

// TestStreamChunkContentEmpty 验证无内容帧返回空串。
func TestStreamChunkContentEmpty(t *testing.T) {
	if got := streamChunkContent(`{"choices":[]}`); got != "" {
		t.Errorf("content = %q, want empty", got)
	}
	if got := streamChunkContent("not json"); got != "" {
		t.Errorf("content = %q, want empty", got)
	}
	if got := streamChunkContent(`{"choices":[{"delta":{"content":"  "}}]}`); got != "" {
		t.Errorf("content = %q, want empty for blank content", got)
	}
}

// TestActivePingTimeoutIsBounded 验证探活超时是有限值。
// 无上限的探活会让面板按钮一直转圈。
func TestActivePingTimeoutIsBounded(t *testing.T) {
	if activePingTimeout <= 0 || activePingTimeout > 2*time.Minute {
		t.Errorf("activePingTimeout = %v, want (0, 2m]", activePingTimeout)
	}
}
