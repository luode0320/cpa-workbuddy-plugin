// active_auth.go tracks the panel-selected WorkBuddy account used for routing.
//
// Region (CN vs Global) is taken from that account's stored domain field —
// no per-request JWT iss decode. Default: first available candidate. When the
// active account is exhausted/disabled/missing, randomly switch to another
// non-exhausted candidate and remember the choice.
package main

import (
	"strings"
	"sync"
)

var (
	activeAuthID string
	activeAuthRR uint64
	activeAuthMu sync.RWMutex
)

func getActiveAuthID() string {
	activeAuthMu.RLock()
	defer activeAuthMu.RUnlock()
	return strings.TrimSpace(activeAuthID)
}

func setActiveAuthID(id string) {
	id = strings.TrimSpace(id)
	activeAuthMu.Lock()
	activeAuthID = id
	if id == "" {
		activeAuthRR = 0
	}
	activeAuthMu.Unlock()
}

// clearActiveAuthIfMatch clears the selection when the given auth is removed.
func clearActiveAuthIfMatch(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	activeAuthMu.Lock()
	if activeAuthID == id {
		activeAuthID = ""
	}
	activeAuthMu.Unlock()
}

// activeAuthCandidate is a thin view used by pickActiveAuth.
type activeAuthCandidate struct {
	ID        string
	Disabled  bool
	Exhausted bool
}

// pickActiveAuth chooses which workbuddy auth to use from host candidates.
//
// 面板选中是「希望走这个号」，不是「把所有流量都塞给这个号」：只有它不比别的
// 候选更忙时才保留，否则按候选顺序（调用方已按 HIGH-CREDIT-FIRST 排序）改选。
// 保留当前选中的前提是它仍在候选列表内、未被缓存标记耗尽、且仍然可路由
// （未冷却 / 未测试失败）。改选时同时更新 activeAuthID，让面板下次加载反映
// 真实路由结果。没有任何健康候选时返回 ""，由 handleSchedulerPick 延迟给
// 宿主内置调度器（可跨 provider failover）。
// 最近修改时间：2026-12-11；改动原因：改选改为「不比其它账号更忙时保留」，
// 与实现侧的 HIGH-CREDIT-FIRST 排序方向统一。
func pickActiveAuth(candidates []activeAuthCandidate) string {
	if len(candidates) == 0 {
		return ""
	}
	byID := make(map[string]activeAuthCandidate, len(candidates))
	for _, c := range candidates {
		byID[c.ID] = c
	}

	cur := getActiveAuthID()
	// 当前选中仍然可用时保留，但只在它不比其它候选更忙时才直通：
	// 否则面板选中会把并发全堆到一个号上，排序结果被完全绕过。
	if cur != "" {
		if c, ok := byID[cur]; ok && !c.Disabled && !c.Exhausted && accountRoutable(cur) {
			if !anyCandidateLessBusy(candidates, cur) {
				return cur
			}
		}
	}

	// 选中项已消失/不可用，或比其它账号更忙 —— 从就绪候选中轮转一个
	// （调用方已按 HIGH-CREDIT-FIRST 排序），全不可用时报告无健康账号。
	var ready []string
	for _, c := range candidates {
		if !c.Disabled && !c.Exhausted && accountRoutable(c.ID) {
			ready = append(ready, c.ID)
		}
	}
	if len(ready) == 0 {
		// All candidates exhausted/disabled/unavailable: no healthy account
		// exists. Return "" WITHOUT changing the panel selection so
		// handleSchedulerPick defers (Handled: false) to the host's built-in
		// scheduler, which can fail over to other providers' accounts (e.g.
		// traework). The selection is restored automatically once an account
		// recovers.
		return ""
	}
	activeAuthMu.Lock()
	next := ready[int(activeAuthRR%uint64(len(ready)))]
	activeAuthRR++
	if next != cur {
		activeAuthID = next
	}
	activeAuthMu.Unlock()
	return next
}

