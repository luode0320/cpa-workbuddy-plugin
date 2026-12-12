package main

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// loginTTL 是一次授权登录的存活上限；超时后监听端口必须被释放。
const loginTTL = 10 * time.Minute

// callbackPath 是华为门户回调路径。实测官方客户端就是 /callback，
// 而不是多数 OAuth 实现用的 /auth/callback。
const callbackPath = "/callback"

// sessionPollGrace 给轮询留出越过过期点的宽限，避免边界时刻误判。
const sessionPollGrace = 30 * time.Second

// loginSession 记录一次进行中的浏览器授权。
//
// DevEco 门户会把 tempToken POST 回 127.0.0.1 的回调地址，所以插件必须在
// 自身进程内起一个短生命周期监听器，从回调里取 tempToken 再换长期凭据。
type loginSession struct {
	state string
	// secret 是发起登录时生成的随机串，同时作为授权页的 code 参数与回调校验值。
	secret   string
	port     int
	bindHost string
	listener net.Listener
	server   *http.Server
	expires  time.Time

	mu       sync.Mutex
	auth     *storedAuth
	err      error
	done     bool
	consumed bool
}

// setResult 记录回调结果；后到的回调不会覆盖先到的那一次。
//
// [参数] sa 换到的凭据，失败为 nil；err 失败原因。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增 DevEco 授权会话状态机。
func (s *loginSession) setResult(sa *storedAuth, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.auth = sa
	s.err = err
	s.done = true
}

// result 读取当前会话结果；done 为 false 表示仍在等待回调。
//
// [参数] 无。
// [返回] *storedAuth 凭据；error 失败原因；bool 是否已有结果。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增 DevEco 授权会话状态机。
func (s *loginSession) result() (*storedAuth, error, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		return nil, nil, false
	}
	return s.auth, s.err, true
}

// markConsumed 标记凭据已交付给宿主，防止同一 state 被重复领取。
//
// [参数] 无。
// [返回] bool：本次是否为首次领取。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增 DevEco 授权会话状态机。
func (s *loginSession) markConsumed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.consumed {
		return false
	}
	s.consumed = true
	return true
}

// close 释放监听器与端口占用。
//
// 必须单独关闭原始 listener：http.Server.Close 只关闭它自己 serve 过的
// 监听器，在 Serve goroutine 尚未启动时被替换掉的会话会漏掉端口。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增 DevEco 授权会话状态机。
func (s *loginSession) close() {
	if s == nil {
		return
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	if s.server != nil {
		_ = s.server.Close()
		s.server = nil
	}
	releaseFixedCallbackPort(s.port, s.state)
}
