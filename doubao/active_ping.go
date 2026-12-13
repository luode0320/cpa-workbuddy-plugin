package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现面板「测试」按钮的单账号活跃测试。
//
// 与定时探活的分工：本插件不做后台自动探活（豆包按账号限流，后台轮询会
// 无谓消耗配额），只保留用户手动触发的一次真实推理，用于确认账号当前可用。

// activeTestTimeout 是单次手动测试的等待上限。
//
// 测试要等首轮把会话建起来（SSE_ACK），实测 5~8 秒；20 秒用于覆盖上游排队
// 与网络抖动，超过则判定账号或链路不可用。
const activeTestTimeout = 20 * time.Second

// testPingPromptsByKind 是按能力分组的测试提示词池。
//
// 池子里放多条是为了轮换，避免同一账号反复使用同一条提示词。
var testPingPromptsByKind = map[string][]string{
	"video": {
		"生成一段海浪拍打礁石的短视频",
		"生成一段风吹树叶的短视频",
		"生成一段雨滴落在湖面的短视频",
		"生成一段云在天空飘动的短视频",
		"生成一段蜡烛燃烧的短视频",
	},
	"text": {
		"用一句话说明今天星期几",
		"请计算 17 乘以 23 的结果",
		"用一句话解释什么是光合作用",
		"请列出三种常见的编程语言",
		"用一句话描述水的三态变化",
	},
}

// testPingFallbackKind 是能力未知时使用的提示词组。
const testPingFallbackKind = "text"

// testPingCounters 是各能力提示词池的轮换游标。
//
// 按能力分开计数：共用同一个游标会让「不同能力交替测试」取到错位条目。
//
// 不能用时间取模：Windows 时钟精度约 15.6ms，纳秒值的低位在连续调用里不变，
// 取模会稳定落在同一条上（2026-11-16 实测 32 次调用只取到 1 条）。
var testPingCounters sync.Map

// testPingPromptFor 从指定能力的提示词池里取一条，每次调用都换。
//
// 取模用原子计数而不是时间：Windows 时钟精度约 15.6ms，纳秒值的低位在连续
// 调用里不变，时间取模会稳定落在同一条上（2026-11-16 实测 32 次只取到 1 条）。
// [参数] kind: 能力类型（video / text）。
// [返回] 一条短提示词。
// 最近修改时间：2026-12-13 03:50:00；改动原因：新增文本提示词组，回退能力改为 text。
func testPingPromptFor(kind string) string {
	// 1. 能力未知时回落到文本池，保证永远能取到一条提示词。
	prompts, ok := testPingPromptsByKind[kind]
	if !ok || len(prompts) == 0 {
		prompts = testPingPromptsByKind[testPingFallbackKind]
	}

	// 2. 每个能力各用一个游标，原子自增后取模。
	counter, _ := testPingCounters.LoadOrStore(kind, new(uint64))
	next := atomic.AddUint64(counter.(*uint64), 1)
	return prompts[int(next%uint64(len(prompts)))]
}

// handleModelsQuery 返回指定账号可测试的模型列表。
//
// 列表来源固定为插件别名目录（与宿主 modelForAuth 暴露的 /v1/models 同源），
// 而不是上游内部代号：代号不在能力别名里，选中后只能报「不支持的测试模型」，
// 结论与所选模型无关。上游代号仍随附在 upstream_models 供排障对照，但不作为
// 可点击项。
// [参数] req: 管理请求，query 参数 auth_index 指定账号；force=1 强制刷新上游清单。
// [返回] {models, details, source, upstream_models, upstream_error, notice}；
// 缺少 auth_index 或账号不存在时返回 {error}。
// 最近修改时间：2026-11-17 01:07:00；改动原因：工作模式别名删除，注释只提能力别名。
func handleModelsQuery(req pluginapi.ManagementRequest) map[string]any {
	authIndex := ""
	if vals := req.Query["auth_index"]; len(vals) > 0 {
		authIndex = strings.TrimSpace(vals[0])
	}
	if authIndex == "" {
		return map[string]any{"error": "auth_index 不能为空"}
	}
	force := false
	if vals := req.Query["force"]; len(vals) > 0 {
		force = strings.TrimSpace(vals[0]) == "1"
	}

	sa, errFind := findAccountForTest(authIndex)
	if errFind != nil {
		return map[string]any{"error": errFind.Error()}
	}

	// 1. 可测试模型一律取插件别名目录，保证与宿主模型目录同源。
	res := map[string]any{
		"models":  testableModelIDs(),
		"details": testableModelDetails(),
		"source":  "aliases",
	}

	// 2. 上游代号只作对照展示：它们无法映射到插件的视频别名。
	upstream, errDiscover := cachedUpstreamModels(sa, force)
	if errDiscover != nil {
		res["upstream_error"] = errDiscover.Error()
		res["notice"] = fmt.Sprintf("未能读取上游模型清单（%v），仅显示插件别名目录。", errDiscover)
		return res
	}
	codes := make([]string, 0, len(upstream))
	for _, m := range upstream {
		codes = append(codes, m.ID)
	}
	res["upstream_models"] = codes
	res["notice"] = fmt.Sprintf("列表为插件别名目录；上游另返回 %d 个内部代号，代号无法映射到具体模型，故不参与测试。", len(codes))
	return res
}

