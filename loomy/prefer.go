package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// preferPoolTTL 是账号池视图缓存时长。
	preferPoolTTL = 20 * time.Second
	// longCooldown 表示「短期不会恢复」的冷却阈值。
	longCooldown = 10 * time.Minute
)

// poolMember 是账号池里参与偏好判定的成员。
type poolMember struct {
	AuthID   string
	Key      string
	Session  string
	Priority int
	Daily    float64
	Known    bool
	Usable   bool
}

// dailyLeft 判断成员是否还有每日额度。
//
// [参数] floor 每日额度底线。
// [返回] bool 是否还有每日额度。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好判定。
func (m poolMember) dailyLeft(floor float64) bool {
	return m.Usable && m.Known && m.Daily > floor
}

// preferDailyHold 判断某个账号是否应被本地暂扣。
//
// 自身每日额度已用完，且至少还有一个可用账号仍有每日额度时暂扣，
// 避免提前消耗不会过期的永久积分。
//
// [参数] selfKey 自身会话摘要；selfDaily 自身每日余额；members 成员列表；floor 底线。
// [返回] bool 是否暂扣；int 还有每日额度的其他账号数。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好暂扣判定。
func preferDailyHold(selfKey string, selfDaily float64, members []poolMember, floor float64) (bool, int) {
	if selfDaily > floor {
		return false, 0
	}
	others := 0
	for _, m := range members {
		if m.Key != selfKey && m.dailyLeft(floor) {
			others++
		}
	}
	return others > 0, others
}

// poolOutOfDaily 判断账号池是否整体没有每日额度了。
//
// [参数] members 成员列表；floor 底线。
// [返回] bool 是否全部用完。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 账号池每日额度判定。
func poolOutOfDaily(members []poolMember, floor float64) bool {
	any := false
	for _, m := range members {
		if !m.Usable {
			continue
		}
		any = true
		if !m.Known || m.Daily > floor {
			return false
		}
	}
	return any
}

var (
	// preferMu 保护偏好暂扣状态。
	preferMu sync.Mutex
	// preferReleased 是最近一次释放暂扣的业务日。
	preferReleased string
	// preferHeld 记录被本功能暂扣的会话摘要。
	preferHeld = map[string]bool{}
)

// preferMembers 把账号池快照转成偏好成员列表。
//
// [参数] 无。
// [返回] []poolMember 成员列表。
// 最近修改时间：2026-12-21 06:10:00；改动原因：偏好成员读取前按需刷新账号池。
func preferMembers() []poolMember {
	ensurePool()
	records := pool.snapshot()
	out := make([]poolMember, 0, len(records))
	for _, rec := range records {
		if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
			continue
		}
		m := poolMember{AuthID: rec.Name, Key: sessionDigest(rec.Auth.Session), Session: rec.Auth.Session}
		m.Usable = !rec.Disabled && (rec.Auth.Status == "" || strings.EqualFold(rec.Auth.Status, "active"))
		preferMu.Lock()
		owned := preferHeld[m.Key]
		preferMu.Unlock()
		if owned {
			m.Usable = true
		}
		out = append(out, m)
	}
	return out
}

// withBalances 给成员补上每日余额。
//
// [参数] members 成员列表；skipKey 跳过的会话摘要。
// [返回] []poolMember 带余额的成员副本。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好余额填充。
func withBalances(members []poolMember, skipKey string) []poolMember {
	out := make([]poolMember, len(members))
	copy(out, members)
	for i := range out {
		m := &out[i]
		if m.Session == "" {
			continue
		}
		m.Daily, m.Known = guardDailyPeek(m.Session)
		if m.Known || !m.Usable || m.Key == skipKey {
			continue
		}
		m.Daily, m.Known = guardDaily(m.Session)
	}
	return out
}

// preferBlock 是 prefer_daily 开关下的护栏分支。
//
// [参数] session 会话串；daily 自身每日余额；s 护栏开关。
// [返回] []byte 拒绝信封或 nil；string 拒绝原因。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好护栏分支。
func preferBlock(session string, daily float64, s guardSettings) ([]byte, string) {
	key := sessionDigest(session)
	members := withBalances(preferMembers(), key)
	hold, others := preferDailyHold(key, daily, members, s.DailyFloor)
	if !hold {
		maybeReleaseHeld(members, s)
		return nil, ""
	}
	preferMu.Lock()
	preferHeld[key] = true
	preferMu.Unlock()
	reset := nextDailyReset(time.Now())
	msg := fmt.Sprintf("今日额度已用完（剩 %.0f，底线 %.0f），还有 %d 个账号有每日额度，先用它们；本号 %s 前不动永久积分", daily, s.DailyFloor, others, reset.Format("01-02 15:04"))
	return rateLimitedEnvelope("daily_preferred", msg, retryAfterForDailyReset()), msg
}

// maybeReleaseHeld 在整池都没有每日额度时释放本功能暂扣的账号。
//
// [参数] members 成员列表；s 护栏开关。
// [返回] 无。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好暂扣释放。
func maybeReleaseHeld(members []poolMember, s guardSettings) {
	if !s.PreferDaily || s.DailyOnly || !poolOutOfDaily(members, s.DailyFloor) {
		return
	}
	day := businessDay(time.Now())
	preferMu.Lock()
	if preferReleased == day && len(preferHeld) == 0 {
		preferMu.Unlock()
		return
	}
	preferReleased = day
	preferHeld = map[string]bool{}
	preferMu.Unlock()
}

// resetPreferState 清空偏好暂扣状态。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 偏好状态清理。
func resetPreferState() {
	preferMu.Lock()
	preferHeld = map[string]bool{}
	preferReleased = ""
	preferMu.Unlock()
}

// isFreeModelForSession 判断某会话下的模型是否免费。
//
// 免费模型永不进入护栏，避免误伤。
//
// [参数] session 会话串；id 上游模型 id。
// [返回] bool 是否免费。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 免费模型判定。
func isFreeModelForSession(session, id string) bool {
	entry := accountCatalogCache(session)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	for _, m := range entry.models {
		if strings.EqualFold(m.ID, id) {
			if freeMarker(m.Name) {
				return true
			}
			return strings.TrimSpace(m.Name) == "" && defaultFreeModels[strings.ToLower(id)]
		}
	}
	return defaultFreeModels[strings.ToLower(id)]
}

// defaultFreeModels 是已知免费的模型集合。
var defaultFreeModels = map[string]bool{
	"spark-x2.6": true,
	"spark-x":    true,
}

// freeMarker 判断模型展示名是否带免费标记。
//
// [参数] name 模型展示名。
// [返回] bool 是否带免费标记。
// 最近修改时间：2026-12-21 01:00:00；改动原因：新增 Loomy 免费标记识别。
func freeMarker(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "限时免费") {
		return true
	}
	return strings.Contains(lower, "x0.0")
}
