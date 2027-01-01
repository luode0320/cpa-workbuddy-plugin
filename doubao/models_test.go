package main

import (
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// seedCLIModelCatalogue 把固定模型目录写入命令行缓存，供模型入口测试使用。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:50:00；改动原因：模型入口测试改为注入命令行模型目录。
func seedCLIModelCatalogue(t *testing.T) {
	t.Helper()
	catalog, errDecode := decodeModelList([]byte(testCLIModelListJSON))
	if errDecode != nil {
		t.Fatalf("解析模型目录夹具失败：%v", errDecode)
	}
	resetCLIModelCache()
	cliModelCacheMu.Lock()
	cliLastModelCatalog = catalog
	cliModelCacheMu.Unlock()
	t.Cleanup(resetCLIModelCache)
}

// TestNormalizeModelName 校验模型名归一化口径。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，模型名归一化回归。
func TestNormalizeModelName(t *testing.T) {
	cases := map[string]string{
		"doubao/deepseek-v4.1-flash": "deepseek-v4.1-flash",
		"  doubao/auto:latest  ":     "auto",
		"plain-model":                "plain-model",
	}
	for input, want := range cases {
		if got := normalizeModelName(input); got != want {
			t.Errorf("normalizeModelName(%q) = %q，期望 %q", input, got, want)
		}
	}
}

// TestModelStaticFromCLICatalogue 校验静态模型目录来自命令行成功目录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:50:00；改动原因：旧静态目录断言改写为命令行模型目录断言。
func TestModelStaticFromCLICatalogue(t *testing.T) {
	seedCLIModelCatalogue(t)
	raw, errStatic := modelStatic(nil)
	if errStatic != nil {
		t.Fatalf("modelStatic 不应报错：%v", errStatic)
	}
	var env struct {
		OK     bool                    `json:"ok"`
		Result pluginapi.ModelResponse `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		t.Fatalf("modelStatic 信封异常：err=%v ok=%v", errUnmarshal, env.OK)
	}
	if len(env.Result.Models) != 3 || env.Result.Models[0].ID != "doubao/auto" {
		t.Fatalf("静态目录模型不符：%+v", env.Result.Models)
	}
	if env.Result.Models[0].Thinking == nil || len(env.Result.Models[0].Thinking.Levels) != 3 {
		t.Fatalf("模型思考档位应来自命令行目录：%+v", env.Result.Models[0])
	}
}

// TestModelForAuthRefreshesCLICatalogue 校验按账号模型入口会刷新命令行目录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:50:00；改动原因：模型按账号查询接入命令行目录刷新。
func TestModelForAuthRefreshesCLICatalogue(t *testing.T) {
	fixture := newCLITestFixture(t)
	applyCLITestConfig(t, fixture.script, t.TempDir())
	storage, _ := json.Marshal(StoredAuth{AuthID: "doubao-modeldir01", ProfileDir: fixture.profileDir})
	req, _ := json.Marshal(pluginapi.AuthModelRequest{
		AuthID:      "doubao-modeldir01",
		StorageJSON: storage,
	})
	raw, errModel := modelForAuth(req)
	if errModel != nil {
		t.Fatalf("modelForAuth 不应报错：%v", errModel)
	}
	var env struct {
		OK     bool                    `json:"ok"`
		Result pluginapi.ModelResponse `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		t.Fatalf("modelForAuth 信封异常：err=%v ok=%v", errUnmarshal, env.OK)
	}
	if len(env.Result.Models) != 3 {
		t.Fatalf("按账号目录应返回 3 个模型，实际 %d", len(env.Result.Models))
	}
}

// TestFilterExcludedModels 校验宿主排除项会从静态目录剔除同名模型。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：保留排除语义回归并改用命令行模型夹具。
func TestFilterExcludedModels(t *testing.T) {
	seedCLIModelCatalogue(t)
	models := cliCatalogueModels()
	filtered := filterExcludedModels(models, pluginapi.HostConfigSummary{
		ExcludedModels: map[string][]string{providerName: {"doubao/auto"}},
	})
	if len(filtered) != 2 {
		t.Fatalf("应过滤掉 doubao/auto，剩余 2 个，实际 %d", len(filtered))
	}
	for _, model := range filtered {
		if model.ID == "doubao/auto" {
			t.Fatal("doubao/auto 应被排除")
		}
	}
}
