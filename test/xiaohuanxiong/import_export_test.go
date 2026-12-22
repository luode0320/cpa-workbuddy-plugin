// import_export_test.go 覆盖 TASK-14 的管理路由表、账号导入导出往返与账号运维路由。
// 所有凭据均为脱敏测试夹具，auth 目录与积分根目录使用 t.TempDir() 隔离，不访问外网。
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxDecodeManagementResponse 断言管理响应封包成功并解出宿主 ManagementResponse。
// [参数] t：测试上下文；env：管理响应封包。
// [返回] pluginapi.ManagementResponse：解出的宿主响应结构。
// 最近修改时间：2026-12-21；改动原因：TASK-14 统一管理响应解包辅助，供 zip 导出与既有测试复用。
func xhxDecodeManagementResponse(t *testing.T, env envelope) pluginapi.ManagementResponse {
	t.Helper()
	if !env.OK {
		t.Fatalf("管理响应封包期望 ok=true，实际错误: %+v", env.Error)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("解码 ManagementResponse 失败: %v，原文: %s", err, string(env.Result))
	}
	return resp
}

// xhxDecodeManagementResult 断言管理响应状态码为 200 并把 ManagementResponse 正文解码到目标结构。
// [参数] t：测试上下文；env：管理响应封包；target：解码目标指针。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 管理路由统一包装 ManagementResponse 后供各测试解包复用。
func xhxDecodeManagementResult(t *testing.T, env envelope, target any) {
	t.Helper()
	resp := xhxDecodeManagementResponse(t, env)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("管理响应状态码期望 200，实际 %d，正文: %s", resp.StatusCode, string(resp.Body))
	}
	if err := json.Unmarshal(resp.Body, target); err != nil {
		t.Fatalf("解码管理响应正文失败: %v，正文: %s", err, string(resp.Body))
	}
}

// xhxResetManagementState 清空面板级管理内存状态并在测试结束时恢复原值。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 隔离选中账号与刷新摘要，避免测试互相污染。
func xhxResetManagementState(t *testing.T) {
	t.Helper()
	managementStateMu.Lock()
	beforeSelected := managementSelectedAuth
	beforeRefresh := managementLastRefresh
	managementSelectedAuth = ""
	managementLastRefresh = managementRefreshSummary{}
	managementStateMu.Unlock()
	t.Cleanup(func() {
		managementStateMu.Lock()
		managementSelectedAuth = beforeSelected
		managementLastRefresh = beforeRefresh
		managementStateMu.Unlock()
	})
}

// xhxManagementCall 经 management.handle 方法调用指定管理路由并返回响应封包。
// [参数] t：测试上下文；method：HTTP 方法；path：完整管理路径；query：查询参数，可为 nil；body：请求体，可为 nil。
// [返回] envelope：解析后的响应封包。
// 最近修改时间：2026-12-21；改动原因：TASK-14 简化管理路由调用负载构造。
func xhxManagementCall(t *testing.T, method, path string, query map[string][]string, body []byte) envelope {
	t.Helper()
	payload := map[string]any{"method": method, "path": path}
	if query != nil {
		payload["query"] = query
	}
	if body != nil {
		payload["body"] = body
	}
	return xhxCallEnvelope(t, pluginabi.MethodManagementHandle, xhxMustJSON(t, payload))
}

