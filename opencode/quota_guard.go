// quota_guard.go 按滚动额度窗口自动停用与恢复账号。
//
// 账号管理的口径（2026-12-11 与用户确认）：
//   - 5 小时 / 每周 / 每月三个账号级窗口，任意一个达到 100% 就立刻停用该账号；
//   - 导致停用的那个窗口释放后（官方表计百分比如跌破 100%，或到了 resetsAt）
//     自动恢复，不需要人工介入；
//   - 判定以官方 /v1/usage 表计为准，官方表计不可用时退回本地估算。
//
// 停用通过 host.auth.save 回写物理 auth 文件完成，因此宿主调度器在下一轮
// 重新加载后就会跳过该凭据；恢复同理。为了不让"官方表计刚好没赶上"的窗口
// 继续吃配额，执行路径上还有一层短路（见 guardBlocksAuth）。
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"net/http"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// quotaGuardReasonPrefix 标记由本插件写入的停用原因，恢复时必须带上同一
	// 前缀才允许把 disabled 翻回 false：运维手工停用的账号不归我们管。
	quotaGuardReasonPrefix = "opencode-quota-guard: "
	// quotaGuardRecheckInterval 是下一次复查的最长间隔。窗口释放后要尽快恢复，
	// 所以时间会更短，见 nextGuardCheckIn。
	quotaGuardRecheckInterval = 5 * time.Minute
	// quotaGuardMinRecheck 避免 resetsAt 已过期时变成忙轮询。
	quotaGuardMinRecheck = 30 * time.Second
	// quotaGuardSwitchLog 记录最近几次自动切换，面板用它解释"为什么这个账号被停用了"。
	quotaGuardSwitchLog = 20
)

// quotaGuardState 是一次判定结果：要不要停用 / 要不要恢复，以及停用时记录的窗口。
type quotaGuardState struct {
	// Window 是达到上限的窗口 id（5h / weekly / monthly），空表示没有任何窗口打满。
	Window string
	// Label 是该窗口的中文名，用于停用原因与面板展示。
	Label string
	// Percent 是该窗口当时的占用百分比，用于停用原因。
	Percent float64
	// Source 是判定依据：official / local。
	Source string
	// ReleaseAt 是该窗口预计释放的时刻，零值表示未知（只能靠复查发现恢复）。
	ReleaseAt time.Time
	// Observed 说明官方表计是否可用，供面板提示。
	Observed bool
}

// blocked 表示该账号此刻应当处于停用状态。
func (s quotaGuardState) blocked() bool { return s.Window != "" }

// reason 生成写进 auth 文件的停用原因。
func (s quotaGuardState) reason() string {
	return fmt.Sprintf("%s%s 窗口已用 %.1f%%（%s），等待释放", quotaGuardReasonPrefix, s.Label, s.Percent, s.Source)
}

// view 是面板消费的 JSON 形状。
func (s quotaGuardState) view() map[string]any {
	if !s.blocked() {
		return map[string]any{"blocked": false, "observed": s.Observed}
	}
	out := map[string]any{
		"blocked":  true,
		"window":   s.Window,
		"label":    s.Label,
		"percent":  round1(s.Percent),
		"source":   s.Source,
		"observed": s.Observed,
	}
	if !s.ReleaseAt.IsZero() {
		out["release_at"] = s.ReleaseAt.UTC().Format(time.RFC3339)
		out["release_in_sec"] = int64(s.ReleaseAt.Sub(timeNow()).Seconds())
	}
	return out
}

// evaluateQuotaGuard 判定一个账号是否应当停用。
//
// 官方表计优先：只要 /v1/usage 返回了至少一个 meter，就完全按官方百分比判断，
// 不去和本地估算混用——两者口径不同（官方是共享额度真实占比，本地按各模型
// 公布上限折算），混起来会把 50% 的账号判成 100%。
func evaluateQuotaGuard(windows []map[string]any, official officialUsage) quotaGuardState {
	observed := official.available()
	state := quotaGuardState{Observed: observed}
	var best quotaGuardState
	for _, row := range windows {
		id, _ := row["id"].(string)
		label, _ := row["label"].(string)
		pct, _ := row["used_pct"].(float64)
		source, _ := row["source"].(string)
		if source != "official" {
			// 官方表计可用时，本地估算的行已经被 applyOfficialWindows 覆盖；
			// 仍是 local 说明这个窗口没有官方数据，此时才允许用它的估算值。
			if observed {
				continue
			}
		}
		if pct < guardThresholdPercent {
			continue
		}
		candidate := quotaGuardState{
			Window: id, Label: label, Percent: pct, Source: source, Observed: observed,
		}
		if resetAt, _ := row["reset_at"].(string); resetAt != "" {
			if at, errParse := time.Parse(time.RFC3339, resetAt); errParse == nil {
				candidate.ReleaseAt = at
			}
		}
		// 多个窗口同时打满时，取释放最晚的那个：账号必须等到最长的一根窗口
		// 也回到 100% 以下才算真的恢复。
		if best.Window == "" || candidate.ReleaseAt.After(best.ReleaseAt) {
			best = candidate
		}
	}
	if best.Window != "" {
		state = best
	}
	return state
}

