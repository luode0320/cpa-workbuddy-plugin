package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖 CYCLE-04 的四个行为：目录缓存按账号分桶、无缓存时实时拉取、
// 未投放账号排除、排除后可用账号不足时回滚为只告警不排除。
//
// 文件放在 test/doubao/ 下由 scripts/cgo-shim-build.py 镜像进 doubao 目录执行：
// 根目录 test/ 之外的 *_test.go 会被 pre_commit_gate.sh 第 4 步阻断。
//
// 夹具自给自足：本文件不引用 doubao/ 下既有测试文件的任何辅助函数，
// 账号、Cookie 头、调度响应解码都在本文件内自带。理由与 CYCLE-01 的
// 6-review 一致：镜像脚本只复制 test/doubao/ 下的文件，被测包自身的测试
// 文件随时可能被改写或移除，跨文件引用会把测试资产绑死在别人的内部符号上。

// workModelTestCookieHeader 是本文件自带的测试 Cookie 头。
//
// 值为假数据，只用于让上游请求带上完整形态的 Cookie，不指向任何真实登录态。
const workModelTestCookieHeader = "flow_cur_user_sec_id=test_sec_user_handle_value; sessionid=test_session_value; ttwid=test_ttwid_value; s_v_web_id=verify_testdev_xk2DPzRL_IIpP_40qz_97pL_Aqr8m7CPUnXS"

// workModelTestAccount 构造一份带指定账号标识的工作模式测试账号。
//
// 账号标识必须可区分：分桶用例要证明两个账号的目录互不覆盖。
// [参数] authID: 账号标识后缀。
// [返回] 账号指针。
// 最近修改时间：2026-12-17 17:00:00；改动原因：新增，分桶用例夹具。
func workModelTestAccount(authID string) *StoredAuth {
	return &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       doubaoAuthFilePrefix + authID,
		CookieHeader: workModelTestCookieHeader,
		BotID:        defaultBotID,
		DeviceID:     "7300000000000000001",
		WebID:        "7300000000000000002",
		SVWebID:      "7300000000000000003",
	}
}

// workModelMenuFixture 是一份工作模式菜单响应样例，含两条模型。
const workModelMenuFixture = `{"code":0,"data":{"entry_list":[{"active_switch_conf":{"use_menu_conf_v2":true,` +
	`"menu_conf_v2":{"mode_list":{"item_list":[{"agent_mode":1,"mode_id":"3","model_list":{"item_list":[` +
	`{"model_item_key":"person-glm-5-4","name":"GLM 5.4","model_extra_params":{"memory_profile":"300k_230","total_window_size":"300000"},"reasoning_effort_config":{"default_level":5}},` +
	`{"model_item_key":"person-qwen4-max","name":"Qwen 4 Max","model_extra_params":{"memory_profile":"300k_230","total_window_size":"300000"},"reasoning_effort_config":{"default_level":5}}` +
	`]}},{"agent_mode":2,"mode_id":"1","model_list":{"item_list":[{"model_item_key":"0","name":"快速"}]}}]}}}}]}}`

// resetWorkModelState 复位目录缓存与未投放观测表。
//
// 两张表都是包级状态，用例之间必须互不污染。观测表由测试侧直接复位，
// 生产代码不为测试保留专用入口。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 17:00:00；改动原因：新增，用例隔离。
func resetWorkModelState() {
	resetWorkModelCache()
	workModelUnassignedMu.Lock()
	workModelUnassignedState = map[string]workModelUnassignedEntry{}
	workModelUnassignedMu.Unlock()
}

