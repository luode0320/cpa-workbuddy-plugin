package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxResetModelCatalogForTest 清空模型目录缓存并在测试结束时恢复时间函数与缓存。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 隔离模型目录缓存测试状态。
func xhxResetModelCatalogForTest(t *testing.T) {
	t.Helper()
	invalidateModelCatalog("")
	beforeNow := modelCatalogNow
	modelCatalogNow = time.Now
	t.Cleanup(func() {
		invalidateModelCatalog("")
		modelCatalogNow = beforeNow
	})
}

// xhxCatalogResponseJSON 构造与 L2 实测结构一致的模型目录响应体，含 visible 为 true 与 false 的条目。
// [参数] t：测试上下文。
// [返回] []byte：模型目录响应 JSON。
// 最近修改时间：2026-12-21；改动原因：TASK-05 提供模型目录 mock 数据。
func xhxCatalogResponseJSON(t *testing.T) []byte {
	t.Helper()
	return xhxMustJSON(t, map[string]any{
		"code": 0,
		"msg":  "ok",
		"data": map[string]any{
			"default_model": "sn-deepseek-v4-1-flash-1214",
			"categories": []map[string]any{{
				"type": "chat",
				"models": []map[string]any{
					{
						"model_name":                   "sn-deepseek-v4-1-flash-1214",
						"name":                         "DeepSeek V4.1 Flash",
						"description":                  "通用对话模型",
						"visible":                      true,
						"billing_status":               "normal",
						"billing_effective_multiplier": 0.5,
						"params": map[string]any{
							"context_window": 1000000,
							"max_tokens":     100000,
							"raccoon_thinking": map[string]any{
								"managed":        true,
								"supported":      true,
								"can_disable":    true,
								"default_level":  "off",
								"display_levels": []string{"off", "level_1", "level_2"},
							},
						},
					},
					{
						"model_name": "sn-glm-5-4",
						"name":       "GLM 5.4",
						"visible":    true,
						"params": map[string]any{
							"context_window": 262144,
							"max_tokens":     12345,
							"raccoon_thinking": map[string]any{
								"managed":        false,
								"supported":      true,
								"can_disable":    false,
								"default_level":  "level_1",
								"display_levels": []string{"level_1"},
							},
						},
					},
					{
						"model_name": "sn-kimi-k3-1-pro",
						"name":       "Kimi K3.1 Pro",
						"visible":    true,
						"params": map[string]any{
							"context_window": 262144,
						},
					},
					{
						"model_name": "raccoon-hidden-preview",
						"name":       "Raccoon Hidden Preview",
						"visible":    false,
						"params": map[string]any{
							"context_window": 1000000,
							"max_tokens":     100000,
						},
					},
					{
						"model_name": "raccoon-hidden-lite",
						"name":       "Raccoon Hidden Lite",
						"visible":    false,
						"params": map[string]any{
							"context_window": 262144,
							"max_tokens":     65536,
						},
					},
				},
			}},
		},
	})
}

// xhxModelIDSet 把模型信息列表转换为按模型 id 索引的映射。
// [参数] models：宿主模型信息列表。
// [返回] map[string]pluginapi.ModelInfo：按 id 索引的模型信息。
// 最近修改时间：2026-12-21；改动原因：TASK-05 简化模型集合断言。
func xhxModelIDSet(models []pluginapi.ModelInfo) map[string]pluginapi.ModelInfo {
	out := make(map[string]pluginapi.ModelInfo, len(models))
	for _, model := range models {
		out[model.ID] = model
	}
	return out
}

// xhxQueryModelItems 取出 /models 查询结果中的 models 列表并断言类型。
// [参数] t：测试上下文；res：handleModelsQuery 返回值。
// [返回] []map[string]any：模型条目列表。
// 最近修改时间：2026-12-21；改动原因：TASK-05 简化 /models 结果断言。
func xhxQueryModelItems(t *testing.T, res map[string]any) []map[string]any {
	t.Helper()
	items, ok := res["models"].([]map[string]any)
	if !ok {
		t.Fatalf("/models 查询结果缺少 models 列表: %#v", res)
	}
	return items
}

