// failover_sync_test.go 锁定「失败记账 → 分类 → 冷却落点」与「永久封禁」的联动契约。
//
// 2026-12-13 退役写盘禁用与禁用探活后，本文件的语义整体反转：
// 原先它锁定「失败禁用 ↔ 手动启用」的联动（2026-11-07 生产事故的四个成因），
// 现在锁定退役后的三条仍有效契约：
//  1. 渠道级 11128 被当成账号故障 → 一次请求把 19 个账号逐个写盘禁用（已退役，
//     但「不罚号」的语义必须保留：不记账、不冷却、不写盘）；
//  2. 账号级失败只写内存冷却，不得写盘禁用；
//  3. 永久封禁（11140）必须落 sidecar 并参与路由排除。
//
// 这些用例都直接断言盘上顶层键与内存状态，不看函数返回值——返回值只表达
// 「本机制是否认领」，不能证明宿主与调度器看到的真相。
package main

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// isolateFailoverSidecar 把 sidecar 指到临时文件，避免用例之间经由真实 data 目录
// 互相污染（封禁状态会跨用例残留，表现为单独跑绿、整套跑红）。
func isolateFailoverSidecar(t *testing.T) {
	t.Helper()
	restore := isolateFailoverStatePathForTest(filepath.Join(t.TempDir(), "workbuddy-failover.json"))
	t.Cleanup(restore)
}

// TestChannelBlockErrorDoesNotCoolAccount 锁定渠道级 11128 不罚任何账号。
//
// 生产实证报文：400 {"code":11128,"msg":"Illegal API invocation from an
// unapproved channel"}。同一个进程换任何账号都会拿到同样的拒绝，把它记成
// 账号故障就会把整池摘光（2026-11-07 19:49，19 个账号在 3 秒内全禁）。
// 退役写盘禁用后，处罚形式从「写盘禁用」变成「记冷却」——但罚号本身必须去掉。
func TestChannelBlockErrorDoesNotCoolAccount(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-ch-1", "idx-ch-1", nil)
	h.addAccount("wb-ch-2", "idx-ch-2", nil)

	body := `{"code":11128,"msg":"Illegal API invocation from an unapproved channel","requestId":"x"}`
	if noteUpstreamBlockHit("wb-ch-1", "deepseek-v4.1-flash", http.StatusBadRequest, body) {
		t.Fatal("渠道级拦截不得按账号×模型记账")
	}
	if h.docOf("idx-ch-1")["disabled"] != false {
		t.Fatalf("渠道级拦截不得写盘禁用: %v", h.docOf("idx-ch-1"))
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("渠道级拦截写盘次数 = %d, want 0", got)
	}
	if count, _, ok := failoverStateSnapshot("wb-ch-1"); ok && count != 0 {
		t.Fatalf("渠道级拦截不得写冷却计数, count=%d", count)
	}
	if failoverStateIsPermanent("wb-ch-1") {
		t.Fatal("渠道级拦截不得写 sidecar 封禁条目")
	}

	// 对照：没有渠道文案的 11128 仍按账号×模型拦截处理（旧语义保留）。
	plain := `{"code":11128,"msg":"request illegal"}`
	if !noteUpstreamBlockHit("wb-ch-1", "deepseek-v4.1-flash", http.StatusBadRequest, plain) {
		t.Fatal("普通 11128 仍应记账")
	}
	if !isAuthModelCoolingDown("wb-ch-1", "deepseek-v4.1-flash") {
		t.Fatal("普通 11128 应给命中模型记冷却")
	}
	if h.writeCount() != 0 {
		t.Fatalf("普通 11128 也不得写盘, writes=%d", h.writeCount())
	}
}