// withWorkModelExcludeEnabled 临时打开未投放排除开关，返回恢复函数。
//
// 开关默认关闭：本轮没有未投放账号占比的真实数据（计划 GAP-D-001）。
// [参数] t: 测试句柄；enabled: 是否打开。
// [返回] 恢复函数。
// 最近修改时间：2026-12-17 17:00:00；改动原因：新增，用例可控开关。
func withWorkModelExcludeEnabled(t *testing.T, enabled bool) func() {
	t.Helper()
	prev, had := os.LookupEnv(workModelUnassignedEnv)
	if enabled {
		if err := os.Setenv(workModelUnassignedEnv, "1"); err != nil {
			t.Fatalf("设置环境变量失败：%v", err)
		}
	} else {
		if err := os.Unsetenv(workModelUnassignedEnv); err != nil {
			t.Fatalf("清除环境变量失败：%v", err)
		}
	}
	return func() {
		if had {
			_ = os.Setenv(workModelUnassignedEnv, prev)
			return
		}
		_ = os.Unsetenv(workModelUnassignedEnv)
	}
}

// decodeWorkModelSchedulerPick 解码调度响应信封。
//
// [参数] t: 测试上下文；raw: 调度响应字节。
// [返回] 调度结果。
// 最近修改时间：2026-12-17 18:10:00；改动原因：新增，自给自足的调度响应解码。
func decodeWorkModelSchedulerPick(t *testing.T, raw []byte) pluginapi.SchedulerPickResponse {
	t.Helper()
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		t.Fatalf("解析调度信封失败：%v", errUnmarshal)
	}
	if !env.OK {
		t.Fatalf("调度响应应为成功信封：%s", raw)
	}
	var resp pluginapi.SchedulerPickResponse
	if errUnmarshal := json.Unmarshal(env.Result, &resp); errUnmarshal != nil {
		t.Fatalf("解析调度结果失败：%v", errUnmarshal)
	}
	return resp
}

