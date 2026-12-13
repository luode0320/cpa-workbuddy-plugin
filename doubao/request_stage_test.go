package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 本文件锁定「请求形态由阶段决定」这条契约。
//
// 缺陷背景：旧实现用 !resume.isZero() 推导视频确认轮，任何带续接字段的文本或
// 工作模式请求都被拼成确认形态，丢掉 local_conversation_id，上游回
// 710020202 common invalid param，宿主呈现为 503 auth_unavailable。

// stageRequestTestServer 起一个只回固定 SSE 的服务，并记录收到的请求体。
// [参数] t: 测试上下文；stream: 回给客户端的 SSE 原文。
// [返回] 服务地址、账号、收到的请求体读取函数与清理函数。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，阶段回归测试夹具。
func stageRequestTestServer(t *testing.T, stream string) (string, *StoredAuth, func() []byte, func()) {
	t.Helper()
	var captured []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	restore := swapCompletionEndpoint(srv.URL)
	return srv.URL, completionTestAccount(), func() []byte { return captured }, func() {
		restore()
		srv.Close()
	}
}

// TestWorkModeWithResumeKeepsWorkShape 校验工作模式带续接点时仍走工作形态。
//
// 这是本次缺陷的核心回归：带续接点的工作模式请求过去会被拼成视频确认形态，
// 上游回 710020202。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，锁定工作形态不被续接点改写。
func TestWorkModeWithResumeKeepsWorkShape(t *testing.T) {
	_, sa, captured, cleanup := stageRequestTestServer(t, resumeTestStream)
	defer cleanup()

	mode := generationMode{
		Kind:            "text",
		ModelItemKey:    "person-deepseek-v4-1-flash-261017",
		MemoryProfile:   "300k_230",
		TotalWindow:     "300000",
		ReasoningEffort: "3",
		WorkMode:        true,
	}
	resume := resumePoint{ConversationID: "conv-work", SectionID: "sec-work", MessageIndex: 2}

	if _, err := collectCompletionWithResume(context.Background(), completionRequestParams{
		Account: sa,
		Text:    "整理这份纪要",
		Mode:    mode,
		Resume:  resume,
	}, nil); err != nil {
		t.Fatalf("工作模式续接请求失败：%v", err)
	}

	raw := captured()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON：%v", err)
	}

	// 1. 不得出现 chat_ability：那是视频确认轮专属。
	if _, ok := body["chat_ability"]; ok {
		t.Error("工作模式请求不得带 chat_ability：带了就变成视频确认形态")
	}

	// 2. option 必须仍是工作模式：agent_mode=1 与 model_item_key 都在。
	option, _ := body["option"].(map[string]any)
	if option == nil {
		t.Fatal("请求体缺少 option 段")
	}
	if agentMode, _ := option["agent_mode"].(float64); agentMode != 1 {
		t.Errorf("工作模式 option.agent_mode 应为 1，实际 %v", option["agent_mode"])
	}
	modelConfig, _ := option["model_config"].(map[string]any)
	if key, _ := modelConfig["model_item_key"].(string); key != mode.ModelItemKey {
		t.Errorf("工作模式 model_item_key 应为 %q，实际 %q", mode.ModelItemKey, key)
	}

	// 3. client_meta 必须带 local_conversation_id：缺它上游回 710020202。
	clientMeta, _ := body["client_meta"].(map[string]any)
	if clientMeta == nil {
		t.Fatal("请求体缺少 client_meta 段")
	}
	if localConv, _ := clientMeta["local_conversation_id"].(string); localConv == "" {
		t.Error("工作模式请求必须带 local_conversation_id：缺失会被上游以 710020202 拒绝")
	}

	// 4. 续接点照常透传。
	if conv, _ := clientMeta["conversation_id"].(string); conv != "conv-work" {
		t.Errorf("conversation_id 应原样透传，实际 %q", conv)
	}
}

