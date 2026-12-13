// failover_state_test.go 锁定 sidecar 的现行契约：它只承载「账号级永久封禁」。
//
// 2026-12-13 退役写盘禁用后，本文件的语义整体反转：
// 原先它验证「账号被本插件写盘禁用 → 跨重启仍被路由排除」，现在验证
// 「账号被上游 11140 永久封禁 → 跨重启仍被路由排除」，而退役前那类
// 「写盘禁用」条目在启动清理后必须从文件里物理消失。
//
// 为什么仍需单独成文件：这里验证的不是「写盘成功」，而是「写盘不生效 /
// 宿主没吸收 / 插件热重载」这三种情况下路由判据仍然排除该账号。
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// isolateFailoverState 把 sidecar 指向临时文件，并在用例结束时还原。
// 生产默认落在 <CPA root>/data/，测试绝不能写到那里。
// [参数] t：测试上下文。
// [返回] 无（还原登记在 t.Cleanup）。
// 最近修改时间：2026-10-27；改动原因：新增。
func isolateFailoverState(t *testing.T) {
	t.Helper()
	restore := isolateFailoverStatePathForTest(filepath.Join(t.TempDir(), "workbuddy-failover.json"))
	t.Cleanup(restore)
}

// TestPermanentBanSurvivesPluginRestartInSidecar 是本轮改动的核心回归：
// 账号被永久封禁后插件重启（内存全空、只剩 sidecar 文件），路由判据必须仍然排除它。
//
// 变异方向：删掉 isAccountCoolingDown 里的永久封禁分支，或让
// failoverStateMarkPermanent 不落盘，本用例都会失败——这正是修复前的真实缺陷。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「写盘禁用跨重启存活」改为「永久封禁跨重启存活」。
func TestPermanentBanSurvivesPluginRestartInSidecar(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)

	const authID = "wb-restart"
	// 1. 永久封禁：写下 sidecar + 内存集合，模拟一次真实 11140 后的完整状态。
	failoverStateMarkPermanent(authID, "glm-4.6")
	if !isAccountCoolingDown(authID) {
		t.Fatal("永久封禁后应立即被路由判据排除")
	}

	// 2. 模拟插件热重载 / 进程重启：内存集合与内存冷却全清，磁盘 sidecar 保留。
	clearPermanentBansForTest()
	clearFailoverStates()
	resetFailoverStateForTest()

	// 3. 关键断言：内存已空，但 sidecar 仍让该账号被排除。
	if !failoverStateIsPermanent(authID) {
		t.Fatal("重启后 sidecar 必须仍能提供永久封禁判据")
	}
	if !isAccountCoolingDown(authID) {
		t.Fatal("重启后 sidecar 未生效：账号会重新接流量（写盘未生效场景的真实缺陷）")
	}
}

// TestPermanentBanRecordsModelInSidecar 验证 sidecar 记录封禁模型名。
// 模型名供面板展示与人工诊断；拿不到就只剩一个「被封了」的黑盒结论。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「探活回放模型」改为「面板展示用模型名」。
func TestPermanentBanRecordsModelInSidecar(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)

	const authID = "wb-model"
	failoverStateMarkPermanent(authID, "deepseek-v4.1-flash")
	resetFailoverStateForTest()

	entry, ok := failoverStateGet(authID)
	if !ok {
		t.Fatal("重启后应从 sidecar 读回该账号")
	}
	if entry.Model != "deepseek-v4.1-flash" {
		t.Fatalf("sidecar 模型 = %q, want deepseek-v4.1-flash", entry.Model)
	}
	if !entry.Permanent {
		t.Fatal("sidecar 应记录永久封禁")
	}
}

// TestPermanentBanClearedRemovesSidecarEntry 验证清除永久封禁会同步清掉 sidecar。
// 只清内存会让账号在重启后重新被排除，形成「盘上已启用、插件却回不来」的反向死锁。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「解除禁用清 sidecar」改为「清除永久封禁清 sidecar」。
func TestPermanentBanClearedRemovesSidecarEntry(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-clear", "idx-clear", nil)

	failoverStateMarkPermanent("wb-clear", "glm-4.6")
	if !failoverStateIsPermanent("wb-clear") {
		t.Fatal("封禁后 sidecar 应记录")
	}
	if err := clearPermanentBanned("wb-clear"); err != nil {
		t.Fatalf("清除永久封禁失败: %v", err)
	}
	if failoverStateIsPermanent("wb-clear") {
		t.Fatal("清除后 sidecar 应清除，否则重启后仍被排除")
	}
	if isAccountCoolingDown("wb-clear") {
		t.Fatal("清除后账号必须恢复可路由")
	}
}