// TestClassifyChannelBlockIsUpstreamBusy 锁定分类维度：渠道级拦截既不冷却也不禁用。
func TestClassifyChannelBlockIsUpstreamBusy(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   failureScope
	}{
		{
			name:   "400 渠道级拦截",
			status: http.StatusBadRequest,
			body:   `{"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`,
			want:   failureScopeUpstreamBusy,
		},
		{
			name:   "403 渠道级拦截同样命中",
			status: http.StatusForbidden,
			body:   `{"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`,
			want:   failureScopeUpstreamBusy,
		},
		{
			name:   "普通 11128 保持账号×模型",
			status: http.StatusBadRequest,
			body:   `{"code":11128,"msg":"request illegal"}`,
			want:   failureScopeAuthModel,
		},
		{
			name:   "11140 账号封禁不受影响",
			status: http.StatusForbidden,
			body:   `{"code":11140,"msg":"request illegal"}`,
			want:   failureScopeAccount,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyUpstreamFailure(tc.status, tc.body); got != tc.want {
				t.Fatalf("classify(%d, %s) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

// TestAccountFailureOnlyCoolsInMemory 锁定账号级失败的唯一落点是内存冷却。
//
// 退役前这里会写盘禁用账号；现在盘上必须纹丝不动，但冷却必须成立——
// 退役的是「写盘禁用」，不是「失败保护」。
func TestAccountFailureOnlyCoolsInMemory(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-acc", "idx-acc", nil)

	for i := 0; i < 5; i++ {
		if !noteAccountFailureForModel("wb-acc", "glm-4.6", 401, "token expired") {
			t.Fatalf("第 %d 次 401 应计入冷却", i+1)
		}
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("账号级失败不得写盘, writes=%d", got)
	}
	if doc := h.docOf("idx-acc"); doc["disabled"] == true {
		t.Fatalf("账号级失败不得写盘禁用: %v", doc)
	}
	if !isAccountCoolingDown("wb-acc") {
		t.Fatal("账号级失败后必须处于冷却")
	}
}

// TestPermanentBanRecordedOnUpstream11140 锁定 11140 的落点：
// 内存集合 + sidecar + auth 文档顶层键三处都写，路由立即排除。
func TestPermanentBanRecordedOnUpstream11140(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-pb", "idx-pb", nil)

	body := `{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been blocked"}}`
	if !noteUpstreamBlockHit("wb-pb", "glm-4.6", http.StatusForbidden, body) {
		t.Fatal("11140 必须被识别为账号级永久封禁")
	}
	if !isPermanentBanned("wb-pb") {
		t.Fatal("11140 后必须登记永久封禁")
	}
	if !failoverStateIsPermanent("wb-pb") {
		t.Fatal("11140 后必须写 sidecar")
	}
	if !isAuthModelCoolingDown("wb-pb", "glm-4.6") {
		t.Fatal("永久封禁账号必须在路由上让位")
	}
}

// TestPermanentBanSurvivesMemoryClear 锁定内存集合清空后 sidecar 仍兜底。
// 插件热重载会重建内存集合，但 sidecar 文件保留——判据不能因此失效。
func TestPermanentBanSurvivesMemoryClear(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	markPermanentBanned("wb-pb2", "glm-4.6")

	clearPermanentBansForTest()
	resetFailoverStateForTest()

	if !failoverStateIsPermanent("wb-pb2") {
		t.Fatal("内存集合清空后 sidecar 必须仍提供判据")
	}
	if !isAccountCoolingDown("wb-pb2") {
		t.Fatal("重启后被封账号必须仍被路由排除")
	}
}

// TestPermanentBanDoesNotBlockOtherAccounts 锁定跨账号隔离：
// 一个号被封，不得牵连同池其它号。
func TestPermanentBanDoesNotBlockOtherAccounts(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-pb3", "idx-pb3", nil)
	h.addAccount("wb-other", "idx-other", nil)

	markPermanentBanned("wb-pb3", "glm-4.6")

	if isAccountCoolingDown("wb-other") {
		t.Fatal("永久封禁不得牵连其它账号")
	}
	if isAuthModelCoolingDown("wb-other", "glm-4.6") {
		t.Fatal("永久封禁不得牵连其它账号的同模型")
	}
}

// TestPermanentBanManualEnableKeepsExclusion 锁定取 A 语义：
// 人工启用不解除插件侧的永久封禁排除，直到插件重启或用户显式清除。
func TestPermanentBanManualEnableKeepsExclusion(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-pb4", "idx-pb4", map[string]any{"disabled": true})
	markPermanentBanned("wb-pb4", "glm-4.6")

	// 用户在面板把 disabled 改回 false。
	h.docOf("idx-pb4")["disabled"] = false

	if !isPermanentBanned("wb-pb4") {
		t.Fatal("人工启用不得自动解除永久封禁")
	}
	if !isAccountCoolingDown("wb-pb4") {
		t.Fatal("人工启用后该号仍必须在路由上让位")
	}
}

// TestPermanentBanClearRemovesExclusion 锁定人工清除的收口：
// 清除后内存、sidecar、路由判据三处一起解除。
func TestPermanentBanClearRemovesExclusion(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	markPermanentBanned("wb-pb5", "glm-4.6")

	if err := clearPermanentBanned("wb-pb5"); err != nil {
		t.Fatalf("清除永久封禁失败: %v", err)
	}
	if isPermanentBanned("wb-pb5") {
		t.Fatal("清除后不得再判为永久封禁")
	}
	if isAccountCoolingDown("wb-pb5") {
		t.Fatal("清除后账号必须恢复可路由")
	}
}

// TestPermanentBanKeyNormalizesAcrossIdentities 锁定三种标识形态同键：
// 宿主 f.ID（workbuddy-<uid>.json）、UID、auth_index 归一后必须指向同一个账号。
//
// 这是「失败记账记的号」与「路由判据查的号」能对上的根本前提：
// 退役后暴露的真实缺陷就是两端用了不同的键，导致封禁在路由侧失效。
func TestPermanentBanKeyNormalizesAcrossIdentities(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)

	const uid = "29d35850-2d06-4bd5-9f8f-0c26d9e76421"
	markPermanentBanned(uid, "glm-4.6")

	for _, alias := range []string{
		"workbuddy-" + uid + ".json",
		"workbuddy-" + uid,
		uid,
	} {
		if !isPermanentBanned(alias) {
			t.Fatalf("别名 %q 必须命中同一个永久封禁记录", alias)
		}
	}
}

// TestHostListOrderStableForRetry 锁定假宿主的账号枚举顺序稳定。
// 换号链路取「第一个可用候选」，顺序不定会让依赖首个候选的用例随机失败。
func TestHostListOrderStableForRetry(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("wb-z", "idx-z", nil)
	h.addAccount("wb-a", "idx-a", nil)
	h.addAccount("wb-m", "idx-m", nil)

	files, err := failoverListFn()
	if err != nil {
		t.Fatalf("列举账号失败: %v", err)
	}
	want := []string{"idx-a", "idx-m", "idx-z"}
	if len(files) != len(want) {
		t.Fatalf("账号数 = %d, want %d", len(files), len(want))
	}
	for i, f := range files {
		if f.AuthIndex != want[i] {
			t.Fatalf("账号顺序 = %v, want %v", files, want)
		}
	}
}

// TestHostListDuplicateEntriesDedupedByRetry 锁定重复条目按 auth_index 去重。
// 生产日志里同一账号在一轮里被换号两次，白烧一次上游额度。
func TestHostListDuplicateEntriesDedupedByRetry(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)
	h.addAccount("dup", "idx-dup", nil)
	h.addAccount("spare", "idx-spare", nil)

	origList := failoverListFn
	t.Cleanup(func() { failoverListFn = origList })
	failoverListFn = func() ([]pluginapi.HostAuthFileEntry, error) {
		files, err := origList()
		if err != nil {
			return nil, err
		}
		// 复刻宿主返回重复条目（同一 auth_index 以不同 ID 形态出现）。
		out := append([]pluginapi.HostAuthFileEntry{}, files...)
		for _, f := range files {
			if f.AuthIndex == "idx-dup" {
				f.ID = "workbuddy-dup.json"
				out = append(out, f)
			}
		}
		return out, nil
	}

	nextID, _, ok := pickNextAuthForModel("other-account", "glm-4.6")
	if !ok {
		t.Fatal("应有可换的候选")
	}
	if nextID != "dup" {
		t.Fatalf("换号目标 = %q, want dup", nextID)
	}
}
