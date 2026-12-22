// scheduler.go 实现宿主 scheduler.pick 调度选择：过滤非本插件、停用与冷却账号，
// 按积分高优先排序并应用会话粘性绑定（DEC-07）。
package main

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// schedulerNoAccountCode 是候选账号全部不可用时的错误码。
	schedulerNoAccountCode = "no_available_account"
	// schedulerNoAccountMessage 是候选账号全部不可用时的错误说明。
	schedulerNoAccountMessage = "no available " + providerName + " account"
)

// normalizeSchedulerModel 把调度请求里的模型名归一为上游模型名，空值与对话别名回退默认模型。
// [参数] model：宿主调度请求传入的模型标识。
// [返回] string：归一后的上游模型名。
// 最近修改时间：2026-12-21；改动原因：TASK-10 让调度侧冷却判定与执行器记账的模型名保持一致。
func normalizeSchedulerModel(model string) string {
	name := strings.TrimSpace(model)
	if name == "" || strings.EqualFold(name, executorModelAliasChat) || strings.EqualFold(name, executorModelAliasChatML) {
		return defaultExecutorModel
	}
	return name
}

// schedulerCandidateDisabled 判断宿主候选账号是否已停用（状态为 disabled 或元数据标记 disabled）。
// [参数] c：宿主调度候选账号。
// [返回] bool：true 表示已停用。
// 最近修改时间：2026-12-21；改动原因：TASK-10 调度过滤停用账号。
func schedulerCandidateDisabled(c pluginapi.SchedulerAuthCandidate) bool {
	if strings.EqualFold(strings.TrimSpace(c.Status), "disabled") {
		return true
	}
	if c.Metadata != nil {
		if v, ok := c.Metadata["disabled"]; ok {
			switch t := v.(type) {
			case bool:
				return t
			case string:
				return strings.EqualFold(strings.TrimSpace(t), "true")
			}
		}
	}
	return false
}

// schedulerCreditScore 返回候选账号的可用积分，快照缺失或未知时返回 -1 并按排序规则沉底。
// [参数] authID：候选账号标识。
// [返回] int64：可用积分，未知时为 unknownCredits。
// 最近修改时间：2026-12-21；改动原因：TASK-10 按积分高优先排序候选账号。
func schedulerCreditScore(authID string) int64 {
	if snap, ok := creditSnapshotGet(authID); ok && snap.Available >= 0 {
		return snap.Available
	}
	if norm := normalizeFailoverKey(authID); norm != "" && norm != strings.TrimSpace(authID) {
		if snap, ok := creditSnapshotGet(norm); ok && snap.Available >= 0 {
			return snap.Available
		}
	}
	return unknownCredits
}

// handleSchedulerPick 处理宿主 scheduler.pick：排除停用与冷却账号，按积分高优先排序后交由会话粘性选号。
// [参数] raw：宿主调度请求 JSON。
// [返回] []byte：调度响应封包；error：请求解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-10 实现调度选择分派与冷却账号排除。
func handleSchedulerPick(raw []byte) ([]byte, error) {
	var req pluginapi.SchedulerPickRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	upstreamModel := normalizeSchedulerModel(req.Model)
	// 1. 只保留本插件候选，停用账号与冷却中账号不参与选择。
	available := make([]pluginapi.SchedulerAuthCandidate, 0, len(req.Candidates))
	for _, c := range req.Candidates {
		if c.Provider != providerName {
			continue
		}
		if schedulerCandidateDisabled(c) {
			continue
		}
		if isAccountCoolingDown(c.ID) || isAuthModelCoolingDown(c.ID, upstreamModel) {
			continue
		}
		available = append(available, c)
	}
	if len(available) == 0 {
		return errorEnvelope(schedulerNoAccountCode, schedulerNoAccountMessage), nil
	}
	// 2. 健康平摊轮询：高积分优先，未测（-1）沉底，积分只影响排序不影响可用性。
	sort.SliceStable(available, func(i, j int) bool {
		left := schedulerCreditScore(available[i].ID)
		right := schedulerCreditScore(available[j].ID)
		if (left < 0) != (right < 0) {
			return left >= 0
		}
		return left > right
	})
	ids := make([]string, 0, len(available))
	for _, c := range available {
		ids = append(ids, c.ID)
	}
	// 3. 会话粘性选号：同一会话键优先复用绑定账号，新会话优先未绑定账号。
	picked := pickSessionAuth(extractSessionKey(req), ids)
	if picked == "" {
		return errorEnvelope(schedulerNoAccountCode, schedulerNoAccountMessage), nil
	}
	return okEnvelope(pluginapi.SchedulerPickResponse{AuthID: picked, Handled: true})
}
