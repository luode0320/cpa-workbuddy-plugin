package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// bridgeTTL 是一次书签授权会话的有效期，与宿主 OAuth 弹窗的等待窗口对齐。
const bridgeTTL = 15 * time.Minute

// bridgeSession 是一次由宿主或面板发起的书签授权会话。
type bridgeSession struct {
	startedAt time.Time
	result    bridgeAuthRecord
	lastError string
	consumed  bool
}

// bridgeAuthRecord 是换票落盘后供宿主领取的凭据记录。
type bridgeAuthRecord struct {
	authFile string
	auth     pluginapi.AuthData
	label    string
}

// bridgePollResult 是一次轮询的结果。
// ok=false 表示会话不存在；err!=nil 表示授权失败；auth!=nil 表示成功；三者皆空表示等待中。
type bridgePollResult struct {
	auth *pluginapi.AuthData
	err  error
	ok   bool
}

var (
	bridgeSessionsMu sync.Mutex
	bridgeSessions   = make(map[string]*bridgeSession)
)

// newBridgeSession 登记一个新会话并返回 state。
//
// [参数] 无。
// [返回] string 会话标识。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签授权会话状态机。
func newBridgeSession() string {
	state := randomHex(16)
	bridgeSessionsMu.Lock()
	pruneBridgeSessionsLocked()
	bridgeSessions[state] = &bridgeSession{startedAt: time.Now()}
	bridgeSessionsMu.Unlock()
	return state
}

// pruneBridgeSessionsLocked 清理过期会话，调用方须持有 bridgeSessionsMu。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增会话回收。
func pruneBridgeSessionsLocked() {
	for state, s := range bridgeSessions {
		if s == nil || time.Since(s.startedAt) > bridgeTTL {
			delete(bridgeSessions, state)
		}
	}
}

// validBridgeState 判断会话存在且未过期。
//
// [参数] state 会话标识。
// [返回] bool 是否有效。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增会话校验。
func validBridgeState(state string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	s, ok := bridgeSessions[state]
	if ok && time.Since(s.startedAt) > bridgeTTL {
		delete(bridgeSessions, state)
		return false
	}
	return ok && s != nil
}

// bridgeLastError 读取会话最近一次授权失败原因。
//
// [参数] state 会话标识。
// [返回] string 失败原因，无失败时为空。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增失败原因回传。
func bridgeLastError(state string) string {
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	s := bridgeSessions[strings.TrimSpace(state)]
	if s == nil {
		return ""
	}
	return s.lastError
}

// markBridgeSaved 登记一次成功的换票落盘结果。
//
// [参数] state 会话标识；rec 凭据记录。
// [返回] bool 会话有效且登记成功。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增成功信号。
func markBridgeSaved(state string, rec bridgeAuthRecord) bool {
	state = strings.TrimSpace(state)
	if state == "" || rec.authFile == "" {
		return false
	}
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	s := bridgeSessions[state]
	if s == nil || time.Since(s.startedAt) > bridgeTTL {
		delete(bridgeSessions, state)
		return false
	}
	s.result = rec
	s.lastError = ""
	return true
}

// markBridgeFailed 登记一次授权失败，供宿主弹窗展示原因。
//
// [参数] state 会话标识；reason 失败原因。
// [返回] bool 会话是否有效。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增失败原因登记。
func markBridgeFailed(state, reason string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	s := bridgeSessions[state]
	if s == nil || time.Since(s.startedAt) > bridgeTTL {
		delete(bridgeSessions, state)
		return false
	}
	s.lastError = strings.TrimSpace(reason)
	return true
}

// consumeBridgeSession 标记会话结果已被领取，防止重复兑换。
//
// [参数] state 会话标识。
// [返回] 无。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增结果一次性领取。
func consumeBridgeSession(state string) {
	bridgeSessionsMu.Lock()
	defer bridgeSessionsMu.Unlock()
	if s := bridgeSessions[strings.TrimSpace(state)]; s != nil {
		s.consumed = true
	}
}

// bridgePoll 读取一次会话结果。
//
// [参数] state 会话标识。
// [返回] bridgePollResult 轮询结果。
// 最近修改时间：2026-12-13 10:00:00；改动原因：新增书签授权轮询。
func bridgePoll(state string) bridgePollResult {
	state = strings.TrimSpace(state)
	bridgeSessionsMu.Lock()
	s, ok := bridgeSessions[state]
	if ok && time.Since(s.startedAt) > bridgeTTL {
		delete(bridgeSessions, state)
		ok = false
	}
	var result bridgePollResult
	if ok && s != nil {
		result.ok = true
		if s.result.authFile != "" && !s.consumed {
			record := s.result.auth
			result.auth = &record
		}
	}
	bridgeSessionsMu.Unlock()
	if !ok {
		return bridgePollResult{err: fmt.Errorf("登录会话不存在或已过期")}
	}
	return result
}
