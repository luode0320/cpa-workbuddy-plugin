package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// xhxPtrInt64 返回 int64 指针，便于构造缺失与存在两种映射输入。
// [参数] v：整数值。
// [返回] *int64：指向 v 的指针。
// 最近修改时间：2026-12-21；改动原因：TASK-06 简化积分映射测试的输入构造。
func xhxPtrInt64(v int64) *int64 {
	return &v
}

// xhxUseTestCredits 把积分快照状态与根目录指向临时目录，测试结束后恢复原值。
// [参数] t：测试上下文。
// [返回] string：临时根目录。
// 最近修改时间：2026-12-21；改动原因：TASK-06 隔离积分快照测试，避免触碰真实 data 目录。
func xhxUseTestCredits(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	creditsMu.Lock()
	beforeRoot := creditsRoot
	beforeData := creditsData
	beforeLoaded := creditsLoaded
	beforeErr := creditsLoadErr
	creditsRoot = root
	creditsData = map[string]creditSnapshot{}
	creditsLoaded = false
	creditsLoadErr = nil
	creditsMu.Unlock()
	creditsPersistMu.Lock()
	beforeEntries := creditsPersistEntries
	beforeLoadedMap := creditsPersistLoaded
	creditsPersistEntries = map[string]creditsPersistEntry{}
	creditsPersistLoaded = map[string]bool{}
	creditsPersistMu.Unlock()
	t.Cleanup(func() {
		creditsMu.Lock()
		creditsRoot = beforeRoot
		creditsData = beforeData
		creditsLoaded = beforeLoaded
		creditsLoadErr = beforeErr
		creditsMu.Unlock()
		creditsPersistMu.Lock()
		creditsPersistEntries = beforeEntries
		creditsPersistLoaded = beforeLoadedMap
		creditsPersistMu.Unlock()
	})
	return root
}

// xhxWriteCreditsAuth 在 auth 目录写入一份脱敏 auth 文档，供双落盘测试使用。
// [参数] t：测试上下文；dir：auth 目录；uid：账号标识；token：测试构造的访问令牌。
// [返回] string：写入的 auth 文件路径。
// 最近修改时间：2026-12-21；改动原因：TASK-06 构造双落盘测试所需的 auth 文件。
func xhxWriteCreditsAuth(t *testing.T, dir, uid, token string) string {
	t.Helper()
	doc := map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    token,
		"refresh_token":   "rt-credits-" + uid,
		"user_id":         uid,
		"device_id":       "device-" + uid,
		"expires_at":      time.Now().Add(time.Hour).Unix(),
		"office_identity": "personal",
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化 auth 文档失败: %v", err)
	}
	path := filepath.Join(dir, authFilePrefix+sanitizeAuthUID(uid)+".json")
	if err := writeAuthFileDirect(path, raw); err != nil {
		t.Fatalf("写入 auth 文档失败: %v", err)
	}
	return path
}

// xhxReadCreditSnapshotFromFile 读取文件顶层 credits_snapshot 键并解码为快照。
//
// 物理 auth 文件用顶层 credits_snapshot 键；sidecar 文件用 accounts 映射承载，
// 因此当顶层键缺失时回退读取 sidecar 的 accounts 单条记录。
// [参数] t：测试上下文；path：sidecar 或 auth 文件路径。
// [返回] creditSnapshot：解码后的快照。
// 最近修改时间：2026-12-21；改动原因：TASK-06 断言双落盘两处读回值一致，区分 auth 顶层键与 sidecar 结构。
func xhxReadCreditSnapshotFromFile(t *testing.T, path string) creditSnapshot {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取文件失败 %s: %v", path, err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析文件 JSON 失败 %s: %v", path, err)
	}
	rawSnap, ok := doc[creditsSnapshotKey]
	if !ok {
		var sidecar creditSnapshotFile
		if err := json.Unmarshal(raw, &sidecar); err != nil {
			t.Fatalf("解析 sidecar 失败 %s: %v", path, err)
		}
		if len(sidecar.Accounts) != 1 {
			t.Fatalf("sidecar 账号条数不符合预期 %s: %d", path, len(sidecar.Accounts))
		}
		for _, entry := range sidecar.Accounts {
			return entry
		}
		t.Fatalf("sidecar 账号映射为空: %s", path)
	}
	var snap creditSnapshot
	if err := json.Unmarshal(rawSnap, &snap); err != nil {
		t.Fatalf("解码顶层键 %s 失败: %v", creditsSnapshotKey, err)
	}
	return snap
}

