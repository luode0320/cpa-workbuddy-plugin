// credit_disable_test.go 覆盖积分耗尽自动禁用与签到恢复的核心判据。
// 全部用例使用内存凭据夹具与注入探活，不连生产、不连上游。
package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// creditDisableFixture 构造一个 OAuth 授权账号夹具：物理凭据含 token/priority/region/自定义键，
// 并把积分快照写进面板缓存。withTempPanelSnapshotDir 把 sidecar 隔离到临时目录。
// [参数] t：测试上下文；credit：积分余额原文，空表示不写快照。
// [返回] 管理器、宿主账号条目、凭据文件路径。
func creditDisableFixture(t *testing.T, credit string) (*Manager, pluginapi.HostAuthFileEntry, string) {
	t.Helper()
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()

	dir := t.TempDir()
	path := filepath.Join(dir, "minimax-oauth-credit.json")
	raw := `{"type":"minimax-oauth","id":"credit-test","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref","priority":30,"custom_field":"keep","disabled":false}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write auth record: %v", err)
	}
	entry := pluginapi.HostAuthFileEntry{
		AuthIndex: "idx-credit-test",
		Name:      "minimax-oauth-credit.json",
		Path:      path,
		ID:        "credit-test",
		Provider:  ProviderID,
		Type:      ProviderID,
	}
	if strings.TrimSpace(credit) != "" {
		setPanelCacheForTest(entry.AuthIndex, &quotaSnapshot{
			Credit:    credit,
			FetchedAt: time.Now().UTC().Format(time.RFC3339),
		}, nil)
	}
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	return m, entry, path
}

// withCreditProbe 临时替换探活注入点，测试结束自动还原并清缓存。
//
// [参数] t：测试上下文；ok：本用例期望的探活结论。
// [返回] 无。
func withCreditProbe(t *testing.T, ok bool) {
	t.Helper()
	verdict := creditProbeInvalid
	if ok {
		verdict = creditProbeValid
	}
	withCreditProbeState(t, creditProbeState{Verdict: verdict, Known: true})
}

// withCreditProbeState 临时替换探活注入点为指定三态结论。
//
// [参数] t：测试上下文；state：本用例期望的探活结论。
// [返回] 无。
func withCreditProbeState(t *testing.T, state creditProbeState) {
	t.Helper()
	original := creditDisableProbeFn
	creditDisableProbeFn = func(ctx context.Context, m *Manager, entry pluginapi.HostAuthFileEntry) creditProbeState {
		return state
	}
	resetCreditProbeForRound()
	t.Cleanup(func() {
		creditDisableProbeFn = original
		resetCreditProbeForRound()
	})
}

// readCreditAuthMap 读取凭据文件为 map，供断言键存在性与取值。
// [参数] t：测试上下文；path：凭据文件路径。
// [返回] 凭据顶层的键值映射。
func readCreditAuthMap(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read auth: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal auth: %v", err)
	}
	return doc
}

// writeCreditDisabled 把夹具凭据改为「本机制停用」态：disabled 加三个归属键。
// [参数] t：测试上下文；path：凭据文件路径。
// [返回] 无。
func writeCreditDisabled(t *testing.T, path string) {
	t.Helper()
	doc := readCreditAuthMap(t, path)
	doc["disabled"] = true
	doc[creditDisableKey] = true
	doc[creditDisableBelowKey] = creditDisableBelow
	doc[creditDisableAtKey] = time.Now().UTC().Format(time.RFC3339)
	writeCreditAuthMap(t, path, doc)
}

// writeManualDisabled 把夹具凭据改为「用户手工停用」态：只有 disabled，没有归属键。
// [参数] t：测试上下文；path：凭据文件路径。
// [返回] 无。
func writeManualDisabled(t *testing.T, path string) {
	t.Helper()
	doc := readCreditAuthMap(t, path)
	doc["disabled"] = true
	writeCreditAuthMap(t, path, doc)
}

// writeCreditAuthMap 把 map 写回凭据文件。
// [参数] t：测试上下文；path：凭据文件路径；doc：顶层键值映射。
// [返回] 无。
func writeCreditAuthMap(t *testing.T, path string, doc map[string]any) {
	t.Helper()
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal auth: %v", err)
	}
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		t.Fatalf("write auth: %v", err)
	}
}

// TestCreditTierFor 锁定分级判档边界：硬禁用线 20、保活线 50，未知形态不降级。
// [参数] t：测试上下文。
// [返回] 无。
func TestCreditTierFor(t *testing.T) {
	// 默认阈值：硬禁用线 20、保活线 100。
	thresholds := defaultCreditThresholds()
	cases := []struct {
		name   string
		credit string
		want   creditTier
	}{
		{name: "numeric zero", credit: "0", want: creditTierDisabled},
		{name: "below disable line", credit: "19.99", want: creditTierDisabled},
		{name: "exactly disable line", credit: "20", want: creditTierPreserve},
		{name: "mid preserve", credit: "35", want: creditTierPreserve},
		{name: "below preserve line", credit: "99.999", want: creditTierPreserve},
		{name: "exactly preserve line", credit: "100", want: creditTierNormal},
		{name: "above preserve line", credit: "1200", want: creditTierNormal},
		{name: "empty unknown", credit: "", want: creditTierNormal},
		{name: "with unit unknown", credit: "100 积分", want: creditTierNormal},
		{name: "malformed unknown", credit: "abc", want: creditTierNormal},
		{name: "negative unknown", credit: "-1", want: creditTierNormal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := creditTierFor(tc.credit, thresholds); got != tc.want {
				t.Fatalf("creditTierFor(%q) = %d, want %d", tc.credit, got, tc.want)
			}
		})
	}
}

// TestCreditTierForHonorsConfiguredThresholds 验证阈值可配：改阈值即改判档边界。
//
// 这是「积分低于 100 就禁用」这类运营诉求的落点：保活线可以调，
// 硬禁用线也可以调，且两者互相独立。
// [参数] t：测试上下文。
// [返回] 无。
func TestCreditTierForHonorsConfiguredThresholds(t *testing.T) {
	thresholds := creditThresholds{disable: 50, preserve: 200, reenable: 200}
	cases := []struct {
		credit string
		want   creditTier
	}{
		{credit: "49", want: creditTierDisabled},
		{credit: "50", want: creditTierPreserve},
		{credit: "199", want: creditTierPreserve},
		{credit: "200", want: creditTierNormal},
	}
	for _, tc := range cases {
		if got := creditTierFor(tc.credit, thresholds); got != tc.want {
			t.Fatalf("creditTierFor(%q) with thresholds %+v = %d, want %d", tc.credit, thresholds, got, tc.want)
		}
	}
}

// TestDisableForLowCreditsPreservesFields 验证禁用只改自有键与 disabled，
// token/refresh/priority/region/自定义字段一律原样保留。
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableForLowCreditsPreservesFields(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "5")
	if err := m.disableForLowCredits(context.Background(), entry, "5"); err != nil {
		t.Fatalf("disableForLowCredits: %v", err)
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true {
		t.Fatalf("disabled = %v, want true", doc["disabled"])
	}
	if doc[creditDisableKey] != true {
		t.Fatalf("ownership marker = %v, want true", doc[creditDisableKey])
	}
	if _, ok := doc[creditDisableBelowKey]; !ok {
		t.Fatalf("missing %s", creditDisableBelowKey)
	}
	if _, ok := doc[creditDisableAtKey]; !ok {
		t.Fatalf("missing %s", creditDisableAtKey)
	}
	for _, key := range []string{"access_token", "refresh_token", "priority", "region", "custom_field"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("field %q dropped by disable", key)
		}
	}
	if doc["priority"] != float64(30) {
		t.Fatalf("priority = %v, want 30", doc["priority"])
	}
}

// TestGradeCreditForAuthDisablesLowCredit 验证扫描入口对低积分授权账号写盘停用。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthDisablesLowCredit(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "5")
	m.gradeCreditForAuth(context.Background(), entry)
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true || doc[creditDisableKey] != true {
		t.Fatalf("low-credit auth should be disabled by this mechanism: %+v", doc)
	}
}

// TestGradeCreditForAuthReenableNeedsProbe 验证恢复必须探活：
// 失败保持停用，成功清归属键且解停用。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthReenableNeedsProbe(t *testing.T) {
	t.Run("probe failed keeps disabled", func(t *testing.T) {
		m, entry, path := creditDisableFixture(t, "100")
		writeCreditDisabled(t, path)
		withCreditProbe(t, false)
		m.gradeCreditForAuth(context.Background(), entry)
		doc := readCreditAuthMap(t, path)
		if doc["disabled"] != true || doc[creditDisableKey] != true {
			t.Fatalf("recovered without a successful probe: %+v", doc)
		}
	})
	t.Run("probe ok reenables", func(t *testing.T) {
		m, entry, path := creditDisableFixture(t, "100")
		writeCreditDisabled(t, path)
		withCreditProbe(t, true)
		m.gradeCreditForAuth(context.Background(), entry)
		doc := readCreditAuthMap(t, path)
		if doc["disabled"] != false {
			t.Fatalf("disabled = %v, want false", doc["disabled"])
		}
		for _, key := range []string{creditDisableKey, creditDisableBelowKey, creditDisableAtKey} {
			if _, ok := doc[key]; ok {
				t.Fatalf("ownership key %q should be cleared", key)
			}
		}
	})
}

// TestGradeCreditForAuthReenableHysteresis 验证恢复滞回：积分低于恢复线 100 时
// 账号保持停用，即使探活成功。
//
// 为什么必须滞回：硬禁用线是 20、恢复线是 100，快照最长可陈旧 2 小时。
// 若恢复线等于硬禁用线，一个刚被停用、快照仍显示 21 的账号会在下一轮
// 立刻恢复，随后又被 402 打回禁用，形成 禁用→恢复→再 402→再禁用 的振荡。
//
// 恢复线 100 是可达的：生产实测签到每日可补 400~1000 积分，领取后会员余额
// 由 0 变 1000。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthReenableHysteresis(t *testing.T) {
	cases := []struct {
		name   string
		credit string
		// wantDisabled 是账号在本轮扫描后是否仍处于停用态。
		wantDisabled bool
	}{
		// 35 分落在保活档（20~100）：低于恢复线，保持停用。
		{name: "preserve tier stays disabled", credit: "35", wantDisabled: true},
		// 99.999 仍在恢复线之下：即使贴着保活线上沿也不放回。
		{name: "just below reenable line stays disabled", credit: "99.999", wantDisabled: true},
		// 100 分到达恢复线：探活通过即恢复。
		{name: "at reenable line recovers", credit: "100", wantDisabled: false},
		{name: "above reenable line recovers", credit: "1000", wantDisabled: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, entry, path := creditDisableFixture(t, tc.credit)
			writeCreditDisabled(t, path)
			withCreditProbe(t, true)
			m.gradeCreditForAuth(context.Background(), entry)
			doc := readCreditAuthMap(t, path)
			if doc["disabled"] != tc.wantDisabled {
				t.Fatalf("credit=%s disabled = %v, want %v", tc.credit, doc["disabled"], tc.wantDisabled)
			}
			// 保持停用时归属标记必须还在，否则账号会被其它路径接管。
			if tc.wantDisabled {
				if _, ok := doc[creditDisableKey]; !ok {
					t.Fatalf("credit=%s ownership marker lost while still disabled", tc.credit)
				}
			} else if _, ok := doc[creditDisableKey]; ok {
				t.Fatalf("credit=%s ownership marker must be cleared after recovery", tc.credit)
			}
		})
	}
}

// TestGradeCreditForAuthReenableNeedsReenableLine 验证探活通过但积分未到恢复线时
// 仍保持停用（滞回判据优先于探活判据）。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthReenableNeedsReenableLine(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "50")
	writeCreditDisabled(t, path)
	withCreditProbe(t, true)
	m.gradeCreditForAuth(context.Background(), entry)
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true || doc[creditDisableKey] != true {
		t.Fatalf("account below reenable line must stay disabled: %+v", doc)
	}
}

// TestGradeCreditForAuthRespectsManualDisable 验证归属隔离：
// 用户手工停用的账号（无本机制归属键）即使积分回升也不接管。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthRespectsManualDisable(t *testing.T) {
	m, entry, path := creditDisableFixture(t, "100")
	writeManualDisabled(t, path)
	withCreditProbe(t, true)
	m.gradeCreditForAuth(context.Background(), entry)
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true {
		t.Fatalf("manually disabled account must not be reenabled: %+v", doc)
	}
	if _, ok := doc[creditDisableKey]; ok {
		t.Fatal("manual disable should not acquire this mechanism's ownership marker")
	}
}

// TestGradeCreditForAuthSkipsAPIKey 验证 API Key 账号完全不纳入自动禁用/恢复。
// [参数] t：测试上下文。
// [返回] 无。
func TestGradeCreditForAuthSkipsAPIKey(t *testing.T) {
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	dir := t.TempDir()
	path := filepath.Join(dir, "minimax-api.json")
	raw := `{"type":"minimax","id":"api-test","key_type":"api","api_key":"sk-x","region":"cn","disabled":false}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write api record: %v", err)
	}
	entry := pluginapi.HostAuthFileEntry{AuthIndex: "idx-api", Name: "minimax-api.json", Path: path, ID: "api-test", Provider: ProviderID, Type: ProviderID}
	setPanelCacheForTest(entry.AuthIndex, &quotaSnapshot{Credit: "0", FetchedAt: time.Now().UTC().Format(time.RFC3339)}, nil)
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	m.gradeCreditForAuth(context.Background(), entry)
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] == true {
		t.Fatalf("API key account must not be disabled: %+v", doc)
	}
}

