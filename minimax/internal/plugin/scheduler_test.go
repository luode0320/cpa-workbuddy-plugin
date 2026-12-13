package plugin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// schedulerFreshSnapshotAt 返回一个「刚刚刷新」的快照时间戳。
//
// 调度路径对快照有 2 小时陈旧门槛（与 creditSnapshotFor 同一口径）：
// 写死的日期会让夹具随时间推移整体失效，因此这里必须取当前时间。
// [返回] RFC3339 格式的当前 UTC 时间戳。
func schedulerFreshSnapshotAt() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// schedulerFixture 构造一个带宿主账号列表的 Manager，用于调度器测试。
// [参数] t：测试句柄；entries：宿主账号列表。
// [返回] Manager。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func schedulerFixture(t *testing.T, entries []pluginapi.HostAuthFileEntry) *Manager {
	t.Helper()
	f := &fakeCaller{responder: func(method string, _ []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: entries}), nil
		default:
			return hostOK(struct{}{}), nil
		}
	}}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall(pluginabi.MethodPluginShutdown, nil) })
	return m
}

// schedulerResponse 解析调度响应信封里的结果。
// [参数] t：测试句柄；raw：响应信封字节。
// [返回] 解析后的调度响应。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func schedulerResponse(t *testing.T, raw []byte) pluginapi.SchedulerPickResponse {
	t.Helper()
	var envelope struct {
		OK     bool                            `json:"ok"`
		Result pluginapi.SchedulerPickResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if !envelope.OK {
		t.Fatalf("envelope not ok: %s", raw)
	}
	return envelope.Result
}

// schedulerRequest 构造一次调度请求。
// [参数] t：测试句柄；candidates：候选列表。
// [返回] 请求字节。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func schedulerRequest(t *testing.T, candidates []pluginapi.SchedulerAuthCandidate) []byte {
	t.Helper()
	raw, err := json.Marshal(pluginapi.SchedulerPickRequest{
		Provider:   ProviderID,
		Candidates: candidates,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return raw
}

// TestSchedulerPrefersHighestCreditAccount 验证积分最高的账号被优先选中。
//
// 注意口径：这是「加权轮询」而不是「独占最高分」。单次调度仍然先命中积分
// 最高的账号（权重最大），但多次调度下来低积分账号也会分到流量。
// 本用例只断言第一次调用的结果，后续分布由 TestSchedulerWeightedRotationSpreadsTraffic 覆盖。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：新增，适配全池加权轮询口径。
func TestSchedulerPrefersHighestCreditAccount(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-low", &quotaSnapshot{Credit: "513.742", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-mid", &quotaSnapshot{Credit: "5227.545", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-high", &quotaSnapshot{Credit: "12097.519", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "minimax-oauth-low", AuthIndex: "idx-low", Provider: ProviderID},
		{ID: "minimax-oauth-mid", AuthIndex: "idx-mid", Provider: ProviderID},
		{ID: "minimax-oauth-high", AuthIndex: "idx-high", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "minimax-oauth-low", Provider: ProviderID},
		{ID: "minimax-oauth-mid", Provider: ProviderID},
		{ID: "minimax-oauth-high", Provider: ProviderID},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if !resp.Handled {
		t.Fatal("Handled = false, want true")
	}
	if resp.AuthID != "minimax-oauth-high" {
		t.Fatalf("AuthID = %q, want minimax-oauth-high", resp.AuthID)
	}
}

// TestSchedulerWeightedRotationSpreadsTraffic 验证加权轮询不会把流量堆积在一个账号。
//
// 这是本次改动的核心回归：生产实测曾出现 success 4671 / 1859 两个号吃掉
// 几乎全部流量、其余健康号 success 仅 0~3 次的形态。改后 60 次调度里
// 三个账号都必须分到流量，且积分最高的账号拿到最多——「积分高的优先」
// 与「不堆积在一个账号」同时成立。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：新增。
func TestSchedulerWeightedRotationSpreadsTraffic(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-low", &quotaSnapshot{Credit: "100", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-mid", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-high", &quotaSnapshot{Credit: "10000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-low", AuthIndex: "idx-low", Provider: ProviderID},
		{ID: "acct-mid", AuthIndex: "idx-mid", Provider: ProviderID},
		{ID: "acct-high", AuthIndex: "idx-high", Provider: ProviderID},
	})

	request := schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-low", Provider: ProviderID},
		{ID: "acct-mid", Provider: ProviderID},
		{ID: "acct-high", Provider: ProviderID},
	})

	seen := map[string]int{}
	const rounds = 600
	for i := 0; i < rounds; i++ {
		raw, err := m.handleSchedulerPick(request)
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatal("Handled = false, want true")
		}
		seen[resp.AuthID]++
	}

	// 1. 每个账号都必须分到流量——任何一个账号为 0 就是「堆积」回来了。
	for _, id := range []string{"acct-low", "acct-mid", "acct-high"} {
		if seen[id] == 0 {
			t.Fatalf("account %s got no traffic, distribution = %v", id, seen)
		}
	}
	// 2. 积分最高的账号必须拿到最多流量——否则「积分高的优先」失效。
	if seen["acct-high"] <= seen["acct-mid"] || seen["acct-mid"] <= seen["acct-low"] {
		t.Fatalf("distribution = %v, want high > mid > low", seen)
	}
	// 3. 最高分账号不能吃掉全部流量——否则只是把「单号堆积」换了个账号。
	if seen["acct-high"] >= rounds {
		t.Fatalf("highest credit account took all traffic: %v", seen)
	}
}

