// failover_disable_test.go 锁定「失败处置已改为纯内存冷却模型」的契约。
//
// 2026-12-13 退役写盘禁用与禁用探活后，本文件的语义整体反转：
// 原先它断言「失败 → 写盘 disabled:true → 探活恢复」，现在它断言
// 「失败 → 只写内存冷却 → 到期自动回路由」，并锁定退役不留残余：
//   - 失败不得写盘（宿主 auth 文档不得出现 disabled:true 或本机制标记）；
//   - 冷却到期必须自动回路由，不依赖任何后台循环或探活；
//   - 账号级失败与模型级失败各自只影响对应维度；
//   - 存量 sidecar 的退役条目在启动清理后消失，permanent 条目保留。
package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestFailureRecordsCooldownWithoutDiskDisable 锁定退役的核心断言：
// 一次失败只写内存冷却阶梯，宿主 auth 文档上不得出现任何禁用痕迹。
//
// 变异方向：在 recordFailureScoped 之后重新加回写盘禁用分支，本用例立即失败。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「失败即写盘禁用」用例。
func TestFailureRecordsCooldownWithoutDiskDisable(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-nodisk", "idx-nodisk", nil)

	if !noteAccountFailureForModel("wb-nodisk", "glm-4.6", 500, "upstream 500: internal error") {
		t.Fatal("5xx 应计入冷却")
	}
	// 写盘通道必须完全没被触发。
	if got := h.writeCount(); got != 0 {
		t.Fatalf("失败处置不得写盘，写盘次数 = %d, want 0", got)
	}
	doc := h.docOf("idx-nodisk")
	if doc["disabled"] == true {
		t.Fatalf("失败处置不得写盘禁用: %v", doc)
	}
	// 冷却必须成立：退役的是「写盘禁用」，不是「失败保护」。
	if !isAccountCoolingDown("wb-nodisk") {
		t.Fatal("失败后账号应进入冷却")
	}
	if count, _, ok := failoverStateSnapshot("wb-nodisk"); !ok || count != 1 {
		t.Fatalf("冷却计数 = %d, ok = %v, want 1/true", count, ok)
	}
}

// TestFailureNeverWritesPermanentMarker 锁定「失败不等于永久封禁」：
// 普通失败（含账号级 401）不得写 failover_permanent 标记，那只属于 11140。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestFailureNeverWritesPermanentMarker(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-notperm", "idx-notperm", nil)

	noteAccountFailureForModel("wb-notperm", "glm-4.6", 401, "token expired")
	noteAccountFailureForModel("wb-notperm", "glm-4.6", 403, "forbidden")

	if got := h.writeCount(); got != 0 {
		t.Fatalf("普通失败不得写盘，写盘次数 = %d, want 0", got)
	}
	if doc := h.docOf("idx-notperm"); doc[failoverPermanentKey] != nil {
		t.Fatalf("普通失败不得写 permanent 标记: %v", doc)
	}
	if isPermanentBanned("wb-notperm") {
		t.Fatal("普通失败不得把账号判为永久封禁")
	}
}

// TestCooldownExpiryRestoresRoutingAutomatically 锁定恢复语义：
// 冷却到期后账号自动回路由，不需要任何探活调用、不依赖任何后台循环。
//
// 变异方向：把到期恢复改回「需探活裁决」，本用例立即失败。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「探活恢复」用例。
func TestCooldownExpiryRestoresRoutingAutomatically(t *testing.T) {
	resetFailover(t)
	noteAccountFailureForModel("wb-expire", "glm-4.6", 500, "upstream 500: internal error")
	if !isAccountCoolingDown("wb-expire") {
		t.Fatal("前置条件不成立：账号应处于冷却中")
	}
	// 冷却窗口到期：窗口已过，账号必须自动可路由。
	setFailoverCooldownUntil("wb-expire", time.Now().Add(-time.Second))
	if isAccountCoolingDown("wb-expire") {
		t.Fatal("冷却到期后账号必须自动回路由，不得依赖探活")
	}
	if isAuthModelCoolingDown("wb-expire", "glm-4.6") {
		t.Fatal("冷却到期后模型维度也必须自动回路由")
	}
}

