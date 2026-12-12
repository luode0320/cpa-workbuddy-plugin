package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deepseekWorkModelKey 是 deepseek-v4-flash 的上游模型主键。
const deepseekWorkModelKey = "person-deepseek-v4-1-flash-261017"

// textPingStream 是一段文本模型的正常回复：有正文、无会话 ACK。
const textPingStream = "event: STREAM_MSG_NOTIFY\ndata: " +
	`{"content":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"17 乘以 23 等于 391"}}}]}}` +
	"\n\n" + "event: SSE_REPLY_END\ndata: {}\n\n"

// TestRunActiveTestTextModel 校验文本模型用文本提示词、按输出判定、文案不含视频词。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 03:50:00；改动原因：新增，覆盖推理模型测试误用视频文案的回归。
func TestRunActiveTestTextModel(t *testing.T) {
	var captured []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Errorf("读取请求体失败：%v", errRead)
			return
		}
		captured = data
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textPingStream))
	}))
	defer srv.Close()
	defer swapCompletionEndpoint(srv.URL)()

	res := runActiveTest(completionTestAccount(), modelIDPrefix+"deepseek-v4-flash")
	if res["ok"] != true {
		t.Fatalf("文本模型有输出应判成功，实际 %+v", res)
	}
	message, _ := res["message"].(string)
	for _, word := range []string{"视频", "出片", "两段式", "续接点"} {
		if strings.Contains(message, word) {
			t.Errorf("文本模型文案不应含 %q，实际 %q", word, message)
		}
	}
	body := string(captured)
	if strings.Contains(body, "生成一段") || strings.Contains(body, "短视频") {
		t.Errorf("文本模型不应使用视频提示词，实际 %q", body)
	}
	if !strings.Contains(body, deepseekWorkModelKey) {
		t.Errorf("文本模型请求体应命中工作模式模型键 %q，实际 %q", deepseekWorkModelKey, body)
	}
}

// TestRunActiveTestTextModelAcceptsReasoningOnly 校验纯思考块也算文本模型输出。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 04:15:00；改动原因：新增，覆盖推理模型只回思考块的场景。
func TestRunActiveTestTextModelAcceptsReasoningOnly(t *testing.T) {
	stream := "event: STREAM_MSG_NOTIFY\ndata: " +
		`{"content":{"content_block":[{"block_type":10040,"content":{"text_block":{"text":"先推理一下"}}}]}}` +
		"\n\n" + "event: SSE_REPLY_END\ndata: {}\n\n"
	_, sa, cleanup := newCompletionTestServer(t, stream)
	defer cleanup()

	res := runActiveTest(sa, modelIDPrefix+"deepseek-v4-flash")
	if res["ok"] != true {
		t.Fatalf("纯思考块也应判文本模型成功，实际 %+v", res)
	}
}

// TestActiveTestSuccessMessageByKind 校验成功文案按能力分流。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 03:50:00；改动原因：新增，锁定视频与文本两条文案分支。
func TestActiveTestSuccessMessageByKind(t *testing.T) {
	textMsg := activeTestSuccessMessage(activeTestMessageParams{
		Model: modelIDPrefix + "deepseek-v4-flash", Kind: "text", Elapsed: 2 * time.Second,
	})
	for _, word := range []string{"视频", "出片", "两段式"} {
		if strings.Contains(textMsg, word) {
			t.Errorf("文本文案不应含 %q，实际 %q", word, textMsg)
		}
	}
	videoMsg := activeTestSuccessMessage(activeTestMessageParams{
		Model: modelIDPrefix + "video", Kind: "video", Elapsed: 2 * time.Second, IsVideo: true,
	})
	if !strings.Contains(videoMsg, "视频两段式") {
		t.Errorf("视频文案应保留两段式说明，实际 %q", videoMsg)
	}
}
