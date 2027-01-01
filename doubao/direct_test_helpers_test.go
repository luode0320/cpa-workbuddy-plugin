package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// isolateAccounts 把账号目录指向临时目录，并在测试结束后恢复。
// [参数] t: 测试上下文。
// [返回] 临时目录路径。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用测试账号目录隔离。
func isolateAccounts(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := getAccountsDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir(prev) })
	return dir
}

// resetLoginSessions 清空扫码登录会话表。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：扫码会话不再依赖子进程，只清理内存表。
func resetLoginSessions() {
	scanLoginSessionsMu.Lock()
	scanLoginSessions = make(map[string]*scanLoginSession)
	scanLoginSessionsMu.Unlock()
}

// decodeEnvelopeResult 解析信封里的 result。
// [参数] t: 测试上下文；raw: 信封 JSON；dst: 目标结构。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，测试断言辅助。
func decodeEnvelopeResult(t *testing.T, raw []byte, dst any) {
	t.Helper()
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		t.Fatalf("信封解析失败：%v（原文 %s）", errUnmarshal, truncateText(string(raw), 200))
	}
	if !env.OK {
		t.Fatalf("信封 ok=false：%s", truncateText(string(raw), 200))
	}
	if errUnmarshal := json.Unmarshal(env.Result, dst); errUnmarshal != nil {
		t.Fatalf("result 解析失败：%v（原文 %s）", errUnmarshal, truncateText(string(env.Result), 200))
	}
}

// decodeManagementBody 解析管理响应信封并取出管理响应体 JSON。
// [参数] t: 测试上下文；raw: 响应信封。
// [返回] 管理响应与响应体对象。
// 最近修改时间：2027-01-03 10:00:00；改动原因：管理路由断言辅助复用。
func decodeManagementBody(t *testing.T, raw []byte) (pluginapi.ManagementResponse, map[string]any) {
	t.Helper()
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		t.Fatalf("管理信封异常：err=%v raw=%s", errUnmarshal, truncateText(string(raw), 300))
	}
	var resp pluginapi.ManagementResponse
	if errUnmarshal := json.Unmarshal(env.Result, &resp); errUnmarshal != nil {
		t.Fatalf("管理响应解析失败：%v", errUnmarshal)
	}
	var body map[string]any
	if len(resp.Body) > 0 {
		_ = json.Unmarshal(resp.Body, &body)
	}
	return resp, body
}

// decodeMgmtBody 取出管理响应体文本。
// [参数] t: 测试上下文；raw: 响应信封。
// [返回] 响应体文本。
// 最近修改时间：2026-10-17；改动原因：新增，测试断言辅助。
func decodeMgmtBody(t *testing.T, raw []byte) string {
	t.Helper()
	resp, _ := decodeManagementBody(t, raw)
	return string(resp.Body)
}

// truncateText 按字符数截断文本用于失败输出。
// [参数] s: 原文；n: 最大字符数。
// [返回] 截断后的文本。
// 最近修改时间：2026-10-17；改动原因：新增，防止断言失败输出过长。
func truncateText(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// truncateForTest 是测试日志用的文本截断入口。
// [参数] s: 原文。
// [返回] 截断后的文本。
// 最近修改时间：2026-10-17；改动原因：沿用旧测试辅助名称。
func truncateForTest(s string) string {
	return truncateText(s, 300)
}

// mustJSON 把测试对象序列化为 JSON，失败直接终止用例。
// [参数] t: 测试上下文；v: 待序列化对象。
// [返回] JSON 字节。
// 最近修改时间：2026-10-17；改动原因：新增，测试请求构造辅助。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		t.Fatalf("序列化测试对象失败：%v", errMarshal)
	}
	return raw
}

// useFakeDirectClient 把直连客户端指向本进程测试服务并重置模型缓存与配置。
// [参数] t: 测试上下文；handler: 测试服务处理函数。
// [返回] 注入的直连客户端。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连协议与执行器测试共用夹具。
func useFakeDirectClient(t *testing.T, handler http.HandlerFunc) *directClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := &directClient{
		httpClient:      srv.Client(),
		siteBaseURL:     srv.URL,
		passportBaseURL: srv.URL,
		now:             time.Now,
	}
	prevFactory := directClientFactory
	directClientFactory = func() *directClient { return client }
	t.Cleanup(func() { directClientFactory = prevFactory })
	resetDirectModelCache()
	t.Cleanup(resetDirectModelCache)
	prevCfg, _ := activeConfig.Load().(Config)
	activeConfig.Store(defaultConfig())
	t.Cleanup(func() { activeConfig.Store(prevCfg) })
	return client
}

// testDirectCookie 是测试账号使用的登录 Cookie。
const testDirectCookie = "sessionid=test-session-id; ttwid=test-ttwid"

