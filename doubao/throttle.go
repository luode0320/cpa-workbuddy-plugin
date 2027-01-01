package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 本文件实现命令行进程并发闸与全局有界等待队列。

const (
	// cliDefaultAccountKey 是缺少账号数据目录时的默认并发分组键。
	cliDefaultAccountKey = "__default__"
	// cliQueueBusyRetryAfterSeconds 是队列已满时给出的建议重试间隔（秒）。
	cliQueueBusyRetryAfterSeconds = 1
	// cliQueueBusyMessage 是队列已满时的统一错误说明。
	cliQueueBusyMessage = "命令行执行队列已满，请稍后重试"
	// cliQueueWaitCanceledFormat 是排队等待被取消或超时的统一错误格式。
	cliQueueWaitCanceledFormat = "命令行执行排队取消或超时：%w"
)

// cliConcurrencyGate 是命令行进程并发闸与全局有界等待队列。
type cliConcurrencyGate struct {
	// mu 保护账号槽位表与等待计数。
	mu sync.Mutex
	// accounts 按账号保存运行数与等待队列。
	accounts map[string]*cliAccountSlots
	// waiting 是全局排队中的请求数。
	waiting int
}

// cliAccountSlots 是单个账号的运行名额与等待队列。
type cliAccountSlots struct {
	// running 是该账号当前运行中的进程数。
	running int
	// waiters 是按到达顺序排列的等待请求。
	waiters []*cliQueueWaiter
}

// cliQueueWaiter 是单个排队请求的唤醒通道与授予状态。
type cliQueueWaiter struct {
	// ch 在名额转交给该请求时关闭。
	ch chan struct{}
	// granted 标记名额是否已转交给该请求。
	granted bool
}

// cliProcessGate 是插件进程内的命令行并发闸单例。
var cliProcessGate = newCLIConcurrencyGate()

// newCLIConcurrencyGate 创建并发闸实例。
// [参数] 无。
// [返回] 初始化后的并发闸。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，统一命令行并发闸与有界队列。
func newCLIConcurrencyGate() *cliConcurrencyGate {
	return &cliConcurrencyGate{accounts: make(map[string]*cliAccountSlots)}
}

// acquire 申请一个账号的运行名额；名额已满时进入全局有界等待队列。
// [参数] ctx: 请求上下文；accountKey: 账号并发分组键；maxProcesses: 单账号并发上限；maxQueue: 全局等待队列上限。
// [返回] 释放函数与错误；队列已满时返回 429 契约错误。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，单账号并发上限与全局队列上限判定。
func (g *cliConcurrencyGate) acquire(ctx context.Context, accountKey string, maxProcesses, maxQueue int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxProcesses <= 0 {
		maxProcesses = defaultMaxProcesses
	}
	if maxQueue < 0 {
		maxQueue = 0
	}
	accountKey = strings.TrimSpace(accountKey)
	if accountKey == "" {
		accountKey = cliDefaultAccountKey
	}

	g.mu.Lock()
	slots := g.accounts[accountKey]
	if slots == nil {
		slots = &cliAccountSlots{}
		g.accounts[accountKey] = slots
	}
	if slots.running < maxProcesses {
		slots.running++
		g.mu.Unlock()
		return g.releaser(accountKey, slots), nil
	}
	if g.waiting >= maxQueue {
		g.mu.Unlock()
		return nil, newCLIQueueBusyError()
	}
	waiter := &cliQueueWaiter{ch: make(chan struct{})}
	slots.waiters = append(slots.waiters, waiter)
	g.waiting++
	g.mu.Unlock()

	select {
	case <-waiter.ch:
		if ctx.Err() != nil {
			g.release(accountKey, slots)
			return nil, fmt.Errorf(cliQueueWaitCanceledFormat, ctx.Err())
		}
		return g.releaser(accountKey, slots), nil
	case <-ctx.Done():
		g.mu.Lock()
		if waiter.granted {
			// 唤醒与取消同时发生时名额已转交给本请求，归还给下一个等待者。
			g.releaseLocked(accountKey, slots)
			g.mu.Unlock()
			return nil, fmt.Errorf(cliQueueWaitCanceledFormat, ctx.Err())
		}
		if removeCLIWaiter(slots, waiter) {
			g.waiting--
		}
		g.mu.Unlock()
		return nil, fmt.Errorf(cliQueueWaitCanceledFormat, ctx.Err())
	}
}

// releaser 构造一次性释放函数。
// [参数] accountKey: 账号并发分组键；slots: 账号槽位状态。
// [返回] 幂等释放函数。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，保证成功、失败、取消三条路径释放不重复。
func (g *cliConcurrencyGate) releaser(accountKey string, slots *cliAccountSlots) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			g.release(accountKey, slots)
		})
	}
}

// release 归还一个账号运行名额。
// [参数] accountKey: 账号并发分组键；slots: 账号槽位状态。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，统一释放入口。
func (g *cliConcurrencyGate) release(accountKey string, slots *cliAccountSlots) {
	g.mu.Lock()
	g.releaseLocked(accountKey, slots)
	g.mu.Unlock()
}

// releaseLocked 在持锁状态归还名额，优先把名额转交给等待队列中的下一个请求。
// [参数] accountKey: 账号并发分组键；slots: 账号槽位状态。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，名额转交与空状态清理。
func (g *cliConcurrencyGate) releaseLocked(accountKey string, slots *cliAccountSlots) {
	if len(slots.waiters) > 0 {
		waiter := slots.waiters[0]
		slots.waiters = slots.waiters[1:]
		waiter.granted = true
		g.waiting--
		close(waiter.ch)
		return
	}
	if slots.running > 0 {
		slots.running--
	}
	if slots.running == 0 && len(slots.waiters) == 0 && g.accounts[accountKey] == slots {
		delete(g.accounts, accountKey)
	}
}

// removeCLIWaiter 从账号等待队列中移除指定请求。
// [参数] slots: 账号槽位状态；target: 待移除的等待请求。
// [返回] 移除成功返回 true。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，取消等待时释放队列位置。
func removeCLIWaiter(slots *cliAccountSlots, target *cliQueueWaiter) bool {
	for i, waiter := range slots.waiters {
		if waiter == target {
			slots.waiters = append(slots.waiters[:i], slots.waiters[i+1:]...)
			return true
		}
	}
	return false
}

// newCLIQueueBusyError 构造队列已满的宿主契约错误。
// [参数] 无。
// [返回] 带 429 状态码与重试建议的契约错误。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，队列超限立即返回可重试的 429 错误。
func newCLIQueueBusyError() error {
	abiErr := pluginabi.NewError(pluginabi.ErrorCodeTransientRateLimit, cliQueueBusyMessage, http.StatusTooManyRequests)
	abiErr.Retryable = true
	abiErr.RetryAfterSeconds = cliQueueBusyRetryAfterSeconds
	return abiErr
}
