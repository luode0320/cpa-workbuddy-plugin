package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// xhxUseTestUpstream 把 upstreamBaseURL 指向本地 httptest 服务，测试结束时恢复原值。
// [参数] t：测试上下文；handler：mock 上游处理器。
// [返回] *httptest.Server：已启动的本地服务。
// 最近修改时间：2026-12-21；改动原因：TASK-03 为鉴权测试注入本地 mock 上游。
func xhxUseTestUpstream(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	before := upstreamBaseURL
	upstreamBaseURL = server.URL
	t.Cleanup(func() {
		upstreamBaseURL = before
		server.Close()
	})
	return server
}

// xhxUseTestAuthDir 把物理 auth 目录指向临时目录并在测试结束时恢复，避免触碰真实目录。
// [参数] t：测试上下文。
// [返回] string：临时 auth 目录路径。
// 最近修改时间：2026-12-21；改动原因：TASK-03 鉴权测试隔离物理 auth 目录。
func xhxUseTestAuthDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	authDirMu.Lock()
	before := authDirNow
	authDirNow = dir
	authDirMu.Unlock()
	t.Cleanup(func() {
		authDirMu.Lock()
		authDirNow = before
		authDirMu.Unlock()
	})
	return dir
}

// xhxMustJSON 把测试负载序列化为 JSON，失败时终止测试。
// [参数] t：测试上下文；v：待序列化对象。
// [返回] []byte：JSON 字节。
// 最近修改时间：2026-12-21；改动原因：TASK-03 简化鉴权测试负载构造。
func xhxMustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化测试负载失败: %v", err)
	}
	return raw
}

// xhxDecodeResult 断言封包成功并把 result 解码到目标结构。
// [参数] t：测试上下文；env：响应封包；target：解码目标指针。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 统一鉴权响应断言。
func xhxDecodeResult(t *testing.T, env envelope, target any) {
	t.Helper()
	if !env.OK {
		t.Fatalf("响应封包期望 ok=true，实际错误: %+v", env.Error)
	}
	if err := json.Unmarshal(env.Result, target); err != nil {
		t.Fatalf("解码响应 result 失败: %v，原文: %s", err, string(env.Result))
	}
}

// TestAuthIdentifierAndParse 断言 auth.identifier 与 auth.parse 的凭据解析、顶层键与 IAM 规则。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 TEST-03 的 auth_parse 产出完整 storedAuth 断言。
func TestAuthIdentifierAndParse(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	exp := time.Now().Add(time.Hour).Unix()
	nonIamToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-parse",
		"exp": exp,
	})
	// 1. auth.identifier：空请求返回 provider 标识，带令牌时从 JWT 取 user_id。
	emptyEnv := xhxCallEnvelope(t, pluginabi.MethodAuthIdentifier, []byte("{}"))
	var emptyRes identifierResponse
	xhxDecodeResult(t, emptyEnv, &emptyRes)
	if emptyRes.Identifier != providerName || emptyRes.UserID != "" {
		t.Fatalf("空请求 auth.identifier 不符合预期: %+v", emptyRes)
	}
	tokenEnv := xhxCallEnvelope(t, pluginabi.MethodAuthIdentifier, []byte("{\"access_token\":\""+nonIamToken+"\"}"))
	var tokenRes identifierResponse
	xhxDecodeResult(t, tokenEnv, &tokenRes)
	if tokenRes.Identifier != providerName || tokenRes.UserID != "uid-parse" {
		t.Fatalf("带令牌 auth.identifier 不符合预期: %+v", tokenRes)
	}
	// 2. auth.parse：非 IAM 文档产出完整 storedAuth 并保留未知顶层键。
	parseRaw := xhxMustJSON(t, map[string]any{
		"type":             providerName,
		"access_token":     nonIamToken,
		"refresh_token":    "rt-parse",
		"office_identity":  "personal",
		"unknown_top":      map[string]any{"a": 1},
		"disabled":         true,
		"credits_snapshot": map[string]any{"total": 123},
	})
	parseReq := xhxMustJSON(t, pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "shangtang-provider-uid-parse.json",
		RawJSON:  parseRaw,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	})
	parseEnv := xhxCallEnvelope(t, pluginabi.MethodAuthParse, parseReq)
	var parseRes pluginapi.AuthParseResponse
	xhxDecodeResult(t, parseEnv, &parseRes)
	if !parseRes.Handled {
		t.Fatalf("shangtang 文档应被 auth.parse 处理")
	}
	authData := parseRes.Auth
	if authData.Provider != providerName || authData.FileName != "shangtang-provider-uid-parse.json" || authData.ID != "" || !authData.Disabled {
		t.Fatalf("auth.parse 回传 AuthData 不符合预期: %+v", authData)
	}
	if got, _ := authData.Metadata["auth_id"].(string); got != "uid-parse" {
		t.Fatalf("AuthData.Metadata auth_id 期望 uid-parse，实际 %q", got)
	}
	var parsed storedAuth
	if err := json.Unmarshal(authData.StorageJSON, &parsed); err != nil {
		t.Fatalf("解码 auth.parse StorageJSON 失败: %v", err)
	}
	if parsed.AccessToken != nonIamToken || parsed.RefreshToken != "rt-parse" || parsed.UserID != "uid-parse" || parsed.OfficeIdentity != "personal" || parsed.ExpiresAt != exp {
		t.Fatalf("解析后 storedAuth 字段不符合预期: %+v", parsed)
	}
	if parsed.DeviceID != deriveDeviceID("uid-parse") {
		t.Fatalf("解析后 device_id 期望 %s，实际 %s", deriveDeviceID("uid-parse"), parsed.DeviceID)
	}
	if parsed.CreditsSnapshot == nil || !parsed.Disabled {
		t.Fatalf("解析后 credits_snapshot 或 disabled 缺失: %+v", parsed)
	}
	var storageMap map[string]any
	if err := json.Unmarshal(authData.StorageJSON, &storageMap); err != nil {
		t.Fatalf("解码 StorageJSON 顶层键失败: %v", err)
	}
	for _, key := range []string{"unknown_top", "expires_at", "office_identity", "refresh_token", "credits_snapshot"} {
		if _, ok := storageMap[key]; !ok {
			t.Fatalf("StorageJSON 顶层缺少键 %s: %s", key, string(authData.StorageJSON))
		}
	}
	// 3. IAM 文档不持久化 refresh_token。
	iamToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com/iam",
		"sub": "uid-iam",
		"exp": exp,
	})
	iamRaw := xhxMustJSON(t, map[string]any{
		"type":          providerName,
		"access_token":  iamToken,
		"refresh_token": "rt-iam",
	})
	iamReq := xhxMustJSON(t, pluginapi.AuthParseRequest{
		Provider: providerName,
		FileName: "shangtang-provider-uid-iam.json",
		RawJSON:  iamRaw,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	})
	iamEnv := xhxCallEnvelope(t, pluginabi.MethodAuthParse, iamReq)
	var iamRes pluginapi.AuthParseResponse
	xhxDecodeResult(t, iamEnv, &iamRes)
	if !iamRes.Handled {
		t.Fatalf("IAM 文档应被 auth.parse 处理")
	}
	var iamParsed storedAuth
	if err := json.Unmarshal(iamRes.Auth.StorageJSON, &iamParsed); err != nil {
		t.Fatalf("解码 IAM StorageJSON 失败: %v", err)
	}
	if iamParsed.RefreshToken != "" {
		t.Fatalf("IAM 文档不应保留 refresh_token，实际 %q", iamParsed.RefreshToken)
	}
	var iamMap map[string]any
	if err := json.Unmarshal(iamRes.Auth.StorageJSON, &iamMap); err != nil {
		t.Fatalf("解码 IAM 顶层键失败: %v", err)
	}
	if _, has := iamMap["refresh_token"]; has {
		t.Fatalf("IAM 顶层文档不应写出 refresh_token: %s", string(iamRes.Auth.StorageJSON))
	}
	// 4. 其他 provider 文档不处理。
	foreignRaw := xhxMustJSON(t, map[string]any{"type": "workbuddy-ai", "access_token": nonIamToken})
	foreignReq := xhxMustJSON(t, pluginapi.AuthParseRequest{
		Provider: "workbuddy-ai",
		FileName: "workbuddy-ai-x.json",
		RawJSON:  foreignRaw,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	})
	foreignEnv := xhxCallEnvelope(t, pluginabi.MethodAuthParse, foreignReq)
	var foreignRes pluginapi.AuthParseResponse
	xhxDecodeResult(t, foreignEnv, &foreignRes)
	if foreignRes.Handled {
		t.Fatalf("其他 provider 文档不应被 shangtang 插件处理")
	}
}