// TestCreditSnapshotStaleTreatedAsUnknown 验证超过 2h 的快照按未知处理，
// 避免陈旧数据把已签到回升的账号误判为仍没钱。
// [参数] t：测试上下文。
// [返回] 无。
func TestCreditSnapshotStaleTreatedAsUnknown(t *testing.T) {
	withTempPanelSnapshotDir(t)
	resetPanelCacheForTest()
	stale := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	setPanelCacheForTest("idx-stale", &quotaSnapshot{Credit: "0", FetchedAt: stale}, nil)
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	if got := m.creditSnapshotFor("idx-stale"); got != nil {
		t.Fatalf("stale snapshot should be unknown, got %+v", got)
	}
}

// TestAuthRecordPreservesCreditMarkers 验证三个归属键建模进 authRecord，
// 令牌续期整文件重写不会把它们擦除（与 priority 被擦除同类）。
// [参数] t：测试上下文。
// [返回] 无。
func TestAuthRecordPreservesCreditMarkers(t *testing.T) {
	raw := []byte(`{"type":"minimax-oauth","id":"x","key_type":"oauth","access_token":"t","low_credit_disable":true,"low_credit_disable_below":20,"low_credit_disable_at":"2026-12-13T04:00:00Z"}`)
	var record authRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	if !record.LowCreditDisable {
		t.Fatal("low_credit_disable not modeled")
	}
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("unmarshal round-trip: %v", err)
	}
	if back[creditDisableKey] != true {
		t.Fatalf("ownership marker lost on rewrite: %+v", back)
	}
	if _, ok := back[creditDisableBelowKey]; !ok {
		t.Fatalf("%s lost on rewrite", creditDisableBelowKey)
	}
}

