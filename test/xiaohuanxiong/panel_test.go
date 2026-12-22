// panel_test.go 覆盖 TASK-11 面板骨架：servePanel 响应头与正文、/panel 注册资源条目与资源路由可达。
// 测试包名与插件一致，由 cgo-shim 复制进临时模块编译运行。
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// TestServePanelResponse 断言 servePanel 返回 200、正确内容类型、禁用缓存头与含 const API 的面板 HTML。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-11 补齐 TEST-11 的 servePanel 响应断言。
func TestServePanelResponse(t *testing.T) {
	if panelAPIBase != "/v0/management/plugins/shangtang-provider" {
		t.Fatalf("panelAPIBase 期望 /v0/management/plugins/shangtang-provider，实际 %s", panelAPIBase)
	}
	req := httptest.NewRequest(http.MethodGet, panelResourcePath, nil)
	rec := httptest.NewRecorder()
	servePanel(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("servePanel 状态码期望 200，实际 %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != panelContentType {
		t.Fatalf("Content-Type 期望 %s，实际 %s", panelContentType, got)
	}
	if got := rec.Header().Get("Cache-Control"); got != panelCacheControl {
		t.Fatalf("Cache-Control 期望 %s，实际 %s", panelCacheControl, got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "const API = \"/v0/management/plugins/shangtang-provider\"") {
		t.Fatalf("servePanel 响应体缺少期望的 const API 字面值")
	}
	if body != string(panelHTML) {
		t.Fatalf("servePanel 响应体应与内嵌 panelHTML 一致")
	}
}

// TestPanelResourceRegisteredAndRoutable 断言资源列表含 /panel 条目，且 GET 资源路径经 handleManagement 返回面板 HTML。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-11 断言注册资源条目与 /v0/resource 前缀路由可达。
func TestPanelResourceRegisteredAndRoutable(t *testing.T) {
	// 1. managementRegistration() 的资源列表含 /panel 条目与内容类型。
	reg := managementRegistration()
	found := false
	for _, resource := range reg.Resources {
		if resource.Path == panelResourcePath {
			found = true
			if resource.Type != panelContentType {
				t.Fatalf("/panel 资源 Type 期望 %s，实际 %s", panelContentType, resource.Type)
			}
		}
	}
	if !found {
		t.Fatalf("managementRegistration() 缺少 %s 资源条目: %+v", panelResourcePath, reg.Resources)
	}
	// 2. 注册声明的资源列表含 panel 条目（路径 /panel，类型 text/html; charset=utf-8）。
	decl := xhxRegistration()
	if len(decl.Resources) == 0 || decl.Resources[0].Path != panelResourcePath || decl.Resources[0].Type != panelContentType {
		t.Fatalf("xhxRegistration 资源列表不符合预期: %+v", decl.Resources)
	}
	// 3. GET 资源路径经 handleManagement 返回 200 与面板 HTML。
	raw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   resourceBase + panelResourcePath,
	})
	respRaw, err := handleManagement(raw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(respRaw, &env); err != nil {
		t.Fatalf("解析面板资源响应失败: %v", err)
	}
	if !env.OK {
		t.Fatalf("面板资源响应期望 ok=true，实际: %+v", env.Error)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("解码 ManagementResponse 失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("面板资源状态码期望 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Headers.Get("Content-Type"); got != panelContentType {
		t.Fatalf("面板资源 Content-Type 期望 %s，实际 %s", panelContentType, got)
	}
	if got := resp.Headers.Get("Cache-Control"); got != panelCacheControl {
		t.Fatalf("面板资源 Cache-Control 期望 %s，实际 %s", panelCacheControl, got)
	}
	if !strings.Contains(string(resp.Body), "const API") {
		t.Fatalf("面板资源响应体缺少 const API")
	}
	// 4. 非 GET 请求落入 management_not_found，避免把资源路径当管理写接口。
	postRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodPost,
		"path":   resourceBase + panelResourcePath,
	})
	postResp, err := handleManagement(postRaw)
	if err != nil {
		t.Fatalf("handleManagement(POST) 返回错误: %v", err)
	}
	var postEnv envelope
	if err := json.Unmarshal(postResp, &postEnv); err != nil {
		t.Fatalf("解析 POST 资源响应失败: %v", err)
	}
	if postEnv.OK || postEnv.Error == nil || postEnv.Error.Code != "management_not_found" {
		t.Fatalf("POST 资源路径期望 management_not_found，实际: %+v", postEnv)
	}
	// 5. 面板脚本按完整管理前缀调用 /checkin/config 时归一化可达。
	normRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   panelAPIBase + "/checkin/config",
	})
	normResp, err := handleManagement(normRaw)
	if err != nil {
		t.Fatalf("handleManagement(归一化路径) 返回错误: %v", err)
	}
	var normEnv envelope
	if err := json.Unmarshal(normResp, &normEnv); err != nil {
		t.Fatalf("解析归一化路径响应失败: %v", err)
	}
	if !normEnv.OK {
		t.Fatalf("面板完整管理前缀归一化后应可达，实际: %+v", normEnv.Error)
	}
}