// TestWorkModeWithPartialResumeKeepsWorkShape 校验半残续接点也不改工作形态。
//
// 只带 section_id 或只带 message_index 的请求过去同样被误判成确认轮，
// 上游必回 710020202。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，覆盖半残续接点形态。
func TestWorkModeWithPartialResumeKeepsWorkShape(t *testing.T) {
	cases := map[string]resumePoint{
		"only_section": {SectionID: "sec-only"},
		"only_index":   {MessageIndex: 7},
	}
	for name, resume := range cases {
		t.Run(name, func(t *testing.T) {
			_, sa, captured, cleanup := stageRequestTestServer(t, resumeTestStream)
			defer cleanup()

			mode := generationMode{
				Kind:         "text",
				ModelItemKey: "person-deepseek-v4-1-flash-261017",
				WorkMode:     true,
			}
			if _, err := collectCompletionWithResume(context.Background(), completionRequestParams{
				Account: sa,
				Text:    "你好",
				Mode:    mode,
				Resume:  resume,
			}, nil); err != nil {
				t.Fatalf("工作模式请求失败：%v", err)
			}

			raw := captured()
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("请求体不是合法 JSON：%v", err)
			}
			if _, ok := body["chat_ability"]; ok {
				t.Error("半残续接点的工作模式请求不得带 chat_ability")
			}
			clientMeta, _ := body["client_meta"].(map[string]any)
			if localConv, _ := clientMeta["local_conversation_id"].(string); localConv == "" {
				t.Error("半残续接点的工作模式请求必须带 local_conversation_id")
			}
		})
	}
}

// TestVideoConfirmRequiresConversationID 校验确认轮缺会话 id 时明确报错。
//
// 上游对缺 conversation_id 的确认轮请求回 710020202；插件应在本地就报出
// 可操作错误，而不是把上游的参数错误原样转述。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，确认轮续接点硬校验。
func TestVideoConfirmRequiresConversationID(t *testing.T) {
	_, _, _, cleanup := stageRequestTestServer(t, resumeTestStream)
	defer cleanup()

	intent := requestIntent{Stage: stageVideoConfirm}

	err := validateRequestIntent(intent, resumePoint{SectionID: "sec-only"})
	if err == nil {
		t.Fatal("确认轮缺 conversation_id 必须报错")
	}
	if !strings.Contains(err.Error(), "conversation_id") {
		t.Errorf("错误文案应点名 conversation_id，实际 %q", err.Error())
	}
}

// TestVideoConfirmKeepsConfirmShape 校验确认轮形态未被重构破坏。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，确认轮形态保持。
func TestVideoConfirmKeepsConfirmShape(t *testing.T) {
	_, sa, captured, cleanup := stageRequestTestServer(t, resumeTestStream)
	defer cleanup()

	mode := generationMode{Skill: skillVideoGen, Kind: "video"}
	resume := resumePoint{ConversationID: "conv-video", SectionID: "sec-video", MessageIndex: 3}

	if _, err := collectCompletionWithResume(context.Background(), completionRequestParams{
		Account: sa,
		Text:    "确认，开始生成",
		Mode:    mode,
		Resume:  resume,
	}, nil); err != nil {
		t.Fatalf("视频确认轮失败：%v", err)
	}

	raw := captured()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON：%v", err)
	}
	if _, ok := body["chat_ability"]; !ok {
		t.Error("确认轮必须带 chat_ability，否则上游不会真正开跑")
	}
	clientMeta, _ := body["client_meta"].(map[string]any)
	if _, ok := clientMeta["local_conversation_id"]; ok {
		t.Error("确认轮 client_meta 不得带 local_conversation_id")
	}
}

// TestNewRequestIntentStages 校验阶段推导。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-13 15:35:00；改动原因：新增，阶段推导覆盖。
func TestNewRequestIntentStages(t *testing.T) {
	video := generationMode{Skill: skillVideoGen, Kind: "video"}
	work := generationMode{Kind: "text", WorkMode: true}

	cases := []struct {
		name      string
		mode      generationMode
		resume    resumePoint
		wantStage requestStage
		wantNew   bool
	}{
		{"视频首轮", video, resumePoint{}, stageFirstTurn, true},
		{"视频确认轮", video, resumePoint{ConversationID: "conv-1"}, stageVideoConfirm, false},
		{"工作首轮", work, resumePoint{}, stageFirstTurn, true},
		{"工作续接", work, resumePoint{ConversationID: "conv-1"}, stageContinuation, false},
		{"工作半残续接", work, resumePoint{SectionID: "sec-1"}, stageContinuation, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := newRequestIntent(tc.mode, tc.resume)
			if got.Stage != tc.wantStage {
				t.Errorf("阶段应为 %v，实际 %v", tc.wantStage, got.Stage)
			}
			if got.NeedCreate != tc.wantNew {
				t.Errorf("need_create 应为 %v，实际 %v", tc.wantNew, got.NeedCreate)
			}
		})
	}
}
