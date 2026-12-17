package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件覆盖上游会话增量续接的六个行为：折叠前计数、工具返回计数、锚点命中续接、
// 锚点不连续回退、失败清锚点、请求形态固定上游会话标识。
//
// 文件放在 test/doubao/ 下由 scripts/cgo-shim-build.py 镜像进 doubao 目录执行：
// 根目录 test/ 之外的 *_test.go 会被 pre_commit_gate.sh 第 4 步阻断。
//
// 复位逻辑放在测试侧，不占用生产代码里的入口。

// resetUpstreamTable 清空上游会话锚点表。
//
// 表是包级状态，用例之间必须互不污染，否则「上一次的锚点」会让本次的判定断言
// 莫名其妙地通过或失败。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，用例隔离。
func resetUpstreamTable() {
	upstreamSessionMu.Lock()
	defer upstreamSessionMu.Unlock()
	upstreamSessionTable = map[string]upstreamSessionEntry{}
}

// withUpstreamSessionEnabled 临时打开上游会话开关，返回恢复函数。
//
// 开关默认关闭：真实链路探针未执行，上游对续接的接受度尚未验证。
// 用例必须在开关打开的前提下断言续接行为。
// [参数] t: 测试句柄；enabled: 是否打开。
// [返回] 恢复函数。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，用例可控开关。
func withUpstreamSessionEnabled(t *testing.T, enabled bool) func() {
	t.Helper()
	prev, had := os.LookupEnv(upstreamSessionEnv)
	if enabled {
		if err := os.Setenv(upstreamSessionEnv, "1"); err != nil {
			t.Fatalf("设置环境变量失败：%v", err)
		}
	} else {
		if err := os.Unsetenv(upstreamSessionEnv); err != nil {
			t.Fatalf("清除环境变量失败：%v", err)
		}
	}
	return func() {
		if had {
			_ = os.Setenv(upstreamSessionEnv, prev)
			return
		}
		_ = os.Unsetenv(upstreamSessionEnv)
	}
}

// upstreamTestMessages 构造一段多轮 OpenAI 消息。
//
// [参数] 无。
// [返回] messages 数组原文。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，测试夹具。
func upstreamTestMessages() json.RawMessage {
	return json.RawMessage(`[
		{"role":"user","content":"第一问"},
		{"role":"assistant","content":"第一答"},
		{"role":"user","content":"第二问"},
		{"role":"assistant","content":"第二答"},
		{"role":"user","content":"第三问"}
	]`)
}

// TestUpstreamSessionCount 覆盖折叠前用户轮次计数。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-07 折叠前计数。
func TestUpstreamSessionCount(t *testing.T) {
	raw := upstreamTestMessages()
	got := countUserTurns(raw)
	if got != 3 {
		t.Fatalf("用户轮次应为 3（assistant 不计入），实际 %d", got)
	}
}

