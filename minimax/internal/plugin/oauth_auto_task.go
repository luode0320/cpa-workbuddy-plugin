package plugin

import (
	"context"
	"time"
)

// 本文件实现授权账号的后台保活：按固定周期自动续期令牌并签到，
// 避免 access_token 过期后账号持续显示 error。

const (
	// oauthAutoTaskInterval 是后台自动续期与签到的周期。
	oauthAutoTaskInterval = 8 * time.Hour
	// oauthAutoTaskTimeout 限定单次保活遍历的总时长。
	oauthAutoTaskTimeout = time.Minute
)

// startOAuthAutoTask 启动授权账号的后台保活定时任务。
// [参数] stop：退出通知通道；done：任务退出后关闭的通道。
// [返回] 无
func (m *Manager) startOAuthAutoTask(stop, done chan struct{}) {
	go func() {
		defer close(done)
		// 1. 单次保活统一捕获 panic，避免后台任务拖垮宿主进程。
		safeRun := func() {
			defer func() {
				if r := recover(); r != nil && m.bridge != nil {
					_ = m.bridge.Log("error", "oauth auto task panicked", nil)
				}
			}()
			m.runOAuthAutoTask()
		}
		// 2. 启动时立即保活一次，修复注册时可能已过期的令牌。
		safeRun()
		ticker := time.NewTicker(oauthAutoTaskInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				safeRun()
			}
		}
	}()
}

// closeOAuthAutoTask 停止保活定时任务并返回其 done 通道供调用方等待。
// [参数] 无
// [返回] done 通道；未运行时返回 nil。
func (m *Manager) closeOAuthAutoTask() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.autoStop == nil {
		return nil
	}
	done := m.autoDone
	close(m.autoStop)
	m.autoStop, m.autoDone = nil, nil
	return done
}

// runOAuthAutoTask 对所有授权账号执行一次保活：先按需续期，再签到领取。
// [参数] 无
// [返回] 无
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增实例守卫，避免热重载后旧实例继续保活。
func (m *Manager) runOAuthAutoTask() {
	// 1. 已被新实例取代时退出本轮：宿主热重载不调用 plugin_shutdown，
	//    旧实例的 goroutine 会一直跑到进程结束，多代实例会同时续期同一账号，
	//    互相作废 refresh_token。
	if retireIfSuperseded("oauth auto loop") {
		return
	}
	// 2. 取本次遍历的上下文并拉取账号列表。
	ctx, cancel := context.WithTimeout(m.workContext(), oauthAutoTaskTimeout)
	defer cancel()
	entries, err := m.minimaxAuthEntries(ctx)
	if err != nil {
		debugTrace("oauth auto task list failed err=%v", err)
		return
	}
	// 3. 逐个授权账号执行保活，失败只记日志不影响其余账号。
	for _, entry := range entries {
		record := readAuthRecord(entry.Path)
		if !isOAuthRecord(record) {
			continue
		}
		if _, err := m.keepAliveOAuthRecord(ctx, record); err != nil {
			debugTrace("oauth auto task keepalive failed id=%s err=%v", oauthRecordKey(record), err)
		}
	}
}

// keepAliveOAuthRecord 对单条授权凭据执行一次保活：先按需续期，再签到领取。
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 保活后的凭据与签到错误；续期失败时沿用原凭据。
// 最近修改时间：2026-12-11 19:30:00；改动原因：新增，供定时任务与回归测试复用单账号保活逻辑。
func (m *Manager) keepAliveOAuthRecord(ctx context.Context, record authRecord) (authRecord, error) {
	// 1. 令牌临近到期或到达续期周期时先续期。
	record = m.ensureOAuthToken(ctx, record)
	// 2. 签到领取当日积分。
	_, err := m.fetchSignin(ctx, record, true)
	return record, err
}