// TestWorkModelCachePerAccount 校验两个账号的目录缓存互不覆盖。
//
// 修复前的实现只有一份全局缓存：后拉取的账号会覆盖前一个账号的目录，
// 于是账号甲再取缓存时拿到的是账号乙的目录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，TEST-19 按账号分桶。
func TestWorkModelCachePerAccount(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case workLaunchPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"assistant_bot_id":7338286299411103781}}`))
		case workModelDiscoveryPath:
			_, _ = w.Write([]byte(workModelMenuFixture))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL + workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL + workModelDiscoveryPath)()

	alpha := workModelTestAccount("bucketalpha")
	beta := workModelTestAccount("bucketbeta")

	// 1. 账号甲先拉取，目录落到甲的桶里。
	alphaCatalog, errAlpha := cachedWorkModels(alpha, false)
	if errAlpha != nil {
		t.Fatalf("账号甲拉取应成功：%v", errAlpha)
	}
	if len(alphaCatalog) != 2 {
		t.Fatalf("账号甲目录应有 2 条模型，实际 %d：%+v", len(alphaCatalog), alphaCatalog)
	}

	// 2. 账号乙再拉取：不得覆盖账号甲的目录。
	betaCatalog, errBeta := cachedWorkModels(beta, false)
	if errBeta != nil {
		t.Fatalf("账号乙拉取应成功：%v", errBeta)
	}
	if len(betaCatalog) != 2 {
		t.Fatalf("账号乙目录应有 2 条模型，实际 %d：%+v", len(betaCatalog), betaCatalog)
	}

	// 3. 账号甲再取缓存：必须还是账号甲自己的目录。
	alphaAgain, ok := workModelsCached(alpha.AuthID, false)
	if !ok {
		t.Fatal("账号甲的目录缓存应命中")
	}
	if len(alphaAgain) != 2 {
		t.Fatalf("账号甲目录应有 2 条模型，实际 %d：%+v", len(alphaAgain), alphaAgain)
	}

	// 4. 两个桶各自完整：按桶键读取，两份目录都在。
	workAliasCache.mu.Lock()
	bucketCount := len(workAliasCache.buckets)
	workAliasCache.mu.Unlock()
	if bucketCount != 2 {
		t.Fatalf("应有两个账号桶，实际 %d", bucketCount)
	}

	// 5. 宿主可见的合并视图仍然包含全部模型键：分桶只改缓存结构，不改目录语义。
	merged := workModelsSnapshot()
	if len(merged) != 2 {
		t.Fatalf("合并视图应含 2 条唯一模型，实际 %d：%+v", len(merged), merged)
	}
}

// TestWorkModelCacheMissFetch 校验当前账号无缓存时实时拉取。
//
// 分桶后「缓存命中」的判据是「该账号有没有自己的目录」，不是「全局有没有目录」。
// 修复前账号甲先拉过目录，账号乙就再也走不到实时拉取（缓存里存着别人的目录）。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，TEST-20 无缓存实时拉取。
func TestWorkModelCacheMissFetch(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case workLaunchPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"assistant_bot_id":7338286299411103781}}`))
		case workModelDiscoveryPath:
			_, _ = w.Write([]byte(workModelMenuFixture))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL + workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL + workModelDiscoveryPath)()

	alpha := workModelTestAccount("missalpha")
	beta := workModelTestAccount("missbeta")

	// 1. 账号甲拉取，真实打上游（启动 + 菜单共 2 次）。
	if _, err := cachedWorkModels(alpha, false); err != nil {
		t.Fatalf("账号甲拉取应成功：%v", err)
	}
	firstHits := atomic.LoadInt32(&hits)
	if firstHits != 2 {
		t.Fatalf("账号甲首次拉取应打 2 次上游，实际 %d", firstHits)
	}

	// 2. 账号甲再取：命中自己的桶，不再打上游。
	if _, err := cachedWorkModels(alpha, false); err != nil {
		t.Fatalf("账号甲二次拉取应命中缓存：%v", err)
	}
	if got := atomic.LoadInt32(&hits); got != firstHits {
		t.Fatalf("账号甲命中缓存后不应再打上游，请求数 %d -> %d", firstHits, got)
	}

	// 3. 账号乙没有自己的缓存：必须实时拉取，不能复用账号甲的目录。
	betaCatalog, err := cachedWorkModels(beta, false)
	if err != nil {
		t.Fatalf("账号乙应实时拉取：%v", err)
	}
	if got := atomic.LoadInt32(&hits); got != firstHits+2 {
		t.Fatalf("账号乙应重新打 2 次上游，实际请求数 %d（此前 %d）", got, firstHits)
	}
	if len(betaCatalog) != 2 {
		t.Fatalf("账号乙目录应有 2 条模型，实际 %d：%+v", len(betaCatalog), betaCatalog)
	}
}

// TestWorkModelSingleFlightPerAccount 校验同账号并发只打一次上游。
//
// 单飞按账号分桶：同一账号的并发刷新只放一个请求出去。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，分桶后的单飞语义。
func TestWorkModelSingleFlightPerAccount(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(120 * time.Millisecond)
		switch r.URL.Path {
		case workLaunchPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"assistant_bot_id":7338286299411103781}}`))
		case workModelDiscoveryPath:
			_, _ = w.Write([]byte(workModelMenuFixture))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL + workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL + workModelDiscoveryPath)()

	alpha := workModelTestAccount("flightalpha")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := 0; i < len(errs); i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = cachedWorkModels(alpha, false)
		}(i)
	}
	wg.Wait()

	for idx, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发刷新失败：%v", idx, err)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("单飞后上游请求应为 2 次（launch+brief），实际 %d", got)
	}
}

// TestWorkModelCrossAccountConcurrency 校验两个账号的并发刷新互不阻塞。
//
// 修复前是全局单飞：一个账号在刷新时，另一个账号只能等它落缓存才轮到自己，
// 账号多时会把目录刷新串成一条队列。这里用「两个账号的请求同时在途」证明
// 各自的通道互相独立。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 18:10:00；改动原因：新增，MUT-D8 的捕获用例。
func TestWorkModelCrossAccountConcurrency(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	// 并发峰值计数：两个账号的请求同时在途时，峰值必须达到 2。
	var inflight int32
	var peak int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&inflight, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if current <= old || atomic.CompareAndSwapInt32(&peak, old, current) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
		atomic.AddInt32(&inflight, -1)
		switch r.URL.Path {
		case workLaunchPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"assistant_bot_id":7338286299411103781}}`))
		case workModelDiscoveryPath:
			_, _ = w.Write([]byte(workModelMenuFixture))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer swapWorkLaunchEndpoint(server.URL + workLaunchPath)()
	defer swapWorkBriefEndpoint(server.URL + workModelDiscoveryPath)()

	alpha := workModelTestAccount("crossalpha")
	beta := workModelTestAccount("crossbeta")

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, sa := range []*StoredAuth{alpha, beta} {
		wg.Add(1)
		go func(idx int, account *StoredAuth) {
			defer wg.Done()
			_, errs[idx] = cachedWorkModels(account, false)
		}(i, sa)
	}
	wg.Wait()

	for idx, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个账号刷新失败：%v", idx, err)
		}
	}
	if got := atomic.LoadInt32(&peak); got < 2 {
		t.Fatalf("两个账号的刷新应同时在途，峰值在途数应达到 2，实际 %d", got)
	}
}

