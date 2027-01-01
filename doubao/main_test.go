package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestDoubaoRegistrationIdentity 校验插件注册元信息的身份字段。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，锁定插件 id 与能力声明，防止改名漂移导致宿主加载失败。
func TestDoubaoRegistrationIdentity(t *testing.T) {
	reg := doubaoRegistration()

	if reg.Metadata.Name != "doubao-provider" {
		t.Fatalf("插件名应为 doubao-provider，实际为 %q", reg.Metadata.Name)
	}
	if reg.Metadata.Version == "" {
		t.Fatal("插件版本不能为空")
	}
	if reg.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("schema 版本应为 %d，实际为 %d", pluginabi.SchemaVersion, reg.SchemaVersion)
	}

	caps := reg.Capabilities
	if !caps.ModelProvider || !caps.AuthProvider || !caps.Executor || !caps.ManagementAPI {
		t.Fatalf("核心能力声明缺失：%+v", caps)
	}
	if caps.Scheduler {
		t.Fatal("调度能力应从注册信息移除，账号路由交由宿主调度器")
	}
	if len(caps.ExecutorInputFormats) == 0 || caps.ExecutorInputFormats[0] != "openai" {
		t.Fatalf("执行器输入格式应为 openai，实际为 %v", caps.ExecutorInputFormats)
	}
}

// TestDoubaoRegistrationDeclaresAllConfigFields 校验注册元数据把 Config 的每个键都声明出来。
//
// 为什么必须锁：宿主只把 config_fields 里声明过的键展示给管理端，漏声明的键虽然能被
// configurePlugin 读到、能生效，但用户在面板上看不到也改不了，等于半个隐形配置。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-22 00:20:00；改动原因：新增，防止新增配置项后忘记同步声明。
func TestDoubaoRegistrationDeclaresAllConfigFields(t *testing.T) {
	reg := doubaoRegistration()

	declared := make(map[string]pluginapi.ConfigFieldType, len(reg.Metadata.ConfigFields))
	for _, field := range reg.Metadata.ConfigFields {
		if field.Name == "" {
			t.Fatal("配置字段名不能为空")
		}
		if field.Description == "" {
			t.Fatalf("配置字段 %s 缺少描述", field.Name)
		}
		declared[field.Name] = field.Type
	}

	// 1. Config 结构体的 yaml 键必须全部在声明表里。
	cfgType := reflect.TypeOf(Config{})
	for i := 0; i < cfgType.NumField(); i++ {
		key := cfgType.Field(i).Tag.Get("yaml")
		if key == "" || key == "-" {
			continue
		}
		if _, ok := declared[key]; !ok {
			t.Fatalf("Config 字段 %s（yaml 键 %s）未在注册元数据里声明", cfgType.Field(i).Name, key)
		}
	}

	// 2. 命令行配置项必须全部声明，旧协议配置项不再出现在注册元数据中。
	required := map[string]pluginapi.ConfigFieldType{
		"cli_path":               pluginapi.ConfigFieldTypeString,
		"cli_workdir":            pluginapi.ConfigFieldTypeString,
		"permission_mode":        pluginapi.ConfigFieldTypeEnum,
		"default_effort":         pluginapi.ConfigFieldTypeString,
		"max_processes":          pluginapi.ConfigFieldTypeInteger,
		"warm_processes":         pluginapi.ConfigFieldTypeInteger,
		"idle_timeout_minutes":   pluginapi.ConfigFieldTypeInteger,
		"max_queue":              pluginapi.ConfigFieldTypeInteger,
		"timeout_seconds":        pluginapi.ConfigFieldTypeInteger,
		"stream_timeout_seconds": pluginapi.ConfigFieldTypeInteger,
		"model_cache_seconds":    pluginapi.ConfigFieldTypeInteger,
		"max_output_bytes":       pluginapi.ConfigFieldTypeInteger,
		"cli_transport":          pluginapi.ConfigFieldTypeEnum,
	}
	for name, wantType := range required {
		gotType, ok := declared[name]
		if !ok {
			t.Fatalf("缺少命令行配置字段声明 %s", name)
		}
		if gotType != wantType {
			t.Fatalf("配置字段 %s 类型应为 %q，实际为 %q", name, wantType, gotType)
		}
	}
	for _, legacy := range []string{"video_poll_timeout_seconds", "keepalive_enabled", "work_bot_id", "dialog_endpoint"} {
		if _, ok := declared[legacy]; ok {
			t.Fatalf("旧协议配置字段 %s 不应继续出现在注册元数据中", legacy)
		}
	}
}

