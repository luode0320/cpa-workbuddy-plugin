package main

import (
	"log"
	"math/rand/v2"
	"sync"
	"time"
)

// 定时自动签到与新手任务领取的调度原语，参照 workbuddy/checkin.go 的
// ensureScheduler / nextCheckinTime / schedulerLoop 模式，按 loomy 的业务日
// （usage.go:21 businessDay，北京时间 00:05 切日）与签到接口语义适配。

var (
	// schedulerStop 是调度循环的停止信号，非 nil 表示调度器已启动（幂等标记）。
	schedulerStop chan struct{}
	// schedulerStopMu 保护 schedulerStop，与 scheduler.go 的 schedulerRandMu 分开。
	schedulerStopMu sync.Mutex
	// schedulerRunFn 是单轮 tick 的执行体，测试注入桩以验证幂等与失败不入库。
	schedulerRunFn = runScheduledCheckin
)

// checkinHours 是自动签到的槽位小时（北京时间）。
//
// 每 4 小时一个槽位，与 workbuddy 对齐；Loomy 的 /points/first-login 自带
// alreadyProcessed（activities.go:141），重复调用不产生二次收益，所以多槽位
// 只是保证不会错过 00:05 切日后的首个窗口，而不是每次都给分。
var checkinHours = []int{0, 4, 8, 12, 16, 20}

// schedulerJitterMax 是槽位触发时刻的随机抖动上限（5 分钟），
// 与 workbuddy/checkin.go:77 一致，避免多插件整点同时唤醒。
const schedulerJitterMax = 5 * time.Minute

// schedulerJitterFn 是可替换的抖动源，单测注入确定值；生产用 [0, max) 均匀分布。
var schedulerJitterFn = func() time.Duration {
	return time.Duration(rand.N(int64(schedulerJitterMax)))
}

// ensureScheduler 启动后台定时签到循环（幂等）。
//
// 由宿主 register / reconfigure 调用（registration.go 挂点）。按 workbuddy 先例
// 不提供 stop：cliproxyPluginShutdown 故意空实现，避免在宿主 teardown 期触碰
// Go 同步原语导致 SIGSEGV（main.go:106 注释）。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 14:20:00；改动原因：新增 loomy 自动签到调度器。
func ensureScheduler() {
	schedulerStopMu.Lock()
	defer schedulerStopMu.Unlock()
	if schedulerStop != nil {
		return
	}
	schedulerStop = make(chan struct{})
	go schedulerLoop(schedulerStop)
}

// nextCheckinTime 计算下一个 4 小时槽位的绝对时刻（无副作用）。
//
// [参数] now 当前时间，以其 Location 计算槽位。
// [返回] time.Time 严格晚于 now 的下一个整点槽位。
// 最近修改时间：2026-12-21 14:20:00；改动原因：新增 loomy 槽位排期纯函数。
func nextCheckinTime(now time.Time) time.Time {
	var earliest time.Time
	for _, h := range checkinHours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		if !t.After(now) {
			t = t.Add(24 * time.Hour)
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// nextCheckinFireTime 在槽位时刻上叠加 [0, 5m) 抖动。
//
// [参数] now 当前时间。
// [返回] time.Time 实际唤醒时刻，严格晚于 now。
// 最近修改时间：2026-12-21 14:20:00；改动原因：新增 loomy 抖动唤醒时刻。
func nextCheckinFireTime(now time.Time) time.Time {
	next := nextCheckinTime(now)
	jitter := schedulerJitterFn()
	if jitter > 0 {
		next = next.Add(jitter)
	}
	if !next.After(now) {
		return now.Add(time.Second)
	}
	return next
}

// schedulerLoop 是定时循环，按 nextCheckinFireTime 唤醒并执行一轮 tick。
//
// [参数] stop 停止信号通道。
// [返回] 无。
// 最近修改时间：2026-12-21 14:20:00；改动原因：新增 loomy 调度循环。
func schedulerLoop(stop chan struct{}) {
	for {
		next := nextCheckinFireTime(time.Now())
		timer := time.NewTimer(time.Until(next))
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
			schedulerRunFn()
		}
	}
}

// runScheduledCheckin 是一轮定时 tick：先刷新账号池，再签到与领取新手任务。
//
// 新手任务「每账号只自动完成一次」由上游 tasks_done 判重保证
// （activities.go:324-327），失败不入 Done，不新增本地标记。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 14:20:00；改动原因：新增 loomy 定时 tick 执行体。
func runScheduledCheckin() {
	ensurePool()
	records := pool.snapshot()
	if len(records) == 0 {
		log.Printf("loomy scheduler: account pool empty, skip tick")
		return
	}
	checkins := checkinAll("", true)
	for _, r := range checkins {
		if r.Skipped || !r.OK {
			log.Printf("loomy scheduler: checkin auth=%s ok=%v already=%v skipped=%v err=%s", r.AuthID, r.OK, r.Already, r.Skipped, r.Error)
		}
	}
	claimed := claimTasks("")
	for _, item := range claimed.Items {
		if len(item.Claimed) > 0 || len(item.Failed) > 0 || item.Error != "" {
			log.Printf("loomy scheduler: tasks auth=%s claimed=%d failed=%d points=%d err=%s", item.AuthID, len(item.Claimed), len(item.Failed), item.Points, item.Error)
		}
	}
}
