package plugin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