// TestWriteLoadListAndMergeAuth 断言直写落盘、回读一致、列表筛选、顶层合并与不安全路径拒绝。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 TEST-03 的直写回读与 mergeAuthDoc 断言。
func TestWriteLoadListAndMergeAuth(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	exp := time.Now().Add(time.Hour).Unix()
	token := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-disk",
		"exp": exp,
	})
	sa := &storedAuth{
		AccessToken:     token,
		RefreshToken:    "rt-disk",
		UserID:          "uid-disk",
		OfficeIdentity:  "personal",
		Note:            "note-disk",
		Disabled:        true,
		CreditsSnapshot: map[string]any{"balance": 42},
	}
	doc, err := buildAuthDoc(sa)
	if err != nil {
		t.Fatalf("buildAuthDoc 返回错误: %v", err)
	}
	path := filepath.Join(dir, authFileNameFor(sa))
	if filepath.Base(path) != "shangtang-provider-uid-disk.json" {
		t.Fatalf("auth 文件名不符合预期: %s", filepath.Base(path))
	}
	if err := writeAuthFileDirect(path, doc); err != nil {
		t.Fatalf("writeAuthFileDirect 返回错误: %v", err)
	}
	loaded, err := loadAuthFile(path)
	if err != nil {
		t.Fatalf("loadAuthFile 返回错误: %v", err)
	}
	if loaded.AccessToken != token || loaded.RefreshToken != "rt-disk" || loaded.UserID != "uid-disk" || loaded.OfficeIdentity != "personal" || loaded.Note != "note-disk" || !loaded.Disabled {
		t.Fatalf("回读字段不一致: %+v", loaded)
	}
	if loaded.DeviceID != deriveDeviceID("uid-disk") || loaded.ExpiresAt != exp || loaded.FilePath != path {
		t.Fatalf("回读派生字段不一致: %+v", loaded)
	}
	if balance, ok := loaded.CreditsSnapshot.(map[string]any)["balance"].(float64); !ok || balance != 42 {
		t.Fatalf("回读积分快照不符合预期: %#v", loaded.CreditsSnapshot)
	}
	if _, ok := authWatcherEvents.Load(filepath.Clean(path)); !ok {
		t.Fatalf("直写后未记录 watcher 通知事件: %s", path)
	}
	diskRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取直写文件失败: %v", err)
	}
	var diskMap map[string]any
	if err := json.Unmarshal(diskRaw, &diskMap); err != nil {
		t.Fatalf("解析直写文档失败: %v", err)
	}
	for _, key := range []string{"type", "provider", "access_token", "refresh_token", "user_id", "device_id", "expires_at", "office_identity", "credits_snapshot", "disabled", "note"} {
		if _, ok := diskMap[key]; !ok {
			t.Fatalf("落盘顶层缺少键 %s: %s", key, string(diskRaw))
		}
	}
	if _, has := diskMap["FilePath"]; has {
		t.Fatalf("落盘文档不应写出 FilePath 字段: %s", string(diskRaw))
	}
	// 目录内无关文件与子目录不进入 listAuthFiles。
	for _, name := range []string{"other.json", "workbuddy-other.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatalf("写入无关文件失败: %v", err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "shangtang-provider-sub.json"), 0o700); err != nil {
		t.Fatalf("创建无关子目录失败: %v", err)
	}
	files, err := listAuthFiles()
	if err != nil {
		t.Fatalf("listAuthFiles 返回错误: %v", err)
	}
	if len(files) != 1 || files[0] != path {
		t.Fatalf("listAuthFiles 结果不符合预期: %v", files)
	}
	// mergeAuthDoc 保留未知顶层键，IAM 令牌删除 refresh_token。
	mergeRaw := []byte(`{"unknown_top":"keep","disabled":true,"note":"note-raw","credits_snapshot":{"balance":7},"refresh_token":"rt-raw"}`)
	merged, err := mergeAuthDoc(mergeRaw, &storedAuth{AccessToken: token, RefreshToken: "rt-merge", UserID: "uid-merge", OfficeIdentity: "personal"})
	if err != nil {
		t.Fatalf("mergeAuthDoc 返回错误: %v", err)
	}
	var mergedMap map[string]any
	if err := json.Unmarshal(merged, &mergedMap); err != nil {
		t.Fatalf("解析 mergeAuthDoc 结果失败: %v", err)
	}
	if mergedMap["unknown_top"] != "keep" || mergedMap["note"] != "note-raw" || mergedMap["disabled"] != true {
		t.Fatalf("mergeAuthDoc 未保留未知顶层键: %s", string(merged))
	}
	if mergedMap["user_id"] != "uid-merge" || mergedMap["refresh_token"] != "rt-merge" {
		t.Fatalf("mergeAuthDoc 未写入凭据字段: %s", string(merged))
	}
	if _, ok := mergedMap["credits_snapshot"]; !ok {
		t.Fatalf("mergeAuthDoc 未保留 credits_snapshot: %s", string(merged))
	}
	iamToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com/iam",
		"sub": "uid-iam2",
		"exp": exp,
	})
	mergedIam, err := mergeAuthDoc(mergeRaw, &storedAuth{AccessToken: iamToken, RefreshToken: "rt-iam", UserID: "uid-iam2"})
	if err != nil {
		t.Fatalf("mergeAuthDoc IAM 返回错误: %v", err)
	}
	var mergedIamMap map[string]any
	if err := json.Unmarshal(mergedIam, &mergedIamMap); err != nil {
		t.Fatalf("解析 IAM merge 结果失败: %v", err)
	}
	if _, has := mergedIamMap["refresh_token"]; has {
		t.Fatalf("IAM 令牌合并结果不应含 refresh_token: %s", string(mergedIam))
	}
	// 不安全路径拒绝直写。
	if err := writeAuthFileDirect(filepath.Join(dir, "other.json"), doc); err == nil {
		t.Fatalf("非本插件文件名应拒绝直写")
	}
	if err := writeAuthFileDirect("shangtang-provider-rel.json", doc); err == nil {
		t.Fatalf("相对路径应拒绝直写")
	}
	escape := dir + string(filepath.Separator) + ".." + string(filepath.Separator) + "shangtang-provider-escape.json"
	if err := writeAuthFileDirect(escape, doc); err == nil {
		t.Fatalf("含上级目录穿越的路径应拒绝直写")
	}
}

