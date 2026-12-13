package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件负责账号选择与宿主 scheduler.pick 接线。
//
// 选择口径与冷却判定分离：冷却状态由 failover.go 维护，本文件只消费
// isAccountCoolingDown。宿主下发的候选集是唯一取号来源——插件不能返回
// 候选集之外的 AuthID，否则宿主会以 unknown auth id 拒绝整次请求。

var (
	// schedulerIndex 是候选集内的轮转游标，让流量在健康账号间平摊。
	schedulerIndex int
	// schedulerMu 保护 schedulerIndex。
	schedulerMu sync.Mutex
)

// errNoAvailableAccount 表示池内没有可用账号。
var errNoAvailableAccount = errors.New("没有可用的豆包账号：请先在插件面板导入登录态")

// pickAccountParams 是一次本地选号的入参。
type pickAccountParams struct {
	// Exclude 是需要排除的账号标识（可为空）。
	Exclude string
	// Model 是本次请求的模型名，用于模型级冷却的维度判定；可为空。
	Model string
}

// pickAccount 从本地账号池中挑一个可用账号。
//
// 跳过已停用、跳过刚失败的那个账号、跳过账号级冷却中的账号、跳过凭证级风控
// 冷却中的账号；模型名已知时，还跳过「该模型正在冷却」的账号——模型级冷却
// 只否掉该模型，同账号的其它模型仍可承载流量。
// [参数] params: 选号入参。
// [返回] 选中的账号与错误。
// 最近修改时间：2026-12-13 20:15:00；改动原因：选号支持模型维度冷却过滤。
func pickAccount(params pickAccountParams) (*StoredAuth, error) {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, errList
	}

	exclude := strings.TrimSpace(params.Exclude)
	model := strings.TrimSpace(params.Model)
	var candidates []*StoredAuth
	var candidateIDs []string
	for _, account := range accounts {
		// 跳过已停用、刚失败的那个账号、账号级冷却中的账号与凭证级风控冷却中的账号。
		if account.Disabled || account.AuthID == exclude {
			continue
		}
		if isAccountCoolingDown(account.AuthID) {
			continue
		}
		if riskCooldownActive(account.AuthID) {
			continue
		}
		// 模型级冷却：只有模型名已知时才判，避免把没有模型上下文的调用误过滤。
		if model != "" && isAuthModelCoolingDown(account.AuthID, model) {
			continue
		}
		candidates = append(candidates, account)
		candidateIDs = append(candidateIDs, account.AuthID)
	}
	if len(candidates) == 0 {
		return nil, errNoAvailableAccount
	}

	// 1. 在可用账号中取承载次数最少的一个，让流量在池内均匀分摊。
	pickedID, ok := pickByLeastServing(candidateIDs)
	if !ok {
		return nil, errNoAvailableAccount
	}
	for _, account := range candidates {
		if account.AuthID == pickedID {
			return account, nil
		}
	}
	return nil, errNoAvailableAccount
}

// candidateDisabled 判断宿主下发的候选是否已被标记为禁用。
// [参数] c: 宿主调度候选。
// [返回] true 表示该候选禁用、不应承载流量。
// 最近修改时间：2026-10-17；改动原因：新增，对齐宿主候选禁用语义。
func candidateDisabled(c pluginapi.SchedulerAuthCandidate) bool {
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

// handleSchedulerPick 响应宿主的 scheduler.pick 请求。
//
// 只在宿主下发的候选集内取号并原样返回候选 ID：候选集之外的账号宿主不认识，
// 返回它会被判为 unknown auth id。非本 provider 候选、已禁用候选、冷却中候选
// 一律剔除；剔除后没有候选就返回 Handled:false，让宿主内建调度器把请求
// 改派给其它 provider，而不是把请求钉死在本 provider 的死账号上。
// [参数] raw: 宿主调度请求载荷。
// [返回] 调度响应信封与错误。
// 最近修改时间：2026-10-17；改动原因：新增，TASK-008 多账号路由与全灭 defer。
func handleSchedulerPick(raw []byte) ([]byte, error) {
	var req pluginapi.SchedulerPickRequest
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return nil, errUnmarshal
		}
	}

	model := strings.TrimSpace(req.Model)
	var candidates []pluginapi.SchedulerAuthCandidate
	var candidateIDs []string
	for _, c := range req.Candidates {
		if c.Provider != providerName {
			continue
		}
		if candidateDisabled(c) {
			continue
		}
		// 1. 账号级冷却中的账号跳过。
		if isAccountCoolingDown(strings.TrimSuffix(c.ID, ".json")) {
			continue
		}
		// 2. 凭证级风控冷却中的账号也跳过：它被人机验证或被判过频，
		//    请求打过去必然还是同样的失败。
		if riskCooldownActive(strings.TrimSuffix(c.ID, ".json")) {
			continue
		}
		// 3. 模型级冷却：宿主请求带了模型名时，同账号该模型正在冷却就跳过，
		//    但该账号的其它模型不受影响，仍留在候选集里。
		if model != "" && isAuthModelCoolingDown(strings.TrimSuffix(c.ID, ".json"), model) {
			continue
		}
		candidates = append(candidates, c)
		candidateIDs = append(candidateIDs, c.ID)
	}
	if len(candidates) == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
	}

	// 1. 在可用候选中取承载次数最少的一个，让流量在池内均匀分摊。
	pickedID, ok := pickByLeastServing(candidateIDs)
	if !ok {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
	}
	for _, c := range candidates {
		if c.ID == pickedID {
			return okEnvelope(pluginapi.SchedulerPickResponse{
				Handled: true,
				AuthID:  c.ID,
			})
		}
	}
	return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
}
