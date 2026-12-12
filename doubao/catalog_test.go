package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 本文件锁定阶段 2 的服务端菜单驱动目录行为：稳定 ID 契约、日期后缀剥离、
// 推理档位归一、失败负缓存与单飞。全部为本地形状测试，不打真实上游。

// TestStableCatalogModelIDKeepsContract 校验既有模型名的 API 契约不被菜单改版打破。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，锁定 catalogIDAliases 契约。
func TestStableCatalogModelIDKeepsContract(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		itemID string
		want   string
	}{
		{name: "数字键 9 保持 auto", key: "9", itemID: "", want: "auto"},
		{name: "数字键 5 保持 doubao-2.1-pro", key: "5", itemID: "", want: "doubao-2.1-pro"},
		{name: "带 person 前缀与日期后缀", key: "person-deepseek-v4-1-flash-261017", itemID: "", want: "deepseek-v4-flash"},
		{name: "带日期后缀的 pro", key: "person-deepseek-v4-pro-ga-260813", itemID: "", want: "deepseek-v4-pro"},
		{name: "高速档映射到既有快速别名", key: "person-kimi-k3-1-pro-highspeed-261111", itemID: "", want: "kimi-k3.1-pro-fast"},
		{name: "glm 点位保持", key: "person-glm-5-3-flash-261111", itemID: "", want: "glm-5.3-flash"},
		{name: "未知新模型按键派生", key: "person-seed-3-0-pro-261201", itemID: "88", want: "seed-3-0-pro"},
		{name: "数字键带后缀不被误判为纯数字", key: "9-abc", itemID: "77", want: "9-abc"},
		{name: "纯数字键且无展示名时回退 item_id", key: "987654", itemID: "77", want: "doubao-77"},
		{name: "豆包 2.1 Pro（回退 item_id）", key: "987654", itemID: "77", want: "doubao-77"},
		{name: "Seed 3.0 Pro", key: "987654", itemID: "77", want: "seed-3.0-pro"},
	}
	for _, c := range cases {
		if got := stableCatalogModelID(c.key, c.itemID, c.name); got != c.want {
			t.Errorf("%s：期望 %q，实际 %q", c.name, c.want, got)
		}
	}
}

// TestStableCatalogModelIDFallbackChain 校验派生链路的兜底顺序。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，防止菜单新模型无名字可用。
func TestStableCatalogModelIDFallbackChain(t *testing.T) {
	// 1. 纯数字键无展示名、有 item_id：必须仍然产出可用别名。
	if got := stableCatalogModelID("42", "item-abc", ""); got != "doubao-item-abc" {
		t.Errorf("数字键应回退 item_id，期望 doubao-item-abc，实际 %q", got)
	}
	// 2. 中文展示名压不出 ASCII slug 时，同样回退 item_id。
	if got := stableCatalogModelID("42", "item-cn", "豆包新模型"); got != "doubao-item-cn" {
		t.Errorf("中文名应回退 item_id，期望 doubao-item-cn，实际 %q", got)
	}
	// 3. 三项皆空时必须返回空串，交由调用方跳过该条目。
	if got := stableCatalogModelID("", "", ""); got != "" {
		t.Errorf("空模型键应返回空串，实际 %q", got)
	}
}

// TestCatalogDateSuffix 校验日期后缀的剥离与版本提取。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，稳定 ID 依赖此归一。
func TestCatalogDateSuffix(t *testing.T) {
	cases := []struct {
		key     string
		wantKey string
		wantVer string
	}{
		{"person-glm-5-4-261111", "glm-5-4", "261111"},
		{"person-deepseek-v4-1-flash-20260101", "deepseek-v4-1-flash", "20260101"},
		{"glm-5-4", "glm-5-4", ""},
		{"PERSON-GLM-5-4-261111", "glm-5-4", "261111"},
	}
	for _, c := range cases {
		if got := normalizeCatalogKey(c.key); got != c.wantKey {
			t.Errorf("%s 归一后应为 %q，实际 %q", c.key, c.wantKey, got)
		}
		if got := catalogKeyVersion(c.key); got != c.wantVer {
			t.Errorf("%s 版本应为 %q，实际 %q", c.key, c.wantVer, got)
		}
	}
}

