package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// quotaTextSample 是 2026-12-14 生产实测的额度耗尽提示原文。
const quotaTextSample = "近 7 天免费额度已用完，预计12月21日 21:56 恢复。开通订阅畅享更多额度。"

// quotaStream 构造一段「HTTP 200 正文即额度提示」的上游 SSE 响应。
// [参数] t: 测试上下文；body: 正文文本。
// [返回] SSE 响应体。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，构造额度提示流式夹具。
func quotaStream(t *testing.T, body string) string {
	t.Helper()
	enc, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		t.Fatalf("序列化正文失败：%v", errMarshal)
	}
	return strings.Join([]string{
		"event: SSE_ACK",
		`data: {"ack_client_meta":{"conversation_id":"conv-quota"}}`,
		"",
		"event: STREAM_MSG_NOTIFY",
		`data: {"content":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":` + string(enc) + `}}}]}}`,
		"",
		"event: SSE_REPLY_END",
		"data: {}",
		"",
	}, "\n")
}

// TestIsQuotaExhaustedText 校验额度耗尽提示的识别边界。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，锁定 HTTP 200 纯文本额度提示判定。
func TestIsQuotaExhaustedText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"生产实测文案", quotaTextSample, true},
		{"今日额度提示", "今日额度已用完，请明天再来。", true},
		{"超长回答含关键词不判提示", quotaTextSample + strings.Repeat("补充说明", 60), false},
		{"空串", "   ", false},
		{"正常短回答", "好的，我来读一下这个文件。", false},
		{"正常工具前说明", "已读取 /etc/hostname，主机名是 ser736666210288。", false},
	}
	for _, c := range cases {
		if got := isQuotaExhaustedText(c.text); got != c.want {
			t.Errorf("%s：isQuotaExhaustedText(%q) = %v，期望 %v", c.name, c.text, got, c.want)
		}
	}
}

// TestQuotaGuardReleasesNormalAnswer 校验正常首字立即放行，不增加首字延迟。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，正常回答零扣留回归。
func TestQuotaGuardReleasesNormalAnswer(t *testing.T) {
	guard := newQuotaGuard()
	if got := guard.push("好的"); got != "好的" {
		t.Errorf("正常首字应立即放行，实际 %q", got)
	}
	if got := guard.push("，马上"); got != "，马上" {
		t.Errorf("已退出扣留后应原样透传，实际 %q", got)
	}
}

// TestQuotaGuardHoldsQuotaUntilRelease 校验额度提示分片下发时全程扣留，直到显式释放。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，额度提示不得提前下发的回归。
func TestQuotaGuardHoldsQuotaUntilRelease(t *testing.T) {
	guard := newQuotaGuard()
	parts := []string{"近 7 天免费", "额度已用完，预计12月21日", " 21:56 恢复。开通订阅畅享更多额度。"}
	for _, part := range parts {
		if got := guard.push(part); got != "" {
			t.Errorf("额度提示应全程扣留，实际放行 %q", got)
		}
	}
	all := strings.Join(parts, "")
	if got := guard.release(); got != all {
		t.Errorf("释放应返回完整扣留文本，实际 %q", got)
	}
	if got := guard.release(); got != "" {
		t.Errorf("重复释放应返回空串，实际 %q", got)
	}
}

// TestQuotaGuardReleasesOnPrefixDeviation 校验开头偏离额度提示模板时立即放行。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，前缀偏离放行回归。
func TestQuotaGuardReleasesOnPrefixDeviation(t *testing.T) {
	guard := newQuotaGuard()
	if got := guard.push("近"); got != "" {
		t.Errorf("「近」仍可能是提示开头，应先扣住，实际 %q", got)
	}
	if got := guard.push("来怎么样"); got != "近来怎么样" {
		t.Errorf("前缀偏离后应整体放行，实际 %q", got)
	}
}

// TestQuotaGuardReleasesAfterMaxLen 校验扣留文本超出长度上限后整体放行。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，超长放行回归。
func TestQuotaGuardReleasesAfterMaxLen(t *testing.T) {
	guard := newQuotaGuard()
	text := "近 " + strings.Repeat("字", quotaTextMaxLen+10)
	if got := guard.push(text); got != text {
		t.Errorf("超长文本应整体放行，实际 %q", got)
	}
}