// TestRetireIfSuperseded 验证实例守卫：标记文件属于另一个活跃实例时，
// 本实例判定被取代，常驻循环必须退出（不再写盘）。
// [参数] t：测试上下文。
// [返回] 无。
func TestRetireIfSuperseded(t *testing.T) {
	withTempInstanceMarker(t)
	claimPluginInstance()
	marker := pluginInstancePath()
	// 1. 写「后继实例」标记：前缀不同但 pid 是本进程（活跃），应判为被取代。
	successor := "successor-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(marker, []byte(successor), 0o644); err != nil {
		t.Fatalf("write successor marker: %v", err)
	}
	if !retireIfSuperseded("test loop") {
		t.Fatal("want superseded by successor instance")
	}
}

// withTempInstanceMarker 把守卫标记重定向到临时目录，避免测试触碰真实实例标记。
// [参数] t：测试上下文。
// [返回] 无。
func withTempInstanceMarker(t *testing.T) {
	t.Helper()
	previous := instanceMarkerPath
	instanceMarkerPath = filepath.Join(t.TempDir(), "instance-marker")
	t.Cleanup(func() { instanceMarkerPath = previous })
}

// TestCreditDisableTaskSkipsWriteWhenSuperseded 验证守卫真正阻止写盘：
// 被后继实例取代后，扫描循环不得改动凭据文件。
// [参数] t：测试上下文。
// [返回] 无。
func TestCreditDisableTaskSkipsWriteWhenSuperseded(t *testing.T) {
	withTempInstanceMarker(t)
	claimPluginInstance()
	m, _, path := creditDisableFixture(t, "5")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read auth before: %v", err)
	}
	// 1. 让标记属于另一个活跃实例，本实例应被判定为旧世代。
	successor := "successor-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(pluginInstancePath(), []byte(successor), 0o644); err != nil {
		t.Fatalf("write successor marker: %v", err)
	}
	m.runCreditDisableTask()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read auth after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("superseded instance must not rewrite auth file; before=%s after=%s", before, after)
	}
}

