package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// samanthaTestAccount 构造一份只用于 samantha 通道用例的账号（值为假数据）。
// [参数] 无。
// [返回] 账号。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，samantha 用例夹具。
func samanthaTestAccount() *StoredAuth {
	return &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       doubaoAuthFilePrefix + "samanthatest",
		CookieHeader: validCookieHeader,
		BotID:        defaultBotID,
		DeviceID:     "7300000000000000011",
		WebID:        "7300000000000000012",
		WebTabID:     "00000000-0000-4000-8000-000000000002",
	}
}

// TestBuildSamanthaRequestShape 校验 samantha 请求体的关键形状。
//
// 这些键错一个上游都不报错、只回空回答，属于最难排查的静默失败，
// 因此逐项锁死：content 必须是字符串化 JSON、content_type 必须是 2001、
// attachments/references 必须存在且为空数组。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，锁定免签名通道请求契约。
func TestBuildSamanthaRequestShape(t *testing.T) {
	sa := samanthaTestAccount()
	body := buildSamanthaRequest(sa, "1+1=?", textMode(), false)

	if len(body.Messages) != 1 {
		t.Fatalf("纯文本对话只应有一条消息，实际 %d 条", len(body.Messages))
	}
	msg := body.Messages[0]
	if msg.ContentType != samanthaContentType {
		t.Errorf("content_type 应为 %d，实际 %d", samanthaContentType, msg.ContentType)
	}
	// content 必须能二次解出一个 text 字段；直接发对象会被当空消息。
	var inner map[string]string
	if errUnmarshal := json.Unmarshal([]byte(msg.Content), &inner); errUnmarshal != nil {
		t.Fatalf("content 必须是字符串化 JSON，实际 %q（%v）", msg.Content, errUnmarshal)
	}
	if inner["text"] != "1+1=?" {
		t.Errorf("content.text 应为原样文本，实际 %q", inner["text"])
	}
	if msg.Attachments == nil || msg.References == nil {
		t.Error("attachments 与 references 必须下发空数组，省略该键会被当作老客户端")
	}
	if !body.CompletionOption.NeedCreateConversation {
		t.Error("新会话必须带 need_create_conversation")
	}
	if body.CompletionOption.MemoryType != samanthaMemoryType {
		t.Errorf("memory_type 应为 %d，实际 %d", samanthaMemoryType, body.CompletionOption.MemoryType)
	}
	if body.BotID != defaultBotID {
		t.Errorf("bot_id 应回落到默认助手，实际 %q", body.BotID)
	}
	if body.LocalConversationID == "" || body.LocalMessageID == "" {
		t.Error("local_conversation_id 与 local_message_id 不能为空")
	}

	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		t.Fatalf("请求体必须可序列化：%v", errMarshal)
	}
	// 顶层不得出现 client_meta：那是 /chat/completion 的形状，混用会被判协议不符。
	if strings.Contains(string(raw), "client_meta") {
		t.Error("samantha 请求体不应出现 client_meta")
	}
}

// TestSamanthaModeExtOnlyWithSelection 校验模型选型扩展的出现条件。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，锁定 ext 出现条件。
func TestSamanthaModeExtOnlyWithSelection(t *testing.T) {
	if ext := samanthaModelExt(textMode(), "0"); ext != nil {
		t.Errorf("无选型时不应带 ext，实际 %+v", ext)
	}
	mode := textMode()
	mode.ModelItemKey = "item-key-for-test"
	mode.WorkMode = true
	ext := samanthaModelExt(mode, "1")
	if ext == nil {
		t.Fatal("有选型时必须带 ext，否则模型会静默退回账号默认值")
	}
	if ext["model_item_key"] != "item-key-for-test" {
		t.Errorf("model_item_key 应原样透传，实际 %v", ext["model_item_key"])
	}
	// agent_mode 对方用 selection.AgentMode（工作模式为 "1"）；字符串形态不可省略。
	if ext["agent_mode"] != "1" {
		t.Errorf("工作模式 agent_mode 应为字符串 \"1\"，实际 %v", ext["agent_mode"])
	}
	if ext["model_extra_params"] != "{}" {
		t.Errorf("model_extra_params 必须是字符串化 JSON，实际 %v", ext["model_extra_params"])
	}
}

