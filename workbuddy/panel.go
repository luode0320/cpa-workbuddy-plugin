// panel.go serves the management dashboard: the aggregated account list the
// web UI consumes (buildDashboardEx) and the embedded HTML page itself.
package main

import (
	_ "embed"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// wbAccount is one row of the dashboard.
type wbAccount struct {
	AuthIndex    string          `json:"auth_index"`
	AuthID       string          `json:"auth_id,omitempty"`
	Name         string          `json:"name"`
	Label        string          `json:"label"`
	Nickname     string          `json:"nickname"`
	UID          string          `json:"uid"`
	Region       string          `json:"region"` // "cn" or "global"
	Plan         string          `json:"plan"`
	Status       string          `json:"status"`
	CreatedAt    string          `json:"created_at,omitempty"` // account creation time (RFC3339), from JWT auth_time
	ExpiresAt    string          `json:"expires_at,omitempty"` // token 过期时间 (RFC3339)，来自 auth.expiresAt
	Disabled     bool            `json:"disabled"`
	Exhausted    bool            `json:"exhausted"`
	LowCredits   bool            `json:"low_credits"`           // 保活档：20~50，可路由但排最后
	CreditTier   string          `json:"credit_tier,omitempty"` // normal / preserve / disabled
	CreditsAt    string          `json:"credits_at,omitempty"`  // 积分快照时刻(RFC3339)，供面板显示新鲜度
	Selected     bool            `json:"selected"`              // panel active routing card
	TestFailed   bool            `json:"test_failed"`           // scheduled active-ping failed while credits remained
	Credits      *creditsSummary `json:"credits,omitempty"`
	Checkin      *checkinSummary `json:"checkin,omitempty"`
	TrialClaimed bool            `json:"trial_claimed,omitempty"` // Global: expert trial already claimed
	Error        string          `json:"error,omitempty"`
	// CPA-side cumulative counters (auth-file level, persisted by the host).
	Success int64 `json:"success,omitempty"`
	Failed  int64 `json:"failed,omitempty"`
	// Local in-memory failover state (cleared on process restart).
	FailCount int   `json:"fail_count,omitempty"`
	Cooling   bool  `json:"cooling,omitempty"`
	CoolUntil int64 `json:"cool_until,omitempty"` // cooldown deadline (unix secs); 0 = not cooling
	// CoolingModels 列出该账号当前处于「账号×模型级」冷却的模型（模型名 + 剩余秒数）。
	//
	// 2026-12-13 退役写盘禁用后，失败处置只剩内存冷却阶梯，原先的
	// failover_disabled / failover_model / failover_unconfirmed 三个字段
	// 随那条链路整体退役：账号不再被宿主摘除，冷却到期即自动回路由，
	// 因此不存在「盘上写着禁用、宿主仍在路由」这种需要单独暴露的分叉态。
	//
	// 账号级冷却用 Cooling / CoolUntil 表达；模型级冷却按清单表达——
	// 它只挡该账号的那一个模型，折叠成布尔值会让用户以为整个账号不可用。
	CoolingModels []cooldownModelEntry `json:"cooling_models,omitempty"`
	// Permanent 表示该账号被上游 11140 账号级永久封禁（凭据已被封死）。
	// 它不是冷却：冷却到期自动恢复，永久封禁永不自动恢复，只能人工清除。
	Permanent bool `json:"permanent,omitempty"`
	// PermanentModel 是触发永久封禁的上游模型名，供面板与人工诊断。
	PermanentModel string `json:"permanent_model,omitempty"`
	// OrphanDisable 表示该账号盘上 disabled:true 但不带任何归属标记。
	//
	// 归属标记指明「是谁禁的」：manual_disable（用户意图）、
	// exhausted_disable（额度耗尽）、low_credit_disable（积分分级）、
	// failover_permanent（本机制的永久封禁）。三者都没有却仍是 disabled:true，
	// 说明是历史遗留的孤儿态——归属已丢失，无法判断该不该自动恢复。
	//
	// 插件侧绝不自动启用孤儿账号：盲目启用可能踩中用户手动禁用。
	// 只在面板暴露提示，交人工决策。
	OrphanDisable bool `json:"orphan_disable,omitempty"`
	// SlowCoolingModels 列出该账号当前因「显著慢于同池同模型水平」而冷却的模型。
	// 慢速冷却按「账号×模型」生效，不是账号整体停用，因此这里必须是清单而非布尔值。
	SlowCoolingModels []string `json:"slow_cooling_models,omitempty"`
}

// cooldownModelEntry 是一条模型级冷却记录：模型名 + 剩余秒数。
//
// 与 doubao 的 cooldownScopeSnapshot 同构：面板要展示「冷却中 · <模型> · <剩余>s」，
// 只给模型名不给剩余秒数，用户无法判断还要等多久。
type cooldownModelEntry struct {
	// Model 是处于冷却的归一化上游模型名。
	Model string `json:"model"`
	// Seconds 是剩余冷却秒数。
	Seconds int64 `json:"seconds"`
}

// credits/checkin/plan fields are left empty — the panel renders skeletons
// and fetches them lazily via /credits?auth_index=<idx>. This avoids hitting
// upstream billing APIs for all accounts simultaneously on page load (which
// causes 500 from rate-limited /v2/billing/meter/get-user-resource).
//
// [参数] force：跳过缓存强制回源；fetchCredits：是否本轮拉取实时积分。
// [返回] 面板 dashboard 契约 map（accounts / summary 等）。
// 最近修改时间：2026-10-15 22:30:00 面板裁剪时同步清理成长中心锁（TASK-3.1）
func buildDashboardEx(force, fetchCredits bool) map[string]any {
	files, err := hostAuthList()
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	// Prune cache entries for accounts that no longer exist (auth deleted via
	// CPA UI) or whose TTL expired long ago. Without this, accountCache grows
	// monotonically for the lifetime of the process.
	live := make(map[string]struct{}, len(files))
	for _, f := range files {
		live[f.ID] = struct{}{}
	}
	accountCache.Range(func(key, value any) bool {
		idx, _ := key.(string)
		if _, ok := live[idx]; !ok {
			accountCache.Delete(key)
			checkinLocks.Delete(key)
			lifecycleState.Delete(key)
			return true
		}
		if e, ok := value.(*accountCacheEntry); ok && time.Since(e.fetched) > 4*accountCacheTTL {
			accountCache.Delete(key)
		}
		return true
	})
	// Also prune stale lifecycle state and checkin locks for gone accounts.
	pruneLifecycleState()
	pruneCheckinLocks()
	out := make([]wbAccount, len(files))
	// Accounts are independent — fetch their dashboards concurrently. With 4
	// accounts this cuts cold-load latency from ~4×(3 serial upstream calls)
	// to roughly one slowest account.
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Add(1)
		go func(i int, f pluginapi.HostAuthFileEntry) {
			defer wg.Done()
			acct := wbAccount{
				AuthIndex: f.AuthIndex,
				AuthID:    f.ID,
				Name:      f.Name,
				Label:     f.Label,
				Status:    f.Status,
				CreatedAt: f.CreatedAt.Format(time.RFC3339),
				Disabled:  f.Disabled,
				Success:   f.Success,
				Failed:    f.Failed,
			}
			sa, phys, err := hostAuthGetBundle(f.AuthIndex)
			if err != nil {
				acct.Error = "load auth: " + err.Error()
				out[i] = acct
				return
			}
			// CreatedAt: prefer the JWT auth_time (the real account creation
			// moment). The host's HostAuthFileEntry.CreatedAt is unusable for
			// display — the file watcher re-stamps it with time.Now() on every
			// rescan, so it drifts to the latest credit refresh / keepalive /
			// test ping. Keep the host value only as a last-resort fallback for
			// legacy files whose token carries no auth_time.
			if t, ok := parseCreatedAtFromAccessToken(sa.Auth.AccessToken); ok {
				acct.CreatedAt = t.Format(time.RFC3339)
			}
			// ExpiresAt：access token 过期时间（unix 秒）；0 表示未知/旧账号，不展示。
			if sa.Auth.ExpiresAt > 0 {
				acct.ExpiresAt = time.Unix(sa.Auth.ExpiresAt, 0).UTC().Format(time.RFC3339)
			}
			// Physical file is source of truth for disabled (host list may lag).
			if phys != nil {
				acct.Disabled = phys.Disabled
				acct.TestFailed = parseTestFailedFromAuthJSON(phys.JSON)
				// 永久封禁读盘：11140 是凭据被上游封死的硬事实，盘上带标记就该显示。
				// 它与「disabled」无关——人工启用不会让被封凭据恢复，取 A 语义下
				// 插件侧排除仍然保留，直到用户在面板显式清除标记。
				doc := parseFailoverAuthDoc(phys.JSON)
				if doc.permanent {
					acct.Permanent = true
				}
				// 孤儿禁用：盘上 disabled:true 但不带任何归属标记。
				// 归属（谁禁的）一旦丢失，就无法判断该不该自动恢复——
				// 盲目启用可能踩中用户的手动禁用。插件侧只暴露提示，不自动启用。
				if acct.Disabled && !doc.manualDisable && !doc.exhaustedDisable &&
					!doc.lowCreditDisable && !doc.permanent {
					acct.OrphanDisable = true
				}
				if phys.Name != "" {
					acct.Name = phys.Name
				}
			}
			acct.Nickname = sa.Account.Nickname
			acct.UID = sa.Account.UID
			// Success/Failed prefer the plugin-owned cumulative counters (survive
			// restart). The host-list values set above are the recent-window
			// (last ~200min) numbers — kept as the fallback for UID-less legacy
			// accounts. UID-bearing accounts read the in-memory cumulative value
			// (seeded from the persisted json at startup, then memory-first; see
			// counter.go) without re-reading json on every render.
			if strings.TrimSpace(acct.UID) != "" {
				ensureCounterLoaded(acct.UID, phys.JSON)
				acct.Success, acct.Failed = counterSnapshot(acct.UID)
			}
			acct.Region = accountRegion(sa)
			if fetchCredits {
				plan, ci, cr, errs := cachedAccountDetails(f.ID, sa, force)
				acct.Plan = plan
				acct.Checkin = ci
				acct.Credits = cr
				acct.Exhausted = isCreditsExhausted(cr)
				acct.CreditTier = creditTierFor(crRemainOf(cr), loadedLowCreditDisableBelow(), loadedMinRoutableCredits()).String()
				acct.LowCredits = acct.CreditTier == creditTierPreserve.String()
				if cr != nil && cr.FetchedAt != "" {
					acct.CreditsAt = cr.FetchedAt
				}
				if isGlobalDomain(sa.Auth.Domain) {
					acct.TrialClaimed = hasTrialPack(cr)
				}
				// Keep note in sync (throttled); do not block dashboard on save errors.
				_ = syncAuthNote(f.AuthIndex, f.ID, sa, cr, acct.Disabled)
				acct.Error = strings.Join(errs, "; ")
			} else {
				// 轻载：只读落盘快照，不打上游。
				//
				// 2026-10-23 用户裁定：进面板不刷新积分，直接读一小时一轮的
				// sidecar。快照缺失（新装 / 首轮还没跑）时才退回内存缓存，
				// 仍然不发上游请求——面板打开绝不应该触发一轮全量 billing 调用。
				if entry, ok := creditSnapshotGet(f.ID); ok && entry.Credits != nil {
					acct.Credits = entry.Credits
					acct.Exhausted = isCreditsExhausted(entry.Credits)
					acct.LowCredits = entry.Tier == creditTierPreserve
					acct.CreditTier = entry.Tier.String()
					if !entry.FetchedAt.IsZero() {
						acct.CreditsAt = entry.FetchedAt.Local().Format(time.RFC3339)
					}
					if isGlobalDomain(sa.Auth.Domain) {
						acct.TrialClaimed = hasTrialPack(entry.Credits)
					}
				} else if v, ok := accountCache.Load(f.ID); ok {
					if e, ok2 := v.(*accountCacheEntry); ok2 {
						acct.Plan = e.plan
						acct.Checkin = e.checkin
						acct.Credits = e.credits
						acct.Exhausted = isCreditsExhausted(e.credits)
						acct.LowCredits = e.credits != nil && !acct.Exhausted && e.credits.TotalRemain < loadedMinRoutableCredits()
						acct.CreditTier = authCreditTier(f.ID).String()
						if isGlobalDomain(sa.Auth.Domain) {
							acct.TrialClaimed = hasTrialPack(e.credits)
						}
					}
				}
			}
			out[i] = acct
		}(i, f)
	}
	wg.Wait()
	// After refresh (force), run lifecycle so exhaust→disable/delete is immediate.
	var life []map[string]any
	if force && lifecycleEnabled() {
		life = reconcileAllAccounts(true)
		// Drop accounts deleted during reconcile (Global exhaust) and refresh
		// disabled/exhausted from disk/cache (host list may lag after save).
		if files2, err2 := hostAuthList(); err2 == nil {
			live := make(map[string]struct{}, len(files2))
			disabledBy := make(map[string]bool, len(files2))
			for _, f := range files2 {
				live[f.AuthIndex] = struct{}{}
				// Prefer host list Disabled after reconcile; avoids N extra host.auth.get.
				// Dashboard row load already used hostAuthGetBundle for physical truth.
				disabledBy[f.AuthIndex] = f.Disabled
			}
			filtered := out[:0]
			for _, a := range out {
				if _, ok := live[a.AuthIndex]; !ok {
					continue
				}
				if d, ok := disabledBy[a.AuthIndex]; ok {
					a.Disabled = d
				}
				// Credits may have been refreshed during reconcile — re-read cache.
				if v, ok := accountCache.Load(a.AuthID); ok {
					if e, ok2 := v.(*accountCacheEntry); ok2 {
						if e.credits != nil {
							a.Credits = e.credits
							a.Exhausted = isCreditsExhausted(e.credits)
						}
						if e.plan != "" {
							a.Plan = e.plan
						}
						if e.checkin != nil {
							a.Checkin = e.checkin
						}
					}
				}
				filtered = append(filtered, a)
			}
			out = filtered
		}
	}
	checkinAutoMu.RLock()
	auto := checkinAuto
	checkinAutoMu.RUnlock()
	// Sync the 「测试」mirror BEFORE computing the panel selection, so
	// ensureDefaultActiveAuth applies the same availability contract as
	// scheduler.pick. The refresh also prunes entries for accounts that no
	// longer exist so the scheduler can't pin a session to a deleted auth.
	refreshTestFailedSetFromDisk()
	// Ensure default selection for panel + scheduler (lowest-credit available card).
	activeID := ensureDefaultActiveAuth(out)
	if force {
		// Re-mirror so the badge loop below sees any 测试 tag written by
		// another session since the pre-selection refresh above.
		refreshTestFailedSetFromDisk()
	}
	// Aggregate credits for panel/API consumers (all accounts currently in out).
	sum := summarizeCredits(out)
	// Mark selected account in list for UI; test_failed comes from the disk
	// mirror so the badge always matches the routing contract.
	for i := range out {
		out[i].Selected = out[i].AuthID == activeID
		out[i].TestFailed = isTestFailed(out[i].AuthID)
		// Failover state is in-memory only; surface it so the panel can show
		// consecutive failures + cooldown instead of a binary badge.
		if count, until, ok := failoverStateSnapshot(out[i].AuthID); ok && count > 0 {
			out[i].FailCount = count
			if until.After(time.Now()) {
				out[i].Cooling = true
				out[i].CoolUntil = until.Unix()
			}
		}
		// 模型级冷却清单：账号级冷却已由 Cooling/CoolUntil 表达，这里补的是
		// 「只有某几个模型在冷却」的那部分。只列真正在冷却中的模型，
		// 已到期的模型不列——列出来会让用户以为号还有问题。
		out[i].CoolingModels = coolingModelsFor(out[i].AuthID, time.Now())
		// 永久封禁：内存集合是热路径真相源（sidecar 已由启动载入同步进来），
		// 盘上标记只作交叉核对。取 A 语义下人工启用不解除这里的排除。
		if isPermanentBanned(out[i].AuthID) {
			out[i].Permanent = true
			out[i].PermanentModel = permanentBanModel(out[i].AuthID)
		}
		// 慢速冷却按账号×模型生效：只列出该号当前判慢的模型，不影响该号
		// 在其它模型上的可用性，因此不能折叠成一个布尔徽章。
		out[i].SlowCoolingModels = slowCoolingModelsFor(out[i].AuthID, time.Now())
	}
	resp := map[string]any{
		"accounts":       out,
		"active_auth":    activeID,
		"scheduler_mode": loadedSchedulerMode(),
		"checkin_auto":   auto,
		"lifecycle_auto": lifecycleEnabled(),
		"schedule":       []string{"00:00", "04:00", "08:00", "12:00", "16:00", "20:00"},
		"server_time":    time.Now().Format("2006-01-02 15:04:05"),
		// 低额保护阈值由后端下发，避免面板另存一份硬编码副本与调度口径漂移。
		"min_routable_credits":     loadedMinRoutableCredits(),
		"low_credit_disable_below": loadedLowCreditDisableBelow(),
		"credits_sweep":            lastCreditsSweep(),
		"summary":                  sum,
	}
	if len(life) > 0 {
		resp["lifecycle"] = life
	}
	return resp
}