// guardThresholdPercent 是停用阈值。用 >= 而不是 > 是为了让 99.95% 这类上游
// 提前一两分钱就报满的情况也停下；取整后的 100 和真实的 100 都要触发。
const guardThresholdPercent = 100.0

// nextGuardCheckIn 返回下一次复查该账号的等待时长。
//
// 有明确释放时刻就按它排；释放时刻已经过去（或没有官方数据）时退回一个较短
// 的固定间隔，既不会长时间挂着已释放的账号，也不会变成忙轮询。
func nextGuardCheckIn(state quotaGuardState, now time.Time) time.Duration {
	if state.ReleaseAt.IsZero() {
		return quotaGuardRecheckInterval
	}
	// 释放就在眼前时按释放时刻 + 1 分钟缓冲排，只有超出最长间隔才钳到上限。
	// 上限的作用是防止"官方没给 resetsAt、本地估算也不准"时无限拖长，
	// 不是每个窗口都要等满 5 分钟才复查一次。
	wait := state.ReleaseAt.Sub(now) + time.Minute
	if wait < quotaGuardMinRecheck {
		return quotaGuardMinRecheck
	}
	if wait > quotaGuardRecheckInterval {
		return quotaGuardRecheckInterval
	}
	return wait
}

// guardSwitch is one recorded automatic disable / enable, kept so the panel can
// explain why an account vanished from routing.
type guardSwitch struct {
	At        time.Time `json:"at"`
	AuthIndex string    `json:"auth_index"`
	Name      string    `json:"name"`
	Action    string    `json:"action"`
	Reason    string    `json:"reason"`
}

var (
	guardMu        sync.Mutex
	guardRecent    []guardSwitch
	guardNextCheck = map[string]time.Time{}
)

func recordGuardSwitch(authIndex, name, action, reason string) {
	guardMu.Lock()
	defer guardMu.Unlock()
	guardRecent = append(guardRecent, guardSwitch{
		At:        timeNow(),
		AuthIndex: authIndex,
		Name:      name,
		Action:    action,
		Reason:    reason,
	})
	if len(guardRecent) > quotaGuardSwitchLog {
		guardRecent = append([]guardSwitch(nil), guardRecent[len(guardRecent)-quotaGuardSwitchLog:]...)
	}
}

// guardRecentSwitches returns the newest-first switch log for the panel.
func guardRecentSwitches() []map[string]any {
	guardMu.Lock()
	defer guardMu.Unlock()
	out := make([]map[string]any, 0, len(guardRecent))
	for i := len(guardRecent) - 1; i >= 0; i-- {
		item := guardRecent[i]
		out = append(out, map[string]any{
			"at":         item.At.UTC().Format(time.RFC3339),
			"auth_index": item.AuthIndex,
			"name":       item.Name,
			"action":     item.Action,
			"reason":     item.Reason,
		})
	}
	return out
}

func resetGuardForTest() {
	guardMu.Lock()
	guardRecent = nil
	guardNextCheck = map[string]time.Time{}
	guardMu.Unlock()
}

// isGuardDisabledReason 判断 auth 文件的停用原因是否由本守卫写入。
func isGuardDisabledReason(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), quotaGuardReasonPrefix)
}

// disabledFlagInAuthJSON 读取物理 auth 文件里的 disabled 标记。
func disabledFlagInAuthJSON(authJSON []byte) bool {
	return gjson.GetBytes(authJSON, "disabled").Bool()
}