// xhxModelIntField 读取 /models 条目中的 int64 数值字段并断言类型。
// [参数] t：测试上下文；item：模型条目；key：字段名。
// [返回] int64：字段值。
// 最近修改时间：2026-12-21；改动原因：TASK-05 断言 max_tokens 上限。
func xhxModelIntField(t *testing.T, item map[string]any, key string) int64 {
	t.Helper()
	value, ok := item[key].(int64)
	if !ok {
		t.Fatalf("字段 %s 期望 int64，实际: %T %v", key, item[key], item[key])
	}
	return value
}

// TestModelCatalogVisibleFilterAndCacheTTL 断言可见性过滤、TTL 缓存命中、model.static 与 /models 输出一致及过期重取。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 覆盖 TEST-05 的 visible 过滤、缓存计数 1、模型集一致与 max_tokens 回退断言。
func TestModelCatalogVisibleFilterAndCacheTTL(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	xhxResetModelCatalogForTest(t)
	xhxWritePingAuth(t, dir, "uid-catalog")
	mockBody := xhxCatalogResponseJSON(t)

	var mu sync.Mutex
	calls := 0
	var gotMethod, gotPath string
	var gotHeader http.Header
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", jsonContentType)
		_, _ = w.Write(mockBody)
	}))

	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-catalog",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	authDoc := xhxMustJSON(t, map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    token,
		"user_id":         "uid-catalog",
		"device_id":       "device-uid-catalog",
		"office_identity": "personal",
	})
	authReq := xhxMustJSON(t, pluginapi.AuthModelRequest{
		AuthID:      "uid-catalog",
		StorageJSON: authDoc,
		Host:        pluginapi.HostConfigSummary{AuthDir: dir},
	})
	var resAuth pluginapi.ModelResponse
	xhxDecodeResult(t, xhxCallEnvelope(t, pluginabi.MethodModelForAuth, authReq), &resAuth)
	if resAuth.Provider != providerName {
		t.Fatalf("model.for_auth 返回 provider 期望 %s，实际 %s", providerName, resAuth.Provider)
	}
	authSet := xhxModelIDSet(resAuth.Models)
	if len(resAuth.Models) != 3 {
		t.Fatalf("visible 过滤后模型数期望 3，实际 %d: %v", len(resAuth.Models), authSet)
	}
	for _, hidden := range []string{"raccoon-hidden-preview", "raccoon-hidden-lite"} {
		if _, exists := authSet[hidden]; exists {
			t.Fatalf("visible=false 的模型 %s 不应出现在输出", hidden)
		}
	}
	for _, want := range []string{"sn-deepseek-v4-1-flash-1214", "sn-glm-5-4", "sn-kimi-k3-1-pro"} {
		if _, exists := authSet[want]; !exists {
			t.Fatalf("visible=true 的模型 %s 未出现在输出", want)
		}
	}
	deepseek := authSet["sn-deepseek-v4-1-flash-1214"]
	if deepseek.DisplayName != "DeepSeek V4.1 Flash" || deepseek.ContextLength != 1000000 || deepseek.MaxCompletionTokens != 100000 || deepseek.OwnedBy != providerName {
		t.Fatalf("deepseek 模型元信息不符合预期: %+v", deepseek)
	}
	if deepseek.Thinking == nil || !deepseek.Thinking.ZeroAllowed || len(deepseek.Thinking.Levels) != 3 {
		t.Fatalf("deepseek 思考档位不符合预期: %+v", deepseek.Thinking)
	}
	for _, modality := range deepseek.SupportedInputModalities {
		if modality != modelModalityText {
			t.Fatalf("目录缺图片键时输入模态只应包含文本，实际: %v", deepseek.SupportedInputModalities)
		}
	}
	glm := authSet["sn-glm-5-4"]
	if glm.MaxCompletionTokens != 12345 {
		t.Fatalf("glm 输出上限期望取自目录 params.max_tokens=12345，实际 %d", glm.MaxCompletionTokens)
	}
	if glm.Thinking == nil || glm.Thinking.ZeroAllowed {
		t.Fatalf("glm can_disable=false 时 ZeroAllowed 应为 false: %+v", glm.Thinking)
	}

	mu.Lock()
	callsAfterAuth := calls
	method := gotMethod
	path := gotPath
	header := gotHeader
	mu.Unlock()
	if callsAfterAuth != 1 || method != http.MethodGet || path != modelCatalogPath {
		t.Fatalf("模型目录请求期望 GET %s 且计数 1，实际 %s %s 计数 %d", modelCatalogPath, method, path, callsAfterAuth)
	}
	if header.Get(headerAuthorization) != "Bearer "+token {
		t.Fatalf("模型目录请求缺少 Bearer 认证头")
	}
	if header.Get(headerOrgCode) != "" {
		t.Fatalf("个人号模型目录请求不应携带 %s", headerOrgCode)
	}
	if header.Get(headerRaccoonLanguage) == "" || header.Get(headerClientDeviceID) != "device-uid-catalog" {
		t.Fatalf("模型目录请求头不符合预期: language=%q device=%q", header.Get(headerRaccoonLanguage), header.Get(headerClientDeviceID))
	}

	// 2. model.static 使用同一账号缓存，TTL 内不重复请求上游且模型 id 集一致。
	staticReq := xhxMustJSON(t, pluginapi.StaticModelRequest{Host: pluginapi.HostConfigSummary{AuthDir: dir}})
	var resStatic pluginapi.ModelResponse
	xhxDecodeResult(t, xhxCallEnvelope(t, pluginabi.MethodModelStatic, staticReq), &resStatic)
	staticSet := xhxModelIDSet(resStatic.Models)
	if len(staticSet) != len(authSet) {
		t.Fatalf("model.static 与 model.for_auth 模型数不一致: %d vs %d", len(staticSet), len(authSet))
	}
	for id := range authSet {
		if _, exists := staticSet[id]; !exists {
			t.Fatalf("model.static 缺少模型 %s", id)
		}
	}
	mu.Lock()
	callsAfterStatic := calls
	mu.Unlock()
	if callsAfterStatic != 1 {
		t.Fatalf("TTL 内 model.static 不应重复请求上游，实际计数 %d", callsAfterStatic)
	}

	// 3. 面板 /models 查询返回同一模型 id 集与 max_tokens 上限。
	queryRes := handleModelsQuery(pluginapi.ManagementRequest{Query: url.Values{modelQueryAuthIndexKey: {"uid-catalog"}}})
	items := xhxQueryModelItems(t, queryRes)
	if len(items) != 3 {
		t.Fatalf("/models 模型数期望 3，实际 %d", len(items))
	}
	querySet := map[string]map[string]any{}
	for _, item := range items {
		name, _ := item["model_name"].(string)
		querySet[name] = item
	}
	for id := range authSet {
		if _, exists := querySet[id]; !exists {
			t.Fatalf("/models 缺少模型 %s", id)
		}
	}
	if got := xhxModelIntField(t, querySet["sn-deepseek-v4-1-flash-1214"], "max_tokens"); got != 100000 {
		t.Fatalf("deepseek max_tokens 期望 100000，实际 %d", got)
	}
	if got := xhxModelIntField(t, querySet["sn-glm-5-4"], "max_tokens"); got != 12345 {
		t.Fatalf("glm max_tokens 期望取自目录 12345，实际 %d", got)
	}
	if got := xhxModelIntField(t, querySet["sn-kimi-k3-1-pro"], "max_tokens"); got != 65536 {
		t.Fatalf("kimi 缺 params.max_tokens 时 max_tokens 期望回退兜底表 65536，实际 %d", got)
	}
	mu.Lock()
	callsAfterQuery := calls
	mu.Unlock()
	if callsAfterQuery != 1 {
		t.Fatalf("/models 查询在 TTL 内不应重复请求上游，实际计数 %d", callsAfterQuery)
	}

	// 4. 超过 TTL 后再次调用应重新请求上游，计数变为 2。
	base := time.Now()
	modelCatalogNow = func() time.Time { return base.Add(modelCatalogTTL + time.Minute) }
	var resExpired pluginapi.ModelResponse
	xhxDecodeResult(t, xhxCallEnvelope(t, pluginabi.MethodModelStatic, staticReq), &resExpired)
	if len(resExpired.Models) != 3 {
		t.Fatalf("过期重取后模型数期望 3，实际 %d", len(resExpired.Models))
	}
	mu.Lock()
	callsAfterExpire := calls
	mu.Unlock()
	if callsAfterExpire != 2 {
		t.Fatalf("TTL 过期后上游计数期望 2，实际 %d", callsAfterExpire)
	}

	// 5. 缺少 auth_index 或账号不存在时返回 error。
	if res := handleModelsQuery(pluginapi.ManagementRequest{}); res["error"] == nil {
		t.Fatalf("缺少 auth_index 应返回 error，实际: %#v", res)
	}
	if res := handleModelsQuery(pluginapi.ManagementRequest{Query: url.Values{modelQueryAuthIndexKey: {"no-such-uid"}}}); res["error"] == nil {
		t.Fatalf("账号不存在应返回 error，实际: %#v", res)
	}
}

