package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// xhxWriteKeepaliveAuth 在临时 auth 目录写入一份续期测试账号文件：iss 为 iam 时用 IAM 令牌（无 refresh_token），否则用可刷新令牌。
// [参数] t：测试上下文；dir：auth 目录；uid：账号标识；iam：是否为 IAM 令牌。
// [返回] string：写入的凭据文件路径。
// 最近修改时间：2026-12-21；改动原因：TASK-08 构造 IAM 与非 IAM 两类续期账号。
func xhxWriteKeepaliveAuth(t *testing.T, dir, uid string, iam bool) string {
	t.Helper()
	iss := "https://xiaohuanxiong.com"
	if iam {
		iss = "https://xiaohuanxiong.com/iam"
	}
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": iss,
		"sub": uid,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	doc := map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"access_token":    token,
		"user_id":         uid,
		"device_id":       deriveDeviceID(uid),
		"office_identity": "personal",
		"expires_at":      time.Now().Add(time.Hour).Unix(),
	}
	if !iam {
		doc["refresh_token"] = "rt-" + uid
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化续期测试凭据失败: %v", err)
	}
	path := filepath.Join(dir, authFileNameFor(&storedAuth{UserID: uid}))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("写入续期测试凭据失败: %v", err)
	}
	return path
}

// TestClampKeepaliveIntervalAndDue 断言间隔夹取三值与到期判定两值。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 覆盖 AC-08-2 的 clamp 与 dueForKeepalive 断言。
func TestClampKeepaliveIntervalAndDue(t *testing.T) {
	if got := clampKeepaliveInterval(0); got != 8*time.Hour {
		t.Fatalf("clampKeepaliveInterval(0) 期望 8h，实际 %v", got)
	}
	if got := clampKeepaliveInterval(100 * time.Hour); got != 8*time.Hour {
		t.Fatalf("clampKeepaliveInterval(100h) 期望 8h，实际 %v", got)
	}
	if got := clampKeepaliveInterval(2 * time.Hour); got != 2*time.Hour {
		t.Fatalf("clampKeepaliveInterval(2h) 期望 2h，实际 %v", got)
	}
	now := time.Now()
	if !dueForKeepalive(now.Add(-9*time.Hour), now, 8*time.Hour) {
		t.Fatalf("距上次 9 小时应判到期")
	}
	if dueForKeepalive(now.Add(-7*time.Hour), now, 8*time.Hour) {
		t.Fatalf("距上次 7 小时不应判到期")
	}
}

