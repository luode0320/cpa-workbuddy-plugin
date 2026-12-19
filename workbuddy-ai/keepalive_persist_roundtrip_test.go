// keepalive_persist_roundtrip_test.go 覆盖「续期写盘 → 重读」的 refreshedAt
// 闭环：主动续期判定依赖这个基准，若写盘链路把它丢掉，账号会被当成
// 「从未续期过」而每轮都重刷（每个检查点全量刷新），既打上游又违背
// 「距上次成功续期满阈值才续期」的语义。
//
// 为什么走 mergeAuthDoc + persistAuthDirect 而不是 persistAuthTokens：
// 后者内部直接调 hostAuthGetPhysical（走 CGO host 桥，单测环境不可用），
// 而写盘闭环的正确性完全落在「合并 → 落盘 → 重读」这三步上，直接驱动这三步
// 即可，不必为了可测性改生产代码。
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPersistRoundtripKeepsRefreshedAt 验证「合并 → 落盘 → 重读」后
// refreshedAt 存在且等于本次刷新时刻，其余顶层键（disabled/note/
// manual_disable/type）原样保留。
func TestPersistRoundtripKeepsRefreshedAt(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "workbuddyai-roundtrip.json")
	base := map[string]any{
		"type":           "workbuddy-ai",
		"disabled":       false,
		"note":           "keep me",
		"manual_disable": true,
		"refreshedAt":    int64(1797000000),
		"auth": map[string]any{
			"accessToken":  "old-token",
			"refreshToken": "refresh-token-1",
			"expiresAt":    time.Now().Add(72 * time.Hour).Unix(),
			"domain":       "www.workbuddy.ai",
		},
		"account": map[string]any{
			"uid":      "u-roundtrip",
			"nickname": "roundtrip",
		},
	}
	seed, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal base doc: %v", err)
	}
	if err := os.WriteFile(authPath, seed, 0o600); err != nil {
		t.Fatalf("seed auth file: %v", err)
	}

	// 模拟 refreshOneAuth 成功后的内存态：令牌已换新，RefreshedAt 记本次时刻。
	before := time.Now().Unix()
	sa := &storedAuth{
		Auth: storedTokens{
			AccessToken:  "new-token",
			RefreshToken: "refresh-token-2",
			ExpiresAt:    time.Now().Add(96 * time.Hour).Unix(),
			Domain:       "www.workbuddy.ai",
		},
		Account:     storedAccount{UID: "u-roundtrip", Nickname: "roundtrip"},
		RefreshedAt: before,
	}
	merged, err := mergeAuthDoc(seed, sa)
	if err != nil {
		t.Fatalf("mergeAuthDoc: %v", err)
	}
	if err := persistAuthDirect(filepath.Base(authPath), authPath, "", merged); err != nil {
		t.Fatalf("persistAuthDirect: %v", err)
	}

	doc, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("read persisted doc: %v", err)
	}
	var top map[string]any
	if err := json.Unmarshal(doc, &top); err != nil {
		t.Fatalf("persisted doc not JSON: %v", err)
	}
	refreshedAt, _ := top["refreshedAt"].(float64)
	if int64(refreshedAt) != before {
		t.Fatalf("refreshedAt = %v, want %d", top["refreshedAt"], before)
	}
	if top["note"] != "keep me" || top["manual_disable"] != true || top["disabled"] != false || top["type"] != "workbuddy-ai" {
		t.Fatalf("top-level keys lost after persist: %v", top)
	}

	// 重读：parseStored 必须把 refreshedAt 带回 storedAuth，否则下一轮又当成
	// 「从未续期过」。
	reloaded, err := parseStored(doc)
	if err != nil {
		t.Fatalf("parseStored after persist: %v", err)
	}
	if reloaded.RefreshedAt != before {
		t.Fatalf("reloaded RefreshedAt = %d, want %d", reloaded.RefreshedAt, before)
	}
	if reloaded.Auth.AccessToken != "new-token" {
		t.Fatalf("reloaded accessToken = %q, want new-token", reloaded.Auth.AccessToken)
	}
}

// TestParseStoredFlatKeepsRefreshedAt 验证扁平形态（旧格式）凭据也能读回
// refreshedAt：parseStored 的扁平分支若不解析该字段，老账号会永远停在
// 「无基准」状态而每轮都刷新。
func TestParseStoredFlatKeepsRefreshedAt(t *testing.T) {
	flat := []byte(`{"accessToken":"tok","refreshToken":"rt","expiresAt":4102444800,"domain":"www.workbuddy.ai","uid":"u-flat","nickname":"flat","refreshedAt":1797177536}`)
	sa, err := parseStored(flat)
	if err != nil {
		t.Fatalf("parseStored flat: %v", err)
	}
	if sa.RefreshedAt != 1797177536 {
		t.Fatalf("flat RefreshedAt = %d, want 1797177536", sa.RefreshedAt)
	}
}