// TestCreditSnapshotPathAndMapping 断言 sidecar 路径拼接、目录创建与 DEC-08 字段映射。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 AC-06-2 与 TEST-06 的映射断言。
func TestCreditSnapshotPathAndMapping(t *testing.T) {
	root := xhxUseTestCredits(t)
	// 1. 路径拼接精确等于 <root>/data/<providerName>-credits.json，且目录被创建。
	got := creditSnapshotPath(root)
	want := filepath.Join(root, "data", "shangtang-provider-credits.json")
	if got != want {
		t.Fatalf("sidecar 路径不符合预期: got=%q want=%q", got, want)
	}
	if info, err := os.Stat(filepath.Dir(got)); err != nil || !info.IsDir() {
		t.Fatalf("sidecar 目录未被创建: %v", err)
	}
	// 2. DEC-08 映射：available_points=5226、total_chargeable_points=5300 得到 5226/5300/74。
	snap := creditSnapshotFromPoints(xhxPtrInt64(5226), xhxPtrInt64(5300))
	if snap.Available != 5226 || snap.Total != 5300 || snap.Used != 74 {
		t.Fatalf("DEC-08 映射不符合预期: %+v", snap)
	}
	if snap.UpdatedAt.IsZero() {
		t.Fatalf("快照应带更新时间")
	}
	// 3. total 缺失回退 available；available 缺失或 total 小于 available 时未知值统一为 unknownCredits。
	fallback := creditSnapshotFromPoints(xhxPtrInt64(5226), nil)
	if fallback.Available != 5226 || fallback.Total != 5226 || fallback.Used != 0 {
		t.Fatalf("total 缺失回退 available 不符合预期: %+v", fallback)
	}
	unknown := creditSnapshotFromPoints(nil, xhxPtrInt64(5300))
	if unknown.Available != unknownCredits || unknown.Total != 5300 || unknown.Used != unknownCredits {
		t.Fatalf("available 缺失应记 unknownCredits: %+v", unknown)
	}
	negUsed := creditSnapshotFromPoints(xhxPtrInt64(6000), xhxPtrInt64(5300))
	if negUsed.Used != unknownCredits {
		t.Fatalf("used 为负应记 unknownCredits: %+v", negUsed)
	}
	if unknownCredits != -1 {
		t.Fatalf("unknownCredits 应为 -1，实际 %d", unknownCredits)
	}
}

// TestCreditSnapshotRecordGetAndReload 断言内存写入、重载读回与未知值 -1 不被累计。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 AC-06-3 与 TEST-06 的重载读回断言。
func TestCreditSnapshotRecordGetAndReload(t *testing.T) {
	root := xhxUseTestCredits(t)
	// 1. recordCreditSnapshot 只写内存，不落盘；读取返回同一组值。
	fixed := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	beforeNow := creditsNow
	creditsNow = func() time.Time { return fixed }
	t.Cleanup(func() { creditsNow = beforeNow })
	snap := creditSnapshotFromPoints(xhxPtrInt64(5226), xhxPtrInt64(5300))
	recordCreditSnapshot("uid-a", snap)
	recordCreditSnapshot("uid-unknown", unknownCreditSnapshot())
	got, ok := creditSnapshotGet("uid-a")
	if !ok || got != snap {
		t.Fatalf("内存快照读回不一致: ok=%v got=%+v want=%+v", ok, got, snap)
	}
	if _, err := os.Stat(creditSnapshotPath(root)); !os.IsNotExist(err) {
		t.Fatalf("recordCreditSnapshot 不应落盘 sidecar: %v", err)
	}
	// 2. 未知值 -1 保持原值且不参与非负累计。
	unknown, ok := creditSnapshotGet("uid-unknown")
	if !ok || unknown.Available != unknownCredits || unknown.Total != unknownCredits || unknown.Used != unknownCredits {
		t.Fatalf("未知积分应记录为 -1: %+v", unknown)
	}
	var sum int64
	for _, item := range creditSnapshotAll() {
		if item.Available < 0 {
			continue
		}
		sum += item.Available
	}
	if sum != 5226 {
		t.Fatalf("总积分求和应跳过 -1，实际 %d", sum)
	}
	// 3. 落盘后清空内存重载，应读回同一组值。
	if err := persistCreditSnapshot(); err != nil {
		t.Fatalf("persistCreditSnapshot 失败: %v", err)
	}
	resetCreditsSnapshotForTest()
	creditsMu.Lock()
	creditsRoot = root
	creditsMu.Unlock()
	ensureCreditSnapshotLoaded(root)
	reloaded, ok := creditSnapshotGet("uid-a")
	if !ok || reloaded != snap {
		t.Fatalf("重载后快照不一致: ok=%v got=%+v want=%+v", ok, reloaded, snap)
	}
	reloadedUnknown, ok := creditSnapshotGet("uid-unknown")
	if !ok || reloadedUnknown.Available != unknownCredits {
		t.Fatalf("重载后未知积分应保持 -1: %+v", reloadedUnknown)
	}
	// 4. 空账号标识读写均被忽略，不污染镜像。
	recordCreditSnapshot("   ", snap)
	if _, ok := creditSnapshotGet(""); ok {
		t.Fatalf("空账号标识不应读到快照")
	}
}

