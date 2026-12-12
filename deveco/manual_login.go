package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// manualLoginTTL 是一次手动回调登录会话的存活上限。
const manualLoginTTL = 10 * time.Minute

// placeholderCallbackPort 发给华为授权页的回环端口占位值。
// 远程部署下没有进程监听它，仅用于让授权页生成 tempToken。
const placeholderCallbackPort = 10101

// manualSessions 保存进行中的手动回调登录会话。
var manualSessions sync.Map

// manualLoginSession 记录一次手动回调登录。
type manualLoginSession struct {
	state   string
	secret  string
	expires time.Time

	mu       sync.Mutex
	auth     *storedAuth
	err      error
	done     bool
	consumed bool
}

// startManualLogin 生成会话与授权页地址。
//
// [参数] 无。
// [返回] string 授权页地址；string state；error 失败原因。
// 最近修改时间：2026-12-13 08:10:00；改动原因：新增手动回调授权会话。
func startManualLogin() (string, string, error) {
	cfg := currentConfig()
	state := randomHex(16)
	secret := randomHex(16)
	s := &manualLoginSession{state: state, secret: secret, expires: time.Now().Add(manualLoginTTL)}
	manualSessions.Store(state, s)
	go expireManualSession(s)
	loginURL := fmt.Sprintf("%s/console/DevEcoIDE/apply?port=%d&appid=%s&code=%s",
		cfg.upstreamBase(), placeholderCallbackPort, cfg.appID(), urlQueryEscape(secret))
	return loginURL, state, nil
}

// expireManualSession 到期移除会话，避免已完成的 state 被重放。
//
// [参数] s 登录会话。
// [返回] 无。
// 最近修改时间：2026-12-13 08:10:00；改动原因：新增手动回调会话过期回收。
func expireManualSession(s *manualLoginSession) {
	timer := time.NewTimer(manualLoginTTL + sessionPollGrace)
	defer timer.Stop()
	<-timer.C
	manualSessions.Delete(s.state)
}

// loadManualSession 取出未过期的会话。
//
// [参数] state 会话标识。
// [返回] *manualLoginSession 会话；error 失败原因。
// 最近修改时间：2026-12-13 08:10:00；改动原因：新增手动回调会话读取。
func loadManualSession(state string) (*manualLoginSession, error) {
	state = strings.TrimSpace(state)
	value, ok := manualSessions.Load(state)
	if !ok {
		return nil, fmt.Errorf("授权会话不存在或已完成，请重新发起登录")
	}
	s, ok := value.(*manualLoginSession)
	if !ok || s == nil {
		return nil, fmt.Errorf("授权会话数据异常，请重新发起登录")
	}
	if time.Now().After(s.expires) {
		manualSessions.Delete(state)
		return nil, fmt.Errorf("授权会话已过期，请重新发起登录")
	}
	return s, nil
}
