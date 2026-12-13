// model_circuit_test.go 验证 11128「请求被拦截」的记账落点。
//
// 历史：本文件曾覆盖独立熔断状态机（跨账号聚合、60 秒闸门、窗口清理），
// 2026-10-20 重构为「11128 直接写账号×模型冷却」，2026-10-21 起改为双写：
// 冷却阶梯（accountFailover）+ 盘上禁用（failover_disable），恢复只由 60 秒
// 禁用探活决定，冷却探活已移除。
//
// 2026-12-13 退役写盘禁用与禁用探活后，「双写」变成「单写」：11128 只写
// 账号×模型冷却阶梯，不再写盘禁用账号。这里的用例聚焦两件事：
//  1. 判据边界（11128 / 11140 / 6004 不能混淆）；
//  2. 命中后只落模型级冷却，不牵连同账号其它模型、也不牵连其它账号。
package main

import (
	"strings"
	"testing"
)

// TestIsModelBlockedErrorClassifiesUpstreamRiskControl 验证风控错误分类边界：
// 11128 是被拦截、11140 是账号级封禁、6004 是频率限制，三者必须区分开。
func TestIsModelBlockedErrorClassifiesUpstreamRiskControl(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{
			name:   "11128 请求被拦截",
			status: 400,
			body:   `{"code":11128,"msg":"request illegal","displayMsg":{"zh":"请求被拦截，请重新发送"}}`,
			want:   true,
		},
		{
			name:   "11128 以 403 返回同样命中",
			status: 403,
			body:   `{"code":11128,"msg":"request illegal"}`,
			want:   true,
		},
		{
			name:   "11140 账号级封禁必须排除",
			status: 403,
			body:   `{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been blocked"}}`,
			want:   false,
		},
		{
			name:   "11140 与 11128 混排时以账号级为准",
			status: 403,
			body:   `{"code":11140,"msg":"request illegal","ref":"11128"}`,
			want:   false,
		},
		{
			name:   "6004 频率限制不属拦截",
			status: 400,
			body:   `{"code":6004,"msg":"usage exceeds frequency limit"}`,
			want:   false,
		},
		{
			name:   "429 不在判定范围",
			status: 429,
			body:   `{"code":11128}`,
			want:   false,
		},
		{
			name:   "空正文不算",
			status: 400,
			body:   "",
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isModelBlockedError(tc.status, tc.body); got != tc.want {
				t.Fatalf("isModelBlockedError(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

// TestClassifyUpstreamFailureBlocks11128AtModelScope 验证 11128 被归到账号×模型
// 冷却，而不是「不记账」。这是整个方案的根因修复点：旧实现把它判成
// failureScopeNone，导致被拦截的组合永远不会冷却、也不会被探活验证。
func TestClassifyUpstreamFailureBlocks11128AtModelScope(t *testing.T) {
	body := `{"code":11128,"msg":"request illegal"}`
	if got := classifyUpstreamFailure(400, body); got != failureScopeAuthModel {
		t.Fatalf("11128 应归入账号×模型冷却, got %v", got)
	}
	// 11140 仍是账号级：封号换模型也不可用。
	if got := classifyUpstreamFailure(403, `{"code":11140}`); got != failureScopeAccount {
		t.Fatalf("11140 应归入账号级冷却, got %v", got)
	}
	// 普通业务 400 不记账：换账号同样失败。
	if got := classifyUpstreamFailure(400, `{"code":1234,"msg":"bad request"}`); got != failureScopeNone {
		t.Fatalf("普通 400 不应记账, got %v", got)
	}
}

// TestNoteModelBlockedHitWritesModelCooldown 验证一次 11128 命中就把该账号的
// 这个模型放进冷却，进而被路由跳过。
func TestNoteModelBlockedHitWritesModelCooldown(t *testing.T) {
	resetFailover(t)

	const (
		authA = "workbuddyai-auth-a.json"
		model = "deepseek-v4.1-flash"
	)

	if !noteModelBlockedHit(authA, model) {
		t.Fatal("命中 11128 应写入冷却")
	}
	if !isAuthModelCoolingDown(authA, model) {
		t.Fatal("写入后该账号应在该模型上处于冷却，路由才会跳过它")
	}
	// 只影响该模型：同账号的其它模型不受牵连。
	if isAuthModelCoolingDown(authA, "glm-5") {
		t.Fatal("11128 只应冷却命中的模型，不应牵连同账号的其它模型")
	}
	// 只影响该账号：其它账号的同模型不受牵连。
	if isAuthModelCoolingDown("workbuddyai-auth-b.json", model) {
		t.Fatal("11128 只应冷却命中账号，不应牵连其它账号")
	}
}

// TestModelBlockedOnlyCoolsHitModel 验证 11128 的唯一落点是模型级冷却：
// 不得写盘禁用、不得记账号级冷却、不得牵连同账号其它模型与其它账号。
//
// 退役前这里断言「两侧都落」（冷却 + 写盘禁用）；退役写盘禁用后只剩冷却侧。
func TestModelBlockedOnlyCoolsHitModel(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)

	const (
		authA = "workbuddyai-auth-a"
		model = "deepseek-v4.1-flash"
	)
	h.addAccount(authA, "idx-"+authA, nil)

	if !noteModelBlockedHit(authA, model) {
		t.Fatal("命中 11128 应记账")
	}
	// 1. 冷却侧：模型维度只记到命中的那个模型，同账号其它模型没有冷却记录。
	if _, until, ok := authModelFailoverSnapshot(authA, model); !ok || until.IsZero() {
		t.Fatal("缺少账号×模型级冷却记录")
	}
	if _, until, ok := authModelFailoverSnapshot(authA, "glm-5"); ok && !until.IsZero() {
		t.Fatal("11128 只应给命中的模型记冷却，不应牵连同账号其它模型")
	}
	// 2. 不得写盘禁用：11128 是模型级拦截，账号本身仍可服务其它模型。
	if got := h.writeCount(); got != 0 {
		t.Fatalf("11128 不得写盘, writes=%d", got)
	}
	if doc := h.docOf("idx-" + authA); doc["disabled"] == true {
		t.Fatalf("11128 不得写盘禁用该账号: %v", doc)
	}
	// 3. 不得记入账号级冷却：否则该号会从所有模型上被摘掉。
	if count, _, ok := failoverStateSnapshot(authA); ok && count != 0 {
		t.Fatalf("11128 不得记入账号级冷却, count=%d", count)
	}
	// 4. 跨账号隔离：别的账号既没被禁、也没在同模型上记冷却。
	if isAccountCoolingDown("workbuddyai-auth-b") {
		t.Fatal("11128 只应冷却命中账号，不应牵连其它账号")
	}
	if isAuthModelCoolingDown("workbuddyai-auth-b", model) {
		t.Fatal("11128 只应冷却命中账号，不应牵连其它账号的同模型")
	}
}

// TestAccountLevelFailureOnlyCoolsInMemory 验证账号级失败（401）的唯一落点
// 是内存冷却阶梯：不得写盘禁用、不得写 permanent 标记。
//
// [返回] 无；断言失败直接 t.Fatal。
// 最近修改时间：2026-10-21；改动原因：新增，补齐账号级维度的双写覆盖。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，断言改为「只写内存冷却」。
func TestAccountLevelFailureOnlyCoolsInMemory(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)

	const authA = "acct-dual"
	h.addAccount(authA, "idx-"+authA, nil)

	if !recordAccountFailureForModel(authA, "glm-4.6", 401, "") {
		t.Fatal("401 应计入记账")
	}
	count, until, ok := failoverStateSnapshot(authA)
	if !ok || count != 1 || until.IsZero() {
		t.Fatalf("冷却侧未落: count=%d until=%v ok=%v", count, until, ok)
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("账号级失败不得写盘, writes=%d", got)
	}
	if doc := h.docOf("idx-" + authA); doc["disabled"] == true {
		t.Fatalf("账号级失败不得写盘禁用: %v", doc)
	}
	if failoverStateIsPermanent(authA) {
		t.Fatal("普通 401 不得标记为永久封禁")
	}
	if !isAccountCoolingDown(authA) {
		t.Fatal("账号级失败后该号必须被路由判据跳过")
	}
}

// TestRepeatedFailuresDoNotTouchDisk 锁定失败风暴的成本：同一号在一个
// 故障生命周期内只写内存冷却，不触发任何磁盘 IO。
//
// [返回] 无；断言失败直接 t.Fatal。
// 最近修改时间：2026-10-21；改动原因：新增，锁定禁用写盘的 RPC 短路。
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用，断言改为「完全不写盘」。
func TestRepeatedFailuresDoNotTouchDisk(t *testing.T) {
	resetFailover(t)
	h := newFailoverFakeHost(t)

	const authA = "storm"
	h.addAccount(authA, "idx-"+authA, nil)

	for i := 1; i <= 3; i++ {
		if !recordAccountFailureForModel(authA, "glm-4.6", 500, "") {
			t.Fatalf("第 %d 次失败应记账", i)
		}
	}
	if got := h.writeCount(); got != 0 {
		t.Fatalf("连续失败不得写盘, got %d", got)
	}
	count, _, ok := failoverStateSnapshot(authA)
	if !ok || count != 3 {
		t.Fatalf("冷却阶梯应随失败递增到 3, count=%d ok=%v", count, ok)
	}
}

// TestBlockedErrorBodyMarkersCoverProductionShape 用生产实测报文做回归，
// 防止上游文案变化后判定静默失效。
func TestBlockedErrorBodyMarkersCoverProductionShape(t *testing.T) {
	// 生产原样报文（2026-10-18，1,173 次）
	production := `{"code":11128,"msg":"request illegal","requestId":"e1a6043f-92ab-4eb8-b5c0-a1791dea9a24","displayMsg":{"en":"Request blocked. Please send it again","zh":"请求被拦截，请重新发送"}}`
	if !isModelBlockedError(400, production) {
		t.Fatal("生产 11128 报文必须被识别为请求被拦截")
	}
	if !strings.Contains(production, "11128") {
		t.Fatal("回归样本本身应包含 11128")
	}
}
