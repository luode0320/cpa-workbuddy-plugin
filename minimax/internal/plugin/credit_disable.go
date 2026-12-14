// credit_disable.go 实现授权账号的积分分级与自动禁用/恢复。
//
// 判据与 workbuddy-provider 同源（见 workbuddy/credit_disable.go）：
//   - 积分低于硬禁用线时写盘停用账号，宿主路由随之把它排除；
//   - 积分回升到硬禁用线以上且探活成功时解除停用。
//
// 为什么恢复必须探活：积分只证明「账户里还有额度」，不证明「这个账号还能用」。
// 令牌已失效的账号积分可能仍然是满的，直接放回路由只会让下一个请求再失败一次。
//
// 归属隔离：本机制只在 auth JSON 里写自己的三个顶层键，
// 恢复时只解自己禁用的账号，用户手动停用与其他机制的停用一律不接管。
//
// 写盘方式：直写物理凭据文件，不走 host.auth.save。
// 后者会把账号状态硬编码回 active（v8 internal/pluginhost/auth_callbacks.go
// 的 buildAuthFromFileData 写死 StatusActive），等于把刚写下的停用又抹掉。
//
// 最近修改时间：2026-12-13 04:00:00；改动原因：修正恢复档位、探活链路、快照陈旧校验与归属标记保留。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	// creditDisableKey 系列是本机制拥有的三个顶层键：标记表示归属，
	// below 记录禁用时的阈值便于人工判断为什么被禁，at 供诊断。
	creditDisableKey      = "low_credit_disable"
	creditDisableBelowKey = "low_credit_disable_below"
	creditDisableAtKey    = "low_credit_disable_at"

	// creditDisableBelow 是硬禁用线的兜底默认值。
	//
	// 生效值以配置为准（config.Config.LowCreditDisableBelow，YAML 键
	// low-credit-disable-below），这里只在没有 Manager 配置可读时兜底。
	//
	// 默认值取 20 而不是用户提的 100：2026-12-13 生产取证显示 49 个账号里
	// 32 个余额已归零、只剩 16 个可用，池容量极小。硬禁用线抬到 100 会直接
	// 移除全部可用账号，造成无可用账号与 503。用户提出的「低于 100 提前禁用」
	// 因此落在保活线（降权让位）而不是硬禁用线。
	creditDisableBelow = 20.0

	// creditPreserveBelow 是保活线（降权线）的兜底默认值。
	//
	// 积分介于硬禁用线与保活线之间的账号仍可路由，不写盘、不移出路由，
	// 但调度时整体让位：正常档候选存在时保活档不参与本次挑选。
	//
	// 取值 100 对应用户提出的「积分低于 100 提前禁用」的意图：实现为「提前
	// 降权、提前让位」，而不是「提前踢出池」——后者在当前池容量下代价过高。
	creditPreserveBelow = 100.0

	// creditReenableBelow 是恢复滞回线的兜底默认值。
	//
	// 滞回的作用：快照最长可陈旧 2 小时。硬禁用线与恢复线相等时，一个刚被
	// 停用、快照仍显示略高的账号会在下一轮立刻「恢复」，随后又被 402 打回
	// 禁用，形成 禁用→恢复→再 402→再禁用 的振荡。
	//
	// 恢复线取 100 是可达的：生产实测签到每日可补 400~1000 积分，领取后
	// 会员余额由 0 变 1000（签到积分与会员余额同池）。
	creditReenableBelow = 100.0

	// creditDisableInterval 是积分分级扫描周期。
	// 判据读的是每小时刷新的额度快照，扫描周期短于快照周期以尽快响应积分变化。
	creditDisableInterval = 10 * time.Minute

	// creditDisableTaskTimeout 限定单次扫描遍历的总时长。
	creditDisableTaskTimeout = 2 * time.Minute

	// creditDisableProbeTimeout 限定单账号探活请求的等待上限。
	creditDisableProbeTimeout = 20 * time.Second

	// creditSnapshotMaxAge 是积分快照的最大可用时长。
	// 面板快照每小时刷新一次；超过两轮仍没刷新说明数据已陈旧，按未知处理。
	creditSnapshotMaxAge = 2 * time.Hour
)