// TestRefreshIamSkipsNetwork 断言 IAM 令牌与缺 refresh_token 时不发刷新请求且返回 errReloginRequired。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 AC-03-2 的 IAM 跳过刷新断言。
func TestRefreshIamSkipsNetwork(t *testing.T) {
	var hits atomic.Int32
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	exp := time.Now().Add(time.Hour).Unix()
	iamToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com/iam",
		"sub": "uid-iam",
		"exp": exp,
	})
	next, err := refreshAuthToken(context.Background(), &storedAuth{AccessToken: iamToken, RefreshToken: "rt-iam", UserID: "uid-iam", OfficeIdentity: "personal"})
	if !errorsIs(err, errReloginRequired) || next != nil {
		t.Fatalf("IAM 令牌应返回 errReloginRequired，实际 next=%+v err=%v", next, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("IAM 令牌刷新不应发起网络请求，实际计数 %d", hits.Load())
	}
	webToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-web",
		"exp": exp,
	})
	nextWeb, errWeb := refreshAuthToken(context.Background(), &storedAuth{AccessToken: webToken, UserID: "uid-web"})
	if !errorsIs(errWeb, errReloginRequired) || nextWeb != nil {
		t.Fatalf("缺少 refresh_token 应返回 errReloginRequired，实际 next=%+v err=%v", nextWeb, errWeb)
	}
	if hits.Load() != 0 {
		t.Fatalf("缺少 refresh_token 不应发起网络请求，实际计数 %d", hits.Load())
	}
	doc, err := buildAuthDoc(&storedAuth{AccessToken: iamToken, RefreshToken: "rt-iam", UserID: "uid-iam"})
	if err != nil {
		t.Fatalf("buildAuthDoc 返回错误: %v", err)
	}
	var docMap map[string]any
	if err := json.Unmarshal(doc, &docMap); err != nil {
		t.Fatalf("解析 IAM 文档失败: %v", err)
	}
	if _, has := docMap["refresh_token"]; has {
		t.Fatalf("IAM 令牌文档不应写出 refresh_token: %s", string(doc))
	}
}