// TestManagementRouteTableComplete 断言管理路由表覆盖 18 条路径共 19 条路由与 /panel 资源。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 覆盖路由表补齐后的完整性与注册方法可达。
func TestManagementRouteTableComplete(t *testing.T) {
	wantRoutes := []struct {
		method string
		suffix string
	}{
		{http.MethodGet, mgmtPathAccounts},
		{http.MethodPost, mgmtPathRefresh},
		{http.MethodGet, mgmtPathRefreshStatus},
		{http.MethodGet, mgmtPathCredits},
		{http.MethodPost, keepalivePath},
		{http.MethodGet, keepaliveStatusPath},
		{http.MethodPost, mgmtPathCheckin},
		{http.MethodGet, mgmtPathCheckinConfig},
		{http.MethodPost, mgmtPathCheckinConfig},
		{http.MethodPost, mgmtPathImport},
		{http.MethodGet, mgmtPathExport},
		{http.MethodGet, mgmtPathExportZip},
		{http.MethodPost, mgmtPathSelect},
		{http.MethodPost, mgmtPathDelete},
		{http.MethodPost, mgmtPathPermanentClear},
		{http.MethodGet, mgmtPathModels},
		{http.MethodPost, mgmtPathTestActive},
		{http.MethodPost, mgmtPathLoginStart},
		{http.MethodGet, mgmtPathLoginPoll},
	}
	// 1. 经 management.register 宿主方法拿到的路由表与资源表完整。
	env := xhxCallEnvelope(t, pluginabi.MethodManagementRegister, nil)
	if !env.OK {
		t.Fatalf("management.register 期望 ok=true，实际错误: %+v", env.Error)
	}
	var reg managementRegistrationResponse
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatalf("解码 management.register 结果失败: %v", err)
	}
	if len(reg.Routes) != len(wantRoutes) {
		t.Fatalf("管理路由条数期望 %d，实际 %d: %+v", len(wantRoutes), len(reg.Routes), reg.Routes)
	}
	have := make(map[string]bool, len(reg.Routes))
	for _, route := range reg.Routes {
		have[route.Method+" "+route.Path] = true
	}
	for _, want := range wantRoutes {
		key := want.method + " " + managementBase + want.suffix
		if !have[key] {
			t.Fatalf("管理路由表缺少 %s", key)
		}
	}
	// 2. 资源表含 /panel 条目与内容类型。
	foundPanel := false
	for _, resource := range reg.Resources {
		if resource.Path == panelResourcePath && resource.Type == panelContentType {
			foundPanel = true
		}
	}
	if !foundPanel {
		t.Fatalf("管理资源表缺少 /panel 条目: %+v", reg.Resources)
	}
}