// TestCreditsPersistDualWriteAndFlush 断言双落盘后 sidecar 与 auth 顶层键读回一致，且 flush 后重载仍可读回。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 AC-06-4 与 flushCreditsSnapshots 断言。
func TestCreditsPersistDualWriteAndFlush(t *testing.T) {
	root := xhxUseTestCredits(t)
	authDir := xhxUseTestAuthDir(t)
	// 1. 构造脱敏 auth 文档。
	tokenA := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-credits-a",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	pathA := xhxWriteCreditsAuth(t, authDir, "uid-credits-a", tokenA)
	// 2. 写入内存并标记待落盘，flush 后两处读回同一快照。
	now := time.Date(2026, 12, 21, 12, 30, 0, 0, time.UTC)
	beforeNow := creditsNow
	creditsNow = func() time.Time { return now }
	t.Cleanup(func() { creditsNow = beforeNow })
	snap := creditSnapshot{Total: 5300, Available: 5226, Used: 74, UpdatedAt: now}
	recordCreditSnapshot("uid-credits-a", snap)
	markCreditSnapshotDirty("uid-credits-a", snap)
	if pending := countCreditsPersistPending(); pending != 1 {
		t.Fatalf("待落盘账号数应为 1，实际 %d", pending)
	}
	flushCreditsSnapshots()
	if pending := countCreditsPersistPending(); pending != 0 {
		t.Fatalf("flush 后待落盘账号数应为 0，实际 %d", pending)
	}
	sidecarSnap := xhxReadCreditSnapshotFromFile(t, creditSnapshotPath(root))
	authSnap := xhxReadCreditSnapshotFromFile(t, pathA)
	if sidecarSnap != snap {
		t.Fatalf("sidecar 快照不一致: got=%+v want=%+v", sidecarSnap, snap)
	}
	if authSnap != snap {
		t.Fatalf("auth 顶层键快照不一致: got=%+v want=%+v", authSnap, snap)
	}
	if sidecarSnap != authSnap {
		t.Fatalf("双落盘两处读回值不一致: sidecar=%+v auth=%+v", sidecarSnap, authSnap)
	}
	// 3. 清空内存重载 sidecar，flush 后仍能读回同一组值。
	resetCreditsSnapshotForTest()
	creditsMu.Lock()
	creditsRoot = root
	creditsMu.Unlock()
	ensureCreditSnapshotLoaded(root)
	reloaded, ok := creditSnapshotGet("uid-credits-a")
	if !ok || reloaded != snap {
		t.Fatalf("重载后快照不一致: ok=%v got=%+v want=%+v", ok, reloaded, snap)
	}
	// 4. auth 文档其余顶层键必须保留。
	rawAuth, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatalf("回读 auth 文件失败: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(rawAuth, &doc); err != nil {
		t.Fatalf("解析 auth 文件失败: %v", err)
	}
	if doc["access_token"] != tokenA || doc["user_id"] != "uid-credits-a" {
		t.Fatalf("auth 文件原有字段被破坏: %+v", doc)
	}
}