// applyDisabledToAuthJSON 在物理 auth 文件 JSON 上写入 / 清除 disabled 标记。
//
// sjson.Set 保留其余字段的原样，这是必须的：host.auth.save 会把整份 payload
// 当成新凭据重新解析，少写一个 refresh_token 就等于把这个账号废掉。
func applyDisabledToAuthJSON(authJSON []byte, disabled bool, reason string) ([]byte, error) {
	if len(authJSON) == 0 {
		return nil, fmt.Errorf("credential payload is empty")
	}
	if !gjson.ValidBytes(authJSON) {
		return nil, fmt.Errorf("credential payload is not valid JSON")
	}
	updated, errSet := sjson.SetBytes(authJSON, "disabled", disabled)
	if errSet != nil {
		return nil, errSet
	}
	// 宿主对显式停用和"运维手工删除"都会跳过，因此停用与恢复都同步 status，
	// 这样控制台的 auth 文件列表和本面板看到的是同一个状态。
	status := "active"
	if disabled {
		status = "disabled"
	}
	updated, errSet = sjson.SetBytes(updated, "status", status)
	if errSet != nil {
		return nil, errSet
	}
	if disabled {
		updated, errSet = sjson.SetBytes(updated, "status_message", strings.TrimSpace(reason))
		if errSet != nil {
			return nil, errSet
		}
	} else {
		updated, errSet = sjson.DeleteBytes(updated, "status_message")
		if errSet != nil {
			return nil, errSet
		}
	}
	return updated, nil
}

// persistAuthDisabled 把停用 / 恢复写回宿主的物理 auth 文件。
//
// host.auth.save 会重新注册这条凭据，宿主的调度器随后就会跳过（或恢复使用）
// 它——这是唯一一条能从插件内部真正改变"账号是否参与调度"的路径。
func persistAuthDisabled(entry hostAuthEntry, disabled bool, reason string) error {
	name := baseName(firstNonEmpty(entry.Name, entry.Path))
	if name == "" || !strings.HasSuffix(strings.ToLower(name), ".json") {
		return fmt.Errorf("credential %s has no .json file name", entry.AuthIndex)
	}
	payload := []byte(entry.JSON)
	if len(strings.TrimSpace(string(payload))) == 0 {
		fresh, errGet := hostAuthGetJSON(entry.AuthIndex)
		if errGet != nil {
			return errGet
		}
		payload = fresh
	}
	// 已经处于目标状态时不再写盘：每次复查都 host.auth.save 会让宿主把凭据
	// 当成变更重新落盘，制造无意义的热加载。
	if disabledFlagInAuthJSON(payload) == disabled {
		if disabled {
			if !isGuardDisabledReason(gjson.GetBytes(payload, "status_message").String()) {
				return nil
			}
		} else {
			return nil
		}
	}
	updated, errApply := applyDisabledToAuthJSON(payload, disabled, reason)
	if errApply != nil {
		return errApply
	}
	_, errSave := callHost(pluginabi.MethodHostAuthSave, pluginapi.HostAuthSaveRequest{
		Name: name,
		JSON: json.RawMessage(updated),
	})
	return errSave
}

// applyQuotaGuard 把判定结果同步到宿主，并把本次复查安排在 guardNextCheck 里。
//
// 它只在 management 路径（面板刷新、quota.fetch）调用，不在每一条推理请求上
// 触发：一次刷新最多两个 RPC，而请求路径靠 guardBlocksAuth 做无 RPC 短路。
func applyQuotaGuard(entry hostAuthEntry, windows []map[string]any, official officialUsage) quotaGuardState {
	state := evaluateQuotaGuard(windows, official)
	now := timeNow()
	name := firstNonEmpty(entry.Label, entry.Name, entry.AuthIndex)
	active := !entry.Disabled

	switch {
	case state.blocked() && active:
		if err := persistAuthDisabled(entry, true, state.reason()); err != nil {
			logHost("warn", fmt.Sprintf("quota guard: disable %s failed: %v", entry.AuthIndex, err))
		} else {
			entry.Disabled = true
			recordGuardSwitch(entry.AuthIndex, name, "disabled", state.reason())
			logHost("info", "quota guard: disabled "+entry.AuthIndex+" — "+state.reason())
		}
	case !state.blocked() && entry.Disabled && isGuardDisabledReason(entry.StatusMessage):
		if err := persistAuthDisabled(entry, false, ""); err != nil {
			logHost("warn", fmt.Sprintf("quota guard: enable %s failed: %v", entry.AuthIndex, err))
		} else {
			entry.Disabled = false
			reason := "窗口已释放，自动恢复"
			recordGuardSwitch(entry.AuthIndex, name, "enabled", reason)
			logHost("info", "quota guard: re-enabled "+entry.AuthIndex+" — "+reason)
		}
	}

	key := canonicalUsageKey(usageAuthKey(entry))
	setGuardBlocked(key, state.blocked())
	setGuardDisabled(key, entry.Disabled && isGuardDisabledReason(entry.StatusMessage))

	guardMu.Lock()
	guardNextCheck[entry.AuthIndex] = now.Add(nextGuardCheckIn(state, now))
	guardMu.Unlock()
	return state
}