// TestImportExportRoundTrip 断言导入 1 个脱敏账号后导出 JSON 与 zip 均可读回且字段齐全。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 覆盖 TEST-14 的导入导出往返断言。
func TestImportExportRoundTrip(t *testing.T) {
	xhxResetManagementState(t)
	xhxResetFailoverForTest(t)
	_ = xhxUseTestCredits(t)
	xhxUseTestAuthDir(t)

	uid := "uid-import-1"
	importDoc := map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    "tok-import-access",
		"refresh_token":   "tok-import-refresh",
		"user_id":         uid,
		"office_identity": "personal",
		"custom_extra":    "keep-me",
	}
	importBody := xhxMustJSON(t, map[string]any{"raw": string(xhxMustJSON(t, importDoc))})
	// 1. POST /import 导入 1 个账号。
	var importResp struct {
		Success  bool                  `json:"success"`
		Count    int                   `json:"count"`
		Accounts []importAccountResult `json:"accounts"`
		Error    string                `json:"error"`
	}
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathImport, nil, importBody), &importResp)
	if !importResp.Success || importResp.Count != 1 || importResp.Error != "" {
		t.Fatalf("导入结果不符合预期: %+v", importResp)
	}
	if len(importResp.Accounts) != 1 || importResp.Accounts[0].UID != uid || importResp.Accounts[0].Error != "" {
		t.Fatalf("导入账号条目不符合预期: %+v", importResp.Accounts)
	}
	files, err := listAuthFiles()
	if err != nil {
		t.Fatalf("列举 auth 文件失败: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("导入 1 个账号后 listAuthFiles 期望长度 1，实际 %d: %v", len(files), files)
	}

	// 2. GET /export 返回整库导出文档，凭据字段齐全。
	var doc exportDoc
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathExport, nil, nil), &doc)
	if doc.Version != exportDocVersion || doc.Plugin != providerName || doc.Count != 1 || doc.ExportedAt == "" {
		t.Fatalf("导出文档头字段不符合预期: version=%d plugin=%q count=%d exported_at=%q", doc.Version, doc.Plugin, doc.Count, doc.ExportedAt)
	}
	if len(doc.Accounts) != 1 || doc.Accounts[0].UID != uid || doc.Accounts[0].Error != "" {
		t.Fatalf("导出账号条目不符合预期: %+v", doc.Accounts)
	}
	var cred map[string]any
	if err := json.Unmarshal(doc.Accounts[0].Credential, &cred); err != nil {
		t.Fatalf("解码导出凭据失败: %v", err)
	}
	for key, want := range map[string]string{
		"access_token":    "tok-import-access",
		"refresh_token":   "tok-import-refresh",
		"user_id":         uid,
		"office_identity": "personal",
		"custom_extra":    "keep-me",
	} {
		if got, _ := cred[key].(string); got != want {
			t.Fatalf("导出凭据字段 %s 期望 %q，实际 %q: %+v", key, want, got, cred)
		}
	}

	// 3. GET /export/zip 返回 zip 附件，读回条目数等于账号数且内容可解析。
	zipResp := xhxDecodeManagementResponse(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathExportZip, nil, nil))
	if zipResp.StatusCode != http.StatusOK {
		t.Fatalf("导出 zip 状态码期望 200，实际 %d，正文: %s", zipResp.StatusCode, string(zipResp.Body))
	}
	if got := zipResp.Headers.Get(headerContentType); got != exportZipContentType {
		t.Fatalf("导出 zip Content-Type 期望 %s，实际 %s", exportZipContentType, got)
	}
	disposition := zipResp.Headers.Get(headerContentDisposition)
	if !strings.HasPrefix(disposition, "attachment; filename=\""+providerName+"-"+exportZipCredentialLabel+"-") || !strings.HasSuffix(disposition, exportZipExtension+"\"") {
		t.Fatalf("导出 zip 附件头不符合预期: %q", disposition)
	}
	reader, err := zip.NewReader(bytes.NewReader(zipResp.Body), int64(len(zipResp.Body)))
	if err != nil {
		t.Fatalf("zip 读回失败: %v", err)
	}
	if len(reader.File) != 1 {
		t.Fatalf("zip 条目数期望 1，实际 %d", len(reader.File))
	}
	entry, err := reader.File[0].Open()
	if err != nil {
		t.Fatalf("打开 zip 条目失败: %v", err)
	}
	entryRaw, err := io.ReadAll(entry)
	_ = entry.Close()
	if err != nil {
		t.Fatalf("读取 zip 条目失败: %v", err)
	}
	sa, err := parseStoredAuth(entryRaw)
	if err != nil {
		t.Fatalf("zip 条目凭据解析失败: %v，原文: %s", err, string(entryRaw))
	}
	if sa.UserID != uid || sa.RefreshToken != "tok-import-refresh" {
		t.Fatalf("zip 条目凭据字段不符合预期: %+v", sa)
	}
}

