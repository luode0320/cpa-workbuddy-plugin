package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestClampPromptPassesThroughUnderLimit 校验未超限的提示词原样返回。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestClampPromptPassesThroughUnderLimit(t *testing.T) {
	text := strings.Repeat("测", promptCharLimit)
	if got := clampPrompt(text); got != text {
		t.Fatalf("未超限文本不应被改动，实际长度 %d", utf8.RuneCountInString(got))
	}
}

// TestClampPromptClipsOverLimit 校验超限文本被裁到上限以内，并保留头尾与省略标记。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestClampPromptClipsOverLimit(t *testing.T) {
	head := strings.Repeat("头", promptHeadChars)
	tail := strings.Repeat("尾", promptCharLimit-1000)
	text := head + strings.Repeat("中", 200000) + tail
	if utf8.RuneCountInString(text) <= promptCharLimit {
		t.Fatalf("用例前提不成立：原文本只有 %d 字符", utf8.RuneCountInString(text))
	}
	got := clampPrompt(text)
	if n := utf8.RuneCountInString(got); n > promptCharLimit {
		t.Fatalf("裁剪后仍有 %d 字符，超过上限 %d", n, promptCharLimit)
	}
	if !utf8.ValidString(got) {
		t.Fatal("裁剪结果必须是合法 UTF-8")
	}
	if !strings.HasPrefix(got, "头") {
		t.Fatal("裁剪必须保留头部起始内容")
	}
	if !strings.Contains(got, "已省略中间") {
		t.Fatal("裁剪必须在文本中留下省略标记")
	}
	if !strings.HasSuffix(got, "尾") {
		t.Fatal("裁剪必须保留尾部最近内容")
	}
}

// TestClampPromptCutsAtOneOver 校验刚好超 1 个字符也会被裁到上限以内。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestClampPromptCutsAtOneOver(t *testing.T) {
	text := strings.Repeat("测", promptCharLimit+1)
	got := clampPrompt(text)
	if n := utf8.RuneCountInString(got); n > promptCharLimit {
		t.Fatalf("超 1 个字符也必须裁到上限以内，实际 %d", n)
	}
}

// TestClampPromptKeepsEmojiIntact 校验裁剪不会把多字节字符切成半个。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestClampPromptKeepsEmojiIntact(t *testing.T) {
	text := strings.Repeat("😀", promptCharLimit+1)
	got := clampPrompt(text)
	if !utf8.ValidString(got) {
		t.Fatal("裁剪结果必须是合法 UTF-8")
	}
	if n := utf8.RuneCountInString(got); n > promptCharLimit {
		t.Fatalf("裁剪后仍有 %d 字符，超过上限 %d", n, promptCharLimit)
	}
}

// TestBuildCompletionRequestClampsPrompt 校验最终发往上游的 text 不超过上限。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestBuildCompletionRequestClampsPrompt(t *testing.T) {
	body := buildCompletionRequest(newRequestInput(requestInput{
		Account: completionTestAccount(),
		Text:    strings.Repeat("测", promptCharLimit+10),
		Mode:    textMode(),
	}))
	got := body.Messages[0].ContentBlock[0].Content.TextBlock.Text
	if n := utf8.RuneCountInString(got); n > promptCharLimit {
		t.Fatalf("buildCompletionRequest 发往上游的 text 应不超过上限，实际 %d", n)
	}
}

// TestBuildSamanthaRequestClampsPrompt 校验 samantha 通道的正文同样不超过上限。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 02:15:00；改动原因：新增，验证超长提示词裁剪。
func TestBuildSamanthaRequestClampsPrompt(t *testing.T) {
	body := buildSamanthaRequest(samanthaTestAccount(), strings.Repeat("测", promptCharLimit+10), textMode(), false)
	inner := map[string]string{}
	if errUnmarshal := json.Unmarshal([]byte(body.Messages[0].Content), &inner); errUnmarshal != nil {
		t.Fatalf("samantha content 必须是字符串化 JSON：%v", errUnmarshal)
	}
	if n := utf8.RuneCountInString(inner["text"]); n > promptCharLimit {
		t.Fatalf("buildSamanthaRequest 发往上游的 text 应不超过上限，实际 %d", n)
	}
}
