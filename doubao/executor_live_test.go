package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestExecutorLiveNonStream 走完整 executor 非流式链路调用真实命令行。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:40:00；改动原因：模型切换为命令行模型目录别名。
func TestExecutorLiveNonStream(t *testing.T) {
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		t.Skip("设 DOUBAO_LIVE_TEST=1 才执行真实命令行探测")
	}
	raw := liveCLIRequest(t, "doubao/deepseek-v4.1-flash", false, "请只回复你好")
	if raw == nil {
		t.Skip("未设置 DOUBAO_LIVE_PROFILE_DIR，跳过端到端验证")
	}

	out, errRun := executorExecute(raw)
	if errRun != nil {
		t.Fatalf("非流式执行失败：%v", errRun)
	}

	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			Payload []byte `json:"Payload"`
		} `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(out, &env); errUnmarshal != nil {
		t.Fatalf("响应应为合法信封：%v", errUnmarshal)
	}
	if !env.OK {
		t.Fatalf("执行应成功：%s", truncateText(string(out), 300))
	}

	var resp map[string]any
	if errUnmarshal := json.Unmarshal(env.Result.Payload, &resp); errUnmarshal != nil {
		t.Fatalf("Payload 应为 OpenAI JSON：%v", errUnmarshal)
	}
	if resp["object"] != "chat.completion" {
		t.Errorf("object 应为 chat.completion，实际 %v", resp["object"])
	}
	choices, _ := resp["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices 结构错误：%+v", resp["choices"])
	}
	msg, _ := choices[0].(map[string]any)["message"].(map[string]any)
	content, _ := msg["content"].(string)
	if strings.TrimSpace(content) == "" {
		t.Fatal("真实非流式响应应有正文")
	}
	t.Logf("非流式端到端成功：正文长度=%d", len(content))
}

// TestExecutorLiveStreamSync 走完整 executor 流式链路调用真实命令行。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:40:00；改动原因：模型切换为命令行模型目录别名。
func TestExecutorLiveStreamSync(t *testing.T) {
	if os.Getenv("DOUBAO_LIVE_TEST") != "1" {
		t.Skip("设 DOUBAO_LIVE_TEST=1 才执行真实命令行探测")
	}
	raw := liveCLIRequest(t, "doubao/deepseek-v4.1-flash", true, "请只回复你好")
	if raw == nil {
		t.Skip("未设置 DOUBAO_LIVE_PROFILE_DIR，跳过流式端到端验证")
	}

	out, errRun := executorExecuteStream(raw)
	if errRun != nil {
		t.Fatalf("流式执行失败：%v", errRun)
	}

	var env struct {
		Result struct {
			Headers map[string][]string `json:"headers"`
			Chunks  []struct {
				Payload []byte `json:"Payload"`
			} `json:"chunks"`
		} `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(out, &env); errUnmarshal != nil {
		t.Fatalf("响应应为合法信封：%v", errUnmarshal)
	}
	if len(env.Result.Chunks) < 2 {
		t.Fatalf("应至少产生增量帧与终止帧，实际 %d 帧", len(env.Result.Chunks))
	}
	var assembled strings.Builder
	for i, chunk := range env.Result.Chunks {
		var frame map[string]any
		if errUnmarshal := json.Unmarshal(chunk.Payload, &frame); errUnmarshal != nil {
			t.Fatalf("第 %d 帧不是合法 JSON：%v", i, errUnmarshal)
		}
		choices, _ := frame["choices"].([]any)
		if len(choices) != 1 {
			t.Fatalf("第 %d 帧 choices 结构错误：%+v", i, frame)
		}
		delta, _ := choices[0].(map[string]any)["delta"].(map[string]any)
		if c, ok := delta["content"].(string); ok {
			assembled.WriteString(c)
		}
	}
	if strings.TrimSpace(assembled.String()) == "" {
		t.Fatal("流式帧拼接后应有正文")
	}
	t.Logf("流式端到端成功：帧数=%d，拼接正文长度=%d", len(env.Result.Chunks), assembled.Len())
}