// guardBlocksAuth 是请求路径上的短路：返回 true 时执行器直接拒绝，不去上游
// 撞一次 429/402。它只看内存里最近一次复查的时间，不做任何 RPC。
//
// 判定保守：只有"已确认处于停用，且尚未到复查时刻"才拦截；一旦到了复查时刻
// 就放行并触发一次复查，避免恢复被卡在没人打开面板的情况下。
// guardRejectAuth 把短路结果包装成执行器能返回的错误。返回 429 而不是 503：
// 调用方看到的是"这个账号额度满了"，客户端按限流退避即可，不会被误判成
// 服务端故障。
func guardRejectAuth(authID string) error {
	if !guardBlocksAuth(authID) {
		return nil
	}
	key := canonicalUsageKey(authID)
	guardMu.Lock()
	next := guardNextCheck[key]
	guardMu.Unlock()
	detail := ""
	if !next.IsZero() {
		detail = "，预计 " + next.UTC().Format(time.RFC3339) + " 复查"
	}
	return statusError{
		code:       "quota_window_exhausted",
		message:    "opencode 账号 " + key + " 的额度窗口已达上限，已自动停用" + detail,
		httpStatus: http.StatusTooManyRequests,
	}
}

func guardBlocksAuth(authID string) bool {
	// 写入时键来自 usageAuthKey(entry)（"opencode-provider-<account>.json"），
	// 读取时 host 传进来的是同一种文件名；但手工调用可能给 auth_index，
	// 因此两边都过一遍 usageAliasTable，任一种拼写都能命中。
	key := resolveUsageKey(authID, usageAliasTable())
	if key == "" {
		return false
	}
	// 复查截止必须最先判断：账号已停用但复查时刻已到，说明"可能已经释放、
	// 但还没人复查"。此时放行让下一次推理触达上游，由配额守卫重新判定，
	// 否则账号会被永久卡死——这正是最先写出的版本里的真实缺陷。
	guardMu.Lock()
	next, ok := guardNextCheck[key]
	guardMu.Unlock()
	if !ok || !timeNow().Before(next) {
		return false
	}
	if guardDisabledKeys()[key] {
		return true
	}
	guardBlockedMu.RLock()
	defer guardBlockedMu.RUnlock()
	return guardBlocked[key]
}

// guardDisabledKeys 返回当前确实处于停用状态的账号（provider 层判定用）。
var (
	guardDisabledMu sync.RWMutex
	guardDisabled   = map[string]bool{}
)

// setGuardDisabled 记录一个账号是否真的被守卫停用，供 ModelForAuth 与执行器
// 两条 provider 层路径共用。与 guardBlocked 的区别：blocked 是"应当停用"，
// disabled 是"已经确认停用"，只有后者才需要把模型从可用列表里摘掉。
func setGuardDisabled(key string, disabled bool) {
	if key == "" {
		return
	}
	guardDisabledMu.Lock()
	if disabled {
		guardDisabled[key] = true
	} else {
		delete(guardDisabled, key)
	}
	guardDisabledMu.Unlock()
}

func guardDisabledKeys() map[string]bool {
	guardDisabledMu.RLock()
	defer guardDisabledMu.RUnlock()
	out := make(map[string]bool, len(guardDisabled))
	for k, v := range guardDisabled {
		out[k] = v
	}
	return out
}

// guardBlockedAccounts 是最近一次判定中"应当停用"的账号集合，键为
// canonicalUsageKey 形式，供请求路径复用。
var (
	guardBlockedMu sync.RWMutex
	guardBlocked   = map[string]bool{}
)

func setGuardBlocked(key string, blocked bool) {
	if key == "" {
		return
	}
	guardBlockedMu.Lock()
	if blocked {
		guardBlocked[key] = true
	} else {
		delete(guardBlocked, key)
	}
	guardBlockedMu.Unlock()
}

func guardBlockedAccounts() map[string]bool {
	guardBlockedMu.RLock()
	defer guardBlockedMu.RUnlock()
	out := make(map[string]bool, len(guardBlocked))
	for k, v := range guardBlocked {
		out[k] = v
	}
	return out
}
