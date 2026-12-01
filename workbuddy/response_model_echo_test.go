package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// 2026-11-29 生产实测的缺陷形态：宿主按 config.yaml 的 oauth-model-alias
// 名字（hy4flash-free）路由，上游实际返回的是它自己的注册 ID
// （hy4-flash-free，多一个连字符）。宿主拿响应 model 与 req.Model 逐字比对，
// 不一致就刷 warn：
//
//	workbuddy-provider executor: upstream served model "hy4-flash-free"
//	for requested model "hy4flash-free"
//
// 修复口径：响应是插件的输出契约，model 字段应回显调用方请求的名字，
// 上游内部 ID 不外泄。以下用例锁住三条路径。

// responseModelOf 取出响应体顶层的 model 字段，缺失时返回空串。
func responseModelOf(t *testing.T, body []byte) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, body)
	}
	v, _ := obj["model"].(string)
	return v
}

// TestRestoreResponseModel_RewritesUpstreamIDToRequested 是本次缺陷的直接回归：
// 上游回了带连字符的注册 ID，必须改写回宿主请求的别名。
func TestRestoreResponseModel_RewritesUpstreamIDToRequested(t *testing.T) {
	upstream := []byte(`{"id":"x","object":"chat.completion","model":"hy4-flash-free",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)

	got := restoreResponseModel(upstream, "hy4flash-free")
	if m := responseModelOf(t, got); m != "hy4flash-free" {
		t.Fatalf("model = %q, want hy4flash-free（上游 ID 不得外泄）", m)
	}
	// 其余字段必须原样保留：回显 model 不能顺手动别的内容。
	var before, after map[string]any
	_ = json.Unmarshal(upstream, &before)
	_ = json.Unmarshal(got, &after)
	if after["id"] != before["id"] || after["object"] != before["object"] {
		t.Fatalf("改写 model 时破坏了其它顶层字段: %v", after)
	}
	if _, ok := after["choices"]; !ok {
		t.Fatal("改写 model 时丢失了 choices")
	}
}

// TestRestoreResponseModel_NoopCases 覆盖三条不该改写的边界：
// 已经相同（避免无谓重序列化）、上游没带 model（不凭空补字段）、请求名为空。
func TestRestoreResponseModel_NoopCases(t *testing.T) {
	same := []byte(`{"model":"hy4flash-free","choices":[]}`)
	if got := restoreResponseModel(same, "hy4flash-free"); string(got) != string(same) {
		t.Fatalf("同名时不应改动，got %s", got)
	}

	noModel := []byte(`{"id":"x","choices":[]}`)
	if got := restoreResponseModel(noModel, "hy4flash-free"); string(got) != string(noModel) {
		t.Fatalf("上游未带 model 时不应补字段，got %s", got)
	}

	withModel := []byte(`{"model":"hy4-flash-free","choices":[]}`)
	if got := restoreResponseModel(withModel, ""); string(got) != string(withModel) {
		t.Fatalf("请求名为空时应原样返回，got %s", got)
	}
}

// TestAggregateCompletion_ModelEchoesRequested 锁定非流式路径：聚合上游 SSE
// 后，折叠出的 completion 必须用请求名，而不是上游自报的 ID。
func TestAggregateCompletion_ModelEchoesRequested(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"id":"c1","model":"hy4-flash-free","choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
		`data: {"id":"c1","model":"hy4-flash-free","choices":[{"index":0,"delta":{"content":"ok"}}]}`,
		`data: {"id":"c1","model":"hy4-flash-free","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}, "\n\n")

	out, err := aggregateCompletion(strings.NewReader(sse), "hy4flash-free", 200, nil)
	if err != nil {
		t.Fatalf("aggregateCompletion: %v", err)
	}
	if m := responseModelOf(t, out); m != "hy4flash-free" {
		t.Fatalf("聚合后 model = %q, want hy4flash-free", m)
	}
}

// TestCleanChunkJSON_RewritesModelKeepsAbsence 锁定流式路径：带 model 的
// chunk 要回显请求名，不带 model 的 chunk 不能被凭空补上。
func TestCleanChunkJSON_RewritesModelKeepsAbsence(t *testing.T) {
	withModel := `{"model":"hy4-flash-free","choices":[{"index":0,"delta":{"content":"ok"}}]}`
	got := cleanChunkJSON(withModel, "hy4flash-free")
	if m := responseModelOf(t, []byte(got)); m != "hy4flash-free" {
		t.Fatalf("chunk model = %q, want hy4flash-free", m)
	}

	without := `{"choices":[{"index":0,"delta":{"content":"ok"}}]}`
	gotNo := cleanChunkJSON(without, "hy4flash-free")
	var obj map[string]any
	if err := json.Unmarshal([]byte(gotNo), &obj); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	if _, present := obj["model"]; present {
		t.Fatalf("原 chunk 无 model，不应凭空补上: %s", gotNo)
	}
}
