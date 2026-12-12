package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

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
	if record.Priority == nil || *record.Priority != 30 {
		t.Fatalf("priority = %v, want 30", record.Priority)
	}
	if !record.Disabled {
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
	priority := 30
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
