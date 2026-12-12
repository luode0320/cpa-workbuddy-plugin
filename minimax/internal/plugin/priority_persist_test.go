package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// TestAuthRecordPreservesPriorityAndDisabled 验证凭据结构体必须建模 priority 与 disabled。
//
// 回归背景（2026-12-12）：authRecord 未建模这两个字段，而导入、续期、迁移等所有
// 「整文件重写」路径都以它为序列化载体，导致用户在面板设的优先级在下一次导出
// 再导入或令牌续期后被静默擦除，面板随即显示回类型默认值 0。
func TestAuthRecordPreservesPriorityAndDisabled(t *testing.T) {
	raw := []byte(`{"type":"minimax-oauth","id":"x","key_type":"oauth","region":"cn","access_token":"t","priority":30,"disabled":true}`)
	var record authRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	value, set := priorityOf(record)
	if !set || value != 30 {
		t.Fatalf("priority = %d (set=%t), want 30", value, set)
	}
	if !bool(record.Disabled) {
		t.Fatal("disabled = false, want true")
	}
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("unmarshal round-trip: %v", err)
	}
	if got, ok := back["priority"]; !ok || got != float64(30) {
		t.Fatalf("round-trip priority = %v (present=%t), want 30", got, ok)
	}
	if got, ok := back["disabled"]; !ok || got != true {
		t.Fatalf("round-trip disabled = %v (present=%t), want true", got, ok)
	}
}

// TestResolvePanelPriorityPrefersRecordValue 验证面板展示与宿主路由口径一致：
// 凭据文件里的 priority 优先于 api-keys 配置值。
func TestResolvePanelPriorityPrefersRecordValue(t *testing.T) {
	priority := priorityValue{Raw: json.RawMessage("30"), Value: 30, Set: true}
	record := authRecord{APIKey: "sk-cp-x", Priority: &priority}
	cfg := config.Config{APIKeys: []config.APIKey{{Value: "sk-cp-x", Type: config.KeyTypeSubscription, Priority: 7}}}
	if got := resolvePanelPriority(cfg, record, config.KeyTypeSubscription); got != 30 {
		t.Fatalf("resolvePanelPriority = %d, want file priority 30", got)
	}
}

// TestResolvePanelPriorityFallsBackWhenUnset 验证未设定优先级时按配置值、再按类型默认。
func TestResolvePanelPriorityFallsBackWhenUnset(t *testing.T) {
	cfg := config.Config{APIKeys: []config.APIKey{{Value: "sk-cp-x", Type: config.KeyTypeSubscription, Priority: 7}}}
	if got := resolvePanelPriority(cfg, authRecord{APIKey: "sk-cp-x"}, config.KeyTypeSubscription); got != 7 {
		t.Fatalf("configured fallback = %d, want 7", got)
	}
	if got := resolvePanelPriority(config.Config{}, authRecord{}, config.KeyTypeOAuth); got != config.DefaultPriority[config.KeyTypeOAuth] {
		t.Fatalf("default fallback = %d, want %d", got, config.DefaultPriority[config.KeyTypeOAuth])
	}
}

// TestHandlePriorityKeepsUnmodeledFields 验证调整优先级不会顺带擦掉文件里的其它字段。
func TestHandlePriorityKeepsUnmodeledFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "minimax-oauth-x.json")
	raw := []byte(`{"type":"minimax-oauth","id":"minimax-oauth-x","key_type":"oauth","region":"cn","access_token":"tok","refresh_token":"ref","expires_at":"2026-12-12T23:08:21Z","refreshed_at":"2026-12-12T11:08:21Z","custom_field":"keep","disabled":false}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	record["priority"] = 42
	updated, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		t.Fatalf("write updated: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(updated, &back); err != nil {
		t.Fatalf("unmarshal updated: %v", err)
	}
	for _, key := range []string{"access_token", "refresh_token", "expires_at", "refreshed_at", "custom_field"} {
		if _, ok := back[key]; !ok {
			t.Fatalf("%q dropped by priority update", key)
		}
	}
	if back["priority"] != float64(42) {
		t.Fatalf("priority = %v, want 42", back["priority"])
	}
}

// TestAuthRecordAcceptsHostPriorityShapes 验证凭据结构体能容忍宿主接受的多种
// priority 形态，且解析口径与宿主 ApplyAuthPriorityMetadata 完全一致。
//
// 回归背景（2026-12-12）：priority 建模成裸 *int 时，"priority":"30" 这类
// 数字字符串会让整份凭据 Unmarshal 失败，ParseAuth 随即返回 invalid JSON，
// 账号在宿主侧直接消失——比优先级本身更严重。宿主
// sdk/cliproxy/auth/priority.go 的 ApplyAuthPriorityMetadata 显式接受字符串形态，
// 因此这类文件是合法的，必须能解析。
//
// 口径要点：数字按 int(float64) 截断（30.5 得 30），字符串按 strconv.Atoi 解析
// （"30.5" 无法 Atoi 故无效），其余形态宿主一律忽略。
func TestAuthRecordAcceptsHostPriorityShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
		set  bool
	}{
		{name: "number", raw: `{"id":"a","type":"minimax-oauth","priority":30}`, want: 30, set: true},
		{name: "numeric string", raw: `{"id":"a","type":"minimax-oauth","priority":"30"}`, want: 30, set: true},
		{name: "padded string", raw: `{"id":"a","type":"minimax-oauth","priority":" 30 "}`, want: 30, set: true},
		{name: "float truncates", raw: `{"id":"a","type":"minimax-oauth","priority":30.5}`, want: 30, set: true},
		{name: "exponent number", raw: `{"id":"a","type":"minimax-oauth","priority":3e1}`, want: 30, set: true},
		{name: "null", raw: `{"id":"a","type":"minimax-oauth","priority":null}`},
		{name: "absent", raw: `{"id":"a","type":"minimax-oauth"}`},
		{name: "malformed string", raw: `{"id":"a","type":"minimax-oauth","priority":"abc"}`},
		{name: "float string", raw: `{"id":"a","type":"minimax-oauth","priority":"30.5"}`},
		{name: "empty string", raw: `{"id":"a","type":"minimax-oauth","priority":""}`},
		{name: "bool", raw: `{"id":"a","type":"minimax-oauth","priority":true}`},
		{name: "array", raw: `{"id":"a","type":"minimax-oauth","priority":[1]}`},
		{name: "object", raw: `{"id":"a","type":"minimax-oauth","priority":{"v":1}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var record authRecord
			if err := json.Unmarshal([]byte(tc.raw), &record); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.name, err)
			}
			value, set := priorityOf(record)
			if set != tc.set {
				t.Fatalf("priority set = %t, want %t (value=%d)", set, tc.set, value)
			}
			if set && value != tc.want {
				t.Fatalf("priority = %d, want %d", value, tc.want)
			}
		})
	}
}