// TestParseSamanthaFrameIntegerEventType 校验整数 event_type 的解析。
//
// 曾经的错误实现按字符串解 event_type，结果每一帧都被当空事件丢掉，
// 表现是「上游 200 但一个字都没有」。本用例锁死整数形态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，锁定事件类型为整数。
func TestParseSamanthaFrameIntegerEventType(t *testing.T) {
	// 1. 正文帧：message.content 是对象。
	frame, ok := parseSamanthaFrame([]byte(`{"event_type":2001,"event_data":{"message":{"content":{"text":"你好"},"content_type":2001}}}`))
	if !ok {
		t.Fatal("整数 event_type 必须能解析")
	}
	if frame.Text != "你好" {
		t.Errorf("正文应为 %q，实际 %q", "你好", frame.Text)
	}

	// 2. 正文帧：message.content 是二次编码的字符串。
	innerContent, _ := json.Marshal(map[string]string{"text": "世界"})
	reencoded, _ := json.Marshal(map[string]any{
		"event_type": 2001,
		"event_data": map[string]any{
			"message": map[string]any{"content": string(innerContent), "content_type": 2001},
		},
	})
	frame, ok = parseSamanthaFrame(reencoded)
	if !ok || frame.Text != "世界" {
		t.Errorf("二次编码的 content 也必须解出正文，实际 ok=%v text=%q", ok, frame.Text)
	}

	// 3. 思考帧。
	frame, ok = parseSamanthaFrame([]byte(`{"event_type":10040,"event_data":{"message":{"content":{"think":"先算一步"},"content_type":10040}}}`))
	if !ok || frame.Think != "先算一步" {
		t.Errorf("思考内容应被解出，实际 ok=%v think=%q", ok, frame.Think)
	}

	// 4. 结束帧。
	frame, ok = parseSamanthaFrame([]byte(`{"event_type":2003,"event_data":{}}`))
	if !ok || !frame.Finished {
		t.Error("event_type=2003 必须识别为结束帧")
	}

	// 5. 失败帧。
	frame, ok = parseSamanthaFrame([]byte(`{"event_type":2005,"event_data":"blocked"}`))
	if !ok || frame.Failure != "blocked" {
		t.Errorf("失败帧应带出原因，实际 ok=%v failure=%q", ok, frame.Failure)
	}

	// 6. 字符串形态的 event_type 必须不被误认。
	if _, ok := parseSamanthaFrame([]byte(`{"event_type":"2001","event_data":{}}`)); ok {
		t.Error("字符串 event_type 属于畸形帧，不应解析成功")
	}
}

// TestSamanthaFailureKeepsErrorCode 校验失败帧的业务码不被丢弃。
//
// 只带文案会让 failover.go 的 shouldRotate 看到 code=0，账号永远不换，
// 表现是「一个被风控的号被反复使用、每次都失败」。此处锁死 code 透传。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 18:10:00；改动原因：新增，锁定失败帧业务码。
func TestSamanthaFailureKeepsErrorCode(t *testing.T) {
	frame, ok := parseSamanthaFrame([]byte(`{"event_type":2005,"event_data":{"code":710022004,"message":"rate limited"}}`))
	if !ok || !frame.Finished {
		t.Fatalf("失败帧必须被识别并终止，实际 ok=%v finished=%v", ok, frame.Finished)
	}
	if frame.Code != 710022004 {
		t.Errorf("业务码必须原样带回，实际 %d", frame.Code)
	}
	if !shouldRotate(0, frame.Code) {
		t.Error("710022004 应触发换号，否则被风控的账号会被反复复用")
	}
	if frame.Failure == "" {
		t.Error("失败帧必须带出面向用户的文案")
	}
}

// TestParseSamanthaFrameRoutesByContentType 校验正文与思考按 content_type 分流。
//
// 同帧同时带 text 与 think 时若不看类型，思考内容会被当正文拼进回答。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 18:10:00；改动原因：新增，锁定 content_type 路由。
func TestParseSamanthaFrameRoutesByContentType(t *testing.T) {
	// 10040：纯思考，text 字段即便存在也不应进正文。
	frame, ok := parseSamanthaFrame([]byte(`{"event_type":2001,"event_data":{"message":{"content":{"think":"想","text":"不该进正文"},"content_type":10040}}}`))
	if !ok {
		t.Fatal("10040 帧必须能解析")
	}
	if frame.Text != "" {
		t.Errorf("10040 帧的 text 不应进入正文，实际 %q", frame.Text)
	}
	if frame.Think != "想" {
		t.Errorf("10040 帧应解出思考内容，实际 %q", frame.Think)
	}

	// 2008：混合帧，两段都要。
	frame, ok = parseSamanthaFrame([]byte(`{"event_type":2001,"event_data":{"message":{"content":{"think":"想","text":"正文"},"content_type":2008}}}`))
	if !ok || frame.Text != "正文" || frame.Think != "想" {
		t.Errorf("2008 混合帧应同时解出正文与思考，实际 ok=%v text=%q think=%q", ok, frame.Text, frame.Think)
	}

	// 2001：纯文本帧。
	frame, ok = parseSamanthaFrame([]byte(`{"event_type":2001,"event_data":{"message":{"content":{"text":"只有正文"},"content_type":2001}}}`))
	if !ok || frame.Text != "只有正文" || frame.Think != "" {
		t.Errorf("2001 帧只应有正文，实际 ok=%v text=%q think=%q", ok, frame.Text, frame.Think)
	}
}

