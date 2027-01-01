package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestNormalizeModelName 校验模型名归一化规则。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用模型名归一断言。
func TestNormalizeModelName(t *testing.T) {
	cases := map[string]string{
		"doubao/deepseek-v4-1-flash":          "deepseek-v4-1-flash",
		"  doubao/deepseek-v4-1-flash:latest": "deepseek-v4-1-flash",
		"DeepSeek V4.1 Flash":                 "DeepSeek V4.1 Flash",
	}
	for input, want := range cases {
		if got := normalizeModelName(input); got != want {
			t.Errorf("normalizeModelName(%q)=%q，期望 %q", input, got, want)
		}
	}
}

// TestParseDirectActionBarModels 校验 brief_list 模型菜单解析、默认模型与推理档位。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连模型目录核心解析。
func TestParseDirectActionBarModels(t *testing.T) {
	payload, ok := decodeDirectJSONMap([]byte(testBriefModelsBody))
	if !ok {
		t.Fatal("测试模型目录 JSON 应可解析")
	}
	models := parseDirectActionBarModels(payload)
	if len(models) != 2 {
		t.Fatalf("应解析出 2 个模型，实际 %d：%+v", len(models), models)
	}
	var auto, deepseek *directModel
	for i := range models {
		switch models[i].ID {
		case "9":
			auto = &models[i]
		case "person-deepseek-v4-1-flash-261017":
			deepseek = &models[i]
		}
	}
	if auto == nil || deepseek == nil {
		t.Fatalf("应包含 Auto 与 DeepSeek 模型：%+v", models)
	}
	if !auto.IsDefault {
		t.Fatalf("switch_memory_v2 指向的 Auto 应为默认模型：%+v", auto)
	}
	if deepseek.ModeID != "3" || deepseek.AgentMode != "1" {
		t.Fatalf("模式与 agent_mode 应带入模型：%+v", deepseek)
	}
	if len(deepseek.Efforts) != 3 || deepseek.DefaultEffort != "medium" {
		t.Fatalf("switch_memory_v2 记住的档位应覆盖模型默认：efforts=%v default=%q", deepseek.Efforts, deepseek.DefaultEffort)
	}
	if deepseek.ModelExtraParams["provider_id"] != "deepseek" {
		t.Fatalf("model_extra_params 应保留：%+v", deepseek.ModelExtraParams)
	}
}

// TestResolveDirectModelAlias 校验别名、展示名、编号与模型主键都能解析到条目。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，模型解析入口断言。
func TestResolveDirectModelAlias(t *testing.T) {
	payload, _ := decodeDirectJSONMap([]byte(testBriefModelsBody))
	models := parseDirectActionBarModels(payload)
	for _, requested := range []string{
		"doubao/deepseek-v4.1-flash",
		"deepseek-v4.1-flash:latest",
		"DeepSeek V4.1 Flash",
		"person-deepseek-v4-1-flash-261017",
	} {
		resolved, ok := resolveDirectModel(requested, models)
		if !ok || resolved.ID != "person-deepseek-v4-1-flash-261017" {
			t.Errorf("resolveDirectModel(%q) 应命中 DeepSeek 条目，实际 ok=%v model=%+v", requested, ok, resolved)
		}
	}
	if _, ok := resolveDirectModel("not-exist", models); ok {
		t.Fatal("不存在的模型不应解析成功")
	}
}

// TestBuildDirectCompletionPayload 校验请求体对齐 CLI 请求字段。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，锁定 agent_mode=2 与嵌套参数字段。
func TestBuildDirectCompletionPayload(t *testing.T) {
	payload, _ := decodeDirectJSONMap([]byte(testBriefModelsBody))
	models := parseDirectActionBarModels(payload)
	var deepseek directModel
	for _, model := range models {
		if model.ID == "person-deepseek-v4-1-flash-261017" {
			deepseek = model
		}
	}
	device := directDevice{DeviceID: "7123456789012345", FP: "verify_7123456789012345"}
	body := buildDirectCompletionPayload("你好", deepseek, "high", device, time.UnixMilli(1767225600000))
	messageExt := directAsMap(body["ext"])
	if messageExt["agent_mode"] != directAgentMode {
		t.Fatalf("顶层 ext.agent_mode 应固定为 2：%+v", messageExt)
	}
	if _, exists := messageExt["model_item_key"]; exists {
		t.Fatalf("model_item_key 应从顶层 ext 过滤掉：%+v", messageExt)
	}
	if _, ok := messageExt["general_task_param"].(string); !ok {
		t.Fatalf("ext.general_task_param 应为 JSON 字符串：%+v", messageExt)
	}
	option := directAsMap(body["option"])
	if option["agent_mode"] != float64(2) && option["agent_mode"] != int(2) && option["agent_mode"] != int64(2) {
		t.Fatalf("option.agent_mode 应为整数 2：%+v", option["agent_mode"])
	}
	if _, ok := option["general_task_param"].(map[string]any); !ok {
		t.Fatalf("option.general_task_param 应为对象：%+v", option["general_task_param"])
	}
	aggregate := directAsMap(option["aggregate_params"])
	if aggregate["model_item_key"] != "person-deepseek-v4-1-flash-261017" || aggregate["reasoning_effort"] != "5" || aggregate["provider_id"] != "deepseek" {
		t.Fatalf("aggregate_params 不符：%+v", aggregate)
	}
	modelConfig := directAsMap(option["model_config"])
	if modelConfig["model_item_key"] != "person-deepseek-v4-1-flash-261017" || modelConfig["reasoning_effort"] != 5 {
		t.Fatalf("model_config 不符：%+v", modelConfig)
	}
	messages, _ := body["messages"].([]map[string]any)
	if len(messages) != 1 {
		t.Fatalf("请求体应只含一条消息：%+v", messages)
	}
	first := messages[0]
	blocks, _ := first["content_block"].([]map[string]any)
	if len(blocks) != 1 {
		t.Fatalf("消息应只含一个内容块：%+v", blocks)
	}
	block := blocks[0]
	textBlock := directAsMap(directAsMap(block["content"])["text_block"])
	if textBlock["text"] != "你好" {
		t.Fatalf("消息正文不符：%+v", textBlock)
	}
	clientMeta := directAsMap(body["client_meta"])
	if !strings.HasPrefix(directString(clientMeta["local_conversation_id"]), "cli-") {
		t.Fatalf("local_conversation_id 应以 cli- 开头：%+v", clientMeta)
	}
}

