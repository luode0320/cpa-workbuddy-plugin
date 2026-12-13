package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 双视图模型发现的测试夹具与判据。

// writeFixture 把夹具正文写进测试响应。
//
// [参数] t 测试句柄；w 响应写入器；body 夹具正文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:25:00；改动原因：新增，测试夹具写入。
func writeFixture(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
}

// modelConfigFixture 构造一份上游 modelConfig 响应。
func modelConfigFixture(inner []map[string]any, outer []map[string]any) string {
	body := map[string]any{
		"code":    200,
		"success": true,
		"body": map[string]any{
			"inner_models": inner,
			"outer_models": outer,
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// mepGroup 是 CLI 视图的内层分组样本。
func mepGroup() map[string]any {
	return map[string]any{
		"protocol":   "openai",
		"group_name": "mep",
		"model_configs": []map[string]any{
			{"model_id": "DeepSeek-V4.1-Flash-1017", "context_window": 1048576, "output": 131072, "thinking_mode": "on"},
			{"model_id": "GLM-5.3", "context_window": 170000, "output": 32000, "thinking_mode": "on"},
			{"model_id": "Qwen3_5_397B_A17B_w8a8_single", "context_window": 32768, "output": 8192, "thinking_mode": "configurable"},
		},
	}
}

// massGroup 是 IDE 视图的内层分组样本。
func massGroup() map[string]any {
	return map[string]any{
		"protocol":   "inner",
		"group_name": "mass",
		"model_configs": []map[string]any{
			{"model_id": "deepseek-v4.1-flash-1017", "context_window": 1024, "thinking_mode": "configurable"},
			{"model_id": "glm-5.2", "context_window": 198, "thinking_mode": "configurable"},
		},
	}
}

// outerGroup 是第三方 provider 的外层分组样本。
func outerGroup() map[string]any {
	return map[string]any{
		"protocol":   "openai",
		"group_name": "OpenAI",
		"model_configs": []map[string]any{
			{"model_id": "gpt-5.2", "context_window": 400, "thinking_mode": "on"},
		},
	}
}

// TestCollectInnerModelEntriesIgnoresOuterModels 验证外层模型不进入清单。
func TestCollectInnerModelEntriesIgnoresOuterModels(t *testing.T) {
	var payload modelConfigPayload
	raw := modelConfigFixture([]map[string]any{mepGroup(), massGroup()}, []map[string]any{outerGroup()})
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	entries := collectInnerModelEntries(payload)
	if len(entries) != 5 {
		t.Fatalf("entries = %d, want 5 inner models", len(entries))
	}
	for _, entry := range entries {
		if entry.Entry.ModelID == "gpt-5.2" {
			t.Error("outer model must not be collected")
		}
	}
}

// TestCollectInnerModelEntriesKeepsGroupName 验证分组名被保留下来。
func TestCollectInnerModelEntriesKeepsGroupName(t *testing.T) {
	var payload modelConfigPayload
	raw := modelConfigFixture([]map[string]any{mepGroup(), massGroup()}, nil)
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	groups := map[string]int{}
	for _, entry := range collectInnerModelEntries(payload) {
		groups[entry.Group]++
	}
	if groups["mep"] != 3 || groups["mass"] != 2 {
		t.Errorf("groups = %v, want mep=3 and mass=2", groups)
	}
}

// TestSpecFromGroupEntryTrustsOnlyMepGroup 验证只有 mep 组广播声称的规格。
func TestSpecFromGroupEntryTrustsOnlyMepGroup(t *testing.T) {
	trusted := specFromGroupEntry("mep", modelConfigEntry{ModelID: "A", ContextWindow: 1048576, OutputTokens: 131072})
	if trusted.contextLength != 1048576 || trusted.outputLimit != 131072 {
		t.Errorf("trusted spec = %+v, want the upstream values", trusted)
	}
	untrusted := specFromGroupEntry("mass", modelConfigEntry{ModelID: "B", ContextWindow: 1024, OutputTokens: 8192})
	if untrusted.contextLength != 0 || untrusted.outputLimit != 0 {
		t.Errorf("untrusted spec = %+v, want zero context and output", untrusted)
	}
}

// TestFetchModelsMergesBothViews 验证两个视图的模型都被取到。
func TestFetchModelsMergesBothViews(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Query().Get("pluginVersion"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Query().Get("pluginVersion"), "CLI.") {
			writeFixture(t, w, modelConfigFixture([]map[string]any{mepGroup()}, nil))
			return
		}
		writeFixture(t, w, modelConfigFixture([]map[string]any{massGroup()}, nil))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	ids := map[string]bool{}
	for _, spec := range specs {
		ids[spec.modelID] = true
	}
	for _, want := range []string{
		"DeepSeek-V4.1-Flash-1017", "GLM-5.3", "Qwen3_5_397B_A17B_w8a8_single",
		"deepseek-v4.1-flash-1017", "glm-5.2",
	} {
		if !ids[want] {
			t.Errorf("model %q is missing from the merged list %v", want, ids)
		}
	}
	if len(specs) != 5 {
		t.Errorf("len = %d, want 5 models", len(specs))
	}
}

// TestFetchModelsSucceedsWhenAlternateViewFails 验证备用视图失败不拖垮主视图。
func TestFetchModelsSucceedsWhenAlternateViewFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Query().Get("pluginVersion"), "CLI.") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeFixture(t, w, modelConfigFixture([]map[string]any{mepGroup()}, nil))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	if len(specs) != 3 {
		t.Errorf("len = %d, want 3 models from the primary view", len(specs))
	}
}

// TestFetchModelsRetriesTransientFailure 验证上游抖动会重试。
//
// 夹具让两个视图返回同一份 mep 数据，重试成功后合并去重必须仍只有 3 个模型。
func TestFetchModelsRetriesTransientFailure(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		current := calls
		mu.Unlock()
		if strings.HasPrefix(r.URL.Query().Get("pluginVersion"), "CLI.") && current == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeFixture(t, w, modelConfigFixture([]map[string]any{mepGroup()}, nil))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	if len(specs) != 3 {
		t.Errorf("len = %d, want 3 models after retry", len(specs))
	}
}

// TestFetchModelsDeduplicatesAcrossViews 验证两个视图的同名模型只登记一次。
func TestFetchModelsDeduplicatesAcrossViews(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeFixture(t, w, modelConfigFixture([]map[string]any{mepGroup()}, nil))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	seen := map[string]int{}
	for _, spec := range specs {
		seen[spec.modelID]++
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("model %q appears %d times, want exactly once", id, count)
		}
	}
	if len(specs) != len(seen) {
		t.Errorf("len = %d, want %d distinct models", len(specs), len(seen))
	}
}

