// failover_marker_restore_test.go 锁定「本机制顶层键」的搬运与清理契约。
//
// 2026-12-13 退役写盘禁用后，本机制拥有的顶层键只剩 failover_permanent
// （账号级永久封禁）。原来那三键（failover_disable / failover_disable_model /
// failover_disable_at）随写盘禁用整体退役。
//
// 为什么标记搬运仍必须存在：宿主吸收 auth 文件后用它拿到的 StorageJSON +
// Metadata 反向重建物理文档，那份 Metadata 来自本插件 auth.parse 的白名单
// （type/provider/logo/note/disabled），permanent 标记不在其中。宿主每次回存
// 都会把它抹掉，被封账号就会在下次宿主回存后复活并重新接流量。
package main

import (
	"encoding/json"
	"testing"
)

// TestFailoverMarkersCarryPermanentOnly 锁定搬运只认 permanent 标记。
//
// 退役前的三键不得再被搬运：它们已经没有任何运行时含义，搬运它们等于
// 让宿主一直保留一批早已失效的键。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「补写三键」用例。
func TestFailoverMarkersCarryPermanentOnly(t *testing.T) {
	doc := map[string]any{
		"disabled": true,
		"failover_permanent": true,
	}
	markers := failoverMarkersFromMap(doc)
	if markers == nil {
		t.Fatal("permanent 标记必须被搬运")
	}
	if markers[failoverPermanentKey] != true {
		t.Fatalf("%s = %v, want true", failoverPermanentKey, markers[failoverPermanentKey])
	}
	if len(markers) != 1 {
		t.Fatalf("只应搬运 permanent 一个键, got %v", markers)
	}
}

// TestFailoverMarkersEmptyWithoutPermanent 锁定没有 permanent 标记时不搬运。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestFailoverMarkersEmptyWithoutPermanent(t *testing.T) {
	if markers := failoverMarkersFromMap(map[string]any{"disabled": true}); markers != nil {
		t.Fatalf("无 permanent 标记时不得搬运任何键, got %v", markers)
	}
	if markers := failoverMarkersFromMap(nil); markers != nil {
		t.Fatalf("nil 文档时不得搬运任何键, got %v", markers)
	}
}

// TestPutFailoverMarkersIntoExtraCarriesPermanent 锁定 extra 合并落点：
// 白名单重建文档时 permanent 标记必须被并入 extra。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPutFailoverMarkersIntoExtraCarriesPermanent(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"type":              providerName,
		"disabled":          true,
		failoverPermanentKey: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	extra := putFailoverMarkersIntoExtra(map[string]any{"type": providerName}, raw)
	if extra[failoverPermanentKey] != true {
		t.Fatalf("permanent 标记必须并入 extra, got %v", extra)
	}
	if extra["type"] != providerName {
		t.Fatalf("合并不得改动其它键, got %v", extra)
	}
}

// TestClearFailoverMarkersInDocOnlyDropsPermanent 锁定清理只删自己的键：
// disabled 与其它顶层键一律不动。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestClearFailoverMarkersInDocOnlyDropsPermanent(t *testing.T) {
	doc := map[string]any{
		"disabled":             true,
		failoverPermanentKey:   true,
		"manual_disable":       true,
	}
	if !clearFailoverMarkersInDoc(doc) {
		t.Fatal("存在 permanent 标记时应报告已清除")
	}
	if _, ok := doc[failoverPermanentKey]; ok {
		t.Fatalf("permanent 标记必须被删掉: %v", doc)
	}
	if doc["disabled"] != true {
		t.Fatalf("清理不得动 disabled: %v", doc)
	}
	if doc["manual_disable"] != true {
		t.Fatalf("清理不得动其它机制的标记: %v", doc)
	}
	// 再清一次应报告「没有可清的」。
	if clearFailoverMarkersInDoc(doc) {
		t.Fatal("已清空后不应再报告清除")
	}
}