// TestModelStaticAndForAuth 校验静态目录与按账号目录都从直连 brief_list 刷新。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，替换旧命令行模型目录测试。
func TestModelStaticAndForAuth(t *testing.T) {
	isolateAccounts(t)
	rec := &directTestRecorder{}
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alice/slot/action_bar_v3/brief_list" {
			http.NotFound(w, r)
			return
		}
		rec.recordModel(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testBriefModelsBody))
	})
	writeTestDirectAccount(t, "doubao-modeltest01", "模型测试账号")

	raw, errStatic := modelStatic(nil)
	if errStatic != nil {
		t.Fatalf("model.static 失败：%v", errStatic)
	}
	var staticResp pluginapi.ModelResponse
	decodeEnvelopeResult(t, raw, &staticResp)
	if staticResp.Provider != providerName || len(staticResp.Models) != 2 {
		t.Fatalf("静态目录应返回 2 个模型：%+v", staticResp)
	}
	if rec.modelCalls < 1 {
		t.Fatal("静态目录为空时应触发一次 brief_list 刷新")
	}

	storage, _ := json.Marshal(&StoredAuth{AuthID: "doubao-modeltest01", CookieHeader: testDirectCookie})
	reqRaw, _ := json.Marshal(pluginapi.AuthModelRequest{AuthID: "doubao-modeltest01", StorageJSON: storage})
	rawForAuth, errForAuth := modelForAuth(reqRaw)
	if errForAuth != nil {
		t.Fatalf("model.for_auth 失败：%v", errForAuth)
	}
	var authResp pluginapi.ModelResponse
	decodeEnvelopeResult(t, rawForAuth, &authResp)
	if len(authResp.Models) != 2 {
		t.Fatalf("按账号目录应返回 2 个模型：%+v", authResp)
	}
	for _, model := range authResp.Models {
		if !strings.HasPrefix(model.ID, modelIDPrefix) {
			t.Errorf("模型 ID 应以 doubao/ 开头：%q", model.ID)
		}
	}
}

// TestFilterExcludedModels 校验宿主排除模型时大小写不敏感过滤。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用排除语义测试。
func TestFilterExcludedModels(t *testing.T) {
	models := []pluginapi.ModelInfo{{ID: "doubao/a"}, {ID: "doubao/b"}}
	out := filterExcludedModels(models, pluginapi.HostConfigSummary{
		ExcludedModels: map[string][]string{providerName: {"DOUBAO/A"}},
	})
	if len(out) != 1 || out[0].ID != "doubao/b" {
		t.Fatalf("排除过滤结果不符：%+v", out)
	}
	if got := filterExcludedModels(models, pluginapi.HostConfigSummary{}); len(got) != 2 {
		t.Fatalf("未配置排除项时应原样返回：%+v", got)
	}
}

// TestHandleTestActiveReturnsDurationMs 校验测试接口返回真实请求耗时字段。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，覆盖测试响应时间返回。
func TestHandleTestActiveReturnsDurationMs(t *testing.T) {
	isolateAccounts(t)
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			writeSSEResponse(w, testDirectTextSSE)
		default:
			http.NotFound(w, r)
		}
	})
	writeTestDirectAccount(t, "doubao-testactive01", "耗时测试账号")
	res := handleTestActive(pluginapi.ManagementRequest{
		Body: []byte(`{"auth_index":"doubao-testactive01","model":"doubao/deepseek-v4.1-flash"}`),
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("测试接口应成功：%+v", res)
	}
	durationMs, hasDuration := res["duration_ms"].(int64)
	if !hasDuration || durationMs < 0 {
		t.Fatalf("测试接口应返回非负 duration_ms：%+v", res)
	}
}
