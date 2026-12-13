// billing_disable_test.go 覆盖执行期余额不足的即时停用。
//
// 全部用例使用内存凭据夹具与注入的宿主账号清单，不连生产、不连上游。
package plugin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
)

// billingFixture 造一个宿主账号清单与物理凭据文件。
//
// entries 是宿主返回的账号条目；上游统一回 402 语义的 base_resp 错误体。
//
// [参数] t：测试上下文；entries：宿主账号条目。
// [返回] 管理器与宿主应答器。
func billingFixture(t *testing.T, entries []pluginapi.HostAuthFileEntry) (*Manager, *fakeCaller) {
	t.Helper()
	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: entries}), nil
		case pluginabi.MethodHostHTTPDo:
			return hostOK(pluginapi.HTTPResponse{
				StatusCode: http.StatusOK,
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
				Body:       []byte(`{"base_resp":{"status_code":1008,"status_msg":"insufficient balance"}}`),
			}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	return m, f
}

// writeBillingAuth 写一个物理凭据文件，返回其绝对路径。
//
// [参数] t：测试上下文；dir：目录；name：文件名；body：凭据内容。
// [返回] 文件绝对路径。
func writeBillingAuth(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write auth: %v", err)
	}
	return path
}

// TestDisableAccountOnBillingExhaustedMarksOAuth 验证 402/1008 会让本次使用的
// 登录授权账号被立即写盘停用，并带上低积分归属标记。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableAccountOnBillingExhaustedMarksOAuth(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-a.json", `{"type":"minimax-oauth","id":"minimax-oauth-a","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref","priority":30,"custom_field":"keep"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-a", AuthIndex: "idx-a", Name: "minimax-oauth-a.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})

	if !m.disableAccountOnBillingExhausted("minimax-oauth-a", &errclass.Error{Class: errclass.ClassBilling}) {
		t.Fatal("oauth account must be disabled on billing exhaustion")
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true {
		t.Fatalf("disabled = %v, want true", doc["disabled"])
	}
	if doc[creditDisableKey] != true {
		t.Fatalf("%s = %v, want true", creditDisableKey, doc[creditDisableKey])
	}
	if _, ok := doc[creditDisableAtKey]; !ok {
		t.Fatalf("%s missing", creditDisableAtKey)
	}
	// 2. 未建模字段必须原样保留，不能因为整文件重写被擦掉。
	if doc["priority"] != float64(30) {
		t.Fatalf("priority = %v, want 30", doc["priority"])
	}
	if doc["custom_field"] != "keep" {
		t.Fatalf("custom_field = %v, want keep", doc["custom_field"])
	}
	if doc["refresh_token"] != "ref" {
		t.Fatalf("refresh_token lost")
	}
}

// TestDisableAccountOnBillingExhaustedSkipsAPIKey 验证 API Key 账号的 402
// 不写低积分归属标记：它按量付费、没有签到通道，误标会让它失去恢复路径。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableAccountOnBillingExhaustedSkipsAPIKey(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-api-b.json", `{"type":"minimax-oauth","id":"minimax-api-b","api_key":"sk-x","key_type":"api","region":"cn"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-api-b", AuthIndex: "idx-b", Name: "minimax-api-b.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})

	if m.disableAccountOnBillingExhausted("minimax-api-b", &errclass.Error{Class: errclass.ClassBilling}) {
		t.Fatal("api key account must not be disabled on billing exhaustion")
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] == true {
		t.Fatal("api key account must stay enabled")
	}
	if _, ok := doc[creditDisableKey]; ok {
		t.Fatalf("%s must not be written for api key account", creditDisableKey)
	}
}

// TestDisableAccountOnBillingExhaustedUnknownAuthID 验证定位不到账号时不写任何盘。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableAccountOnBillingExhaustedUnknownAuthID(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-c.json", `{"type":"minimax-oauth","id":"minimax-oauth-c","key_type":"oauth","access_token":"tok"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-c", AuthIndex: "idx-c", Name: "minimax-oauth-c.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})

	if m.disableAccountOnBillingExhausted("minimax-oauth-unknown", &errclass.Error{Class: errclass.ClassBilling}) {
		t.Fatal("unknown auth id must not be disabled")
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] == true {
		t.Fatal("account must stay enabled")
	}
}

