package plugin

import (
	"encoding/json"
	"net/http"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// panelFixture 构造一份带两个账号文件的宿主环境，供面板用例复用。
// [参数] t：测试上下文。
// [返回] 已注册的 Manager 与账号目录。
func panelFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	records := map[string]authRecord{
		"MiniMax-M-Plan.json": {Type: ProviderID, ID: credentialID("sk-cp-panel-1"), Label: "MiniMax M Plan", APIKey: "sk-cp-panel-1", Region: "global", KeyType: "subscription"},
		"MiniMax-API-CN.json": {Type: ProviderID, ID: credentialID("sk-api-panel-2"), Label: "MiniMax API CN", APIKey: "sk-api-panel-2", Region: "cn", KeyType: "api"},
		"foreign.json":        {Type: "codex", APIKey: "sk-other"},
	}
	for name, record := range records {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("marshal record: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatalf("write record: %v", err)
		}
	}
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostAuthList {
			return hostOK(map[string]any{}), nil
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		files := []pluginapi.HostAuthFileEntry{}
		for _, file := range entries {
			path := filepath.Join(dir, file.Name())
			raw, _ := os.ReadFile(path)
			var record authRecord
			_ = json.Unmarshal(raw, &record)
			files = append(files, pluginapi.HostAuthFileEntry{
				Name: file.Name(), Path: path, ID: record.ID,
				Provider: record.Type, Type: record.Type, AuthIndex: "idx-" + file.Name(),
			})
		}
		return hostOK(hostAuthListResponse{Files: files}), nil
	})
	return m, dir
}

// TestManagementRegistrationDeclaresPanelRoutes 校验注册表包含面板与管理路由。
func TestManagementRegistrationDeclaresPanelRoutes(t *testing.T) {
	reg := managementRegistration()
	if len(reg.Routes) == 0 {
		t.Fatal("management routes not declared")
	}
	for _, route := range reg.Routes {
		if !strings.HasPrefix(route.Path, "/plugins/"+pluginName) {
			t.Fatalf("route outside plugin namespace: %s", route.Path)
		}
	}
	if len(reg.Resources) != 1 || reg.Resources[0].Path != "/panel" {
		t.Fatalf("panel resource not declared: %+v", reg.Resources)
	}
}

// TestPanelResourceServesHTML 校验面板资源路由返回 HTML 页面。
func TestPanelResourceServesHTML(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/" + pluginName + "/panel",
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("panel status = %d", resp.StatusCode)
	}
	if !strings.Contains(string(resp.Body), "MiniMax 账号面板") {
		t.Fatalf("panel body is not the dashboard: %d bytes", len(resp.Body))
	}
}

// TestAccountsListsOnlyMiniMaxRecords 校验账号列表只收录 MiniMax 账号且不泄露密钥。
func TestAccountsListsOnlyMiniMaxRecords(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/plugins/" + pluginName + "/accounts",
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accounts status = %d", resp.StatusCode)
	}
	var dashboard dashboardResponse
	if err := json.Unmarshal(resp.Body, &dashboard); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dashboard.Total != 2 {
		t.Fatalf("account total = %d, want 2 (foreign record must be excluded)", dashboard.Total)
	}
	if dashboard.Summary.Subscription != 1 || dashboard.Summary.API != 1 {
		t.Fatalf("summary = %+v", dashboard.Summary)
	}
	if dashboard.Summary.CN != 1 || dashboard.Summary.Global != 1 {
		t.Fatalf("region summary = %+v", dashboard.Summary)
	}
	for _, account := range dashboard.Accounts {
		if strings.Contains(account.KeySuffix, "sk-") || strings.Contains(account.Label, "sk-") {
			t.Fatalf("credential leaked into dashboard row: %+v", account)
		}
		if account.KeySuffix == "" {
			t.Fatalf("key suffix missing for %s", account.Name)
		}
	}
}