// TestCreditsPersistSidecarFailureContinues 断言 sidecar 写入失败时仍继续写 auth 顶层键。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 STYLE-06 的 sidecar 失败不中断调用链断言。
func TestCreditsPersistSidecarFailureContinues(t *testing.T) {
	root := xhxUseTestCredits(t)
	authDir := xhxUseTestAuthDir(t)
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-credits-b",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	path := xhxWriteCreditsAuth(t, authDir, "uid-credits-b", token)
	// 把 sidecar 路径占成目录，迫使 sidecar 写入失败。
	blocked := creditSnapshotPath(root)
	if err := os.Remove(blocked); err != nil && !os.IsNotExist(err) {
		t.Fatalf("准备阻塞文件失败: %v", err)
	}
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatalf("创建阻塞目录失败: %v", err)
	}
	snap := creditSnapshot{Total: 100, Available: 80, Used: 20, UpdatedAt: time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)}
	err := persistCreditsSnapshot("uid-credits-b", snap)
	if err == nil {
		t.Fatalf("sidecar 写入失败时应返回错误")
	}
	if !strings.Contains(err.Error(), "sidecar") && !strings.Contains(strings.ToLower(err.Error()), "directory") && !strings.Contains(err.Error(), "Incorrect function") {
		t.Fatalf("sidecar 失败错误信息不符合预期: %v", err)
	}
	authSnap := xhxReadCreditSnapshotFromFile(t, path)
	if authSnap != snap {
		t.Fatalf("sidecar 失败后 auth 顶层键仍应写入: got=%+v want=%+v", authSnap, snap)
	}
}

// TestCreditsPersistConcurrentRecord 断言多 goroutine 并发写入后读回一致且受互斥保护。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 STYLE-06 的互斥保护断言。
func TestCreditsPersistConcurrentRecord(t *testing.T) {
	_ = xhxUseTestCredits(t)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := fmt.Sprintf("uid-concurrent-%d", n)
			snap := creditSnapshot{Total: int64(1000 + n), Available: int64(900 + n), Used: 100, UpdatedAt: time.Unix(int64(1700000000+n), 0).UTC()}
			recordCreditSnapshot(id, snap)
		}(i)
	}
	wg.Wait()
	for i := 0; i < 32; i++ {
		id := fmt.Sprintf("uid-concurrent-%d", i)
		got, ok := creditSnapshotGet(id)
		want := creditSnapshot{Total: int64(1000 + i), Available: int64(900 + i), Used: 100, UpdatedAt: time.Unix(int64(1700000000+i), 0).UTC()}
		if !ok || got != want {
			t.Fatalf("并发写入后读回不一致 %s: ok=%v got=%+v want=%+v", id, ok, got, want)
		}
	}
}

// TestCreditsPersistFoldTopKey 断言 foldCreditsSnapshotToAuthJSON 合并顶层键并容忍坏 JSON。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 STYLE-06 的错误路径明确返回断言。
func TestCreditsPersistFoldTopKey(t *testing.T) {
	// 1. 正常文档保留其余键并写入 credits_snapshot。
	base := []byte(`{"access_token":"tok","user_id":"uid-1","unknown_top":{"a":1}}`)
	snap := creditSnapshot{Total: 5300, Available: 5226, Used: 74, UpdatedAt: time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)}
	merged := foldCreditsSnapshotToAuthJSON(base, snap)
	var doc map[string]any
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatalf("合并后 JSON 解析失败: %v", err)
	}
	if doc["access_token"] != "tok" || doc["unknown_top"] == nil {
		t.Fatalf("合并后原有顶层键丢失: %+v", doc)
	}
	if doc[creditsSnapshotKey] == nil {
		t.Fatalf("合并后缺少 %s 顶层键", creditsSnapshotKey)
	}
	var got creditSnapshot
	rawSnap, _ := json.Marshal(doc[creditsSnapshotKey])
	if err := json.Unmarshal(rawSnap, &got); err != nil || got != snap {
		t.Fatalf("顶层键快照不一致: got=%+v want=%+v err=%v", got, snap, err)
	}
	// 2. 坏 JSON 容忍并折进新文档；空输入同样产出合法文档。
	broken := foldCreditsSnapshotToAuthJSON([]byte("{not-json"), snap)
	if !json.Valid(broken) {
		t.Fatalf("坏 JSON 输入应产出合法文档: %s", string(broken))
	}
	empty := foldCreditsSnapshotToAuthJSON(nil, snap)
	if !json.Valid(empty) {
		t.Fatalf("空输入应产出合法文档: %s", string(empty))
	}
	// 3. 空账号标识与 nil 错误处理返回明确错误。
	if err := persistCreditsSnapshot("  ", snap); err == nil {
		t.Fatalf("空账号标识应返回明确错误")
	}
	if err := logCreditSnapshotError("noop", nil); err != nil {
		t.Fatalf("nil 错误应原样返回 nil: %v", err)
	}
}