// TestManagementAccountOperations 断言账号列表、选择、清除失败、刷新摘要、登录与删除路由的真实行为。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 覆盖 8 个补齐 handler 的最小真实行为。
func TestManagementAccountOperations(t *testing.T) {
	xhxResetManagementState(t)
	xhxResetFailoverForTest(t)
	_ = xhxUseTestCredits(t)
	authDir := xhxUseTestAuthDir(t)
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":500,"msg":"boom"}`))
	}))
	uid := "uid-mgmt-1"
	path := xhxCreditsWriteAuthFile(t, authDir, uid, "personal")

	// 1. GET /accounts 列出 1 个账号且未选中。
	var accounts struct {
		Items []struct {
			AuthIndex string         `json:"auth_index"`
			UID       string         `json:"uid"`
			Name      string         `json:"name"`
			File      string         `json:"file"`
			Disabled  bool           `json:"disabled"`
			Credits   creditSnapshot `json:"credits"`
		} `json:"items"`
		Selected string `json:"selected"`
	}
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathAccounts, nil, nil), &accounts)
	if len(accounts.Items) != 1 || accounts.Items[0].AuthIndex != uid || accounts.Items[0].UID != uid || accounts.Selected != "" {
		t.Fatalf("/accounts 初始结果不符合预期: %+v", accounts)
	}
	if accounts.Items[0].Credits.Available != unknownCredits {
		t.Fatalf("/accounts 未刷新时积分应为未知 -1，实际 %+v", accounts.Items[0].Credits)
	}

	// 2. POST /select 记录选中账号并可从 /accounts 回读。
	var selected map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathSelect, nil, xhxMustJSON(t, map[string]any{"auth_id": uid})), &selected)
	if got, _ := selected["selected"].(string); got != uid {
		t.Fatalf("/select 选中结果期望 %q，实际 %+v", uid, selected)
	}
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathAccounts, nil, nil), &accounts)
	if accounts.Selected != uid {
		t.Fatalf("/accounts 回读 selected 期望 %q，实际 %q", uid, accounts.Selected)
	}

	// 3. POST /permanent/clear 清除失败状态。
	var cleared map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathPermanentClear, nil, xhxMustJSON(t, map[string]any{"auth_index": uid})), &cleared)
	if ok, _ := cleared["cleared"].(bool); !ok {
		t.Fatalf("/permanent/clear 期望 cleared=true，实际 %+v", cleared)
	}

	// 4. GET /refresh/status 初始为空摘要；POST /refresh 后记录 1 个未知账号。
	var status managementRefreshSummary
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathRefreshStatus, nil, nil), &status)
	if status.Count != 0 || status.UpdatedAt != "" {
		t.Fatalf("/refresh/status 初始摘要期望空，实际 %+v", status)
	}
	var refreshed creditsResponse
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathRefresh, nil, nil), &refreshed)
	if len(refreshed.Items) != 1 || refreshed.UnknownCount != 1 || refreshed.Total != 0 {
		t.Fatalf("/refresh 结果不符合预期: %+v", refreshed)
	}
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathRefreshStatus, nil, nil), &status)
	if status.Count != 1 || status.UnknownCount != 1 || status.UpdatedAt == "" {
		t.Fatalf("/refresh/status 刷新后摘要不符合预期: %+v", status)
	}

	// 5. POST /login/start 返回授权地址与 state；GET /login/poll 无码返回 pending。
	var started map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathLoginStart, nil, nil), &started)
	if got, _ := started["status"].(string); got != "started" {
		t.Fatalf("/login/start 状态期望 started，实际 %+v", started)
	}
	if got, _ := started["url"].(string); !strings.Contains(got, authorizePagePath) {
		t.Fatalf("/login/start 授权地址缺少 %s: %+v", authorizePagePath, started)
	}
	state, _ := started["state"].(string)
	if state == "" {
		t.Fatalf("/login/start 缺少 state: %+v", started)
	}
	if seconds, _ := started["poll_interval_seconds"].(float64); int(seconds) != int(loginPollInterval/time.Second) {
		t.Fatalf("/login/start poll_interval_seconds 期望 %d，实际 %+v", int(loginPollInterval/time.Second), started["poll_interval_seconds"])
	}
	var pending map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathLoginPoll, map[string][]string{mgmtQueryState: {state}}, nil), &pending)
	if got, _ := pending["status"].(string); got != string(pluginapi.AuthLoginStatusPending) {
		t.Fatalf("/login/poll 无码期望 pending，实际 %+v", pending)
	}
	var unknownState map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathLoginPoll, map[string][]string{mgmtQueryState: {"state-not-exist"}}, nil), &unknownState)
	if got, _ := unknownState["status"].(string); got != "error" {
		t.Fatalf("/login/poll 未知 state 期望 error，实际 %+v", unknownState)
	}
	var missingState map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathLoginPoll, nil, nil), &missingState)
	if got, _ := missingState["status"].(string); got != "error" {
		t.Fatalf("/login/poll 缺 state 期望 error，实际 %+v", missingState)
	}

	// 6. POST /delete 缺参报错；带 auth_index 删除 auth 文件并清空选中。
	var deleteMissing map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathDelete, nil, nil), &deleteMissing)
	if deleteMissing["error"] == nil {
		t.Fatalf("/delete 缺参期望 error，实际 %+v", deleteMissing)
	}
	var deleted map[string]any
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodPost, managementBase+mgmtPathDelete, nil, xhxMustJSON(t, map[string]any{"auth_index": uid})), &deleted)
	if ok, _ := deleted["deleted"].(bool); !ok {
		t.Fatalf("/delete 期望 deleted=true，实际 %+v", deleted)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("/delete 后 auth 文件应不存在: %v", err)
	}
	remaining, err := listAuthFiles()
	if err != nil || len(remaining) != 0 {
		t.Fatalf("/delete 后 listAuthFiles 期望空，实际 %v err=%v", remaining, err)
	}
	xhxDecodeManagementResult(t, xhxManagementCall(t, http.MethodGet, managementBase+mgmtPathAccounts, nil, nil), &accounts)
	if len(accounts.Items) != 0 || accounts.Selected != "" {
		t.Fatalf("/delete 后 /accounts 期望空列表与空选中，实际 %+v", accounts)
	}
}

