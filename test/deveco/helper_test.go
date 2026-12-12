package main

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

// 测试辅助（2026-12-13）。
//
// 判据：配置切换必须走生产的 loadConfig 入口，不得直接改生产的全局变量。
// 这样测的就是真实生效路径，也不会在生产代码里留下"仅测试可达"的入口。

// setConfigForTest 用生产入口切换配置。
func setConfigForTest(cfg featureConfig) {
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	loadConfig(raw)
}

// resetConfigForTest 恢复出厂默认配置。
func resetConfigForTest() {
	cfgMu.Lock()
	activeCfg = defaultFeatureConfig()
	cfgMu.Unlock()
}

// mustJSON 序列化失败时直接终止测试。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}