// TestUpstreamSessionToolCount 覆盖工具返回计入已发送轮次。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-08 工具返回计数。
func TestUpstreamSessionToolCount(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"动手"},
		{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","content":"文件内容"},
		{"role":"user","content":"继续"}
	]`)
	got := countUserTurns(raw)
	if got != 3 {
		t.Fatalf("工具返回应计入用户轮次，应为 3，实际 %d", got)
	}
}

// TestUpstreamSessionSlice 覆盖增量切片只保留新增轮次。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-07 增量切片。
func TestUpstreamSessionSlice(t *testing.T) {
	raw := upstreamTestMessages()
	sliced := sliceMessagesAfter(raw, 2)

	var msgs []chatMessage
	if err := json.Unmarshal(sliced, &msgs); err != nil {
		t.Fatalf("解析切片失败：%v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("已发 2 轮后切片应只剩第 3 轮 1 条，实际 %d 条", len(msgs))
	}
	if msgs[0].text() != "第三问" {
		t.Fatalf("切片内容应为第三问，实际 %q", msgs[0].text())
	}
}

// TestUpstreamSessionSliceKeepsAssistantTrace 覆盖切片保留助手发言轨迹。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-08 切片不丢工具轨迹。
func TestUpstreamSessionSliceKeepsAssistantTrace(t *testing.T) {
	raw := json.RawMessage(`[
		{"role":"user","content":"动手"},
		{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","content":"文件内容"},
		{"role":"user","content":"继续"}
	]`)
	sliced := sliceMessagesAfter(raw, 1)

	var msgs []chatMessage
	if err := json.Unmarshal(sliced, &msgs); err != nil {
		t.Fatalf("解析切片失败：%v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("切片应保留工具调用与工具返回共 3 条，实际 %d 条", len(msgs))
	}
	if len(msgs[0].ToolCalls) == 0 {
		t.Fatal("切片丢掉了助手的工具调用记录，模型会以为自己从没调用过工具")
	}
}

// TestUpstreamSessionFallback 覆盖锚点不连续时回退全量历史。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-09 锚点不连续回退。
func TestUpstreamSessionFallback(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	// 预置一条已发 5 轮的锚点，本轮只有 3 轮：不连续。
	rememberUpstreamSession("session-a", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-old",
		localConversationID: "local-old",
		sentUserTurns:       5,
	})

	decision := decideUpstreamSession("session-a", "auth-1", 3, textMode(), resumePoint{}, false)
	if decision.Hit {
		t.Fatal("锚点不连续时不得命中续接")
	}
	if decision.SkipReason != "not_continuous" {
		t.Fatalf("回退原因应为 not_continuous，实际 %q", decision.SkipReason)
	}
	if !decision.Eligible {
		t.Fatal("不连续仍属于参与上游会话管理，应记账并重建锚点")
	}
}

// TestUpstreamSessionResumeError 覆盖续接报错后清锚点并回退。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-10 续接报错回退。
func TestUpstreamSessionResumeError(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	rememberUpstreamSession("session-b", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-old",
		localConversationID: "local-old",
		sentUserTurns:       1,
	})

	// 模拟续接报错：提交层收到 nil 结果。
	decision := decideUpstreamSession("session-b", "auth-1", 3, textMode(), resumePoint{}, false)
	if !decision.Hit {
		t.Fatal("轮次递增时应当命中续接")
	}
	commitUpstreamSession(decision, "auth-1", nil, "", decision.UserTurns)

	if _, ok := lookupUpstreamSession("session-b", "auth-1"); ok {
		t.Fatal("续接报错后必须清掉旧锚点，下一轮才能回退全量历史")
	}
}

// TestUpstreamSessionClientEchoResume 覆盖客户端回传本插件上轮的会话 id 时仍按锚点续接。
//
// 上一轮响应会把上游会话 id 回给客户端，客户端原样送回来。若这类请求一律按
// 「客户端自带续接点」跳过，锚点永远命中不了，续接能力等于没做。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:35:00；改动原因：新增，锚点命中不被客户端回传打断。
func TestUpstreamSessionClientEchoResume(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	rememberUpstreamSession("session-e", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-echo",
		localConversationID: "local-echo",
		sentUserTurns:       1,
	})

	// 客户端把上一轮回传的上游会话 id 原样送回来。
	resume := resumePoint{ConversationID: "conv-echo", SectionID: "sec-1", MessageIndex: 3}
	decision := decideUpstreamSession("session-e", "auth-1", 2, textMode(), resume, false)
	if !decision.Hit {
		t.Fatalf("客户端回传本插件上轮的会话 id 时应命中锚点，跳过原因 %q", decision.SkipReason)
	}
	if decision.Entry.conversationID != "conv-echo" {
		t.Fatalf("命中的上游会话标识应为 conv-echo，实际 %q", decision.Entry.conversationID)
	}
}

// TestUpstreamSessionForeignResume 覆盖客户端自带陌生续接点时不动原路径。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:35:00；改动原因：新增，外部续接语义不被锚点接管。
func TestUpstreamSessionForeignResume(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	rememberUpstreamSession("session-f", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-mine",
		localConversationID: "local-mine",
		sentUserTurns:       1,
	})

	// 客户端带的是另一条会话的 id，与锚点无关。
	resume := resumePoint{ConversationID: "conv-other", SectionID: "sec-9", MessageIndex: 3}
	decision := decideUpstreamSession("session-f", "auth-1", 2, textMode(), resume, false)
	if decision.Hit {
		t.Fatal("客户端自带陌生续接点时不得接管续接")
	}
	if decision.Eligible {
		t.Fatal("客户端自带续接点的请求不参与上游会话记账")
	}
	if decision.SkipReason != "client_resume" {
		t.Fatalf("跳过原因应为 client_resume，实际 %q", decision.SkipReason)
	}
}

// TestUpstreamSessionVideoSkipped 覆盖视频形态不参与上游会话管理。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:35:00；改动原因：新增，视频两段式请求形态不变。
func TestUpstreamSessionVideoSkipped(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	video := generationMode{Skill: skillVideoGen, Kind: "video"}
	decision := decideUpstreamSession("session-g", "auth-1", 3, video, resumePoint{}, false)
	if decision.Hit || decision.Eligible {
		t.Fatal("视频形态不得参与上游会话管理")
	}
	if decision.SkipReason != "video" {
		t.Fatalf("跳过原因应为 video，实际 %q", decision.SkipReason)
	}
}

// TestUpstreamSessionSwitchOff 覆盖开关关闭时完全不启用续接。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:35:00；改动原因：新增，默认关闭是未验证路径的保护。
func TestUpstreamSessionSwitchOff(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, false)
	defer restore()

	rememberUpstreamSession("session-h", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-h",
		localConversationID: "local-h",
		sentUserTurns:       1,
	})

	decision := decideUpstreamSession("session-h", "auth-1", 3, textMode(), resumePoint{}, false)
	if decision.Hit || decision.Eligible {
		t.Fatal("开关关闭时不得续接，也不得参与记账")
	}
	if decision.SkipReason != "switch_off" {
		t.Fatalf("跳过原因应为 switch_off，实际 %q", decision.SkipReason)
	}
}

// TestUpstreamSessionMissCommitsAnchor 覆盖未命中锚点时成功即写入锚点。
//
// 未命中时若不写锚点，下一轮永远建不起上游会话，续接能力整体失效。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:35:00；改动原因：新增，首轮成功即建锚点。
func TestUpstreamSessionMissCommitsAnchor(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	decision := decideUpstreamSession("session-i", "auth-1", 1, textMode(), resumePoint{}, false)
	if decision.Hit {
		t.Fatal("首轮没有锚点可命中")
	}
	if !decision.Eligible {
		t.Fatal("首轮属于参与上游会话管理，成功后必须记账")
	}

	commitUpstreamSession(decision, "auth-1", &completionResult{
		ConversationID: "conv-new",
		SectionID:      "sec-new",
		MessageIndex:   1,
	}, "local-new", decision.UserTurns)

	entry, ok := lookupUpstreamSession("session-i", "auth-1")
	if !ok {
		t.Fatal("首轮成功后必须写入锚点，否则下一轮永远建不起上游会话")
	}
	if entry.conversationID != "conv-new" {
		t.Fatalf("锚点应记下本轮新建的上游会话，实际 %q", entry.conversationID)
	}
	if entry.localConversationID != "local-new" {
		t.Fatalf("锚点应记下本轮的本地会话标识，实际 %q", entry.localConversationID)
	}
	if entry.sentUserTurns != 1 {
		t.Fatalf("锚点已发送轮次应为 1，实际 %d", entry.sentUserTurns)
	}
}

// TestUpstreamSessionRequestBodyKeepsLocalID 覆盖未命中锚点时保留随机生成的本地会话标识。
//
// local_conversation_id 是上游必填项，缺失会被以 710020202 拒绝。
// 未命中锚点时锚点里没有上游会话标识，若此时把随机生成的值抹成空串，
// 首轮请求必然被上游拒绝。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:40:00；改动原因：新增，首轮请求体不被锚点逻辑破坏。
func TestUpstreamSessionRequestBodyKeepsLocalID(t *testing.T) {
	sa := &StoredAuth{AuthID: "auth-1"}

	// 未命中锚点：续接状态里没有上游会话标识。
	body := buildCompletionRequest(requestInput{
		Account: sa,
		Text:    "你好",
		Mode:    textMode(),
		Resume:  resumePoint{UpstreamSession: upstreamSessionState{Enabled: true, Decision: upstreamSessionDecision{}}},
		Intent:  requestIntent{Stage: stageFirstTurn, NeedCreate: true},
	})
	if body == nil {
		t.Fatal("请求体构造失败")
	}
	if body.ClientMeta.LocalConversationID == "" {
		t.Fatal("未命中锚点时必须保留随机生成的 local_conversation_id，缺了会被上游 710020202 拒绝")
	}
	if !body.Option.NeedCreateConversation {
		t.Fatal("未命中锚点时必须新建上游会话")
	}
}

// TestUpstreamSessionRequestBodyResumes 覆盖命中锚点时固定上游会话标识并带上序号。
//
// 三处必须一起改，缺一处上游就认不出历史：conversation_id 指回原会话、
// last_section_id 与 last_message_index 指回上一条提问、need_create_conversation 置否。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:40:00；改动原因：新增，命中锚点时的请求体形态。
func TestUpstreamSessionRequestBodyResumes(t *testing.T) {
	sa := &StoredAuth{AuthID: "auth-1"}

	decision := upstreamSessionDecision{
		SessionKey: "session-j",
		AuthID:     "auth-1",
		Hit:        true,
		UserTurns:  2,
	}
	body := buildCompletionRequest(requestInput{
		Account: sa,
		Text:    "继续",
		Mode:    textMode(),
		Resume: resumePoint{UpstreamSession: upstreamSessionState{
			Enabled:             true,
			SessionKey:          "session-j",
			ConversationID:      "conv-resume",
			LocalConversationID: "local-resume",
			SectionID:           "sec-resume",
			MessageIndex:        7,
			SentUserTurns:       2,
			Decision:            decision,
		}},
		Intent: requestIntent{Stage: stageFirstTurn, NeedCreate: true},
	})
	if body == nil {
		t.Fatal("请求体构造失败")
	}
	if body.ClientMeta.ConversationID != "conv-resume" {
		t.Fatalf("命中锚点时 conversation_id 应为 conv-resume，实际 %q", body.ClientMeta.ConversationID)
	}
	if body.ClientMeta.LocalConversationID != "local-resume" {
		t.Fatalf("命中锚点时 local_conversation_id 应复用锚点值，实际 %q", body.ClientMeta.LocalConversationID)
	}
	if body.ClientMeta.LastSectionID != "sec-resume" {
		t.Fatalf("命中锚点时 last_section_id 应为 sec-resume，实际 %q", body.ClientMeta.LastSectionID)
	}
	if body.ClientMeta.LastMessageIndex == nil {
		t.Fatal("命中锚点时必须带上 last_message_index，上游靠它接上下文")
	}
	if *body.ClientMeta.LastMessageIndex != 7 {
		t.Fatalf("last_message_index 应为 7，实际 %d", *body.ClientMeta.LastMessageIndex)
	}
	if body.Option.NeedCreateConversation {
		t.Fatal("命中锚点时 need_create_conversation 必须置否，否则上游另起新会话")
	}
}

// TestUpstreamSessionWiringMissKeepsState 覆盖执行侧接线在未命中锚点时仍返回续接状态。
//
// 判定层记账不够：执行侧不把状态传下去，提交阶段就拿不到本轮决定，
// 锚点永远建不起来。接线层必须单独断言。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:50:00；改动原因：新增，接线层在未命中时也要返回状态。
func TestUpstreamSessionWiringMissKeepsState(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	sa := &StoredAuth{AuthID: "auth-1"}
	messages := json.RawMessage(`[
		{"role":"user","content":"第一问"}
	]`)
	chat := &chatRequest{
		Model:    "doubao-2.1-pro",
		Messages: messages,
	}
	req := &pluginapi.ExecutorRequest{
		AuthID:   "auth-1",
		Metadata: map[string]any{executionSessionIDMetadataKey: "wiring-miss-session"},
	}

	state, ok := applyUpstreamSession(sa, req, chat)
	if !ok {
		t.Fatal("未命中锚点时执行侧仍应返回续接状态，否则提交阶段拿不到本轮决定")
	}
	if !state.State.Decision.Eligible {
		t.Fatal("未命中锚点时本轮属于参与上游会话记账")
	}
	if len(state.Messages) == 0 {
		t.Fatal("未命中锚点时必须保留完整消息列表")
	}
	if string(state.Messages) != string(messages) {
		t.Fatal("未命中锚点时消息列表应与原始消息一致")
	}
}

// TestUpstreamSessionWiringHitSlices 覆盖执行侧接线在命中锚点时裁出增量。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 11:50:00；改动原因：新增，接线层命中时只发新增内容。
func TestUpstreamSessionWiringHitSlices(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	rememberUpstreamSession("execution:wiring-hit-session", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-k",
		localConversationID: "local-k",
		sentUserTurns:       1,
	})

	sa := &StoredAuth{AuthID: "auth-1"}
	messages := json.RawMessage(`[
		{"role":"user","content":"第一问"},
		{"role":"assistant","content":"第一答"},
		{"role":"user","content":"第二问"}
	]`)
	chat := &chatRequest{
		Model:    "doubao-2.1-pro",
		Messages: messages,
	}
	req := &pluginapi.ExecutorRequest{
		AuthID:   "auth-1",
		Metadata: map[string]any{executionSessionIDMetadataKey: "wiring-hit-session"},
	}

	state, ok := applyUpstreamSession(sa, req, chat)
	if !ok {
		t.Fatal("命中锚点时执行侧应返回续接状态")
	}
	if !state.State.Decision.Hit {
		t.Fatalf("应命中锚点，跳过原因 %q", state.State.Decision.SkipReason)
	}

	var msgs []chatMessage
	if err := json.Unmarshal(state.Messages, &msgs); err != nil {
		t.Fatalf("解析切片失败：%v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("已发 1 轮后切片应只剩新增的 1 条，实际 %d 条", len(msgs))
	}
	if msgs[0].text() != "第二问" {
		t.Fatalf("切片内容应为第二问，实际 %q", msgs[0].text())
	}
	// 命中锚点后本轮续接点非零，failover 不会换号，因此不需要保留完整消息列表。
	if !state.State.Decision.Hit {
		t.Fatal("命中锚点时判定标记必须为真")
	}
}

// TestUpstreamSessionFixedID 覆盖命中锚点后固定同一条上游会话。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-17 06:20:00；改动原因：新增，TEST-11 固定上游会话标识。
func TestUpstreamSessionFixedID(t *testing.T) {
	resetUpstreamTable()
	defer resetUpstreamTable()
	restore := withUpstreamSessionEnabled(t, true)
	defer restore()

	rememberUpstreamSession("session-c", "auth-1", upstreamSessionEntry{
		conversationID:      "conv-1",
		localConversationID: "local-1",
		sentUserTurns:       1,
		lastSectionID:       "sec-1",
		lastMessageIndex:    7,
	})

	decision := decideUpstreamSession("session-c", "auth-1", 2, textMode(), resumePoint{}, false)
	if !decision.Hit {
		t.Fatal("轮次递增时应当命中续接")
	}
	if decision.Entry.conversationID != "conv-1" {
		t.Fatalf("命中的上游会话标识应为 conv-1，实际 %q", decision.Entry.conversationID)
	}

	// 提交后锚点仍指向同一条上游会话，已发送轮次累计。
	commitUpstreamSession(decision, "auth-1", &completionResult{
		ConversationID: "conv-1",
		SectionID:      "sec-2",
		MessageIndex:   8,
	}, "local-1", decision.UserTurns)

	entry, ok := lookupUpstreamSession("session-c", "auth-1")
	if !ok {
		t.Fatal("成功后必须写回锚点")
	}
	if entry.conversationID != "conv-1" {
		t.Fatalf("续接后上游会话标识必须保持不变，实际 %q", entry.conversationID)
	}
	if entry.sentUserTurns != 2 {
		t.Fatalf("已发送轮次应累计为 2，实际 %d", entry.sentUserTurns)
	}
}
