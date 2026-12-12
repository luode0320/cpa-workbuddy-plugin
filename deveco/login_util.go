package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
)

// randomHex 返回 n 字节随机数的十六进制串。
//
// [参数] n 字节数。
// [返回] string：十六进制串；随机源失败时退化为时间戳。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增登录随机串生成。
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// closeAllLoginSessions 关闭全部进行中的授权会话。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：插件退出时释放全部回调端口。
func closeAllLoginSessions() {
	loginState.Range(func(_, value any) bool {
		if ls, ok := value.(*loginSession); ok {
			ls.close()
		}
		return true
	})
}

// expireLoginSession 在存活期结束后拆除监听器，避免被放弃的登录长期占端口。
//
// [参数] ls 授权会话。
// [返回] 无。
// 最近修改时间：2026-12-13 04:20:00；改动原因：新增授权会话过期回收。
func expireLoginSession(ls *loginSession) {
	timer := time.NewTimer(loginTTL + sessionPollGrace)
	defer timer.Stop()
	<-timer.C
	ls.close()
	loginState.Delete(ls.state)
}

// sessionSeq 给同一秒内的并发登录一个单调序号，便于日志区分。
var sessionSeq atomic.Uint64