// handleTestActive 处理面板「测试」按钮发起的单账号活跃测试。
//
// 请求体：{auth_index, model?}。model 为空时使用 defaultModelID。
// [参数] req: 管理请求。
// [返回] 测试结果；失败时带 error 字段。
// 最近修改时间：2026-11-22 15:10:00；改动原因：加同账号防重入与测试冷却，避免连点放大频率风控。
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		Model     string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &body)

	authIndex := strings.TrimSpace(body.AuthIndex)
	if authIndex == "" {
		return map[string]any{"error": "auth_index 不能为空"}
	}
	sa, errFind := findAccountForTest(authIndex)
	if errFind != nil {
		return map[string]any{"error": errFind.Error()}
	}
	// 1. 同一账号在冷却窗口内只允许测试一次：连点会把同一个上游请求放大成多个。
	if wait, okBusy := claimActiveTest(sa.AuthID); !okBusy {
		return map[string]any{"error": fmt.Sprintf("该账号刚刚测试过，请等待 %d 秒后再试", int(wait.Seconds()+0.5))}
	}
	defer releaseActiveTest(sa.AuthID)

	model := strings.TrimSpace(body.Model)
	if model == "" {
		model = modelIDPrefix + defaultModelID
	}
	return runActiveTest(sa, model)
}

// activeTestCooldown 是同一账号两次手动测试之间的最小间隔。
const activeTestCooldown = 30 * time.Second

// activeTestState 记录某账号的手动测试占位情况。
type activeTestState struct {
	busy     bool
	lastAt   time.Time
	inflight int
}

var (
	activeTestMu     sync.Mutex
	activeTestStates = make(map[string]*activeTestState)
)

// claimActiveTest 尝试为某账号占住一次测试名额。
// [参数] authID: 账号标识。
// [返回] 需要等待的剩余时长；true 表示占位成功。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增，同账号手动测试去重。
func claimActiveTest(authID string) (time.Duration, bool) {
	activeTestMu.Lock()
	defer activeTestMu.Unlock()

	state := activeTestStates[authID]
	if state == nil {
		state = &activeTestState{}
		activeTestStates[authID] = state
	}
	if state.busy {
		return activeTestCooldown, false
	}
	if wait := activeTestCooldown - time.Since(state.lastAt); wait > 0 && !state.lastAt.IsZero() {
		return wait, false
	}
	state.busy = true
	state.inflight++
	return 0, true
}

// releaseActiveTest 释放某账号的测试占位并记下本次完成时间。
// [参数] authID: 账号标识。
// [返回] 无。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增，配合 claimActiveTest 收尾。
func releaseActiveTest(authID string) {
	activeTestMu.Lock()
	defer activeTestMu.Unlock()

	state := activeTestStates[authID]
	if state == nil {
		return
	}
	state.busy = false
	state.inflight--
	state.lastAt = time.Now()
}

// resetActiveTestStates 清空手动测试占位，仅测试使用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-11-22 15:10:00；改动原因：新增，用例间隔离。
func resetActiveTestStates() {
	activeTestMu.Lock()
	defer activeTestMu.Unlock()
	activeTestStates = make(map[string]*activeTestState)
}

// findAccountForTest 按账号标识定位账号。
//
// 同时接受裸 id 与带 doubao- 前缀的写法：面板下发的是 auth_id，而用户在
// 宿主侧看到的可能是去掉前缀的文件名。
// [参数] authIndex: 账号标识。
// [返回] 账号与错误。
// 最近修改时间：2026-10-17；改动原因：新增，测试账号定位。
func findAccountForTest(authIndex string) (*StoredAuth, error) {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, fmt.Errorf("读取账号失败：%w", errList)
	}
	normalized := authIndex
	if !strings.HasPrefix(normalized, doubaoAuthFilePrefix) {
		normalized = doubaoAuthFilePrefix + normalized
	}
	for _, acc := range accounts {
		if acc.AuthID == authIndex || acc.AuthID == normalized {
			return acc, nil
		}
	}
	return nil, fmt.Errorf("账号不存在：%s", authIndex)
}