// TestDefaultConfigCLIFields 校验命令行配置默认值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:30:00；改动原因：新增，锁定命令行配置默认值。
func TestDefaultConfigCLIFields(t *testing.T) {
	cfg := defaultConfig()
	if cfg.PermissionMode != defaultPermissionMode || cfg.CLITransport != defaultCLITransport {
		t.Fatalf("默认权限模式或传输方式不符：%+v", cfg)
	}
	if cfg.MaxProcesses != defaultMaxProcesses || cfg.WarmProcesses != defaultWarmProcesses {
		t.Fatalf("默认进程配置不符：%+v", cfg)
	}
	if cfg.IdleTimeoutMinutes != defaultIdleTimeoutMinutes || cfg.MaxQueue != defaultMaxQueue || cfg.MaxOutputBytes != defaultMaxOutputBytes {
		t.Fatalf("默认队列或输出上限不符：%+v", cfg)
	}
}

// TestConfigurePluginCLIFields 校验命令行配置解析与非法值回落。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:30:00；改动原因：新增，验证新配置字段覆盖与回落。
func TestConfigurePluginCLIFields(t *testing.T) {
	raw := mustJSON(t, map[string]any{
		"config_yaml": []byte(strings.Join([]string{
			"cli_path: /opt/doubao/doubao",
			"cli_workdir: /tmp/doubao-work",
			"permission_mode: ask_risky",
			"default_effort: high",
			"max_processes: 6",
			"warm_processes: 0",
			"idle_timeout_minutes: 45",
			"max_queue: 0",
			"max_output_bytes: 2048",
			"cli_transport: acp",
		}, "\n")),
	})
	if err := configurePlugin(raw); err != nil {
		t.Fatalf("命令行配置解析失败：%v", err)
	}
	cfg := currentConfig()
	if cfg.CLIPath != "/opt/doubao/doubao" || cfg.CLIWorkdir != "/tmp/doubao-work" {
		t.Fatalf("路径配置未生效：%+v", cfg)
	}
	if cfg.PermissionMode != permissionModeAskRisky || cfg.CLITransport != cliTransportACP || cfg.DefaultEffort != "high" {
		t.Fatalf("字符串配置未生效：%+v", cfg)
	}
	if cfg.MaxProcesses != 6 || cfg.WarmProcesses != 0 || cfg.IdleTimeoutMinutes != 45 || cfg.MaxQueue != 0 || cfg.MaxOutputBytes != 2048 {
		t.Fatalf("数值配置未按显式值生效：%+v", cfg)
	}

	invalid := mustJSON(t, map[string]any{
		"config_yaml": []byte("permission_mode: bad\ncli_transport: bad\n"),
	})
	if err := configurePlugin(invalid); err != nil {
		t.Fatalf("非法枚举值不应导致解析失败：%v", err)
	}
	cfg = currentConfig()
	if cfg.PermissionMode != defaultPermissionMode || cfg.CLITransport != defaultCLITransport {
		t.Fatalf("非法枚举值应回落到默认值：%+v", cfg)
	}
}

