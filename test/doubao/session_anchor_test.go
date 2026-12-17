package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖会话锚点的六个行为：会话键提取、弱值剔除、绑定命中、换号重绑、
// 过期重选与执行侧回钉。
//
// 文件放在 test/doubao/ 下由 scripts/cgo-shim-build.py 镜像进 doubao 目录执行：
// 根目录 test/ 之外的 *_test.go 会被 pre_commit_gate.sh 第 4 步阻断。

// resetAnchorTable 清空会话锚点表。
//
// 表是包级状态，用例之间必须互不污染，否则「上一次的绑定」会让本次的选号断言
// 莫名其妙地通过或失败。复位逻辑放在测试侧，不占用生产代码里的入口。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:55:00；改动原因：新增，用例隔离。
func resetAnchorTable() {
	sessionAnchorMu.Lock()
	defer sessionAnchorMu.Unlock()
	sessionAnchorTable = map[string]sessionAnchorEntry{}
}

// TestSessionAnchorExtract 覆盖会话键优先级链：命中第一级信号即返回该级标识。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-01 会话键优先级链。
func TestSessionAnchorExtract(t *testing.T) {
	cases := []struct {
		name     string
		headers  map[string][]string
		metadata map[string]any
		wantKey  string
		wantLv   string
	}{
		{
			name:     "第一级执行会话元数据",
			metadata: map[string]any{executionSessionIDMetadataKey: "call-abc-123"},
			wantKey:  "execution:call-abc-123",
			wantLv:   sessionKeyLevelExecution,
		},
		{
			name:    "第二级客户端会话头",
			headers: map[string][]string{"X-Session-ID": {"client-session-9"}},
			wantKey: "header:client-session-9",
			wantLv:  sessionKeyLevelHeader,
		},
		{
			name:     "第三级宿主派生身份",
			metadata: map[string]any{derivedSessionIDMetadataKey: "derived-root-77"},
			wantKey:  "derived:derived-root-77",
			wantLv:   sessionKeyLevelDerived,
		},
		{
			name:     "执行级优先于会话头",
			headers:  map[string][]string{"X-Session-ID": {"client-session-9"}},
			metadata: map[string]any{executionSessionIDMetadataKey: "call-abc-123"},
			wantKey:  "execution:call-abc-123",
			wantLv:   sessionKeyLevelExecution,
		},
		{
			name:    "无任何会话信号",
			wantKey: "",
			wantLv:  sessionKeyLevelNone,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			key, level := extractSessionKeyFromSources(c.headers, c.metadata)
			if key != c.wantKey {
				t.Errorf("会话键应为 %q，实际 %q（命中层级 %q）", c.wantKey, key, level)
			}
			if level != c.wantLv {
				t.Errorf("命中层级应为 %q，实际 %q", c.wantLv, level)
			}
		})
	}
}

// TestSessionAnchorWeakValue 覆盖弱值剔除：长度不足与字符全同的标识都不进绑定表。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-02 弱标识剔除。
func TestSessionAnchorWeakValue(t *testing.T) {
	cases := []struct {
		name     string
		headers  map[string][]string
		metadata map[string]any
	}{
		{"长度不足的会话头", map[string][]string{"X-Session-ID": {"1"}}, nil},
		{"字符全同的会话头", map[string][]string{"X-Session-ID": {"aaaa"}}, nil},
		{"长度不足的执行元数据", nil, map[string]any{executionSessionIDMetadataKey: "1"}},
		{"字符全同的执行元数据", nil, map[string]any{executionSessionIDMetadataKey: "0000"}},
		{"长度不足的派生元数据", nil, map[string]any{derivedSessionIDMetadataKey: "ab"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			key, level := extractSessionKeyFromSources(c.headers, c.metadata)
			if key != "" {
				t.Errorf("弱标识应被剔除，实际接受 %q（层级 %q）", key, level)
			}
			rememberSessionAnchor(key, "doubao-account-a")
			if bound := lookupSessionAnchor(key); bound != "" {
				t.Errorf("弱标识不应进入绑定表，实际绑定到 %q", bound)
			}
		})
	}
}