// TestModelCatalogSpecPrefersCatalog 断言规格钩子注入后目录 params 优先于兜底表，清缓存后回退兜底表。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 覆盖目录规格优先与兜底表回退断言。
func TestModelCatalogSpecPrefersCatalog(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	xhxResetModelCatalogForTest(t)
	xhxWritePingAuth(t, dir, "uid-spec")
	mockBody := xhxCatalogResponseJSON(t)
	var calls atomic.Int32
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", jsonContentType)
		_, _ = w.Write(mockBody)
	}))
	if modelCatalogAvailable == nil || !modelCatalogAvailable() || modelCatalogModelSpec == nil {
		t.Fatalf("TASK-05 init 未注入模型目录规格钩子")
	}
	sa, err := findAuthForActiveTest("uid-spec")
	if err != nil || sa == nil {
		t.Fatalf("读取测试账号失败: %v", err)
	}
	if spec, ok := lookupModelSpec(sa, "sn-glm-5-4"); !ok || spec.maxOutputTokens != 65536 {
		t.Fatalf("无缓存时 glm 规格应回退兜底表 65536，实际 ok=%v spec=%+v", ok, spec)
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	if _, _, err := catalogModelsForAuth(ctx, sa); err != nil {
		t.Fatalf("拉取模型目录失败: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("首次拉取上游计数期望 1，实际 %d", calls.Load())
	}
	if spec, ok := lookupModelSpec(sa, "sn-glm-5-4"); !ok || spec.maxOutputTokens != 12345 || spec.contextWindow != 262144 {
		t.Fatalf("目录命中后 glm 规格期望目录值，实际 ok=%v spec=%+v", ok, spec)
	}
	if spec, ok := lookupModelSpec(sa, "sn-kimi-k3-1-pro"); !ok || spec.maxOutputTokens != 65536 || spec.contextWindow != 262144 {
		t.Fatalf("目录缺 max_tokens 时 kimi 规格期望回退兜底表，实际 ok=%v spec=%+v", ok, spec)
	}
	if calls.Load() != 1 {
		t.Fatalf("规格读取不应触发上游请求，实际计数 %d", calls.Load())
	}
	invalidateModelCatalog("uid-spec")
	if spec, ok := lookupModelSpec(sa, "sn-glm-5-4"); !ok || spec.maxOutputTokens != 65536 {
		t.Fatalf("清缓存后 glm 规格应回退兜底表 65536，实际 ok=%v spec=%+v", ok, spec)
	}
}

// TestModelCatalogParseErrorsAndFallback 断言目录响应缺键报错、上游失败回退兜底模型与过期失败回退历史缓存。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-05 覆盖阻断条件与失败回退断言。
func TestModelCatalogParseErrorsAndFallback(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	xhxResetModelCatalogForTest(t)
	xhxWritePingAuth(t, dir, "uid-fallback")
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	mockBody := xhxCatalogResponseJSON(t)
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", jsonContentType)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("{\"code\":500,\"msg\":\"internal error\"}"))
			return
		}
		_, _ = w.Write(mockBody)
	}))
	// 1. 阻断条件路径：缺 data.categories 或缺 model_name 键时解析报错。
	if _, _, err := parseModelCatalogResponse([]byte("{\"code\":0,\"data\":{\"default_model\":\"sn-deepseek-v4-1-flash-1214\"}}")); err == nil || !strings.Contains(err.Error(), "data.categories") {
		t.Fatalf("缺 data.categories 应返回包含 data.categories 的错误，实际: %v", err)
	}
	if _, _, err := parseModelCatalogResponse([]byte("{\"code\":0,\"data\":{\"categories\":[{\"type\":\"chat\",\"models\":[{\"name\":\"missing-model-name\",\"visible\":true}]}]}}")); err == nil || !strings.Contains(err.Error(), "model_name") {
		t.Fatalf("缺 model_name 应返回包含 model_name 的错误，实际: %v", err)
	}
	// 2. 上游 HTTP 500：model.for_auth 回退兜底模型。
	authReq := xhxMustJSON(t, pluginapi.AuthModelRequest{
		AuthID:      "uid-fallback",
		StorageJSON: xhxExecutorStorage(t, "uid-fallback"),
		Host:        pluginapi.HostConfigSummary{AuthDir: dir},
	})
	var resAuth pluginapi.ModelResponse
	xhxDecodeResult(t, xhxCallEnvelope(t, pluginabi.MethodModelForAuth, authReq), &resAuth)
	if len(resAuth.Models) != 1 || resAuth.Models[0].ID != defaultExecutorModel || resAuth.Models[0].MaxCompletionTokens != 100000 {
		t.Fatalf("上游失败时 model.for_auth 应回退兜底模型，实际: %+v", resAuth.Models)
	}
	if calls.Load() != 1 {
		t.Fatalf("上游失败路径请求计数期望 1，实际 %d", calls.Load())
	}
	// 3. 面板 /models 在上游失败且无缓存时同样回退兜底模型与规格上限。
	items := xhxQueryModelItems(t, handleModelsQuery(pluginapi.ManagementRequest{Query: url.Values{modelQueryAuthIndexKey: {"uid-fallback"}}}))
	if len(items) != 1 {
		t.Fatalf("/models 上游失败时兜底模型数期望 1，实际 %d", len(items))
	}
	if name, _ := items[0]["model_name"].(string); name != defaultExecutorModel {
		t.Fatalf("/models 兜底模型期望 %s，实际 %q", defaultExecutorModel, name)
	}
	if got := xhxModelIntField(t, items[0], "max_tokens"); got != 100000 {
		t.Fatalf("/models 兜底模型 max_tokens 期望 100000，实际 %d", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("/models 失败回退路径请求计数期望 2，实际 %d", calls.Load())
	}
	// 4. 上游恢复后拉取成功并写入缓存，再次请求命中缓存不再访问上游。
	fail.Store(false)
	sa, err := findAuthForActiveTest("uid-fallback")
	if err != nil || sa == nil {
		t.Fatalf("读取测试账号失败: %v", err)
	}
	entries, _, err := catalogModelsForAuth(context.Background(), sa)
	if err != nil || len(entries) != 3 {
		t.Fatalf("上游恢复后应拉取到 3 个可见模型，实际 len=%d err=%v", len(entries), err)
	}
	if calls.Load() != 3 {
		t.Fatalf("上游恢复后请求计数期望 3，实际 %d", calls.Load())
	}
	if _, _, err := catalogModelsForAuth(context.Background(), sa); err != nil {
		t.Fatalf("TTL 内二次读取缓存失败: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("TTL 内二次读取不应请求上游，实际计数 %d", calls.Load())
	}
	// 5. TTL 过期后上游失败时回退历史缓存，不清空模型列表。
	fail.Store(true)
	base := time.Now()
	modelCatalogNow = func() time.Time { return base.Add(modelCatalogTTL + time.Minute) }
	stale, _, err := catalogModelsForAuth(context.Background(), sa)
	if err != nil || len(stale) != 3 {
		t.Fatalf("TTL 过期且上游失败时应回退历史缓存，实际 len=%d err=%v", len(stale), err)
	}
	if calls.Load() != 4 {
		t.Fatalf("TTL 过期后请求计数期望 4，实际 %d", calls.Load())
	}
}
