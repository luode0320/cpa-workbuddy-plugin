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
	Region       string          `json:"region"` // "global"
	Plan         string          `json:"plan"`
	Status       string          `json:"status"`
	CreatedAt    string          `json:"created_at,omitempty"`
	ExpiresAt    string          `json:"expires_at,omitempty"` // token 过期时间 (RFC3339)，来自 auth.expiresAt
	Disabled     bool            `json:"disabled"`
	Selected     bool            `json:"selected"`
	TestFailed   bool            `json:"test_failed"`
	Credits      *creditsSummary `json:"credits,omitempty"`
	Checkin      *checkinSummary `json:"checkin,omitempty"`
	TrialClaimed bool            `json:"trial_claimed,omitempty"`
	Registered   bool            `json:"registered"` // 已完成注册地填写；false 且无额度时为「未注册」态
	Error        string          `json:"error,omitempty"`
	Success      int64           `json:"success,omitempty"`
	Failed       int64           `json:"failed,omitempty"`
	FailCount    int             `json:"fail_count,omitempty"`
	Cooling      bool            `json:"cooling,omitempty"`
	CoolUntil    int64           `json:"cool_until,omitempty"`
	// 双写下的禁用侧：盘上的 failover_disable 标记才是恢复的唯一通道，冷却到期
	// 不会让账号回来，所以面板必须把它和冷却分开显示。
	FailoverDisabled bool   `json:"failover_disabled,omitempty"`
	FailoverModel    string `json:"failover_model,omitempty"` // 探活回放的模型（唯一目标）
	// FailoverUnconfirmed 表示盘上写着禁用但宿主列表仍为 enabled——写盘尚未被
	// 宿主吸收，这个号此刻仍会被路由。它是「显示与实际不符」的唯一在线判据。
	FailoverUnconfirmed bool `json:"failover_unconfirmed,omitempty"`
	// Permanent 表示该账号被上游 11140 账号级永久封禁（凭据已被封死）。
	// 它与冷却不同：冷却到期自动恢复，永久封禁永不自动恢复，只能人工清除。
	Permanent bool `json:"permanent,omitempty"`
	// PermanentModel 是触发永久封禁的上游模型名，供面板与人工诊断。
	PermanentModel string `json:"permanent_model,omitempty"`
	// OrphanDisable 表示该账号盘上 disabled:true 但不带任何归属标记。
	// 归属（谁禁的）一旦丢失，无法判断是否该自动恢复，插件侧绝不自动启用，
	// 只在面板暴露提示，交人工决策。
	OrphanDisable bool `json:"orphan_disable,omitempty"`
}

// resolveRegisteredState 判定账号是否已完成注册。已有 plan（trial/free/付费）的账号
// 必然走过注册流程，直接判定为已注册、不产生额外上游调用；仅对无 plan 的疑似未注册
// 账号查询上游 areaInfoComplete，并把结果缓存到 accountCache 避免每轮重查。
// 这是「显式刷新」口径：会打上游。面板默认渲染路径必须用 cachedRegisteredState。
// [参数] authID 账号缓存键；sa 账号凭证；plan 当前套餐（空表示无套餐）
// [返回] true 表示已完成注册
// 最近修改时间：2026-10-15 18:20:00；改动原因：新增补注册链路的面板状态透出
func resolveRegisteredState(authID string, sa *storedAuth, plan string) bool {
	if strings.TrimSpace(plan) != "" {
		return true
	}
	if v, ok := accountCache.Load(authID); ok {
		if e, ok2 := v.(*accountCacheEntry); ok2 && e.registered != nil {
			return *e.registered
		}
	}
	registered, err := fetchRegistrationStatus(sa)
	if err != nil {
		return false
	}
	if v, ok := accountCache.Load(authID); ok {
		if e, ok2 := v.(*accountCacheEntry); ok2 {
			fresh := *e
			fresh.registered = &registered
			accountCache.Store(authID, &fresh)
		}
	}
	return registered
}

// cachedRegisteredState 是面板默认渲染用的纯缓存口径。
//
// 面板不再自动刷新，渲染路径若还对每个无 plan 账号打一次上游，就与「打开面板
// 不打上游」直接冲突——账号越多代价越大。未探测过的账号按未注册处理（宁可不显示
// 「未注册」徽标，也不在渲染时发起请求）；真实探测交回显式刷新与「补注册」按钮。
// [参数] authID 账号缓存键；plan 当前套餐（非空即视为已注册）
// [返回] true 表示已确认注册完成
// 最近修改时间：2026-10-24；改动原因：面板移除自动刷新后，渲染路径不得触发上游
func cachedRegisteredState(authID, plan string) bool {
	if strings.TrimSpace(plan) != "" {
		return true
	}
	if v, ok := accountCache.Load(authID); ok {
		if e, ok2 := v.(*accountCacheEntry); ok2 && e.registered != nil {
			return *e.registered
		}
	}
	return false
}

