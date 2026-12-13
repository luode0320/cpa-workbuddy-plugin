package main

import (
	"strings"
	"testing"
	"time"
)

// 配置与模型发现（2026-12-13）。
//
// 判据：配置访问器在留空时必须回到出厂默认，且畸形值不能放大成
// 高频打上游或永久不缓存。

// TestConfigAccessorsUseDefaults 验证空配置回到默认值。
func TestConfigAccessorsUseDefaults(t *testing.T) {
	cfg := featureConfig{}
	if got := cfg.upstreamBase(); got != defaultUpstreamBase {
		t.Errorf("upstreamBase = %q, want %q", got, defaultUpstreamBase)
	}
	if got := cfg.appID(); got != defaultAppID {
		t.Errorf("appID = %q, want %q", got, defaultAppID)
	}
	if got := cfg.clientVersion(); got != defaultClientVersion {
		t.Errorf("clientVersion = %q, want %q", got, defaultClientVersion)
	}
	if got := cfg.callbackBindHost(); got != defaultCallbackBindHost {
		t.Errorf("callbackBindHost = %q, want %q", got, defaultCallbackBindHost)
	}
	if got := cfg.callbackPort(); got != 0 {
		t.Errorf("callbackPort = %d, want 0", got)
	}
	if got := cfg.userAgent(); got != defaultUserAgent {
		t.Errorf("userAgent = %q, want the built-in UA", got)
	}
}

// TestUpstreamBaseStripsTrailingSlash 验证尾部斜杠被去掉。
// 拼接上游路径时双斜杠会让部分网关 404。
func TestUpstreamBaseStripsTrailingSlash(t *testing.T) {
	cfg := featureConfig{UpstreamBase: "https://example.com/"}
	if got := cfg.upstreamBase(); got != "https://example.com" {
		t.Errorf("upstreamBase = %q, want no trailing slash", got)
	}
}

// TestRefreshIntervalHasFloor 验证续期间隔有下限。
// 高频打上游会被网关限流，凭据也会掉出刷新堆。
func TestRefreshIntervalHasFloor(t *testing.T) {
	low := 10
	cfg := featureConfig{RefreshIntervalSecs: &low}
	if got := cfg.refreshIntervalSeconds(); got != minRefreshIntervalSecs {
		t.Errorf("refreshIntervalSeconds = %d, want %d", got, minRefreshIntervalSecs)
	}
	high := 3600
	cfg2 := featureConfig{RefreshIntervalSecs: &high}
	if got := cfg2.refreshIntervalSeconds(); got != 3600 {
		t.Errorf("refreshIntervalSeconds = %d, want 3600", got)
	}
}

// TestModelCacheSecondsAllowsZero 验证缓存时长允许 0。
// 0 表示每次回源，是合法的运维选择。
func TestModelCacheSecondsAllowsZero(t *testing.T) {
	zero := 0
	cfg := featureConfig{ModelCacheSecs: &zero}
	if got := cfg.modelCacheSeconds(); got != 0 {
		t.Errorf("modelCacheSeconds = %d, want 0", got)
	}
	negative := -5
	cfg2 := featureConfig{ModelCacheSecs: &negative}
	if got := cfg2.modelCacheSeconds(); got != 0 {
		t.Errorf("modelCacheSeconds = %d, want 0 for negative", got)
	}
}

// TestRequestTimeoutFallback 验证超时的兜底。
func TestRequestTimeoutFallback(t *testing.T) {
	cfg := featureConfig{}
	if got := cfg.requestTimeout(); got != defaultRequestTimeoutSecs*time.Second {
		t.Errorf("requestTimeout = %v, want default", got)
	}
	zero := 0
	cfg2 := featureConfig{RequestTimeoutSecs: &zero}
	if got := cfg2.requestTimeout(); got != defaultRequestTimeoutSecs*time.Second {
		t.Errorf("requestTimeout = %v, want default for zero", got)
	}
}

// TestModelExcludedExactAndPrefix 验证排除规则的精确与前缀两种形态。
func TestModelExcludedExactAndPrefix(t *testing.T) {
	setConfigForTest(featureConfig{ExcludeModels: []string{"GLM-5.3", "Qwen*"}})
	defer resetConfigForTest()
	if !modelExcluded("GLM-5.3") {
		t.Error("exact rule must exclude")
	}
	if !modelExcluded("glm-5.3") {
		t.Error("exclusion must be case-insensitive")
	}
	if !modelExcluded("Qwen3_5_397B") {
		t.Error("prefix rule must exclude")
	}
	if modelExcluded("DeepSeek-V4.1-Flash-1017") {
		t.Error("unlisted model must not be excluded")
	}
	if modelExcluded("") {
		t.Error("empty model must not be excluded")
	}
}