// TestSessionAnchorBindHit 覆盖绑定命中：命中时选中绑定账号而不是按承载次数平摊。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-03 绑定命中优先。
func TestSessionAnchorBindHit(t *testing.T) {
	resetAnchorTable()
	resetRotationStates()
	t.Cleanup(func() {
		resetAnchorTable()
		resetRotationStates()
	})

	candidates := []string{"doubao-anchor-a", "doubao-anchor-b"}
	// 1. 先让 b 承载更多次，按平摊口径下一轮会选 a。
	noteRotationUsage("doubao-anchor-b")
	noteRotationUsage("doubao-anchor-b")

	// 2. 预置绑定到 b。
	rememberSessionAnchor("header:session-hit", "doubao-anchor-b")

	picked, ok := pickAccountForSession("header:session-hit", candidates, "doubao/deepseek-v4-flash")
	if !ok {
		t.Fatal("绑定命中时应选出账号")
	}
	if picked != "doubao-anchor-b" {
		t.Errorf("绑定命中应选中 doubao-anchor-b，实际 %q", picked)
	}
}

// TestSessionAnchorRebind 覆盖换号重绑：绑定账号被冷却后换号，锚点表更新为新账号。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-04 绑定失效后换号重绑。
func TestSessionAnchorRebind(t *testing.T) {
	resetAnchorTable()
	resetCooldownStates()
	resetRotationStates()
	t.Cleanup(func() {
		resetAnchorTable()
		resetCooldownStates()
		resetRotationStates()
	})

	candidates := []string{"doubao-anchor-a", "doubao-anchor-b"}
	rememberSessionAnchor("header:session-cooling", "doubao-anchor-b")
	// 绑定账号进入模型级冷却：请求打过去必然还是同样的失败。
	noteCooldownFailure("doubao-anchor-b", "doubao/deepseek-v4-flash", http.StatusOK, -1)

	picked, ok := pickAccountForSession("header:session-cooling", candidates, "doubao/deepseek-v4-flash")
	if !ok {
		t.Fatal("绑定账号冷却后应换号选出账号")
	}
	if picked == "doubao-anchor-b" {
		t.Errorf("绑定账号冷却后不应继续选它，实际 %q", picked)
	}
	if bound := lookupSessionAnchor("header:session-cooling"); bound != picked {
		t.Errorf("锚点表应重绑为新账号 %q，实际 %q", picked, bound)
	}
}

// TestSessionAnchorExpiry 覆盖过期重选：过期条目被清理并写入新绑定。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-05 绑定过期重选。
func TestSessionAnchorExpiry(t *testing.T) {
	resetAnchorTable()
	resetRotationStates()
	t.Cleanup(func() {
		resetAnchorTable()
		resetRotationStates()
	})

	candidates := []string{"doubao-anchor-a", "doubao-anchor-b"}
	// 预置一条已过期的绑定。
	sessionAnchorMu.Lock()
	sessionAnchorTable["header:session-expired"] = sessionAnchorEntry{
		authID:    "doubao-anchor-b",
		expiresAt: time.Now().Add(-time.Minute),
	}
	sessionAnchorMu.Unlock()

	// 过期条目查不出来，且查询动作本身要把它清掉。
	//
	// 这条断言独立于下面的重新选号：只断言「选号后写入新绑定」的话，
	// 「查询时不过期判定」的错误实现也能通过（写新绑定会覆盖同一条目），
	// 用例就分不出过期判定是否真的生效。
	if bound := lookupSessionAnchor("header:session-expired"); bound != "" {
		t.Errorf("过期条目不应被查出绑定，实际 %q", bound)
	}
	sessionAnchorMu.Lock()
	afterLookup := len(sessionAnchorTable)
	sessionAnchorMu.Unlock()
	if afterLookup != 0 {
		t.Errorf("查过期的条目应被清理，表内条数应为 0，实际 %d", afterLookup)
	}

	// 重新放回一条过期绑定，再走重新选号路径。
	sessionAnchorMu.Lock()
	sessionAnchorTable["header:session-expired"] = sessionAnchorEntry{
		authID:    "doubao-anchor-b",
		expiresAt: time.Now().Add(-time.Minute),
	}
	sessionAnchorMu.Unlock()

	picked, ok := pickAccountForSession("header:session-expired", candidates, "doubao/deepseek-v4-flash")
	if !ok {
		t.Fatal("过期绑定后应重新选号")
	}
	if bound := lookupSessionAnchor("header:session-expired"); bound != picked {
		t.Errorf("过期后应写入新绑定 %q，实际 %q", picked, bound)
	}

	// 过期条目必须被清掉，不能留在表里占位。
	sessionAnchorMu.Lock()
	remaining := len(sessionAnchorTable)
	sessionAnchorMu.Unlock()
	if remaining != 1 {
		t.Errorf("过期条目应被清理，表内条数应为 1，实际 %d", remaining)
	}
}

