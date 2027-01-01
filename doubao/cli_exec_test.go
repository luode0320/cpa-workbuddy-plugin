package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// cliTestEnvelope 是执行器响应的最小解析结构。
type cliTestEnvelope struct {
	OK     bool `json:"ok"`
	Result struct {
		Payload []byte              `json:"Payload"`
		Headers map[string][]string `json:"headers"`
		Chunks  []struct {
			Payload []byte `json:"Payload"`
		} `json:"chunks"`
	} `json:"result"`
}

// cliTestFixture 是执行器测试共用的脚本、日志与账号数据目录。
type cliTestFixture struct {
	script     string
	logPath    string
	promptPath string
	profileDir string
}

// newCLITestFixture 创建可处理模型目录与一次性对话的测试命令行程序。
// [参数] t: 测试上下文。
// [返回] 测试夹具。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，覆盖三协议执行器的真实子进程路径。
func newCLITestFixture(t *testing.T) cliTestFixture {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli.log")
	promptPath := filepath.Join(dir, "prompt.txt")
	profileDir := filepath.Join(dir, "profile")
	body := `if [ "$1" = "model" ] && [ "$2" = "list" ]; then
cat <<'JSON'
` + testCLIModelListJSON + `
JSON
exit 0
fi
printf 'args=%s|env=%s|empty=%s\n' "$*" "$XDG_DATA_HOME" "$( [ -z "$(ls -A "$2" 2>/dev/null)" ] && printf yes || printf no )" >> "$TEST_DOUBAO_CLI_LOG"
cat > "$TEST_DOUBAO_CLI_PROMPT"
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-cli"}'
printf '%s\n' '{"type":"stream_event","session_id":"sess-cli","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先想"}}}'
printf '%s\n' '{"type":"stream_event","session_id":"sess-cli","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"答案"}}}'
printf '%s\n' '{"type":"stream_event","session_id":"sess-cli","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"是二"}}}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-cli","result":{"type":"text","content":"答案是二"}}'`
	script := writeTestCLIScript(t, body)
	t.Setenv("TEST_DOUBAO_CLI_LOG", logPath)
	t.Setenv("TEST_DOUBAO_CLI_PROMPT", promptPath)
	return cliTestFixture{script: script, logPath: logPath, promptPath: promptPath, profileDir: profileDir}
}

// applyCLITestConfig 把命令行测试配置写入全局配置并在用例结束后恢复。
// [参数] t: 测试上下文；script: 命令行程序路径；workdir: 工作目录根。
// [返回] 无。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，隔离测试配置并固定推理强度。
func applyCLITestConfig(t *testing.T, script, workdir string) {
	t.Helper()
	saved, _ := activeConfig.Load().(Config)
	cfg := defaultConfig()
	cfg.CLIPath = script
	cfg.CLIWorkdir = workdir
	cfg.DefaultEffort = "low"
	activeConfig.Store(cfg)
	t.Cleanup(func() { activeConfig.Store(saved) })
	resetCLIModelCache()
	t.Cleanup(resetCLIModelCache)
}

// cliTestStorage 构造命令行账号凭据快照。
// [参数] t: 测试上下文；profileDir: 账号数据目录。
// [返回] 凭据 JSON。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，供执行请求携带新结构账号。
func cliTestStorage(t *testing.T, profileDir string) []byte {
	t.Helper()
	storage, errMarshal := json.Marshal(StoredAuth{AuthID: "doubao-cli-test01", ProfileDir: profileDir})
	if errMarshal != nil {
		t.Fatalf("序列化账号失败：%v", errMarshal)
	}
	return storage
}

// cliTestRequest 构造一次宿主执行请求 JSON。
// [参数] t: 测试上下文；format: 客户端格式；payload: 请求体；storage: 账号快照；streamID: 流标识。
// [返回] 请求 JSON。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，统一构造三协议执行请求。
func cliTestRequest(t *testing.T, format, payload string, storage []byte, streamID string) []byte {
	t.Helper()
	req := pluginapi.ExecutorRequest{
		AuthID:          "doubao-cli-test01",
		StorageJSON:     storage,
		Model:           "doubao/deepseek-v4.1-flash",
		Format:          format,
		SourceFormat:    format,
		Stream:          strings.Contains(payload, `"stream":true`),
		Payload:         []byte(payload),
		OriginalRequest: []byte(payload),
	}
	raw, errMarshal := json.Marshal(req)
	if errMarshal != nil {
		t.Fatalf("序列化执行请求失败：%v", errMarshal)
	}
	if streamID != "" {
		var doc map[string]any
		if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
			t.Fatalf("解析执行请求失败：%v", errUnmarshal)
		}
		doc["stream_id"] = streamID
		raw, errMarshal = json.Marshal(doc)
		if errMarshal != nil {
			t.Fatalf("补写流标识失败：%v", errMarshal)
		}
	}
	return raw
}