// TestSpecFromEntryDoesNotGuessMissingLimits 验证上游缺字段时不猜值。
func TestSpecFromEntryDoesNotGuessMissingLimits(t *testing.T) {
	spec := specFromEntry(modelConfigEntry{ModelID: "M-1"})
	if spec.modelID != "M-1" {
		t.Errorf("modelID = %q, want M-1", spec.modelID)
	}
	if spec.contextLength != 0 {
		t.Errorf("contextLength = %d, want 0 for an unknown limit", spec.contextLength)
	}
	if spec.outputLimit != 0 {
		t.Errorf("outputLimit = %d, want 0 for an unknown limit", spec.outputLimit)
	}
	empty := specFromEntry(modelConfigEntry{})
	if empty.modelID != "" {
		t.Errorf("modelID = %q, want empty", empty.modelID)
	}
}

// TestDedupeSpecsKeepsFirstOrder 验证去重保持首次出现顺序。
func TestDedupeSpecsKeepsFirstOrder(t *testing.T) {
	in := []modelSpec{
		{modelID: "A", displayName: "A"},
		{modelID: "B", displayName: "B"},
		{modelID: "A", displayName: "A-dup"},
	}
	out := dedupeSpecs(in)
	if len(out) != 2 {
		t.Fatalf("len = %d, want 2", len(out))
	}
	if out[0].modelID != "A" || out[1].modelID != "B" {
		t.Errorf("order = %v, want A then B", out)
	}
	if out[0].displayName != "A" {
		t.Errorf("first occurrence must win: %q", out[0].displayName)
	}
}

// TestToModelInfosSkipsExcluded 验证被排除的模型不出现在宿主清单里。
func TestToModelInfosSkipsExcluded(t *testing.T) {
	setConfigForTest(featureConfig{ExcludeModels: []string{"GLM-5.3"}})
	defer resetConfigForTest()
	infos := toModelInfos([]modelSpec{
		{modelID: "GLM-5.3", displayName: "GLM"},
		{modelID: "KEEP-ME", displayName: "Keep"},
	})
	if len(infos) != 1 {
		t.Fatalf("len = %d, want 1", len(infos))
	}
	if infos[0].ID != "KEEP-ME" {
		t.Errorf("id = %q, want KEEP-ME", infos[0].ID)
	}
	if infos[0].OwnedBy != providerName {
		t.Errorf("ownedBy = %q, want %q", infos[0].OwnedBy, providerName)
	}
}

// TestStaticModelsCoverRealUpstream 验证兜底表覆盖实测存在的模型。
// 兜底表漏掉真实模型，宿主会把它判成不可选。
func TestStaticModelsCoverRealUpstream(t *testing.T) {
	want := map[string]bool{
		"DeepSeek-V4.1-Flash-1017":      false,
		"GLM-5.3":                       false,
		"Qwen3_5_397B_A17B_w8a8_single": false,
	}
	for _, spec := range staticModels {
		if _, ok := want[spec.modelID]; ok {
			want[spec.modelID] = true
		}
	}
	for id, found := range want {
		if !found {
			t.Errorf("static fallback table missing %q", id)
		}
	}
}

// TestAccountKeyNormalizes 验证缓存键归一化。
func TestAccountKeyNormalizes(t *testing.T) {
	if got := accountKey(&storedAuth{Account: storedAccount{UID: "  U-1 "}}); got != "u-1" {
		t.Errorf("accountKey = %q, want u-1", got)
	}
	if got := accountKey(nil); got != "default" {
		t.Errorf("accountKey(nil) = %q, want default", got)
	}
	if got := accountKey(&storedAuth{}); got != "default" {
		t.Errorf("accountKey(empty) = %q, want default", got)
	}
}

// TestCheckAuthFileNameRejectsForeign 验证落盘文件名必须属于本插件。
// 前缀写错会污染其它 provider 的凭据命名空间。
func TestCheckAuthFileNameRejectsForeign(t *testing.T) {
	if err := checkAuthFileName(authFilePrefix + "u-1.json"); err != nil {
		t.Errorf("valid name rejected: %v", err)
	}
	for _, bad := range []string{"workbuddy-x.json", "deveco-u-1.txt", "deveco/../x.json", "deveco-x.json/../y"} {
		if err := checkAuthFileName(bad); err == nil {
			t.Errorf("want error for %q, got nil", bad)
		}
	}
}

// TestFingerprintDoesNotLeakSecret 验证指纹不回显原值。
// 日志与错误信息里只允许出现指纹。
func TestFingerprintDoesNotLeakSecret(t *testing.T) {
	secret := "super-secret-token-value"
	fp := fingerprint(secret)
	if strings.Contains(fp, secret) {
		t.Error("fingerprint leaked the secret")
	}
	if len(fp) != 12 {
		t.Errorf("fingerprint length = %d, want 12", len(fp))
	}
	if fingerprint("") != "<empty>" {
		t.Error("empty fingerprint must be marked")
	}
}