var (
	// creditDisableMu 保护 creditDisableProbe 这张「本轮探活结论」表。
	// 键为账号标识，值表示该账号在本轮扫描里探活是否成功。
	creditDisableMu sync.Mutex

	// creditDisableProbe 缓存本轮探活结果，避免同一轮重复打上游。
	// 它是内存加速，不是真相源：真相源是盘上的积分余额与 disabled 状态。
	creditDisableProbe = map[string]creditProbeState{}

	// creditDisableProbeFn 是探活注入点：生产用真实实现，单测替换为假探活。
	// 第三个参数传 Manager，避免用匿名闭包绑定接收者。
	creditDisableProbeFn = probeAccountForCredit
)

// creditTier 表示账号当前所处的积分档位。
type creditTier int

const (
	// creditTierNormal 表示积分正常或未知，账号保持可用。
	creditTierNormal creditTier = 0
	// creditTierPreserve 表示积分低于保活线但不低于硬禁用线，账号仍可路由。
	creditTierPreserve creditTier = 1
	// creditTierDisabled 表示积分低于硬禁用线，账号应写盘停用。
	creditTierDisabled creditTier = 2
)

// creditThresholds 是一次判档用到的三条线。
//
// [参数] disable：硬禁用线；preserve：保活线；reenable：恢复滞回线。
// 最近修改时间：2026-12-14 00:05:00；改动原因：新增，阈值参数化。
type creditThresholds struct {
	disable  float64
	preserve float64
	reenable float64
}

// defaultCreditThresholds 返回兜底阈值，供没有配置可读时使用。
// [返回] 三条线的默认取值。
// 最近修改时间：2026-12-14 00:05:00；改动原因：新增。
func defaultCreditThresholds() creditThresholds {
	return creditThresholds{disable: creditDisableBelow, preserve: creditPreserveBelow, reenable: creditReenableBelow}
}