// decodeCLIEnvelope 解析执行器响应信封。
// [参数] t: 测试上下文；raw: 响应字节。
// [返回] 解析结果。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，统一断言信封成功。
func decodeCLIEnvelope(t *testing.T, raw []byte) cliTestEnvelope {
	t.Helper()
	var env cliTestEnvelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		t.Fatalf("响应应为合法信封：%v；原文：%s", errUnmarshal, string(raw))
	}
	if !env.OK {
		t.Fatalf("执行应成功：%s", string(raw))
	}
	return env
}

// TestStreamJSONEventOrder 校验 stream-json 的思考、文本与终局顺序。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，命中 TEST-02 事件顺序口径。
func TestStreamJSONEventOrder(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"stream_event","session_id":"sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先想"}}}`,
		`{"type":"stream_event","session_id":"sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"答案"}}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"sess-1","result":{"type":"text","content":"答案"}}`,
	}, "\n")
	var kinds []string
	result, errParse := parseStreamJSON(strings.NewReader(input), 4096, func(ev parsedStreamEvent) {
		kinds = append(kinds, ev.Kind)
	})
	if errParse != nil {
		t.Fatalf("解析事件失败：%v", errParse)
	}
	if result.Thinking != "先想" || result.Text != "答案" || result.FinalText != "答案" {
		t.Fatalf("聚合结果不符：%+v", result)
	}
	if len(kinds) != 3 || kinds[0] != "thinking" || kinds[1] != "text" || kinds[2] != "result" {
		t.Fatalf("事件顺序不符：%v", kinds)
	}
}

// TestPromptLimitCLIBudget 校验命令行路径提示词沿用上游字符上限与裁剪。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:12:00；改动原因：新增，覆盖 TEST-09 上限口径。
func TestPromptLimitCLIBudget(t *testing.T) {
	raw := buildHistoryMessages(200, 8, "SYS-CLI-HEAD\n"+strings.Repeat("系统说明。", 9000), 240, map[int]string{100: "MID-FACT-CLI"}, "LATEST-CLI-MARK")
	if utf8.RuneCountInString(string(raw)) <= promptCharLimit {
		t.Fatalf("用例前提不成立：原始请求仅 %d 字符", utf8.RuneCountInString(string(raw)))
	}
	got, errPrompt := buildPromptWithReserve(raw, 0)
	if errPrompt != nil {
		t.Fatalf("提示词构建失败：%v", errPrompt)
	}
	if limit := utf8.RuneCountInString(got); limit > promptCharLimit {
		t.Fatalf("提示词 %d 字符超出上限 %d", limit, promptCharLimit)
	}
	for _, want := range []string{"SYS-CLI-HEAD", "MID-FACT-CLI", "LATEST-CLI-MARK"} {
		if !strings.Contains(got, want) {
			t.Fatalf("提示词缺少 %q", want)
		}
	}
}