// TestRunWithFailoverRotatesOnQuotaText 校验额度提示被当作账号级失败换号重试。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，额度提示触发冷却与换号端到端回归。
func TestRunWithFailoverRotatesOnQuotaText(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetFailoverStates()
	t.Cleanup(resetFailoverStates)

	prevSleep := retrySleep
	retrySleep = func(time.Duration) {}
	t.Cleanup(func() { retrySleep = prevSleep })

	writeFailoverAccount(t, dir, "doubao-aaa", false)
	writeFailoverAccount(t, dir, "doubao-bbb", false)

	quotaPayload := quotaStream(t, quotaTextSample)
	okPayload := quotaStream(t, "换号后成功")
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if atomic.AddInt32(&hits, 1) == 1 {
			_, _ = w.Write([]byte(quotaPayload))
			return
		}
		_, _ = w.Write([]byte(okPayload))
	}))
	restore := swapCompletionEndpoint(srv.URL)
	t.Cleanup(func() {
		restore()
		srv.Close()
	})

	first := &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       "doubao-aaa",
		CookieHeader: validCookieHeader,
		BotID:        defaultBotID,
		DeviceID:     "7300000000000000001",
		WebID:        "7300000000000000002",
		WebTabID:     "00000000-0000-4000-8000-000000000001",
	}
	discarded := 0
	res, used, errRun := runWithFailover(failoverParams{
		Account:   first,
		Timeout:   5 * time.Second,
		Mode:      textMode(),
		Model:     "doubao/deepseek-v4-flash",
		Prompt:    "1+1=?",
		OnDiscard: func() { discarded++ },
	})
	if errRun != nil {
		t.Fatalf("额度提示后换号应成功：%v", errRun)
	}
	if res == nil || strings.Contains(res.Text, "额度已用完") || !strings.Contains(res.Text, "换号后成功") {
		t.Errorf("最终正文只能是换号后的回答，实际 %+v", res)
	}
	if used == nil || used.AuthID != "doubao-bbb" {
		t.Errorf("应回传换号后的账号 doubao-bbb，实际 %+v", used)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("应请求 2 次（额度提示 + 换号成功），实际 %d", got)
	}
	if discarded < 1 {
		t.Error("额度提示被丢弃时必须回调 OnDiscard")
	}
	if !isAccountCooldownActive("doubao-aaa") {
		t.Error("额度耗尽的账号应进入账号级冷却")
	}
	if isAccountCooldownActive("doubao-bbb") {
		t.Error("换号成功的账号不应被冷却")
	}
}

// TestRunWithFailoverQuotaExhaustedWithoutFallback 校验无健康账号时显式报 402 而非回正文。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，全灭时必须报错而非把提示当正文。
func TestRunWithFailoverQuotaExhaustedWithoutFallback(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetFailoverStates()
	t.Cleanup(resetFailoverStates)

	writeFailoverAccount(t, dir, "doubao-aaa", false)

	quotaPayload := quotaStream(t, quotaTextSample)
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(quotaPayload))
	}))
	restore := swapCompletionEndpoint(srv.URL)
	t.Cleanup(func() {
		restore()
		srv.Close()
	})

	first := &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       "doubao-aaa",
		CookieHeader: validCookieHeader,
		BotID:        defaultBotID,
		DeviceID:     "7300000000000000001",
		WebID:        "7300000000000000002",
		WebTabID:     "00000000-0000-4000-8000-000000000001",
	}
	discarded := 0
	res, used, errRun := runWithFailover(failoverParams{
		Account:   first,
		Timeout:   5 * time.Second,
		Mode:      textMode(),
		Model:     "doubao/deepseek-v4-flash",
		Prompt:    "1+1=?",
		OnDiscard: func() { discarded++ },
	})
	if errRun == nil {
		t.Fatal("额度耗尽且无其它账号时必须报错，不能把提示当正文返回")
	}
	if res != nil || used != nil {
		t.Errorf("失败时不应返回结果，实际 res=%+v used=%+v", res, used)
	}
	var up *upstreamError
	if !errors.As(errRun, &up) || up == nil {
		t.Fatalf("应返回 upstreamError，实际 %T %v", errRun, errRun)
	}
	if up.StatusCode != http.StatusPaymentRequired {
		t.Errorf("状态码应为 402，实际 %d", up.StatusCode)
	}
	if !strings.Contains(up.Message, "额度已用完") {
		t.Errorf("错误说明应带原文，实际 %q", up.Message)
	}
	if discarded < 1 {
		t.Error("额度提示被丢弃时必须回调 OnDiscard")
	}
	if !isAccountCooldownActive("doubao-aaa") {
		t.Error("额度耗尽的账号应进入账号级冷却")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("无其它账号可换时不应重复请求，实际 %d 次", got)
	}
}