// TestCreditDisableTaskLifecycle 验证周期任务的启停：注销后 done 关闭、字段清空。
// [参数] t：测试上下文。
// [返回] 无。
func TestCreditDisableTaskLifecycle(t *testing.T) {
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	stop, done := make(chan struct{}), make(chan struct{})
	m.mu.Lock()
	m.creditStop, m.creditDone = stop, done
	m.mu.Unlock()
	m.startCreditDisableTask(stop, done)
	closed := m.closeCreditDisableTask()
	if closed == nil {
		t.Fatal("closeCreditDisableTask returned nil")
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("credit disable task did not stop")
	}
	m.mu.Lock()
	stopped := m.creditStop == nil && m.creditDone == nil
	m.mu.Unlock()
	if !stopped {
		t.Fatal("credit task fields not cleared after close")
	}
}

// TestResetCreditProbeForRound 验证探活缓存每轮清空，避免上一轮结论跨轮生效。
// [参数] t：测试上下文。
// [返回] 无。
func TestResetCreditProbeForRound(t *testing.T) {
	key := creditProbeKey(pluginapi.HostAuthFileEntry{AuthIndex: "idx-reset"})
	creditDisableMu.Lock()
	creditDisableProbe[key] = creditProbeState{Verdict: creditProbeValid, Known: true}
	creditDisableMu.Unlock()
	resetCreditProbeForRound()
	creditDisableMu.Lock()
	_, seen := creditDisableProbe[key]
	creditDisableMu.Unlock()
	if seen {
		t.Fatal("probe cache not cleared for new round")
	}
}