// TestRefreshConflictRetryOnce 断言非 IAM 刷新遇 200822 时重读磁盘最新凭据并重试一次，以及 401 需重登。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 AC-03-2 的 200822 重试（计数为 2）断言。
func TestRefreshConflictRetryOnce(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	oldExp := time.Now().Add(time.Hour).Unix()
	newExp := time.Now().Add(2 * time.Hour).Unix()
	oldToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-refresh",
		"exp": oldExp,
	})
	newToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-refresh",
		"exp": newExp,
	})
	// 磁盘保存较新的 refresh_token，供 200822 冲突后重读。
	latest := &storedAuth{AccessToken: oldToken, RefreshToken: "rt-latest", UserID: "uid-refresh", OfficeIdentity: "team-abc"}
	latestDoc, err := buildAuthDoc(latest)
	if err != nil {
		t.Fatalf("buildAuthDoc 失败: %v", err)
	}
	latestPath := filepath.Join(dir, authFileNameFor(latest))
	if err := writeAuthFileDirect(latestPath, latestDoc); err != nil {
		t.Fatalf("写入磁盘最新凭据失败: %v", err)
	}
	alwaysPath := filepath.Join(dir, "shangtang-provider-uid-always.json")
	alwaysDoc, err := buildAuthDoc(&storedAuth{AccessToken: oldToken, RefreshToken: "rt-always", UserID: "uid-always", OfficeIdentity: "team-abc"})
	if err != nil {
		t.Fatalf("buildAuthDoc always 失败: %v", err)
	}
	if err := writeAuthFileDirect(alwaysPath, alwaysDoc); err != nil {
		t.Fatalf("写入 always 凭据失败: %v", err)
	}
	var mu sync.Mutex
	var tokens []string
	var authHeaders []string
	var orgHeaders []string
	counts := map[string]int{}
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != refreshPath {
			t.Errorf("收到未预期刷新路径: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("刷新请求方法期望 POST，实际 %s", r.Method)
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		token := body[refreshBodyParam]
		mu.Lock()
		counts[token]++
		n := counts[token]
		tokens = append(tokens, token)
		authHeaders = append(authHeaders, r.Header.Get(headerAuthorization))
		orgHeaders = append(orgHeaders, r.Header.Get(headerOrgCode))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case token == "rt-old" && n == 1, token == "rt-always":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":200822,"msg":"refresh conflict"}`))
		case token == "rt-latest":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"` + newToken + `","refresh_token":"rt-new","office_identity":"team-abc"}}`))
		case token == "rt-unauth":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":100002,"msg":"unauthorized"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":100002,"msg":"invalid refresh token"}`))
		}
	}))
	snapshot := func() ([]string, []string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tokens...), append([]string(nil), authHeaders...), append([]string(nil), orgHeaders...)
	}
	reset := func() {
		mu.Lock()
		tokens = nil
		authHeaders = nil
		orgHeaders = nil
		mu.Unlock()
	}
	// 1. 第一次 200822 后重读磁盘并用最新 refresh_token 重试成功。
	next, err := refreshAuthToken(context.Background(), &storedAuth{
		AccessToken:    oldToken,
		RefreshToken:   "rt-old",
		UserID:         "uid-refresh",
		OfficeIdentity: "team-abc",
		FilePath:       latestPath,
	})
	if err != nil {
		t.Fatalf("200822 后重读磁盘重试应成功，实际错误: %v", err)
	}
	if next.AccessToken != newToken || next.RefreshToken != "rt-new" || next.ExpiresAt != newExp || next.UserID != "uid-refresh" || next.OfficeIdentity != "team-abc" {
		t.Fatalf("刷新结果字段不符合预期: %+v", next)
	}
	tokensSnap, authSnap, orgSnap := snapshot()
	if len(tokensSnap) != 2 || tokensSnap[0] != "rt-old" || tokensSnap[1] != "rt-latest" {
		t.Fatalf("200822 重试请求序列不符合预期: %v", tokensSnap)
	}
	if authSnap[0] != "" || authSnap[1] != "" {
		t.Fatalf("刷新请求不应携带 Authorization 头: %v", authSnap)
	}
	if orgSnap[0] != "team-abc" || orgSnap[1] != "team-abc" {
		t.Fatalf("团队号刷新请求应携带 X-Org-Code: %v", orgSnap)
	}
	// 2. 连续两次 200822 返回 errRefreshConflict，请求次数为 2。
	reset()
	nextAlways, errAlways := refreshAuthToken(context.Background(), &storedAuth{
		AccessToken:    oldToken,
		RefreshToken:   "rt-always",
		UserID:         "uid-always",
		OfficeIdentity: "team-abc",
		FilePath:       alwaysPath,
	})
	if !errorsIs(errAlways, errRefreshConflict) || nextAlways != nil {
		t.Fatalf("连续冲突应返回 errRefreshConflict，实际 next=%+v err=%v", nextAlways, errAlways)
	}
	alwaysSnap, _, _ := snapshot()
	if len(alwaysSnap) != 2 || alwaysSnap[0] != "rt-always" || alwaysSnap[1] != "rt-always" {
		t.Fatalf("连续冲突重试请求序列不符合预期: %v", alwaysSnap)
	}
	// 3. 401 返回 errReloginRequired 且只请求一次。
	reset()
	nextUnauth, errUnauth := refreshAuthToken(context.Background(), &storedAuth{
		AccessToken:    oldToken,
		RefreshToken:   "rt-unauth",
		UserID:         "uid-unauth",
		OfficeIdentity: "personal",
	})
	if !errorsIs(errUnauth, errReloginRequired) || nextUnauth != nil {
		t.Fatalf("401 应返回 errReloginRequired，实际 next=%+v err=%v", nextUnauth, errUnauth)
	}
	unauthSnap, _, _ := snapshot()
	if len(unauthSnap) != 1 || unauthSnap[0] != "rt-unauth" {
		t.Fatalf("401 刷新请求序列不符合预期: %v", unauthSnap)
	}
	// 4. 个人号刷新请求不带 X-Org-Code，团队号带 X-Org-Code。
	personalReq, err := http.NewRequest(http.MethodPost, upstreamBaseURL+refreshPath, nil)
	if err != nil {
		t.Fatalf("构造个人号刷新请求失败: %v", err)
	}
	applyRefreshHeaders(personalReq, fingerprint{}, "device-personal", "personal")
	if got := personalReq.Header.Get(headerOrgCode); got != "" {
		t.Fatalf("个人号刷新请求不应携带 X-Org-Code，实际 %q", got)
	}
	teamReq, err := http.NewRequest(http.MethodPost, upstreamBaseURL+refreshPath, nil)
	if err != nil {
		t.Fatalf("构造团队号刷新请求失败: %v", err)
	}
	applyRefreshHeaders(teamReq, fingerprint{}, "device-team", "team-abc")
	if got := teamReq.Header.Get(headerOrgCode); got != "team-abc" {
		t.Fatalf("团队号刷新请求 X-Org-Code 期望 team-abc，实际 %q", got)
	}
	if got := teamReq.Header.Get(headerAuthorization); got != "" {
		t.Fatalf("团队号刷新请求不应携带 Authorization 头，实际 %q", got)
	}
}

