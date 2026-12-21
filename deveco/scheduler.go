package main

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 本文件负责宿主 scheduler.pick 接线与账号候选剔除。
//
// 宿主下发的候选集是唯一取号来源：插件不能返回候选集之外的 AuthID，
// 否则宿主会以 unknown auth id 拒绝整份回包。

var (
	// schedulerIndex 是候选集内的轮转游标，让流量在健康账号间平摊。
	schedulerIndex int
	// schedulerMu 保护 schedulerIndex。
	schedulerMu sync.Mutex
)

// candidateDisabled 判断宿主下发的候选是否已被宿主标记为禁用。
//
// [参数] c 宿主调度候选。
// [返回] bool：true 表示该候选禁用、不应承载流量。
// 最近修改时间：2026-12-13 21:45:00；改动原因：新增，对齐宿主候选禁用语义。
func candidateDisabled(c pluginapi.SchedulerAuthCandidate) bool {
	if strings.EqualFold(strings.TrimSpace(c.Status), "disabled") {
		return true
	}
	if c.Metadata == nil {
		return false
	}
	value, ok := c.Metadata["disabled"]
	if !ok {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return strings.EqualFold(strings.TrimSpace(typed), "true")
	default:
		return false
	}
}

// schedulerCandidates 挑出本 provider 内可承载流量的候选。
//
// 剔除两类候选：宿主已禁用的，与「该账号该模型正在冷却」的。
// 模型级冷却只否掉同一模型，同账号的其它模型仍留在候选集里。
//
// [参数] req 宿主调度请求。
// [返回] []pluginapi.SchedulerAuthCandidate：可用候选。
// 最近修改时间：2026-12-13 21:45:00；改动原因：新增模型级冷却剔除。
func schedulerCandidates(req pluginapi.SchedulerPickRequest) []pluginapi.SchedulerAuthCandidate {
	model := strings.TrimSpace(req.Model)
	candidates := make([]pluginapi.SchedulerAuthCandidate, 0, len(req.Candidates))
	for _, candidate := range req.Candidates {
		if candidate.Provider != providerName {
			continue
		}
		if candidateDisabled(candidate) {
			continue
		}
		if model != "" && isModelCoolingDown(candidate.ID, model) {
			continue
		}
		candidates = append(candidates, candidate)
	}
	return candidates
}

// handleSchedulerPick 响应宿主的 scheduler.pick 请求。
//
// 只在宿主下发的候选集内取号并原样返回候选 ID：宿主按候选 ID 逐字校验。
//
// 剔除后没有可用候选时的处置分两种：
//
//   - 候选集里本来就没有本 provider 的账号：返回 Handled:false，
//     让宿主内建调度器把请求改派给其它 provider。
//   - 候选集里有本 provider 的账号但全被冷却：返回 Reject，
//     让宿主立刻以「无可用凭据」结束，不再轮换账号。
//
// 两者必须分开：返回 Handled:false 时宿主会回退到内建调度器，
// 而内建调度器不认插件的冷却表，于是刚冷却掉的账号会被立刻重新选中，
// 冷却形同虚设。
//
// [参数] raw 宿主调度请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-13 21:45:00；改动原因：新增 scheduler.pick 接线。
// 2026-12-14 03:20:00；改动原因：全部候选冷却时显式拒绝，停止换号放大。
func handleSchedulerPick(raw []byte) ([]byte, error) {
	var req pluginapi.SchedulerPickRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	// 网关级瞬态期间整池账号都不该被打：直接拒绝取号，
	// 宿主不会对任何账号记模型冷却，也不会逐个换号。
	// 只在候选集全部属于本 provider 时拒绝，避免阻断其它 provider 的回退。
	if globalTransientBlocking() && onlyProviderCandidates(req) {
		return okEnvelope(pluginapi.SchedulerPickResponse{
			Handled:      true,
			Reject:       true,
			RejectCode:   gateRejectCode,
			RejectReason: gateMessage(),
		})
	}
	candidates := schedulerCandidates(req)
	if len(candidates) == 0 {
		if hasProviderCandidate(req) {
			return okEnvelope(pluginapi.SchedulerPickResponse{
				Handled:      true,
				Reject:       true,
				RejectCode:   "deveco_model_cooling_down",
				RejectReason: "所有 DevEco 账号的该模型都在冷却中，请稍后重试。",
			})
		}
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
	}
	schedulerMu.Lock()
	idx := schedulerIndex % len(candidates)
	schedulerIndex++
	schedulerMu.Unlock()
	return okEnvelope(pluginapi.SchedulerPickResponse{
		Handled: true,
		AuthID:  candidates[idx].ID,
	})
}

// onlyProviderCandidates 判断候选集是否只包含本 provider 的账号。
//
// [参数] req 宿主调度请求。
// [返回] bool：候选集非空且全部属于本 provider。
// 最近修改时间：2026-12-21 22:40:00；改动原因：闸门拒绝不阻断其它 provider 的回退。
func onlyProviderCandidates(req pluginapi.SchedulerPickRequest) bool {
	if len(req.Candidates) == 0 {
		return false
	}
	for _, candidate := range req.Candidates {
		if candidate.Provider != providerName {
			return false
		}
	}
	return true
}

// hasProviderCandidate 判断候选集里是否存在本 provider 的账号。
//
// 用来区分「本 provider 没有账号」与「本 provider 的账号全在冷却」：
// 前者应交回宿主调度，后者必须显式拒绝，否则冷却会被宿主内建调度绕过。
//
// [参数] req 宿主调度请求。
// [返回] bool：是否存在本 provider 的候选。
// 最近修改时间：2026-12-14 03:20:00；改动原因：区分无可用候选的两种成因。
func hasProviderCandidate(req pluginapi.SchedulerPickRequest) bool {
	for _, candidate := range req.Candidates {
		if candidate.Provider == providerName {
			return true
		}
	}
	return false
}