// TestSchedulerIgnoresManualPriority 验证手工设置的 priority 不影响积分排序。
// 候选 Priority 是宿主下发的用户手工值，积分更高但 priority 更低的账号仍应胜出。
//
// 这条口径正是生产问题的解药：生产把账号手工分成 50/30/20/0 四档后，
// 宿主内建 round-robin 只在最高档内轮询，低档健康号永远拿不到流量。
// 本插件跨 priority 档接管后，priority 不再参与排序，只由积分决定。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：适配全池加权轮询口径。
func TestSchedulerIgnoresManualPriority(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "900", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-b", &quotaSnapshot{Credit: "100", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-a", AuthIndex: "idx-a", Provider: ProviderID},
		{ID: "acct-b", AuthIndex: "idx-b", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-a", Provider: ProviderID, Priority: 1},
		{ID: "acct-b", Provider: ProviderID, Priority: 99},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if resp.AuthID != "acct-a" {
		t.Fatalf("AuthID = %q, want acct-a (higher credit wins over manual priority)", resp.AuthID)
	}
}

// TestSchedulerSpreadsAcrossPriorityTiers 验证跨 priority 档的账号都能承流。
//
// 这是生产根因的直接回归：生产账号 priority 分 50/30/20/0 四档，
// 宿主内建逻辑只把最高档交给选择器，其余档几乎无流量。
// 本插件声明 SchedulerAcrossPriorities 后，跨档账号必须都能被选中。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：新增。
func TestSchedulerSpreadsAcrossPriorityTiers(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-p50", &quotaSnapshot{Credit: "5000", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-p30", &quotaSnapshot{Credit: "3000", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-p0", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-p50", AuthIndex: "idx-p50", Provider: ProviderID},
		{ID: "acct-p30", AuthIndex: "idx-p30", Provider: ProviderID},
		{ID: "acct-p0", AuthIndex: "idx-p0", Provider: ProviderID},
	})

	request := schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-p50", Provider: ProviderID, Priority: 50},
		{ID: "acct-p30", Provider: ProviderID, Priority: 30},
		{ID: "acct-p0", Provider: ProviderID, Priority: 0},
	})

	seen := map[string]int{}
	const rounds = 300
	for i := 0; i < rounds; i++ {
		raw, err := m.handleSchedulerPick(request)
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatal("Handled = false, want true")
		}
		seen[resp.AuthID]++
	}
	for _, id := range []string{"acct-p50", "acct-p30", "acct-p0"} {
		if seen[id] == 0 {
			t.Fatalf("account %s (priority tier) got no traffic, distribution = %v", id, seen)
		}
	}
}