// TestWorkModelMergedViewKeepsCatalogue 校验分桶后宿主目录语义不变。
//
// allAliases 的合并语义（静态优先、动态只补静态未收录的模型键）不能因分桶而改变。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，目录合并语义回归。
func TestWorkModelMergedViewKeepsCatalogue(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	staticSize := len(capabilityAliases) + len(workModelAliases)
	if got := len(allAliases()); got != staticSize {
		t.Fatalf("无缓存时目录应等于静态条目数 %d，实际 %d", staticSize, got)
	}

	// 注入一个全新模型键：目录应补充且只补充这一条。
	workAliasCache.mu.Lock()
	workAliasCache.aliases = []modelAlias{
		{ID: "glm-5.4", ModelItemKey: "person-glm-5-4"},
		{ID: "brand-new-model", ModelItemKey: "person-brand-new"},
	}
	workAliasCache.mu.Unlock()

	got := allAliases()
	if len(got) != staticSize+1 {
		t.Fatalf("应只补充 1 条新模型，实际 %d（基线 %d）", len(got), staticSize)
	}
	found := false
	for _, alias := range got {
		if alias.ModelItemKey == "person-brand-new" {
			found = true
		}
	}
	if !found {
		t.Error("应包含动态补充的新模型")
	}
}

// TestWorkModelUnassignedFromError 校验业务码从上游错误里正确取出。
//
// 只有带业务码的 upstreamError 才构成「未投放」判定，其它错误不记；
// 技能管线的 -1 说的是另一条上游通道的事，不进工作模式观测表。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，观测接线回归。
// 最近修改时间：2026-12-17 18:10:00；改动原因：补充工作模式作用域断言。
func TestWorkModelUnassignedFromError(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	sa := workModelTestAccount("unassignederr")
	workMode := generationMode{Kind: "text", ModelItemKey: "person-glm-5-4", WorkMode: true}
	skillMode := generationMode{Kind: "text", Skill: skillVideoGen}

	// 1. 工作模式下的业务码 -1：应记入未投放观测。
	noteWorkModelUnassignedFromError(sa, workMode, &upstreamError{Code: workModelUnassignedCode, Message: "未投放"}, time.Now())
	if len(workModelUnassignedAccounts()) != 1 {
		t.Fatalf("工作模式的 -1 应被记录，实际 %d 条", len(workModelUnassignedAccounts()))
	}

	// 2. 其它业务码：不记。
	noteWorkModelUnassignedFromError(sa, workMode, &upstreamError{Code: 710022004, Message: "人机验证"}, time.Now())
	if got := len(workModelUnassignedAccounts()); got != 1 {
		t.Fatalf("只有账号甲应被记录，实际 %d 条", got)
	}

	// 3. 非上游错误：不记。
	noteWorkModelUnassignedFromError(sa, workMode, os.ErrDeadlineExceeded, time.Now())
	if got := len(workModelUnassignedAccounts()); got != 1 {
		t.Fatalf("非上游错误不应改变记录，实际 %d 条", got)
	}

	// 4. 技能管线的 -1：不记。工作模式通道与技能通道互不相干，
	//    把技能管线的 -1 记进工作模式观测表会误伤该账号的工作模式通道。
	other := workModelTestAccount("unassignedskill")
	noteWorkModelUnassignedFromError(other, skillMode, &upstreamError{Code: workModelUnassignedCode, Message: "技能管线违规"}, time.Now())
	if got := len(workModelUnassignedAccounts()); got != 1 {
		t.Fatalf("技能管线的 -1 不应进入工作模式观测表，实际 %d 条", got)
	}
}

