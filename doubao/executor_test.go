package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestBuildPromptSingleUser 校验单条用户消息不做包装。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，最常见形态锁定。
func TestBuildPromptSingleUser(t *testing.T) {
	raw := json.RawMessage(`[{"role":"user","content":"1+1=?"}]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if got != "1+1=?" {
		t.Fatalf("单条用户消息应原样返回，实际 %q", got)
	}
}

// TestBuildPromptFoldsSystemAndTurns 校验 system 与多轮历史被折叠成一段提示词。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，多轮折叠语义。
func TestBuildPromptFoldsSystemAndTurns(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"system","content":"你是一个助手"},
		{"role":"user","content":"你好"},
		{"role":"assistant","content":"你好，有什么可以帮你"},
		{"role":"user","content":"继续"}
	]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	for _, want := range []string{"【系统指令】", "你是一个助手", "【对话记录】", "用户：你好", "助手：你好，有什么可以帮你", "用户：继续"} {
		if !strings.Contains(got, want) {
			t.Errorf("折叠结果缺少 %q：%s", want, got)
		}
	}
}

// TestBuildPromptMultimodalKeepsText 校验多模态消息保留文本并保留图片占位。
//
// 图片本身经 image_input.go 上传后放进附件块，不进入提示词正文；正文里仍留
// [图片内容] 占位，避免调用方以为文本被截断或图片被悄悄丢掉。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：图片输入已接入附件块，占位文案改为中性说明。
func TestBuildPromptMultimodalKeepsText(t *testing.T) {
	raw := json.RawMessage(`[{"role":"user","content":[
		{"type":"text","text":"这是什么"},
		{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}
	]}]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.Contains(got, "这是什么") {
		t.Errorf("应保留文本部分：%s", got)
	}
	if !strings.Contains(got, imagePlaceholder) {
		t.Errorf("应保留图片占位说明：%s", got)
	}
}

// TestBuildPromptToolMessage 校验工具输出被折叠为上下文。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，工具消息处理。
func TestBuildPromptToolMessage(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"查天气"},
		{"role":"tool","content":"晴，25 度"}
	]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.Contains(got, "工具返回：") || !strings.Contains(got, "晴，25 度") {
		t.Errorf("工具输出应作为上下文出现：%s", got)
	}
}

// TestBuildPromptKeepsAssistantToolCalls 校验助手发起的工具调用留在对话记录里。
//
// 这条消息本身没有正文，早期实现按「正文为空」整条丢弃，模型于是不记得自己调过
// 工具，下一轮重复调用同一个工具，客户端永远收不到正文，表现为回合打转。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 00:20:00；改动原因：新增，锁定工具调用记录不被丢弃。
func TestBuildPromptKeepsAssistantToolCalls(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"/etc/hostname 里写的主机名是什么？"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"/etc/hostname\"}"}}
		]},
		{"role":"tool","tool_call_id":"call_1","content":"db-prod-01"}
	]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	for _, want := range []string{"助手：调用工具 read_file", "path", "/etc/hostname", "工具返回：", "db-prod-01"} {
		if !strings.Contains(got, want) {
			t.Errorf("折叠结果缺少 %q：%s", want, got)
		}
	}
	// 调用记录必须排在工具返回之前，顺序反了模型会以为结果来自更早的调用。
	if strings.Index(got, "调用工具") > strings.Index(got, "工具返回：") {
		t.Errorf("调用记录应先于工具返回出现：%s", got)
	}
}

// TestBuildPromptToolCallsObjectArguments 校验参数写成对象形态时同样能折叠。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 00:20:00；改动原因：新增，参数两种形态兼容。
func TestBuildPromptToolCallsObjectArguments(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"看看目录"},
		{"role":"assistant","tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"list_dir","arguments":{"path":"/tmp"}}}
		]}
	]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.Contains(got, "调用工具 list_dir") || !strings.Contains(got, "/tmp") {
		t.Errorf("对象形态参数应被还原成文本：%s", got)
	}
}