// TestSchedulerRoundRobinsEqualCredit 验证同分账号轮询，不固定偏向第一个。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：适配全池加权轮询口径。
func TestSchedulerRoundRobinsEqualCredit(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "500", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-b", &quotaSnapshot{Credit: "500", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-a", AuthIndex: "idx-a", Provider: ProviderID},
		{ID: "acct-b", AuthIndex: "idx-b", Provider: ProviderID},
	})

	request := schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-a", Provider: ProviderID},
		{ID: "acct-b", Provider: ProviderID},
	})

	seen := map[string]int{}
	for i := 0; i < 4; i++ {
		raw, err := m.handleSchedulerPick(request)
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatal("Handled = false, want true")
		}
		seen[resp.AuthID]++
	}
	if seen["acct-a"] != 2 || seen["acct-b"] != 2 {
		t.Fatalf("round robin distribution = %v, want acct-a=2 acct-b=2", seen)
	}
}

// TestSchedulerExhaustedAccountGetsMinimalTraffic 验证积分为 0 的账号不抢流量。
//
// 积分为 0 意味着额度已耗尽。宿主侧已用 isAuthBlockedForModel 把欠费账号
// 挡在候选集外，插件侧再压一层：它的权重恒为最小值，不能挤占有额度账号的流量。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:40:00；改动原因：新增。
func TestSchedulerExhaustedAccountGetsMinimalTraffic(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-exhausted", &quotaSnapshot{Credit: "0", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-healthy", &quotaSnapshot{Credit: "5000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-exhausted", AuthIndex: "idx-exhausted", Provider: ProviderID},
		{ID: "acct-healthy", AuthIndex: "idx-healthy", Provider: ProviderID},
	})

	request := schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-exhausted", Provider: ProviderID},
		{ID: "acct-healthy", Provider: ProviderID},
	})

	seen := map[string]int{}
	const rounds = 200
	for i := 0; i < rounds; i++ {
		raw, err := m.handleSchedulerPick(request)
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatal("Handled = false, want true")
		}
		seen[resp.AuthID]++
	}
	// 积分为 0 的账号占比必须显著低于有额度的账号。
	if seen["acct-exhausted"]*10 >= rounds {
		t.Fatalf("exhausted account took too much traffic: %v", seen)
	}
}

// TestSchedulerIncludesUnknownCreditAccounts 验证积分未知的账号仍参与轮询。
//
// 缺数据不应导致账号被排除：快照每小时刷新，新账号或刷新失败期间会短暂
// 无积分。这类账号按最小权重参与，不会被永久饿死，也不会挤掉已知积分账号。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-13 02:20:00；改动原因：新增。
func TestSchedulerIncludesUnknownCreditAccounts(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-known", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-known", AuthIndex: "idx-known", Provider: ProviderID},
		{ID: "acct-unknown", AuthIndex: "idx-absent", Provider: ProviderID},
	})

	request := schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-known", Provider: ProviderID},
		{ID: "acct-unknown", Provider: ProviderID},
	})

	seen := map[string]int{}
	const rounds = 200
	for i := 0; i < rounds; i++ {
		raw, err := m.handleSchedulerPick(request)
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatal("Handled = false, want true")
		}
		seen[resp.AuthID]++
	}
	if seen["acct-unknown"] == 0 {
		t.Fatalf("unknown-credit account got no traffic, distribution = %v", seen)
	}
	if seen["acct-known"] <= seen["acct-unknown"] {
		t.Fatalf("distribution = %v, want known > unknown", seen)
	}
}

// TestSchedulerPrefersKnownCreditOverUnknown 验证积分未知的候选排在已知积分之后。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestSchedulerPrefersKnownCreditOverUnknown(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	setPanelCacheForTest("idx-known", &quotaSnapshot{Credit: "42", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-known", AuthIndex: "idx-known", Provider: ProviderID},
		{ID: "acct-unknown", AuthIndex: "idx-absent", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-known", Provider: ProviderID},
		{ID: "acct-unknown", Provider: ProviderID},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if !resp.Handled {
		t.Fatal("Handled = false, want true")
	}
	if resp.AuthID != "acct-known" {
		t.Fatalf("AuthID = %q, want acct-known", resp.AuthID)
	}
}

// TestSchedulerDefersWhenNoCreditKnown 验证全部候选积分未知时交回宿主内建调度器。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestSchedulerDefersWhenNoCreditKnown(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-a", AuthIndex: "idx-a", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-a", Provider: ProviderID},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if resp.Handled {
		t.Fatal("Handled = true, want false when no credit is known")
	}
	if resp.AuthID != "" {
		t.Fatalf("AuthID = %q, want empty", resp.AuthID)
	}
}