// TestSessionAnchorExecutorPin 覆盖执行侧回钉：账号不一致时按会话键回钉，
// 回钉不成时降级为原选号逻辑。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，TEST-06 执行侧回钉与降级。
func TestSessionAnchorExecutorPin(t *testing.T) {
	resetAnchorTable()
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() {
		resetAnchorTable()
		setAccountsDir("")
	})

	// 1. 预置本地账号池：绑定账号与调度账号各一个。
	writeAnchorAccount(t, dir, "doubao-anchor-a")
	writeAnchorAccount(t, dir, "doubao-anchor-b")

	// 2. 回钉分支：调度给了 a，锚点绑的是 b，执行侧应换回 b。
	//
	// 绑定账号刻意选 b 而不是 a：账号池按文件名排序，a 排在第一位。若把绑定
	// 账号放在首位，「总是返回第一个可用账号」的错误实现也能通过本断言，
	// 用例就失去了区分能力（这是本轮变异验证实测发现的覆盖弱点）。
	rememberSessionAnchor("execution:call-pin-1", "doubao-anchor-b")
	req := &pluginapi.ExecutorRequest{
		AuthID:   "doubao-anchor-a",
		Model:    "doubao/deepseek-v4-flash",
		Metadata: map[string]any{executionSessionIDMetadataKey: "call-pin-1"},
	}
	sa, errPin := applySessionAnchor(&StoredAuth{AuthID: "doubao-anchor-a"}, req, resumePoint{})
	if errPin != nil {
		t.Fatalf("回钉不应报错：%v", errPin)
	}
	if sa.AuthID != "doubao-anchor-b" {
		t.Errorf("回钉应换到绑定账号 doubao-anchor-b，实际 %q", sa.AuthID)
	}

	// 3. 降级分支：会话键没有绑定时沿用调度结果。
	reqNoBind := &pluginapi.ExecutorRequest{
		AuthID:   "doubao-anchor-b",
		Model:    "doubao/deepseek-v4-flash",
		Metadata: map[string]any{executionSessionIDMetadataKey: "call-pin-2"},
	}
	saNoBind, errNoBind := applySessionAnchor(&StoredAuth{AuthID: "doubao-anchor-b"}, reqNoBind, resumePoint{})
	if errNoBind != nil {
		t.Fatalf("无绑定时不应报错：%v", errNoBind)
	}
	if saNoBind.AuthID != "doubao-anchor-b" {
		t.Errorf("无绑定时应沿用调度账号，实际 %q", saNoBind.AuthID)
	}
}