// TestWorkModelUnassignedRatio 校验占比统计口径。
//
// 分子分母都是候选池交集口径：观测表里残留的、不在候选池中的账号不计入。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，占比统计回归。
// 最近修改时间：2026-12-17 18:10:00；改动原因：改为交集口径断言。
func TestWorkModelUnassignedRatio(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	if got := workModelUnassignedRatio(nil); got != 0 {
		t.Fatalf("候选池为空时占比应为 0，实际 %v", got)
	}

	pool := []string{"doubao-ratioa", "doubao-ratiob", "doubao-ratioc", "doubao-ratiod"}
	noteWorkModelUnassigned("doubao-ratioa", workModelUnassignedCode, time.Now())
	if got := workModelUnassignedRatio(pool); got != 0.25 {
		t.Fatalf("占比应为 0.25，实际 %v", got)
	}
	noteWorkModelUnassigned("doubao-ratiob", workModelUnassignedCode, time.Now())
	if got := workModelUnassignedRatio(pool); got != 0.5 {
		t.Fatalf("占比应为 0.5，实际 %v", got)
	}

	// 观测表里的账号不在候选池中：不计入分子，占比不受影响。
	noteWorkModelUnassigned("doubao-notincandidate", workModelUnassignedCode, time.Now())
	if got := workModelUnassignedRatio(pool); got != 0.5 {
		t.Fatalf("候选池外的账号不应计入分子，占比应为 0.5，实际 %v", got)
	}
}

// TestWorkModelUnassignedWindowExpiry 校验观测窗口过期后旧命中不再生效。
//
// 观测是时间敏感的：上游补投或改版之后，旧命中不该继续把账号永久排除。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 18:10:00；改动原因：新增，观测窗口过期回归。
func TestWorkModelUnassignedWindowExpiry(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	// 1. 窗口内命中：账号进清单。
	noteWorkModelUnassigned("doubao-window", workModelUnassignedCode, time.Now())
	if got := len(workModelUnassignedAccounts()); got != 1 {
		t.Fatalf("窗口内命中应被记录，实际 %d 条", got)
	}

	// 2. 把命中时刻挪到窗口之外：旧命中不再生效。
	workModelUnassignedMu.Lock()
	entry := workModelUnassignedState["doubao-window"]
	entry.updatedAt = time.Now().Add(-workModelUnassignedWindow - time.Minute)
	workModelUnassignedState["doubao-window"] = entry
	workModelUnassignedMu.Unlock()

	if got := len(workModelUnassignedAccounts()); got != 0 {
		t.Fatalf("窗口外的旧命中应失效，实际 %d 条", got)
	}
}