// TestSchedulerSkipsDisabledAndForeignCandidates 验证禁用与非本 provider 候选被跳过。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestSchedulerSkipsDisabledAndForeignCandidates(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	setPanelCacheForTest("idx-a", &quotaSnapshot{Credit: "10", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	setPanelCacheForTest("idx-b", &quotaSnapshot{Credit: "99", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-a", AuthIndex: "idx-a", Provider: ProviderID},
		{ID: "acct-b", AuthIndex: "idx-b", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-a", Provider: ProviderID, Status: "disabled"},
		{ID: "acct-b", Provider: "other-provider"},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if resp.Handled {
		t.Fatal("Handled = true, want false when all candidates are filtered out")
	}
}

// resetSchedulerIndexGuardForTest 清空加权轮询状态，仅供测试使用。
//
// 加权轮询的权重镜像是跨请求累积的，测试之间必须重置，
// 否则上一个用例残留的权重会让下一个用例的分布断言失真。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 02:20:00；改动原因：新增。
func resetSchedulerIndexGuardForTest() {
	schedulerIndexGuard.Lock()
	schedulerIndexGuard.index = 0
	schedulerIndexGuard.current = nil
	schedulerIndexGuard.poolKey = ""
	schedulerIndexGuard.Unlock()
}

// TestParseCreditValue 验证积分字段的解析口径。
// 只有纯数字形态算已知；带单位或说明文字的形态按未知处理，避免两种量纲混排。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestParseCreditValue(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  float64
		known bool
	}{
		{name: "整数", raw: "1200", want: 1200, known: true},
		{name: "小数", raw: "12097.519", want: 12097.519, known: true},
		{name: "前后空格", raw: "  42.5  ", want: 42.5, known: true},
		{name: "零", raw: "0", want: 0, known: true},
		{name: "空串", raw: "", known: false},
		{name: "带单位", raw: "100 积分", known: false},
		{name: "非数字", raw: "abc", known: false},
		{name: "负数", raw: "-5", known: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, known := parseCreditValue(tc.raw)
			if known != tc.known {
				t.Fatalf("parseCreditValue(%q) known = %v, want %v", tc.raw, known, tc.known)
			}
			if known && got != tc.want {
				t.Fatalf("parseCreditValue(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

// TestRankSchedulerCandidatesGroupsByCredit 验证积分分组编号的分配规则。
// 积分相同归同一组，无积分的归入最后一组。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestRankSchedulerCandidatesGroupsByCredit(t *testing.T) {
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "a", Provider: ProviderID},
		{ID: "b", Provider: ProviderID},
		{ID: "c", Provider: ProviderID},
	}
	credits := map[string]float64{"a": 100, "b": 50, "c": 50}
	ranked := rankSchedulerCandidates(candidates, credits, defaultCreditThresholds())
	if len(ranked) != 3 {
		t.Fatalf("len(ranked) = %d, want 3", len(ranked))
	}
	if ranked[0].candidate.ID != "a" || ranked[0].group != 0 {
		t.Fatalf("ranked[0] = %s group %d, want a group 0", ranked[0].candidate.ID, ranked[0].group)
	}
	if ranked[1].candidate.ID != "b" || ranked[2].candidate.ID != "c" {
		t.Fatalf("ranked order = %s,%s, want b,c", ranked[1].candidate.ID, ranked[2].candidate.ID)
	}
	if ranked[1].group != 1 || ranked[2].group != 1 {
		t.Fatalf("equal credit groups = %d,%d, want 1,1", ranked[1].group, ranked[2].group)
	}
}

// TestRegistrationDeclaresSchedulerCapability 验证注册响应声明了调度能力。
// 少了 scheduler 声明宿主不会把调度请求发给本插件。
// [参数] t：测试句柄。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func TestRegistrationDeclaresSchedulerCapability(t *testing.T) {
	var envelope struct {
		Result registrationResult `json:"result"`
	}
	if err := json.Unmarshal(registrationEnvelope(), &envelope); err != nil {
		t.Fatalf("unmarshal registration: %v", err)
	}
	if !envelope.Result.Capabilities.Scheduler {
		t.Fatal("Capabilities.Scheduler = false, want true")
	}
	if !envelope.Result.Capabilities.SchedulerAcrossPriorities {
		t.Fatal("Capabilities.SchedulerAcrossPriorities = false, want true")
	}
}

