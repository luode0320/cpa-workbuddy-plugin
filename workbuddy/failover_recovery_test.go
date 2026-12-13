// failover_recovery_test.go 锁定退役后的「失败 → 冷却 → 到期自动回路由」闭环。
//
// 2026-12-13 退役写盘禁用与禁用探活后，本文件的语义整体反转：
// 原先它锁定「禁用 → 自动恢复」的三个生产缺陷修复（14018 门限、探活模型归一化、
// 孤儿自动恢复），那些都依赖探活循环，循环已整体退役。
// 现在锁定的是退役后的等价契约：
//  1. 配额超限（14018）只记冷却，不写盘禁用；
//  2. 冷却到期自动回路由，无需任何探活或后台循环；
//  3. 失败不写盘 → 账号永远留在宿主路由里（不再被摘除）。
package main

import (
	"net/http"
	"testing"
	"time"
)

// TestQuotaExceededOnlyRecordsCooldown 锁定 14018 只记冷却，不写盘禁用。
//
// 退役前它会被当确定性故障绕过连续失败门限，一次 429 就写盘禁用
// （2026-11-19：盘上 failed_count=1 即 disabled）。退役后写盘禁用已不存在，
// 但「配额超限不写盘」的语义必须保留。
func TestQuotaExceededOnlyRecordsCooldown(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-quota", "idx-quota", nil)

	body := `{"error":{"data":{"code":14018,"msg":"Your requests have exceeded the quota."}}}`
	for i := 1; i <= 5; i++ {
		if !recordAccountFailureForModel("wb-quota", "deepseek-v4.1-flash", http.StatusTooManyRequests, body) {
			t.Fatalf("第 %d 次 14018 应计入冷却", i)
		}
		if h.docOf("idx-quota")["disabled"] == true {
			t.Fatalf("第 %d 次 14018 不得写盘禁用", i)
		}
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("14018 不得写盘, writes=%d", got)
	}
	// 冷却必须成立：配额超限的号要退出路由一段时间。
	if !isAuthModelCoolingDown("wb-quota", "deepseek-v4.1-flash") {
		t.Fatal("14018 后该模型必须处于冷却")
	}
}

// TestCooldownExpiryRestoresRoutingWithoutProbe 锁定恢复不再依赖探活：
// 冷却窗口一过，账号自动回路由。
//
// 变异方向：把「到期即回路由」改回「需探活裁决」，本用例立即失败。
func TestCooldownExpiryRestoresRoutingWithoutProbe(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-expire", "idx-expire", nil)

	if !recordAccountFailureForModel("wb-expire", "deepseek-v4.1-flash", 500, "upstream 500") {
		t.Fatal("5xx 应计入冷却")
	}
	if !isAccountCoolingDown("wb-expire") {
		t.Fatal("前置条件不成立：账号应处于冷却中")
	}
	// 冷却窗口到期。
	setFailoverCooldownUntil("wb-expire", time.Now().Add(-time.Second))
	if isAccountCoolingDown("wb-expire") {
		t.Fatal("冷却到期后账号必须自动回路由，不得依赖探活")
	}
	// 盘上必须始终没有禁用痕迹：账号从来没被摘出去过。
	if doc := h.docOf("idx-expire"); doc["disabled"] == true {
		t.Fatalf("整个冷却周期内都不该写盘禁用: %v", doc)
	}
}

// TestFailureNeverRemovesAccountFromHostRouting 锁定退役的核心收益：
// 失败处置不再把账号从宿主路由里摘除。
//
// 退役前写盘禁用把账号从宿主路由彻底摘除，恢复唯一依赖「10 分钟一轮的
// 禁用探活循环」——该循环一旦死掉，账号就永久失联（生产 2026-12-12 16:51
// 起 30 小时无任何 probe 日志，5 个账号卡在禁用态 1–2 天）。
func TestFailureNeverRemovesAccountFromHostRouting(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-stay", "idx-stay", nil)

	for i := 0; i < 10; i++ {
		recordAccountFailureForModel("wb-stay", "glm-4.6", 401, "token expired")
	}
	if doc := h.docOf("idx-stay"); doc["disabled"] == true {
		t.Fatalf("连续失败不得把账号摘出宿主路由: %v", doc)
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("连续失败不得写盘, writes=%d", got)
	}
}

// TestSuccessClearsCooldown 锁定成功路径清零冷却。
func TestSuccessClearsCooldown(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	recordAccountFailureForModel("wb-ok", "glm-4.6", 500, "upstream 500")
	if !isAccountCoolingDown("wb-ok") {
		t.Fatal("前置条件不成立：账号应处于冷却中")
	}

	resetAccountFailover("wb-ok")

	if isAccountCoolingDown("wb-ok") {
		t.Fatal("成功后账号必须恢复可路由")
	}
	count, _, ok := failoverStateSnapshot("wb-ok")
	if ok && count != 0 {
		t.Fatalf("成功后失败计数应为 0, got %d", count)
	}
}