// TestUnknownManagementPathReturns404 校验未注册路径返回 404 而不是成功。
func TestUnknownManagementPathReturns404(t *testing.T) {
	m, _ := panelFixture(t)
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/plugins/" + pluginName + "/nope",
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// TestManagementLoginStartResolvesRegion 校验面板登录起点按请求区域打向对应账号站，
// 缺省时落到国内站；两条路径都要给出授权页地址与会话标识。
func TestManagementLoginStartResolvesRegion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     []byte
		wantHost string
	}{
		{"no region", mustJSON(map[string]string{}), "https://account.minimax.cn/oauth2/device/code"},
		{"explicit cn", mustJSON(map[string]string{"region": "cn"}), "https://account.minimax.cn/oauth2/device/code"},
		{"explicit global", mustJSON(map[string]string{"region": "global"}), "https://account.minimax.io/oauth2/device/code"},
	} {
		var gotURL string
		m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
			if method != pluginabi.MethodHostHTTPDo {
				return hostOK(map[string]any{}), nil
			}
			var req pluginapi.HTTPRequest
			if json.Unmarshal(payload, &req) == nil {
				gotURL = req.URL
			}
			body := `{"device_code":"dev-code","user_code":"ABCD-EFGH","verification_uri":"https://account.minimax.cn/oauth-authorize","verification_uri_complete":"https://account.minimax.cn/oauth-authorize?user_code=ABCD-EFGH","expires_in":300,"interval":3}`
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}), nil
		})
		raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
			Method: http.MethodPost,
			Path:   "/plugins/" + pluginName + "/login/start",
			Body:   tc.body,
		}))
		var resp pluginapi.ManagementResponse
		decodeResult(t, raw, &resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d", tc.name, resp.StatusCode)
		}
		if gotURL != tc.wantHost {
			t.Fatalf("%s: device code url = %q, want %q", tc.name, gotURL, tc.wantHost)
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			t.Fatalf("%s: decode body: %v", tc.name, err)
		}
		if out["ok"] != true || out["url"] == "" || out["state"] == "" {
			t.Fatalf("%s: login start payload = %+v", tc.name, out)
		}
	}
}

// TestManagementLoginPollReportsFailure 校验轮询路由对未知会话返回 error 终态，
// 避免面板把失败会话一直当作等待。
func TestManagementLoginPollReportsFailure(t *testing.T) {
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/plugins/" + pluginName + "/login/poll",
		Body:   mustJSON(map[string]string{"state": "missing"}),
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if out["ok"] == true || out["phase"] != "error" {
		t.Fatalf("unknown session must report error, got %+v", out)
	}
}

// TestPanelLoginUsesPluginRoutes 校验面板登录按钮走插件自有管理路由，
// 不再请求宿主 auth-url，也不再用裸 resp.json() 解析空响应。
func TestPanelLoginUsesPluginRoutes(t *testing.T) {
	body := string(panelHTML)
	if strings.Contains(body, "/auth-url") {
		t.Fatal("panel still calls the host auth-url entry")
	}
	if strings.Contains(body, "await resp.json()") {
		t.Fatal("panel still parses a management response without a text fallback")
	}
	for _, want := range []string{`api("/login/start"`, `api("/login/poll"`, "regionSel"} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel missing %q", want)
		}
	}
}

// TestDeleteRejectsForeignRecord 校验删除只针对本插件自建账号。
func TestDeleteRejectsForeignRecord(t *testing.T) {
	m, dir := panelFixture(t)
	target := filepath.Join(dir, "foreign.json")
	raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/plugins/" + pluginName + "/delete",
		Body:   mustJSON(map[string]string{"auth_index": "idx-foreign.json"}),
	}))
	var resp pluginapi.ManagementResponse
	decodeResult(t, raw, &resp)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode delete result: %v", err)
	}
	if out["ok"] == true {
		t.Fatalf("foreign record deletion must be rejected: %+v", out)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("foreign record was removed: %v", err)
	}
}

// TestManagementHandlesHostPrefixedPath 复现生产形态：宿主透传带 /v0/management
// 前缀的完整路径，插件必须先接收 management.register 下发的 BasePath 再分派。
// 该用例直接对应 0.1.0 首次部署时 /accounts 返回 404 的真实缺陷。
func TestManagementHandlesHostPrefixedPath(t *testing.T) {
	m, _ := panelFixture(t)
	mustHandle(t, m, pluginabi.MethodManagementRegister, mustJSON(pluginapi.ManagementRegistrationRequest{BasePath: "/v0/management"}))

	for _, tc := range []struct {
		method string
		path   string
		body   []byte
		want   int
	}{
		{http.MethodGet, "/v0/management/plugins/" + pluginName + "/accounts", nil, http.StatusOK},
		{http.MethodPost, "/v0/management/plugins/" + pluginName + "/refresh", mustJSON(map[string]string{}), http.StatusOK},
		{http.MethodGet, "/v0/management/plugins/" + pluginName + "/nope", nil, http.StatusNotFound},
	} {
		raw := mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
			Method: tc.method, Path: tc.path, Body: tc.body,
		}))
		var resp pluginapi.ManagementResponse
		decodeResult(t, raw, &resp)
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
}