// TestSchedulerPreserveTierYieldsToNormalTier 验证保活档整体让位：
// 积分低于保活线 100 但不低于硬禁用线 20 的账号，在正常档候选存在时
// 完全不参与本次挑选。
//
// 这是用户「积分低于 100 就提前禁用」诉求的真实落点：不是踢出池，而是
// 提前降权、提前让位——生产 49 个账号里 32 个余额已归零，池容量极小，
// 直接踢出会造成无可用账号。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:15:00；改动原因：新增，保活档真实降权。
func TestSchedulerPreserveTierYieldsToNormalTier(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	// 保活档：35 分（介于硬禁用线 20 与保活线 100 之间）。
	setPanelCacheForTest("idx-preserve", &quotaSnapshot{Credit: "35", FetchedAt: schedulerFreshSnapshotAt()}, nil)
	// 正常档：1000 分。
	setPanelCacheForTest("idx-normal", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-preserve", AuthIndex: "idx-preserve", Provider: ProviderID},
		{ID: "acct-normal", AuthIndex: "idx-normal", Provider: ProviderID},
	})

	// 连做 30 次调度，保活档账号一次都不能被选中。
	for i := 0; i < 30; i++ {
		raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
			{ID: "acct-preserve", Provider: ProviderID},
			{ID: "acct-normal", Provider: ProviderID},
		}))
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatalf("round %d: Handled = false, want true", i)
		}
		if resp.AuthID == "acct-preserve" {
			t.Fatalf("round %d: preserve-tier account was picked while a normal-tier account exists", i)
		}
		if resp.AuthID != "acct-normal" {
			t.Fatalf("round %d: AuthID = %q, want acct-normal", i, resp.AuthID)
		}
	}
}

// TestSchedulerPreserveTierTakesOverWhenNoNormalTier 验证正常档为空时保活档兜底：
// 把池清空会导致无可用账号与 503，保活档必须能承流。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:15:00；改动原因：新增。
func TestSchedulerPreserveTierTakesOverWhenNoNormalTier(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	setPanelCacheForTest("idx-preserve", &quotaSnapshot{Credit: "35", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-preserve", AuthIndex: "idx-preserve", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-preserve", Provider: ProviderID},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if !resp.Handled {
		t.Fatal("Handled = false, want true")
	}
	if resp.AuthID != "acct-preserve" {
		t.Fatalf("AuthID = %q, want acct-preserve", resp.AuthID)
	}
}

// TestSchedulerDropsDepletedTier 验证已知积分为 0 的账号不参与调度。
//
// 耗尽档（积分低于硬禁用线 20）与未知档必须分开：
// 未知档可能只是没取到读数，耗尽档是确定知道没有额度。
// 宿主正常情况下已按欠费过滤，这里是防御层：万一进了候选集，也不能承流。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增。
func TestSchedulerDropsDepletedTier(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()

	// 1. 档位判定：积分为 0 必须归耗尽档，不能与未知档混同。
	credits := map[string]float64{"acct-depleted": 0, "acct-healthy": 5000}
	ranked := rankSchedulerCandidates([]pluginapi.SchedulerAuthCandidate{
		{ID: "acct-depleted", Provider: ProviderID},
		{ID: "acct-healthy", Provider: ProviderID},
	}, credits, defaultCreditThresholds())
	for _, item := range ranked {
		switch item.candidate.ID {
		case "acct-depleted":
			if item.tier != schedulerTierDepleted {
				t.Fatalf("depleted tier = %d, want %d", item.tier, schedulerTierDepleted)
			}
		case "acct-healthy":
			if item.tier != schedulerTierNormal {
				t.Fatalf("healthy tier = %d, want %d", item.tier, schedulerTierNormal)
			}
		}
	}
	// 2. 过滤后耗尽档必须不在候选里：它确定没有额度。
	kept := filterPreserveTierCandidates(ranked)
	for _, item := range kept {
		if item.candidate.ID == "acct-depleted" {
			t.Fatalf("depleted account survived tier filtering: %+v", kept)
		}
	}
	if len(kept) != 1 || kept[0].candidate.ID != "acct-healthy" {
		t.Fatalf("kept = %+v, want only acct-healthy", kept)
	}
}

// TestSchedulerIgnoresStaleSnapshots 验证陈旧快照不参与调度排序。
//
// 面板快照每小时刷新，超过两轮（2 小时）没刷新说明数据已陈旧。
// 用陈旧余额排档会让已签到回升的账号仍被判成低档，凭空让出流量。
// 这里锁定与 creditSnapshotFor 同一套门槛。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 01:05:00；改动原因：新增。
func TestSchedulerIgnoresStaleSnapshots(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	// 陈旧快照：3 小时前。它的余额给足 5000 分——高于新鲜账号，
	// 如果陈旧校验失效，它会凭虚高读数压过新鲜账号并被判成正常档。
	stale := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	setPanelCacheForTest("idx-stale", &quotaSnapshot{Credit: "5000", FetchedAt: stale}, nil)
	setPanelCacheForTest("idx-fresh", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-stale", AuthIndex: "idx-stale", Provider: ProviderID},
		{ID: "acct-fresh", AuthIndex: "idx-fresh", Provider: ProviderID},
	})

	raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
		{ID: "acct-stale", Provider: ProviderID},
		{ID: "acct-fresh", Provider: ProviderID},
	}))
	if err != nil {
		t.Fatalf("handleSchedulerPick() error = %v", err)
	}
	resp := schedulerResponse(t, raw)
	if !resp.Handled {
		t.Fatal("Handled = false, want true")
	}
	// 陈旧快照的 5 分不能当成真实余额参与排序：它必须被当作未知，
	// 由新鲜快照的账号承流。
	if resp.AuthID != "acct-fresh" {
		t.Fatalf("AuthID = %q, want acct-fresh (stale snapshot must not drive ranking)", resp.AuthID)
	}
}

