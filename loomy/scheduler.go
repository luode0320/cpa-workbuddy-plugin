package main

import (
	"encoding/json"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

var (
	// schedulerIndex 是候选集内轮转取号的游标。
	schedulerIndex int
	// schedulerMu 保护 schedulerIndex。
	schedulerMu sync.Mutex
	// schedulerRand 是路由打散用的随机源；每次取号都从随机源取偏移，
	// 避免并发请求和重试撞在同一个账号上。
	schedulerRand = rand.New(rand.NewSource(time.Now().UnixNano()))
	// schedulerRandMu 保护 schedulerRand（math/rand 非并发安全）。
	schedulerRandMu sync.Mutex
)

// schedulerPickIndex 在候选集内取一个打散后的下标。
//
// 取「轮转游标 + 随机偏移」再取模：即保证长期每个候选被选中的次数均等，
// 又让相邻请求不落在同一条固定顺序上；候选只有一个时恒返回 0。
//
// [参数] n 候选数量。
// [返回] int 候选下标，范围 [0, n)。
// 最近修改时间：2026-12-21 17:45:00；改动原因：路由改为随机打散分配，均匀覆盖全部账号。
func schedulerPickIndex(n int) int {
	if n <= 1 {
		return 0
	}
	schedulerRandMu.Lock()
	offset := schedulerRand.Intn(n)
	schedulerRandMu.Unlock()
	schedulerMu.Lock()
	idx := (schedulerIndex + offset) % n
	schedulerIndex++
	schedulerMu.Unlock()
	return idx
}

// candidateDisabled 判断宿主下发的候选是否已被宿主标记为禁用。
//
// [参数] c 宿主调度候选。
// [返回] bool true 表示该候选禁用、不应承载流量。
// 最近修改时间：2026-12-21 05:30:00；改动原因：新增 Loomy 调度候选禁用判定。
func candidateDisabled(c pluginapi.SchedulerAuthCandidate) bool {
	// 1. 宿主状态标记为 disabled。
	if strings.EqualFold(strings.TrimSpace(c.Status), "disabled") {
		return true
	}
	// 2. 宿主元数据 disabled 为真（宿主当前不下发 Metadata，保留防御分支）。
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

// schedulerCandidateCoolingDown 判断候选账号是否处于冷却窗口内。
//
// 宿主候选 ID 是凭据文件名（loomy-<uid>.json），而冷却表按账号池记录名记账；
// 两种形态都要判，避免宿主候选 ID 与池内 Name 形态不一致时漏判冷却。
//
// [参数] candidateID 宿主候选 ID；model 已去前缀的上游模型名。
// [返回] bool true 表示应跳过该候选。
// 最近修改时间：2026-12-21 05:30:00；改动原因：新增 Loomy 调度候选冷却判定。
func schedulerCandidateCoolingDown(candidateID, model string) bool {
	id := strings.TrimSpace(candidateID)
	if id == "" {
		return false
	}
	keys := []string{id, strings.TrimSuffix(id, ".json")}
	if rec := pool.find(id); rec != nil && rec.Name != "" {
		keys = append(keys, rec.Name)
	}
	for _, key := range keys {
		if isModelCoolingDown(key, model) {
			return true
		}
	}
	return false
}

// handleSchedulerPick 响应宿主的 scheduler.pick RPC 请求。
//
// 只在宿主下发的候选集内取号并原样返回候选 ID，宿主按候选 ID 逐字校验；
// 非本 provider 候选或无可用候选时返回 Handled:false，交由宿主内建调度器处理。
// 本处理器永不返回 Go error 或 ok:false 信封：宿主调度链路把任一 scheduler 的
// 错误视为整条选号中止，会连带影响其他 provider 的请求。
//
// [参数] raw 宿主调度请求载荷。
// [返回] []byte 调度响应信封字节；error 恒为 nil。
// 最近修改时间：2026-12-21 05:30:00；改动原因：新增 Loomy 调度选号，修复缺失 scheduler.pick 导致的 500。
func handleSchedulerPick(raw []byte) ([]byte, error) {
	// 1. 解析宿主下发的调度请求；畸形载荷按无候选处理，不报错。
	var req pluginapi.SchedulerPickRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
		}
	}

	// 2. 过滤出本 provider、未禁用且不在冷却期的候选。
	upstreamModel := stripModelPrefix(req.Model)
	candidates := make([]pluginapi.SchedulerAuthCandidate, 0, len(req.Candidates))
	for _, c := range req.Candidates {
		if !strings.EqualFold(strings.TrimSpace(c.Provider), providerName) {
			continue
		}
		if candidateDisabled(c) {
			continue
		}
		if schedulerCandidateCoolingDown(c.ID, upstreamModel) {
			continue
		}
		candidates = append(candidates, c)
	}

	// 3. 无可用候选时让位宿主内建调度器。
	if len(candidates) == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false})
	}

	// 4. 在候选集内随机打散取号，原样回显宿主候选 ID。
	idx := schedulerPickIndex(len(candidates))

	return okEnvelope(pluginapi.SchedulerPickResponse{
		Handled: true,
		AuthID:  candidates[idx].ID,
	})
}

// ensurePool 按节流间隔确保账号池已从宿主刷新。
//
// 热重载后进程内账号池为空，而 refreshPool 原先只在登录落盘后调用；
// 所有只读池入口先调用本函数补齐快照。节流避免每个请求都打宿主 RPC；
// 刷新失败（测试环境无宿主）静默保留现有池，不覆盖测试注入的数据。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 05:30:00；改动原因：新增热重载后账号池按需补齐。
func ensurePool() {
	poolRefreshMu.Lock()
	if !poolRefreshAt.IsZero() && time.Since(poolRefreshAt) < poolRefreshInterval {
		poolRefreshMu.Unlock()
		return
	}
	poolRefreshAt = time.Now()
	poolRefreshMu.Unlock()
	_ = refreshPool()
}

// poolRefreshInterval 是 ensurePool 的最小刷新间隔。
const poolRefreshInterval = 5 * time.Second

var (
	// poolRefreshMu 保护 poolRefreshAt。
	poolRefreshMu sync.Mutex
	// poolRefreshAt 是最近一次 ensurePool 刷新尝试时间。
	poolRefreshAt time.Time
)

// resetPoolRefreshThrottle 清空 ensurePool 节流时间，供测试在注入假池后立即刷新。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 05:30:00；改动原因：新增测试用节流复位。
func resetPoolRefreshThrottle() {
	poolRefreshMu.Lock()
	poolRefreshAt = time.Time{}
	poolRefreshMu.Unlock()
}
