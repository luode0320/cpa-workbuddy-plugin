// cache.go holds the per-account in-memory cache for plan / checkin / credits
// snapshots and the singleflight machinery that dedups concurrent upstream
// fetches for the same account. The cache is the coordination point between
// the dashboard, reconcile, and scheduler pick paths.
package main

import (
	"sort"
	"sync"
	"time"
)

// the failed field falls back to the previous value instead of being wiped.
type accountCacheEntry struct {
	checkin    *checkinSummary
	credits    *creditsSummary
	plan       string
	registered *bool // nil = 未探测；面板仅在无 plan 时才探测注册态
	fetched    time.Time
}

var (
	accountCache    sync.Map // auth_id (auth.ID) -> *accountCacheEntry
	accountCacheTTL = 45 * time.Second
)

// accountDetailFlight is a per-authID singleflight: concurrent dashboard /
// reconcile callers for the same account share one upstream fetch instead of
// stampeding the billing API.
var accountDetailFlight sync.Map // authID -> *accountDetailCall

type accountDetailCall struct {
	done chan struct{}
	plan string
	ci   *checkinSummary
	cr   *creditsSummary
	errs []string
}

// cachedAccountDetails fetches plan/checkin/credits concurrently (upstream
// round-trip dominates; 3 serial calls ≈ 3× latency). On any individual
// failure the previous cached value is kept (stale-while-error) so a
// transient upstream 500 does not blank the panel row.
func cachedAccountDetails(authID string, sa *storedAuth, force bool) (plan string, ci *checkinSummary, cr *creditsSummary, errs []string) {
	var prev *accountCacheEntry
	if v, ok := accountCache.Load(authID); ok {
		prev = v.(*accountCacheEntry)
		if !force && time.Since(prev.fetched) < accountCacheTTL {
			return prev.plan, prev.checkin, prev.credits, nil
		}
	}

	call := &accountDetailCall{done: make(chan struct{})}
	actual, loaded := accountDetailFlight.LoadOrStore(authID, call)
	if loaded {
		other := actual.(*accountDetailCall)
		<-other.done
		if v, ok := accountCache.Load(authID); ok {
			if e, ok2 := v.(*accountCacheEntry); ok2 {
				return e.plan, e.checkin, e.credits, other.errs
			}
		}
		return other.plan, other.ci, other.cr, other.errs
	}
	defer func() {
		call.plan, call.ci, call.cr, call.errs = plan, ci, cr, errs
		close(call.done)
		accountDetailFlight.Delete(authID)
	}()

	var (
		wg      sync.WaitGroup
		errMu   sync.Mutex
		errList []string
		// creditsFetched 区分「本轮真的取到新积分」与「沿用上一次缓存」。
		creditsFetched bool
	)
	addErr := func(msg string) {
		errMu.Lock()
		errList = append(errList, msg)
		errMu.Unlock()
	}
	wg.Add(3)
	go func() { defer wg.Done(); plan = fetchPaymentType(sa) }()
	go func() {
		defer wg.Done()
		if c, err := fetchCheckinStatus(sa); err == nil {
			ci = c
		} else {
			addErr("checkin: " + err.Error())
		}
	}()
	go func() {
		defer wg.Done()
		if r, err := fetchUserResource(sa); err == nil {
			cr = r
			creditsFetched = true
		} else {
			addErr("credits: " + err.Error())
		}
	}()
	wg.Wait()
	if prev != nil {
		if ci == nil {
			ci = prev.checkin
		}
		if cr == nil {
			cr = prev.credits
		}
		if plan == "" {
			plan = prev.plan
		}
	}
	now := time.Now()
	if cr != nil {
		cr.FetchedAt = now.UTC().Format(time.RFC3339)
	}
	accountCache.Store(authID, &accountCacheEntry{checkin: ci, credits: cr, plan: plan, fetched: now})
	// 只有真正从上游取到的新快照才标记待落盘；沿用旧值（本次失败）时
	// 盘上已是最接近的数据，重复写盘只会制造无意义的 fsnotify 事件。
	if creditsFetched {
		tagCreditsPersist(sa.Account.UID, cr)
		// 写快照 + 分级：任何路径取到新积分后都要让三档分级立刻生效，
		// 否则被硬积分线禁用的账号要等到下一轮小时扫描才可能解禁。
		if cr != nil {
			recordCreditSnapshot(authID, cr, sa.Account.Nickname, accountRegion(sa))
			authIndex, _ := resolveAuthIndexAndID(authID)
			gradeCreditsForAuth(authIndex, authID, sa, cr)
		}
	}
	pruneAccountCacheSoftCap(accountCacheSoftCap)
	return plan, ci, cr, errList
}

// accountCacheSoftCap limits concurrent cache entries (auth churn / index thrash).
const accountCacheSoftCap = 256

// pruneAccountCacheSoftCap drops excess entries with the oldest fetched time.
func pruneAccountCacheSoftCap(capN int) {
	if capN <= 0 {
		return
	}
	type item struct {
		key string
		at  time.Time
	}
	var items []item
	accountCache.Range(func(key, value any) bool {
		k, _ := key.(string)
		e, ok := value.(*accountCacheEntry)
		if !ok || k == "" {
			accountCache.Delete(key)
			return true
		}
		items = append(items, item{key: k, at: e.fetched})
		return true
	})
	if len(items) <= capN {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	drop := len(items) - capN
	for i := 0; i < drop; i++ {
		accountCache.Delete(items[i].key)
	}
}

// cachedCredits returns the cached credits snapshot for an auth ID, or nil
// when absent. Used by handlers that only need the last known values without triggering an upstream fetch.
func cachedCredits(authID string) *creditsSummary {
	v, ok := accountCache.Load(authID)
	if !ok {
		return nil
	}
	e, ok := v.(*accountCacheEntry)
	if !ok || e == nil {
		return nil
	}
	return e.credits
}