// ensureDefaultActiveAuth sets the panel-selected account.
// Called from buildDashboardEx on every /accounts and /refresh request.
//
// 规则（与 pickActiveAuth 同一套口径）：
//  1. 当前选中仍存活且可用（未禁用 / 未耗尽 / 未冷却 / 未测试失败）→ 保留。
//  2. 当前选中不可用 → 改选可用账号中剩余积分最高者（未测积分 -1 排最后），
//     与 scheduler.go 的 HIGH-CREDIT-FIRST 排序方向一致。
//  3. 当前选中已消失（停用/删除）→ 同规则 2。
//  4. 全部耗尽 → 当前选中仍存活就保留，否则取首个。
//
// 目的是让面板选中的卡片始终与 scheduler.pick 的实际路由一致，避免静默漂移。
//
// [参数] accounts：面板全量账号行（含本轮排除项）。
// [返回] 面板应选中的 auth_id；无可用账号时退化为存活/首个账号。
// 最近修改时间：2026-09-29；改动原因：面板选中项与「硬排除三类标签 + 低积分优先」路由口径对齐。
func ensureDefaultActiveAuth(accounts []wbAccount) string {
	cur := getActiveAuthID()
	live := make(map[string]wbAccount, len(accounts))
	for _, a := range accounts {
		live[a.AuthID] = a
	}

	// Rule 1: current selection is live AND available → keep.
	if cur != "" {
		if a, ok := live[cur]; ok && !a.Disabled && !a.Exhausted && accountRoutable(cur) {
			return cur
		}
	}

	// 规则 2 & 3：选中项不可用或已消失 → 取剩余积分最高的可用账号，与
	// scheduler 的 HIGH-CREDIT-FIRST 排序方向保持一致。未测积分（-1）排最后，
	// 只有在其它账号都测不出来时才会胜出。
	var firstAny, firstOK, firstReady string
	for _, a := range accounts {
		if firstAny == "" {
			firstAny = a.AuthID
		}
		if a.Disabled {
			continue
		}
		if firstOK == "" {
			firstOK = a.AuthID
		}
		if a.Exhausted || !accountRoutable(a.AuthID) {
			continue
		}
		if firstReady == "" {
			firstReady = a.AuthID
			continue
		}
		if accountHigherCredits(a.AuthID, firstReady) {
			firstReady = a.AuthID
		}
	}

	// Prefer first non-exhausted non-disabled.
	next := firstReady
	if next == "" {
		// Rule 4: all exhausted — keep current if still alive (not disabled).
		if cur != "" {
			if a, ok := live[cur]; ok && !a.Disabled {
				return cur
			}
		}
		next = firstOK
	}
	if next == "" {
		next = firstAny
	}
	if next != "" && next != cur {
		setActiveAuthID(next)
	}
	return next
}

// accountRoutable 判定账号当前是否允许承载流量：未冷却、未测试失败、积分未低于禁用线。
// [参数] authID：账号标识。
// [返回] true 表示可承载请求。
// 最近修改时间：2026-10-23；改动原因：积分判据随三档分级收窄为「低于禁用线或耗尽」。
func accountRoutable(authID string) bool {
	// 1. 冷却中或测试失败的号直接排除。
	if isAccountCoolingDown(authID) || isTestFailed(authID) {
		return false
	}
	// 2. 积分低于硬禁用线或已耗尽时不可路由。
	_, lowOrExhausted := cachedCreditsScore(authID)
	return !lowOrExhausted
}

// anyCandidateLessBusy 判定是否应当放弃面板选中、改走排序结果。
//
// 面板选中表达「希望走这个号」，但不应无条件压过积分档位：当池子里存在档位
// 明显更高的健康账号时，选中项应让位，否则高积分号永远轮不到。档位相同（含
// 双方都未测）时保留面板选中——那是用户显式选择，且没有客观依据说明别的号更优。
// workbuddy 没有在跑请求数记账（不带 accountLoadOf），因此这里以积分充裕度档位
// 作为唯一的客观忙闲/优劣判据，而不是凭空推断并发。
// [参数] candidates：本轮候选；curID：当前面板选中的账号。
// [返回] true 表示存在档位更高的健康候选，应当让位。
// 最近修改时间：2026-12-11；改动原因：新增，配合 pickActiveAuth 取消无条件直通。
func anyCandidateLessBusy(candidates []activeAuthCandidate, curID string) bool {
	curRank := creditAbundanceRank(curID)
	for _, c := range candidates {
		if c.ID == "" || c.ID == curID {
			continue
		}
		if c.Disabled || c.Exhausted {
			continue
		}
		if !accountRoutable(c.ID) {
			continue
		}
		if creditAbundanceRank(c.ID) < curRank {
			return true
		}
	}
	return false
}

// accountHigherCredits 比较两个健康账号的充裕度，积分更多者排在前面；未测 (-1) 排最后。
func accountHigherCredits(left, right string) bool {
	leftScore, _ := cachedCreditsScore(left)
	rightScore, _ := cachedCreditsScore(right)
	if (leftScore < 0) != (rightScore < 0) {
		return leftScore >= 0
	}
	return leftScore > rightScore
}
