package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// 请求体与响应解码（2026-12-13）。
//
// 判据：max_tokens 必须零干预。显式值原样透传，插件层不得抬地板、
// 不得预截断——历史上别的插件这么干过，把 2000 抬到 128000，
// 上游真生成 12000+ token，调用方判超时。

// TestPrepareModelPayloadKeepsExplicitMaxTokens 验证显式 max_tokens 原样透传。
func TestPrepareModelPayloadKeepsExplicitMaxTokens(t *testing.T) {
	raw := []byte(`{"model":"GLM-5.3","messages":[],"max_tokens":2000}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, ok := obj["max_tokens"].(float64)
	if !ok {
		t.Fatalf("max_tokens missing or wrong type: %v", obj["max_tokens"])
	}
	if int(got) != 2000 {
		t.Errorf("max_tokens = %v, want 2000 (explicit value must pass through)", got)
	}
}

// TestPrepareModelPayloadNoFloorForSmallValue 验证小显式值不被抬地板。
// 抬地板是越权：输出上限是调用方的显式契约。
func TestPrepareModelPayloadNoFloorForSmallValue(t *testing.T) {
	raw := []byte(`{"max_tokens":1}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	_ = json.Unmarshal(out, &obj)
	got, ok := obj["max_tokens"].(float64)
	if !ok {
		t.Fatalf("max_tokens missing: %v", obj)
	}
	if int(got) != 1 {
		t.Errorf("max_tokens = %v, want 1 (no floor applied)", got)
	}
}

// TestPrepareModelPayloadOverwritesModel 验证 model 字段被宿主选中值覆盖。
// 宿主选中的模型是路由结果，必须压过客户端请求体里的 model。
func TestPrepareModelPayloadOverwritesModel(t *testing.T) {
	raw := []byte(`{"model":"stale-model","max_tokens":64}`)
	out, err := prepareModelPayload(raw, "GLM-5.3")
	if err != nil {
		t.Fatalf("prepareModelPayload: %v", err)
	}
	var obj map[string]any
	_ = json.Unmarshal(out, &obj)
	if obj["model"] != "GLM-5.3" {
		t.Errorf("model = %v, want GLM-5.3", obj["model"])
	}
}

// TestPrepareModelPayloadRejectsEmpty 验证空请求体被拒。
func TestPrepareModelPayloadRejectsEmpty(t *testing.T) {
	if _, err := prepareModelPayload(nil, "GLM-5.3"); err == nil {
		t.Fatal("want error for empty payload, got nil")
	}
}

// TestDecodeChatContent 验证非流式响应正文被正确取出。
func TestDecodeChatContent(t *testing.T) {
	raw := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"nihao"},"finish_reason":"stop"}]}`)
	got, err := decodeChatContent(raw)
	if err != nil {
		t.Fatalf("decodeChatContent: %v", err)
	}
	if got != "nihao" {
		t.Errorf("content = %q, want nihao", got)
	}
}

// TestDecodeChatContentEmptyChoices 验证无 choices 时返回错误。
func TestDecodeChatContentEmptyChoices(t *testing.T) {
	if _, err := decodeChatContent([]byte(`{"id":"x"}`)); err == nil {
		t.Fatal("want error for empty choices, got nil")
	}
}

// TestDecodeStreamError 验证上游业务错误帧被识别。
// HTTP 200 下的业务错误必须被识别出来，否则死号会被误报成活跃。
func TestDecodeStreamError(t *testing.T) {
	if err := decodeStreamError(`{"code":403,"message":"quota exceeded"}`); err == nil {
		t.Fatal("want error for code=403, got nil")
	}
	if err := decodeStreamError(`{"error":{"message":"boom"}}`); err == nil {
		t.Fatal("want error for error.message, got nil")
	}
	if err := decodeStreamError(`{"code":200,"choices":[]}`); err != nil {
		t.Errorf("code=200 must not be an error: %v", err)
	}
	if err := decodeStreamError("not json"); err != nil {
		t.Errorf("non-JSON frame must not be an error: %v", err)
	}
}

// TestDecodeStreamErrorMessageTruncated 验证错误消息被截断。
// 上游可能返回超长正文，不截断会污染日志与面板。
func TestDecodeStreamErrorMessageTruncated(t *testing.T) {
	long := strings.Repeat("x", 500)
	err := decodeStreamError(`{"code":400,"message":"` + long + `"}`)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if len(err.Error()) > 300 {
		t.Errorf("error length = %d, want <= 300", len(err.Error()))
	}
}
