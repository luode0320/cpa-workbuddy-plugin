package plugin

import (
	"context"
	"errors"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现授权账号的后台保活与每日签到：
//   - 令牌按需续期，保证 access_token 不过期；
//   - 每日签到在**上游日历日（UTC+8）零点之后**执行，保证跨过 0 点就能领到当天积分。
//
// 2026-12-14 修复的缺陷：原实现只有一条 8 小时的固定 ticker，
// 签到时刻完全取决于插件启动时间。生产观察到的现象是
// 「大量账号已经过了凌晨 0 点，依旧没有签到」——因为上一次签到可能发生在
// 凌晨 0 点之前，而下一次要等 8 小时后才触发；账号越早被遍历到，
// 越可能在 0 点后长时间拿不到当天的积分。
//
// 三个配套改动（缺一不可）：
//   1. 签到与保活彻底拆分：保活只续令牌，不再顺手领取签到积分。
//      两者并存时保活会在任意时刻打一批签到请求，与每日签到叠加制造上游限流。
//   2. 签到走共享限速器并串行执行：全池并发领取会触发上游限流
//      （生产实测 23/50 个 429），串行后只剩 4 个。
//   3. 失败账号按延迟重试：签到失败多为上游限流，退避后重试更可能成功。

const (
	// oauthAutoTaskInterval 是令牌保活的兜底周期。
	//
	// 保活与签到是两条独立节奏：保活看的是令牌有效期（小时级），
	// 签到看的是日历天（天级）。把两者绑在一起就会让签到时刻漂移。
	oauthAutoTaskInterval = 8 * time.Hour

	// oauthAutoTaskTimeout 是单轮保活遍历的总时长上限。
	oauthAutoTaskTimeout = 5 * time.Minute

	// oauthSigninDailyTimeout 是单轮每日签到遍历的总时长上限。
	//
	// 签到按账号串行并带最小间隔（生产实测 50 个账号、间隔 3~5 秒需要
	// 150~250 秒），超时上限必须覆盖这个量级，否则账号越靠后越签不到。
	oauthSigninDailyTimeout = 30 * time.Minute

	// oauthSigninRetryDelay 是每日签到失败后的延迟重试间隔。
	//
	// 签到失败多数是上游限流，退避一段时间再试比立刻重试更可能成功。
	// 重试不阻塞主循环：主循环用定时器安排下一次唤醒，保活 ticker 不会被拖住。
	oauthSigninRetryDelay = 30 * time.Minute

	// oauthSigninCatchupMaxAccounts 限定启动补签一次最多处理多少个账号。
	//
	// 取 0 表示不限制：补签必须覆盖全池，否则排在后面的账号会整个白天
	// 拿不到积分——这正是「大量账号过了凌晨 0 点依旧没有签到」的直接成因
	// （生产池 50 个账号，限量 20 时第 21~50 个账号永远排不上）。
	//
	// 覆盖全池的代价是 50 个账号 × 3 秒 ≈ 150 秒，已被
	// oauthSigninDailyTimeout（30 分钟）覆盖；限流由共享限速器的退避处理。
	oauthSigninCatchupMaxAccounts = 0
)

// oauthSigninLocation 是每日签到对齐用的时区。
//
// 取 UTC+8：上游签到接口固定带 timezone_offset=28800（见 checkin.go 的
// signinURL），即上游按 UTC+8 判定「今天」。必须与上游同口径对齐日切，
// 否则在 UTC 容器上按本地零点触发会打在错误的日历日。
var oauthSigninLocation = time.FixedZone("UTC+8", 8*3600)

// signinFailure 记录一轮签到里失败的账号与失败原因分类。
type signinFailure struct {
	// Index 是宿主账号索引。
	Index string
	// Kind 是失败原因分类，决定这个账号是否值得延迟重试。
	Kind signinErrorKind
}

// startOAuthAutoTask 启动授权账号的后台保活与每日签到任务。
// [参数] stop：退出通知通道；done：任务退出后关闭的通道。
// [返回] 无
// 最近修改时间：2026-12-14 04:50:00；改动原因：拆分为保活 ticker 与每日零点对齐签到，
// 修复「过了凌晨 0 点仍未签到」。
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
		// 3. 启动补签：插件在一天中途启动时，今天的零点已经过去，
		//    只等下一个零点会让账号整个白天都没有积分。
		//    补签与每日任务共用同一套串行限速，不会形成并发突发。
		//
		//    补签必须响应停止信号：热重载与宿主关闭都在等本协程退出，
		//    补签一轮最长 150 秒，不响应停止会让重配置阻塞到整轮跑完。
		var retryTargets []signinFailure
		if shouldCatchUpSignin(time.Now()) {
			retryTargets = m.runCatchUpSigninTask(stop)
		}
		// 4. 每日签到独立调度：先算「下一个零点后的触发时刻」，再逐日循环。
		next := nextDailySigninTime(time.Now())
		// 5. 失败账号的延迟重试：定时器安排下一次唤醒，不阻塞主循环，
		//    保活 ticker 不会被一次 30 分钟退避拖住。
		var retryAt time.Time
		var retryTimer *time.Timer
		var retryC <-chan time.Time
		defer func() {
			if retryTimer != nil {
				retryTimer.Stop()
			}
		}()
		scheduleRetry := func(failed []signinFailure) {
			if retryTimer != nil {
				retryTimer.Stop()
				retryTimer = nil
			}
			retryC = nil
			if len(failed) == 0 {
				return
			}
			retryAt = time.Now().Add(oauthSigninRetryDelay)
			retryTimer = time.NewTimer(time.Until(retryAt))
			retryC = retryTimer.C
		}
		scheduleRetry(retryTargets)
		for {
			// 6. 唤醒时刻取「每日签到时刻」与「重试时刻」的较早者。
			wakeAt := next
			if retryC != nil && retryAt.Before(wakeAt) {
				wakeAt = retryAt
			}
			wait := time.Until(wakeAt)
			if wait < 0 {
				wait = 0
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
				safeRun()
			case <-retryC:
				retryC = nil
				if retryTimer != nil {
					retryTimer.Stop()
					retryTimer = nil
				}
				retryTargets = m.signinRound(0, "signin retry", stop, retryTargets)
				scheduleRetry(retryTargets)
			case <-time.After(wait):
				// 7. 到点了：先判断这一拍是重试还是每日签到。
				if retryC != nil && !retryAt.After(time.Now()) {
					retryC = nil
					if retryTimer != nil {
						retryTimer.Stop()
						retryTimer = nil
					}
					retryTargets = m.signinRound(0, "signin retry", stop, retryTargets)
					scheduleRetry(retryTargets)
					continue
				}
				retryTargets = m.signinRound(0, "daily signin", stop, nil)
				scheduleRetry(retryTargets)
				next = nextDailySigninTime(time.Now())
			}
		}
	}()
}