// TestPermanentBanRecordedWhenHostDocUnavailable 验证宿主文档读不到时仍写下 sidecar。
// 这种情况下写盘通道整体不可用，sidecar 是唯一的排除来源；若此处直接放弃，
// 坏号会继续接流量——正是本轮要解决的问题。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「写盘禁用」改为「永久封禁」。
func TestPermanentBanRecordedWhenHostDocUnavailable(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-nodoc", "idx-nodoc", nil)
	// 让物理文档读取失败，模拟宿主 spool 未就绪。
	origGetPhysical := failoverGetPhysicalFn
	t.Cleanup(func() { failoverGetPhysicalFn = origGetPhysical })
	failoverGetPhysicalFn = func(string) (*hostAuthPhysical, error) {
		return nil, os.ErrNotExist
	}

	markPermanentBanned("wb-nodoc", "glm-4.6")

	if !failoverStateIsPermanent("wb-nodoc") {
		t.Fatal("宿主文档不可用时 sidecar 必须记录永久封禁")
	}
	resetFailoverStateForTest()
	if !isAccountCoolingDown("wb-nodoc") {
		t.Fatal("重启后仍应排除该账号")
	}
}

// TestRetiredDisableEntriesAreDroppedOnLoad 验证退役前的「写盘禁用」存量条目
// 在载入时被丢弃，不再参与路由排除。
//
// 为什么必须：退役后插件不再写盘禁用，但 sidecar 里可能还留着旧条目。
// 继续认它等于凭空多出一层无法解释的路由排除——账号明明可用却被跳过。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestRetiredDisableEntriesAreDroppedOnLoad(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)
	path := failoverStatePath()
	legacy := `{
  "version": 1,
  "updated_at": "2026-12-11T01:59:00Z",
  "accounts": {
    "legacy-disabled": {"disabled": true, "model": "glm-4.6", "at": "2026-12-11T01:59:00Z"}
  }
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写入存量 sidecar 失败: %v", err)
	}
	resetFailoverStateForTest()

	if failoverStateIsPermanent("legacy-disabled") {
		t.Fatal("退役前的写盘禁用条目不得被识别为永久封禁")
	}
	if isAccountCoolingDown("legacy-disabled") {
		t.Fatal("退役前的写盘禁用条目不得参与路由排除")
	}
}

// TestSidecarIgnoresCorruptFile 验证损坏的 sidecar 不会让插件崩溃或误禁。
// 读取失败一律按空状态处理：丢一次封禁记录只会让号多接一点流量，
// panic 会让整插件不可用。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「损坏文件按空状态」改为「永久封禁语境」。
func TestSidecarIgnoresCorruptFile(t *testing.T) {
	resetFailover(t)
	path := filepath.Join(t.TempDir(), "workbuddy-failover.json")
	restore := isolateFailoverStatePathForTest(path)
	t.Cleanup(restore)
	if err := os.WriteFile(path, []byte("{not valid json"), 0o600); err != nil {
		t.Fatalf("写入损坏文件失败: %v", err)
	}

	if failoverStateIsPermanent("wb-corrupt") {
		t.Fatal("损坏文件应按空状态处理，不得误判为永久封禁")
	}
	// 写一次仍应正常：损坏文件不应阻断后续落盘。
	failoverStateMarkPermanent("wb-corrupt", "glm-4.6")
	if !failoverStateIsPermanent("wb-corrupt") {
		t.Fatal("损坏文件后应能重新写入并生效")
	}
}

// TestPermanentBanMarkIsIdempotent 验证同账号同模型重复标记不重复落盘。
// 连续失败可能高频触发封禁，每次写盘等于把失败放大成磁盘 IO。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「写盘禁用幂等」改为「永久封禁幂等」。
func TestPermanentBanMarkIsIdempotent(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)

	failoverStateMarkPermanent("wb-idem", "glm-4.6")
	path := failoverStatePath()
	first, err := os.Stat(path)
	if err != nil {
		t.Fatalf("首次落盘后文件应存在: %v", err)
	}
	failoverStateMarkPermanent("wb-idem", "glm-4.6")
	second, err := os.Stat(path)
	if err != nil {
		t.Fatalf("二次调用后文件应存在: %v", err)
	}
	if !first.ModTime().Equal(second.ModTime()) {
		t.Fatal("同账号同模型重复标记不应重复写盘")
	}
}

// TestPermanentBanNormalizesKeys 验证文件名 / UID / auth_index 三种形态
// 归一到同一个 sidecar 键，否则「记账写一个键、路由查另一个键」会漏排除。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：由「写盘禁用归一」改为「永久封禁归一」。
func TestPermanentBanNormalizesKeys(t *testing.T) {
	resetFailover(t)
	isolateFailoverState(t)

	failoverStateMarkPermanent("workbuddy-abc123.json", "glm-4.6")
	for _, alias := range []string{"abc123", "workbuddy-abc123", "WORKBUDDY-ABC123.JSON"} {
		if !failoverStateIsPermanent(alias) {
			t.Fatalf("别名 %q 应命中同一条 sidecar 记录", alias)
		}
	}
}

// forceHostEnabledInList 让宿主列表对所有账号都报 enabled，模拟「写盘未被吸收」。
// 覆盖 failoverListFn 而不是改假盘文档：改文档会同时改变物理读盘结果，
// 两者一起变就造不出分叉，等于用例自证其结论。
// [参数] t：测试上下文。
// [返回] 无（还原登记在 t.Cleanup）。
// 最近修改时间：2026-10-27；改动原因：新增。
func forceHostEnabledInList(t *testing.T) {
	t.Helper()
	origList := failoverListFn
	t.Cleanup(func() { failoverListFn = origList })
	failoverListFn = func() ([]pluginapi.HostAuthFileEntry, error) {
		files, err := origList()
		if err != nil {
			return nil, err
		}
		for i := range files {
			files[i].Disabled = false
		}
		return files, nil
	}
}

// resetFailoverStateForTest 清空内存镜像与载入标记，仅供测试使用。
//
// 它刻意保留磁盘文件：「重启后状态仍在」这条契约正需要「只清内存、留盘上文件」
// 来复刻。要在用例之间彻底清场请用 clearFailoverStateForTest。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-10-27；改动原因：新增，避免并发用例互相污染。
func resetFailoverStateForTest() {
	failoverStateMu.Lock()
	failoverStateAccounts = make(map[string]failoverStateEntry)
	failoverStateLoaded = false
	failoverStateMu.Unlock()
}

// clearFailoverStateForTest 清空内存镜像并删除磁盘 sidecar，仅供测试清场使用。
//
// 为什么必须连磁盘一起清：sidecar 是进程级共享状态，用例 A 写下的条目会留在
// 文件里，用例 B 首次读取时被重新载入，于是 B 里的假账号凭空处于封禁中——
// 表现为「单独跑通过、整套跑失败」的随机 FAIL。生产路径绝不调用它：生产只能
// 按账号逐个清除，整表删除等于把所有封禁账号一次性放回路由。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-10-27；改动原因：新增，补齐测试清场对磁盘状态的覆盖。
func clearFailoverStateForTest() {
	path := ""
	failoverStateMu.Lock()
	path = failoverStatePath()
	failoverStateAccounts = make(map[string]failoverStateEntry)
	failoverStateLoaded = false
	failoverStateMu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
}

// isolateFailoverStatePathForTest 把 sidecar 指向调用方提供的临时文件，返回还原函数。
// 测试里用它把状态隔离到 t.TempDir()，避免用例之间经由真实 data 目录互相污染，
// 也避免测试写到生产插件目录。
// [参数] path：临时文件路径。
// [返回] 还原函数。
// 最近修改时间：2026-10-27；改动原因：新增。
func isolateFailoverStatePathForTest(path string) func() {
	failoverStateMu.Lock()
	old := failoverStatePathOverride
	failoverStatePathOverride = path
	failoverStateAccounts = make(map[string]failoverStateEntry)
	failoverStateLoaded = false
	failoverStateMu.Unlock()
	return func() {
		failoverStateMu.Lock()
		failoverStatePathOverride = old
		failoverStateAccounts = make(map[string]failoverStateEntry)
		failoverStateLoaded = false
		failoverStateMu.Unlock()
	}
}