// TestLoginPollPendingThenSuccess 断言授权码登录的 pending 态、授权成功给出 auth_id、一次性 state 与错误映射。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 TEST-03 的 handleLoginPoll 未授权返回 pending 与成功断言。
func TestLoginPollPendingThenSuccess(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	exp := time.Now().Add(time.Hour).Unix()
	loginToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uidlogin",
		"exp": exp,
	})
	wantDevice := deriveDeviceID("uidlogin")
	var exchangeCount, userInfoCount, iamConfirmCount, bindCount atomic.Int32
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case loginWithCodePath:
			exchangeCount.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("授权码兑换方法期望 POST，实际 %s", r.Method)
			}
			var body struct {
				AuthorizationCode string `json:"authorization_code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.AuthorizationCode == "used-code" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":200035,"msg":"code consumed"}`))
				return
			}
			if body.AuthorizationCode != "code-abc" {
				t.Errorf("授权码兑换请求体 authorization_code 期望 code-abc，实际 %q", body.AuthorizationCode)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"` + loginToken + `","refresh_token":"rt-login","office_identity":"personal"}}`))
		case userInfoPath:
			userInfoCount.Add(1)
			if got := r.Header.Get(headerAuthorization); got != "Bearer "+loginToken {
				t.Errorf("user_info Authorization 头不符合预期: %q", got)
			}
			if userInfoCount.Load() == 1 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":200901,"msg":"iam confirm required"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"user_id":"uidlogin"}}`))
		case iamConfirmPath:
			iamConfirmCount.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("iam/confirm 方法期望 POST，实际 %s", r.Method)
			}
			rawBody, _ := io.ReadAll(r.Body)
			if strings.TrimSpace(string(rawBody)) != "{}" {
				t.Errorf("iam/confirm 请求体期望 {}，实际 %q", string(rawBody))
			}
			if got := r.Header.Get(headerAuthorization); got != "Bearer "+loginToken {
				t.Errorf("iam/confirm Authorization 头不符合预期: %q", got)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0}`))
		case bindDevicePath:
			bindCount.Add(1)
			var payload struct {
				ClientDeviceID string `json:"client_device_id"`
				ClientPlatform string `json:"client_platform"`
				DeviceName     string `json:"device_name"`
				Application    string `json:"application"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.ClientDeviceID != wantDevice || payload.ClientPlatform != bindClientPlatform || payload.Application != bindApplication || !strings.HasPrefix(payload.DeviceName, bindDeviceNamePrefix) {
				t.Errorf("设备绑定请求体不符合预期: %+v", payload)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0}`))
		default:
			t.Errorf("收到未预期上游路径: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	// 1. 发起登录：返回授权页 URL、state 与轮询间隔。
	startEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginStart, []byte(`{}`))
	var startRes pluginapi.AuthLoginStartResponse
	xhxDecodeResult(t, startEnv, &startRes)
	// 宿主登录入口 URL 指向桥接引导页（相对资源路径），并把官方授权页挂在元数据里。
	wantURL := loginBridgeFullPath + "?state=" + url.QueryEscape(startRes.State)
	if startRes.Provider != providerName || startRes.State == "" || startRes.URL != wantURL {
		t.Fatalf("登录开始响应不符合预期: %+v（期望 URL %s）", startRes, wantURL)
	}
	// state 必须是 64 位小写十六进制，满足官方授权页 loopback 校验 ^[a-f0-9]{64}$。
	if len(startRes.State) != 64 || !isLowerHex64(startRes.State) {
		t.Fatalf("登录 state 期望 64 位小写十六进制，实际 %q", startRes.State)
	}
	wantAuthURL := authorizeURL(startRes.State)
	if got, _ := startRes.Metadata["authorize_url"].(string); got != wantAuthURL {
		t.Fatalf("登录开始元数据 authorize_url 期望 %s，实际 %q", wantAuthURL, got)
	}
	if !strings.Contains(wantAuthURL, "desktop_callback=loopback") || !strings.Contains(wantAuthURL, "state="+startRes.State) {
		t.Fatalf("授权页地址应带 desktop_callback=loopback 与 state: %s", wantAuthURL)
	}
	if startRes.ExpiresAt.Before(time.Now()) {
		t.Fatalf("登录会话过期时间早于当前时间: %v", startRes.ExpiresAt)
	}
	if got, ok := startRes.Metadata["poll_interval_seconds"].(float64); !ok || got != 5 {
		t.Fatalf("轮询间隔元数据期望 5，实际 %#v", startRes.Metadata["poll_interval_seconds"])
	}
	if got, _ := startRes.Metadata["logo"].(string); got != pluginLogoURL {
		t.Fatalf("登录开始元数据 logo 期望 %s，实际 %q", pluginLogoURL, got)
	}
	// 2. 未提交授权码时轮询返回 pending 且不请求上游。
	pendingRaw := xhxMustJSON(t, pluginapi.AuthLoginPollRequest{
		Provider: providerName,
		State:    startRes.State,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
	})
	pendingEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginPoll, pendingRaw)
	var pendingRes pluginapi.AuthLoginPollResponse
	xhxDecodeResult(t, pendingEnv, &pendingRes)
	if pendingRes.Status != pluginapi.AuthLoginStatusPending {
		t.Fatalf("未授权状态期望 pending，实际 %s", pendingRes.Status)
	}
	if exchangeCount.Load() != 0 {
		t.Fatalf("pending 轮询不应请求授权码兑换，实际计数 %d", exchangeCount.Load())
	}
	// 3. 提交回调深链后授权成功并给出 auth_id。
	successRaw := xhxMustJSON(t, pluginapi.AuthLoginPollRequest{
		Provider: providerName,
		State:    startRes.State,
		Host:     pluginapi.HostConfigSummary{AuthDir: dir},
		Metadata: map[string]any{"code": "office-raccoon://auth/callback?code=code-abc"},
	})
	successEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginPoll, successRaw)
	var successRes pluginapi.AuthLoginPollResponse
	xhxDecodeResult(t, successEnv, &successRes)
	if successRes.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("已提交授权码期望 success，实际 %s（%s）", successRes.Status, successRes.Message)
	}
	if successRes.Auth.ID != "uidlogin" || successRes.Auth.Provider != providerName || successRes.Auth.FileName != "shangtang-provider-uidlogin.json" {
		t.Fatalf("登录成功 AuthData 不符合预期: %+v", successRes.Auth)
	}
	if got, _ := successRes.Auth.Metadata["auth_id"].(string); got != "uidlogin" {
		t.Fatalf("登录成功 Metadata auth_id 期望 uidlogin，实际 %q", got)
	}
	var loggedIn storedAuth
	if err := json.Unmarshal(successRes.Auth.StorageJSON, &loggedIn); err != nil {
		t.Fatalf("解码登录成功 StorageJSON 失败: %v", err)
	}
	if loggedIn.AccessToken != loginToken || loggedIn.RefreshToken != "rt-login" || loggedIn.UserID != "uidlogin" || loggedIn.DeviceID != wantDevice || loggedIn.OfficeIdentity != "personal" || loggedIn.ExpiresAt != exp {
		t.Fatalf("登录成功 storedAuth 不符合预期: %+v", loggedIn)
	}
	if exchangeCount.Load() != 1 || userInfoCount.Load() != 2 || iamConfirmCount.Load() != 1 || bindCount.Load() != 1 {
		t.Fatalf("上游调用次数不符合预期: exchange=%d user_info=%d iam_confirm=%d bind=%d", exchangeCount.Load(), userInfoCount.Load(), iamConfirmCount.Load(), bindCount.Load())
	}
	// 4. 一次性 state 成功后不可复用，未知 state 返回 errLoginStateMissing。
	if _, err := handlePollLogin(successRaw); !errorsIs(err, errLoginStateMissing) {
		t.Fatalf("已完成 state 再轮询期望 errLoginStateMissing，实际 %v", err)
	}
	if _, err := handlePollLogin(xhxMustJSON(t, pluginapi.AuthLoginPollRequest{Provider: providerName, State: "no-such-state"})); !errorsIs(err, errLoginStateMissing) {
		t.Fatalf("未知 state 期望 errLoginStateMissing，实际 %v", err)
	}
	// 5. 过期 state 轮询失败且不请求上游。
	pendingLoginStore.put("state-expired-unit", time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour))
	if _, err := handlePollLogin(xhxMustJSON(t, pluginapi.AuthLoginPollRequest{State: "state-expired-unit", Metadata: map[string]any{"code": "code-abc"}})); !errorsIs(err, errLoginStateMissing) {
		t.Fatalf("过期 state 期望 errLoginStateMissing，实际 %v", err)
	}
	if _, ok := pendingLoginStore.get("state-expired-unit"); ok {
		t.Fatalf("过期 state 应被清理")
	}
	if exchangeCount.Load() != 1 {
		t.Fatalf("过期 state 不应请求上游，实际计数 %d", exchangeCount.Load())
	}
	// 6. 授权码失效业务码 200035 返回错误并保留 pending 供换码重试。
	start2Env := xhxCallEnvelope(t, pluginabi.MethodAuthLoginStart, []byte(`{}`))
	var start2 pluginapi.AuthLoginStartResponse
	xhxDecodeResult(t, start2Env, &start2)
	if start2.State == "" || start2.State == startRes.State {
		t.Fatalf("第二次登录 state 不符合预期: %q", start2.State)
	}
	usedEnv := xhxCallEnvelope(t, pluginabi.MethodAuthLoginPoll, xhxMustJSON(t, pluginapi.AuthLoginPollRequest{
		State:    start2.State,
		Metadata: map[string]any{"input": "used-code"},
	}))
	var usedRes pluginapi.AuthLoginPollResponse
	xhxDecodeResult(t, usedEnv, &usedRes)
	if usedRes.Status != pluginapi.AuthLoginStatusError || !strings.Contains(usedRes.Message, "授权码已失效") {
		t.Fatalf("失效授权码期望 error 且提示已失效，实际 %s（%s）", usedRes.Status, usedRes.Message)
	}
	if exchangeCount.Load() != 2 {
		t.Fatalf("失效授权码应发起一次兑换请求，实际计数 %d", exchangeCount.Load())
	}
	if _, ok := pendingLoginStore.get(start2.State); !ok {
		t.Fatalf("兑换失败后应保留 pending state 供换码重试")
	}
	pendingLoginStore.remove(start2.State)
}

// TestHandleRefreshAuthEnvelope 断言 auth.refresh 分派刷新非 IAM 令牌并回传保留顶层键的完整文档。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖宿主 auth.refresh 封包与顶层键保留断言。
func TestHandleRefreshAuthEnvelope(t *testing.T) {
	dir := xhxUseTestAuthDir(t)
	oldExp := time.Now().Add(time.Hour).Unix()
	newExp := time.Now().Add(3 * time.Hour).Unix()
	oldToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-ref",
		"exp": oldExp,
	})
	newToken := xhxBuildTestJWT(t, map[string]any{
		"iss": "https://xiaohuanxiong.com",
		"sub": "uid-ref",
		"exp": newExp,
	})
	var hits atomic.Int32
	xhxUseTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != refreshPath || r.Method != http.MethodPost {
			t.Errorf("刷新请求路径或方法不符合预期: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get(headerAuthorization); got != "" {
			t.Errorf("刷新请求不应携带 Authorization 头，实际 %q", got)
		}
		if got := r.Header.Get(headerOrgCode); got != "" {
			t.Errorf("个人号刷新请求不应携带 X-Org-Code，实际 %q", got)
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body[refreshBodyParam] != "rt-old" {
			t.Errorf("刷新请求体 refresh_token 期望 rt-old，实际 %q", body[refreshBodyParam])
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"` + newToken + `","refresh_token":"rt-new","office_identity":"personal"}}`))
	}))
	rawDoc := xhxMustJSON(t, map[string]any{
		"type":             providerName,
		"provider":         providerName,
		"access_token":     oldToken,
		"refresh_token":    "rt-old",
		"user_id":          "uid-ref",
		"office_identity":  "personal",
		"disabled":         true,
		"note":             "old-note",
		"unknown_top":      "keep",
		"credits_snapshot": map[string]any{"total": 5},
	})
	refreshReq := xhxMustJSON(t, pluginapi.AuthRefreshRequest{
		AuthID:       "uid-ref",
		AuthProvider: providerName,
		StorageJSON:  rawDoc,
		Host:         pluginapi.HostConfigSummary{AuthDir: dir},
	})
	env := xhxCallEnvelope(t, pluginabi.MethodAuthRefresh, refreshReq)
	var res pluginapi.AuthRefreshResponse
	xhxDecodeResult(t, env, &res)
	if hits.Load() != 1 {
		t.Fatalf("刷新请求次数期望 1，实际 %d", hits.Load())
	}
	if res.Auth.Provider != providerName || res.Auth.ID != "" || res.Auth.FileName != "" || !res.Auth.Disabled {
		t.Fatalf("auth.refresh 回传 AuthData 不符合预期: %+v", res.Auth)
	}
	var merged map[string]any
	if err := json.Unmarshal(res.Auth.StorageJSON, &merged); err != nil {
		t.Fatalf("解码 auth.refresh StorageJSON 失败: %v", err)
	}
	if merged["access_token"] != newToken || merged["refresh_token"] != "rt-new" || merged["user_id"] != "uid-ref" || merged["office_identity"] != "personal" {
		t.Fatalf("刷新后凭据字段不符合预期: %s", string(res.Auth.StorageJSON))
	}
	if merged["note"] != "old-note" || merged["unknown_top"] != "keep" || merged["disabled"] != true {
		t.Fatalf("刷新后未保留原有顶层键: %s", string(res.Auth.StorageJSON))
	}
	if merged["device_id"] != deriveDeviceID("uid-ref") {
		t.Fatalf("刷新后 device_id 不符合预期: %#v", merged["device_id"])
	}
	if got, ok := merged["expires_at"].(float64); !ok || int64(got) != newExp {
		t.Fatalf("刷新后 expires_at 期望 %d，实际 %#v", newExp, merged["expires_at"])
	}
	if _, ok := merged["credits_snapshot"]; !ok {
		t.Fatalf("刷新后未保留 credits_snapshot: %s", string(res.Auth.StorageJSON))
	}
}

