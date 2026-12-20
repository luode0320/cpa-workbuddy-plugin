package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// decodeParseEnvelope 解开 auth.parse / auth.refresh 的成功信封。
//
// [参数] t 测试上下文；raw 回包字节。
// [返回] json.RawMessage 结果体；失败时标记测试失败。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增认证解析测试助手。
func decodeParseEnvelope(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v; raw=%s", err, raw)
	}
	if !env.OK {
		t.Fatalf("envelope not ok: %s", raw)
	}
	return env.Result
}

// TestHandleParseAuthClaimsOwnFiles 验证 auth.parse 的归属判定与 AuthData 形态。
//
// 判据：type=loomy-provider 或缺 type 但文件名带 loomy- 前缀时认领；其他插件
// 文件（即使宿主把 req.Provider 改写成 loomy-provider）一律不认领；认领结果
// Provider 非空、ID 留空由宿主按路径回填、FileName 回显、StorageJSON 可解析且
// 保留禁用标志。无副作用。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 auth.parse 认领测试。
func TestHandleParseAuthClaimsOwnFiles(t *testing.T) {
	rawCred := []byte(`{"type":"loomy-provider","session":"sess-abcdef1234567890","user_id":"uid-77","note":"keep-me","disabled":true}`)
	reqBody, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: providerName,
		Path:     "/root/.cli-proxy-api/loomy-uid-77.json",
		FileName: "loomy-uid-77.json",
		RawJSON:  rawCred,
	})
	rawResp, err := handleMethod("auth.parse", reqBody)
	if err != nil {
		t.Fatalf("handleMethod(auth.parse): %v", err)
	}
	var parsed pluginapi.AuthParseResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawResp), &parsed); err != nil {
		t.Fatalf("decode parse response: %v", err)
	}
	if !parsed.Handled {
		t.Fatal("Handled = false; want true for loomy-provider file")
	}
	ad := parsed.Auth
	if ad.Provider != providerName {
		t.Fatalf("Provider = %q; want %q", ad.Provider, providerName)
	}
	if ad.ID != "" {
		t.Fatalf("ID = %q; want empty (host derives from path)", ad.ID)
	}
	if ad.FileName != "loomy-uid-77.json" {
		t.Fatalf("FileName = %q; want echoed loomy-uid-77.json", ad.FileName)
	}
	if ad.Label != "Loomy (uid-****)" {
		t.Fatalf("Label = %q; want Loomy (uid-****)", ad.Label)
	}
	if !ad.Disabled {
		t.Fatal("Disabled = false; want true from credential file")
	}
	if ad.Metadata["type"] != providerName {
		t.Fatalf("Metadata[type] = %v; want %s", ad.Metadata["type"], providerName)
	}
	storage, err := parseStored(ad.StorageJSON)
	if err != nil {
		t.Fatalf("parseStored(StorageJSON): %v", err)
	}
	if storage.Session != "sess-abcdef1234567890" || storage.Note != "keep-me" {
		t.Fatalf("storage = %+v; want session/note preserved", storage)
	}

	// 缺 type 但文件名带前缀：认领。
	typeless, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "loomy-uid-88.json",
		RawJSON:  []byte(`{"session":"sess-typeless-1234567890","user_id":"uid-88"}`),
	})
	rawTypeless, err := handleMethod("auth.parse", typeless)
	if err != nil {
		t.Fatalf("handleMethod(auth.parse typeless): %v", err)
	}
	var parsedTypeless pluginapi.AuthParseResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawTypeless), &parsedTypeless); err != nil {
		t.Fatalf("decode typeless response: %v", err)
	}
	if !parsedTypeless.Handled || parsedTypeless.Auth.Provider != providerName {
		t.Fatalf("typeless loomy-* file not claimed: %+v", parsedTypeless)
	}
	if parsedTypeless.Auth.Disabled {
		t.Fatal("Disabled = true; want false when flag absent")
	}

	// 其他插件的 type：不认领。
	other, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "workbuddy-x.json",
		RawJSON:  []byte(`{"type":"workbuddy-ai","session":"sess-foreign-1234567890"}`),
	})
	rawOther, err := handleMethod("auth.parse", other)
	if err != nil {
		t.Fatalf("handleMethod(auth.parse foreign): %v", err)
	}
	var parsedOther pluginapi.AuthParseResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawOther), &parsedOther); err != nil {
		t.Fatalf("decode foreign response: %v", err)
	}
	if parsedOther.Handled {
		t.Fatal("Handled = true; want false for foreign provider type")
	}

	// 缺 type 且文件名不带前缀：即使 req.Provider 被宿主改写为 providerName 也不认领。
	noType, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "workbuddy-legacy.json",
		RawJSON:  []byte(`{"session":"sess-legacy-1234567890"}`),
	})
	rawNoType, err := handleMethod("auth.parse", noType)
	if err != nil {
		t.Fatalf("handleMethod(auth.parse no-type): %v", err)
	}
	var parsedNoType pluginapi.AuthParseResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawNoType), &parsedNoType); err != nil {
		t.Fatalf("decode no-type response: %v", err)
	}
	if parsedNoType.Handled {
		t.Fatal("Handled = true; want false for typeless foreign file")
	}

	// 正文无效：不认领，不返回错误。
	invalid, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "loomy-broken.json",
		RawJSON:  []byte(`{}`),
	})
	rawInvalid, err := handleMethod("auth.parse", invalid)
	if err != nil {
		t.Fatalf("handleMethod(auth.parse invalid): %v", err)
	}
	var parsedInvalid pluginapi.AuthParseResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawInvalid), &parsedInvalid); err != nil {
		t.Fatalf("decode invalid response: %v", err)
	}
	if parsedInvalid.Handled {
		t.Fatal("Handled = true; want false for credential without session")
	}
}

