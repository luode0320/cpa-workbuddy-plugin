// permanent_ban_test.go 锁定「账号级永久封禁（11140）」的识别、落点与路由排除。
//
// 生产缺陷回归（2026-11-09）：被封禁账号 33d23f97 在 60 分钟内被探活 66 次，
// 全部返回 403 11140（request illegal / account blocked），纯属浪费上游调用。
// 11140 表示凭据已被上游封死，换模型、等冷却、人工启用都不会解除。
//
// 2026-12-13 退役禁用探活后，permanent 的排除不再依赖「探活跳过它」，
// 改由 permanent_ban.go 的内存集合 + sidecar 独立承担。
package main

import (
	"testing"
)

// TestIsPermanentBanError 验证 11140 的识别边界。
// [参数] t：测试上下文
// [返回] 无
// 最近修改时间：2026-11-09 21:50:00；改动原因：新增，探活需跳过被封禁账号。
func TestIsPermanentBanError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{
			name:   "生产实测原文",
			status: 403,
			body:   `{"code":11140,"msg":"request illegal","requestId":"x","retry_policy":{"retry":false}}`,
			want:   true,
		},
		{name: "400 承载同样识别", status: 400, body: `{"code":11140}`, want: true},
		{name: "11128 渠道拦截不归此类", status: 400, body: `{"code":11128,"msg":"unapproved channel"}`, want: false},
		{name: "普通 403 不归此类", status: 403, body: `forbidden`, want: false},
		{name: "500 不归此类", status: 500, body: `{"code":11140}`, want: false},
		{name: "空正文不归此类", status: 403, body: ``, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPermanentBanError(tc.status, tc.body); got != tc.want {
				t.Fatalf("isPermanentBanError(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

// TestParseFailoverAuthDocPermanent 验证 failover_permanent 标记被正确解析。
// [参数] t：测试上下文
// [返回] 无
// 最近修改时间：2026-11-09 21:50:00；改动原因：新增。
func TestParseFailoverAuthDocPermanent(t *testing.T) {
	doc := parseFailoverAuthDoc([]byte(`{"disabled":true,"failover_permanent":true}`))
	if !doc.permanent {
		t.Fatal("failover_permanent=true 应解析为 permanent")
	}
	doc2 := parseFailoverAuthDoc([]byte(`{"disabled":true}`))
	if doc2.permanent {
		t.Fatal("缺少 failover_permanent 时不得判为永久封禁")
	}
}

// TestPermanentBanExcludedFromRouting 锁定永久封禁账号在路由上彻底让位。
//
// 这是端到端断言：只测 isPermanentBanError 无法发现「路由判据漏了 permanent 判断」。
// [参数] t：测试上下文
// [返回] 无
// 最近修改时间：2026-11-09 21:55:00；改动原因：新增。
// 最近修改时间：2026-12-13；改动原因：由「不进探活候选」改为「不进路由」。
func TestPermanentBanExcludedFromRouting(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	h := newFailoverFakeHost(t)
	// 正常账号：必须仍可路由。
	h.addAccount("healthy", "idx-h", nil)
	// 永久封禁：不得路由。
	h.addAccount("banned", "idx-b", nil)

	markPermanentBanned("banned", "deepseek-v4.1-flash")

	// 永久封禁账号在所有模型上都必须让位（凭据已被上游封死）。
	if !isAuthModelCoolingDown("banned", "deepseek-v4.1-flash") {
		t.Fatal("永久封禁账号不得参与路由")
	}
	if !isAccountCoolingDown("banned") {
		t.Fatal("永久封禁账号必须在账号维度让位")
	}
	// 健康账号必须仍可路由，证明排除不是「全部跳过」。
	if isAccountCoolingDown("healthy") {
		t.Fatal("健康账号不得被牵连")
	}
	if isAuthModelCoolingDown("healthy", "deepseek-v4.1-flash") {
		t.Fatal("健康账号不得被牵连")
	}
}

// TestPermanentBanSurvivesRestart 锁定跨重启存活：内存集合清空后 sidecar 兜底。
// [参数] t：测试上下文
// [返回] 无
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanSurvivesRestart(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	markPermanentBanned("banned-restart", "glm-4.6")

	// 模拟插件热重载：内存集合与 sidecar 内存镜像全清，磁盘文件保留。
	clearPermanentBansForTest()
	resetFailoverStateForTest()

	if !isPermanentBanned("banned-restart") {
		t.Fatal("重启后 sidecar 必须仍能提供永久封禁判据")
	}
	if !isAccountCoolingDown("banned-restart") {
		t.Fatal("重启后被封账号必须仍被路由排除")
	}
}

// TestPermanentBanClearRestoresRouting 锁定人工清除后账号恢复可路由。
// [参数] t：测试上下文
// [返回] 无
// 最近修改时间：2026-12-13；改动原因：新增。
func TestPermanentBanClearRestoresRouting(t *testing.T) {
	resetFailover(t)
	isolateFailoverSidecar(t)
	markPermanentBanned("banned-clear", "glm-4.6")

	if err := clearPermanentBanned("banned-clear"); err != nil {
		t.Fatalf("清除永久封禁失败: %v", err)
	}
	if isPermanentBanned("banned-clear") {
		t.Fatal("清除后不得再判为永久封禁")
	}
	if isAccountCoolingDown("banned-clear") {
		t.Fatal("清除后账号必须恢复可路由")
	}
}