// runActiveTest 对指定账号发起一次真实生成，给出可用性结论。
//
// 视频按「会话建起来了」判定，文本按「实际返回结果」判定。
// 成功判定不能只看「流里有字节」：上游在 HTTP 200 下用 STREAM_ERROR 帧表达
// 额度耗尽/限流，只看首包会把死号判成活跃。故必须解析帧语义，错误帧立即失败。
// [参数] sa: 账号；model: 客户端模型名。
// [返回] 测试结果。
// 最近修改时间：2026-12-13 03:50:00；改动原因：按能力分流提示词、判据与文案。
func runActiveTest(sa *StoredAuth, model string) map[string]any {
	// 1. 严格解析模型名：未命中别名直接失败，避免静默替换模型后给出假结论。
	mode, alias, ok := testModeForModel(model)
	if !ok {
		return map[string]any{
			"error": fmt.Sprintf("不支持的测试模型：%s（请从模型列表中选择插件别名；上游内部代号无法映射到具体模型）", model),
			"model": model,
		}
	}
	model = modelIDPrefix + alias.ID
	isVideo := mode.Kind == "video"

	start := time.Now()
	// 提示词按能力取，避免用视频任务去测文本模型。
	body := buildCompletionRequest(newRequestInput(requestInput{Account: sa, Text: testPingPromptFor(mode.Kind), Mode: mode}))

	ctx, cancel := context.WithTimeout(context.Background(), activeTestTimeout)
	defer cancel()

	var sawText bool
	var sawResume bool
	var sawOutput bool
	var preview string
	var streamErr error

	errStream := streamCompletion(ctx, sa, body, func(ev completionEvent) bool {
		switch ev.Name {
		case "STREAM_ERROR", "ERROR":
			if e, ok := parseStreamError(ev.Data); ok {
				streamErr = &upstreamError{Code: e.ErrorCode, Message: streamErrorHint(e)}
			}
			return false

		case "SSE_ACK":
			// 会话 id 说明上游真的建起了会话：视频首轮能拿到的只有这一条通路证据。
			if ackConversationID(ev.Data) != "" {
				sawResume = true
			}

		case "SSE_REPLY_END":
			// 回复已结束，不会再有产物帧：这里必须停，不再等 Keep-Alive。
			return false
		}

		// 输出命中与预览分开记：纯思考块也算输出，但没有可展示的文本。
		if text, ok := activeTestOutput(ev); ok {
			sawOutput = true
			if text != "" {
				sawText = true
				preview = text
			}
		}
		// 关键：文本帧只作记录，不得终止读取——视频首轮是「先说话、再建会话」。
		return true
	})

	elapsed := time.Since(start).Round(time.Millisecond)
	if streamErr != nil {
		return map[string]any{"error": fmt.Sprintf("测试失败（模型: %s）：%v", model, streamErr), "model": model}
	}
	if errStream != nil {
		return map[string]any{"error": fmt.Sprintf("测试失败（模型: %s）：%v", model, errStream), "model": model}
	}

	// 2. 视频按会话通路判定，文本按实际输出判定。
	if isVideo && !sawResume {
		if sawText {
			return map[string]any{
				"error": fmt.Sprintf("测试失败（模型: %s）：账号能正常出字，但上游没有建立会话（可能未投放视频能力或额度已用尽）", model),
				"model": model,
			}
		}
		return map[string]any{"error": fmt.Sprintf("测试失败（模型: %s）：上游没有返回任何输出", model), "model": model}
	}
	if !isVideo && !sawOutput {
		return map[string]any{"error": fmt.Sprintf("测试失败（模型: %s）：上游没有返回任何输出", model), "model": model}
	}

	log.Printf("[doubao] manual active test success for %s with model %s (took %v)", sa.AuthID, model, elapsed)
	message := activeTestSuccessMessage(activeTestMessageParams{
		Model: model, Kind: mode.Kind, Elapsed: elapsed, IsVideo: isVideo,
	})
	// 只追加「有意义」的预览：上游常在参数确认前后补一个句号或空白，直接拼会得到
	// 「…耗时 15.1s）：。」这种尾巴（2026-11-17 真机复验实测到）。
	if p := meaningfulPreview(preview); p != "" {
		message += "：" + truncateText(p, 40)
	}
	return map[string]any{
		"ok":      true,
		"model":   model,
		"elapsed": elapsed.String(),
		"message": message,
	}
}

// activeTestMessageParams 是测试结果文案的构造入参。
type activeTestMessageParams struct {
	Model   string
	Kind    string
	Elapsed time.Duration
	IsVideo bool
}

// activeTestSuccessMessage 按能力生成测试结果文案。
// [参数] p: 文案入参。
// [返回] 结果文案。
// 最近修改时间：2026-12-13 03:50:00；改动原因：新增，视频与文本分别给出对应文案。
func activeTestSuccessMessage(p activeTestMessageParams) string {
	if p.IsVideo {
		return fmt.Sprintf("首轮通路正常 (模型: %s, 能力: %s, 耗时: %v)：视频两段式首轮只回参数确认，能否真出片要带会话续接点再发确认轮",
			p.Model, p.Kind, p.Elapsed)
	}
	return fmt.Sprintf("测试成功 (模型: %s, 能力: %s, 耗时: %v)：模型已正常返回结果", p.Model, p.Kind, p.Elapsed)
}

