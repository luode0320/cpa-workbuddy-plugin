package main

import (
	"sync"
)

// loginState 保存全部进行中的授权会话，按 state 索引。
var loginState sync.Map

// fixedCallbackPortOwners 记录固定端口当前属于哪个会话。
//
// 没有这份簿记，第二次登录会撞 EADDRINUSE、静默退到随机端口，
// 生成一个操作者浏览器永远访问不到的 redirect 地址。
var (
	fixedCallbackPortMu     sync.Mutex
	fixedCallbackPortOwners = map[int]string{}
)

// claimFixedCallbackPort 抢占固定端口，先驱逐仍占着它的上一次登录。
//
// [参数] port 固定端口，0 表示随机端口不参与抢占。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增固定回调端口簿记。
func claimFixedCallbackPort(port int) {
	if port <= 0 {
		return
	}
	fixedCallbackPortMu.Lock()
	prevState, ok := fixedCallbackPortOwners[port]
	delete(fixedCallbackPortOwners, port)
	fixedCallbackPortMu.Unlock()
	if !ok {
		return
	}
	value, found := loginState.Load(prevState)
	if !found {
		return
	}
	prev, _ := value.(*loginSession)
	if prev == nil {
		loginState.Delete(prevState)
		return
	}
	logWarn("superseded pending login holding the fixed callback port", map[string]any{
		"port":  port,
		"state": shortState(prevState),
	})
	prev.close()
	loginState.Delete(prevState)
}

// registerFixedCallbackPort 登记端口的新主人。
//
// [参数] port 端口；state 会话 state。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增固定回调端口簿记。
func registerFixedCallbackPort(port int, state string) {
	if port <= 0 || state == "" {
		return
	}
	fixedCallbackPortMu.Lock()
	fixedCallbackPortOwners[port] = state
	fixedCallbackPortMu.Unlock()
}

// releaseFixedCallbackPort 释放端口；state 守卫防止被替换的旧会话误删新主人。
//
// [参数] port 端口；state 会话 state。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增固定回调端口簿记。
func releaseFixedCallbackPort(port int, state string) {
	if port <= 0 || state == "" {
		return
	}
	fixedCallbackPortMu.Lock()
	if fixedCallbackPortOwners[port] == state {
		delete(fixedCallbackPortOwners, port)
	}
	fixedCallbackPortMu.Unlock()
}

// shortState 截断 state 用于日志，完整值不落日志。
//
// [参数] state 会话 state。
// [返回] string：截断后的展示值。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增固定回调端口簿记。
func shortState(state string) string {
	if len(state) <= 12 {
		return state
	}
	return state[:12] + "..."
}