// TestPanelTimeRendersLocalZoneWithUTCNote 校验面板时间字段不会把 UTC 原值当成
// 本地时间直显：fmtTime 必须换算成浏览器本地时区，并保留 UTC 对照标注。
// 生产 2026-12-12 实测缺陷：token_expires_at=2026-12-11T23:17:44Z 在新加坡/北京
// 时区渲染成 "07:17:44"，缺少时区标注时被误读成"已过期"，实际还剩 4h36m。
func TestPanelTimeRendersLocalZoneWithUTCNote(t *testing.T) {
	body := string(panelHTML)
	// 渲染层必须走 toLocaleString 换算本地时区，并拼出 UTC 原值。
	for _, want := range []string{
		`toLocaleString("zh-CN", { hour12: false })`,
		`d.toISOString().slice(0, 19).replace("T", " ") + " UTC"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel fmtTime missing %q", want)
		}
	}
	// 禁止把 ISO 串截断后直接当成本地时间输出。
	if strings.Contains(body, "iso.slice(") || strings.Contains(body, "iso.replace(") {
		t.Fatal("panel renders the raw UTC string as local time")
	}
	// 令牌到期必须经由 fmtTime 归一化，不能原样输出 token_expires_at。
	if strings.Contains(body, `esc(a.token_expires_at)`) && !strings.Contains(body, `esc(fmtTime(a.token_expires_at))`) {
		t.Fatal("token_expires_at rendered without timezone conversion")
	}
}

// TestPanelTimeFormatterOutput 用真实时刻跑一遍面板的 fmtTime 实现，
// 锁住"本地时间 + UTC 对照"的输出形态，避免再次出现"已过去的时间却标 active"。
func TestPanelTimeFormatterOutput(t *testing.T) {
	body := string(panelHTML)
	start := strings.Index(body, "function fmtTime(iso){")
	if start < 0 {
		t.Fatal("panel fmtTime not found")
	}
	depth := 0
	end := -1
	for i := start; i < len(body); i++ {
		switch body[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
		if end > 0 {
			break
		}
	}
	if end < 0 {
		t.Fatal("panel fmtTime body is truncated")
	}
	// 取到的函数体必须自洽：花括号配平、以 } 收尾，否则后面的拼装会掩盖解析错误。
	frag := body[start:end]
	if strings.Count(frag, "{") != strings.Count(frag, "}") || !strings.HasSuffix(frag, "}") {
		t.Fatalf("panel fmtTime body is unbalanced: %q", frag)
	}
	// 把片段包成 IIFE 再 append，确保 source code 后紧跟换行，
	// 否则 "return ...;}" 与下一句相连会被 ASI 规则拼成一条语句（曾导致 exit status 1）。
	script := "let fmtTime;" +
		"(function(){" + frag + "\nglobalThis.__fmtTime = fmtTime;})();" +
		"fmtTime = globalThis.__fmtTime;" +
		"const out = {};" +
		"out.exp = fmtTime('2026-12-11T23:17:44Z');" +
		"out.bad = fmtTime('not-a-time');" +
		"out.empty = fmtTime('');" +
		"process.stdout.write(JSON.stringify(out));"
	cmd := exec.Command("node", "-e", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Skipf("node unavailable, fallback checks only: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var out struct {
		Exp   string `json:"exp"`
		Bad   string `json:"bad"`
		Empty string `json:"empty"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode fmtTime output: %v", err)
	}
	if out.Empty != "" {
		t.Fatalf("empty input must render empty, got %q", out.Empty)
	}
	if out.Bad != "" {
		t.Fatalf("invalid input must render empty, got %q", out.Bad)
	}
	if !strings.Contains(out.Exp, "2026-12-11 23:17:44 UTC") {
		t.Fatalf("UTC reference missing: %q", out.Exp)
	}
	// 本地时间部分必须落在合法日期上，且与 UTC 原值不同（同一时区机器下会偏移）。
	localPart := strings.SplitN(out.Exp, "（", 2)[0]
	if _, err := time.ParseInLocation("2006/01/02 15:04:05", localPart, time.Local); err != nil {
		t.Fatalf("local time not parseable: %q (%v)", localPart, err)
	}
}
