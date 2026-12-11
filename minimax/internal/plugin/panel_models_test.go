package plugin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖面板「测试模型」弹窗的数据源 /models：
// 所有账号（含授权账号）统一返回可选模型；缺少 auth_index 时返回错误。

// TestHandleModelsOffersInferenceForOAuthAccount 校验授权账号也返回可选模型。
func TestHandleModelsOffersInferenceForOAuthAccount(t *testing.T) {
	m, dir := panelFixture(t)
	record := authRecord{
		Type: ProviderID, ID: credentialID("access-token-panel"), Label: "MiniMax Code CN",
		Region: "cn", KeyType: "oauth", AccessToken: "access-token-panel",
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	const name = "MiniMax-OAuth.json"
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}

	got := m.handlePanelModels(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Query:  map[string][]string{"auth_index": {"idx-" + name}},
	})
	if got["ok"] != true || got["inference"] != true {
		t.Fatalf("result = %+v, want ok and inference true", got)
	}
	models, ok := got["models"].([]string)
	if !ok || len(models) == 0 {
		t.Fatalf("models = %v, want non-empty []string for oauth account", got["models"])
	}
	found := false
	for _, model := range models {
		if model == "MiniMax-M3" {
			found = true
		}
	}
	if !found {
		t.Fatalf("models = %v, want built-in MiniMax-M3", models)
	}
}
// TestHandleModelsOffersInferenceForApiKeyAccount 校验 API Key 账号进入可测状态。
func TestHandleModelsOffersInferenceForApiKeyAccount(t *testing.T) {
	m, _ := panelFixture(t)
	got := m.handlePanelModels(pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Query:  map[string][]string{"auth_index": {"idx-MiniMax-API-CN.json"}},
	})
	if got["ok"] != true || got["inference"] != true {
		t.Fatalf("result = %+v, want ok and inference true", got)
	}
	if _, ok := got["models"].([]string); !ok {
		t.Fatalf("models type = %T, want []string", got["models"])
	}
}

// TestHandleModelsRequiresAuthIndex 校验缺少 auth_index 时返回错误而不是空列表。
func TestHandleModelsRequiresAuthIndex(t *testing.T) {
	m, _ := panelFixture(t)
	got := m.handlePanelModels(pluginapi.ManagementRequest{Method: http.MethodGet})
	if got["ok"] != false {
		t.Fatalf("ok = %v, want false", got["ok"])
	}
	if msg, _ := got["error"].(string); msg == "" {
		t.Fatalf("error missing: %+v", got)
	}
}