// TestCatalogEffortConfigKeepsDefaultWithoutOptionList 校验旧版菜单的默认档位不被丢弃。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，回归 default_level 丢失缺陷。
func TestCatalogEffortConfigKeepsDefaultWithoutOptionList(t *testing.T) {
	levels, names, def := catalogEffortConfig(&catalogReasoningConfig{DefaultLevel: 5})
	if len(levels) != 0 || len(names) != 0 {
		t.Errorf("无档位表时不应虚构档位：levels=%v names=%v", levels, names)
	}
	if def != 5 {
		t.Errorf("默认档位应为 5，实际 %d", def)
	}
	if got := catalogThinking(levels, names); got != nil {
		t.Errorf("无档位表时宿主思考声明应为 nil，实际 %+v", got)
	}
}

// TestCatalogEffortConfigNormalizes 校验新版档位表的去重、升序与名称映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，锁定档位归一。
func TestCatalogEffortConfigNormalizes(t *testing.T) {
	config := &catalogReasoningConfig{
		DefaultLevel: 5,
		OptionList: []catalogEffortLevel{
			{Level: 5, Name: "高"},
			{Level: 3, Name: "低"},
			{Level: 5, Name: "重复档"},
			{Level: 0, Name: "非法档"},
		},
	}
	levels, names, def := catalogEffortConfig(config)
	if len(levels) != 2 || levels[0] != 3 || levels[1] != 5 {
		t.Fatalf("档位应升序去重为 [3 5]，实际 %v", levels)
	}
	if def != 5 {
		t.Errorf("默认档位应保持 5，实际 %d", def)
	}
	if names[3] != "low" || names[5] != "high" {
		t.Errorf("档位名应为 low/high，实际 %v", names)
	}
	thinking := catalogThinking(levels, names)
	if thinking == nil || len(thinking.Levels) != 2 || thinking.Levels[0] != "low" {
		t.Errorf("宿主思考档位应为 [low high]，实际 %+v", thinking)
	}

	// 默认档位不在表内时收敛到最低档，避免上游拒参。
	levels, _, def = catalogEffortConfig(&catalogReasoningConfig{
		DefaultLevel: 7,
		OptionList:   []catalogEffortLevel{{Level: 3}, {Level: 4}},
	})
	if def != 3 {
		t.Errorf("越界默认档位应收敛到 3，实际 %d（levels=%v）", def, levels)
	}
}

// TestWorkAliasesFromMenuUsesStableID 校验菜单条目走稳定 ID 并带上档位表。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，锁定菜单到目录的完整映射。
func TestWorkAliasesFromMenuUsesStableID(t *testing.T) {
	menu := map[string]any{"mode_list": map[string]any{"item_list": []any{
		map[string]any{"agent_mode": 1, "mode_id": "3", "model_list": map[string]any{"item_list": []any{
			map[string]any{
				"model_item_key":         "person-deepseek-v4-1-flash-261017",
				"item_id":               "31",
				"name":                  "DeepSeek V4.1 Flash",
				"sub_title_name":        "速度快、额度低",
				"model_extra_params":    map[string]any{"memory_profile": "300k_230", "total_window_size": "300000"},
				"reasoning_effort_config": map[string]any{"default_level": 5, "option_list": []any{
					map[string]any{"level": 3, "name": "低"},
					map[string]any{"level": 5, "name": "高"},
				}},
			},
			map[string]any{"model_item_key": "person-locked-model", "name": "付费模型", "subscribe_config": map[string]any{"need_upgrade": true}},
			map[string]any{"model_item_key": "person-deepseek-v4-1-flash-260101", "name": "DeepSeek V4.1 Flash 旧版"},
		}}},
	}}}
	raw, errMarshal := json.Marshal(map[string]any{
		"code": 0,
		"data": map[string]any{"entry_list": []any{
			map[string]any{"active_switch_conf": map[string]any{"use_menu_conf_v2": true, "menu_conf_v2": menu}},
		}},
	})
	if errMarshal != nil {
		t.Fatalf("夹具构造失败：%v", errMarshal)
	}
	var resp workBriefResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("样例应为合法响应：%v", err)
	}
	aliases := workAliasesFromMenu(resp)
	if len(aliases) != 1 {
		t.Fatalf("需升级与同 ID 重复都应被过滤，实际 %d 条：%+v", len(aliases), aliases)
	}
	alias := aliases[0]
	if alias.ID != "deepseek-v4-flash" {
		t.Errorf("ID 应保持契约值 deepseek-v4-flash，实际 %q", alias.ID)
	}
	if alias.Version != "261017" {
		t.Errorf("版本应取较新日期 261017，实际 %q", alias.Version)
	}
	if alias.Description != "速度快、额度低" {
		t.Errorf("说明应取副标题，实际 %q", alias.Description)
	}
	if alias.ReasoningEffort != "5" {
		t.Errorf("推理档位应为 5，实际 %q", alias.ReasoningEffort)
	}
	if len(alias.EffortLevels) != 2 {
		t.Errorf("档位表应带出 2 档，实际 %v", alias.EffortLevels)
	}
}