// TestSessionAnchorExecutorPinKeepsResume 覆盖续接轮不回钉：续接点的账号由上游
// 会话粘性决定，锚点必须让位，否则视频确认轮会被改号。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:55:00；改动原因：新增，续接轮锚点让位粘性。
func TestSessionAnchorExecutorPinKeepsResume(t *testing.T) {
	resetAnchorTable()
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() {
		resetAnchorTable()
		setAccountsDir("")
	})

	writeAnchorAccount(t, dir, "doubao-anchor-a")
	writeAnchorAccount(t, dir, "doubao-anchor-b")

	// 1. 锚点绑定到 a，续接轮却带着 b 的续接点：账号必须保持 b。
	rememberSessionAnchor("execution:call-resume-1", "doubao-anchor-a")
	req := &pluginapi.ExecutorRequest{
		AuthID:   "doubao-anchor-b",
		Model:    "doubao/deepseek-v4-flash",
		Metadata: map[string]any{executionSessionIDMetadataKey: "call-resume-1"},
	}
	sa, errPin := applySessionAnchor(
		&StoredAuth{AuthID: "doubao-anchor-b"},
		req,
		resumePoint{ConversationID: "conv-1", SectionID: "sec-1"},
	)
	if errPin != nil {
		t.Fatalf("续接轮回钉不应报错：%v", errPin)
	}
	if sa.AuthID != "doubao-anchor-b" {
		t.Errorf("续接轮必须让上游会话粘性胜出，实际改成了 %q", sa.AuthID)
	}
}

// TestSessionAnchorSchedulerPickKeepsSession 覆盖调度侧接线：同一会话键的两次调度
// 落到同一账号，且返回的 AuthID 必须是宿主候选集里的原始形态。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 02:40:00；改动原因：新增，调度侧会话锚点接线回归。
func TestSessionAnchorSchedulerPickKeepsSession(t *testing.T) {
	resetAnchorTable()
	resetFailoverStates()
	resetRotationStates()
	t.Cleanup(func() {
		resetAnchorTable()
		resetFailoverStates()
		resetRotationStates()
	})

	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "doubao-host-a.json", Provider: providerName},
		{ID: "doubao-host-b.json", Provider: providerName},
	}
	raw, errMarshal := json.Marshal(pluginapi.SchedulerPickRequest{
		Model:      "doubao/deepseek-v4-flash",
		Candidates: candidates,
		Options: pluginapi.SchedulerOptions{
			Headers: map[string][]string{"X-Session-ID": {"client-session-42"}},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造调度请求失败：%v", errMarshal)
	}

	first, errPick := handleSchedulerPick(raw)
	if errPick != nil {
		t.Fatalf("首次调度失败：%v", errPick)
	}
	firstResp := decodeSchedulerPick(t, first)
	if !firstResp.Handled {
		t.Fatal("有可用候选时应接管调度")
	}

	second, errPick2 := handleSchedulerPick(raw)
	if errPick2 != nil {
		t.Fatalf("二次调度失败：%v", errPick2)
	}
	secondResp := decodeSchedulerPick(t, second)

	if firstResp.AuthID != secondResp.AuthID {
		t.Errorf("同一会话键的两次调度应落到同一账号，实际 %q 与 %q", firstResp.AuthID, secondResp.AuthID)
	}
	for _, id := range []string{firstResp.AuthID, secondResp.AuthID} {
		if id != "doubao-host-a.json" && id != "doubao-host-b.json" {
			t.Errorf("必须返回宿主候选集内的原始 AuthID，实际 %q", id)
		}
	}
}

// anchorTestCookieHeader 是本文件自带的测试 Cookie 头（值均为测试假值）。
//
// 不能复用 doubao/credentials_test.go 里的 validCookieHeader：镜像测试目录只带
// test/doubao/ 下的文件，既有测试文件不在其中，引用它会直接编译失败。
const anchorTestCookieHeader = "flow_cur_user_sec_id=test_sec_user_handle_value; sessionid=test_session_value; ttwid=test_ttwid_value; s_v_web_id=verify_testdev_xk2DPzRL_IIpP_40qz_97pL_Aqr8m7CPUnXS"

// writeAnchorAccount 在本地账号目录里预置一个账号。
// [参数] t: 测试上下文；dir: 账号目录；authID: 账号标识。
// [返回] 无。
// 最近修改时间：2026-12-17 02:55:00；改动原因：新增，回钉用例的账号夹具。
func writeAnchorAccount(t *testing.T, dir, authID string) {
	t.Helper()
	sa := &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       authID,
		CookieHeader: anchorTestCookieHeader,
		Label:        authID,
	}
	if errWrite := writeAuthFileDirect(filepath.Join(dir, authID+".json"), sa); errWrite != nil {
		t.Fatalf("预置账号 %s 失败：%v", authID, errWrite)
	}
}
