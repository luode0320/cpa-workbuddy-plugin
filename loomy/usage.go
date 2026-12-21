package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ledgerPath 是积分收支流水路径。
const ledgerPath = "/points/records"

// businessDay 把时间换算成业务日（00:05 CST 切日）。
//
// [参数] t 待换算时间。
// [返回] string 业务日 YYYY-MM-DD。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 用量业务日换算。
func businessDay(t time.Time) string {
	return t.In(cst).Add(-5 * time.Minute).Format("2006-01-02")
}

// todayStartMS 返回当前业务日 00:05 CST 的毫秒时间戳。
//
// [参数] 无。
// [返回] int64 业务日起点毫秒戳。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 业务日起点。
func todayStartMS() int64 {
	t := time.Now().In(cst).Add(-5 * time.Minute)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 5, 0, 0, cst).UnixMilli()
}

// ledgerDay 是一天的积分消耗。
type ledgerDay struct {
	Day       string  `json:"day"`
	Daily     float64 `json:"daily"`
	Permanent float64 `json:"permanent"`
}

// usageAccount 是一个账号的用量折叠结果。
type usageAccount struct {
	AuthID         string      `json:"auth_id"`
	Account        string      `json:"account"`
	Disabled       bool        `json:"disabled"`
	Daily          float64     `json:"daily"`
	Permanent      float64     `json:"permanent"`
	TodayDaily     float64     `json:"today_daily"`
	TodayPermanent float64     `json:"today_permanent"`
	Days           []ledgerDay `json:"days"`
	Error          string      `json:"error,omitempty"`
	Partial        bool        `json:"partial,omitempty"`
	At             int64       `json:"at"`
}

// usageSnapshot 是用量看板的一次汇总。
type usageSnapshot struct {
	Items       []usageAccount `json:"items"`
	Week        []ledgerDay    `json:"week"`
	TodayDaily  float64        `json:"today_daily"`
	TodayPerm   float64        `json:"today_permanent"`
	DailyLeft   float64        `json:"daily_left"`
	BusinessDay string         `json:"business_day"`
	At          string         `json:"at"`
}

var (
	// usageMu 保护用量缓存。
	usageMu sync.Mutex
	// usageCache 是用量缓存，键为账号文件名。
	usageCache = map[string]usageAccount{}
	// usageCacheAt 是用量缓存时间。
	usageCacheAt = map[string]time.Time{}
)

// recordTime 读取流水行里的时间字段。
//
// [参数] r 流水行对象。
// [返回] time.Time 解析出的时间；无法解析时为零值。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 流水时间解析。
func recordTime(r map[string]any) time.Time {
	for _, k := range []string{"createTime", "createdAt", "createAt", "gmtCreate", "recordTime", "time"} {
		switch v := r[k].(type) {
		case float64:
			if v > 1e12 {
				return time.UnixMilli(int64(v))
			}
			if v > 1e9 {
				return time.Unix(int64(v), 0)
			}
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 1e12 {
				return time.UnixMilli(n)
			}
			for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05"} {
				if t, err := time.ParseInLocation(layout, v, cst); err == nil {
					return t
				}
			}
		}
	}
	return time.Time{}
}

// fetchLedger 拉取流水并按业务日折叠消耗。
//
// [参数] ctx 上下文；session 凭据；days 业务日表；oldest 窗口最早业务日。
// [返回] bool 是否完整翻完窗口；error 失败原因。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 流水拉取与折叠。
func fetchLedger(ctx context.Context, session string, days map[string]*ledgerDay, oldest string) (bool, error) {
	seen := 0
	for page := 1; page <= ledgerMaxPages; page++ {
		path := fmt.Sprintf("%s?pageNo=%d&pageSize=%d&recordType=all", ledgerPath, page, ledgerPageSize)
		d, err := gatewayCall(ctx, http.MethodGet, path, session, nil)
		if err != nil {
			return false, err
		}
		list, _ := d["list"].([]any)
		total := int(toFloat(d["total"]))
		older := 0
		for _, it := range list {
			r, _ := it.(map[string]any)
			if r == nil {
				continue
			}
			day := strings.TrimSpace(fmt.Sprint(r["dailyCycleDate"]))
			if day == "" || day == "<nil>" {
				if ts := recordTime(r); !ts.IsZero() {
					day = businessDay(ts)
				}
			}
			if day != "" && day < oldest {
				older++
				continue
			}
			if r["direction"] != "debit" {
				continue
			}
			ld := days[day]
			if ld == nil {
				continue
			}
			pts := toFloat(r["pointsActual"])
			if pts <= 0 {
				pts = toFloat(r["points"])
			}
			if r["consumeSource"] == "daily" {
				ld.Daily += pts
			} else {
				ld.Permanent += pts
			}
		}
		seen += len(list)
		if len(list) == 0 || seen >= total || older == len(list) {
			return true, nil
		}
	}
	return false, nil
}

