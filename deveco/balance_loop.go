package main

import (
	"context"
	"sync"
	"time"
)

var (
	// balanceLoopMu 保护余额轮询器的运行态。
	balanceLoopMu sync.Mutex
	// balanceLoopCancel 是当前轮询循环的取消函数。
	balanceLoopCancel context.CancelFunc
	// balanceLoopGeneration 是轮询器世代号，用于让旧循环自然退出。
	balanceLoopGeneration uint64
)

// startBalanceLoop 启动余额轮询循环。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 21:30:00；改动原因：新增余额轮询器。
//
// 热重载会让旧实例的循环继续跑，世代号让旧循环在下一次唤醒时自行退出，
// 不依赖宿主一定会下发 quiesce。
func startBalanceLoop() {
	if !currentConfig().balanceGuardEnabled() {
		return
	}
	balanceLoopMu.Lock()
	defer balanceLoopMu.Unlock()
	if balanceLoopCancel != nil {
		balanceLoopCancel()
		balanceLoopCancel = nil
	}
	generation := balanceLoopGeneration + 1
	balanceLoopGeneration = generation
	ctx, cancel := context.WithCancel(context.Background())
	balanceLoopCancel = cancel
	go runBalanceLoop(ctx, generation)
}

// stopBalanceLoop 停止余额轮询循环。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 21:30:00；改动原因：新增余额轮询器。
func stopBalanceLoop() {
	balanceLoopMu.Lock()
	defer balanceLoopMu.Unlock()
	if balanceLoopCancel != nil {
		balanceLoopCancel()
		balanceLoopCancel = nil
	}
	balanceLoopGeneration++
}

// runBalanceLoop 按固定周期检查每个账号的余额。
//
// [参数] ctx 上下文；generation 本次循环的世代号。
// [返回] 无。
// 最近修改时间：2026-12-13 21:30:00；改动原因：新增余额轮询器。
func runBalanceLoop(ctx context.Context, generation uint64) {
	interval := time.Duration(currentConfig().balanceCheckIntervalSeconds()) * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		if !balanceLoopCurrent(generation) {
			return
		}
		if !currentConfig().balanceGuardEnabled() {
			continue
		}
		checkAllAccountBalances(ctx)
	}
}

// balanceLoopCurrent 判断本次循环是否仍是当前世代。
//
// [参数] generation 世代号。
// [返回] bool：是否为当前世代。
// 最近修改时间：2026-12-13 21:30:00；改动原因：新增余额轮询器。
func balanceLoopCurrent(generation uint64) bool {
	balanceLoopMu.Lock()
	defer balanceLoopMu.Unlock()
	return generation == balanceLoopGeneration
}
