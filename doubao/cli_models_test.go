package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const testCLIModelListJSON = `{"type":"result","subtype":"success","is_error":false,"result":{"type":"model_list","models":[{"id":"9","name":"Auto","is_default":false,"efforts":["low","medium","high"],"default_effort":"medium"},{"id":"person-deepseek-v4-1-flash-261017","name":"DeepSeek V4.1 Flash","is_default":true,"efforts":["low","medium","high","xhigh","max"],"default_effort":"high"},{"id":"seed-2-2-preview","name":"豆包 2.2 Turbo","is_default":false,"efforts":["low","medium","high"],"default_effort":"high"}]}}`

// TestCLIModelsDecodeAndResolve 校验模型目录解析、别名生成与编号解析。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:47:00；改动原因：新增，锁定模型目录解析与别名稳定映射。
func TestCLIModelsDecodeAndResolve(t *testing.T) {
	models, errDecode := decodeModelList([]byte(testCLIModelListJSON))
	if errDecode != nil {
		t.Fatalf("解析模型目录失败：%v", errDecode)
	}
	if len(models) != 3 {
		t.Fatalf("应解析 3 个模型，实际 %d", len(models))
	}
	if models[1].ID != "person-deepseek-v4-1-flash-261017" || models[1].Name != "DeepSeek V4.1 Flash" || !models[1].IsDefault {
		t.Fatalf("模型字段解析不符：%+v", models[1])
	}

	id, ok := resolveModelAlias("doubao/deepseek-v4.1-flash", models)
	if !ok || id != "person-deepseek-v4-1-flash-261017" {
		t.Fatalf("稳定别名应解析到当期编号：id=%q ok=%v", id, ok)
	}
	if idRaw, okRaw := resolveModelAlias("person-deepseek-v4-1-flash-261017", models); !okRaw || idRaw != "person-deepseek-v4-1-flash-261017" {
		t.Fatalf("原始编号应可直接解析：id=%q ok=%v", idRaw, okRaw)
	}
	if _, okMiss := resolveModelAlias("doubao/not-exist", models); okMiss {
		t.Fatal("未收录模型应判未命中")
	}

	renamed := []cliModelEntry{{ID: "person-deepseek-v4-1-flash-270101", Name: "DeepSeek V4.1 Flash"}}
	if idNew, okNew := resolveModelAlias("doubao/deepseek-v4.1-flash", renamed); !okNew || idNew != "person-deepseek-v4-1-flash-270101" {
		t.Fatalf("模型编号升级后别名应解析到新编号：id=%q ok=%v", idNew, okNew)
	}

	infos := modelInfosFromCatalog(models)
	if len(infos) != 3 {
		t.Fatalf("转换宿主模型条目数量不符：%d", len(infos))
	}
	byID := make(map[string]pluginapi.ModelInfo, len(infos))
	for _, info := range infos {
		byID[info.ID] = info
	}
	if info := byID["doubao/auto"]; info.Type != "chat" || info.OwnedBy != providerName || info.Thinking == nil || len(info.Thinking.Levels) != 3 {
		t.Fatalf("Auto 模型条目不符：%+v", info)
	}
}

// TestCLIModelsCacheAndFallback 校验账号缓存、过期刷新与上次成功兜底。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:47:00；改动原因：新增，覆盖缓存 TTL 与失败兜底。
func TestCLIModelsCacheAndFallback(t *testing.T) {
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)

	dir := t.TempDir()
	fixturePath := filepath.Join(dir, "fixture.json")
	if errWrite := os.WriteFile(fixturePath, []byte(testCLIModelListJSON), 0o600); errWrite != nil {
		t.Fatalf("写入模型目录夹具失败：%v", errWrite)
	}
	counterPath := filepath.Join(dir, "counter")
	failFlag := filepath.Join(dir, "fail")
	scriptBody := fmt.Sprintf("printf 'x' >> %s\nif [ -f %s ]; then echo boom >&2; exit 2; fi\ncat %s", counterPath, failFlag, fixturePath)
	script := writeTestCLIScript(t, scriptBody)
	profileDir := filepath.Join(dir, "profile")

	models, errRefresh := refreshModelCatalog(context.Background(), script, profileDir)
	if errRefresh != nil || len(models) != 3 {
		t.Fatalf("首次刷新应成功：models=%d err=%v", len(models), errRefresh)
	}
	if _, errSecond := refreshModelCatalog(context.Background(), script, profileDir); errSecond != nil {
		t.Fatalf("缓存期内刷新不应失败：%v", errSecond)
	}
	counter, errRead := os.ReadFile(counterPath)
	if errRead != nil || string(counter) != "x" {
		t.Fatalf("缓存期内不应重复执行命令：counter=%q err=%v", string(counter), errRead)
	}

	cliModelCacheMu.Lock()
	if entry := cliModelCache[profileDir]; entry != nil {
		entry.expiresAt = time.Now().Add(-time.Second)
	}
	cliModelCacheMu.Unlock()
	if errWrite := os.WriteFile(failFlag, []byte("1"), 0o600); errWrite != nil {
		t.Fatalf("写入失败标记失败：%v", errWrite)
	}
	fallback, errFallback := refreshModelCatalog(context.Background(), script, profileDir)
	if errFallback == nil || !strings.Contains(errFallback.Error(), "上次成功目录") {
		t.Fatalf("过期后刷新失败应返回兜底错误：%v", errFallback)
	}
	if len(fallback) != 3 || fallback[0].ID != "9" {
		t.Fatalf("应返回上次成功的模型目录：%+v", fallback)
	}

	rawStatic, errStatic := modelStatic(nil)
	if errStatic != nil {
		t.Fatalf("有成功目录时 modelStatic 不应报错：%v", errStatic)
	}
	var staticEnv struct {
		OK     bool                    `json:"ok"`
		Result pluginapi.ModelResponse `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(rawStatic, &staticEnv); errUnmarshal != nil || !staticEnv.OK {
		t.Fatalf("modelStatic 信封异常：err=%v ok=%v", errUnmarshal, staticEnv.OK)
	}
	if len(staticEnv.Result.Models) != 3 || staticEnv.Result.Models[0].ID != "doubao/auto" {
		t.Fatalf("modelStatic 应读取命令行模型目录：%+v", staticEnv.Result.Models)
	}
}