// TestConfigurePluginConcurrencyBounds 校验并发配置合法性校验与非法值回落。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，覆盖 max_processes 与 max_queue 非法值回落。
func TestConfigurePluginConcurrencyBounds(t *testing.T) {
	prev := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prev) })

	invalid := mustJSON(t, map[string]any{
		"config_yaml": []byte("max_processes: 0\nmax_queue: -3\n"),
	})
	if err := configurePlugin(invalid); err != nil {
		t.Fatalf("非法并发配置不应导致解析失败：%v", err)
	}
	cfg := currentConfig()
	if cfg.MaxProcesses != defaultMaxProcesses {
		t.Fatalf("max_processes=0 应回落默认值 %d，实际 %d", defaultMaxProcesses, cfg.MaxProcesses)
	}
	if cfg.MaxQueue != defaultMaxQueue {
		t.Fatalf("max_queue 负值应回落默认值 %d，实际 %d", defaultMaxQueue, cfg.MaxQueue)
	}

	valid := mustJSON(t, map[string]any{
		"config_yaml": []byte("max_processes: 2\nmax_queue: 0\n"),
	})
	if err := configurePlugin(valid); err != nil {
		t.Fatalf("合法并发配置不应导致解析失败：%v", err)
	}
	cfg = currentConfig()
	if cfg.MaxProcesses != 2 || cfg.MaxQueue != 0 {
		t.Fatalf("合法并发配置未按显式值生效：%+v", cfg)
	}
}

// TestManagementRegistrationRoutes 校验管理路由注册表的关键路径。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，锁定面板与账号路由，防止路径漂移导致面板 404。
func TestManagementRegistrationRoutes(t *testing.T) {
	reg := managementRegistration()

	var hasAccounts, hasPanel bool
	for _, r := range reg.Routes {
		if r.Path == "/plugins/doubao-provider/accounts" && r.Method == http.MethodGet {
			hasAccounts = true
		}
	}
	for _, res := range reg.Resources {
		if res.Path == "/panel" {
			hasPanel = true
		}
	}
	if !hasAccounts {
		t.Error("缺少 GET /plugins/doubao-provider/accounts 路由")
	}
	if !hasPanel {
		t.Error("缺少 /panel 资源页注册")
	}
}

// TestNormalizeMgmtSubPath 校验三种宿主前缀形态的归一化结果。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，覆盖 management 前缀、resource 前缀与裸路径。
func TestNormalizeMgmtSubPath(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"management 前缀", "/v0/management/plugins/doubao-provider/accounts", "/accounts"},
		{"短前缀", "/plugins/doubao-provider/accounts", "/accounts"},
		{"resource 前缀", "/v0/resource/plugins/doubao-provider/panel", "/panel"},
		{"resource 空前缀", "/v0/resource/plugins/doubao-provider", "/panel"},
		{"带查询串", "/v0/management/plugins/doubao-provider/accounts?x=1", "/accounts"},
	}
	for _, c := range cases {
		got, _ := normalizeMgmtSubPath(c.raw)
		if got != c.want {
			t.Errorf("%s：normalizeMgmtSubPath(%q) = %q，期望 %q", c.name, c.raw, got, c.want)
		}
	}
}

