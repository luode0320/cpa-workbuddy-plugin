package main

import (
	"strings"
	"time"
)

// 本文件负责会话续期的到期点派生。
//
// 到期点由已落盘的 last_renew_at 派生，而不是另设一份内存态：插件热重载、
// 容器重建、进程重启后内存态会丢，用内存态判定会让「配置一更新就触发一轮
// 续期」的问题在每次热重载后复发。

// renewInterval 返回当前生效的会话续期间隔。
// [参数] 无。
// [返回] 续期间隔；配置缺省或非法时返回默认值。
// 最近修改时间：2026-12-13 18:10:00；改动原因：新增，续期周期统一出口。
func renewInterval() time.Duration {
	seconds := currentConfig().RenewIntervalSeconds
	if seconds <= 0 {
		return defaultRenewInterval
	}
	return time.Duration(seconds) * time.Second
}

// renewDueAt 计算下一次续期的到期时刻。
// [参数] lastRenewAt: 上次成功续期时间（RFC3339，可空）；interval: 续期间隔。
// [返回] 到期时刻；从未续期或时间不可解析时返回零值，零值表示可立即续期。
// 最近修改时间：2026-12-13 18:10:00；改动原因：新增，到期点派生入口。
func renewDueAt(lastRenewAt string, interval time.Duration) time.Time {
	last, errParse := time.Parse(time.RFC3339, strings.TrimSpace(lastRenewAt))
	if errParse != nil {
		return time.Time{}
	}
	if interval <= 0 {
		interval = defaultRenewInterval
	}
	return last.Add(interval)
}
