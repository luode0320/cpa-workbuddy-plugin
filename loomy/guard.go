package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// guardTTL 是积分护栏缓存时长。
	guardTTL = 60 * time.Second
	// guardNearMargin 是临近底线时强制回读的余量。
	guardNearMargin = 2000
	// defaultDailyFloor 是每日额度底线默认值。
	defaultDailyFloor = 0.0
)

// errGuardBlocked 表示请求被本地护栏拒绝。
var errGuardBlocked = errors.New("request blocked by guard")

// guardSettings 是护栏的运行时开关。
type guardSettings struct {
	// DailyOnly 表示只用每日额度，绝不消耗永久积分。
	DailyOnly bool
	// PreferDaily 表示优先用快到期积分。
	PreferDaily bool
	// DailyFloor 是每日额度底线，剩余不高于它即视为用完。
	DailyFloor float64
}

// guardEntry 是一个会话的余额缓存。
type guardEntry struct {
	daily   float64
	ok      bool
	at      time.Time
	busy    bool
	retryAt time.Time
}

var (
	// guardMu 保护护栏缓存与开关。
	guardMu sync.Mutex
	// guardCache 是会话余额缓存，键为会话摘要。
	guardCache = map[string]*guardEntry{}
	// guardState 是当前护栏开关。
	guardState = guardSettings{}
)

// sessionDigest 返回会话的短摘要，避免把 session 原值当缓存键。
//
// [参数] session 会话串。
// [返回] string 十六进制摘要。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 会话摘要。
func sessionDigest(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:8])
}

// setGuardSettings 更新护栏开关。
//
// [参数] next 新的护栏开关。
// [返回] 无。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏开关写入。
func setGuardSettings(next guardSettings) {
	guardMu.Lock()
	guardState = next
	guardMu.Unlock()
}

// currentGuardSettings 返回当前护栏开关。
//
// [参数] 无。
// [返回] guardSettings 护栏开关。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏开关读取。
func currentGuardSettings() guardSettings {
	guardMu.Lock()
	defer guardMu.Unlock()
	return guardState
}

// resetGuardCache 清空护栏余额缓存。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏缓存清理。
func resetGuardCache() {
	guardMu.Lock()
	guardCache = map[string]*guardEntry{}
	guardMu.Unlock()
}

// guardDailyPeek 返回缓存的每日余额，不阻塞；缓存缺失或过期时后台刷新。
//
// [参数] session 会话串。
// [返回] float64 每日余额；bool 是否已知。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏余额读取。
func guardDailyPeek(session string) (float64, bool) {
	key := sessionDigest(session)
	guardMu.Lock()
	e := guardCache[key]
	if e == nil {
		e = &guardEntry{}
		guardCache[key] = e
	}
	fresh := e.ok && time.Since(e.at) < guardTTL
	daily, ok := e.daily, e.ok
	start := !fresh && !e.busy && !time.Now().Before(e.retryAt)
	if start {
		e.busy = true
	}
	guardMu.Unlock()
	if start {
		go func() {
			info, err := fetchPoints(context.Background(), session)
			guardMu.Lock()
			e.busy = false
			if err == nil {
				e.daily, e.ok, e.at = info.Daily, true, time.Now()
				e.retryAt = time.Time{}
			} else {
				e.retryAt = time.Now().Add(5 * time.Second)
			}
			guardMu.Unlock()
		}()
	}
	return daily, ok
}

// guardDaily 返回缓存的每日余额，未知时同步拉一次。
//
// [参数] session 会话串。
// [返回] float64 每日余额；bool 是否已知。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏余额同步读取。
func guardDaily(session string) (float64, bool) {
	key := sessionDigest(session)
	guardMu.Lock()
	e := guardCache[key]
	if e == nil {
		e = &guardEntry{}
		guardCache[key] = e
	}
	fresh := e.ok && time.Since(e.at) < guardTTL
	known := e.ok
	daily := e.daily
	start := !fresh && !e.busy && !time.Now().Before(e.retryAt)
	if start {
		e.busy = true
	}
	guardMu.Unlock()
	if fresh {
		return daily, true
	}
	if start {
		info, err := fetchPoints(context.Background(), session)
		guardMu.Lock()
		e.busy = false
		if err == nil {
			e.daily, e.ok, e.at = info.Daily, true, time.Now()
			e.retryAt = time.Time{}
		} else {
			e.retryAt = time.Now().Add(5 * time.Second)
		}
		guardMu.Unlock()
	}
	guardMu.Lock()
	defer guardMu.Unlock()
	if e.ok {
		return e.daily, true
	}
	return daily, known
}

// markGuardStale 让下一次请求重新读取余额。
//
// [参数] session 会话串。
// [返回] 无。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏缓存失效。
func markGuardStale(session string) {
	guardMu.Lock()
	if e := guardCache[sessionDigest(session)]; e != nil {
		e.at = time.Time{}
	}
	guardMu.Unlock()
}

// guardBlock 判定请求是否被本地护栏拦截。
//
// [参数] session 会话串；model 上游模型 id。
// [返回] []byte 拒绝时的错误信封，放行时为 nil；string 拒绝原因。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 请求护栏判定。
func guardBlock(session, model string) ([]byte, string) {
	if isFreeModelForSession(session, model) {
		return nil, ""
	}
	s := currentGuardSettings()
	if !s.DailyOnly && !s.PreferDaily {
		return nil, ""
	}
	daily, ok := guardDaily(session)
	if !ok || daily > s.DailyFloor {
		return nil, ""
	}
	if s.DailyOnly {
		msg := fmt.Sprintf("今日积分剩 %.0f（底线 %.0f），已开启「只用每日额度」", daily, s.DailyFloor)
		return rateLimitedEnvelope("daily_exhausted", msg, retryAfterForDailyReset()), msg
	}
	return preferBlock(session, daily, s)
}

// retryAfterForDailyReset 返回距离下一个业务日重置的秒数。
//
// [参数] 无。
// [返回] int 秒数。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 每日重置等待秒数。
func retryAfterForDailyReset() int {
	secs := int(time.Until(nextDailyReset(time.Now())).Seconds()) + 1
	if secs < 1 {
		secs = 1
	}
	return secs
}

// nextDailyReset 返回下一个 00:10 CST，略晚于 00:05 业务日切换。
//
// [参数] now 当前时间。
// [返回] time.Time 下次重置时间。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 每日重置时间计算。
func nextDailyReset(now time.Time) time.Time {
	t := now.In(cst)
	r := time.Date(t.Year(), t.Month(), t.Day(), 0, 10, 0, 0, cst)
	if !r.After(t) {
		r = r.AddDate(0, 0, 1)
	}
	return r
}

// rateLimitedEnvelope 构造本地 429 错误信封。
//
// [参数] code 错误码；msg 文案；retry 重试等待秒数。
// [返回] []byte 错误信封字节。
// 最近修改时间：2026-12-21 00:40:00；改动原因：新增 Loomy 护栏 429 信封。
func rateLimitedEnvelope(code, msg string, retry int) []byte {
	_ = retry
	return errorEnvelope(code, msg, http.StatusTooManyRequests)
}