// signinStopRequested 判断退出信号是否已经发出。
//
// stop 为 nil 表示没有退出信号通道（例如测试直接调用任务函数）。
//
// [参数] stop：退出通知通道，可为 nil。
// [返回] true 表示应当结束当前这轮签到遍历。
// 最近修改时间：2026-12-14 03:50:00；改动原因：新增，签到遍历要响应热重载与关闭。
func signinStopRequested(stop chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// nextDailySigninTime 计算下一个每日签到的触发时刻。
//
// 触发点定在**上游日历日零点之后 5 分钟**：午夜整点太贴近上游的日切时刻，
// 留出几分钟余量，避免请求打在切换边界上。
//
// 时区必须用 UTC+8 而不是本机时区：上游签到接口固定带 timezone_offset=28800，
// 按上游口径判定「今天」。若在 UTC 容器上按本机零点触发，会打在错误的日历日，
// 上游回「今日不可领取」，账号当天依然拿不到积分——正是本缺陷要修的现象。
//
// [参数] now：当前时间。
// [返回] 下一次触发时刻（UTC+8 时区）。
// 最近修改时间：2026-12-14 05:40:00；改动原因：按上游 UTC+8 日切对齐，
// 不用本机时区，避免在 UTC 容器上触发到错误的日历日。
func nextDailySigninTime(now time.Time) time.Time {
	// 1. 把当前时间换算到上游日历时区，再取当天零点。
	local := now.In(oauthSigninLocation)
	offset := 5 * time.Minute
	candidate := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, oauthSigninLocation).Add(offset)
	// 2. 当日触发点还没到就等它；已经过了就等明天。
	if candidate.After(now) {
		return candidate
	}
	return candidate.AddDate(0, 0, 1)
}

