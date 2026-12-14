package main

import (
	"strings"
	"time"
)

// 令牌续期双保险（2026-12-14）。
//
// 两条独立的保险各自触发一次换票，任一命中即需续期：
//  1. 主动续期：距上次成功续期满 keepaliveRefreshThreshold()（默认 7 小时）；
//  2. 24 小时兜底：距上次成功换票满 keepaliveLeadWindow（24 小时）无条件换票。
//
// 关于第 2 条的口径：上游换票响应不含任何有效期字段，access token 是加密二进制、
// 无法反解到期时刻，因此「到期前 24 小时」无法锚定到真实到期时刻
// （根因见 doc/4-bugs/）。经裁定，24h 兜底改为「距上次换票满 24 小时」。
// 由于 7h 主动阈值先于 24h 命中，这条在正常路径下被覆盖，仅作为阈值配置
// 失守时的最后一道保险。
//
// 为什么判定必须落在插件侧：宿主在每次 refresh 成功后都会把
// NextRefreshAfter 清零（conductor_refresh.go 的 updated.NextRefreshAfter = time.Time{}），
// 下一轮重新回到 metadata 的 refresh_interval_seconds。
// 只靠插件单次下发 NextRefreshAfter 的设计长程必然失效。
// 插件侧保存 refreshed_at 自己记账，宿主只负责按节奏来问。

const (
	// keepaliveLeadWindow 是兜底换票窗口：距上次成功换票满 24 小时无条件换票。
	//
	// 上游不返回 access token 有效期，无法锚定「到期前 24 小时」，
	// 经裁定改为距上次换票满 24 小时；它是 7h 主动阈值失守时的最后保险。
	// 最近修改时间：2026-12-14 09:00:00；改动原因：由「到期前 24h」改为「距上次换票满 24h」。
	keepaliveLeadWindow = 24 * time.Hour
	// keepaliveActiveInterval 是主动续期的承诺间隔（8 小时）。
	//
	// 与 traework/workbuddy 的同款口径一致：这是间隔上限而不是目标值。
	// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，8 小时主动续期口径。
	keepaliveActiveInterval = 8 * time.Hour
	// keepaliveCheckInterval 是判定粒度：插件每隔多久判定一次。
	//
	// 判定是离散采样，只有「阈值 + 采样间隔」不超过承诺间隔，
	// 实际刷新间隔才落在承诺范围内。阈值取 8h − 1h = 7h，实际间隔落在 [7h, 8h]。
	// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，消除「阈值+采样间隔」超标的根因。
	keepaliveCheckInterval = 1 * time.Hour
)

// keepaliveRefreshThreshold 返回主动续期的触发阈值。
//
// 阈值 = 承诺间隔 − 判定粒度，保证实际刷新间隔落在 [7h, 8h]。
// 阈值不低于 1 分钟，避免极端参数下退化成每分钟刷一次。
//
// [参数] 无。
// [返回] time.Duration：主动续期触发阈值。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，主动续期阈值。
func keepaliveRefreshThreshold() time.Duration {
	d := keepaliveActiveInterval - keepaliveCheckInterval
	if d < time.Minute {
		return time.Minute
	}
	return d
}

// keepaliveDue 判断账号此刻是否需要换票。
//
// 三条命中任一即需要：
//  1. 从未续期过（refreshedAt 缺失）——先刷一次建立基准；
//  2. 距上次成功续期满 keepaliveRefreshThreshold()（7 小时）——主动续期；
//  3. 距上次成功换票满 keepaliveLeadWindow（24 小时）——兜底。
//
// 缺 jwtToken 的账号无法换票，由调用方跳过，不在这里判定。
//
// [参数] sa 账号凭据；now 判定时刻。
// [返回] bool：true 表示本轮需要换票。
// 最近修改时间：2026-12-14 09:00:00；改动原因：24h 兜底由到期锚点改为距上次换票。
func keepaliveDue(sa *storedAuth, now time.Time) bool {
	if sa == nil {
		return false
	}
	if strings.TrimSpace(sa.Auth.JWTToken) == "" {
		return false
	}
	// 1. 从未续期过：先刷一次建立基准。
	if sa.RefreshedAt <= 0 {
		return true
	}
	elapsed := now.Sub(time.Unix(sa.RefreshedAt, 0))
	// 2. 主动续期：距上次成功续期满阈值（7 小时）。
	if elapsed >= keepaliveRefreshThreshold() {
		return true
	}
	// 3. 24 小时兜底：距上次换票满 24 小时无条件换票。
	// 正常路径下第 2 条先命中，这里作为阈值配置失守时的最后保险。
	return pastLeadWindow(sa.RefreshedAt, now)
}

// pastLeadWindow 判断距上次换票是否已满 24 小时兜底窗口。
//
// 抽成独立判据是为了能单独测试它，不被 keepaliveDue 中更早命中的
// 7h 主动阈值遮蔽。
//
// [参数] refreshedAt 上次成功换票的秒级时间戳；now 判定时刻。
// [返回] bool：true 表示已满 24 小时兜底窗口。
// 最近修改时间：2026-12-14 09:00:00；改动原因：新增，24h 兜底判据。
func pastLeadWindow(refreshedAt int64, now time.Time) bool {
	if refreshedAt <= 0 {
		return false
	}
	return now.Sub(time.Unix(refreshedAt, 0)) >= keepaliveLeadWindow
}