// TestExecutorCLIThreeProtocols 校验三协议非流式与流式执行与参数隔离。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 19:05:00；改动原因：新增，覆盖 AC-08 三协议入口、思考文本顺序与结束原因。
func TestExecutorCLIThreeProtocols(t *testing.T) {
	protocols := []struct {
		name       string
		format     string
		payload    string
		streamBody string
		streamMark string
	}{
		{
			name:       "openai",
			format:     "openai",
			payload:    `{"model":"doubao/deepseek-v4.1-flash","messages":[{"role":"user","content":"请回答"}]}`,
			streamBody: `{"model":"doubao/deepseek-v4.1-flash","stream":true,"messages":[{"role":"user","content":"请回答"}]}`,
			streamMark: `"finish_reason":"stop"`,
		},
		{
			name:       "claude",
			format:     "claude",
			payload:    `{"model":"doubao/deepseek-v4.1-flash","max_tokens":512,"messages":[{"role":"user","content":"请回答"}]}`,
			streamBody: `{"model":"doubao/deepseek-v4.1-flash","stream":true,"max_tokens":512,"messages":[{"role":"user","content":"请回答"}]}`,
			streamMark: "message_stop",
		},
		{
			name:       "responses",
			format:     "openai-response",
			payload:    `{"model":"doubao/deepseek-v4.1-flash","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"请回答"}]}]}`,
			streamBody: `{"model":"doubao/deepseek-v4.1-flash","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"请回答"}]}]}`,
			streamMark: "response.completed",
		},
	}
	for _, proto := range protocols {
		t.Run(proto.name, func(t *testing.T) {
			fixture := newCLITestFixture(t)
			applyCLITestConfig(t, fixture.script, filepath.Join(t.TempDir(), "workspaces"))
			storage := cliTestStorage(t, fixture.profileDir)

			raw := cliTestRequest(t, proto.format, proto.payload, storage, "")
			nonStreamOut, errNonStream := executorExecute(raw)
			if errNonStream != nil {
				t.Fatalf("非流式执行失败：%v", errNonStream)
			}
			env := decodeCLIEnvelope(t, nonStreamOut)
			if !strings.Contains(string(env.Result.Payload), "答案是二") {
				t.Fatalf("非流式响应缺少回复文本：%s", string(env.Result.Payload))
			}
			if !strings.Contains(string(env.Result.Payload), "先想") {
				t.Fatalf("非流式响应缺少思考内容：%s", string(env.Result.Payload))
			}

			streamRaw := cliTestRequest(t, proto.format, proto.streamBody, storage, "")
			streamOut, errStream := executorExecuteStream(streamRaw)
			if errStream != nil {
				t.Fatalf("流式执行失败：%v", errStream)
			}
			streamEnv := decodeCLIEnvelope(t, streamOut)
			if len(streamEnv.Result.Headers["Content-Type"]) == 0 || streamEnv.Result.Headers["Content-Type"][0] != "text/event-stream" {
				t.Fatalf("响应头应为 SSE：%+v", streamEnv.Result.Headers)
			}
			if len(streamEnv.Result.Chunks) < 2 {
				t.Fatalf("流式应产生增量与终止帧，实际 %d 帧", len(streamEnv.Result.Chunks))
			}
			var joined strings.Builder
			for _, chunk := range streamEnv.Result.Chunks {
				joined.Write(chunk.Payload)
			}
			streamText := joined.String()
			if !strings.Contains(streamText, "答案") || !strings.Contains(streamText, proto.streamMark) {
				t.Fatalf("流式分块缺少文本或结束标记：%s", streamText)
			}
			if proto.format == "openai" {
				thinkingIndex, textIndex, stopAt := -1, -1, -1
				for i, chunk := range streamEnv.Result.Chunks {
					payload := string(chunk.Payload)
					if strings.Contains(payload, "reasoning_content") && thinkingIndex < 0 {
						thinkingIndex = i
					}
					if strings.Contains(payload, `"content":"答案"`) && textIndex < 0 {
						textIndex = i
					}
					if strings.Contains(payload, `"finish_reason":"stop"`) {
						stopAt = i
					}
				}
				if thinkingIndex < 0 || textIndex < 0 || thinkingIndex >= textIndex {
					t.Fatalf("流式分块应先生成思考再生成文本：thinking=%d text=%d", thinkingIndex, textIndex)
				}
				if stopAt != len(streamEnv.Result.Chunks)-1 {
					t.Fatalf("终止帧应位于末尾：stop=%d total=%d", stopAt, len(streamEnv.Result.Chunks))
				}
				if !strings.Contains(string(streamEnv.Result.Chunks[thinkingIndex].Payload), `"role":"assistant"`) {
					t.Fatalf("首个思考帧应带 role=assistant：%s", string(streamEnv.Result.Chunks[thinkingIndex].Payload))
				}
			}
			if proto.format != "openai" && !strings.Contains(streamText, "先想") {
				t.Fatalf("跨格式流缺少思考内容：%s", streamText)
			}
			if proto.format != "openai" {
				if strings.Index(streamText, "先想") > strings.Index(streamText, "答案") {
					t.Fatalf("跨格式流应保持思考在文本之前：%s", streamText)
				}
			}
			if proto.format == "openai-response" && !strings.Contains(streamText, "reasoning") {
				t.Fatalf("Responses 流应输出思考字段：%s", streamText)
			}

			logRaw, errLog := os.ReadFile(fixture.logPath)
			if errLog != nil {
				t.Fatalf("读取命令行调用日志失败：%v", errLog)
			}
			logText := string(logRaw)
			for _, want := range []string{
				"--model person-deepseek-v4-1-flash-261017",
				"--permission-mode ask_always",
				"--output-format stream-json",
				"--effort low",
				"empty=yes",
				"env=" + fixture.profileDir,
			} {
				if !strings.Contains(logText, want) {
					t.Fatalf("命令行调用日志缺少 %q：%s", want, logText)
				}
			}
			if strings.Count(logText, "--model person-deepseek-v4-1-flash-261017") != 2 {
				t.Fatalf("非流式与流式各应调用一次命令行：%s", logText)
			}
			promptRaw, errRead := os.ReadFile(fixture.promptPath)
			if errRead != nil {
				t.Fatalf("读取提示词日志失败：%v", errRead)
			}
			if strings.TrimSpace(string(promptRaw)) != "请回答" {
				t.Fatalf("标准输入提示词不符：%q", string(promptRaw))
			}
		})
	}
}
