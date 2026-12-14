package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 凭据解析与宿主契约（2026-12-13）。
//
// 判据：凭据文件是插件与宿主之间唯一的事实接口。解析形态错一个字节，
// 宿主就会把账号判成不可用，或把别人的账号绑进来。

// makeJWT 造一个带 exp 声明的 JWT，供到期时间解析使用。
func makeJWT(payload map[string]any) string {
	raw, _ := json.Marshal(payload)
	enc := base64.RawURLEncoding.EncodeToString(raw)
	return "eyJhbGciOiJIUzI1NiJ9." + enc + ".sig"
}

// TestParseStoredNestedShape 验证嵌套形态的凭据被正确解析。
// 嵌套形态是本插件自己落盘的形态，parseStored 必须走嵌套分支。
func TestParseStoredNestedShape(t *testing.T) {
	raw := []byte(`{"auth":{"accessToken":"at-1","jwtToken":"jt-1","expiresAt":1790000000},"account":{"uid":"u-1","name":"zhang","nickname":"laozhang"}}`)
	sa, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if sa.Auth.AccessToken != "at-1" {
		t.Errorf("accessToken = %q, want at-1", sa.Auth.AccessToken)
	}
	if sa.Account.UID != "u-1" {
		t.Errorf("uid = %q, want u-1", sa.Account.UID)
	}
	if sa.displayName() != "laozhang" {
		t.Errorf("displayName = %q, want laozhang", sa.displayName())
	}
}

// TestParseStoredFlatShape 验证扁平形态被正确解析。
// 扁平形态是人工导入或旧版本遗留的形态，uid 与 userId 两个字段名都要认。
func TestParseStoredFlatShape(t *testing.T) {
	raw := []byte(`{"accessToken":"at-2","jwtToken":"jt-2","userId":"u-2","name":"lisi"}`)
	sa, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if sa.Account.UID != "u-2" {
		t.Errorf("uid = %q, want u-2", sa.Account.UID)
	}
	if sa.Auth.ExpiresAt != 0 {
		t.Errorf("expiresAt = %d, want 0 (no jwt exp means no guess)", sa.Auth.ExpiresAt)
	}
}

// TestParseStoredMissingAccessToken 验证缺少 accessToken 时解析失败。
// 缺 accessToken 的文件必须被拒，否则宿主会拿着空令牌去打上游。
func TestParseStoredMissingAccessToken(t *testing.T) {
	_, err := parseStored([]byte(`{"account":{"uid":"u-3"}}`))
	if err == nil {
		t.Fatal("want error for missing accessToken, got nil")
	}
	if !strings.Contains(err.Error(), "accessToken") {
		t.Errorf("error = %v, want mention accessToken", err)
	}
}

// TestParseStoredDerivesUID 验证缺账号标识时合成稳定身份。
// 合成值必须稳定：同一凭据两次解析要得到同一个 uid，否则缓存与文件名都会漂移。
func TestParseStoredDerivesUID(t *testing.T) {
	raw := []byte(`{"accessToken":"at-stable"}`)
	first, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	second, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if first.Account.UID != second.Account.UID {
		t.Errorf("derived uid not stable: %q vs %q", first.Account.UID, second.Account.UID)
	}
	if !strings.HasPrefix(first.Account.UID, "anon-") {
		t.Errorf("derived uid = %q, want anon- prefix", first.Account.UID)
	}
}

// TestJWTExpiry 验证 JWT 的 exp 声明被正确取出。
// access token 不是 JWT，它的到期时间只能由 jwtToken 的 exp 代表。
func TestJWTExpiry(t *testing.T) {
	if got := jwtExpiry("not-a-jwt"); got != 0 {
		t.Errorf("jwtExpiry(invalid) = %d, want 0", got)
	}
	if got := jwtExpiry(""); got != 0 {
		t.Errorf("jwtExpiry(empty) = %d, want 0", got)
	}
	token := makeJWT(map[string]any{"exp": 1790000000})
	if got := jwtExpiry(token); got != 1790000000 {
		t.Errorf("jwtExpiry = %d, want 1790000000", got)
	}
}

// TestToAuthDataCarriesRefreshKeys 验证凭据元数据带齐宿主 401 兜底续期键。
// access_token / refresh_token 是宿主 authHasRefreshCredential 读取的键，
// 它们启用宿主的 401 应急续期路径。
//
// 本轮修掉的缺陷：这里原本还下发 refresh_interval_seconds，
// 宿主读到后会把凭据按该间隔排进自动续期堆，每次到期都真调一次换票，
// 而插件入口按 401 应急要求必须无条件换票，
// 两者相乘的结果是每小时真换一张票，与 8 小时口径直接冲突。
func TestToAuthDataCarriesRefreshKeys(t *testing.T) {
	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "at-1", JWTToken: "jt-1", ExpiresAt: 1790000000},
		Account: storedAccount{UID: "u-1", Nickname: "laozhang"},
	}
	data := toAuthData(sa)
	if data.Provider != providerName {
		t.Errorf("provider = %q, want %q", data.Provider, providerName)
	}
	if data.FileName != authFilePrefix+"u-1.json" {
		t.Errorf("fileName = %q, want %q", data.FileName, authFilePrefix+"u-1.json")
	}
	if _, ok := data.Metadata["access_token"]; !ok {
		t.Error("metadata missing access_token")
	}
	if _, ok := data.Metadata["refresh_token"]; !ok {
		t.Error("metadata missing refresh_token")
	}
	if _, ok := data.Metadata["refresh_interval_seconds"]; ok {
		t.Error("metadata must not carry refresh_interval_seconds: the host would schedule hourly real exchanges")
	}
	if data.NextRefreshAfter.IsZero() {
		t.Error("NextRefreshAfter must be scheduled")
	}
}

// TestIsDevEcoAuthEntry 验证凭据归属判定覆盖三种形态。
// 文件名前缀是唯一可靠判据：老凭据没有 type/provider 字段，
// 只按 provider 判定会把它们误排除。
func TestIsDevEcoAuthEntry(t *testing.T) {
	cases := []struct {
		name  string
		entry pluginapi.HostAuthFileEntry
		want  bool
	}{
		{"by provider", pluginapi.HostAuthFileEntry{Provider: "deveco-provider"}, true},
		{"by type", pluginapi.HostAuthFileEntry{Type: "deveco-provider"}, true},
		{"by name prefix", pluginapi.HostAuthFileEntry{Name: "deveco-u-1.json"}, true},
		{"other provider", pluginapi.HostAuthFileEntry{Provider: "workbuddy", Name: "workbuddy-x.json"}, false},
		{"unrelated", pluginapi.HostAuthFileEntry{Name: "other.json"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDevEcoAuthEntry(tc.entry); got != tc.want {
				t.Errorf("isDevEcoAuthEntry = %v, want %v", got, tc.want)
			}
		})
	}
}
