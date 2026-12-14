package main

import (
	"os"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 余额轮询器与生命周期挂点（2026-12-13）。
//
// 判据：开关关闭时循环不启动；注册后循环启动、quiesce 后循环停止；
// 手动禁用的账号不得被自动解禁；退役实例不得写盘。

// TestStartBalanceLoopSkipsWhenGuardDisabled 验证开关关闭时不启动循环。
func TestStartBalanceLoopSkipsWhenGuardDisabled(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{BalanceGuardEnabled: boolPtr(false)})
	stopBalanceLoop()
	startBalanceLoop()
	if balanceLoopCancel != nil {
		t.Fatal("the balance loop must not start when the guard is disabled")
	}
}

// TestStartAndStopBalanceLoop 验证启停后循环状态正确。
func TestStartAndStopBalanceLoop(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{BalanceGuardEnabled: boolPtr(true)})
	stopBalanceLoop()
	startBalanceLoop()
	if balanceLoopCancel == nil {
		t.Fatal("the balance loop must start after registration")
	}
	stopBalanceLoop()
	if balanceLoopCancel != nil {
		t.Fatal("the balance loop must stop after quiesce")
	}
}

// TestBalanceLoopGenerationInvalidatesOldLoop 验证世代号让旧循环退出。
//
// 热重载后旧实例的循环仍在跑，世代号必须让它在下一次唤醒时自行退出。
func TestBalanceLoopGenerationInvalidatesOldLoop(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	stopBalanceLoop()
	startBalanceLoop()
	first := balanceLoopGeneration
	startBalanceLoop()
	if balanceLoopGeneration == first {
		t.Fatal("the generation must advance on restart")
	}
	if !balanceLoopCurrent(balanceLoopGeneration) {
		t.Error("the newest generation must be current")
	}
	if balanceLoopCurrent(first) {
		t.Error("the previous generation must not be current")
	}
	stopBalanceLoop()
}

// TestSyncAccountBalanceStateSkipsManualDisable 验证手动禁用不被接管。
//
// 手动禁用是运营侧意图，插件没有归属指纹时不得动它。
func TestSyncAccountBalanceStateSkipsManualDisable(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	record := &rpcHostAuthGetResponse{
		Name: "deveco-u-1.json",
		Path: "/nonexistent/deveco-u-1.json",
		JSON: []byte(`{"uid":"u-1","disabled":true}`),
	}
	syncAccountBalanceState(balanceSyncParams{Record: record, State: balanceStateAvailable})
	if _, err := os.Stat(record.Path); err == nil {
		t.Error("the credential file must not be touched for a manually disabled account")
	}
}

// TestSyncAccountBalanceStateSkipsUnknownState 验证未知状态不动账号。
func TestSyncAccountBalanceStateSkipsUnknownState(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	record := &rpcHostAuthGetResponse{
		Name: "deveco-u-1.json",
		Path: "/nonexistent/deveco-u-1.json",
		JSON: []byte(`{"uid":"u-1"}`),
	}
	syncAccountBalanceState(balanceSyncParams{Record: record, State: balanceStateUnknown})
	if _, err := os.Stat(record.Path); err == nil {
		t.Error("the credential file must not be touched for an unknown balance state")
	}
}

// TestActiveInstanceGuardRejectsRetiredVersion 验证退役实例不得写盘。
func TestActiveInstanceGuardRejectsRetiredVersion(t *testing.T) {
	original := activeGuardFetch
	defer func() { activeGuardFetch = original }()
	activeGuardFetch = func() string {
		return "plugins/linux/amd64/deveco-provider-v0.0.1.so"
	}
	if activeInstanceIsCurrent() {
		t.Error("a retired instance must not be treated as current")
	}
	if ensureActiveInstanceBeforeWrite() {
		t.Error("a retired instance must not be allowed to write")
	}
}

// TestActiveInstanceGuardAcceptsCurrentVersion 验证活跃实例可写盘。
func TestActiveInstanceGuardAcceptsCurrentVersion(t *testing.T) {
	original := activeGuardFetch
	defer func() { activeGuardFetch = original }()
	activeGuardFetch = func() string {
		return "plugins/linux/amd64/deveco-provider-v" + pluginVersion + ".so"
	}
	if !activeInstanceIsCurrent() {
		t.Error("the current instance must be accepted")
	}
	if !ensureActiveInstanceBeforeWrite() {
		t.Error("the current instance must be allowed to write")
	}
}

// TestActiveInstanceGuardPassesWhenHostPathUnknown 验证宿主查不到时放行。
//
// 未知不等于已退役：宿主接口异常时把账号状态卡住不动更糟。
func TestActiveInstanceGuardPassesWhenHostPathUnknown(t *testing.T) {
	original := activeGuardFetch
	defer func() { activeGuardFetch = original }()
	activeGuardFetch = func() string { return "" }
	if !activeInstanceIsCurrent() {
		t.Error("an unknown host path must not block writes")
	}
}

// TestBalanceCheckIntervalRespectsMinimum 验证轮询周期下限。
func TestBalanceCheckIntervalRespectsMinimum(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{BalanceCheckIntervalSecs: intPtr(5)})
	if got := currentConfig().balanceCheckIntervalSeconds(); got != minBalanceCheckIntervalSecs {
		t.Errorf("interval = %d, want %d", got, minBalanceCheckIntervalSecs)
	}
	setConfigForTest(featureConfig{BalanceCheckIntervalSecs: intPtr(900)})
	if got := currentConfig().balanceCheckIntervalSeconds(); got != 900 {
		t.Errorf("interval = %d, want 900", got)
	}
}

// TestBalanceCheckIntervalDefaultsTo900 验证未配置时的默认轮询周期。
//
// 默认值必须与实施计划口径一致：上游配额按小时窗口刷新，
// 轮询比刷新窗口更密只会多打上游、不会更早发现额度变化。
func TestBalanceCheckIntervalDefaultsTo900(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	if got := currentConfig().balanceCheckIntervalSeconds(); got != 900 {
		t.Errorf("default interval = %d, want 900", got)
	}
	if defaultBalanceCheckIntervalSecs != 900 {
		t.Errorf("defaultBalanceCheckIntervalSecs = %d, want 900", defaultBalanceCheckIntervalSecs)
	}
}

// TestIsDevEcoAuthEntryMatchesOwnProviderOnly 验证只认本插件凭据。
func TestIsDevEcoAuthEntryMatchesOwnProviderOnly(t *testing.T) {
	entries := []pluginapi.HostAuthFileEntry{
		{Name: "other-1.json", Provider: "other-provider", AuthIndex: "1"},
		{Name: "deveco-1.json", Provider: providerName, AuthIndex: "2"},
	}
	if isDevEcoAuthEntry(entries[0]) {
		t.Error("a foreign provider entry must not be recognised as ours")
	}
	if !isDevEcoAuthEntry(entries[1]) {
		t.Error("our own provider entry must be recognised")
	}
}

// boolPtr 返回布尔指针。
func boolPtr(v bool) *bool { return &v }

// intPtr 返回整数指针。
func intPtr(v int) *int { return &v }