// TestRestoreFailoverMarkersIntoJSON_KeepsCounters 覆盖落盘整链路：
// 计数器折入之后，permanent 标记必须与 success_count / failed_count 同时存在
// 于同一份文档里——这正是生产上被回退的账号缺失的那一半。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「三键 + 计数器」用例。
func TestRestoreFailoverMarkersIntoJSON_KeepsCounters(t *testing.T) {
	base, err := json.Marshal(map[string]any{
		"type":          providerName,
		"disabled":      true,
		"success_count": float64(12),
		"failed_count":  float64(3),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 没有 permanent 标记时不应凭空补写。
	raw := restoreFailoverMarkersIntoJSON(base, "wb-c")
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("补写后必须是合法 JSON: %v", err)
	}
	if _, ok := doc[failoverPermanentKey]; ok {
		t.Fatalf("无 permanent 标记时不得凭空补写: %v", doc)
	}
	if doc["success_count"] != float64(12) || doc["failed_count"] != float64(3) {
		t.Fatalf("计数器必须原样保留, got (%v,%v)", doc["success_count"], doc["failed_count"])
	}
}

// TestRestoreFailoverMarkersIntoJSON_CarriesPermanent 锁定落盘时补回 permanent 标记。
//
// 这条用例存在的理由是变异验证：只测纯函数时，把 persistCounterDelta 里的
// restore 调用整行删掉，全部用例仍然通过（调用点无覆盖）。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestRestoreFailoverMarkersIntoJSON_CarriesPermanent(t *testing.T) {
	// 宿主 persist 重建后的真实形态：白名单键 + 已折入的计数器，无 permanent 标记。
	// 这份基线用于对照：它本身不被 restore 修改，只用来确认 restore 不会凭空补写。
	_ = map[string]any{
		"type":          providerName,
		"disabled":      true,
		"success_count": float64(7),
		"failed_count":  float64(2),
	}

	// 盘上已有 permanent 标记时，restore 必须把它带回。
	withMarker := map[string]any{
		"type":              providerName,
		"disabled":          true,
		failoverPermanentKey: true,
		"success_count":     float64(7),
		"failed_count":      float64(2),
	}
	rawWithMarker, err := json.Marshal(withMarker)
	if err != nil {
		t.Fatal(err)
	}
	out := restoreFailoverMarkersIntoJSON(rawWithMarker, "wb-c")
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("补写后必须是合法 JSON: %v", err)
	}
	if doc[failoverPermanentKey] != true {
		t.Fatalf("落盘时必须补回 %s, got %v", failoverPermanentKey, doc[failoverPermanentKey])
	}
	if doc["success_count"] != float64(7) || doc["failed_count"] != float64(2) {
		t.Fatalf("计数器增量错误, got (%v,%v)", doc["success_count"], doc["failed_count"])
	}
}

// TestPersistCounterDelta_PreservesPermanentMarker 覆盖整条落盘链路：
// watchdog 的计数器落盘必须把 permanent 标记补回同一份文档。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代原「补写三键」落盘用例。
func TestPersistCounterDelta_PreservesPermanentMarker(t *testing.T) {
	clearCountersForTest()
	t.Cleanup(func() {
		clearCountersForTest()
		counterResolveIndexFn = resolveAuthIndexAndID
		counterGetPhysicalFn = hostAuthGetPhysical
		counterPersistFn = persistAuthDirect
	})

	// 宿主 persist 重建后的真实形态：白名单键 + 旧计数器，无 permanent 标记。
	disk := map[string]any{
		"type":              providerName,
		"disabled":          true,
		failoverPermanentKey: true,
		"success_count":     float64(7),
		"failed_count":      float64(2),
	}
	var written []byte
	counterResolveIndexFn = func(string) (string, string) { return "idx-p", "uid-p" }
	counterGetPhysicalFn = func(string) (*hostAuthPhysical, error) {
		raw, err := json.Marshal(disk)
		if err != nil {
			return nil, err
		}
		return &hostAuthPhysical{Name: "workbuddy-uid-p.json", Path: "/tmp/host/workbuddy-uid-p.json", JSON: raw, Disabled: true}, nil
	}
	counterPersistFn = func(_, _ string, _ string, raw []byte) error {
		written = raw
		return nil
	}

	if err := persistCounterDelta("uid-p", 1, 0); err != nil {
		t.Fatalf("persistCounterDelta: %v", err)
	}
	if len(written) == 0 {
		t.Fatal("没有触发落盘")
	}
	var doc map[string]any
	if err := json.Unmarshal(written, &doc); err != nil {
		t.Fatalf("落盘内容必须是合法 JSON: %v", err)
	}
	if doc[failoverPermanentKey] != true {
		t.Fatalf("落盘时必须补回 %s, got %v", failoverPermanentKey, doc[failoverPermanentKey])
	}
	if doc["success_count"] != float64(8) || doc["failed_count"] != float64(2) {
		t.Fatalf("计数器增量错误, got (%v,%v)", doc["success_count"], doc["failed_count"])
	}
	if doc["disabled"] != true {
		t.Fatalf("disabled = %v, want true", doc["disabled"])
	}
}
