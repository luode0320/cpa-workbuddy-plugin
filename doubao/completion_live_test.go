package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// liveAccountForTest 读取真实命令行账号数据目录并构造测试账号。
//
// 需要设置 DOUBAO_LIVE_TEST=1 与 DOUBAO_LIVE_PROFILE_DIR；未设置时跳过。
// [参数] t: 测试上下文。
// [返回] 账号；未提供环境时返回 nil。
// 最近修改时间：2027-01-01 20:40:00；改动原因：真实链路测试改为命令行账号数据目录。
func liveAccountForTest(t *testing.T) *StoredAuth {
	t.Helper()
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		return nil
	}
	profileDir := strings.TrimSpace(os.Getenv("DOUBAO_LIVE_PROFILE_DIR"))
	if profileDir == "" {
		return nil
	}
	return &StoredAuth{
		Type:       providerName,
		Provider:   providerName,
		AuthID:     "doubao-live0001",
		ProfileDir: profileDir,
		Label:      "真实链路测试",
	}
}

// liveCLIRequest 构造一次命令行执行请求。
// [参数] t: 测试上下文；model: 模型名；stream: 是否流式；prompt: 用户文本。
// [返回] 宿主执行请求 JSON；未提供账号环境时返回 nil。
// 最近修改时间：2027-01-01 20:40:00；改动原因：新增，命令行真实验证共用请求构造。
func liveCLIRequest(t *testing.T, model string, stream bool, prompt string) []byte {
	t.Helper()
	sa := liveAccountForTest(t)
	if sa == nil {
		return nil
	}
	storage, errMarshal := json.Marshal(sa)
	if errMarshal != nil {
		t.Fatalf("序列化账号失败：%v", errMarshal)
	}
	payload, _ := json.Marshal(map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []map[string]any{{"role": "user", "content": prompt}},
	})
	raw, errMarshal := json.Marshal(pluginapi.ExecutorRequest{
		AuthID:          sa.AuthID,
		AuthProvider:    providerName,
		Model:           model,
		Format:          "openai",
		SourceFormat:    "openai",
		Stream:          stream,
		Payload:         payload,
		OriginalRequest: payload,
		StorageJSON:     storage,
	})
	if errMarshal != nil {
		t.Fatalf("序列化执行请求失败：%v", errMarshal)
	}
	return raw
}

// TestCompletionLiveTextSmoke 用真实命令行账号跑通一轮非流式对话。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:40:00；改动原因：改为命令行真实对话冒烟。
func TestCompletionLiveTextSmoke(t *testing.T) {
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		t.Skip("设 DOUBAO_LIVE_TEST=1 才执行真实命令行探测")
	}
	raw := liveCLIRequest(t, "doubao/deepseek-v4.1-flash", false, "1+1=？请只回复数字")
	if raw == nil {
		t.Skip("未设置 DOUBAO_LIVE_PROFILE_DIR，跳过真实链路冒烟")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	done := make(chan struct{})
	var out []byte
	var errRun error
	go func() {
		defer close(done)
		out, errRun = executorExecute(raw)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("真实命令行执行超时")
	}
	if errRun != nil {
		t.Fatalf("真实对话失败：%v", errRun)
	}
	if !strings.Contains(string(out), `"ok":true`) && !strings.Contains(string(out), `"OK":true`) {
		t.Fatalf("真实对话响应异常：%s", truncateText(string(out), 300))
	}
}

// TestCompletionLiveStreamDeltas 用真实命令行账号验证流式增量。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:40:00；改动原因：改为命令行流式冒烟。
func TestCompletionLiveStreamDeltas(t *testing.T) {
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		t.Skip("设 DOUBAO_LIVE_TEST=1 才执行真实命令行探测")
	}
	raw := liveCLIRequest(t, "doubao/deepseek-v4.1-flash", true, "请用一句话介绍你自己")
	if raw == nil {
		t.Skip("未设置 DOUBAO_LIVE_PROFILE_DIR，跳过流式冒烟")
	}
	out, errRun := executorExecuteStream(raw)
	if errRun != nil {
		t.Fatalf("真实流式对话失败：%v", errRun)
	}
	if !strings.Contains(string(out), `"chunks"`) {
		t.Fatalf("流式响应应返回分块：%s", truncateText(string(out), 300))
	}
}

// TestCompletionLiveReplyNotTruncated 校验真实命令行回复完整包含指定数字。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:40:00；改动原因：改为命令行完整性验证。
func TestCompletionLiveReplyNotTruncated(t *testing.T) {
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		t.Skip("设 DOUBAO_LIVE_TEST=1 才执行真实命令行探测")
	}
	raw := liveCLIRequest(t, "doubao/deepseek-v4.1-flash", false, "请只输出 1 到 5 这五个数字，用空格分隔，不要任何其他文字")
	if raw == nil {
		t.Skip("未设置 DOUBAO_LIVE_PROFILE_DIR，跳过完整性验证")
	}
	out, errRun := executorExecute(raw)
	if errRun != nil {
		t.Fatalf("真实对话失败：%v", errRun)
	}
	for _, digit := range []string{"1", "2", "3", "4", "5"} {
		if !strings.Contains(string(out), digit) {
			t.Fatalf("回复缺少数字 %s：%s", digit, truncateText(string(out), 300))
		}
	}
}