// TestWorkModelBucketKeyNormalizes 校验桶键归一化。
//
// 宿主侧候选 ID 带 .json 后缀、本地账号标识不带，不归一化会把同一账号拆成两个桶。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，桶键归一化回归。
func TestWorkModelBucketKeyNormalizes(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	alpha := workModelTestAccount("normalpha")
	// 写入时用宿主形态（带 .json 后缀），读取时用本地形态，两者必须命中同一个桶。
	workModelsStoreFetch(alpha.AuthID+".json", []modelAlias{{ID: "glm-5.4", ModelItemKey: "person-glm-5-4"}}, nil)
	if _, ok := workModelsCached(alpha.AuthID, false); !ok {
		t.Fatal("宿主形态与本地形态应命中同一个桶")
	}

	workAliasCache.mu.Lock()
	bucketCount := len(workAliasCache.buckets)
	workAliasCache.mu.Unlock()
	if bucketCount != 1 {
		t.Fatalf("归一化后应只有一个桶，实际 %d", bucketCount)
	}
}

// TestWorkModelMergedViewIsStable 校验合并视图顺序稳定。
//
// 合并视图按账号键排序后合并，宿主看到的目录不会因为 map 遍历顺序随机而抖动。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，合并视图稳定性回归。
func TestWorkModelMergedViewIsStable(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	workModelsStoreFetch("doubao-zulu", []modelAlias{{ID: "zulu-model", ModelItemKey: "person-zulu"}}, nil)
	workModelsStoreFetch("doubao-alpha", []modelAlias{{ID: "alpha-model", ModelItemKey: "person-alpha"}}, nil)

	first := workModelsSnapshot()
	if len(first) != 2 {
		t.Fatalf("合并视图应有 2 条，实际 %d", len(first))
	}
	for i := 0; i < 5; i++ {
		again := workModelsSnapshot()
		if len(again) != len(first) {
			t.Fatalf("合并视图长度应稳定，实际 %d -> %d", len(first), len(again))
		}
		for idx := range first {
			if again[idx].ID != first[idx].ID {
				t.Fatalf("合并视图顺序应稳定，第 %d 条 %q -> %q", idx, first[idx].ID, again[idx].ID)
			}
		}
	}
}

// TestWorkModelStoreFetchKeepsBucketOnFailure 校验失败刷新不清空既有桶内容。
//
// 失败不清空旧目录：旧目录仍可用，比空目录强。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，失败保留旧目录的回归。
func TestWorkModelStoreFetchKeepsBucketOnFailure(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	sa := workModelTestAccount("keepbucket")
	workModelsStoreFetch(sa.AuthID, []modelAlias{{ID: "glm-5.4", ModelItemKey: "person-glm-5-4"}}, nil)
	workModelsStoreFetch(sa.AuthID, nil, &upstreamError{Code: 500, Message: "上游超时"})

	cached, ok := workModelsCached(sa.AuthID, false)
	if !ok {
		t.Fatal("失败刷新不应清空既有目录")
	}
	if len(cached) != 1 || cached[0].ID != "glm-5.4" {
		t.Fatalf("旧目录应保留，实际 %+v", cached)
	}
	if err := workModelsRecentFailure(sa.AuthID, false); err == nil {
		t.Error("失败应写入负缓存")
	}
	if workAliasCache.inflight != nil {
		t.Error("单飞标记应已释放")
	}
}

// TestWorkModelUnassignedJSONRoundTrip 校验观测记录不依赖 JSON 编解码。
//
// 观测表是纯内存结构，序列化往返不应改变判定结果。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，观测载体稳定性回归。
func TestWorkModelUnassignedJSONRoundTrip(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()

	noteWorkModelUnassigned("doubao-json", workModelUnassignedCode, time.Now())
	raw, err := json.Marshal(workModelUnassignedAccounts())
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	var decoded []string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("反序列化失败：%v", err)
	}
	if len(decoded) != 1 || decoded[0] != "doubao-json" {
		t.Fatalf("账号清单应稳定，实际 %v", decoded)
	}
}

