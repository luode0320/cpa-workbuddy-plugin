package main

// quota_refresh_loop.go 定时刷新账号额度并把结果落盘成快照。
//
// 存在的理由：额度端点要过账号闸门排队，面板打开时实时打上游既慢又可能挤占真实对话请求；
// 有了落盘快照，面板可以先读快照立即出数，后台再慢慢刷新。
//
// 跨代收敛：宿主热重载不调用 plugin_shutdown，旧实例的 goroutine 会一直跑到进程结束，
// 多代实例同时刷同一个账号会重复消耗上游额度，因此循环复用 instance_guard 的实例守卫。
//
// 最近修改时间：2026-12-13 20:50:00；改动原因：新增，额度后台刷新循环。

import (
	"context"
	"log"
	"sync"
	"time"
)

const (
	// quotaRefreshInterval 是额度后台刷新的周期。
	//
	// 取 20 分钟与快照陈旧阈值（30 分钟）配合：快照最多陈旧一个周期加一次刷新耗时，
	// 不会超过陈旧阈值太多，用户看到的额度始终接近实时。
	quotaRefreshInterval = 20 * time.Minute

	// quotaRefreshStartupJitter 是启动后的首轮延迟，避免容器重启时多插件同时打上游。
	quotaRefreshStartupJitter = 20 * time.Second
)

// activeQuotaRefresh 记录当前运行的额度刷新循环。
var activeQuotaRefresh struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// startQuotaRefreshLoop 启动额度刷新定时器。
//
// 重复调用会重建循环：配置热更新时按新周期重启，避免旧周期残留。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:50:00；改动原因：新增，额度刷新定时驱动。
func startQuotaRefreshLoop() {
	stopQuotaRefreshLoop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	activeQuotaRefresh.mu.Lock()
	activeQuotaRefresh.cancel = cancel
	activeQuotaRefresh.done = done
	activeQuotaRefresh.mu.Unlock()
	go quotaRefreshLoop(ctx, done)
}

// stopQuotaRefreshLoop 停止额度刷新定时器并等待协程退出。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:50:00；改动原因：新增，配合配置热更新与实例退役。
func stopQuotaRefreshLoop() {
	activeQuotaRefresh.mu.Lock()
	cancel := activeQuotaRefresh.cancel
	done := activeQuotaRefresh.done
	activeQuotaRefresh.cancel = nil
	activeQuotaRefresh.done = nil
	activeQuotaRefresh.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		<-done
	}
}

// quotaRefreshLoop 定时驱动额度刷新。
// [参数] ctx: 取消上下文。
// [参数] done: 退出确认通道。
// [返回] 无。
// 最近修改时间：2026-12-13 20:50:00；改动原因：新增，后台刷新循环体。
func quotaRefreshLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	waitHostReady(ctx)

	// 1. 启动错峰：容器重启时多个插件会同时进来，错开首轮刷新避免上游请求峰值。
	if !waitStartupJitter(ctx) {
		return
	}

	ticker := time.NewTicker(quotaRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 2. 跨代守卫：已被更新实例取代时立即退出，避免两代实例重复刷上游。
			if retireIfSuperseded("quota refresh") {
				return
			}
			if msg := refreshQuotaSnapshots(quotaLookupTimeout); msg != "" {
				log.Printf("[doubao] quota refresh: %s", msg)
			}
		}
	}
}