// TestImportAccountsFromDocFormats 断言导入支持账号数组与导出文档形态，坏负载逐条报错且缺负载报错。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-14 覆盖导入负载多形态与错误路径断言。
func TestImportAccountsFromDocFormats(t *testing.T) {
	xhxResetManagementState(t)
	xhxResetFailoverForTest(t)
	_ = xhxUseTestCredits(t)
	xhxUseTestAuthDir(t)

	// 1. 账号数组形态导入 2 个账号。
	arrayRaw := []byte(`[{"access_token":"tok-arr-1","user_id":"uid-arr-1"},{"access_token":"tok-arr-2","user_id":"uid-arr-2"}]`)
	results, err := importAccountsFromDoc(arrayRaw)
	if err != nil {
		t.Fatalf("数组形态导入返回错误: %v", err)
	}
	if len(results) != 2 || results[0].Error != "" || results[1].Error != "" {
		t.Fatalf("数组形态导入结果不符合预期: %+v", results)
	}
	files, err := listAuthFiles()
	if err != nil || len(files) != 2 {
		t.Fatalf("数组形态导入后 listAuthFiles 期望长度 2，实际 %d err=%v", len(files), err)
	}

	// 2. 导出文档形态导入 1 个账号。
	docRaw := []byte(`{"version":1,"plugin":"shangtang-provider","count":1,"accounts":[{"name":"shangtang-provider-uid-doc-1.json","auth_index":"uid-doc-1","credential":{"access_token":"tok-doc-1","refresh_token":"tok-doc-refresh","user_id":"uid-doc-1"}}]}`)
	results, err = importAccountsFromDoc(docRaw)
	if err != nil {
		t.Fatalf("导出文档形态导入返回错误: %v", err)
	}
	if len(results) != 1 || results[0].UID != "uid-doc-1" || results[0].Error != "" {
		t.Fatalf("导出文档形态导入结果不符合预期: %+v", results)
	}
	files, err = listAuthFiles()
	if err != nil || len(files) != 3 {
		t.Fatalf("导出文档形态导入后 listAuthFiles 期望长度 3，实际 %d err=%v", len(files), err)
	}

	// 3. 缺 access_token 的条目逐条报错，不中断其余条目。
	results, err = importAccountsFromDoc([]byte(`{}`))
	if err != nil {
		t.Fatalf("坏负载解析返回错误: %v", err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("坏负载期望单条错误结果，实际 %+v", results)
	}

	// 4. 缺负载时 handleImportAuth 返回成功 false 与缺失说明。
	missing := handleImportAuth(pluginapi.ManagementRequest{})
	if ok, _ := missing["success"].(bool); ok {
		t.Fatalf("缺负载期望 success=false，实际 %+v", missing)
	}
	if got, _ := missing["error"].(string); got != importPayloadMissingMessage {
		t.Fatalf("缺负载错误文案期望 %q，实际 %q", importPayloadMissingMessage, got)
	}
}