// TestDisableAccountOnBillingExhaustedSkipsAlreadyDisabled 验证已被停用的账号
// 不被重复写盘：其它机制的停用不归本机制接管。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableAccountOnBillingExhaustedSkipsAlreadyDisabled(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-d.json", `{"type":"minimax-oauth","id":"minimax-oauth-d","key_type":"oauth","access_token":"tok","disabled":true}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-d", AuthIndex: "idx-d", Name: "minimax-oauth-d.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})

	if m.disableAccountOnBillingExhausted("minimax-oauth-d", &errclass.Error{Class: errclass.ClassBilling}) {
		t.Fatal("already disabled account must not be rewritten")
	}
	doc := readCreditAuthMap(t, path)
	if _, ok := doc[creditDisableKey]; ok {
		t.Fatalf("%s must not be written for manually disabled account", creditDisableKey)
	}
}

// TestIsBillingExhaustedClass 验证只有账单类错误才触发即时停用。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestIsBillingExhaustedClass(t *testing.T) {
	if isBillingExhausted(nil) {
		t.Fatal("nil must not trigger billing disable")
	}
	if !isBillingExhausted(&errclass.Error{Class: errclass.ClassBilling}) {
		t.Fatal("billing class must trigger billing disable")
	}
	for _, class := range []errclass.Class{errclass.ClassAuth, errclass.ClassQuota, errclass.ClassRateLimit, errclass.ClassUpstream, errclass.ClassNetwork} {
		if isBillingExhausted(&errclass.Error{Class: class}) {
			t.Fatalf("class %s must not trigger billing disable", class)
		}
	}
}

// TestExecuteOAuthBillingExhaustionDisablesAccount 验证执行期收到 1008 时，
// executor 会立即停用本次使用的授权账号（端到端走真实执行路径）。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestExecuteOAuthBillingExhaustionDisablesAccount(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-e.json", `{"type":"minimax-oauth","id":"minimax-oauth-e","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-e", AuthIndex: "idx-e", Name: "minimax-oauth-e.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})
	// 注册插件，让模型目录可用；否则请求在解析阶段就返回「模型不可路由」。
	if env := decodeEnv(t, mustHandle(t, m, "plugin.register", lifecycleRequestBody("api-keys: []"))); !env.OK {
		t.Fatalf("register: %+v", env.Error)
	}
	storage, _ := json.Marshal(authRecord{
		Type: ProviderID, ID: "minimax-oauth-e", KeyType: "oauth",
		Region: "cn", AccessToken: "tok", RefreshToken: "ref", ExpiresAt: "2099-01-01T00:00:00Z",
	})

	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute,
		billingExecReq(billingExecParams{
			AuthID: "minimax-oauth-e", Model: "minimax/MiniMax-M3.1-Flash", Format: "claude",
			Body: claudeRequestBody, Stream: false, Storage: storage,
		})))
	if env.OK {
		t.Fatal("1008 response must not be a successful envelope")
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true {
		t.Fatalf("account must be disabled after billing exhaustion, got %v", doc["disabled"])
	}
	if doc[creditDisableKey] != true {
		t.Fatalf("%s = %v, want true", creditDisableKey, doc[creditDisableKey])
	}
}

// billingExecParams 是构造执行请求所需的参数集合。
//
// 同源参数达到 6 个，按 STYLE-04 收敛为结构体，避免平铺成参数列表。
type billingExecParams struct {
	// AuthID 是本次执行使用的凭据 ID，必须与宿主账号清单条目一致。
	AuthID string
	// Model 是请求的模型 ID。
	Model string
	// Format 是源协议标识。
	Format string
	// Body 是请求体原文。
	Body string
	// Stream 表示是否为流式执行。
	Stream bool
	// Storage 是凭据原文。
	Storage []byte
}