// TestFetchModelsKeepsTrustedSpecsFromCliView 验证可信规格不被备用视图覆盖。
func TestFetchModelsKeepsTrustedSpecsFromCliView(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Query().Get("pluginVersion"), "CLI.") {
			writeFixture(t, w, modelConfigFixture([]map[string]any{mepGroup()}, nil))
			return
		}
		// 备用视图返回同名模型，但上下文是上游占位值。
		placeholder := map[string]any{
			"protocol":   "inner",
			"group_name": "mass",
			"model_configs": []map[string]any{
				{"model_id": "DeepSeek-V4.1-Flash-1017", "context_window": 1024},
			},
		}
		writeFixture(t, w, modelConfigFixture([]map[string]any{placeholder}, nil))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	for _, spec := range specs {
		if spec.modelID != "DeepSeek-V4.1-Flash-1017" {
			continue
		}
		if spec.contextLength != 1048576 {
			t.Errorf("contextLength = %d, want the trusted CLI value", spec.contextLength)
		}
		return
	}
	t.Error("DeepSeek-V4.1-Flash-1017 is missing from the merged list")
}

// TestFetchModelsReturnsErrorWhenPrimaryViewFails 验证主视图失败要报错。
func TestFetchModelsReturnsErrorWhenPrimaryViewFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	if _, err := client.fetchModels(context.Background(), &storedAuth{}); err == nil {
		t.Fatal("err = nil, want a failure when the primary view fails")
	}
}

// TestFetchModelsNeverPublishesOuterModels 验证外层模型不会出现在清单里。
func TestFetchModelsNeverPublishesOuterModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeFixture(t, w, modelConfigFixture(
			[]map[string]any{mepGroup(), massGroup()},
			[]map[string]any{outerGroup()},
		))
	}))
	defer server.Close()

	cfg := defaultFeatureConfig()
	cfg.UpstreamBase = server.URL
	client := newClient(cfg)
	specs, err := client.fetchModels(context.Background(), &storedAuth{})
	if err != nil {
		t.Fatalf("fetchModels: %v", err)
	}
	for _, spec := range specs {
		if spec.modelID == "gpt-5.2" {
			t.Error("third-party outer model must never be published")
		}
	}
}

// TestStaticModelsCoverBothViews 验证兜底表覆盖两种视图的全部真实模型。
func TestStaticModelsCoverBothViews(t *testing.T) {
	want := map[string]bool{
		"DeepSeek-V4.1-Flash-1017":      false,
		"GLM-5.3":                       false,
		"Qwen3_5_397B_A17B_w8a8_single": false,
		"deepseek-v4.1-flash-1017":      false,
		"glm-5.2":                       false,
	}
	for _, spec := range staticModels {
		if _, ok := want[spec.modelID]; ok {
			want[spec.modelID] = true
		}
	}
	for id, found := range want {
		if !found {
			t.Errorf("static fallback table missing %q", id)
		}
	}
}

// TestModelDiscoveryTimeoutIsBounded 验证单次发现超时短于宿主注册预算。
func TestModelDiscoveryTimeoutIsBounded(t *testing.T) {
	if modelDiscoveryTimeout >= 10*time.Second {
		t.Errorf("modelDiscoveryTimeout = %s, want less than the 10s host budget", modelDiscoveryTimeout)
	}
}
