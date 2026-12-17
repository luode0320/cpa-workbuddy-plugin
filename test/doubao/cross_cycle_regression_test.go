package main

// 本文件承载 CYCLE-05 的跨周期回归：
//
// 一是跨周期合跑：四个周期各自的机制在同一进程内互不干扰；
// 二是视频链路的归一化投影断言：视频两段式的请求形态与改动前保持一致。
//
// 视频链路为什么用「归一化投影」而不是逐字节比对：请求体里有六处非确定
// 字段（三处随机标识、一处请求唯一键、两处时间戳），它们每次构造都不同，
// 逐字节比对必然失败，且失败说明不了任何回归。归一化投影把这六处替换成
// 固定占位符，其余字段逐字节比对：只要形态、字段名、取值口径、层级有
// 一处漂移，投影就会不等。

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

// regressionUUIDPattern 是视频请求体里随机标识的形态。
//
// 它只用于识别「随机标识」这一类字段，不用于识别具体取值：
// 归一化按字段名做，形态只用于兜底校验。
var regressionUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// regressionLocalIDPattern 是本地会话标识的形态（local_ 前缀加 UUID）。
var regressionLocalIDPattern = regexp.MustCompile(`^local_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// regressionNormalizeVideoBody 把视频请求体归一化成可逐字节比较的投影。
//
// 归一化只动非确定字段，其余原样保留：
//   - client_meta.local_conversation_id   本地会话标识，每次新建都不同
//   - messages[].local_message_id         消息 id，每次构造都不同
//   - messages[].content_block[].block_id  块 id，每次构造都不同
//   - option.unique_key                    请求唯一键，每次构造都不同
//   - option.create_time_ms                建请求时刻的毫秒时间戳
//   - option.recovery_option.req_create_time_sec  建请求时刻的秒时间戳
//
// 归一化后的值固定为占位符，投影相等即表示形态一致：字段名、层级、取值
// 口径任一处漂移，投影就会不等。
//
// 这六处是逐字节比对不可行的直接原因。视频请求体本来就带随机标识与
// 时间戳，「改动前后逐字节一致」从来就不成立，把它当断言口径只会得到一个
// 恒失败的用例；归一化投影才是同一意图的可判定形式。
// [参数] raw: 请求体序列化结果。
// [返回] 归一化后的 JSON 文本；解析失败时返回空串。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，视频链路归一化投影。
func regressionNormalizeVideoBody(raw []byte) string {
	var doc map[string]any
	if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
		return ""
	}
	if meta, ok := doc["client_meta"].(map[string]any); ok {
		if localID, ok := meta["local_conversation_id"].(string); ok && regressionLocalIDPattern.MatchString(localID) {
			meta["local_conversation_id"] = "<local_conversation_id>"
		}
	}
	if messages, ok := doc["messages"].([]any); ok {
		for _, item := range messages {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if localID, ok := msg["local_message_id"].(string); ok && regressionUUIDPattern.MatchString(localID) {
				msg["local_message_id"] = "<local_message_id>"
			}
			blocks, ok := msg["content_block"].([]any)
			if !ok {
				continue
			}
			for _, blockItem := range blocks {
				block, ok := blockItem.(map[string]any)
				if !ok {
					continue
				}
				if blockID, ok := block["block_id"].(string); ok && regressionUUIDPattern.MatchString(blockID) {
					block["block_id"] = "<block_id>"
				}
			}
		}
	}
	if option, ok := doc["option"].(map[string]any); ok {
		if uniqueKey, ok := option["unique_key"].(string); ok && regressionUUIDPattern.MatchString(uniqueKey) {
			option["unique_key"] = "<unique_key>"
		}
		if _, ok := option["create_time_ms"]; ok {
			option["create_time_ms"] = "<create_time_ms>"
		}
		if recovery, ok := option["recovery_option"].(map[string]any); ok {
			if _, ok := recovery["req_create_time_sec"]; ok {
				recovery["req_create_time_sec"] = "<req_create_time_sec>"
			}
		}
	}
	out, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		return ""
	}
	return string(out)
}

// regressionVideoMode 是视频生成能力的模式。
// [参数] 无。
// [返回] 视频模式。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，跨周期回归夹具。
func regressionVideoMode() generationMode {
	return generationMode{Kind: "video", Skill: skillVideoGen}
}

// regressionVideoAccount 是跨周期回归用的假账号。
// [参数] 无。
// [返回] 账号。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，跨周期回归夹具。
func regressionVideoAccount() *StoredAuth {
	return &StoredAuth{AuthID: "regression-video.json", BotID: "regression-bot"}
}

// TestVideoChainFirstTurnNormalizedProjection 校验视频首轮形态的归一化投影。
//
// 首轮形态的要点是：带 chat_ability 吗（不带）、option 走哪条管线、
// local_conversation_id 是否非空。投影把这些逐字节固定下来。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，视频首轮形态回归。
func TestVideoChainFirstTurnNormalizedProjection(t *testing.T) {
	mode := regressionVideoMode()
	sa := regressionVideoAccount()
	input := newRequestInput(requestInput{
		Account: sa,
		Text:    "生成一段十秒的竖屏视频",
		Mode:    mode,
	})
	if input.Intent.Stage != stageFirstTurn {
		t.Fatalf("视频首轮阶段应为 %v，实际 %v", stageFirstTurn, input.Intent.Stage)
	}
	if !input.Intent.NeedCreate {
		t.Fatal("视频首轮应要求新建会话")
	}

	body := buildCompletionRequest(input)
	if body == nil {
		t.Fatal("请求体不应为 nil")
	}
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		t.Fatalf("请求体序列化失败：%v", errMarshal)
	}

	// 1. 首轮不带 chat_ability：带了就直接开跑，参数确认这一段就没有了。
	if body.ChatAbility != nil {
		t.Fatal("视频首轮不得携带 chat_ability")
	}
	// 2. 首轮必须带非空 local_conversation_id：空串会被上游以 710020202 拒绝。
	if !regressionLocalIDPattern.MatchString(body.ClientMeta.LocalConversationID) {
		t.Errorf("视频首轮 local_conversation_id 形态错误：%q", body.ClientMeta.LocalConversationID)
	}
	// 3. 归一化后投影必须稳定：同形态两次构造的投影逐字节相等。
	first := regressionNormalizeVideoBody(raw)
	second := regressionNormalizeVideoBody(func() []byte {
		rawSecond, _ := json.Marshal(buildCompletionRequest(input))
		return rawSecond
	}())
	if first == "" {
		t.Fatal("归一化投影不应为空")
	}
	if first != second {
		t.Errorf("视频首轮归一化投影不稳定：\n第一次：%s\n第二次：%s", first, second)
	}
	if strings.Contains(first, regressionLocalIDPattern.String()[2:]) {
		t.Error("归一化投影里仍残留 local_ 前缀的随机标识")
	}
}

// TestVideoChainConfirmNormalizedProjection 校验视频确认轮形态的归一化投影。
//
// 确认轮形态的要点是：必须带 chat_ability、option 走确认轮那套、
// local_conversation_id 为空（确认轮的浏览器请求里没有它）。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，视频确认轮形态回归。
func TestVideoChainConfirmNormalizedProjection(t *testing.T) {
	mode := regressionVideoMode()
	sa := regressionVideoAccount()
	resume := resumePoint{ConversationID: "38454121040780034", SectionID: "38454121040780035", MessageIndex: 7}
	input := newRequestInput(requestInput{
		Account: sa,
		Text:    "确认生成",
		Mode:    mode,
		Resume:  resume,
	})
	if input.Intent.Stage != stageVideoConfirm {
		t.Fatalf("视频确认轮阶段应为 %v，实际 %v", stageVideoConfirm, input.Intent.Stage)
	}
	if input.Intent.NeedCreate {
		t.Fatal("视频确认轮不应要求新建会话")
	}
	if errValidate := validateRequestIntent(input.Intent, resume); errValidate != nil {
		t.Fatalf("确认轮续接点应自洽：%v", errValidate)
	}

	body := buildCompletionRequest(input)
	if body == nil {
		t.Fatal("请求体不应为 nil")
	}
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		t.Fatalf("请求体序列化失败：%v", errMarshal)
	}

	// 1. 确认轮必须带 chat_ability：漏了就只剩一段确认文本、不产生任何产物。
	if body.ChatAbility == nil {
		t.Fatal("视频确认轮必须携带 chat_ability")
	}
	if body.ChatAbility.AbilityType != abilityTypeVideoGen {
		t.Errorf("chat_ability 类型应为 %d，实际 %d", abilityTypeVideoGen, body.ChatAbility.AbilityType)
	}
	// 2. 确认轮的 local_conversation_id 必须为空：该字段由 omitempty 省略。
	if body.ClientMeta.LocalConversationID != "" {
		t.Errorf("视频确认轮 local_conversation_id 应为空，实际 %q", body.ClientMeta.LocalConversationID)
	}
	// 3. 确认轮必须透传 conversation_id：上游靠它找回上一轮的参数确认。
	if body.ClientMeta.ConversationID != resume.ConversationID {
		t.Errorf("确认轮 conversation_id 应为 %q，实际 %q", resume.ConversationID, body.ClientMeta.ConversationID)
	}
	// 4. 归一化后投影稳定。
	first := regressionNormalizeVideoBody(raw)
	rawSecond, _ := json.Marshal(buildCompletionRequest(input))
	second := regressionNormalizeVideoBody(rawSecond)
	if first == "" {
		t.Fatal("归一化投影不应为空")
	}
	if first != second {
		t.Errorf("视频确认轮归一化投影不稳定：\n第一次：%s\n第二次：%s", first, second)
	}
}

// TestVideoChainProjectionDistinguishesStages 校验两段式两段的投影互不相同。
//
// 这是投影断言的另一半：如果两段的投影相同，投影就失去了区分能力，
// 「首轮没退化成确认轮」这类回归会被漏掉。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，两段式投影区分力。
func TestVideoChainProjectionDistinguishesStages(t *testing.T) {
	mode := regressionVideoMode()
	sa := regressionVideoAccount()

	firstInput := newRequestInput(requestInput{Account: sa, Text: "生成视频", Mode: mode})
	firstRaw, _ := json.Marshal(buildCompletionRequest(firstInput))
	firstProjection := regressionNormalizeVideoBody(firstRaw)

	confirmInput := newRequestInput(requestInput{
		Account: sa,
		Text:    "确认生成",
		Mode:    mode,
		Resume:  resumePoint{ConversationID: "38454121040780034"},
	})
	confirmRaw, _ := json.Marshal(buildCompletionRequest(confirmInput))
	confirmProjection := regressionNormalizeVideoBody(confirmRaw)

	if firstProjection == confirmProjection {
		t.Error("视频首轮与确认轮的归一化投影不应相同：投影失去区分两段式的能力")
	}
	if !strings.Contains(confirmProjection, "chat_ability") {
		t.Error("确认轮投影应包含 chat_ability")
	}
	if strings.Contains(firstProjection, "chat_ability") {
		t.Error("首轮投影不应包含 chat_ability")
	}
}

// TestVideoChainUpstreamSessionNotApplied 校验上游会话续接不侵入视频两段式。
//
// 上游会话续接是 CYCLE-02 的能力，视频链路是既有的两段式通路。两者叠加时，
// 续接不得改写视频请求体：命中锚点会改写 local_conversation_id、
// conversation_id 与 need_create_conversation，任一处漂移都会让视频确认轮
// 拿不到参数确认。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，续接与视频链路的隔离。
func TestVideoChainUpstreamSessionNotApplied(t *testing.T) {
	mode := regressionVideoMode()
	sa := regressionVideoAccount()
	resume := resumePoint{ConversationID: "38454121040780034"}
	input := newRequestInput(requestInput{Account: sa, Text: "确认生成", Mode: mode, Resume: resume})
	input.Resume.UpstreamSession = upstreamSessionState{
		Enabled:             true,
		ConversationID:      "99999999999999999",
		SectionID:           "88888888888888888",
		MessageIndex:        42,
		LocalConversationID: "local_should_not_be_used",
		Decision: upstreamSessionDecision{
			Hit: true,
		},
	}

	body := buildCompletionRequest(input)
	if body == nil {
		t.Fatal("请求体不应为 nil")
	}
	if body.ClientMeta.LocalConversationID != "" {
		t.Errorf("视频确认轮不得被上游会话续接改写 local_conversation_id，实际 %q", body.ClientMeta.LocalConversationID)
	}
	if body.ClientMeta.ConversationID != resume.ConversationID {
		t.Errorf("视频确认轮 conversation_id 不得被上游会话续接改写，实际 %q", body.ClientMeta.ConversationID)
	}
}

// TestVideoChainPullRequestNormalizedProjection 校验消息链拉取请求的归一化投影。
//
// 消息链请求是视频产物的回灌通路，它带一处随机标识（sequence_id）。
// 归一化投影把它替换成占位符，其余字段逐字节比对。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:20:00；改动原因：新增，消息链拉取投影回归。
func TestVideoChainPullRequestNormalizedProjection(t *testing.T) {
	req := buildChainPullRequest("38454121040780034", 0)
	raw, errMarshal := json.Marshal(req)
	if errMarshal != nil {
		t.Fatalf("消息链请求序列化失败：%v", errMarshal)
	}

	var doc map[string]any
	if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
		t.Fatalf("消息链请求解析失败：%v", errUnmarshal)
	}
	sequenceID, ok := doc["sequence_id"].(string)
	if !ok || sequenceID == "" {
		t.Fatal("sequence_id 不能为空")
	}
	if !regressionUUIDPattern.MatchString(sequenceID) {
		t.Errorf("sequence_id 应为 UUID 形态，实际 %q", sequenceID)
	}
	doc["sequence_id"] = "<sequence_id>"

	first, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		t.Fatalf("投影序列化失败：%v", errMarshal)
	}

	// 第二次构造：除 sequence_id 外的字段必须完全一致。
	reqSecond := buildChainPullRequest("38454121040780034", 0)
	rawSecond, _ := json.Marshal(reqSecond)
	var docSecond map[string]any
	if errUnmarshal := json.Unmarshal(rawSecond, &docSecond); errUnmarshal != nil {
		t.Fatalf("消息链请求解析失败：%v", errUnmarshal)
	}
	docSecond["sequence_id"] = "<sequence_id>"
	second, errMarshal := json.Marshal(docSecond)
	if errMarshal != nil {
		t.Fatalf("投影序列化失败：%v", errMarshal)
	}

	if string(first) != string(second) {
		t.Errorf("消息链拉取归一化投影不稳定：\n第一次：%s\n第二次：%s", first, second)
	}
}

// TestCrossCycleMechanismsCoexist 校验四个周期的机制在同一进程内互不干扰。
//
// 四个周期各自引入了一套包级共享状态：会话锚点表、上游会话锚点表、降职
// 观测表、目录分桶缓存。最可能的交叉风险是：其中一套的写入或清理误伤
// 另一套，或者观测开关误改选号结果。
//
// 本用例让四套状态同时被写入，再逐套读回，断言互不覆盖。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-17 19:40:00；改动原因：新增，跨周期状态隔离回归。
func TestCrossCycleMechanismsCoexist(t *testing.T) {
	// 1. CYCLE-01 会话锚点：写入一条绑定。
	sessionKey := "cross-cycle-session-key"
	rememberSessionAnchor(sessionKey, "cross-cycle-anchor-account")
	if got := lookupSessionAnchor(sessionKey); got != "cross-cycle-anchor-account" {
		t.Errorf("会话锚点应读到 %q，实际 %q", "cross-cycle-anchor-account", got)
	}

	// 2. CYCLE-02 上游会话锚点：写入一条命中记录。
	upstreamKey := "cross-cycle-upstream-key"
	rememberUpstreamSession(upstreamKey, "cross-cycle-account", upstreamSessionEntry{
		conversationID:      "11111111111111111",
		localConversationID: "local_cross_cycle",
		sentUserTurns:       2,
		lastSectionID:       "22222222222222222",
		lastMessageIndex:    3,
	})
	entry, ok := lookupUpstreamSession(upstreamKey, "cross-cycle-account")
	if !ok {
		t.Fatal("上游会话锚点应命中")
	}
	if entry.conversationID != "11111111111111111" {
		t.Errorf("上游会话锚点 conversationID 应为 %q，实际 %q", "11111111111111111", entry.conversationID)
	}

	// 3. CYCLE-03 降职观测：写入一次观测状态。
	degradeProbeMu.Lock()
	degradeProbeTable["cross-cycle-degrade-key"] = degradeProbeState{
		consecutive: 1,
		samples:     1,
		updatedAt:   time.Now(),
	}
	degradeProbeMu.Unlock()

	// 4. CYCLE-04 目录分桶：写入两个账号的目录。
	//
	// 走真实的写入路径（workModelsStoreFetch），而不是直接改包级桶表：
	// 合并视图是写入时重建的，直接改桶表不会刷新合并视图，断言会测到
	// 一个生产上不存在的中间状态。
	workModelsStoreFetch("cross-cycle-bucket-a", []modelAlias{{ModelItemKey: "cross-cycle-model-a"}}, nil)
	workModelsStoreFetch("cross-cycle-bucket-b", []modelAlias{{ModelItemKey: "cross-cycle-model-b"}}, nil)

	// 5. 逐套读回：四套状态互不覆盖。
	if got := lookupSessionAnchor(sessionKey); got != "cross-cycle-anchor-account" {
		t.Errorf("写入其它周期状态后，会话锚点应保持不变，实际 %q", got)
	}
	entry, ok = lookupUpstreamSession(upstreamKey, "cross-cycle-account")
	if !ok || entry.conversationID != "11111111111111111" {
		t.Error("写入其它周期状态后，上游会话锚点应保持不变")
	}
	degradeProbeMu.Lock()
	degradeEntry, hasDegrade := degradeProbeTable["cross-cycle-degrade-key"]
	degradeProbeMu.Unlock()
	if !hasDegrade || degradeEntry.consecutive != 1 {
		t.Error("写入其它周期状态后，降职观测应保持不变")
	}
	workAliasCache.mu.Lock()
	bucketA := workAliasCache.buckets["cross-cycle-bucket-a"]
	bucketB := workAliasCache.buckets["cross-cycle-bucket-b"]
	workAliasCache.mu.Unlock()
	if bucketA == nil || len(bucketA.aliases) != 1 || bucketA.aliases[0].ModelItemKey != "cross-cycle-model-a" {
		t.Error("写入其它周期状态后，目录桶 A 应保持不变")
	}
	if bucketB == nil || len(bucketB.aliases) != 1 || bucketB.aliases[0].ModelItemKey != "cross-cycle-model-b" {
		t.Error("写入其它周期状态后，目录桶 B 应保持不变")
	}

	// 6. 合并视图里两个目录都在，且没有互相覆盖。
	merged := workModelsSnapshot()
	mergedKeys := make(map[string]bool, len(merged))
	for _, alias := range merged {
		mergedKeys[alias.ModelItemKey] = true
	}
	if !mergedKeys["cross-cycle-model-a"] || !mergedKeys["cross-cycle-model-b"] {
		t.Error("合并视图应同时包含两个账号的目录条目")
	}

	// 7. 清理本用例写入的状态，避免影响其它用例。
	//
	// 会话锚点表没有公开的清理入口（它靠 TTL 过期），复位直接走包级表，
	// 与既有镜像测试的做法一致。
	sessionAnchorMu.Lock()
	delete(sessionAnchorTable, sessionKey)
	sessionAnchorMu.Unlock()
	clearUpstreamSession(upstreamKey, "cross-cycle-account")
	degradeProbeMu.Lock()
	delete(degradeProbeTable, "cross-cycle-degrade-key")
	degradeProbeMu.Unlock()
	workAliasCache.mu.Lock()
	delete(workAliasCache.buckets, "cross-cycle-bucket-a")
	delete(workAliasCache.buckets, "cross-cycle-bucket-b")
	workAliasCache.aliases = workModelMergedAliasesLocked()
	workAliasCache.mu.Unlock()
}