// billingExecReq 构造一个带指定 AuthID 的授权账号执行请求。
//
// 复用 oauthExecReq 的形状，但 AuthID 必须与宿主账号条目一致：
// 即时停用靠 entry.ID == req.AuthID 定位账号。
//
// [参数] params：执行请求的参数集合。
// [返回] 执行请求字节。
func billingExecReq(params billingExecParams) []byte {
	req := executorRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		AuthProvider: ProviderID, AuthID: params.AuthID,
		AuthAttributes: map[string]string{"region": "cn", "key_type": "oauth"},
		Model:          params.Model, SourceFormat: params.Format, Payload: []byte(params.Body), Stream: params.Stream, StorageJSON: params.Storage,
	}, StreamID: "down-billing"}
	return mustJSON(req)
}

// TestDisableAccountOnNonBillingErrorKeepsAccount 验证非账单类失败（401/500 等）
// 不会停用账号：余额与账号健康无关，误停会让健康账号永久退出路由。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestDisableAccountOnNonBillingErrorKeepsAccount(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-f.json", `{"type":"minimax-oauth","id":"minimax-oauth-f","key_type":"oauth","access_token":"tok"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-f", AuthIndex: "idx-f", Name: "minimax-oauth-f.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}
	m, _ := billingFixture(t, []pluginapi.HostAuthFileEntry{entry})

	for _, class := range []errclass.Class{errclass.ClassAuth, errclass.ClassUpstream, errclass.ClassNetwork, errclass.ClassQuota, errclass.ClassRateLimit} {
		if m.disableAccountOnBillingExhausted("minimax-oauth-f", &errclass.Error{Class: class}) {
			t.Fatalf("class %s must not disable the account", class)
		}
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] == true {
		t.Fatal("account must stay enabled on non-billing failures")
	}
}

// TestExecuteStreamOAuthBillingExhaustionDisablesAccount 验证流式执行在开流阶段
// 收到 402 时同样立即停用本次账号（流式与非流式是两条独立路径，必须都覆盖）。
//
// [参数] t：测试上下文。
// [返回] 无。
func TestExecuteStreamOAuthBillingExhaustionDisablesAccount(t *testing.T) {
	dir := t.TempDir()
	path := writeBillingAuth(t, dir, "minimax-oauth-g.json", `{"type":"minimax-oauth","id":"minimax-oauth-g","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref"}`)
	entry := pluginapi.HostAuthFileEntry{
		ID: "minimax-oauth-g", AuthIndex: "idx-g", Name: "minimax-oauth-g.json",
		Path: path, Provider: ProviderID, Type: ProviderID,
	}

	f := &fakeCaller{}
	f.responder = func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: []pluginapi.HostAuthFileEntry{entry}}), nil
		case pluginabi.MethodHostHTTPDoStream:
			return hostOK(hostStreamStartResp{StatusCode: http.StatusPaymentRequired, StreamID: "up-billing"}), nil
		case pluginabi.MethodHostHTTPStreamRead:
			return hostOK(hostStreamReadResp{Payload: []byte(`{"base_resp":{"status_code":1008,"status_msg":"insufficient balance"}}`), Done: true}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	if env := decodeEnv(t, mustHandle(t, m, "plugin.register", lifecycleRequestBody("api-keys: []"))); !env.OK {
		t.Fatalf("register: %+v", env.Error)
	}
	storage, _ := json.Marshal(authRecord{
		Type: ProviderID, ID: "minimax-oauth-g", KeyType: "oauth",
		Region: "cn", AccessToken: "tok", RefreshToken: "ref", ExpiresAt: "2099-01-01T00:00:00Z",
	})

	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecuteStream,
		billingExecReq(billingExecParams{
			AuthID: "minimax-oauth-g", Model: "minimax/MiniMax-M3.1-Flash", Format: "openai",
			Body: ccRequestBody, Stream: true, Storage: storage,
		})))
	if env.OK {
		t.Fatal("402 stream open must not be a successful envelope")
	}
	doc := readCreditAuthMap(t, path)
	if doc["disabled"] != true {
		t.Fatalf("account must be disabled after stream billing exhaustion, got %v", doc["disabled"])
	}
	if doc[creditDisableKey] != true {
		t.Fatalf("%s = %v, want true", creditDisableKey, doc[creditDisableKey])
	}
}
