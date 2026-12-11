package plugin

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestModelForAuthPublishesBuiltinsKeyless 校验 keyless 空闲状态下宿主带 AuthID 请求
// model.for_auth 仍能拿到内置可路由模型，这是授权账号原生模型弹窗的数据源。
func TestModelForAuthPublishesBuiltinsKeyless(t *testing.T) {
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	raw, _ := m.HandleCall(pluginabi.MethodPluginRegister, lifecycleRequestBody(""))
	if !decodeEnv(t, raw).OK {
		t.Fatalf("register failed: %s", raw)
	}
	defer m.HandleCall(pluginabi.MethodPluginShutdown, nil)

	forAuth, _ := m.HandleCall(pluginabi.MethodModelForAuth, mustJSON(pluginapi.AuthModelRequest{
		AuthProvider: ProviderID,
		AuthID:       "minimax-oauth-test",
	}))
	var resp pluginapi.ModelResponse
	decodeResult(t, forAuth, &resp)
	if resp.Provider != ProviderID {
		t.Fatalf("provider = %q, want %q", resp.Provider, ProviderID)
	}
	if len(resp.Models) == 0 {
		t.Fatal("model.for_auth returned no models for oauth auth")
	}
	found := false
	for _, model := range resp.Models {
		if strings.HasSuffix(model.ID, "MiniMax-M3") {
			found = true
		}
	}
	if !found {
		t.Fatalf("models = %+v, want built-in MiniMax-M3", resp.Models)
	}
}

// TestModelStaticKeylessStaysEmpty 校验 keyless 空闲状态下 model.static 仍返回空，
// 保持既有 keyless idle 语义不被 for_auth 改动破坏。
func TestModelStaticKeylessStaysEmpty(t *testing.T) {
	m, _ := newTestManager(func(method string, payload []byte) ([]byte, error) {
		return hostOK(map[string]any{}), nil
	})
	raw, _ := m.HandleCall(pluginabi.MethodPluginRegister, lifecycleRequestBody(""))
	if !decodeEnv(t, raw).OK {
		t.Fatalf("register failed: %s", raw)
	}
	defer m.HandleCall(pluginabi.MethodPluginShutdown, nil)

	static, _ := m.HandleCall(pluginabi.MethodModelStatic, nil)
	var resp pluginapi.ModelResponse
	decodeResult(t, static, &resp)
	if len(resp.Models) != 0 {
		t.Fatalf("model.static = %+v, want empty for keyless idle", resp.Models)
	}
}