// TestCollectStreamResponseDropsQuotaText 校验同步收集流式路径不把额度提示拼进最终帧。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:10:00；改动原因：新增，同步流式路径丢弃已累计帧回归。
func TestCollectStreamResponseDropsQuotaText(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetFailoverStates()
	t.Cleanup(resetFailoverStates)

	prevSleep := retrySleep
	retrySleep = func(time.Duration) {}
	t.Cleanup(func() { retrySleep = prevSleep })

	writeFailoverAccount(t, dir, "doubao-aaa", false)
	writeFailoverAccount(t, dir, "doubao-bbb", false)

	quotaPayload := quotaStream(t, quotaTextSample)
	okPayload := quotaStream(t, "换号后成功")
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if atomic.AddInt32(&hits, 1) == 1 {
			_, _ = w.Write([]byte(quotaPayload))
			return
		}
		_, _ = w.Write([]byte(okPayload))
	}))
	restore := swapCompletionEndpoint(srv.URL)
	t.Cleanup(func() {
		restore()
		srv.Close()
	})

	chat := &chatRequest{Model: "doubao/deepseek-v4-flash"}
	out, errRun := collectStreamResponse(streamRunParams{
		account: &StoredAuth{
			Type:         providerName,
			Provider:     providerName,
			AuthID:       "doubao-aaa",
			CookieHeader: validCookieHeader,
			BotID:        defaultBotID,
			DeviceID:     "7300000000000000001",
			WebID:        "7300000000000000002",
			WebTabID:     "00000000-0000-4000-8000-000000000001",
		},
		mode:       textMode(),
		video:      normalizeVideoParams(0, "", ""),
		chat:       chat,
		prompt:     "1+1=?",
		translator: newStreamTranslator(translateParams{cf: clientFormat{Format: sdktranslator.FormatOpenAI, Source: sdktranslator.FormatOpenAI}, model: chat.Model}),
	})
	if errRun != nil {
		t.Fatalf("换号后应成功：%v", errRun)
	}

	var env struct {
		Result struct {
			Chunks []struct {
				Payload []byte `json:"Payload"`
			} `json:"chunks"`
		} `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(out, &env); errUnmarshal != nil {
		t.Fatalf("响应应为合法信封：%v", errUnmarshal)
	}
	var joined strings.Builder
	for _, chunk := range env.Result.Chunks {
		joined.Write(chunk.Payload)
	}
	text := joined.String()
	if strings.Contains(text, "额度已用完") {
		t.Errorf("最终帧不应包含额度提示：%s", text)
	}
	if !strings.Contains(text, "换号后成功") {
		t.Errorf("最终帧应包含换号后的回答：%s", text)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("应请求 2 次（额度提示 + 换号成功），实际 %d", got)
	}
}

// TestPumpCompletionStreamQuotaTextRotates 校验异步推流路径遇到额度提示时同样冷却换号。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:40:00；改动原因：新增，异步流式路径额度提示换号回归。
func TestPumpCompletionStreamQuotaTextRotates(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetFailoverStates()
	t.Cleanup(resetFailoverStates)

	prevSleep := retrySleep
	retrySleep = func(time.Duration) {}
	t.Cleanup(func() { retrySleep = prevSleep })

	writeFailoverAccount(t, dir, "doubao-aaa", false)
	writeFailoverAccount(t, dir, "doubao-bbb", false)

	quotaPayload := quotaStream(t, quotaTextSample)
	okPayload := quotaStream(t, "换号后成功")
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if atomic.AddInt32(&hits, 1) == 1 {
			_, _ = w.Write([]byte(quotaPayload))
			return
		}
		_, _ = w.Write([]byte(okPayload))
	}))
	restore := swapCompletionEndpoint(srv.URL)
	t.Cleanup(func() {
		restore()
		srv.Close()
	})

	chat := &chatRequest{Model: "doubao/deepseek-v4-flash"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		pumpCompletionStream(streamRunParams{
			streamID: "test-quota-stream",
			account: &StoredAuth{
				Type:         providerName,
				Provider:     providerName,
				AuthID:       "doubao-aaa",
				CookieHeader: validCookieHeader,
				BotID:        defaultBotID,
				DeviceID:     "7300000000000000001",
				WebID:        "7300000000000000002",
				WebTabID:     "00000000-0000-4000-8000-000000000001",
			},
			mode:       textMode(),
			video:      normalizeVideoParams(0, "", ""),
			chat:       chat,
			prompt:     "1+1=?",
			translator: newStreamTranslator(translateParams{cf: clientFormat{Format: sdktranslator.FormatOpenAI, Source: sdktranslator.FormatOpenAI}, model: chat.Model}),
		})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("异步推流未在预期时间内结束")
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("应请求 2 次（额度提示 + 换号成功），实际 %d", got)
	}
	if !isAccountCooldownActive("doubao-aaa") {
		t.Error("额度耗尽的账号应进入账号级冷却")
	}
	if isAccountCooldownActive("doubao-bbb") {
		t.Error("换号成功的账号不应被冷却")
	}
}
