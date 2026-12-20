package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// defaultRiskPauseSec 是风控熔断默认暂停秒数。
	defaultRiskPauseSec = 1800
	// riskWindow 是风控计数窗口。
	riskWindow = 10 * time.Minute
	// riskAccounts 是触发熔断所需的不同账号数。
	riskAccounts = 2
	// riskCodePrefix 是风控业务码前缀。
	riskCodePrefix = "TM."
)

// riskRejection 是一次被上游风控拒绝的记录。
type riskRejection struct {
	// Account 是被拒绝的账号标识。
	Account string
	// Detail 是拒绝详情。
	Detail string
	// At 是发生时间。
	At time.Time
}

var (
	// riskMu 保护风控计数。
	riskMu sync.Mutex
	// riskHits 记录各账号最近一次风控拒绝时间。
	riskHits = map[string]time.Time{}
	// riskPausedUntil 是熔断解除时间。
	riskPausedUntil time.Time
	// riskPauseReason 是熔断原因。
	riskPauseReason string
)

// isRiskRejection 判定上游响应是否属于风控拒绝。
//
// 403、TM. 前缀业务码与常见风控文案都算；会话失效（HTTP 200 + 1000xx）不算。
//
// [参数] status HTTP 状态码；code 业务码；body 响应正文。
// [返回] bool 是否属于风控拒绝。
// 最近修改时间：2026-12-21 01:20:00；改动原因：新增 Loomy 风控信号识别。
func isRiskRejection(status int, code, body string) bool {
	if status == http.StatusForbidden {
		return true
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(code)), riskCodePrefix) {
		return true
	}
	if strings.Contains(body, "TM.0000") || strings.Contains(body, "风控") || strings.Contains(body, "异常行为") {
		return true
	}
	return false
}

// noteRisk 记录一次风控拒绝，达到账号数阈值后触发熔断。
//
// [参数] account 账号标识；detail 拒绝详情。
// [返回] 无。
// 最近修改时间：2026-12-21 01:20:00；改动原因：新增 Loomy 风控熔断计数。
func noteRisk(account, detail string) {
	now := time.Now()
	riskMu.Lock()
	riskHits[account] = now
	n := 0
	for acc, t := range riskHits {
		if now.Sub(t) > riskWindow {
			delete(riskHits, acc)
			continue
		}
		n++
	}
	if n >= riskAccounts {
		riskPausedUntil = now.Add(time.Duration(defaultRiskPauseSec) * time.Second)
		riskPauseReason = fmt.Sprintf("%d 个账号在 %d 分钟内被风控拒绝", n, int(riskWindow.Minutes()))
	}
	riskMu.Unlock()
	logWarn("risk rejected", map[string]any{"account": account, "detail": truncate(detail, 200)})
}

// pauseRemaining 返回风控熔断剩余时间。
//
// [参数] 无。
// [返回] time.Duration 剩余时长；未熔断时为 0。
// 最近修改时间：2026-12-21 01:20:00；改动原因：新增 Loomy 熔断剩余时间。
func pauseRemaining() time.Duration {
	riskMu.Lock()
	defer riskMu.Unlock()
	if riskPausedUntil.IsZero() {
		return 0
	}
	left := time.Until(riskPausedUntil)
	if left <= 0 {
		riskPausedUntil = time.Time{}
		riskPauseReason = ""
		return 0
	}
	return left
}

// releaseRiskPause 解除风控熔断。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 01:20:00；改动原因：新增 Loomy 熔断解除。
func releaseRiskPause() {
	riskMu.Lock()
	riskPausedUntil = time.Time{}
	riskPauseReason = ""
	riskHits = map[string]time.Time{}
	riskMu.Unlock()
}

// riskStatus 返回熔断状态快照。
//
// [参数] 无。
// [返回] string 熔断原因；int64 剩余秒数。
// 最近修改时间：2026-12-21 01:20:00；改动原因：新增 Loomy 熔断状态快照。
func riskStatus() (string, int64) {
	riskMu.Lock()
	defer riskMu.Unlock()
	if riskPausedUntil.IsZero() {
		return "", 0
	}
	left := int64(time.Until(riskPausedUntil).Seconds())
	if left < 0 {
		left = 0
	}
	return riskPauseReason, left
}