// TestCachedWorkModelsCachesFailure 校验失败负缓存：短时间内的重复刷新不再打上游。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，避免宿主轮询把上游打爆。
func TestCachedWorkModelsCachesFailure(t *testing.T) {
	resetWorkModelCache()
	defer resetWorkModelCache()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL+workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL+workModelDiscoveryPath)()

	sa := workTestAccount()
	if _, err := cachedWorkModels(sa, false); err == nil {
		t.Fatal("上游 500 时应返回错误")
	}
	first := atomic.LoadInt32(&hits)
	if first == 0 {
		t.Fatal("首次刷新应真实请求上游")
	}

	// 1. 负缓存内的第二次刷新必须零请求。
	if _, err := cachedWorkModels(sa, false); err == nil {
		t.Fatal("负缓存内仍应返回同一错误")
	}
	if got := atomic.LoadInt32(&hits); got != first {
		t.Errorf("负缓存内不应再打上游，请求数 %d -> %d", first, got)
	}

	// 2. force 必须绕过负缓存，用户主动刷新要能重试。
	if _, err := cachedWorkModels(sa, true); err == nil {
		t.Fatal("强制刷新仍应返回错误")
	}
	if got := atomic.LoadInt32(&hits); got <= first {
		t.Errorf("强制刷新应重新请求上游，实际请求数未增加：%d", got)
	}
}

// TestCachedWorkModelsSingleFlight 校验并发刷新只打一次上游。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，锁定单飞语义。
func TestCachedWorkModelsSingleFlight(t *testing.T) {
	resetWorkModelCache()
	defer resetWorkModelCache()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(120 * time.Millisecond)
		switch r.URL.Path {
		case workLaunchPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"assistant_bot_id":7338286299411103781}}`))
		case workModelDiscoveryPath:
			_, _ = w.Write([]byte(workMenuFixture))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL+workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL+workModelDiscoveryPath)()

	sa := workTestAccount()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := 0; i < len(errs); i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = cachedWorkModels(sa, false)
		}(i)
	}
	wg.Wait()

	for idx, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发刷新失败：%v", idx, err)
		}
	}
	// 启动端点 + 菜单端点各一次：并发只放行一个刷新。
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("单飞后上游请求应为 2 次（launch+brief），实际 %d", got)
	}
}

// TestWorkModelsStoreFailureKeepsOldCache 校验刷新失败不清空既有成功目录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 19:20:00；改动原因：新增，旧目录比空目录更有用。
func TestWorkModelsStoreFailureKeepsOldCache(t *testing.T) {
	resetWorkModelCache()
	defer resetWorkModelCache()

	sa := workTestAccount()
	workModelsStoreFetch(sa.AuthID, []modelAlias{{ID: "glm-5.4", ModelItemKey: "person-glm-5-4"}}, nil)
	workModelsStoreFetch(sa.AuthID, nil, errors.New("上游超时"))

	if got := workModelsSnapshot(); len(got) != 1 || got[0].ID != "glm-5.4" {
		t.Errorf("失败刷新不应清空旧目录，实际 %+v", got)
	}
	if err := workModelsRecentFailure(sa.AuthID, false); err == nil {
		t.Error("失败应写入负缓存")
	}
	// 单飞标记必须被释放，否则后续刷新会永久阻塞。
	if _, err := cachedWorkModels(sa, false); err == nil || !strings.Contains(err.Error(), "上游超时") {
		t.Errorf("负缓存内应原样返回上游错误，实际 %v", err)
	}
	if workAliasCache.inflight != nil {
		t.Error("单飞标记应已释放")
	}
}