// TestRunKeepaliveOnceCounts 断言续期对每个启用账号发一次流式探活、只对非 IAM 账号发一次刷新请求。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 覆盖 AC-08-3 的 ping 与 refresh 请求计数断言。
func TestRunKeepaliveOnceCounts(t *testing.T) {
	authDir := xhxUseTestAuthDir(t)
	xhxWriteKeepaliveAuth(t, authDir, "uid-ka-iam", true)
	xhxWriteKeepaliveAuth(t, authDir, "uid-ka-refresh", false)
	xhxWriteKeepaliveAuth(t, authDir, "uid-ka-disabled", false)
	// 停用账号不参与续期：把 disabled 写入文档。
	disabledPath := filepath.Join(authDir, authFileNameFor(&storedAuth{UserID: "uid-ka-disabled"}))
	disabledRaw, err := os.ReadFile(disabledPath)
	if err != nil {
		t.Fatalf("读取停用账号测试文件失败: %v", err)
	}
	var disabledDoc map[string]any
	if err := json.Unmarshal(disabledRaw, &disabledDoc); err != nil {
		t.Fatalf("解析停用账号测试文件失败: %v", err)
	}
	disabledDoc["disabled"] = true
	if err := os.WriteFile(disabledPath, xhxMustJSON(t, disabledDoc), 0o600); err != nil {
		t.Fatalf("写入停用账号测试文件失败: %v", err)
	}
	var pingHits, refreshHits int32
	var mu sync.Mutex
	var refreshPathSeen string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case chatCompletionsPath:
			atomic.AddInt32(&pingHits, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"pong\"}}]}\n\ndata: [DONE]\n\n"))
		case refreshPath:
			atomic.AddInt32(&refreshHits, 1)
			mu.Lock()
			refreshPathSeen = r.URL.Path
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(xhxMustJSON(t, map[string]any{
				"code": 0,
				"data": map[string]any{"access_token": "new-token"},
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() {
		upstreamBaseURL = before
		server.Close()
	})
	results := runKeepaliveOnce(context.Background())
	if pingHits != 2 {
		t.Fatalf("启用账号数 2 期望 ping 请求 2 次，实际 %d（results=%+v）", pingHits, results)
	}
	if refreshHits != 1 {
		t.Fatalf("非 IAM 账号数 1 期望 refresh 请求 1 次，实际 %d（results=%+v）", refreshHits, results)
	}
	if refreshPathSeen != refreshPath {
		t.Fatalf("refresh 路径期望 %s，实际 %s", refreshPath, refreshPathSeen)
	}
	sawSkipped := false
	for _, row := range results {
		if row["status"] == keepaliveRenewSkippedIAM {
			sawSkipped = true
		}
	}
	if !sawSkipped {
		t.Fatalf("IAM 账号应记 renew_skipped_iam，实际结果: %+v", results)
	}
	if len(results) != 2 {
		t.Fatalf("结果数期望 2（停用账号跳过），实际 %d: %+v", len(results), results)
	}
	keepaliveMu.Lock()
	lastRun := keepaliveNow.lastRunAt
	keepaliveMu.Unlock()
	if lastRun.IsZero() {
		t.Fatalf("续期后 lastRunAt 不应为零值")
	}
}

// TestHandleKeepaliveStatusAndRoute 断言 /keepalive/status 经 handleManagement 可达且响应含 interval_hours 与 last_run_at。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 覆盖 AC-08-4 的续期状态字段断言。
func TestHandleKeepaliveStatusAndRoute(t *testing.T) {
	authDir := xhxUseTestAuthDir(t)
	xhxWriteKeepaliveAuth(t, authDir, "uid-ka-status", true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatCompletionsPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"pong\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() {
		upstreamBaseURL = before
		server.Close()
	})
	// 1. 路由表含 /keepalive 与 /keepalive/status 两条条目。
	reg := managementRegistration()
	wantRoutes := map[string]string{
		managementBase + keepalivePath:       http.MethodPost,
		managementBase + keepaliveStatusPath: http.MethodGet,
	}
	for _, route := range reg.Routes {
		if method, ok := wantRoutes[route.Path]; ok && route.Method != method {
			t.Fatalf("路由 %s 方法期望 %s，实际 %s", route.Path, method, route.Method)
		}
	}
	found := 0
	for _, route := range reg.Routes {
		if _, ok := wantRoutes[route.Path]; ok {
			found++
		}
	}
	if found != len(wantRoutes) {
		t.Fatalf("路由表期望包含 %d 条续期路由，实际命中 %d: %+v", len(wantRoutes), found, reg.Routes)
	}
	// 2. 经 handleManagement 触发一次续期后再查询状态。
	runRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodPost,
		"path":   managementBase + keepalivePath,
	})
	runResp, err := handleManagement(runRaw)
	if err != nil {
		t.Fatalf("handleManagement(/keepalive) 返回错误: %v", err)
	}
	var runEnv envelope
	if err := json.Unmarshal(runResp, &runEnv); err != nil || !runEnv.OK {
		t.Fatalf("/keepalive 响应期望 ok=true，实际: %s err=%v", string(runResp), err)
	}
	statusRaw := xhxMustJSON(t, map[string]any{
		"method": http.MethodGet,
		"path":   managementBase + keepaliveStatusPath,
	})
	rawResp, err := handleManagement(statusRaw)
	if err != nil {
		t.Fatalf("handleManagement(/keepalive/status) 返回错误: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("解析 /keepalive/status 响应失败: %v", err)
	}
	if !env.OK {
		t.Fatalf("/keepalive/status 响应期望 ok=true，实际: %+v", env.Error)
	}
	var status map[string]any
	xhxDecodeManagementResult(t, env, &status)
	if status["interval_hours"] == nil {
		t.Fatalf("/keepalive/status 缺少 interval_hours: %s", string(env.Result))
	}
	if got := int(status["interval_hours"].(float64)); got != 8 {
		t.Fatalf("interval_hours 期望 8，实际 %d", got)
	}
	lastRun, _ := status["last_run_at"].(string)
	if strings.TrimSpace(lastRun) == "" {
		t.Fatalf("/keepalive/status 缺少非空 last_run_at: %s", string(env.Result))
	}
}

// TestKeepaliveConfigClamp 断言配置解析对续期间隔执行夹取并写入续期状态。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 覆盖步骤 4 的配置解析夹取断言。
func TestKeepaliveConfigClamp(t *testing.T) {
	before := loadedPluginConfig()
	beforeInterval := keepaliveInterval()
	beforeAuto := keepaliveAutoEnabled()
	t.Cleanup(func() {
		pluginConfigMu.Lock()
		pluginConfigNow = before
		pluginConfigMu.Unlock()
		setKeepaliveConfig(beforeInterval, beforeAuto)
	})
	yamlText := "keepalive_interval_hours: 100\nkeepalive_auto: false\n"
	request, err := json.Marshal(map[string]any{"config_yaml": []byte(yamlText)})
	if err != nil {
		t.Fatalf("构造重载请求失败: %v", err)
	}
	if env := xhxCallEnvelope(t, pluginabi.MethodPluginReconfigure, request); !env.OK {
		t.Fatalf("plugin.reconfigure 期望 ok=true，实际错误: %+v", env.Error)
	}
	if got := keepaliveInterval(); got != 8*time.Hour {
		t.Fatalf("超限配置应夹到 8h，实际 %v", got)
	}
	if keepaliveAutoEnabled() {
		t.Fatalf("keepalive_auto=false 应关闭自动续期")
	}
	if got := loadedPluginConfig().KeepaliveIntervalHours; got != 100 {
		t.Fatalf("配置原值应保留 100，实际 %d", got)
	}
}