// TestCollectSamanthaStreamsText 用 httptest 走通 samantha 的完整发流与聚合。
//
// 覆盖四件事：请求路径与 Content-Type、body 形状、SSE 解包、正文聚合。
// 这是本通道唯一的自动化证据；真实上游是否接受该形状未经实测（生产无账号）。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，免签名通道端到端用例。
func TestCollectSamanthaStreamsText(t *testing.T) {
	var gotPath, gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 分三帧：思考 → 正文两块 → 结束。
		_, _ = io.WriteString(w, "data: {\"event_type\":10040,\"event_data\":{\"message\":{\"content\":{\"think\":\"想一想\"},\"content_type\":10040}}}\n\n")
		_, _ = io.WriteString(w, "data: {\"event_type\":2001,\"event_data\":{\"message\":{\"content\":{\"text\":\"答案是\"},\"content_type\":2001}}}\n\n")
		_, _ = io.WriteString(w, "data: {\"event_type\":2001,\"event_data\":{\"message\":{\"content\":{\"text\":\"2\"},\"content_type\":2001}}}\n\n")
		_, _ = io.WriteString(w, "data: {\"event_type\":2003,\"event_data\":{}}\n\n")
	}))
	defer srv.Close()

	// 覆盖端点必须带上真实路径：samanthaCompletionPath 是端点契约的一部分。
	restoreEndpoint := swapSamanthaEndpoint(srv.URL + samanthaCompletionPath)
	defer restoreEndpoint()
	restoreThrottle := swapThrottleSetting(testThrottleSetting(2, 0, time.Millisecond))
	defer restoreThrottle()

	sa := samanthaTestAccount()
	var deltas []string
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	res, errRun := collectSamanthaWithResume(ctx, sa, "1+1=?", textMode(), func(delta string) {
		deltas = append(deltas, delta)
	})
	if errRun != nil {
		t.Fatalf("samantha 通道应成功，实际 %v", errRun)
	}

	if gotPath != samanthaCompletionPath {
		t.Errorf("请求路径应为 %q，实际 %q", samanthaCompletionPath, gotPath)
	}
	if gotContentType != contentTypeJSON {
		t.Errorf("Content-Type 应为纯 application/json，实际 %q", gotContentType)
	}
	if !strings.Contains(gotBody, "completion_option") || strings.Contains(gotBody, "client_meta") {
		t.Errorf("请求体形状不符：%s", truncateText(gotBody, 200))
	}
	if res.Text != "答案是2" {
		t.Errorf("正文应聚合为 %q，实际 %q", "答案是2", res.Text)
	}
	if res.Reasoning != "想一想" {
		t.Errorf("思考内容应聚合为 %q，实际 %q", "想一想", res.Reasoning)
	}
	if len(deltas) != 2 || deltas[0] != "答案是" || deltas[1] != "2" {
		t.Errorf("增量回调应按帧顺序触发，实际 %v", deltas)
	}
}

// TestUseSamanthaDialogGuards 校验通道选择的三个必要条件。
//
// 视频与续接请求走 samantha 会静默丢能力（没有 chat_ability、没有续接三元组），
// 因此这两条必须是硬性排除而不是依赖配置。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，锁定通道排除条件。
func TestUseSamanthaDialogGuards(t *testing.T) {
	restore := swapConfigForTest(samanthaConfig())
	defer restore()

	if useSamanthaDialog(textMode(), resumePoint{}, false) != true {
		t.Error("配了 samantha 且是新会话时，对话应走 samantha")
	}

	video := textMode()
	video.Kind = "video"
	video.Skill = skillVideoGen
	if useSamanthaDialog(video, resumePoint{}, false) {
		t.Error("视频链路必须排除 samantha")
	}

	if useSamanthaDialog(textMode(), resumePoint{ConversationID: "conv-1"}, false) {
		t.Error("续接请求必须排除 samantha")
	}

	// 带图片的请求必须走 /chat/completion：samantha 没有附件块，图片会被静默丢掉。
	if useSamanthaDialog(textMode(), resumePoint{}, true) {
		t.Error("带图片的请求必须排除 samantha")
	}

	// 未配置时不走 samantha：缺省是 chat。
	cfg := samanthaConfig()
	cfg.DialogEndpoint = dialogEndpointChat
	restoreChat := swapConfigForTest(cfg)
	defer restoreChat()
	if useSamanthaDialog(textMode(), resumePoint{}, false) {
		t.Error("缺省配置必须走 chat 通道")
	}
}

// samanthaConfig 返回一份把对话端点切到 samantha 的配置。
// [参数] 无。
// [返回] 配置副本。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，用例配置夹具。
func samanthaConfig() Config {
	cfg := defaultConfig()
	cfg.DialogEndpoint = dialogEndpointSamantha
	return cfg
}

// swapConfigForTest 临时替换运行期配置，返回恢复函数。
// [参数] cfg: 替换后的配置。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-12 17:30:00；改动原因：新增，用例注入配置。
func swapConfigForTest(cfg Config) func() {
	saved, _ := activeConfig.Load().(Config)
	activeConfig.Store(cfg)
	return func() { activeConfig.Store(saved) }
}