// TestHandleRefreshAuthEchoesMetadata 验证 auth.refresh 原样回执并保留宿主元数据。
//
// 判据：刷新回执 Provider 非空、ID/FileName 留空由宿主回填、Metadata 保留
// note/priority/disabled 并补 type、Disabled 透传、NextRefreshAfter 推远约 24 小时、
// StorageJSON 可解析；凭据缺失时返回错误。无副作用。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增 auth.refresh 回执测试。
func TestHandleRefreshAuthEchoesMetadata(t *testing.T) {
	sa := &StoredAuth{
		Session:   "sess-refresh-1234567890",
		UserID:    "uid-91",
		ExpiresAt: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339),
	}
	storage, err := buildAuthFileJSON(sa, true)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	reqBody, _ := json.Marshal(pluginapi.AuthRefreshRequest{
		AuthID:      "loomy-uid-91.json",
		StorageJSON: storage,
		Metadata: map[string]any{
			"type":     providerName,
			"note":     "keep-me",
			"priority": float64(3),
			"disabled": true,
		},
	})
	rawResp, err := handleMethod("auth.refresh", reqBody)
	if err != nil {
		t.Fatalf("handleMethod(auth.refresh): %v", err)
	}
	var resp pluginapi.AuthRefreshResponse
	if err := json.Unmarshal(decodeParseEnvelope(t, rawResp), &resp); err != nil {
		t.Fatalf("decode refresh response: %v", err)
	}
	ad := resp.Auth
	if ad.Provider != providerName {
		t.Fatalf("Provider = %q; want %q", ad.Provider, providerName)
	}
	if ad.ID != "" || ad.FileName != "" {
		t.Fatalf("ID/FileName = %q/%q; want empty for host backfill", ad.ID, ad.FileName)
	}
	if ad.Metadata["type"] != providerName || ad.Metadata["note"] != "keep-me" {
		t.Fatalf("Metadata = %+v; want type+note preserved", ad.Metadata)
	}
	if ad.Metadata["priority"] != float64(3) {
		t.Fatalf("Metadata[priority] = %v; want 3", ad.Metadata["priority"])
	}
	if !ad.Disabled {
		t.Fatal("Disabled = false; want true preserved from metadata/storage")
	}
	if wait := time.Until(resp.NextRefreshAfter); wait < 23*time.Hour || wait > 25*time.Hour {
		t.Fatalf("NextRefreshAfter = %v (in %v); want about 24h ahead", resp.NextRefreshAfter, wait)
	}
	back, err := parseStored(ad.StorageJSON)
	if err != nil {
		t.Fatalf("parseStored(refresh storage): %v", err)
	}
	if back.Session != sa.Session || back.UserID != "uid-91" {
		t.Fatalf("storage = %+v; want original credential", back)
	}

	// 空凭据：刷新必须报错，不能返回空壳假成功。
	badBody, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: "loomy-x.json"})
	if _, err := handleMethod("auth.refresh", badBody); err == nil {
		t.Fatal("handleMethod(auth.refresh empty) err = nil; want error")
	}
}

// TestAuthDataForLoginUsesBuildAuthFileJSON 验证登录轮询回传的 StorageJSON 字段齐全。
//
// 判据：authDataForLogin 的 StorageJSON 含 session/expires_at/user_id/created_at/status/type，
// ID 与 FileName 都是带 .json 的文件名形态，Disabled 透传账号池状态。无副作用。
// 最近修改时间：2026-12-21 04:10:00；改动原因：新增登录回传构造统一性回归。
func TestAuthDataForLoginUsesBuildAuthFileJSON(t *testing.T) {
	dir := t.TempDir()
	oldDir := authDir
	authDir = dir
	defer func() { authDir = oldDir }()
	oldPool := pool.snapshot()
	defer pool.replace(oldPool)

	sa := &StoredAuth{
		Session:   "sess-login-1234567890",
		UserID:    "uid-login",
		ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Status:    "active",
	}
	name := authFileName(sa.UserID)
	raw, err := buildAuthFileJSON(sa, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	if err := writeAuthFileDirect(dir, name, raw); err != nil {
		t.Fatalf("writeAuthFileDirect: %v", err)
	}
	if err := refreshPoolFromDir(dir); err != nil {
		t.Fatalf("refreshPoolFromDir: %v", err)
	}

	ad := authDataForLogin(name)
	if ad.ID != name || ad.FileName != name {
		t.Fatalf("ID/FileName = %q/%q; want %q", ad.ID, ad.FileName, name)
	}
	if ad.Provider != providerName || ad.Disabled {
		t.Fatalf("Provider/Disabled = %q/%v; want %q/false", ad.Provider, ad.Disabled, providerName)
	}
	var doc map[string]any
	if err := json.Unmarshal(ad.StorageJSON, &doc); err != nil {
		t.Fatalf("decode StorageJSON: %v", err)
	}
	for _, key := range []string{"session", "expires_at", "user_id", "created_at", "status", "type", "provider", "disabled"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("StorageJSON missing %q: %v", key, doc)
		}
	}
	if !strings.HasPrefix(ad.Label, "Loomy (") {
		t.Fatalf("Label = %q; want Loomy (<masked>)", ad.Label)
	}
}
