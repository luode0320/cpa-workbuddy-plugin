package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// skipDisabledMessage 是停用账号被跳过时的统一说明。
const skipDisabledMessage = "已停用，跳过"

const (
	// checkinPath 是每日签到路径。
	checkinPath = "/points/first-login"
	// onboardingTasksPath 是新手任务列表路径。
	onboardingTasksPath = "/onboarding/tasks"
	// onboardingCompletePath 是领取新手任务路径。
	onboardingCompletePath = "/onboarding/tasks/complete"
	// inviteCodesPath 是邀请码列表路径。
	inviteCodesPath = "/invitation-codes"
	// activationPath 是邀请码激活状态与绑定路径。
	activationPath = "/points/activation"
	// verificationRequiredCode 是签到或任务要求人工校验的业务码。
	verificationRequiredCode = "FREE_REWARD_VERIFICATION_REQUIRED"
)

// onboardingTask 是一个新手任务。
type onboardingTask struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Points int    `json:"points"`
}

// onboardingCatalog 是新手任务目录，按积分从高到低排列。
var onboardingCatalog = []onboardingTask{
	{"share_soul", "分享搭子给朋友", 2000},
	{"generate_ppt", "生成第一份 PPT", 1500},
	{"install_skill", "安装一个技能", 1500},
	{"create_soul", "创建第一个搭子", 1500},
	{"pick_skill", "选择一个技能", 1000},
	{"set_schedule", "设置定时任务", 1000},
	{"configure_remote", "配置远程控制", 1000},
	{"first_message", "发送第一条消息", 500},
}

// checkinResult 是一个账号的签到结果。
type checkinResult struct {
	AuthID  string  `json:"auth_id"`
	Account string  `json:"account"`
	OK      bool    `json:"ok"`
	Already bool    `json:"already"`
	Quota   float64 `json:"daily_quota"`
	Balance float64 `json:"daily_balance"`
	Cycle   string  `json:"cycle,omitempty"`
	Skipped bool    `json:"skipped,omitempty"`
	Error   string  `json:"error,omitempty"`
	TS      int64   `json:"ts"`
}

