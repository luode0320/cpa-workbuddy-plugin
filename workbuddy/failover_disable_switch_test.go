// failover_disable_switch_test.go 锁定「失败即写盘禁用」总开关
// failover_disable_enabled 与门限 failover_disable_min_count 已彻底退役。
//
// 2026-12-13 退役写盘禁用后，这两个配置项不再有对应实现。存量 config.yaml
// 里若还留着它们，必须被静默忽略——不报错、不生效、管理端不再暴露。
//
// 为什么单独成文件：一个「看似可用、实则无效」的死开关比没有开关更危险。
// 用户在面板上改了配置却毫无效果，会以为是别的地方出问题。
package main

import (
	"testing"
)

// TestRetiredFailoverDisableKeysNotExposed 锁定退役配置项不再出现在管理端。
//
// 面板可见性判据：只被 configure() 静默忽略还不够，必须不再登记到
// ConfigFields，否则管理端还会把它渲染成可编辑项，用户改完毫无效果。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，锁定退役配置项不再暴露。
func TestRetiredFailoverDisableKeysNotExposed(t *testing.T) {
	for _, f := range wbRegistration().Metadata.ConfigFields {
		if f.Name == "failover_disable_enabled" {
			t.Fatal("failover_disable_enabled 已退役，不得再暴露在管理端")
		}
		if f.Name == "failover_disable_min_count" {
			t.Fatal("failover_disable_min_count 已退役，不得再暴露在管理端")
		}
	}
}

// TestRetiredFailoverDisableKeysIgnoredSilently 锁定存量配置被静默忽略。
//
// 存量生产 config.yaml 里有 failover_disable_enabled: true。退役后它必须：
// 不报错、不生效、也不改变任何失败处置行为。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestRetiredFailoverDisableKeysIgnoredSilently(t *testing.T) {
	resetFailover(t)
	// 存量配置带两个退役键 + 一个有效键，configure 不得报错。
	raw, err := jsonMarshalForTest(map[string]any{
		"config_yaml": []byte("failover_disable_enabled: true\nfailover_disable_min_count: 3\ncheckin_auto: true\n"),
	})
	if err != nil {
		t.Fatalf("构造配置失败: %v", err)
	}
	configure(raw)

	// 行为上：退役键不得让账号被写盘禁用。
	h := newFailoverFakeHost(t)
	h.addAccount("sw-1", "idx-sw-1", nil)
	for i := 0; i < 5; i++ {
		if !noteAccountFailureForModel("sw-1", "glm-4.6", 500, "upstream 500: internal error") {
			t.Fatal("5xx 仍应计入内存冷却")
		}
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("退役配置项不得触发写盘，写盘次数 = %d, want 0", got)
	}
	if doc := h.docOf("idx-sw-1"); doc["disabled"] == true {
		t.Fatalf("退役配置项不得写盘禁用: %v", doc)
	}
	// 冷却仍要成立：退役的是写盘禁用，不是失败保护。
	if count, _, ok := failoverStateSnapshot("sw-1"); !ok || count < 1 {
		t.Fatalf("退役配置项下仍应有内存冷却记账, count=%d ok=%v", count, ok)
	}
}

// TestRetiredFailoverDisableThresholdNotApplied 锁定退役门限不再产生任何效果。
//
// 退役前门限=3 时第 3 次失败会写盘禁用；退役后无论第几次失败都不写盘。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func TestRetiredFailoverDisableThresholdNotApplied(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("sw-2", "idx-sw-2", nil)

	for i := 1; i <= 5; i++ {
		noteAccountFailureForModel("sw-2", "glm-4.6", 500, "upstream 500: internal error")
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("退役门限不得触发写盘，写盘次数 = %d, want 0", got)
	}
	if doc := h.docOf("idx-sw-2"); doc["disabled"] == true {
		t.Fatalf("退役门限不得写盘禁用: %v", doc)
	}
}