// pruneAccountCacheForLive 回收已消失账号的缓存残留。
//
// 只按「账号是否仍在宿主列表」判据，不按 fetched 年龄过期。历史实现还会删
// 「fetched 超过 4×TTL（3 分钟）」的条目，那是在面板每次打开都自动全量刷新、
// 随时能补回的前提下才成立的假设；自动刷新移除后能补数据的只剩 watchdog 的
// 10 分钟巡检，按 3 分钟过期会让 plan / 签到态在两次巡检之间被越刷越空。
// [参数] live：仍然存在的 auth.ID 集合。
// [返回] 无。
// 最近修改时间：2026-10-24；改动原因：面板移除自动刷新后，过期 GC 会丢活账号状态
func pruneAccountCacheForLive(live map[string]struct{}) {
	accountCache.Range(func(key, _ any) bool {
		idx, _ := key.(string)
		if _, ok := live[idx]; !ok {
			accountCache.Delete(key)
			checkinLocks.Delete(key)
			lifecycleState.Delete(key)
		}
		return true
	})
}

// failoverUnconfirmed 判定「盘上说已禁用、宿主仍在路由」这一不一致状态。
//
// 抽成纯函数是为了可测：buildDashboardEx 没有宿主 seam（它直接调 hostAuthList /
// hostAuthGetBundle），整函数无法在 cgo-shim 下单测，而这个判据恰好是面板文案
// 分叉的唯一来源，必须能被变异验证覆盖。
//
// [参数] diskDisabled：盘上带本机制标记且 disabled；hostDisabled：宿主列表的 disabled。
// [返回] true 表示写盘尚未被宿主吸收。
// 最近修改时间：2026-10-25；改动原因：新增，暴露写盘与宿主状态的分叉。
func failoverUnconfirmed(diskDisabled, hostDisabled bool) bool {
	return diskDisabled && !hostDisabled
}

