package main

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// quotaLookupTimeout 是单账号额度查询的超时上限。
//
// 额度端点本身很快（生产实测单次约 1 秒内返回），但它要过账号闸门排队，
// 闸门等待叠加网络耗时可能明显变长，因此给一个独立上限，
// 避免面板为了等额度把整张卡片列表拖死。
const quotaLookupTimeout = 20 * time.Second

// quotaLookupConcurrency 是额度查询的并发上限。
//
// 取 4 是权衡结果：账号少时几乎瞬时完成，账号多时也不会一次性打开过多
// 上游连接把宿主资源打满。
const quotaLookupConcurrency = 4

// errQuotaRefreshNoResult 是刷新未返回结果时的失败说明。
//
// 面板与单飞入口都要用它构造降级视图，同一语义只留一处文案。
const errQuotaRefreshNoResult = "额度刷新未返回结果"

// quotaRefreshMu 串行化整轮额度刷新，避免面板并发请求重复打上游。
//
// 额度端点要过账号闸门排队，多个并发刷新会互相挤占账号在途位，
// 把用户正在等结果的真实对话请求挤到后面。
var quotaRefreshMu sync.Mutex

// handleQuotaQuery 返回账号的订阅额度视图。
//
// 路由独立于 /accounts 是刻意的：额度查询要打真实上游，耗时可达秒级，
// 并进账号列表会让整个面板的常规刷新都被拖慢。面板因此并行发起两个请求，
// 账号列表先到先渲染，额度随后补齐。
//
// query 参数 auth_index 可选：给了只查该账号，不给则查全部账号。
// 单账号失败不影响其它账号：失败项只带 error 字段，其余字段留空。
//
// 读取顺序固定为「先读盘、后按需刷新」：面板首屏要立刻出数，
// 而额度端点要过账号闸门排队、耗时可达秒级，每次打开面板都全量打上游
// 既拖慢首屏，也会挤占用户正在等结果的真实对话请求。
// 快照缺失或超过陈旧阈值才打上游，打完立刻落盘供下次首屏直接回显。
// [参数] req: 管理请求。
// [返回] {quotas: [...], count: N, total: {...}}；账号列表读取失败时返回 {error}。
// 最近修改时间：2026-12-14 01:20:00；改动原因：改为先读盘、过期才刷新，避免每次首屏全量打上游。
func handleQuotaQuery(req pluginapi.ManagementRequest) map[string]any {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return map[string]any{"error": fmt.Sprintf("读取账号失败：%v", errList)}
	}

	// 1. 指定账号时只查这一个：面板的「刷新额度」按钮按账号触发。
	authIndex := ""
	if vals := req.Query["auth_index"]; len(vals) > 0 {
		authIndex = strings.TrimSpace(vals[0])
	}
	targets := accounts
	if authIndex != "" {
		found, errFind := findAccountForTest(authIndex)
		if errFind != nil {
			return map[string]any{"error": errFind.Error()}
		}
		targets = []*StoredAuth{found}
	}

	// 2. 跳过已禁用账号：禁用意味着用户主动停用这个账号，没必要替它查额度。
	active := make([]*StoredAuth, 0, len(targets))
	for _, sa := range targets {
		if sa != nil && !sa.Disabled {
			active = append(active, sa)
		}
	}

	// 3. 先读盘：快照里已有的账号直接回显，只有缺失或过期的才需要打上游。
	snapshots := quotaSnapshotAll()
	needRefresh := make([]*StoredAuth, 0, len(active))
	views := make(map[string]*quotaInfo, len(active))
	for _, sa := range active {
		entry, ok := snapshots[sa.AuthID]
		if ok && !quotaSnapshotNeedsRefresh(entry, true) {
			view := entry
			view.Stale = false
			view.Error = ""
			views[sa.AuthID] = &view
			continue
		}
		needRefresh = append(needRefresh, sa)
	}

	// 4. 需要刷新的账号才打上游：并发查询 + 单飞锁，避免并发面板请求重复打上游。
	//
	// 单飞锁内必须重新判定新鲜度：等锁期间可能已有别的请求刷完，
	// 再打一次上游就是纯浪费，也会让账号闸门白排一轮队。
	refreshed := refreshQuotaForAccounts(needRefresh, quotaLookupTimeout)

	// 5. 合并两路结果：刷新的用新值，未刷新的用快照值。
	results := make([]*quotaInfo, 0, len(active))
	for _, sa := range active {
		if view, ok := refreshed[sa.AuthID]; ok {
			results = append(results, view)
			continue
		}
		if view, ok := views[sa.AuthID]; ok {
			results = append(results, view)
			continue
		}
		// 6. 走到这里说明刷新失败且没有快照：给出纯失败视图，额度字段留空。
		results = append(results, degradedQuotaView(sa, errors.New(errQuotaRefreshNoResult)))
	}

	// 7. 汇总可用账号的总额度：卡片数据只来自本轮结果，不额外打上游。
	summary := sumAvailableQuota(results)

	return map[string]any{
		"quotas": results,
		"count":  len(results),
		"total":  summary,
	}
}