// TestSchedulerUnknownCreditIsNotDowngraded 验证积分未知的账号不被降级剔除：
// 缺数据不等于没钱，误剔除会让健康账号完全拿不到流量。
//
// 口径：未知档既不触发剔除也不被剔除，因此它仍参与轮询，
// 但权重恒小于任何已知积分账号——「已知积分优先于未知」这条既有口径
// 不变（由 TestSchedulerPrefersKnownCreditOverUnknown 锁定）。
// [参数] t：测试句柄。
// [返回] 无。
// 最近修改时间：2026-12-14 00:15:00；改动原因：新增。
func TestSchedulerUnknownCreditIsNotDowngraded(t *testing.T) {
	resetPanelCacheForTest()
	defer resetPanelCacheForTest()
	resetSchedulerIndexGuardForTest()
	// idx-unknown 没有快照：积分未知。
	setPanelCacheForTest("idx-normal", &quotaSnapshot{Credit: "1000", FetchedAt: schedulerFreshSnapshotAt()}, nil)

	m := schedulerFixture(t, []pluginapi.HostAuthFileEntry{
		{ID: "acct-unknown", AuthIndex: "idx-unknown", Provider: ProviderID},
		{ID: "acct-normal", AuthIndex: "idx-normal", Provider: ProviderID},
	})

	seen := map[string]int{}
	const rounds = 200
	for i := 0; i < rounds; i++ {
		raw, err := m.handleSchedulerPick(schedulerRequest(t, []pluginapi.SchedulerAuthCandidate{
			{ID: "acct-unknown", Provider: ProviderID},
			{ID: "acct-normal", Provider: ProviderID},
		}))
		if err != nil {
			t.Fatalf("handleSchedulerPick() error = %v", err)
		}
		resp := schedulerResponse(t, raw)
		if !resp.Handled {
			t.Fatalf("round %d: Handled = false, want true", i)
		}
		seen[resp.AuthID]++
	}
	// 1. 未知档账号必须能承流：缺数据不等于没钱，剔除会让健康号饿死。
	if seen["acct-unknown"] == 0 {
		t.Fatalf("unknown-credit account got no traffic, distribution = %v", seen)
	}
	// 2. 正常档账号必须拿到更多流量：已知积分优先于未知。
	if seen["acct-normal"] <= seen["acct-unknown"] {
		t.Fatalf("distribution = %v, want normal > unknown", seen)
	}
}