// activeTestOutput 判断一帧是否携带可证明「账号能出字」的输出。
//
// 三类增量都要认（与正式对话链路同口径）：整消息、首块、补丁/增量。思考块与
// 生成块同样算输出——它们都证明上游真的开始响应，而不是空转。
// 提问回显（user_type=1）不算输出：那是上游把问题原样发回来。
// [参数] ev: 一条 SSE 事件。
// [返回] 可用于展示的文本片段与是否命中。
// 最近修改时间：2026-10-17；改动原因：新增，从测试内核抽出帧判定。
func activeTestOutput(ev completionEvent) (string, bool) {
	switch ev.Name {
	case "FULL_MSG_NOTIFY":
		var payload struct {
			Message struct {
				UserType     int             `json:"user_type"`
				ContentBlock []responseBlock `json:"content_block"`
			} `json:"message"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.Message.UserType != 2 {
			return "", false
		}
		return contentOutput(streamMessageContent{ContentBlock: payload.Message.ContentBlock})

	case "STREAM_MSG_NOTIFY":
		var payload struct {
			Content streamMessageContent `json:"content"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil {
			return "", false
		}
		return contentOutput(payload.Content)

	case "STREAM_CHUNK", "CHUNK_DELTA":
		var payload struct {
			Content streamMessageContent `json:"content"`
			PatchOp []patchOp            `json:"patch_op"`
			Delta   string               `json:"delta"`
			Text    string               `json:"text"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil {
			return "", false
		}
		// 同一帧可能同时带多种形态，按优先级取一种，避免重复判定。
		if t := strings.TrimSpace(payload.Delta); t != "" {
			return payload.Delta, true
		}
		if t := strings.TrimSpace(payload.Text); t != "" {
			return payload.Text, true
		}
		for _, op := range payload.PatchOp {
			if t := op.PatchValue.textOf(); strings.TrimSpace(t) != "" {
				return t, true
			}
			if len(collectCreationAssets(op.PatchValue.blocks(), nil)) > 0 {
				return "", true
			}
		}
		return contentOutput(payload.Content)
	}
	return "", false
}

// meaningfulPreview 去掉只有标点或空白的预览，避免在成功文案后拼出空尾巴。
//
// 上游在产物前常先发一个句号或换行，看着像「有文本」，实际不含任何信息；直接
// 拼到成功文案里会得到「…耗时 15.1s）：。」（2026-11-17 真机复验实测到）。
// [参数] text: 累积到的文本预览。
// [返回] 去掉首尾标点后仍有内容的文本；否则空串。
// 最近修改时间：2026-11-17 23:15:00；改动原因：新增，净化测试结果预览。
func meaningfulPreview(text string) string {
	trimmed := strings.TrimSpace(text)
	trimmed = strings.Trim(trimmed, "。．.，,、；;：:！!？?…~-_ ")
	return strings.TrimSpace(trimmed)
}

// ackConversationID 从 SSE_ACK 帧里取上游分配的会话 id。
//
// 视频首轮唯一的通路证据就是它：首轮不产生产物，只有会话真的建起来了，下一轮
// 才谈得上「确认后开始生成」。取不到说明上游连会话都没建，整条链路不可用。
// [参数] data: SSE_ACK 帧的 data 段。
// [返回] 会话 id；取不到返回空串。
// 最近修改时间：2026-11-17 23:10:00；改动原因：新增，视频首轮通路判据。
func ackConversationID(data []byte) string {
	var ack struct {
		AckClientMeta struct {
			ConversationID string `json:"conversation_id"`
		} `json:"ack_client_meta"`
	}
	if json.Unmarshal(data, &ack) != nil {
		return ""
	}
	return strings.TrimSpace(ack.AckClientMeta.ConversationID)
}

// contentOutput 判断一个消息内容体是否已有可见输出。
//
// 优先返回正文（用于结果预览）；只有思考内容或生成块时返回空文本但仍算命中。
// [参数] content: 消息内容体。
// [返回] 文本片段与是否命中。
// 最近修改时间：2026-10-17；改动原因：新增，三类事件共用的内容判定。
func contentOutput(content streamMessageContent) (string, bool) {
	if t := content.textOf(); strings.TrimSpace(t) != "" {
		return t, true
	}
	if content.reasoningOf() != "" {
		return "", true
	}
	if len(collectCreationAssets(content.ContentBlock, nil)) > 0 {
		return "", true
	}
	return "", false
}