// fetchQuotaForPanel 查询单个账号的额度，失败时降级成带 error 的视图。
//
// 面板要的是「每个账号一行额度」，因此单个账号查不到额度不能让整次查询失败：
// 失败项照样返回，只是额度字段为空并带 error 说明。
//
// 降级不是终点：上次成功抓到的额度会作为陈旧快照回显，并标注 stale 与失败原因。
// 用户看到的是一个带「陈旧」标记的旧值，而不是一片空白——空白会被读成「额度为零」。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] 额度视图；失败时 error 字段非空。
// 最近修改时间：2026-12-13 02:10:00；改动原因：新增，单账号失败降级。
func fetchQuotaForPanel(sa *StoredAuth, timeout time.Duration) *quotaInfo {
	if sa == nil {
		return &quotaInfo{Error: "账号为空"}
	}

	info, errFetch := fetchQuota(sa, timeout)
	if errFetch != nil {
		return degradedQuotaView(sa, errFetch)
	}

	// 1. 抓取成功：记录快照，供上游不可达时回显。
	recordQuotaSnapshot(*info)
	return info
}

// degradedQuotaView 构造额度查询失败时的降级视图。
//
// 降级优先回显上次成功抓到的快照，并保留该快照自己的抓取时刻：
// 回显的是旧数据，把抓取时刻刷新成当下会骗用户以为数据是新的。
// 快照不存在时才返回纯失败视图。
// [参数] sa: 账号；errFetch: 本次失败原因。
// [返回] 额度视图；带 stale 标记与失败说明。
// 最近修改时间：2026-12-13 20:40:00；改动原因：新增，失败时回显上次快照。
func degradedQuotaView(sa *StoredAuth, errFetch error) *quotaInfo {
	// 1. 登录态失效要单独标出来：它对应的处置是重新授权，与「额度暂时查不到」不同。
	authInvalid := false
	var upErr *upstreamError
	if errors.As(errFetch, &upErr) {
		authInvalid = upErr.isAuthFailure()
	}

	snapshot, ok := quotaSnapshotOf(sa.AuthID)
	if !ok {
		return &quotaInfo{
			AuthID:      sa.AuthID,
			Label:       sa.Label,
			AuthInvalid: authInvalid,
			Error:       errFetch.Error(),
		}
	}

	// 2. 回显快照：保留快照的抓取时刻，叠加本次失败原因与登录态失效标记。
	view := snapshot
	view.Stale = true
	view.Error = errFetch.Error()
	view.AuthInvalid = authInvalid
	return &view
}

// quotaSnapshotOf 读取单个账号的额度快照。
// [参数] authID: 账号标识。
// [返回] 快照条目与是否存在。
// 最近修改时间：2026-12-13 20:40:00；改动原因：新增，快照单条读取。
func quotaSnapshotOf(authID string) (quotaInfo, bool) {
	key := strings.TrimSpace(authID)
	if key == "" {
		return quotaInfo{}, false
	}
	entry, ok := quotaSnapshotAll()[key]
	return entry, ok
}