// TestBuildPromptEmptyToolOutputIgnored 校验空工具输出不产生空壳记录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-15 00:20:00；改动原因：新增，回归保护。
func TestBuildPromptEmptyToolOutputIgnored(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"查一下"},
		{"role":"tool","content":""}
	]`)
	got, err := buildPrompt(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if strings.Contains(got, "工具返回：") {
		t.Errorf("空工具输出不应产生记录：%s", got)
	}
}

// TestBuildChatCompletionShape 校验非流式响应结构。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，OpenAI 响应契约锁定。
func TestBuildChatCompletionShape(t *testing.T) {
	resp := buildChatCompletion("doubao/video", "答案是 2", "先数一下", "conv-1", "1+1=?")

	if resp["object"] != "chat.completion" {
		t.Errorf("object 应为 chat.completion，实际 %v", resp["object"])
	}
	if resp["model"] != "doubao/video" {
		t.Errorf("model 应回显请求模型，实际 %v", resp["model"])
	}
	if resp["conversation_id"] != "conv-1" {
		t.Errorf("应暴露会话 id，实际 %v", resp["conversation_id"])
	}

	choices, ok := resp["choices"].([]map[string]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices 结构错误：%+v", resp["choices"])
	}
	msg, _ := choices[0]["message"].(map[string]any)
	if msg["role"] != "assistant" || msg["content"] != "答案是 2" {
		t.Errorf("message 结构错误：%+v", msg)
	}
	if msg["reasoning_content"] != "先数一下" {
		t.Errorf("思考内容应写入 reasoning_content，实际 %v", msg["reasoning_content"])
	}
	if choices[0]["finish_reason"] != "stop" {
		t.Errorf("finish_reason 应为 stop，实际 %v", choices[0]["finish_reason"])
	}

	usage, ok := resp["usage"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 usage：%+v", resp["usage"])
	}
	if usage["estimated"] != true {
		t.Error("usage 应标记 estimated，避免与实测值混淆")
	}
	if usage["total_tokens"] == 0 {
		t.Error("total_tokens 不应为 0")
	}
}

// TestBuildChatCompletionOmitsEmptyReasoning 校验无思考时不写该字段。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，普通回复与非思考模型保持一致。
func TestBuildChatCompletionOmitsEmptyReasoning(t *testing.T) {
	resp := buildChatCompletion("doubao/video", "答案", "", "", "问题")
	choices := resp["choices"].([]map[string]any)
	msg := choices[0]["message"].(map[string]any)
	if _, exists := msg["reasoning_content"]; exists {
		t.Error("无思考内容时不应写 reasoning_content")
	}
}

// TestStreamChunkShape 校验流式帧结构。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，流式契约锁定。
func TestStreamChunkShape(t *testing.T) {
	chunk := streamChunk("doubao/video", "conv-1", map[string]any{"content": "你"}, "")
	if chunk["object"] != "chat.completion.chunk" {
		t.Errorf("object 应为 chat.completion.chunk，实际 %v", chunk["object"])
	}
	choices := chunk["choices"].([]map[string]any)
	if choices[0]["finish_reason"] != nil {
		t.Errorf("未结束时 finish_reason 应为 null，实际 %v", choices[0]["finish_reason"])
	}

	stop := streamChunk("doubao/video", "conv-1", map[string]any{}, "stop")
	if stop["choices"].([]map[string]any)[0]["finish_reason"] != "stop" {
		t.Error("终止帧 finish_reason 应为 stop")
	}
}

// TestStreamStopFrameCarriesResumePoint 校验终止帧带完整续接点。
//
// 流式视频两段式只能从终止帧拿续接点：增量帧在文本到达时就发出去了，那时聚合
// 还没完成。2026-11-17 生产实测改之前每帧 conversation_id 都是空串，客户端
// 根本发不出确认轮。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-17 22:52:00；改动原因：新增，流式续接点回程锁定。
func TestStreamStopFrameCarriesResumePoint(t *testing.T) {
	resume := resumePoint{
		ConversationID: "38454121040780034",
		SectionID:      "38454121040780290",
		MessageIndex:   5,
	}
	var frame map[string]any
	if errUnmarshal := json.Unmarshal(streamStopFrame("doubao/video", resume), &frame); errUnmarshal != nil {
		t.Fatalf("终止帧不是合法 JSON：%v", errUnmarshal)
	}
	if frame["conversation_id"] != resume.ConversationID {
		t.Errorf("conversation_id 应为 %q，实际 %v", resume.ConversationID, frame["conversation_id"])
	}
	if frame["section_id"] != resume.SectionID {
		t.Errorf("section_id 应为 %q，实际 %v", resume.SectionID, frame["section_id"])
	}
	// JSON 数字统一解成 float64，比较前先转。
	if index, ok := frame["message_index"].(float64); !ok || int64(index) != resume.MessageIndex {
		t.Errorf("message_index 应为 %d，实际 %v", resume.MessageIndex, frame["message_index"])
	}
	choices := frame["choices"].([]any)
	if choices[0].(map[string]any)["finish_reason"] != "stop" {
		t.Error("终止帧 finish_reason 应为 stop")
	}
}

// TestStreamStopFrameOmitsMissingResumeFields 校验半残续接点只写有值的字段。
//
// 只聚合到会话 id 时，写出空串的 section_id 与 0 的 message_index 会让客户端
// 以为「续接点齐了但值不对」，缺哪个字段应该一眼能看出来。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-17 22:52:00；改动原因：新增，逐字段写语义锁定。
func TestStreamStopFrameOmitsMissingResumeFields(t *testing.T) {
	var frame map[string]any
	if errUnmarshal := json.Unmarshal(streamStopFrame("doubao/video", resumePoint{ConversationID: "conv-1"}), &frame); errUnmarshal != nil {
		t.Fatalf("终止帧不是合法 JSON：%v", errUnmarshal)
	}
	if frame["conversation_id"] != "conv-1" {
		t.Errorf("conversation_id 应为 conv-1，实际 %v", frame["conversation_id"])
	}
	if _, exists := frame["section_id"]; exists {
		t.Errorf("section_id 缺值时不写该键，实际 %v", frame["section_id"])
	}
	if _, exists := frame["message_index"]; exists {
		t.Errorf("message_index 缺值时不写该键，实际 %v", frame["message_index"])
	}
}

// TestStreamDeltaFirstFrameHasRole 校验首帧带 role，后续帧不带。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，首帧 role 语义。
func TestStreamDeltaFirstFrameHasRole(t *testing.T) {
	var first map[string]any
	_ = json.Unmarshal(streamDelta("doubao/video", "你", true), &first)
	delta := first["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["role"] != "assistant" {
		t.Errorf("首帧 delta 应带 role=assistant，实际 %+v", delta)
	}

	var second map[string]any
	_ = json.Unmarshal(streamDelta("doubao/video", "好", false), &second)
	delta2 := second["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if _, exists := delta2["role"]; exists {
		t.Errorf("后续帧不应重复 role，实际 %+v", delta2)
	}
}

// TestSplitReasoning 校验内联思考块分离。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，思考分流回归。
func TestSplitReasoning(t *testing.T) {
	answer, think := splitReasoning("<think>先算加法</think>答案是 2")
	if answer != "答案是 2" {
		t.Errorf("答案应剔除思考块，实际 %q", answer)
	}
	if think != "先算加法" {
		t.Errorf("思考内容提取错误，实际 %q", think)
	}

	// 无思考块时原样返回。
	a2, t2 := splitReasoning("就是 2")
	if a2 != "就是 2" || t2 != "" {
		t.Errorf("无思考块时不应改变文本，实际 %q / %q", a2, t2)
	}

	// 未闭合标签：其后全部算思考。
	a3, t3 := splitReasoning("答案 2<think>被截断的思考")
	if strings.Contains(a3, "被截断") {
		t.Errorf("未闭合标签后的内容不应留在答案里，实际 %q", a3)
	}
	if !strings.Contains(t3, "被截断") {
		t.Errorf("未闭合标签后的内容应归入思考，实际 %q", t3)
	}
}

// TestEstimateTokens 校验 token 估算口径。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，估算回归。
func TestEstimateTokens(t *testing.T) {
	if got := estimateTokens(""); got != 0 {
		t.Errorf("空串应为 0，实际 %d", got)
	}
	if got := estimateTokens("你好世界"); got != 4 {
		t.Errorf("4 个中文字符应估为 4 token，实际 %d", got)
	}
	if got := estimateTokens("abcdefgh"); got != 2 {
		t.Errorf("8 个拉丁字符应估为 2 token，实际 %d", got)
	}
}

// TestDecodeDirectExecutorRequestRejectsEmptyMessages 校验直连请求缺少 messages 时被拒。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：执行入口改走直连请求解码。
func TestDecodeDirectExecutorRequestRejectsEmptyMessages(t *testing.T) {
	storage, _ := json.Marshal(StoredAuth{AuthID: doubaoAuthFilePrefix + "empty", CookieHeader: testDirectCookie, Label: "直连账号"})
	raw, _ := json.Marshal(pluginapi.ExecutorRequest{
		AuthID:      doubaoAuthFilePrefix + "empty",
		StorageJSON: storage,
		Payload:     []byte(`{"model":"doubao/deepseek-v4.1-flash"}`),
	})
	if _, err := decodeDirectExecutorRequest(raw); err == nil {
		t.Fatal("缺少 messages 的请求应被拒绝")
	}
}

// TestResolveExecutionAuthFromStorage 校验优先使用宿主下发的账号快照。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：账号快照改为直连 Cookie 数据结构。
func TestResolveExecutionAuthFromStorage(t *testing.T) {
	storage, _ := json.Marshal(StoredAuth{
		AuthID:       doubaoAuthFilePrefix + "fromstorage",
		CookieHeader: testDirectCookie,
		Label:        "宿主下发",
	})
	sa, err := resolveExecutionAuth(&pluginapi.ExecutorRequest{
		AuthID:      doubaoAuthFilePrefix + "ignored",
		StorageJSON: storage,
	})
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if sa.Label != "宿主下发" {
		t.Errorf("应使用 StorageJSON 中的账号，实际 %+v", sa)
	}
}

// TestResolveExecutionAuthMissing 校验无账号时给出可操作提示。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：保持空账号提示断言。
func TestResolveExecutionAuthMissing(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	defer setAccountsDir("")

	_, err := resolveExecutionAuth(&pluginapi.ExecutorRequest{AuthID: doubaoAuthFilePrefix + "ghost"})
	if err == nil {
		t.Fatal("无账号时应报错")
	}
	if !strings.Contains(err.Error(), "不存在或已停用") {
		t.Errorf("错误提示应指明账号不可用，实际 %v", err)
	}
}

// TestExecutorExecuteRejectsNoMessages 校验执行入口对空请求体的拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：使用直连账号快照覆盖入口负向用例。
func TestExecutorExecuteRejectsNoMessages(t *testing.T) {
	storage, _ := json.Marshal(StoredAuth{AuthID: doubaoAuthFilePrefix + "x", CookieHeader: testDirectCookie})
	raw, _ := json.Marshal(pluginapi.ExecutorRequest{StorageJSON: storage, Payload: []byte(`{"model":"doubao/deepseek-v4.1-flash"}`)})
	if _, err := executorExecute(raw); err == nil {
		t.Fatal("无 messages 时应被拒绝")
	}
}

// TestPumpCompletionStreamEmitsError 校验流式错误明细结构。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用错误明细上报辅助断言。
func TestPumpCompletionStreamEmitsError(t *testing.T) {
	payload := streamErrorPayload("test-stream", "上游失败", pluginabi.NewError("upstream_error", "上游失败"))
	if payload["stream_id"] != "test-stream" || payload["error"] != "上游失败" {
		t.Fatalf("流式错误载荷不符：%+v", payload)
	}
	if payload["error_detail"] == nil {
		t.Fatal("流式错误载荷应带 error_detail")
	}
}

// TestStreamIDOf 校验流标识的取值顺序与容错。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-11-21 13:32:00；改动原因：新增，锁定单次解析后的取值路径。
func TestStreamIDOf(t *testing.T) {
	raw := []byte(`{"stream_id":"stream-from-raw","payload":{"messages":[]}}`)
	if got := streamIDOf(raw, nil); got != "stream-from-raw" {
		t.Errorf("应从原始 JSON 取出 stream_id，实际 %q", got)
	}

	req := &pluginapi.ExecutorRequest{Metadata: map[string]any{"stream_id": "stream-from-meta"}}
	if got := streamIDOf(raw, req); got != "stream-from-meta" {
		t.Errorf("Metadata 优先，实际 %q", got)
	}

	if got := streamIDOf([]byte(`{}`), nil); got != "" {
		t.Errorf("缺失时应返回空串，实际 %q", got)
	}
	if got := streamIDOf([]byte(`not json`), nil); got != "" {
		t.Errorf("非法 JSON 应返回空串，实际 %q", got)
	}
}

// directExecutorRequest 构造一次宿主直连执行请求。
// [参数] payload: 客户端请求体；streamID: 宿主流标识，可为空。
// [返回] 宿主请求 JSON。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连执行器测试请求构造。
func directExecutorRequest(t *testing.T, payload string, streamID string) []byte {
	t.Helper()
	storage, _ := json.Marshal(&StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       "doubao-exec-test01",
		CookieHeader: testDirectCookie,
		DeviceID:     "7123456789012345",
		FP:           "verify_7123456789012345",
		Label:        "执行测试",
	})
	req := pluginapi.ExecutorRequest{
		AuthID:          "doubao-exec-test01",
		StorageJSON:     storage,
		Model:           "doubao/deepseek-v4.1-flash",
		Format:          "openai",
		SourceFormat:    "openai",
		Payload:         []byte(payload),
		OriginalRequest: []byte(payload),
	}
	raw := mustJSON(t, req)
	if streamID != "" {
		var doc map[string]any
		if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
			t.Fatalf("解析执行请求失败：%v", errUnmarshal)
		}
		doc["stream_id"] = streamID
		raw = mustJSON(t, doc)
	}
	return raw
}

// TestExecutorDirectNonStream 校验非流式直连执行返回 OpenAI 响应并带上正确指纹与请求体。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连非流式端到端行为。
func TestExecutorDirectNonStream(t *testing.T) {
	rec := &directTestRecorder{}
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			rec.recordModel(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.recordChat(r, body)
			writeSSEResponse(w, testDirectTextSSE)
		default:
			http.NotFound(w, r)
		}
	})
	raw := directExecutorRequest(t, `{"model":"doubao/deepseek-v4.1-flash","messages":[{"role":"user","content":"你好"}]}`, "")
	out, errExec := executorExecute(raw)
	if errExec != nil {
		t.Fatalf("非流式执行失败：%v", errExec)
	}
	var resp pluginapi.ExecutorResponse
	decodeEnvelopeResult(t, out, &resp)
	var payload map[string]any
	if errUnmarshal := json.Unmarshal(resp.Payload, &payload); errUnmarshal != nil {
		t.Fatalf("响应体非 JSON：%s", truncateText(string(resp.Payload), 200))
	}
	choices := directAsSlice(payload["choices"])
	if len(choices) != 1 {
		t.Fatalf("choices 数量不符：%+v", payload)
	}
	message := directAsMap(directAsMap(choices[0])["message"])
	if message["content"] != "你好，世界" || message["reasoning_content"] != "先思考" {
		t.Fatalf("响应文本或思考内容不符：%+v", message)
	}
	bodies := rec.snapshotChatBodies()
	if len(bodies) != 1 {
		t.Fatalf("应记录 1 次对话请求，实际 %d", len(bodies))
	}
	option := directAsMap(bodies[0]["option"])
	if option["agent_mode"] != float64(2) {
		t.Fatalf("请求 option.agent_mode 应为 2：%+v", option["agent_mode"])
	}
	rec.mu.Lock()
	query := rec.queryList[0]
	headers := rec.headerList[0]
	rec.mu.Unlock()
	for _, marker := range []string{"aid=1072024", "pc_version=2.42.1", "runtime_version=3.51.0", "fp=verify_7123456789012345", "tz_name=Asia"} {
		if !strings.Contains(query, strings.ReplaceAll(marker, "tz_name=Asia", "tz_name=Asia%2FShanghai")) {
			t.Errorf("对话 query 缺少 %q：%s", marker, query)
		}
	}
	if headers.Get("Agw-Js-Conv") != "str" || !strings.Contains(headers.Get("User-Agent"), "DoubaoCli/2.42.1") {
		t.Errorf("对话请求头不符合 CLI 指纹：%+v", headers)
	}
	if !strings.Contains(headers.Get("Cookie"), "sessionid=test-session-id") {
		t.Errorf("对话请求未携带账号 Cookie：%q", headers.Get("Cookie"))
	}
}

// TestExecutorDirectStreamSync 校验无 stream_id 时同步收集流式帧并带用量终止帧。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连流式同步回帧。
func TestExecutorDirectStreamSync(t *testing.T) {
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			writeSSEResponse(w, testDirectTextSSE)
		default:
			http.NotFound(w, r)
		}
	})
	raw := directExecutorRequest(t, `{"model":"doubao/deepseek-v4.1-flash","stream":true,"messages":[{"role":"user","content":"你好"}]}`, "")
	out, errExec := executorExecuteStream(raw)
	if errExec != nil {
		t.Fatalf("流式执行失败：%v", errExec)
	}
	var resp streamResponse
	decodeEnvelopeResult(t, out, &resp)
	if len(resp.Chunks) < 3 {
		t.Fatalf("应返回多条增量帧与终止帧，实际 %d", len(resp.Chunks))
	}
	var text strings.Builder
	var sawUsage bool
	for _, chunk := range resp.Chunks {
		var frame map[string]any
		if json.Unmarshal(chunk.Payload, &frame) != nil {
			continue
		}
		choices := directAsSlice(frame["choices"])
		if len(choices) == 0 {
			continue
		}
		choice := directAsMap(choices[0])
		delta := directAsMap(choice["delta"])
		if content, ok := delta["content"].(string); ok {
			text.WriteString(content)
		}
		if frame["usage"] != nil && choice["finish_reason"] == "stop" {
			sawUsage = true
		}
	}
	if text.String() != "你好，世界" {
		t.Fatalf("流式正文聚合不符：%q", text.String())
	}
	if !sawUsage {
		t.Fatalf("终止帧应带 usage：%+v", resp.Chunks)
	}
}

// TestExecutorDirectStreamAsync 校验带 stream_id 时立即返回响应头并后台请求上游。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖异步流式入口。
func TestExecutorDirectStreamAsync(t *testing.T) {
	rec := &directTestRecorder{}
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.recordChat(r, body)
			writeSSEResponse(w, testDirectTextSSE)
		default:
			http.NotFound(w, r)
		}
	})
	raw := directExecutorRequest(t, `{"model":"doubao/deepseek-v4.1-flash","stream":true,"messages":[{"role":"user","content":"你好"}]}`, "stream-async-1")
	out, errExec := executorExecuteStream(raw)
	if errExec != nil {
		t.Fatalf("异步流式入口失败：%v", errExec)
	}
	var resp streamResponse
	decodeEnvelopeResult(t, out, &resp)
	if resp.Headers.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("应返回事件流响应头：%+v", resp.Headers)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(rec.snapshotChatBodies()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(rec.snapshotChatBodies()) == 0 {
		t.Fatal("后台流应发起上游对话请求")
	}
	time.Sleep(100 * time.Millisecond)
}

// TestExecutorDirectLoginRequiredMarksInvalid 校验上游 401 映射宿主 401 并落盘待重新登录。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连登录失效闭环断言。
func TestExecutorDirectLoginRequiredMarksInvalid(t *testing.T) {
	isolateAccounts(t)
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":710012001,"message":"登录已失效"}`))
		default:
			http.NotFound(w, r)
		}
	})
	accountPath := writeTestDirectAccount(t, "doubao-exec-test01", "失效测试账号")
	raw := directExecutorRequest(t, `{"model":"doubao/deepseek-v4.1-flash","messages":[{"role":"user","content":"你好"}]}`, "")
	_, errExec := executorExecute(raw)
	if errExec == nil {
		t.Fatal("上游 401 应返回错误")
	}
	var abiErr *pluginabi.Error
	if !errors.As(errExec, &abiErr) || abiErr == nil {
		t.Fatalf("应映射为宿主契约错误：%v", errExec)
	}
	if abiErr.HTTPStatus != http.StatusUnauthorized || !abiErr.CredentialScoped {
		t.Fatalf("登录失效应为 401 凭据级错误：%+v", abiErr)
	}
	account := readDirectTestAccount(t, accountPath)
	if !account.AuthInvalid {
		t.Fatalf("登录失效后账号应标记待重新登录：%+v", account)
	}
	listRaw, errList := handleListAccounts()
	if errList != nil {
		t.Fatalf("账号列表读取失败：%v", errList)
	}
	if body := decodeMgmtBody(t, listRaw); !strings.Contains(body, `"auth_state":"expired"`) {
		t.Fatalf("账号列表应显示待重新登录状态：%s", body)
	}
}