// TestAuthRecordPreservesPriorityShapeOnWrite 验证整文件重写时保留用户手写的
// priority 形态：字符串仍是字符串，数字仍是数字，不被静默改写。
func TestAuthRecordPreservesPriorityShapeOnWrite(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "string stays string", raw: `{"id":"a","type":"minimax-oauth","priority":"30"}`, want: `"30"`},
		{name: "number stays number", raw: `{"id":"a","type":"minimax-oauth","priority":30}`, want: `30`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var record authRecord
			if err := json.Unmarshal([]byte(tc.raw), &record); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.name, err)
			}
			out, err := json.Marshal(record)
			if err != nil {
				t.Fatalf("marshal %s: %v", tc.name, err)
			}
			var back map[string]json.RawMessage
			if err := json.Unmarshal(out, &back); err != nil {
				t.Fatalf("unmarshal round-trip: %v", err)
			}
			got := string(bytes.TrimSpace(back["priority"]))
			if got != tc.want {
				t.Fatalf("priority shape = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestAuthRecordAcceptsHostDisabledShapes 验证 disabled 字段容忍宿主接受的形态。
//
// 与 priority 同源：裸 bool 遇到字符串形态会让整份凭据 Unmarshal 失败，
// 账号在宿主侧直接消失。宿主 pluginhost 的 parseBoolValue 接受布尔与
// 可 strconv.ParseBool 的字符串。
func TestAuthRecordAcceptsHostDisabledShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "bool true", raw: `{"id":"a","type":"minimax-oauth","disabled":true}`, want: true},
		{name: "bool false", raw: `{"id":"a","type":"minimax-oauth","disabled":false}`, want: false},
		{name: "string true", raw: `{"id":"a","type":"minimax-oauth","disabled":"true"}`, want: true},
		{name: "malformed string", raw: `{"id":"a","type":"minimax-oauth","disabled":"abc"}`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var record authRecord
			if err := json.Unmarshal([]byte(tc.raw), &record); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.name, err)
			}
			if bool(record.Disabled) != tc.want {
				t.Fatalf("disabled = %t, want %t", bool(record.Disabled), tc.want)
			}
		})
	}
}

// TestParseAuthAcceptsHostPriorityShapes 验证整份凭据解析不会因 priority 形态而失败。
//
// 这是真正的危害点：ParseAuth 返回 invalid JSON 时账号在宿主侧直接消失，
// 比优先级本身更严重，因此必须覆盖到 ParseAuth 这一层。
func TestParseAuthAcceptsHostPriorityShapes(t *testing.T) {
	cases := []string{
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":30}`,
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":"30"}`,
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":30.5}`,
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":"abc"}`,
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":null}`,
		`{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","disabled":"true"}`,
	}
	provider := authProvider{}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			resp, err := provider.ParseAuth(context.Background(), pluginapi.AuthParseRequest{
				Provider: ProviderID,
				FileName: "minimax-oauth-a.json",
				RawJSON:  []byte(raw),
			})
			if err != nil {
				t.Fatalf("ParseAuth error: %v", err)
			}
			if !resp.Handled {
				t.Fatal("Handled = false, want true")
			}
		})
	}
}

// TestImportAcceptsHostPriorityShapes 验证导入路径同样容忍字符串形态的 priority。
func TestImportAcceptsHostPriorityShapes(t *testing.T) {
	raw := []byte(`[{"id":"a","type":"minimax-oauth","key_type":"oauth","access_token":"tok","priority":"30"}]`)
	records, err := parseImportPayload(raw)
	if err != nil {
		t.Fatalf("parseImportPayload: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	value, set := priorityOf(records[0])
	if !set || value != 30 {
		t.Fatalf("priority = %d (set=%t), want 30", value, set)
	}
}

// priorityOf 取凭据里已解析的优先级值与有效性。
func priorityOf(record authRecord) (int, bool) {
	if record.Priority == nil || !record.Priority.Set {
		return 0, false
	}
	return record.Priority.Value, true
}