// summarizeCredits aggregates remain/used across dashboard accounts.
func summarizeCredits(accounts []wbAccount) map[string]any {
	var remain, used, size, cnRemain, cnUsed, cnSize, glRemain, glUsed, glSize int64
	var known, disabledN, exhaustedN, packs int
	for _, a := range accounts {
		if a.Disabled {
			disabledN++
		}
		if a.Exhausted {
			exhaustedN++
		}
		if a.Credits == nil {
			continue
		}
		cr := a.Credits
		if cr.TotalRemain == 0 && cr.TotalUsed == 0 && cr.TotalSize == 0 && len(cr.Packages) == 0 {
			continue
		}
		known++
		remain += cr.TotalRemain
		used += cr.TotalUsed
		size += cr.TotalSize
		packs += cr.PackCount
		if a.Region == "global" {
			glRemain += cr.TotalRemain
			glUsed += cr.TotalUsed
			glSize += cr.TotalSize
		} else {
			cnRemain += cr.TotalRemain
			cnUsed += cr.TotalUsed
			cnSize += cr.TotalSize
		}
	}
	total := remain + used
	if size > total {
		total = size
	}
	return map[string]any{
		"account_count":   len(accounts),
		"known_count":     known,
		"disabled_count":  disabledN,
		"exhausted_count": exhaustedN,
		"pack_count":      packs,
		"total_remain":    remain,
		"total_used":      used,
		"total_size":      size,
		"total":           total,
		"cn_remain":       cnRemain,
		"cn_used":         cnUsed,
		"cn_size":         cnSize,
		"global_remain":   glRemain,
		"global_used":     glUsed,
		"global_size":     glSize,
	}
}

// Web panel (self-contained HTML, no external assets)
// -----------------------------------------------------------------------------

func servePanel(sub string) []byte {
	if sub != "" && sub != "/" && sub != "/panel" && sub != "/panel.html" {
		return []byte("<h1>404</h1>")
	}
	return panelHTML
}

//go:embed panel.html
var panelHTML []byte
