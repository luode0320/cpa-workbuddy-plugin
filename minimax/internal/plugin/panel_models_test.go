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
// 授权账号没有推理能力，必须返回可读说明而不是空列表；API Key 账号应进入可测状态。

// TestHandleModelsExplainsOAuthAccount 校验授权账号返回不可推理说明。
func TestHandleModelsExplainsOAuthAccount(t *testing.T) {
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
	if got["ok"] != true {
		t.Fatalf("ok = %v, want true", got["ok"])
	}
	if got["inference"] != false {
		t.Fatalf("inference = %v, want false", got["inference"])
	}
	models, ok := got["models"].([]string)
	if !ok || len(models) != 0 {
		t.Fatalf("models = %v, want empty []string", got["models"])
	}
	if reason, _ := got["reason"].(string); reason != oauthNoInferenceNote {
		t.Fatalf("reason = %q, want %q", reason, oauthNoInferenceNote)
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
