package main

import (
	"strings"
	"testing"
)

// TestPanelCallsCreditsRoute 校验面板额度请求走 /credits。
//
// 路由名回退到 /quota 就会被宿主同名路由抢占，面板拿到的是宿主的
// 400 auth_index is required，而不是插件的额度数据。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，防止面板路由回退。
func TestPanelCallsCreditsRoute(t *testing.T) {
	if !strings.Contains(string(panelHTML), `api("/credits")`) {
		t.Error("面板应调用 /credits 额度路由")
	}
	if strings.Contains(string(panelHTML), `api("/quota")`) {
		t.Error("面板不应再调用 /quota：宿主同名路由会抢占")
	}
}

// TestPanelRendersTotalQuotaCard 校验面板存在「可用总积分」卡片。
//
// 用户第 6 点需求是面板顶部展示所有可用账号的总积分，
// 少这张卡等于需求未落地。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，总积分卡片存在性。
func TestPanelRendersTotalQuotaCard(t *testing.T) {
	html := string(panelHTML)
	if !strings.Contains(html, "可用总积分") {
		t.Error("面板应展示「可用总积分」卡片")
	}
	if !strings.Contains(html, "quotaTotalItem") {
		t.Error("面板应通过 quotaTotalItem 渲染总积分卡片")
	}
}

// TestPanelShowsStaleQuotaMarker 校验陈旧快照在行内有明确标记。
//
// 回显旧额度却不标出来，用户会把旧值当成当前值判断账号可用性。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，陈旧标记存在性。
func TestPanelShowsStaleQuotaMarker(t *testing.T) {
	html := string(panelHTML)
	if !strings.Contains(html, "q.stale") {
		t.Error("面板应按 stale 字段区分陈旧快照与实时额度")
	}
	if !strings.Contains(html, "上次快照") {
		t.Error("陈旧快照应带可见的「上次快照」标记")
	}
}

// TestPanelTotalUsesBackendSummary 校验总积分取后端汇总而非前端重算。
//
// 前端重算只能拿到本轮查询结果：上游不可达时会把合计退化成 0，
// 后端汇总会带上落盘快照，额度拿不到时显示的仍是上次成功的值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 21:20:00；改动原因：新增，总积分数据来源。
func TestPanelTotalUsesBackendSummary(t *testing.T) {
	html := string(panelHTML)
	if !strings.Contains(html, "d.total") {
		t.Error("面板应读取 /credits 响应里的 total 汇总")
	}
	if strings.Contains(html, "sumAvailableQuota(accounts)") {
		t.Error("总积分不应在前端从账号列表重算")
	}
}