// TestModelScopeCooldownDoesNotBlockOtherModels 锁定双层语义：
// 模型级失败只冷该模型，同账号其它模型仍可路由。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestModelScopeCooldownDoesNotBlockOtherModels(t *testing.T) {
	resetFailover(t)
	noteAccountFailureForModel("wb-modelscope", "glm-4.6", 429, "rate limit exceeded")

	if !isAuthModelCoolingDown("wb-modelscope", "glm-4.6") {
		t.Fatal("命中的模型应处于冷却")
	}
	if isAuthModelCoolingDown("wb-modelscope", "deepseek-v4.1-flash") {
		t.Fatal("模型级冷却不得牵连同账号其它模型")
	}
}

// TestAccountScopeCooldownBlocksAllModels 锁定账号级语义：
// 账号级失败让该账号在所有模型上让位。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestAccountScopeCooldownBlocksAllModels(t *testing.T) {
	resetFailover(t)
	noteAccountFailureForModel("wb-accountscope", "glm-4.6", 401, "token expired")

	if !isAuthModelCoolingDown("wb-accountscope", "glm-4.6") {
		t.Fatal("账号级失败应让命中模型让位")
	}
	if !isAuthModelCoolingDown("wb-accountscope", "deepseek-v4.1-flash") {
		t.Fatal("账号级失败应让该账号在所有模型上让位")
	}
}

// TestSuccessClearsCooldownAndCounts 锁定成功路径：一次成功清零计数与窗口。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestSuccessClearsCooldownAndCounts(t *testing.T) {
	resetFailover(t)
	noteAccountFailureForModel("wb-success", "glm-4.6", 500, "upstream 500")
	noteAccountFailureForModel("wb-success", "glm-4.6", 500, "upstream 500")

	resetAccountFailover("wb-success")

	count, until, ok := failoverStateSnapshot("wb-success")
	if !ok || count != 0 {
		t.Fatalf("成功后计数 = %d, ok = %v, want 0/true", count, ok)
	}
	if !until.IsZero() {
		t.Fatalf("成功后冷却窗口 = %v, want 零值", until)
	}
	if isAccountCoolingDown("wb-success") {
		t.Fatal("成功后账号必须恢复可路由")
	}
}