// writeTestDirectAccount 在隔离账号目录写入一个含有效 Cookie 的直连测试账号。
// [参数] t: 测试上下文；authID: 账号标识；label: 账号标签。
// [返回] 账号文件路径。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连测试账号夹具。
func writeTestDirectAccount(t *testing.T, authID, label string) string {
	t.Helper()
	sa := &StoredAuth{
		Type:         providerName,
		Provider:     providerName,
		AuthID:       authID,
		CookieHeader: testDirectCookie,
		DeviceID:     "7123456789012345",
		WebID:        "7612345678901234567",
		FP:           "verify_7123456789012345",
		IID:          "7123456789012345",
		Label:        label,
		CreatedAt:    "2027-01-01T00:00:00Z",
		UpdatedAt:    "2027-01-01T00:00:00Z",
	}
	target := resolveAuthFilePath(authID, "")
	if errWrite := writeAuthFileDirect(target, sa); errWrite != nil {
		t.Fatalf("写入测试账号失败：%v", errWrite)
	}
	return target
}

// testBriefModelsBody 是 brief_list 接口的最小可用响应。
const testBriefModelsBody = `{"code":0,"msg":"success","data":{"entry_list":[{"action_type":11,"action_bar_key":"coco_deep_thinking","active_switch_conf":{"use_menu_conf_v2":true,"menu_conf_v2":{"default_select_mode_map":{"new_office":{"mode_id":"3"}},"mode_list":{"item_list":[{"mode_id":"3","agent_mode":1,"support_models":[]}]},"model_list":{"item_list":[{"item_id":"9","model_item_key":"9","name":"Auto","reasoning_effort_config":{"default_level":4,"option_list":[{"level":3},{"level":4},{"level":5}]}},{"item_id":"person-deepseek-v4-1-flash-261017","model_item_key":"person-deepseek-v4-1-flash-261017","name":"DeepSeek V4.1 Flash","reasoning_effort_config":{"default_level":5,"option_list":[{"level":3},{"level":4},{"level":5}]},"model_extra_params":{"provider_id":"deepseek"}}]}},"switch_memory_v2":{"default_select_model_by_mode_id":{"3":{"item_id":"9","model_item_key":"9"}},"default_reasoning_effort":4}}}]}}`

// testDirectTextSSE 是返回思考与正文的标准 SSE 流。
const testDirectTextSSE = "event: SSE_ACK\ndata: {\"ack_client_meta\":{\"conversation_id\":\"conv-123\"}}\n\n" +
	"event: STREAM_CHUNK\ndata: {\"patch_op\":[{\"patch_value\":{\"content_block\":[{\"block_type\":10040,\"content\":{}}]}}]}\n\n" +
	"event: STREAM_CHUNK\ndata: {\"patch_op\":[{\"patch_value\":{\"content_block\":[{\"block_type\":10000,\"content\":{\"text_block\":{\"text\":\"先思考\"}}}]}}]}\n\n" +
	"event: STREAM_CHUNK\ndata: {\"patch_op\":[{\"patch_value\":{\"content_block\":[{\"block_type\":10040,\"content\":{}}]}}]}\n\n" +
	"event: STREAM_CHUNK\ndata: {\"patch_op\":[{\"patch_value\":{\"content_block\":[{\"block_type\":10000,\"content\":{\"text_block\":{\"text\":\"你好，世界\"}}}]}}]}\n\n" +
	"event: SSE_REPLY_END\ndata: {\"end_type\":3}\n\n"

// directTestRecorder 记录假上游收到的请求与负载。
type directTestRecorder struct {
	mu         sync.Mutex
	modelCalls int
	chatBodies []map[string]any
	headerList []http.Header
	queryList  []string
}

// recordModel 记录一次模型目录请求。
// [参数] r: 请求。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试断言上游访问。
func (rec *directTestRecorder) recordModel(r *http.Request) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.modelCalls++
}

// recordChat 记录一次对话请求负载。
// [参数] r: 请求；body: 解码后的请求体。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试断言请求体字段。
func (rec *directTestRecorder) recordChat(r *http.Request, body map[string]any) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.chatBodies = append(rec.chatBodies, body)
	rec.headerList = append(rec.headerList, r.Header.Clone())
	rec.queryList = append(rec.queryList, r.URL.RawQuery)
}

// snapshotChatBodies 返回已记录的对话请求体副本。
// [参数] 无。
// [返回] 请求体副本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试断言辅助。
func (rec *directTestRecorder) snapshotChatBodies() []map[string]any {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]map[string]any(nil), rec.chatBodies...)
}

// writeSSEResponse 写出标准 SSE 文本响应。
// [参数] w: 响应写入器；body: SSE 文本。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，测试假上游响应辅助。
func writeSSEResponse(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}