// usageForAccount 读取一个账号的用量折叠结果。
//
// [参数] rec 账号记录；force 是否强制回源。
// [返回] usageAccount 用量结果。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 账号用量读取。
func usageForAccount(rec accountRecord, force bool) usageAccount {
	usageMu.Lock()
	if u, ok := usageCache[rec.Name]; ok && !force && time.Since(usageCacheAt[rec.Name]) < activityCacheTTL {
		usageMu.Unlock()
		u.Disabled = rec.Disabled
		return u
	}
	usageMu.Unlock()
	u := usageAccount{AuthID: rec.Name, Disabled: rec.Disabled, At: time.Now().UnixMilli()}
	if rec.Auth != nil {
		u.Account = accountLabel(rec.Auth)
	}
	if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
		u.Error = errEmptySession.Error()
		return u
	}
	now := time.Now()
	days := map[string]*ledgerDay{}
	order := make([]string, 0, usageDays)
	for i := usageDays - 1; i >= 0; i-- {
		d := businessDay(now.AddDate(0, 0, -i))
		days[d] = &ledgerDay{Day: d}
		order = append(order, d)
	}
	complete, err := fetchLedger(context.Background(), rec.Auth.Session, days, order[0])
	if err != nil {
		u.Error = err.Error()
	}
	u.Partial = !complete
	for _, d := range order {
		u.Days = append(u.Days, *days[d])
	}
	today := days[order[len(order)-1]]
	u.TodayDaily, u.TodayPermanent = today.Daily, today.Permanent
	if p, errP := pointsForAccount(rec, force); errP == nil {
		u.Daily, u.Permanent = p.Daily, p.Permanent
	} else if u.Error == "" {
		u.Error = errP.Error()
	}
	usageMu.Lock()
	usageCache[rec.Name] = u
	usageCacheAt[rec.Name] = time.Now()
	usageMu.Unlock()
	return u
}

// usageOverview 汇总所有账号的用量。
//
// [参数] force 是否强制回源。
// [返回] usageSnapshot 用量汇总。
// 最近修改时间：2026-12-21 06:10:00；改动原因：用量汇总读取前按需刷新账号池。
func usageOverview(force bool) usageSnapshot {
	ensurePool()
	records := pool.snapshot()
	out := usageSnapshot{Items: make([]usageAccount, 0, len(records)), Week: make([]ledgerDay, usageDays)}
	for _, rec := range records {
		slot := usageForAccount(rec, force)
		out.TodayDaily += slot.TodayDaily
		out.TodayPerm += slot.TodayPermanent
		out.DailyLeft += slot.Daily
		out.Items = append(out.Items, slot)
		for i, d := range slot.Days {
			if i < len(out.Week) {
				if out.Week[i].Day == "" {
					out.Week[i].Day = d.Day
				}
				out.Week[i].Daily += d.Daily
				out.Week[i].Permanent += d.Permanent
			}
		}
	}
	out.BusinessDay = businessDay(time.Now())
	out.At = nowRFC3339()
	return out
}

// invalidateUsage 清空某个账号的用量缓存。
//
// [参数] name 账号文件名；空串表示全部。
// [返回] 无。
// 最近修改时间：2026-12-20 23:20:00；改动原因：新增 Loomy 用量缓存失效。
func invalidateUsage(name string) {
	usageMu.Lock()
	if name == "" {
		usageCache = map[string]usageAccount{}
		usageCacheAt = map[string]time.Time{}
	} else {
		delete(usageCache, name)
		delete(usageCacheAt, name)
	}
	usageMu.Unlock()
}
