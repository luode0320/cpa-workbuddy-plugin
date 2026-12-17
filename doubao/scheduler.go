package main

import (
	"encoding/json"
	"errors"
	"log"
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

// workModeRequest 判断宿主请求的模型是否走工作模式通道。
//
// 判据用工作模式目录本身而不是模型名字面：工作模式目录里既有 `deepseek-v4-flash`
// 这类静态别名，也有上游菜单动态补进来的新模型，两者的共同点是都属于工作
// 模式目录。技能别名（生视频等）不在工作模式目录里，会被判为非工作模式。
//
// 判据为 false 时不排除任何账号：宁可不排除，也不误伤技能管线的可用账号。
// [参数] model: 宿主请求的模型名。
// [返回] 走工作模式通道时返回 true。
// 最近修改时间：2026-12-17 18:10:00；改动原因：新增，工作模式作用域判定。
func workModeRequest(model string) bool {
	name := strings.TrimSpace(model)
	if name == "" {
		return false
	}
	_, ok := aliasForWorkModel(normalizeModelName(name))
	return ok
}

// handleSchedulerPick 响应宿主的 scheduler.pick 请求。
//
// 只在宿主下发的候选集内取号并原样返回候选 ID：候选集之外的账号宿主不认识，
// 返回它会被判为 unknown auth id。非本 provider 候选、已禁用候选、冷却中候选
// 一律剔除；剔除后没有候选就返回 Handled:false，让宿主内建调度器把请求
// 改派给其它 provider，而不是把请求钉死在本 provider 的死账号上。
//
// 取号口径：先按客户端会话键查绑定表，命中且账号可用就复用它；绑定缺失、过期
// 或账号已冷却时才回退到按承载次数平摊，并把新账号重绑到该会话键。这样同一
// 客户端会话的连续请求落在同一账号上，不会被平摊打散到不同号。
// [参数] raw: 宿主调度请求载荷。
// [返回] 调度响应信封与错误。
// 最近修改时间：2026-12-17 02:30:00；改动原因：新增，会话键锚点优先于负载平摊。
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

	// 4. 未投放账号排除：被判为「没被投放到工作模式」的账号不进工作模式候选集。
	//
	//    只在工作模式请求上生效：业务码 -1 说的是「工作模式通道未被投放」，
	//    技能管线（agent_mode=2）走的是另一条上游通道，它返回 -1 说的是别的事。
	//    对技能管线请求做排除会误伤同账号可用的工作模式通道。
	//
	//    排除要过两道闸：开关默认关闭（真实占比数据本轮未取到），以及占比
	//    不得超过阈值（占比过高说明判定口径可能失灵，回滚为只告警不排除）。
	//    排除后候选集空了就回滚：把候选集清空等于让整个请求无号可用。
	if workModeRequest(model) {
		candidateKeys := make([]string, 0, len(candidates))
		for _, c := range candidates {
			candidateKeys = append(candidateKeys, workModelCacheKey(c.ID))
		}
		if excluded := workModelExcludedAccounts(candidateKeys); len(excluded) > 0 {
			excludedSet := make(map[string]struct{}, len(excluded))
			for _, key := range excluded {
				excludedSet[key] = struct{}{}
			}
			kept := make([]pluginapi.SchedulerAuthCandidate, 0, len(candidates))
			keptIDs := make([]string, 0, len(candidateIDs))
			for idx, c := range candidates {
				if _, hit := excludedSet[workModelCacheKey(c.ID)]; hit {
					log.Printf("[doubao] 账号 %s 未被投放到工作模式，排除出候选集", c.ID)
					continue
				}
				kept = append(kept, c)
				keptIDs = append(keptIDs, candidateIDs[idx])
			}
			if len(kept) == 0 {
				// 回滚：排除后一个可用账号都不剩，说明判定口径不可信，保持原候选集。
				log.Printf("[doubao] 未投放排除后候选集为空，回滚为不排除")
			} else {
				candidates = kept
				candidateIDs = keptIDs
			}
		}
	}

	// 1. 取会话键：同一客户端会话优先稳定落在同一账号，绑定优先于负载平摊。
	//    没有可用会话信号时退化为原来的按承载次数平摊，行为与改动前一致。
	sessionKey, keyLevel := extractSessionKeyFromSources(req.Options.Headers, req.Options.Metadata)
	logSessionKeyProbe("scheduler", req.Options.Metadata, keyLevel)

	// 2. 绑定命中就复用绑定账号；绑定账号此刻不可用才回退平摊并重绑。
	pickedID, ok := pickAccountForSession(sessionKey, candidateIDs, model)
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