// decodeMgmtBody 解析管理响应信封并 base64 解码内层响应体。
// [参数] t: 测试上下文；raw: handleManagement 返回的信封 JSON。
// [返回] 内层响应体字符串。
// 最近修改时间：2026-10-17；改动原因：新增，pluginapi.ManagementResponse.Body 为 []byte，信封内以 base64 传输。
func decodeMgmtBody(t *testing.T, raw []byte) string {
	t.Helper()
	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			StatusCode int    `json:"StatusCode"`
			Body       []byte `json:"Body"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("解析管理信封失败：%v", err)
	}
	return string(env.Result.Body)
}

// TestHandleManagementPanelRoute 校验面板路由返回 HTML 内容类型。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，确认面板页出口返回 text/html。
func TestHandleManagementPanelRoute(t *testing.T) {
	req := pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/doubao-provider/panel",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("构造请求失败：%v", err)
	}

	out, err := handleManagement(raw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误：%v", err)
	}

	if !strings.Contains(string(out), "text/html") {
		t.Errorf("面板响应应声明 text/html，实际响应：%s", truncateForTest(string(out)))
	}
}

// TestHandleManagementAccountsRoute 校验账号列表路由返回空列表结构。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，骨架期确认账号接口契约形状。
func TestHandleManagementAccountsRoute(t *testing.T) {
	req := pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/doubao-provider/accounts",
	}
	raw, _ := json.Marshal(req)

	out, err := handleManagement(raw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误：%v", err)
	}
	if body := decodeMgmtBody(t, out); !strings.Contains(body, `"accounts"`) {
		t.Errorf("账号响应应含 accounts 字段，实际响应体：%s", truncateForTest(body))
	}
}

// TestHandleManagementUnknownRoute 校验未知路由返回 not_found。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，确认兜底分支不误吞未知路径。
func TestHandleManagementUnknownRoute(t *testing.T) {
	req := pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/doubao-provider/not-exist",
	}
	raw, _ := json.Marshal(req)

	out, err := handleManagement(raw)
	if err != nil {
		t.Fatalf("handleManagement 返回错误：%v", err)
	}
	if body := decodeMgmtBody(t, out); !strings.Contains(body, "not_found") {
		t.Errorf("未知路由应返回 not_found，实际响应体：%s", truncateForTest(body))
	}
}

// TestHandleMethodUnknown 校验未知宿主方法返回 unknown_method。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，确认方法分发表兜底。
func TestHandleMethodUnknown(t *testing.T) {
	out, err := handleMethod("no.such.method", nil)
	if err != nil {
		t.Fatalf("handleMethod 返回错误：%v", err)
	}
	if !strings.Contains(string(out), "unknown_method") {
		t.Errorf("未知方法应返回 unknown_method，实际响应：%s", truncateForTest(string(out)))
	}
}

// TestConfigurePluginDefaults 校验空配置下回退默认值。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，确认配置解析不因空载荷崩溃。
func TestConfigurePluginDefaults(t *testing.T) {
	if err := configurePlugin(nil); err != nil {
		t.Fatalf("空配置解析不应报错：%v", err)
	}
	cfg := currentConfig()
	if cfg.TimeoutSeconds <= 0 || cfg.StreamTimeoutSeconds <= 0 || cfg.ModelCacheSecs <= 0 {
		t.Fatalf("默认配置应全部为正数，实际：%+v", cfg)
	}
}

// TestConfigurePluginIgnoresLegacyWorkKeys 校验旧配置里的 work_* 键被宽松忽略。
//
// 工作模式七项已在 0.1.26 删除，但存量部署的 config.yaml 里仍留着这批键。
// yaml.Unmarshal 默认忽略未知字段，这里锁住该行为：不能因为旧键存在就解析失败，
// 否则升级后所有老部署的插件配置都会读不出来。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-17 01:05:00；改动原因：新增，删除配置项后的向后兼容回归。
func TestConfigurePluginIgnoresLegacyWorkKeys(t *testing.T) {
	legacy := []byte(strings.Join([]string{
		"timeout_seconds: 45",
		"work_bot_id: 7338286299411103781",
		"work_mode_id: \"3\"",
		"work_reasoning_effort: \"4\"",
		"work_memory_profile: 300k_230",
		"work_total_window: \"300000\"",
		"work_enable_sandbox: false",
		"work_workspace: /tmp/doubao",
	}, "\n"))

	if err := configurePlugin(mustJSON(t, map[string]any{"config_yaml": legacy})); err != nil {
		t.Fatalf("旧配置里的 work_* 键不应导致解析失败：%v", err)
	}
	if cfg := currentConfig(); cfg.TimeoutSeconds != 45 {
		t.Errorf("同批配置里的有效项必须照常生效，timeout_seconds 实际 %d", cfg.TimeoutSeconds)
	}
}

// truncateForTest 截断测试输出，避免断言失败时打印超长响应。
// [参数] s: 原始字符串。
// [返回] 截断后的字符串。
// 最近修改时间：2026-10-17；改动原因：新增，测试辅助。
func truncateForTest(s string) string {
	if len(s) <= 200 {
		return s
	}
	return s[:200] + "..."
}

// mustJSON 把值编码为测试 JSON 字节。
// [参数] t: 测试上下文；v: 待编码值。
// [返回] JSON 字节。
// 最近修改时间：2027-01-01 20:35:00；改动原因：从已删除旧测试迁入共享编码辅助。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		t.Fatalf("编码失败：%v", errMarshal)
	}
	return raw
}

// truncateText 截断测试提示文本。
// [参数] s: 原始文本；n: 保留字节数。
// [返回] 截断后的文本。
// 最近修改时间：2027-01-01 20:35:00；改动原因：从已删除旧测试迁入共享截断辅助。
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