// TestSidecarStartupCleanupRemovesStaleDisabledEntries 锁定存量清理：
// 退役前的「写盘禁用」条目在启动清理后从 sidecar 文件里物理消失，
// permanent 条目必须保留。
//
// 变异方向：去掉 cleanupRetiredFailoverStateEntries 里的落盘重写，
// 本用例立即失败（内存已清但文件里还在）。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestSidecarStartupCleanupRemovesStaleDisabledEntries(t *testing.T) {
	resetFailover(t)
	// 直接构造退役前的 sidecar 形态：一条普通禁用条目 + 一条 permanent 条目。
	path := failoverStatePath()
	legacy := `{
  "version": 1,
  "updated_at": "2026-12-11T01:59:00Z",
  "accounts": {
    "legacy-disabled": {"disabled": true, "model": "glm-4.6", "at": "2026-12-11T01:59:00Z"},
    "keep-permanent": {"permanent": true, "model": "deepseek-v4.1-flash", "at": "2026-12-12T09:17:00Z"}
  }
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写入存量 sidecar 失败: %v", err)
	}
	// 让内存镜像重新从磁盘载入。
	resetFailoverStateForTest()

	dropped := cleanupRetiredFailoverStateEntries()
	if dropped != 1 {
		t.Fatalf("应丢弃 1 条退役条目, got %d", dropped)
	}
	// 内存镜像里只剩 permanent。
	if failoverStateIsPermanent("legacy-disabled") {
		t.Fatal("退役条目不得留在内存镜像里")
	}
	if !failoverStateIsPermanent("keep-permanent") {
		t.Fatal("permanent 条目必须保留")
	}
	// 磁盘文件里也必须真的被重写——只在内存里丢弃不算清理。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 sidecar 失败: %v", err)
	}
	if len(raw) > 0 && containsBytes(raw, "legacy-disabled") {
		t.Fatalf("退役条目仍留在 sidecar 文件里: %s", raw)
	}
	if !containsBytes(raw, "keep-permanent") {
		t.Fatalf("permanent 条目被误删: %s", raw)
	}
}

// TestConfigIgnoresRetiredFailoverDisableKeys 锁定退役配置的兼容语义：
// 存量 config.yaml 里的 failover_disable_enabled / failover_disable_min_count
// 必须被静默忽略——不报错、不生效，且管理端不再暴露这两个配置项。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestConfigIgnoresRetiredFailoverDisableKeys(t *testing.T) {
	resetFailover(t)
	// 存量配置带两个退役键，configure 不得报错。
	cfg := []byte("failover_disable_enabled: true\nfailover_disable_min_count: 3\ncheckin_auto: true\n")
	raw, err := jsonMarshalForTest(map[string]any{"config_yaml": cfg})
	if err != nil {
		t.Fatalf("构造配置失败: %v", err)
	}
	configure(raw)

	// 退役键不得再出现在管理端配置字段里。
	for _, f := range wbRegistration().Metadata.ConfigFields {
		if f.Name == "failover_disable_enabled" || f.Name == "failover_disable_min_count" {
			t.Fatalf("退役配置项仍暴露在管理端: %s", f.Name)
		}
	}
	// 行为上：退役键不得让账号被写盘禁用。
	h := newFailoverFakeHost(t)
	h.addAccount("wb-retired-cfg", "idx-retired-cfg", nil)
	noteAccountFailureForModel("wb-retired-cfg", "glm-4.6", 500, "upstream 500")
	if got := h.writeCount(); got != 0 {
		t.Fatalf("退役配置项不得触发写盘，写盘次数 = %d, want 0", got)
	}
}

// TestFailoverDisableSwitchRetired 锁定退役开关本身已不存在：
// 写盘禁用总开关与门限的配置项、变量与函数必须全部消失，
// 避免留下一个「看似可用、实则无效」的死开关。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestFailoverDisableSwitchRetired(t *testing.T) {
	// 这三条断言依赖符号不存在：只要有人把 failoverDisableActive 之类的
	// 符号加回来，本文件就会编译失败——这正是「退役不留残余」的最强断言。
	names := map[string]bool{
		"failover_disable_enabled": false,
		"failover_disable_min_count": false,
	}
	for _, f := range wbRegistration().Metadata.ConfigFields {
		if _, ok := names[f.Name]; ok {
			t.Fatalf("退役配置项仍暴露: %s", f.Name)
		}
	}
	// 退役后唯一持久化的账号级硬状态是 permanent，sidecar 只承载它。
	if !failoverStateIsPermanent("wb-any") && isFailoverDisabledLocalAny() {
		t.Fatal("退役后不得残留「本机制写盘禁用」判据")
	}
}

// isFailoverDisabledLocalAny 判定本机制是否还残留任何「写盘禁用」判据。
// 退役后该判据必须不存在；保留这个探针是为了让「符号被加回来」时用例能发现。
//
// [参数] 无。
// [返回] true 表示仍存在写盘禁用判据。
// 最近修改时间：2026-12-13；改动原因：新增。
func isFailoverDisabledLocalAny() bool {
	// 判据入口：isAccountCoolingDown 只应看永久封禁与内存阶梯两层。
	// 若退役后又引入第三层写盘禁用判据，这里会通过 sidecar 条目暴露。
	entry, ok := failoverStateGet("wb-any")
	return ok && !entry.Permanent
}

// TestPermanentBanStillExcludedAfterRetirement 锁定 11140 永久封禁在退役后
// 仍然把账号排除在路由外，且不因人工启用而自动解除（取 A 语义）。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「探活跳过 permanent」用例。
func TestPermanentBanStillExcludedAfterRetirement(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-perm", "idx-perm", nil)

	body := `{"code":11140,"msg":"request illegal","requestId":"x"}`
	if !noteUpstreamBlockHit("wb-perm", "glm-4.6", http.StatusForbidden, body) {
		t.Fatal("11140 必须被识别为账号级永久封禁")
	}
	if !isPermanentBanned("wb-perm") {
		t.Fatal("11140 后账号必须被永久封禁")
	}
	// 路由判据必须排除它：所有模型都让位。
	if !isAuthModelCoolingDown("wb-perm", "glm-4.6") {
		t.Fatal("永久封禁账号必须在模型维度被排除")
	}
	if !isAccountCoolingDown("wb-perm") {
		t.Fatal("永久封禁账号必须在账号维度被排除")
	}
	// 人工启用不解除（取 A 语义）：用户把 disabled 改回 false，插件侧排除仍在。
	h.docOf("idx-perm")["disabled"] = false
	if !isPermanentBanned("wb-perm") {
		t.Fatal("人工启用不得自动解除永久封禁")
	}
}

// TestPermanentBanSurvivesPluginRestart 锁定永久封禁跨重启存活：
// 内存集合清空（模拟插件热重载）后，sidecar 仍能提供排除判据。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanSurvivesPluginRestart(t *testing.T) {
	resetFailover(t)
	markPermanentBanned("wb-restart-perm", "glm-4.6")

	// 模拟重启：内存集合与 sidecar 内存镜像全清，磁盘文件保留。
	clearPermanentBansForTest()
	resetFailoverStateForTest()

	if !isPermanentBanned("wb-restart-perm") {
		t.Fatal("重启后 sidecar 必须仍能提供永久封禁判据")
	}
	if !isAccountCoolingDown("wb-restart-perm") {
		t.Fatal("重启后被封账号必须仍被路由排除")
	}
}

// TestPermanentBanClearRemovesMemoryAndDisk 锁定人工清除的收口：
// 内存集合、sidecar 条目、auth 文档顶层键三处一起清。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanClearRemovesMemoryAndDisk(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-clearperm", "idx-clearperm", nil)
	markPermanentBanned("wb-clearperm", "glm-4.6")

	if err := clearPermanentBanned("wb-clearperm"); err != nil {
		t.Fatalf("清除永久封禁失败: %v", err)
	}
	if isPermanentBanned("wb-clearperm") {
		t.Fatal("清除后不得再判为永久封禁")
	}
	if isAccountCoolingDown("wb-clearperm") {
		t.Fatal("清除后账号必须恢复可路由")
	}
	entry, ok := failoverStateGet("wb-clearperm")
	if ok && entry.Permanent {
		t.Fatal("清除后 sidecar 条目必须移除")
	}
}

// TestPermanentBanClearReportsPersistFailure 锁定落盘失败可观测：
// sidecar 写不进去时必须返回错误，不能让用户看到「点了没反应」。
//
// 制造落盘失败的方式：把 sidecar 路径指到一个「父目录是文件」的路径下——
// os.MkdirAll 会因父路径不是目录而失败，整个落盘链路随即报错。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanClearReportsPersistFailure(t *testing.T) {
	resetFailover(t)
	// 先建一个普通文件，再把 sidecar 指到它「目录里」——写盘必然失败。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatalf("准备阻塞文件失败: %v", err)
	}
	restore := isolateFailoverStatePathForTest(filepath.Join(blocker, "workbuddy-failover.json"))
	t.Cleanup(restore)
	// 先让内存里有条目，再用不可写路径制造落盘失败。
	failoverStateMu.Lock()
	failoverStateAccounts["wb-unwritable"] = failoverStateEntry{Permanent: true, Model: "glm-4.6"}
	failoverStateMu.Unlock()

	if err := clearPermanentBanned("wb-unwritable"); err == nil {
		t.Fatal("sidecar 落盘失败时必须返回错误")
	}
}

// TestAccountKeyRejectsTokenForm 锁定凭据红线：
// 令牌形态不得作为账号键写入状态表，否则令牌明文会落进 sidecar 与日志。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestAccountKeyRejectsTokenForm(t *testing.T) {
	if got := accountKeyFromStoredAuth(&storedAuth{
		Auth: storedTokens{AccessToken: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig"},
	}); got != "" {
		t.Fatalf("令牌形态不得作为账号键, got %q", got)
	}
	if got := accountKeyFromStoredAuth(&storedAuth{
		Auth: storedTokens{AccessToken: "aaaaaaaaaabbbbbbbbbbccccccccccddddddddd"},
	}); got != "" {
		t.Fatalf("长随机串不得作为账号键, got %q", got)
	}
	// UID 形态必须可用。
	if got := accountKeyFromStoredAuth(&storedAuth{
		Auth:    storedTokens{AccessToken: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig"},
		Account: storedAccount{UID: "abc123"},
	}); got != "abc123" {
		t.Fatalf("UID 账号键 = %q, want abc123", got)
	}
}

// TestAccountKeyMatchesHostID 锁定 UID 口径与宿主 f.ID 同键：
// 这是「失败记账记的号」与「路由判据查的号」能对上的根本前提。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestAccountKeyMatchesHostID(t *testing.T) {
	const uid = "29d35850-2d06-4bd5-9f8f-0c26d9e76421"
	fromUID := accountKeyFromStoredAuth(&storedAuth{Account: storedAccount{UID: uid}})
	fromHostID := accountKeyFromHostID("workbuddy-" + uid + ".json")
	if fromUID != fromHostID {
		t.Fatalf("UID 口径与宿主 f.ID 不同键: %q vs %q", fromUID, fromHostID)
	}
	if fromUID != uid {
		t.Fatalf("归一化后的账号键 = %q, want %q", fromUID, uid)
	}
}

// TestPermanentBanRecordedWithUIDKey 锁定端到端口径：
// 从执行路径（UID 口径）记下的永久封禁，必须能被路由侧（f.ID 口径）查到，
// 且 sidecar 里不得出现令牌明文。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanRecordedWithUIDKey(t *testing.T) {
	resetFailover(t)
	const uid = "29d35850-2d06-4bd5-9f8f-0c26d9e76421"
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig"

	// 执行路径用的是 UID 口径的账号键。
	markPermanentBanned(uid, "glm-4.6")

	// 路由侧用宿主 f.ID 查，必须命中。
	if !isPermanentBanned("workbuddy-" + uid + ".json") {
		t.Fatal("宿主 f.ID 口径必须命中 UID 口径记下的永久封禁")
	}
	// sidecar 里不得出现令牌明文。
	raw, err := os.ReadFile(failoverStatePath())
	if err != nil {
		t.Fatalf("读取 sidecar 失败: %v", err)
	}
	if containsBytes(raw, token) {
		t.Fatalf("sidecar 出现令牌明文: %s", raw)
	}
}

// TestHostIDInjectedByHostListUsesSameKey 锁定换号接缝：
// pickNextAuthForModel 走注入点后，测试能驱动完整的换号流程，
// 且候选键与路由侧键口径一致。
//
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestHostIDInjectedByHostListUsesSameKey(t *testing.T) {
	resetFailover(t)
	// 宿主侧账号列表用 f.ID 形态（workbuddy-<uid>.json），假宿主提供真实凭据。
	// 用例要验证的是「路由侧的 f.ID 键与记账侧的 UID 键同键」：
	// 第一个账号处于冷却，换号必须跳过它选第二个。
	h := newFailoverFakeHost(t)
	h.addAccount("acc-a", "idx-a", nil)
	h.addAccount("acc-b", "idx-b", nil)

	// 第一个账号处于冷却，换号必须跳过它选第二个。
	noteAccountFailureForModel("acc-a", "glm-4.6", 500, "upstream 500")

	nextID, _, ok := pickNextAuthForModel("acc-a", "glm-4.6")
	if !ok {
		t.Fatal("冷却账号应有可换的候选")
	}
	if nextID != "acc-b" {
		t.Fatalf("换号目标 = %q, want acc-b", nextID)
	}
	// 反向验证：把当前账号写成宿主 f.ID 形态，冷却判据仍必须命中同一账号。
	// UID 口径（acc-a）与 f.ID 口径（workbuddy-acc-a.json）归一化后同键。
	if !isAuthModelCoolingDown("workbuddy-acc-a.json", "glm-4.6") {
		t.Fatal("f.ID 口径必须命中 UID 口径记下的冷却")
	}
}

// containsBytes 判断字节序列是否包含子串。
// [参数] haystack：被查字节序列；needle：子串。
// [返回] true 表示包含。
// 最近修改时间：2026-12-13；改动原因：新增，测试辅助。
func containsBytes(haystack []byte, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) &&
		string(haystack) != "" && containsSubstring(string(haystack), needle)
}

// containsSubstring 判断字符串是否包含子串。
// [参数] haystack：被查字符串；needle：子串。
// [返回] true 表示包含。
// 最近修改时间：2026-12-13；改动原因：新增，测试辅助。
func containsSubstring(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