// refreshQuotaForAccounts 刷新指定账号的额度，刷新结果落盘。
//
// 并发单飞：整个刷新过程持一把全局锁，同一时刻只有一轮刷新在打上游。
// 面板首屏、面板手动刷新与后台周期刷新都走这个入口，
// 因此不会出现「面板开三个标签页就打出三倍上游请求」。
//
// 锁内二次判定新鲜度：等锁期间可能已有别的请求刷完全部账号，
// 这时直接用快照回显，不再打一次上游。
// [参数] accounts: 待刷新账号；timeout: 单账号查询超时。
// [返回] 账号标识到额度视图的映射（失败账号也带降级视图）。
// 最近修改时间：2026-12-14 01:25:00；改动原因：新增，额度刷新单飞入口，面板与后台共用。
func refreshQuotaForAccounts(accounts []*StoredAuth, timeout time.Duration) map[string]*quotaInfo {
	out := make(map[string]*quotaInfo, len(accounts))
	if len(accounts) == 0 {
		return out
	}

	quotaRefreshMu.Lock()
	defer quotaRefreshMu.Unlock()

	// 1. 锁内二次判定：等锁期间别的请求可能已经刷完，无需再打上游。
	snapshots := quotaSnapshotAll()
	pending := make([]*StoredAuth, 0, len(accounts))
	for _, sa := range accounts {
		if sa == nil {
			continue
		}
		entry, ok := snapshots[sa.AuthID]
		if ok && !quotaSnapshotNeedsRefresh(entry, true) {
			view := entry
			view.Stale = false
			view.Error = ""
			out[sa.AuthID] = &view
			continue
		}
		pending = append(pending, sa)
	}
	if len(pending) == 0 {
		return out
	}

	// 2. 并发查询：每个账号独立取闸门许可，互不排队，墙钟时间取决于最慢的一个。
	//
	// 并发数设上限：账号多时一次全开会同时打开几十条上游连接，既可能触发
	// 上游频率风控，也会把宿主进程的文件描述符打满。
	results := make([]*quotaInfo, len(pending))
	var waitGroup sync.WaitGroup
	semaphore := make(chan struct{}, quotaLookupConcurrency)
	for idx, sa := range pending {
		waitGroup.Add(1)
		go func(index int, account *StoredAuth) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			results[index] = fetchQuotaForPanel(account, timeout)
		}(idx, sa)
	}
	waitGroup.Wait()

	// 3. 汇总落盘：只把成功抓到的值写进快照，失败账号保留上次快照。
	for _, view := range results {
		if view == nil || view.Error != "" {
			continue
		}
		out[view.AuthID] = view
	}
	// 4. 落盘失败不影响内存镜像：面板本轮仍能读到刚抓到的值。
	if errPersist := persistQuotaSnapshots(); errPersist != nil {
		log.Printf("[doubao] 持久化额度快照失败：%v", errPersist)
	}

	// 5. 刷新失败的账号回显上次快照，没有快照时给纯失败视图。
	for idx, sa := range pending {
		if _, ok := out[sa.AuthID]; ok {
			continue
		}
		view := results[idx]
		if view == nil {
			out[sa.AuthID] = degradedQuotaView(sa, errors.New(errQuotaRefreshNoResult))
			continue
		}
		out[sa.AuthID] = view
	}
	return out
}

// refreshQuotaSnapshots 刷新全部可用账号的额度并落盘快照。
//
// 供后台周期刷新使用：刷新成功后写盘，上游不可达时保留旧快照不动，
// 等价于「只记成功值」的语义。
// [参数] timeout: 单账号查询超时。
// [返回] 刷新失败原因；全部成功时返回空串。
// 最近修改时间：2026-12-13 20:40:00；改动原因：新增，后台周期刷新。
func refreshQuotaSnapshots(timeout time.Duration) string {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return fmt.Sprintf("读取账号失败：%v", errList)
	}

	active := make([]*StoredAuth, 0, len(accounts))
	for _, sa := range accounts {
		if sa != nil && !sa.Disabled {
			active = append(active, sa)
		}
	}

	results := refreshQuotaForAccounts(active, timeout)
	failed := 0
	for _, sa := range active {
		view, ok := results[sa.AuthID]
		if !ok || view == nil || view.Error != "" {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Sprintf("%d 个账号额度刷新失败，保留上次快照", failed)
	}
	return ""
}