// readDirectTestAccount 读取测试账号文件结构。
// [参数] t: 测试上下文；path: 文件路径。
// [返回] 账号结构。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，账号失效标记断言辅助。
func readDirectTestAccount(t *testing.T, path string) StoredAuth {
	t.Helper()
	raw, errRead := readAuthFile(path)
	if errRead != nil {
		t.Fatalf("读取账号文件失败：%v", errRead)
	}
	return *raw
}

// TestDirectErrorMapping 校验直连错误分类映射为宿主契约错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，替换旧命令行错误映射测试。
func TestDirectErrorMapping(t *testing.T) {
	t.Run("登录失效401凭据级并保留原错误", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{Code: "710012001", LoginRequired: true, message: "豆包直连登录已失效（测试）"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus != http.StatusUnauthorized || !abiErr.CredentialScoped {
			t.Fatalf("登录失效应映射 401 凭据级错误：%+v", mapped)
		}
		var apiErr *directAPIError
		if !errors.As(mapped, &apiErr) || apiErr == nil {
			t.Fatalf("映射后应保留原始直连错误：%v", mapped)
		}
	})
	t.Run("权限拒绝403请求级", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{Code: "710012e3", PermissionDenied: true, Status: 403, message: "权限拒绝"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus != http.StatusForbidden || abiErr.Code != pluginabi.ErrorCodeRequestScoped || abiErr.CredentialScoped {
			t.Fatalf("权限拒绝应映射 403 请求级错误：%+v", mapped)
		}
	})
	t.Run("限流429带重试秒数", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{Code: "710022004", RateLimited: true, RetryAfterMs: 7000, message: "限流"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus != http.StatusTooManyRequests || !abiErr.Retryable || abiErr.RetryAfterSeconds != 7 || abiErr.CredentialScoped {
			t.Fatalf("限流应映射 429 可重试错误：%+v", mapped)
		}
	})
	t.Run("限流无重试头使用默认秒数", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{RateLimited: true, message: "限流"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.RetryAfterSeconds != directRateLimitDefaultRetryAfterSeconds {
			t.Fatalf("缺省限流应使用默认重试秒数：%+v", mapped)
		}
	})
	t.Run("风控验证403请求级", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{RiskControl: true, message: "触发风控验证"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus != http.StatusForbidden || abiErr.Code != pluginabi.ErrorCodeRequestScoped {
			t.Fatalf("风控验证应映射 403 请求级错误：%+v", mapped)
		}
	})
	t.Run("通用失败映射500", func(t *testing.T) {
		mapped := mapDirectError(&directAPIError{Status: 400, message: "上游返回错误"})
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus < 500 || abiErr.HTTPStatus >= 600 {
			t.Fatalf("通用失败应映射 5xx：%+v", mapped)
		}
	})
	t.Run("超时映射504并保留原始错误", func(t *testing.T) {
		mapped := mapDirectError(context.DeadlineExceeded)
		var abiErr *pluginabi.Error
		if !errors.As(mapped, &abiErr) || abiErr.HTTPStatus != http.StatusGatewayTimeout || !abiErr.Retryable {
			t.Fatalf("超时应映射 504 可重试：%+v", mapped)
		}
		if !errors.Is(mapped, context.DeadlineExceeded) {
			t.Fatalf("超时映射后应保留原始错误：%v", mapped)
		}
	})
}