// TestWorkModelExcludeUnassigned 校验未投放账号不进工作模式候选集。
//
// 走真实调度路径 handleSchedulerPick：宿主下发候选集，插件应剔除被判为
// 未投放的账号并只返回剩下的那个。这是对「排除动作」的端到端断言，
// 不是对内部判据函数的复刻。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，TEST-21 未投放账号排除。
// 最近修改时间：2026-12-17 18:10:00；改动原因：改为真实调度路径断言。
func TestWorkModelExcludeUnassigned(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()
	defer withWorkModelExcludeEnabled(t, true)()

	// 1. 账号甲被上游判为未投放。
	noteWorkModelUnassigned("doubao-excludeda", workModelUnassignedCode, time.Now())

	// 2. 宿主下发两个候选：甲（未投放）与乙（健康）。
	raw, errMarshal := json.Marshal(pluginapi.SchedulerPickRequest{
		Model: "doubao/deepseek-v4-flash",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "doubao-excludeda", Provider: providerName},
			{ID: "doubao-healthyb", Provider: providerName},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造调度请求失败：%v", errMarshal)
	}

	// 3. 调度应选中健康账号乙，未投放账号甲不进候选集。
	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	resp := decodeWorkModelSchedulerPick(t, out)
	if !resp.Handled {
		t.Fatal("有可用账号时调度应给出决策")
	}
	if resp.AuthID != "doubao-healthyb" {
		t.Fatalf("应选中健康账号 doubao-healthyb，实际 %q", resp.AuthID)
	}
}

// TestWorkModelExcludeRollback 校验排除后可用账号不足时回滚为只告警不排除。
//
// 占比过高说明判定口径可能失灵（上游改版、投放策略调整），此时排除会把
// 候选池清空，风险大于收益，必须回滚。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，TEST-22 排除回滚分支。
// 最近修改时间：2026-12-17 18:10:00；改动原因：改为真实调度路径断言。
func TestWorkModelExcludeRollback(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()
	defer withWorkModelExcludeEnabled(t, true)()

	// 1. 候选池里两个账号都被判为未投放：占比 2/2 超过阈值。
	noteWorkModelUnassigned("doubao-rollbacka", workModelUnassignedCode, time.Now())
	noteWorkModelUnassigned("doubao-rollbackb", workModelUnassignedCode, time.Now())

	raw, errMarshal := json.Marshal(pluginapi.SchedulerPickRequest{
		Model: "doubao/deepseek-v4-flash",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "doubao-rollbacka", Provider: providerName},
			{ID: "doubao-rollbackb", Provider: providerName},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造调度请求失败：%v", errMarshal)
	}

	// 2. 占比超阈值：回滚为只告警不排除，候选集保持原样。
	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	resp := decodeWorkModelSchedulerPick(t, out)
	if !resp.Handled {
		t.Fatal("回滚后候选集仍可用，调度应给出决策")
	}
	if resp.AuthID != "doubao-rollbacka" && resp.AuthID != "doubao-rollbackb" {
		t.Fatalf("回滚后应保留原候选集，实际选中 %q", resp.AuthID)
	}

	// 3. 观测事实保留：账号仍被判为未投放，只是不再被排除。
	if got := len(workModelUnassignedAccounts()); got != 2 {
		t.Fatalf("观测事实应保留，实际 %d 条", got)
	}
	if excluded := workModelExcludedAccounts([]string{"doubao-rollbacka", "doubao-rollbackb"}); len(excluded) != 0 {
		t.Fatalf("回滚后排除清单应为空，实际 %v", excluded)
	}
}