// TestAuthLoginHelpers 断言授权码提取、设备标识派生、请求头辅助与团队号判定的纯函数行为。
// [参数] t：测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 覆盖 EXT-01 对齐的登录辅助函数断言。
func TestAuthLoginHelpers(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "https://xiaohuanxiong.com/code/authorize?login_source=desktop&code=abc123", want: "abc123"},
		{input: "office-raccoon://auth/callback?authCode=xyz789", want: "xyz789"},
		{input: "prefix authorization_code=def456&state=1", want: "def456"},
		{input: "code=manual-1&x=2", want: "manual-1"},
		{input: "bare-code-1", want: "bare-code-1"},
		{input: "https://xiaohuanxiong.com/code/authorize", want: ""},
		{input: "", want: ""},
		{input: "not a code", want: ""},
	}
	for _, tc := range cases {
		if got := extractAuthorizationCode(tc.input); got != tc.want {
			t.Fatalf("extractAuthorizationCode(%q) 期望 %q，实际 %q", tc.input, tc.want, got)
		}
	}
	sum := sha256.Sum256([]byte(agentHubIdentity + ":uid-fixed"))
	seed := hex.EncodeToString(sum[:])
	wantDevice := seed[0:8] + "-" + seed[8:12] + "-4" + seed[13:16] + "-a" + seed[17:20] + "-" + seed[20:32]
	if got := deriveDeviceID("uid-fixed"); got != wantDevice {
		t.Fatalf("deriveDeviceID 期望 %s，实际 %s", wantDevice, got)
	}
	if got := deriveDeviceID(""); got != deriveDeviceID("anon") {
		t.Fatalf("空 user_id 应使用 anon 命名空间，实际 %s", got)
	}
	if got := accountUIDFromClaims(&jwtClaims{Sub: "s", UID: "u", ID: "i"}); got != "s" {
		t.Fatalf("user_id 应优先取 sub，实际 %q", got)
	}
	if got := accountUIDFromClaims(&jwtClaims{UID: "u", ID: "i"}); got != "u" {
		t.Fatalf("缺少 sub 时应取 uid，实际 %q", got)
	}
	if got := accountUIDFromClaims(&jwtClaims{ID: "i"}); got != "i" {
		t.Fatalf("缺少 sub 与 uid 时应取 id，实际 %q", got)
	}
	if got := accountUIDFromClaims(nil); got != "" {
		t.Fatalf("空声明应返回空串，实际 %q", got)
	}
	if got := sanitizeAlnum("ab-cd 12"); got != "ABXCDX12" {
		t.Fatalf("sanitizeAlnum 不符合预期: %q", got)
	}
	if platformNoArch("windows-x64") != "windows" || platformNoArch("windows-arm64") != "windows" || platformNoArch("windows") != "windows" {
		t.Fatalf("platformNoArch 不符合预期")
	}
	if !isTeam("team-abc") || isTeam("personal") || isTeam("") {
		t.Fatalf("isTeam 判定不符合预期")
	}
	// loopback 授权地址：保留官方固定 appname，追加 desktop_callback=loopback、redirect 与 state。
	state := strings.Repeat("a", 64)
	gotAuthURL := authorizeURL(state)
	parsed, errParse := url.Parse(gotAuthURL)
	if errParse != nil {
		t.Fatalf("authorizeURL 不是合法 URL: %v", errParse)
	}
	q := parsed.Query()
	if parsed.Path != authorizePagePath || q.Get("login_source") != "desktop" || q.Get("appname") != "办公小浣熊客户端" || q.Get("desktop_callback") != "loopback" || q.Get("state") != state {
		t.Fatalf("authorizeURL 参数不符合预期: %s", gotAuthURL)
	}
	redirect := q.Get("redirect")
	if !strings.HasPrefix(redirect, "http://127.0.0.1:") || !strings.HasSuffix(redirect, "/auth/callback") {
		t.Fatalf("authorizeURL redirect 期望本机 loopback 回调地址，实际 %q", redirect)
	}
	if port := loopbackCallbackPort(state); port < 1024 || port > 65535 {
		t.Fatalf("loopback 回调端口超出合法范围: %d", port)
	}
	// 同一 state 必须派生同一端口，保证授权页 redirect 与桥接页提示一致。
	if loopbackRedirectURL(state) != redirect || loopbackCallbackPort(state) != loopbackCallbackPort(strings.TrimSpace(state)) {
		t.Fatalf("loopback 回调地址未按 state 确定性派生: %s vs %s", loopbackRedirectURL(state), redirect)
	}
	// 仍兼容旧客户端深链与 loopback 回调地址的授权码提取。
	if got := extractAuthorizationCode("http://127.0.0.1:49152/auth/callback?code=loopback-code-1&state=" + state); got != "loopback-code-1" {
		t.Fatalf("extractAuthorizationCode 应能从 loopback 回调地址提取授权码，实际 %q", got)
	}
	if got := extractAuthorizationCode("office-raccoon://auth/callback?code=deep-link-code-1&state=" + state); got != "deep-link-code-1" {
		t.Fatalf("extractAuthorizationCode 应继续兼容旧深链，实际 %q", got)
	}
}

// isLowerHex64 判断字符串是否为 64 位小写十六进制（官方授权页 loopback state 校验格式）。
// [参数] s：待校验字符串。
// [返回] bool：满足 ^[a-f0-9]{64}$ 时为 true。
// 最近修改时间：2026-12-22；改动原因：新增 loopback 授权模式测试断言。
func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