// TestCLILive 按计划 TEST-11 入口执行真实命令行非流式与流式测试。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:55:00；改动原因：新增，补齐计划约定测试入口并复用已有真实链路用例。
func TestCLILive(t *testing.T) {
	if liveAccountForTest(t) == nil {
		t.Skip("设 DOUBAO_LIVE_TEST=1 与 DOUBAO_LIVE_PROFILE_DIR 后执行真实命令行测试")
	}
	t.Run("text", TestCompletionLiveTextSmoke)
	t.Run("stream", TestCompletionLiveStreamDeltas)
}

// TestCLIMultiAccount 按计划 TEST-12 入口校验两个独立账号数据目录的模型目录与并发请求。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-02 00:55:00；改动原因：新增，覆盖双账号独立数据目录模型目录与并发文本请求断言。
func TestCLIMultiAccount(t *testing.T) {
	if liveAccountForTest(t) == nil {
		t.Skip("设 DOUBAO_LIVE_TEST=1 与 DOUBAO_LIVE_PROFILE_DIR 后执行真实命令行多账号测试")
	}
	profiles := []string{
		strings.TrimSpace(os.Getenv("DOUBAO_LIVE_PROFILE_DIR")),
		strings.TrimSpace(os.Getenv("DOUBAO_LIVE_PROFILE_DIR_2")),
	}
	if profiles[0] == "" || profiles[1] == "" {
		t.Skip("需同时设置 DOUBAO_LIVE_PROFILE_DIR 与 DOUBAO_LIVE_PROFILE_DIR_2")
	}
	var wg sync.WaitGroup
	errs := make([]error, len(profiles))
	contents := make([]string, len(profiles))
	for i, profile := range profiles {
		wg.Add(1)
		go func(i int, profile string) {
			defer wg.Done()
			binaryPath, errLocate := locateCLIBinary(currentConfig())
			if errLocate != nil {
				errs[i] = errLocate
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			catalog, errCatalog := refreshModelCatalog(ctx, binaryPath, profile)
			cancel()
			if errCatalog != nil || len(catalog) == 0 {
				errs[i] = fmt.Errorf("模型目录不可用：%v", errCatalog)
				return
			}
			sa := &StoredAuth{
				Type:       providerName,
				Provider:   providerName,
				AuthID:     fmt.Sprintf("doubao-multi%02d", i+1),
				ProfileDir: profile,
				Label:      "多账号真实测试",
			}
			storage, errMarshal := json.Marshal(sa)
			if errMarshal != nil {
				errs[i] = errMarshal
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"model":    "doubao/deepseek-v4.1-flash",
				"stream":   false,
				"messages": []map[string]any{{"role": "user", "content": "请只回复你好"}},
			})
			rawReq, _ := json.Marshal(pluginapi.ExecutorRequest{
				AuthID:          sa.AuthID,
				AuthProvider:    providerName,
				Model:           "doubao/deepseek-v4.1-flash",
				Format:          "openai",
				SourceFormat:    "openai",
				Payload:         payload,
				OriginalRequest: payload,
				StorageJSON:     storage,
			})
			out, errExecute := executorExecute(rawReq)
			if errExecute != nil {
				errs[i] = errExecute
				return
			}
			var env struct {
				OK     bool `json:"ok"`
				Result struct {
					Payload []byte `json:"Payload"`
				} `json:"result"`
			}
			if errUnmarshal := json.Unmarshal(out, &env); errUnmarshal != nil || !env.OK {
				errs[i] = fmt.Errorf("响应信封异常")
				return
			}
			var resp map[string]any
			if errUnmarshal := json.Unmarshal(env.Result.Payload, &resp); errUnmarshal != nil {
				errs[i] = fmt.Errorf("响应载荷解析失败")
				return
			}
			choices, _ := resp["choices"].([]any)
			if len(choices) == 0 {
				errs[i] = fmt.Errorf("响应缺少 choices")
				return
			}
			first, _ := choices[0].(map[string]any)
			msg, _ := first["message"].(map[string]any)
			content, _ := msg["content"].(string)
			if strings.TrimSpace(content) == "" {
				errs[i] = fmt.Errorf("响应正文为空")
				return
			}
			contents[i] = content
		}(i, profile)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("账号 %d 并发请求失败：%v", i+1, err)
		}
	}
	for i, content := range contents {
		t.Logf("账号 %d 并发正文长度=%d", i+1, len([]rune(content)))
	}
}