// TestWorkModelExcludeSwitchOff 校验开关关闭时不排除任何账号。
//
// 默认关闭是本轮的底线：未投放占比没有真实数据，排除动作不能默认生效。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 17:05:00；改动原因：新增，关闭开关的默认行为。
// 最近修改时间：2026-12-17 18:10:00；改动原因：改为真实调度路径断言。
func TestWorkModelExcludeSwitchOff(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()
	defer withWorkModelExcludeEnabled(t, false)()

	noteWorkModelUnassigned("doubao-switchoff", workModelUnassignedCode, time.Now())

	raw, errMarshal := json.Marshal(pluginapi.SchedulerPickRequest{
		Model: "doubao/deepseek-v4-flash",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "doubao-switchoff", Provider: providerName},
			{ID: "doubao-healthyb", Provider: providerName},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造调度请求失败：%v", errMarshal)
	}

	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	resp := decodeWorkModelSchedulerPick(t, out)
	if !resp.Handled {
		t.Fatal("开关关闭时不应排除任何账号，调度应给出决策")
	}
	// 开关关闭时未投放账号仍可被选中：候选集保持原样。
	if resp.AuthID != "doubao-switchoff" && resp.AuthID != "doubao-healthyb" {
		t.Fatalf("开关关闭时应保留原候选集，实际选中 %q", resp.AuthID)
	}
	if excluded := workModelExcludedAccounts([]string{"doubao-switchoff", "doubao-healthyb"}); len(excluded) != 0 {
		t.Fatalf("开关关闭时排除清单应为空，实际 %v", excluded)
	}
}

// TestWorkModelExcludeSkipsSkillMode 校验技能管线请求不做未投放排除。
//
// 业务码 -1 说的是「工作模式通道未被投放」，技能管线（agent_mode=2）走的是
// 另一条上游通道。对技能管线请求排除会误伤同账号可用的工作模式通道。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 18:10:00；改动原因：新增，工作模式作用域断言。
func TestWorkModelExcludeSkipsSkillMode(t *testing.T) {
	resetWorkModelState()
	defer resetWorkModelState()
	defer withWorkModelExcludeEnabled(t, true)()

	noteWorkModelUnassigned("doubao-skillmode", workModelUnassignedCode, time.Now())

	// 1. 固定承载计数：让「不排除时」的选号结果确定地落在未投放账号上。
	//
	//    承载次数最少的账号会被选中。健康账号记一次承载，未投放账号不记，
	//    于是不排除时必定选中未投放账号，排除后只剩健康账号。若排除逻辑
	//    越界生效，选中的就变成健康账号，两者可区分。
	workModelSetCarryCount("doubao-healthyb", 1)
	workModelSetCarryCount("doubao-skillmode", 0)

	raw, errMarshal := json.Marshal(pluginapi.SchedulerPickRequest{
		Model: "doubao/video",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "doubao-skillmode", Provider: providerName},
			{ID: "doubao-healthyb", Provider: providerName},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造调度请求失败：%v", errMarshal)
	}

	out, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("调度失败：%v", errPick)
	}
	resp := decodeWorkModelSchedulerPick(t, out)
	if !resp.Handled {
		t.Fatal("技能管线请求应正常给出调度决策")
	}
	// 2. 技能管线请求不得因未投放观测而排除候选。
	//
	//    判据是「选中未投放账号」：不排除时承载计数决定它被选中；
	//    若排除逻辑越界生效，未投放账号会被剔除，只会选中健康账号。
	if resp.AuthID != "doubao-skillmode" {
		t.Fatalf("技能管线请求不应排除未投放账号，实际选中 %q", resp.AuthID)
	}
}

// workModelSetCarryCount 直接设置某个账号的承载次数。
//
// 调度选号按「承载次数最少」平摊，测试要区分「排除了某个账号」与
// 「恰好轮转到某个账号」，必须把承载次数钉死，否则断言无法区分两种情况。
// 直接改包级计数表，不依赖被测包既有测试文件的复位入口。
// [参数] authID: 账号标识；count: 承载次数。
// [返回] 无。
// 最近修改时间：2026-12-17 18:20:00；改动原因：新增，承载次数钉死。
func workModelSetCarryCount(authID string, count int) {
	rotationMu.Lock()
	defer rotationMu.Unlock()
	rotationCounts[rotationKey(authID)] = count
}