// TestReconfigure 校验配置热更新后新请求立即使用新的默认推理强度。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖直连配置热更新。
func TestReconfigure(t *testing.T) {
	rec := &directTestRecorder{}
	useFakeDirectClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/slot/action_bar_v3/brief_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testBriefModelsBody))
		case "/chat/completion":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.recordChat(r, body)
			writeSSEResponse(w, testDirectTextSSE)
		default:
			http.NotFound(w, r)
		}
	})
	cfg := defaultConfig()
	cfg.DefaultEffort = "low"
	activeConfig.Store(cfg)
	raw := directExecutorRequest(t, `{"model":"doubao/deepseek-v4.1-flash","messages":[{"role":"user","content":"你好"}]}`, "")
	if _, errExec := executorExecute(raw); errExec != nil {
		t.Fatalf("首个请求失败：%v", errExec)
	}
	reconfigYAML := "default_effort: high\ntimeout_seconds: 30\nmodel_cache_seconds: 60"
	if errReconfig := configurePlugin(mustJSON(t, map[string]any{"config_yaml": []byte(reconfigYAML)})); errReconfig != nil {
		t.Fatalf("配置热更新失败：%v", errReconfig)
	}
	if got := currentConfig(); got.DefaultEffort != "high" || got.TimeoutSeconds != 30 || got.ModelCacheSecs != 60 {
		t.Fatalf("热更新配置未生效：%+v", got)
	}
	if _, errExec := executorExecute(raw); errExec != nil {
		t.Fatalf("更新后请求失败：%v", errExec)
	}
	bodies := rec.snapshotChatBodies()
	if len(bodies) != 2 {
		t.Fatalf("应记录 2 次对话请求，实际 %d", len(bodies))
	}
	effortOf := func(body map[string]any) string {
		return directString(directAsMap(directAsMap(body["option"])["aggregate_params"])["reasoning_effort"])
	}
	if got := effortOf(bodies[0]); got != "3" {
		t.Fatalf("旧配置应使用 low 对应档位 3，实际 %q", got)
	}
	if got := effortOf(bodies[1]); got != "5" {
		t.Fatalf("热更新后新请求应使用 high 对应档位 5，实际 %q", got)
	}
}