func buildDashboardEx(force, fetchCredits bool) map[string]any {
	files, err := hostAuthList()
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	live := make(map[string]struct{}, len(files))
	for _, f := range files {
		live[f.ID] = struct{}{}
	}
	pruneAccountCacheForLive(live)
	pruneLifecycleState()
	pruneCheckinLocks()

	out := make([]wbAccount, len(files))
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
			if t, ok := parseCreatedAtFromAccessToken(sa.Auth.AccessToken); ok {
				acct.CreatedAt = t.Format(time.RFC3339)
			}
			// ExpiresAt：access token 过期时间（unix 秒）；0 表示未知/旧账号，不展示。
			if sa.Auth.ExpiresAt > 0 {
				acct.ExpiresAt = time.Unix(sa.Auth.ExpiresAt, 0).UTC().Format(time.RFC3339)
			}
			if phys != nil {
				acct.Disabled = phys.Disabled
				acct.TestFailed = parseTestFailedFromAuthJSON(phys.JSON)
				// 禁用原因读盘：本机制的内存集合在插件热重载后为空，只靠它会让
				// 盘上仍 disabled 的号在面板里分不清是「探活中」还是人工禁用。
				// 只在盘上确实 disabled 时才认这个标记——宿主 UI 手工启用会把
				// disabled 改回 false 但保留自定义元数据，此时不该显示禁用徽章。
				if doc := parseFailoverAuthDoc(phys.JSON); doc.failoverDisable && doc.disabled {
					acct.FailoverDisabled = true
					acct.FailoverModel = doc.failoverModel
				}
				// 宿主是否真按这次禁用停掉了路由，只有宿主列表说得准：盘上写着
				// disabled:true 而宿主仍 enabled，说明写盘尚未被吸收（宿主每次请求
				// 结束都用内存 Metadata 重建文件，标记与 disabled 都可能被覆盖）。
				// 把不一致暴露出来，避免面板显示「已禁用」而实际仍在吃流量。
				acct.FailoverUnconfirmed = failoverUnconfirmed(acct.FailoverDisabled, f.Disabled)
				// 永久封禁读盘：11140 是凭据被上游封死的硬事实，盘上带标记就该显示。
				// 它与 disabled 无关——人工启用不会让被封凭据恢复，插件侧排除仍然保留，
				// 直到用户在面板显式清除标记。
				doc2 := parseFailoverAuthDoc(phys.JSON)
				if doc2.permanent {
					acct.Permanent = true
				}
				// 孤儿禁用：盘上 disabled:true 但不带任何归属标记。
				if acct.Disabled && !doc2.manualDisable && !doc2.exhaustedDisable &&
					!doc2.lowCreditDisable && !doc2.permanent {
					acct.OrphanDisable = true
				}
				if phys.Name != "" {
					acct.Name = phys.Name
				}
			}
			acct.Nickname = sa.Account.Nickname
			acct.UID = sa.Account.UID
			if strings.TrimSpace(acct.UID) != "" {
				ensureCounterLoaded(acct.UID, phys.JSON)
				acct.Success, acct.Failed = counterSnapshot(acct.UID)
			}
			acct.Region = "global"

			if fetchCredits {
				plan, ci, cr, errs := cachedAccountDetails(f.ID, sa, force)
				acct.Plan = plan
				acct.Checkin = ci
				acct.Credits = cr
				acct.TrialClaimed = hasTrialPack(cr)
				acct.Registered = resolveRegisteredState(f.ID, sa, plan)
				_ = syncAuthNote(f.AuthIndex, f.ID, sa, cr, acct.Disabled)
				acct.Error = strings.Join(errs, "; ")
			} else {
				if v, ok := accountCache.Load(f.ID); ok {
					if e, ok2 := v.(*accountCacheEntry); ok2 {
						acct.Plan = e.plan
						acct.Checkin = e.checkin
						acct.Credits = e.credits
						acct.TrialClaimed = hasTrialPack(e.credits)
						acct.Registered = cachedRegisteredState(f.ID, e.plan)
					}
				}
				// 缓存缺失时用盘上快照兜底：进程刚重启、watchdog 还没跑完
				// 首轮回灌，或缓存条目已被 4×TTL 的 GC 清掉时，面板首屏
				// 也不会退回「加载中…」。顺手回灌缓存，避免每次渲染都重读盘。
				if acct.Credits == nil && phys != nil {
					if cr := parseCreditsSnapshotFromAuthJSON(phys.JSON); cr != nil {
						acct.Credits = cr
						acct.TrialClaimed = hasTrialPack(cr)
						accountCache.Store(f.ID, &accountCacheEntry{credits: cr, fetched: time.Now()})
					}
				}
			}
			out[i] = acct
		}(i, f)
	}
	wg.Wait()

	var life []map[string]any
	if force && lifecycleEnabled() {
		life = reconcileAllAccounts(true)
		if files2, err2 := hostAuthList(); err2 == nil {
			live := make(map[string]struct{}, len(files2))
			disabledBy := make(map[string]bool, len(files2))
			for _, f := range files2 {
				live[f.AuthIndex] = struct{}{}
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
				if v, ok := accountCache.Load(a.AuthID); ok {
					if e, ok2 := v.(*accountCacheEntry); ok2 {
						if e.credits != nil {
							a.Credits = e.credits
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

	refreshTestFailedSetFromDisk()
	activeID := ensureDefaultActiveAuth(out)
	if force {
		refreshTestFailedSetFromDisk()
	}
	checkinAutoMu.RLock()
	auto := checkinAuto
	checkinAutoMu.RUnlock()
	sum := summarizeCredits(out)
	for i := range out {
		out[i].Selected = out[i].AuthID == activeID
		out[i].TestFailed = isTestFailed(out[i].AuthID)
		if count, until, ok := failoverStateSnapshot(out[i].AuthID); ok && count > 0 {
			out[i].FailCount = count
			if until.After(time.Now()) {
				out[i].Cooling = true
				out[i].CoolUntil = until.Unix()
			}
		}
		// 禁用侧补漏：行构建读到的物理文件可能早于本次禁用落盘（写盘到 watcher
		// 生效的毫秒级窗口），此时盘上还没有标记但内存已登记，仍要显示「禁用探活中」。
		if !out[i].FailoverDisabled && isFailoverDisabledLocal(out[i].AuthID) {
			out[i].FailoverDisabled = true
			out[i].FailoverModel = failoverProbeModelFor(out[i].AuthID)
		}
		// 永久封禁：内存集合是热路径真相源（sidecar 已由启动载入同步进来），
		// 盘上标记只作交叉核对。人工启用不解除这里的排除。
		if isPermanentBanned(out[i].AuthID) {
			out[i].Permanent = true
			out[i].PermanentModel = permanentBanModel(out[i].AuthID)
		}
	}
	resp := map[string]any{
		"accounts":       out,
		"active_auth":    activeID,
		"scheduler_mode": loadedSchedulerMode(),
		"checkin_auto":   auto,
		"lifecycle_auto": lifecycleEnabled(),
		"server_time":    time.Now().Format("2006-01-02 15:04:05"),
		"summary":        sum,
	}
	if len(life) > 0 {
		resp["lifecycle"] = life
	}
	return resp
}

func summarizeCredits(accounts []wbAccount) map[string]any {
	var remain, used, size int64
	var known, disabledN, packs int
	for _, a := range accounts {
		if a.Disabled {
			disabledN++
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
	}
	total := remain + used
	if size > total {
		total = size
	}
	return map[string]any{
		"account_count":  len(accounts),
		"known_count":    known,
		"disabled_count": disabledN,
		"pack_count":     packs,
		"total_remain":   remain,
		"total_used":     used,
		"total_size":     size,
		"total":          total,
		"global_remain":  remain,
		"global_used":    used,
		"global_size":    size,
	}
}

func servePanel(sub string) []byte {
	if sub != "" && sub != "/" && sub != "/panel" && sub != "/panel.html" {
		return []byte("<h1>404</h1>")
	}
	return panelHTML
}

//go:embed panel.html
var panelHTML []byte