// activityRow 是一个账号的活动概览行。
type activityRow struct {
	AuthID      string          `json:"auth_id"`
	Account     string          `json:"account"`
	Disabled    bool            `json:"disabled"`
	Checkin     *checkinResult  `json:"checkin,omitempty"`
	TasksDone   map[string]bool `json:"tasks_done,omitempty"`
	TasksEarned int             `json:"tasks_earned"`
	TasksLeft   int             `json:"tasks_left"`
	InviteCode  string          `json:"invite_code,omitempty"`
	InviteUsed  int             `json:"invite_used"`
	InviteMax   int             `json:"invite_max"`
	Activated   *bool           `json:"activated,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// activityOverviewView 是活动概览。
type activityOverviewView struct {
	Items []activityRow    `json:"items"`
	Tasks []onboardingTask `json:"tasks"`
	Today string           `json:"today"`
	At    string           `json:"at"`
}

var (
	// activityMu 保护活动缓存。
	activityMu sync.Mutex
	// activityCache 是活动缓存，键为账号文件名。
	activityCache = map[string]activityRow{}
	// activityCacheAt 是活动缓存时间。
	activityCacheAt = map[string]time.Time{}
	// checkinMu 保护最近签到结果。
	checkinMu sync.Mutex
	// lastCheckin 是最近签到结果，键为账号文件名。
	lastCheckin = map[string]checkinResult{}
)

// invalidateActivity 清空某个账号的活动缓存。
//
// [参数] name 账号文件名；空串表示全部。
// [返回] 无。
// 最近修改时间：2026-12-20 23:50:00；改动原因：新增 Loomy 活动缓存失效。
func invalidateActivity(name string) {
	activityMu.Lock()
	if name == "" {
		activityCache = map[string]activityRow{}
		activityCacheAt = map[string]time.Time{}
	} else {
		delete(activityCache, name)
		delete(activityCacheAt, name)
	}
	activityMu.Unlock()
}

// checkinAccount 对一个账号执行每日签到。
//
// [参数] rec 账号记录。
// [返回] checkinResult 签到结果；遇校验要求走受限分支不假成功。
// 最近修改时间：2026-12-20 23:50:00；改动原因：新增 Loomy 每日签到。
func checkinAccount(rec accountRecord) checkinResult {
	res := checkinResult{AuthID: rec.Name, TS: time.Now().UnixMilli()}
	if rec.Auth != nil {
		res.Account = accountLabel(rec.Auth)
	}
	if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
		res.Error = errEmptySession.Error()
		return res
	}
	data, err := gatewayCall(context.Background(), http.MethodPost, checkinPath, rec.Auth.Session, map[string]any{})
	if err != nil {
		if isVerificationRequired(err) {
			res.Error = verificationHint()
			return res
		}
		res.Error = err.Error()
		return res
	}
	res.OK = true
	res.Already = data["alreadyProcessed"] == true
	res.Quota = toFloat(data["dailyQuota"])
	res.Balance = toFloat(data["dailyBalance"])
	res.Cycle, _ = data["dailyCycleDate"].(string)
	resetPointsCache()
	invalidateUsage(rec.Name)
	checkinMu.Lock()
	lastCheckin[rec.Name] = res
	checkinMu.Unlock()
	return res
}

// isVerificationRequired 判断错误是否为要求人工校验。
//
// [参数] err 网关错误。
// [返回] bool 是否命中校验要求。
// 最近修改时间：2026-12-20 23:50:00；改动原因：新增 Loomy 校验要求识别。
func isVerificationRequired(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	if strings.Contains(text, verificationRequiredCode) {
		return true
	}
	var biz *streamBusinessError
	if errors.As(err, &biz) && strings.Contains(biz.code, verificationRequiredCode) {
		return true
	}
	var status *httpStatusError
	if errors.As(err, &status) && strings.Contains(string(status.body), verificationRequiredCode) {
		return true
	}
	return strings.Contains(text, "verify") && strings.Contains(text, "reward")
}

// verificationHint 返回受限分支的明确提示。
//
// [参数] 无。
// [返回] string 提示文案。
// 最近修改时间：2026-12-20 23:50:00；改动原因：新增 Loomy 受限分支提示。
func verificationHint() string {
	return "该账号签到或领取奖励需要人工校验，请先在 Loomy 客户端完成校验后重试"
}

// checkinAll 对账号池执行签到。
//
// [参数] authID 指定账号文件名，空串表示全部；auto 是否自动触发。
// [返回] []checkinResult 各账号结果。
// 最近修改时间：2026-12-21 06:10:00；改动原因：批量签到前按需刷新账号池。
func checkinAll(authID string, auto bool) []checkinResult {
	ensurePool()
	records := pool.snapshot()
	out := make([]checkinResult, 0, len(records))
	for _, rec := range records {
		if authID != "" && rec.Name != authID {
			continue
		}
		if rec.Disabled && authID == "" {
			out = append(out, checkinResult{AuthID: rec.Name, Skipped: true, Error: skipDisabledMessage, TS: time.Now().UnixMilli()})
			continue
		}
		out = append(out, checkinAccount(rec))
	}
	if auto {
		for _, r := range out {
			if r.OK && !r.Already {
				log.Printf("loomy auto checkin: auth=%s points=%.0f", r.AuthID, r.Quota)
			}
		}
	}
	return out
}

// loadActivity 读取一个账号的活动概览。
//
// [参数] rec 账号记录；force 是否强制回源。
// [返回] activityRow 活动行。
// 最近修改时间：2026-12-20 23:50:00；改动原因：新增 Loomy 活动概览读取。
func loadActivity(rec accountRecord, force bool) activityRow {
	activityMu.Lock()
	if row, ok := activityCache[rec.Name]; ok && !force && time.Since(activityCacheAt[rec.Name]) < activityCacheTTL {
		activityMu.Unlock()
		row.Disabled = rec.Disabled
		return row
	}
	activityMu.Unlock()
	row := activityRow{AuthID: rec.Name, Disabled: rec.Disabled}
	if rec.Auth != nil {
		row.Account = accountLabel(rec.Auth)
	}
	if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
		row.Error = errEmptySession.Error()
		return row
	}
	var errs []string
	if d, err := gatewayCall(context.Background(), http.MethodGet, onboardingTasksPath, rec.Auth.Session, nil); err == nil {
		row.TasksDone = map[string]bool{}
		raw, _ := d["tasks"].(map[string]any)
		for _, task := range onboardingCatalog {
			done := raw[task.Key] == true
			row.TasksDone[task.Key] = done
			if done {
				row.TasksEarned += task.Points
			} else {
				row.TasksLeft += task.Points
			}
		}
	} else {
		errs = append(errs, "任务："+err.Error())
	}
	if d, err := gatewayCall(context.Background(), http.MethodGet, inviteCodesPath, rec.Auth.Session, nil); err == nil {
		row.InviteCode, row.InviteUsed, row.InviteMax = parseInviteCodes(d)
	} else {
		errs = append(errs, "邀请码："+err.Error())
	}
	if d, err := gatewayCall(context.Background(), http.MethodGet, activationPath, rec.Auth.Session, nil); err == nil {
		v := d["activated"] == true
		row.Activated = &v
	} else {
		errs = append(errs, "邀请状态："+err.Error())
	}
	row.Error = strings.Join(errs, "；")
	activityMu.Lock()
	activityCache[rec.Name] = row
	activityCacheAt[rec.Name] = time.Now()
	activityMu.Unlock()
	return row
}

// activityOverview 汇总账号池的活动状态。
//
// 非强制模式下优先返回已落盘快照，不触发任何上游调用；快照缺失或
// 强制模式才回源，并在回源后把结果写入 sidecar 供下次直接读取。
//
// [参数] force 是否强制回源。
// [返回] activityOverviewView 活动概览。
// 最近修改时间：2026-12-21 07:10:00；改动原因：活动概览接入落盘快照。
func activityOverview(force bool) activityOverviewView {
	ensurePool()
	if !force {
		if snap := currentPanelSnapshot(); snap.Activities != nil {
			return *snap.Activities
		}
	}
	records := pool.snapshot()
	out := activityOverviewView{
		Items: make([]activityRow, 0, len(records)),
		Tasks: make([]onboardingTask, len(onboardingCatalog)),
		Today: time.Now().In(cst).Format("2006-01-02"),
		At:    nowRFC3339(),
	}
	copy(out.Tasks, onboardingCatalog)
	for _, rec := range records {
		row := loadActivity(rec, force)
		checkinMu.Lock()
		if last, ok := lastCheckin[rec.Name]; ok {
			v := last
			row.Checkin = &v
		}
		checkinMu.Unlock()
		out.Items = append(out.Items, row)
	}
	recordPanelSnapshot(nil, &out)
	return out
}

// claimTasks 领取一个账号的新手任务奖励。
//
// [参数] authID 账号文件名，空串表示全部启用账号。
// [返回] taskClaimResult 领取汇总。
// 最近修改时间：2026-12-21 06:10:00；改动原因：任务领取前按需刷新账号池。
func claimTasks(authID string) taskClaimResult {
	out := taskClaimResult{Items: []taskClaimRow{}}
	ensurePool()
	records := pool.snapshot()
	for _, rec := range records {
		if authID != "" && rec.Name != authID {
			continue
		}
		if authID == "" && rec.Disabled {
			continue
		}
		row := taskClaimRow{AuthID: rec.Name}
		if rec.Auth != nil {
			row.Account = accountLabel(rec.Auth)
		}
		if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
			row.Error = errEmptySession.Error()
			out.Items = append(out.Items, row)
			continue
		}
		act := loadActivity(rec, true)
		if act.TasksDone == nil {
			row.Error = "读取任务失败：" + act.Error
			out.Items = append(out.Items, row)
			continue
		}
		for _, task := range onboardingCatalog {
			if act.TasksDone[task.Key] {
				continue
			}
			if _, err := gatewayCall(context.Background(), http.MethodPost, onboardingCompletePath, rec.Auth.Session, map[string]any{"key": task.Key}); err != nil {
				if isVerificationRequired(err) {
					row.Failed = append(row.Failed, task.Title+"："+verificationHint())
					continue
				}
				row.Failed = append(row.Failed, task.Title+"："+err.Error())
				continue
			}
			row.Claimed = append(row.Claimed, task.Title)
			row.Points += task.Points
		}
		out.Points += row.Points
		invalidateActivity(rec.Name)
		resetPointsCache()
		invalidateUsage(rec.Name)
		out.Items = append(out.Items, row)
	}
	return out
}

// taskClaimRow 是单个账号的任务领取结果。
type taskClaimRow struct {
	AuthID  string   `json:"auth_id"`
	Account string   `json:"account"`
	Claimed []string `json:"claimed,omitempty"`
	Failed  []string `json:"failed,omitempty"`
	Points  int      `json:"points"`
	Error   string   `json:"error,omitempty"`
}

// taskClaimResult 是批量任务领取汇总。
type taskClaimResult struct {
	Items  []taskClaimRow `json:"items"`
	Points int            `json:"points"`
}