// currentCreditThresholds 读取当前生效的积分阈值。
//
// 阈值来自插件配置（YAML），读不到配置时回落到默认常量。
// [参数] m：管理器；可为 nil。
// [返回] 三条线的生效取值。
// 最近修改时间：2026-12-14 00:05:00；改动原因：新增，阈值可配。
func currentCreditThresholds(m *Manager) creditThresholds {
	thresholds := defaultCreditThresholds()
	if m == nil {
		return thresholds
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	// 配置未显式给出时由 config 包回落默认值；配置非法时同样回落默认值，
	// 不让阈值配错改变判据。
	values := cfg.CreditThresholdValues()
	thresholds.disable = values.Disable
	thresholds.preserve = values.Preserve
	thresholds.reenable = values.Reenable
	return thresholds
}

// creditTierFor 按阈值把积分余额判成一档。纯函数，边界语义由测试锁定。
//
// 未知积分不降级：没有数据不等于没钱，误判会把健康账号踢出路由。
// [参数] credit：积分余额原文；可能为空、带单位或非法数值；thresholds：生效阈值。
// [返回] 该积分所属档位。
// 最近修改时间：2026-12-14 00:05:00；改动原因：阈值参数化，档位判定不再依赖常量。
func creditTierFor(credit string, thresholds creditThresholds) creditTier {
	value, ok := parseCreditAmount(credit)
	if !ok {
		return creditTierNormal
	}
	if value < thresholds.disable {
		return creditTierDisabled
	}
	if value < thresholds.preserve {
		return creditTierPreserve
	}
	return creditTierNormal
}

// parseCreditAmount 解析积分余额原文。
//
// 只认纯数字形态：上游给的是 op_credit_summary.total_remaining_amount，
// 形如 "345.983"。签到兜底形态带单位（如 "100 积分"），量纲与余额不同，
// 按未知处理，不能参与禁用判据。
// [参数] credit：积分余额原文。
// [返回] 解析出的数值与是否可解析。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，纯数字口径解析。
func parseCreditAmount(credit string) (float64, bool) {
	trimmed := strings.TrimSpace(credit)
	if trimmed == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

// lowCreditDisableFromAuthJSON 读取本机制的顶层标记。
// [参数] raw：物理 auth JSON 原文。
// [返回] true 表示该账号由本机制停用。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，归属判定。
func lowCreditDisableFromAuthJSON(raw []byte) bool {
	var doc struct {
		LowCreditDisable bool `json:"low_credit_disable"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return doc.LowCreditDisable
}

// authDisabledFromJSON 读取账号当前的停用状态。
// [参数] raw：物理 auth JSON 原文。
// [返回] true 表示账号处于停用态。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，停用态判定。
func authDisabledFromJSON(raw []byte) bool {
	var doc struct {
		Disabled boolValue `json:"disabled"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return bool(doc.Disabled)
}

// creditSnapshotFor 读取账号的积分快照，缺失或陈旧一律按未知处理。
//
// 快照由面板每小时刷新；FetchedAt 无法解析或超过两轮周期时视为陈旧。
// 陈旧数据可能把已签到回升的账号误判为仍没钱，宁可不动也不误禁。
// [参数] authIndex：宿主 auth_index。
// [返回] 可用的快照；未知时返回 nil。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，快照陈旧校验。
func (m *Manager) creditSnapshotFor(authIndex string) *quotaSnapshot {
	// 1. 后台任务可能先于面板访问运行，先确保磁盘快照已载入内存。
	ensurePanelCacheLoaded()
	// 2. 加锁读取，避免与刷新任务并发写 map。
	panelCache.mu.Lock()
	snapshot := panelCache.quota[strings.TrimSpace(authIndex)]
	panelCache.mu.Unlock()
	if snapshot == nil || strings.TrimSpace(snapshot.Credit) == "" {
		return nil
	}
	// 3. 陈旧或无法判定时间的快照按未知处理。
	fetched, err := time.Parse(time.RFC3339, strings.TrimSpace(snapshot.FetchedAt))
	if err != nil || time.Since(fetched) > creditSnapshotMaxAge {
		return nil
	}
	return snapshot
}

// disableForLowCredits 写盘停用账号。
//
// 直写物理凭据文件而不是走 host.auth.save：后者会重建记录并把状态硬编码回 active，
// 等于把刚写下的停用又抹掉。写盘用「读物理文件 → 改顶层键 → 整体写回」，
// 未建模字段（令牌、续期时间、优先级）原样保留。
// [参数] ctx：调用上下文；target：宿主账号条目，提供 auth_index 与文件路径；credit：触发停用的积分原文。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-13 04:00:00；改动原因：写盘前等待宿主 AuthSave，降低读改写竞态。
func (m *Manager) disableForLowCredits(ctx context.Context, target pluginapi.HostAuthFileEntry, credit string) error {
	// 1. 等待可能正在进行的宿主凭据保存结束，避免两边同时整文件写回。
	if m.bridge != nil {
		if err := m.bridge.waitAuthWrite(ctx); err != nil {
			debugTrace("credit disable wait auth write err=%v", err)
		}
	}
	raw, err := os.ReadFile(target.Path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return errors.New("凭据文件不是合法 JSON")
	}
	// 2. 已被停用时不重复写：其它机制的停用不归本机制接管。
	if authDisabledFromJSON(raw) {
		return nil
	}
	doc["disabled"] = true
	doc[creditDisableKey] = true
	doc[creditDisableBelowKey] = currentCreditThresholds(m).disable
	doc[creditDisableAtKey] = time.Now().UTC().Format(time.RFC3339)
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeAuthFileAtomic(target.Path, updated)
}

// reenableForLowCredits 解除本机制写入的停用。
//
// 只解自己禁用的账号：盘上没有本机制标记时不动，
// 避免抢在其它机制的恢复路径之前把号放回路由。
// [参数] ctx：调用上下文；target：宿主账号条目，提供 auth_index 与文件路径。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-13 04:00:00；改动原因：写盘前等待宿主 AuthSave，降低读改写竞态。
func (m *Manager) reenableForLowCredits(ctx context.Context, target pluginapi.HostAuthFileEntry) error {
	if m.bridge != nil {
		if err := m.bridge.waitAuthWrite(ctx); err != nil {
			debugTrace("credit reenable wait auth write err=%v", err)
		}
	}
	raw, err := os.ReadFile(target.Path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return errors.New("凭据文件不是合法 JSON")
	}
	if !lowCreditDisableFromAuthJSON(raw) {
		return nil
	}
	doc["disabled"] = false
	delete(doc, creditDisableKey)
	delete(doc, creditDisableBelowKey)
	delete(doc, creditDisableAtKey)
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeAuthFileAtomic(target.Path, updated)
}

// writeAuthFileAtomic 把凭据内容原子写回磁盘。
//
// 先写临时文件再改名：避免进程崩溃时留下半截凭据文件。
// 临时名由 CreateTemp 生成，唯一且不会被其它实例误删（workbuddy 固定临时名踩过坑）。
// [参数] path：凭据文件路径；payload：待写入内容。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，凭据原子写。
func writeAuthFileAtomic(path string, payload []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// startCreditDisableTask 启动积分分级的后台扫描任务。
// [参数] stop：退出通知通道；done：任务退出后关闭的通道。
// [返回] 无。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，积分分级常驻任务。
func (m *Manager) startCreditDisableTask(stop, done chan struct{}) {
	go func() {
		defer close(done)
		ticker := time.NewTicker(creditDisableInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				m.safeCreditDisableRun()
			}
		}
	}()
}

// closeCreditDisableTask 停止积分分级任务并返回其 done 通道供调用方等待。
// [参数] 无。
// [返回] done 通道；未运行时返回 nil。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，任务注销。
func (m *Manager) closeCreditDisableTask() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.creditStop == nil {
		return nil
	}
	done := m.creditDone
	close(m.creditStop)
	m.creditStop, m.creditDone = nil, nil
	return done
}

// safeCreditDisableRun 单次扫描统一捕获 panic，避免后台任务拖垮宿主进程。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，panic 兜底。
func (m *Manager) safeCreditDisableRun() {
	defer func() {
		if r := recover(); r != nil && m.bridge != nil {
			if logErr := m.bridge.Log("error", "credit disable task panicked", nil); logErr != nil {
				debugTrace("credit disable panic log failed err=%v", logErr)
			}
		}
	}()
	m.runCreditDisableTask()
}

// runCreditDisableTask 扫描全部授权账号并按积分档位执行停用与恢复。
//
// 只处理 OAuth 授权账号：API Key 账号按量付费、没有积分、也无法签到，
// 纳入自动管理会让它停用后没有任何恢复通道。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：每轮清空探活缓存并补实例守卫。
func (m *Manager) runCreditDisableTask() {
	// 1. 已被新实例取代时退出本轮：宿主热重载不调用 plugin_shutdown，
	//    旧实例的 goroutine 会一直跑到进程结束，多代实例同时写盘会互相覆盖。
	if retireIfSuperseded("credit disable loop") {
		return
	}
	// 2. 探活结论只在本轮有效：上一轮的失败不能永久挡住账号恢复。
	resetCreditProbeForRound()
	ctx, cancel := context.WithTimeout(m.workContext(), creditDisableTaskTimeout)
	defer cancel()
	entries, err := m.minimaxAuthEntries(ctx)
	if err != nil {
		debugTrace("credit disable list failed err=%v", err)
		return
	}
	for _, entry := range entries {
		// 3. 任务被取消时停止遍历，不继续打上游。
		if ctx.Err() != nil {
			debugTrace("credit disable canceled err=%v", ctx.Err())
			break
		}
		m.gradeCreditForAuth(ctx, entry)
	}
}

// gradeCreditForAuth 对单个账号执行一次积分档位判定，并在必要时写盘。
//
// 判定顺序：
//  1. 积分未知 → 不动。
//  2. 低于硬禁用线 → 停用账号。
//  3. 回到硬禁用线以上（含保活档）且探活成功 → 解除本机制写入的停用。
//  4. 其余 → 只记档位，不改账号状态。
//
// 恢复必须覆盖保活档：签到 +400 常把账号从 <20 拉到 20~50 区间，
// 若只在 normal 档恢复，这类账号会永远停在禁用态。
// [参数] ctx：调用上下文；entry：宿主账号条目。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：恢复判定覆盖保活档。
func (m *Manager) gradeCreditForAuth(ctx context.Context, entry pluginapi.HostAuthFileEntry) {
	// 1. 只管授权账号，且必须有可用凭据文件。
	record := readAuthRecord(entry.Path)
	if !isOAuthRecord(record) {
		return
	}
	if !filepath.IsAbs(entry.Path) {
		return
	}
	// 2. 取盘上的积分快照：未知或陈旧一律按未知处理，不伪造 0 积分。
	quota := m.creditSnapshotFor(entry.AuthIndex)
	if quota == nil || quota.Credit == "" {
		return
	}
	thresholds := currentCreditThresholds(m)
	tier := creditTierFor(quota.Credit, thresholds)
	switch tier {
	case creditTierDisabled:
		// 3. 低积分：停用账号。已停用的号不重复处理。
		raw, err := os.ReadFile(entry.Path)
		if err != nil {
			debugTrace("credit disable read failed index=%s err=%v", entry.AuthIndex, err)
			return
		}
		if authDisabledFromJSON(raw) {
			return
		}
		if err := m.disableForLowCredits(ctx, entry, quota.Credit); err != nil {
			debugTrace("credit disable write failed index=%s err=%v", entry.AuthIndex, err)
			return
		}
		debugTrace("credit disable applied index=%s credit=%s below=%v", entry.AuthIndex, quota.Credit, thresholds.disable)
	case creditTierPreserve, creditTierNormal:
		// 4. 积分回到硬禁用线以上：探活通过才恢复。保活档也要走恢复判定。
		m.reenableCreditIfRecoverable(ctx, entry, quota.Credit, thresholds)
	}
}

// reenableCreditIfRecoverable 在积分回升且探活成功时解除本机制写入的停用。
//
// 恢复条件有三项，缺一不可：
//  1. 账号确实是本机制停用的（其它机制的停用不接管）；
//  2. 当前积分读数达到恢复滞回线 creditReenableBelow——这是滞回的关键：
//     禁用线是 20、恢复线是 100，快照陈旧时不会在「刚被禁用、快照仍显示略高」
//     的下一轮立刻恢复，从而避免 禁用→恢复→再 402→再禁用 的振荡；
//  3. 探活成功——探活失败时保持停用：积分回升只说明账户里有钱，
//     不代表这个账号还能用。
//
// [参数] ctx：调用上下文；entry：宿主账号条目；credit：当前积分读数原文。
// [返回] 无。
// 最近修改时间：2026-12-13 23:20:00；改动原因：恢复加滞回线与滞回读数判据，消除禁用/恢复振荡。
func (m *Manager) reenableCreditIfRecoverable(ctx context.Context, entry pluginapi.HostAuthFileEntry, credit string, thresholds creditThresholds) {
	raw, err := os.ReadFile(entry.Path)
	if err != nil {
		debugTrace("credit reenable read failed index=%s err=%v", entry.AuthIndex, err)
		return
	}
	// 1. 只有本机制停用的账号才考虑恢复；其它机制的停用不接管。
	if !lowCreditDisableFromAuthJSON(raw) {
		return
	}
	// 2. 滞回判据：积分必须回升到恢复线以上才允许重新参与路由。
	value, ok := parseCreditAmount(credit)
	if !ok {
		debugTrace("credit reenable deferred index=%s reason=credit unknown", entry.AuthIndex)
		return
	}
	if value < thresholds.reenable {
		debugTrace("credit reenable deferred index=%s credit=%v below=%v", entry.AuthIndex, value, thresholds.reenable)
		return
	}
	if !m.creditProbeOK(ctx, entry) {
		debugTrace("credit reenable deferred index=%s reason=probe failed", entry.AuthIndex)
		return
	}
	if err := m.reenableForLowCredits(ctx, entry); err != nil {
		debugTrace("credit reenable write failed index=%s err=%v", entry.AuthIndex, err)
		return
	}
	// 2. 恢复后清掉本账号缓存，避免下一轮仍复用旧结论。
	forgetCreditProbe(creditProbeKey(entry))
	debugTrace("credit reenable applied index=%s", entry.AuthIndex)
}

// creditProbeKey 返回探活缓存键，标识为空时返回空串。
// [参数] entry：宿主账号条目。
// [返回] 归一化后的键。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，统一缓存键口径。
func creditProbeKey(entry pluginapi.HostAuthFileEntry) string {
	key := strings.TrimSpace(entry.AuthIndex)
	if key == "" {
		key = strings.TrimSpace(entry.ID)
	}
	return key
}

// creditProbeOK 判定账号本轮探活是否成功。
//
// 结果写入本轮缓存，同一轮内后续调用不再打上游。
// [参数] ctx：调用上下文；entry：宿主账号条目。
// [返回] true 表示账号探活明确成功。
// 最近修改时间：2026-12-14 04:35:00；改动原因：探活改为三态，
// 只有「明确有效」才放行恢复；「暂不可判」与「失效」都保持停用。
func (m *Manager) creditProbeOK(ctx context.Context, entry pluginapi.HostAuthFileEntry) bool {
	state := m.creditProbeState(ctx, entry)
	return state.Verdict == creditProbeValid
}

// creditProbeState 取账号本轮探活结论。
//
// [参数] ctx：调用上下文；entry：宿主账号条目。
// [返回] 三态探活结论；没有探活数据时返回未知态。
// 最近修改时间：2026-12-14 04:35:00；改动原因：新增，缓存三态结论。
func (m *Manager) creditProbeState(ctx context.Context, entry pluginapi.HostAuthFileEntry) creditProbeState {
	key := creditProbeKey(entry)
	if key == "" {
		return creditProbeState{Verdict: creditProbeUnknown}
	}
	creditDisableMu.Lock()
	if state, seen := creditDisableProbe[key]; seen {
		creditDisableMu.Unlock()
		return state
	}
	creditDisableMu.Unlock()

	state := creditDisableProbeFn(ctx, m, entry)
	creditDisableMu.Lock()
	creditDisableProbe[key] = state
	creditDisableMu.Unlock()
	return state
}

// forgetCreditProbe 清掉账号的探活缓存。
// [参数] key：账号标识。
// [返回] 无。
// 最近修改时间：2026-12-13 03:30:00；改动原因：新增，缓存清理。
func forgetCreditProbe(key string) {
	creditDisableMu.Lock()
	delete(creditDisableProbe, key)
	creditDisableMu.Unlock()
}

// resetCreditProbeForRound 清空整张探活缓存，供新一轮扫描与测试清场使用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，防止上一轮结论跨轮生效。
func resetCreditProbeForRound() {
	creditDisableMu.Lock()
	creditDisableProbe = map[string]creditProbeState{}
	creditDisableMu.Unlock()
}

// creditProbeVerdict 是凭据探活的三态结论。
//
// 为什么必须三态：恢复闸门要求「探活成功」才放行账号，
// 此前探活复用签到状态接口，于是上游一限流（429）就等于「凭据失效」，
// 被签到限流挡住的账号永远恢复不了。2026-12-13 生产实测：
// 账号 a4c68a4bef5f6cfa 签到补回 400 分（余额 9.44 -> 409.44），
// 只要签到请求撞上 429 就再也恢复不了；限流消退后探活通过才恢复成功。
type creditProbeVerdict int

const (
	// creditProbeInvalid 表示凭据确实失效：上游明确拒绝（401/403）。
	creditProbeInvalid creditProbeVerdict = 0
	// creditProbeUnknown 表示暂不可判：限流、上游异常、网络失败。
	//
	// 「暂不可判」不等于「失效」：保持停用是安全的，但不能用它证明账号已死。
	creditProbeUnknown creditProbeVerdict = 1
	// creditProbeValid 表示凭据有效：上游正常返回了会员信息。
	creditProbeValid creditProbeVerdict = 2
)

// creditProbeState 是本轮探活结论的缓存值。
type creditProbeState struct {
	// Verdict 是三态结论。
	Verdict creditProbeVerdict
	// Known 标记该结论是否来自真实探活（false 表示没有探活数据）。
	Known bool
}

// probeAccountForCredit 对指定账号发起一次凭据有效性探活。
//
// 探活链路与签到接口解耦（2026-12-14 修复）：
//
// 此前探活复用签到状态接口（fetchSignin(false)），于是上游签到限流（429）
// 会直接被当成「凭据失效」，恢复闸门被永久锁死——生产上已出现
// 「签到补回积分后账号仍停在 disabled」的现象。
//
// 现在探活改用会员信息接口（get_membership_info）：
// 它与签到领取是两条独立链路，签到被限流不影响凭据判定。
// 结论分三态：401/403 为失效（可据此保持停用），429/5xx/网络失败为未知
// （保持停用但不算失效），正常返回为有效。
//
// 不能复用 m.probeAccount——它对 Disabled 账号一律返回「账号已停用」，
// 而恢复判定的对象恰好都是已停用账号。
//
// [参数] ctx：调用上下文；m：管理器，用于发宿主 HTTP 请求；entry：宿主账号条目。
// [返回] 三态探活结论。
// 最近修改时间：2026-12-14 04:35:00；改动原因：探活与签到接口解耦，按状态码分三态，
// 避免上游限流被误判为凭据失效而永久锁死恢复闸门。
func probeAccountForCredit(ctx context.Context, m *Manager, entry pluginapi.HostAuthFileEntry) creditProbeState {
	record := readAuthRecord(entry.Path)
	if !isOAuthRecord(record) {
		return creditProbeState{Verdict: creditProbeInvalid, Known: true}
	}
	probeCtx, cancel := context.WithTimeout(ctx, creditDisableProbeTimeout)
	defer cancel()
	state := m.probeOAuthCredential(probeCtx, record)
	if !state.Known {
		debugTrace("credit probe unknown index=%s", entry.AuthIndex)
		return state
	}
	switch state.Verdict {
	case creditProbeValid:
		return state
	case creditProbeInvalid:
		debugTrace("credit probe invalid index=%s", entry.AuthIndex)
	default:
		debugTrace("credit probe unknown index=%s", entry.AuthIndex)
	}
	return state
}

// probeOAuthCredential 用会员信息接口判定凭据是否仍然有效。
//
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 三态探活结论。
// 最近修改时间：2026-12-14 04:35:00；改动原因：新增，探活走会员信息接口。
func (m *Manager) probeOAuthCredential(ctx context.Context, record authRecord) creditProbeState {
	do := m.hostDoFunc()
	if do == nil {
		return creditProbeState{Verdict: creditProbeUnknown}
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	region := orDefaultRegion(record.Region, cfg.Region)
	record = m.ensureOAuthToken(ctx, record)
	token := strings.TrimSpace(record.AccessToken)
	if token == "" {
		return creditProbeState{Verdict: creditProbeInvalid, Known: true}
	}
	member, err := m.fetchOAuthMembership(ctx, do, region, record, token)
	if err == nil {
		// 上游正常返回即证明凭据有效；余额为空不影响凭据判定。
		_ = member
		return creditProbeState{Verdict: creditProbeValid, Known: true}
	}
	// 明确拒绝（401/403 且续期后仍被拒）判定为失效。
	if errors.Is(err, errOAuthExpired) {
		return creditProbeState{Verdict: creditProbeInvalid, Known: true}
	}
	// 其它失败（限流、上游异常、网络）一律按「暂不可判」处理。
	return creditProbeState{Verdict: creditProbeUnknown}
}