// shouldCatchUpSignin 判断当前时刻是否需要做一轮启动补签。
//
// 场景：插件在一天中途启动（热重载、宿主重启），而今天的零点已经过去。
// 此时如果只等下一个零点，账号从现在到明天都没有积分——这正是生产上
// 「大量账号过了凌晨 0 点依旧没有签到」的现象之一。
//
// 判定：当天零点之后（上游时区）就需要补签。
//
// [参数] now：当前时间。
// [返回] true 表示需要补签。
// 最近修改时间：2026-12-14 05:40:00；改动原因：新增，启动补签判定。
func shouldCatchUpSignin(now time.Time) bool {
	local := now.In(oauthSigninLocation)
	// 判定点与 nextDailySigninTime 同源：今天的 00:05 触发点已经过去才需要补签。
	// 若还没到 00:05（例如 00:02），每日 ticker 稍后会正常触发，不必补签。
	trigger := time.Date(local.Year(), local.Month(), local.Day(), 0, 5, 0, 0, oauthSigninLocation)
	return !now.Before(trigger)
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

// runOAuthAutoTask 对所有授权账号执行一次保活：按需续期令牌。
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

// runDailySigninTask 对全部授权账号执行一轮每日签到领取。
//
// 与保活任务分开的原因：签到是「一天一次」的日历动作，
// 保活是「令牌快过期就续」的小时级动作。绑在一起会让签到时刻漂移，
// 出现「过了凌晨 0 点仍未签到」的现象。
//
// 三个关键行为：
//  1. 串行且带最小间隔：全池并发领取会触发上游限流（生产实测 23/50 个 429）。
//  2. 领取成功后立即刷新额度快照并立即判档：签到积分当天入账，
//     不必等 1 小时的面板快照，否则账号会在 disabled 状态里多待一小时。
//  3. 返回失败账号，供主循环安排延迟重试。
//
// [参数] stop：退出通知通道，收到关闭信号时提前结束本轮。
// [返回] 本轮失败且值得重试的账号列表。
// 最近修改时间：2026-12-14 04:50:00；改动原因：新增，每日零点对齐的签到任务。
func (m *Manager) runDailySigninTask(stop chan struct{}) []signinFailure {
	return m.signinRound(0, "daily signin", stop, nil)
}

// runCatchUpSigninTask 在插件启动后补签当天未领取的账号。
//
// 场景：插件在一天中途启动（热重载、宿主重启），今天的零点已经过去。
// 此时只等下一个零点，账号会整个白天没有积分——这正是生产上
// 「大量账号过了凌晨 0 点依旧没有签到」的现象之一。
//
// 补签覆盖全池（oauthSigninCatchupMaxAccounts = 0）：
// 只处理前 20 个账号时，剩下的账号当天永远排不上，问题没有被修掉。
// 全池一轮约 150 秒，在 oauthSigninDailyTimeout 覆盖范围内。
//
// [参数] stop：退出通知通道，收到关闭信号时提前结束本轮。
// [返回] 本轮失败且值得重试的账号列表。
// 最近修改时间：2026-12-14 05:45:00；改动原因：新增，启动补签。
func (m *Manager) runCatchUpSigninTask(stop chan struct{}) []signinFailure {
	return m.signinRound(oauthSigninCatchupMaxAccounts, "catchup signin", stop, nil)
}

// signinRound 执行一轮签到领取。
//
// [参数] limit：最多处理多少个账号，0 表示不限制；tag：日志标签；
// stop：退出通知通道；only：只处理这些账号，为空表示处理全部。
// [返回] 本轮失败且值得重试的账号列表。
// 最近修改时间：2026-12-14 04:10:00；改动原因：新增，支持按失败集合重试。
func (m *Manager) signinRound(limit int, tag string, stop chan struct{}, only []signinFailure) []signinFailure {
	// 1. 已被新实例取代时退出本轮：热重载后旧实例会一直跑到进程结束，
	//    多代实例同时领取会让上游限流，且会互相作废 refresh_token。
	if retireIfSuperseded(tag) {
		return nil
	}
	ctx, cancel := context.WithTimeout(m.workContext(), oauthSigninDailyTimeout)
	defer cancel()
	entries, err := m.minimaxAuthEntries(ctx)
	if err != nil {
		debugTrace("%s list failed err=%v", tag, err)
		return nil
	}
	// 2. 只重试指定账号时，先把要处理的账号索引收成集合。
	targets := map[string]struct{}{}
	for _, item := range only {
		targets[item.Index] = struct{}{}
	}
	claimed, failed := 0, 0
	var failures []signinFailure
	for _, entry := range entries {
		// 3. 任务被取消时停止遍历，不继续打上游。
		if ctx.Err() != nil {
			debugTrace("%s canceled err=%v", tag, ctx.Err())
			break
		}
		// 4. 收到退出信号时停止遍历：热重载与宿主关闭都在等本协程退出。
		if signinStopRequested(stop) {
			debugTrace("%s stopped by shutdown signal", tag)
			break
		}
		// 5. 限量模式：超过上限就停，剩下的留给下一轮。
		if limit > 0 && claimed+failed >= limit {
			debugTrace("%s reached limit=%d", tag, limit)
			break
		}
		// 6. 重试模式只处理上轮失败的账号。
		if len(targets) > 0 {
			if _, ok := targets[entry.AuthIndex]; !ok {
				continue
			}
		}
		record := readAuthRecord(entry.Path)
		if !isOAuthRecord(record) {
			continue
		}
		// 7. 领取当日积分。限流由 fetchSignin 内部退避重试。
		signin, signinErr := m.fetchSignin(ctx, record, true)
		if signinErr != nil {
			failed++
			if kind, ok := signinRetryableKind(signinErr); ok {
				failures = append(failures, signinFailure{Index: entry.AuthIndex, Kind: kind})
			}
			debugTrace("%s failed id=%s err=%v", tag, oauthRecordKey(record), signinErr)
			continue
		}
		// 8. 领取成功或今日已领都视为完成；只有真正领到才计数。
		if signin.ClaimedToday {
			claimed++
		}
		// 9. 领取后立刻刷新额度快照并判档，不等下一次小时级快照。
		m.refreshCreditAfterSignin(ctx, entry)
	}
	debugTrace("%s finished claimed=%d failed=%d total=%d", tag, claimed, failed, len(entries))
	return failures
}

// signinRetryableKind 判断签到失败是否值得延迟重试。
//
// 只重试「上游限流」与「上游异常」两类：
//   - 限流是突发性的，退避后大概率能过；
//   - 上游异常同理。
//
// 不重试的情况：凭据被拒（401/403，重试无意义，账号要重新授权）、
// 响应格式错误（重试仍是同样的错误）、网络不可达（换一轮也未必通，
// 但它落在「未知」类里，不重试会让网络抖动直接丢掉当天签到，
// 因此归入可重试）。
//
// [参数] err：签到错误。
// [返回] 失败分类与是否值得重试。
// 最近修改时间：2026-12-14 04:15:00；改动原因：新增，区分可重试与不可重试失败。
func signinRetryableKind(err error) (signinErrorKind, bool) {
	var signinErr *signinError
	if !errors.As(err, &signinErr) {
		// 非分类错误（例如连接失败）按可重试处理：网络抖动不应直接丢掉当天签到。
		return signinErrorUnknown, true
	}
	switch signinErr.Kind {
	case signinErrorRateLimited, signinErrorUpstream:
		return signinErr.Kind, true
	case signinErrorRejected:
		// 凭据被拒必须人工重新授权，重试只会继续打扰上游。
		return signinErr.Kind, false
	default:
		return signinErr.Kind, false
	}
}

// refreshCreditAfterSignin 在签到之后立刻刷新额度快照并重新判档。
//
// 为什么必须立即刷新：签到积分当天入账（生产实测 9.44 -> 409.44），
// 但积分快照每小时才刷新一次。不立即刷新的话，被禁用的账号即使积分已经补回，
// 也要等最多一小时才会被恢复判据看到。
//
// [参数] ctx：调用上下文；entry：宿主账号条目。
// [返回] 无。
// 最近修改时间：2026-12-14 04:50:00；改动原因：新增，签到后立即刷新快照并判档。
func (m *Manager) refreshCreditAfterSignin(ctx context.Context, entry pluginapi.HostAuthFileEntry) {
	// 1. 拉取最新额度并写入内存快照（refreshQuota 内部会写 panelCache）。
	if err := m.refreshQuota(ctx, entry); err != nil {
		debugTrace("post signin refresh failed index=%s err=%v", entry.AuthIndex, err)
		return
	}
	// 2. 清掉本账号的探活缓存：额度已经变了，上一轮的探活结论不能复用。
	forgetCreditProbe(creditProbeKey(entry))
	// 3. 立即判档：积分补回后账号应在这一轮就恢复，不必等下一次扫描。
	m.gradeCreditForAuth(ctx, entry)
}

// keepAliveOAuthRecord 对单条授权凭据执行一次保活：按需续期令牌。
//
// 2026-12-14 变更：这里不再领取签到积分。
//
// 领取动作已移到每日零点对齐的 runDailySigninTask。两者并存时，
// 保活任务会在任意时刻（取决于插件启动时间）打一批签到请求，
// 与每日签到叠加制造上游限流——生产实测全池并发领取会触发 23/50 个 429。
// 签到是日历动作，保活是令牌动作，拆开之后各自稳定。
//
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 保活后的凭据与错误；续期失败时沿用原凭据。
// 最近修改时间：2026-12-14 04:50:00；改动原因：保活只做令牌续期，签到领取移交每日零点任务。
func (m *Manager) keepAliveOAuthRecord(ctx context.Context, record authRecord) (authRecord, error) {
	// 1. 令牌临近到期或到达续期周期时先续期。
	refreshed := m.ensureOAuthToken(ctx, record)
	// 2. 续期失败时 ensureOAuthToken 会沿用原凭据；这里不额外判定，
	//    真实状态由后续请求暴露。
	return refreshed, nil
}