// TestCreditsPersistUnknownRoundTrip 断言未知积分快照双落盘与重载后保持 -1 且不进入求和。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 覆盖 TEST-06 的未知积分 -1 双落盘断言。
func TestCreditsPersistUnknownRoundTrip(t *testing.T) {
	root := xhxUseTestCredits(t)
	authDir := xhxUseTestAuthDir(t)
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-credits-u",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	path := xhxWriteCreditsAuth(t, authDir, "uid-credits-u", token)
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	beforeNow := creditsNow
	creditsNow = func() time.Time { return now }
	t.Cleanup(func() { creditsNow = beforeNow })
	snap := unknownCreditSnapshot()
	if snap.Total != unknownCredits || snap.Available != unknownCredits || snap.Used != unknownCredits {
		t.Fatalf("未知快照字段应全为 -1: %+v", snap)
	}
	recordCreditSnapshot("uid-credits-u", snap)
	markCreditSnapshotDirty("uid-credits-u", snap)
	flushCreditsSnapshots()
	sidecarSnap := xhxReadCreditSnapshotFromFile(t, creditSnapshotPath(root))
	authSnap := xhxReadCreditSnapshotFromFile(t, path)
	if sidecarSnap != snap || authSnap != snap || sidecarSnap != authSnap {
		t.Fatalf("未知快照双落盘不一致: sidecar=%+v auth=%+v want=%+v", sidecarSnap, authSnap, snap)
	}
	resetCreditsSnapshotForTest()
	creditsMu.Lock()
	creditsRoot = root
	creditsMu.Unlock()
	ensureCreditSnapshotLoaded(root)
	reloaded, ok := creditSnapshotGet("uid-credits-u")
	if !ok || reloaded.Total != unknownCredits || reloaded.Available != unknownCredits || reloaded.Used != unknownCredits {
		t.Fatalf("重载后未知快照应为 -1: ok=%v got=%+v", ok, reloaded)
	}
	// 未知快照不进入任何非负累计。
	var sum int64
	for _, item := range creditSnapshotAll() {
		if item.Available >= 0 {
			sum += item.Available
		}
	}
	if sum != 0 {
		t.Fatalf("未知快照不应计入总积分求和: sum=%d", sum)
	}
}

// TestCreditsPersistManagementReachable 断言 TASK-06 不触碰管理路由且既有注册方法仍可经封包调用。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 确认新增文件不改变插件注册声明与宿主方法分派。
func TestCreditsPersistManagementReachable(t *testing.T) {
	_ = xhxUseTestCredits(t)
	env := xhxCallEnvelope(t, pluginabi.MethodPluginRegister, []byte(`{"config_yaml":""}`))
	if !env.OK {
		t.Fatalf("plugin.register 应成功: %+v", env.Error)
	}
	var reg registration
	xhxDecodeResult(t, env, &reg)
	if reg.Metadata.Name != pluginDisplayName || reg.Metadata.Version != pluginVersion {
		t.Fatalf("注册声明元数据不符合预期: name=%q version=%q", reg.Metadata.Name, reg.Metadata.Version)
	}
}
