package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
)

// 本文件实现 MiniMax 账号面板的数据层与写操作：
//   - 行数据来自宿主 auth 列表（host.auth.list）+ 本插件配额查询（FetchQuota）
//   - 面板只读宿主，不自行维护第二份账号清单，避免与 CPA 账号存储分叉

// panelAccount 是面板里的一行账号。
type panelAccount struct {
	AuthIndex   string          `json:"auth_index"`
	AuthID      string          `json:"auth_id,omitempty"`
	Name        string          `json:"name"`
	Label       string          `json:"label"`
	Region      string          `json:"region"`
	RegionName  string          `json:"region_name"`
	KeyType     string          `json:"key_type"`
	Priority    int             `json:"priority"`
	Disabled    bool            `json:"disabled"`
	Unavailable bool            `json:"unavailable"`
	Status      string          `json:"status,omitempty"`
	KeySuffix   string          `json:"key_suffix"`
	CreatedAt   string          `json:"created_at,omitempty"`
	ModTime     string          `json:"modtime,omitempty"`
	// TokenExpiresAt 是授权账号令牌自身的到期时间，与订阅到期分开维护。
	TokenExpiresAt string      `json:"token_expires_at,omitempty"`
	Quota       *quotaSnapshot  `json:"quota,omitempty"`
	Test        *testResult     `json:"test,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// quotaSnapshot 是一个账号最近一次成功查询到的额度。
type quotaSnapshot struct {
	Plan      string           `json:"plan,omitempty"`
	TierName  string           `json:"tier_name,omitempty"`
	Groups    []quotaGroupView `json:"groups,omitempty"`
	FetchedAt string           `json:"fetched_at"`
	Stale     bool             `json:"stale,omitempty"`
	// Credit 是授权账号的积分余额，例如 "1200"；空表示上游未返回。
	Credit string `json:"credit,omitempty"`
	// CreditNote 说明积分口径，例如「待领签到积分」。
	CreditNote string `json:"credit_note,omitempty"`
	// SigninPoints 是今日可领的签到积分。
	//
	// 它不是余额：生产实测签到积分与会员余额同池（领取后 free_remaining_amount
	// 由 0 变 1000），但领取前这笔额度尚未入账。写进 Credit 会让禁用判据
	// 读到虚高读数，402 停用的账号会被立刻判为「已回升」而恢复，滞回失效。
	SigninPoints int `json:"signin_points,omitempty"`
	// SigninClaimable 表示今日可领取签到积分。
	SigninClaimable bool `json:"signin_claimable,omitempty"`
	// SigninClaimedToday 表示今日已领取签到积分。
	SigninClaimedToday bool `json:"signin_claimed_today,omitempty"`
	// ExpiresAt 是授权账号的订阅到期时间（token_plan_expires_at），不是令牌到期。
	ExpiresAt string `json:"expires_at,omitempty"`
}

// quotaGroupView 是一个模型维度的额度窗口集合。
type quotaGroupView struct {
	Model   string        `json:"model"`
	Buckets []panelBucket `json:"buckets"`
}

// panelBucket 是一个额度窗口（滚动/每周）。
type panelBucket struct {
	Window    string  `json:"window"`
	Remaining float64 `json:"remaining"`
	ResetTime string  `json:"reset_time,omitempty"`
	Text      string  `json:"text,omitempty"`
}

// testResult 是一次人工探活的结果。
type testResult struct {
	OK        bool   `json:"ok"`
	At        string `json:"at"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Model     string `json:"model,omitempty"`
	Message   string `json:"message,omitempty"`
}

// dashboardResponse 是 /accounts 的返回体。
type dashboardResponse struct {
	Plugin    string         `json:"plugin"`
	Version   string         `json:"version"`
	Prefix    string         `json:"prefix"`
	UpdatedAt string         `json:"updated_at"`
	Total     int            `json:"total"`
	Summary   dashboardCount `json:"summary"`
	Accounts  []panelAccount `json:"accounts"`
	Error     string         `json:"error,omitempty"`
}

// dashboardCount 是面板顶部的汇总计数。
type dashboardCount struct {
	Enabled      int `json:"enabled"`
	Disabled     int `json:"disabled"`
	Subscription int `json:"subscription"`
	API          int `json:"api"`
	OAuth        int `json:"oauth"`
	CN           int `json:"cn"`
	Global       int `json:"global"`
}

// panelCache 缓存每个账号的额度快照与探活结果。
// 键为 auth_index；首次访问时从 sidecar 载入，进程重启后数据不丢。
var panelCache = struct {
	mu      sync.Mutex
	quota   map[string]*quotaSnapshot
	test    map[string]*testResult
	working map[string]struct{}
	loaded  bool // 磁盘快照是否已载入内存，由 ensurePanelCacheLoaded 维护
}{
	quota:   map[string]*quotaSnapshot{},
	test:    map[string]*testResult{},
	working: map[string]struct{}{},
}

// buildDashboard 汇总全部 MiniMax 账号（含缓存额度）供面板渲染。
// [返回] 面板数据；宿主列账号失败时返回带 error 的空列表。
func (m *Manager) buildDashboard() dashboardResponse {
	resp := dashboardResponse{
		Plugin:    pluginName,
		Version:   pluginVersion,
		Prefix:    m.modelPrefix(),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:  []panelAccount{},
	}
	entries, err := m.minimaxAuthEntries(context.Background())
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()

	// 1. 先把磁盘快照灌入内存镜像，保证打开面板直接读到持久化数据。
	ensurePanelCacheLoaded()
	panelCache.mu.Lock()
	defer panelCache.mu.Unlock()
	for _, entry := range entries {
		account := panelAccount{
			AuthIndex:   entry.AuthIndex,
			AuthID:      entry.ID,
			Name:        entry.Name,
			Label:       entry.Label,
			Disabled:    entry.Disabled,
			Unavailable: entry.Unavailable,
			Status:      entry.Status,
		}
		if account.Label == "" {
			account.Label = strings.TrimSuffix(entry.Name, ".json")
		}
		record := readAuthRecord(entry.Path)
		account.Region = orDefaultRegion(record.Region, cfg.Region)
		account.RegionName = regionName(account.Region)
		account.KeyType = orDefaultKeyType(record.KeyType)
		account.Priority = resolvePanelPriority(cfg, record, account.KeyType)
		account.KeySuffix = keySuffix(record.APIKey)
		// 令牌到期只对授权账号有意义，订阅到期由额度快照单独承载。
		if account.KeyType == config.KeyTypeOAuth {
			account.TokenExpiresAt = record.ExpiresAt
		}
		if !entry.ModTime.IsZero() {
			account.ModTime = entry.ModTime.UTC().Format(time.RFC3339)
		}
		if snapshot, ok := panelCache.quota[entry.AuthIndex]; ok {
			copied := *snapshot
			account.Quota = &copied
		}
		if result, ok := panelCache.test[entry.AuthIndex]; ok {
			copied := *result
			account.Test = &copied
		}
		if account.Disabled {
			resp.Summary.Disabled++
		} else {
			resp.Summary.Enabled++
		}
		switch account.KeyType {
		case config.KeyTypeSubscription:
			resp.Summary.Subscription++
		case config.KeyTypeOAuth:
			resp.Summary.OAuth++
		default:
			resp.Summary.API++
		}
		if account.Region == config.RegionCN {
			resp.Summary.CN++
		} else {
			resp.Summary.Global++
		}
		resp.Accounts = append(resp.Accounts, account)
	}
	sort.SliceStable(resp.Accounts, func(i, j int) bool {
		if resp.Accounts[i].Disabled != resp.Accounts[j].Disabled {
			return !resp.Accounts[i].Disabled
		}
		return resp.Accounts[i].Label < resp.Accounts[j].Label
	})
	resp.Total = len(resp.Accounts)
	return resp
}

// handleRefresh 刷新额度：未指定 auth_index 时刷新全部账号。
// [参数] req：管理请求，body 形如 {"auth_index":"..."}。
// [返回] 成功与失败的账号计数。
// 最近修改时间：2026-12-13 20:15:00；改动原因：落盘改为按宿主账号清单过滤，避免写回已删除账号条目。
func (m *Manager) handleRefresh(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	if raw := managementBody(req); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	targets, err := m.quotaTargets(strings.TrimSpace(body.AuthIndex))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	okCount, failed := 0, []map[string]string{}
	for _, target := range targets {
		if err := m.refreshQuota(context.Background(), target); err != nil {
			failed = append(failed, map[string]string{"label": target.Label, "error": err.Error()})
			continue
		}
		okCount++
	}
	// 1. 刷新完成后统一落盘一次，避免逐账号写盘放大 IO。
	//    必须按宿主当前账号清单过滤：以 nil 落盘会把已删除账号的旧条目写回，
	//    sidecar 里就会残留宿主早已不存在的孤儿键。
	m.persistPanelSnapshotForLive()
	return map[string]any{"ok": true, "refreshed": okCount, "failed": failed}
}

// handleTest 对一个账号发起一次最小推理探活。
// [参数] req：管理请求，body 形如 {"auth_index":"...","model":"..."}；model 为空时按默认策略挑选。
// [返回] 探活结果或错误。
// 最近修改时间：2026-12-13 20:15:00；改动原因：落盘改为按宿主账号清单过滤，避免写回已删除账号条目。
func (m *Manager) handleTest(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal(managementBody(req), &body); err != nil {
		return map[string]any{"ok": false, "error": "请求体解析失败"}
	}
	target, err := m.singleTarget(strings.TrimSpace(body.AuthIndex))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	result := m.probeAccountWithModel(target, body.Model)
	panelCache.mu.Lock()
	panelCache.test[target.AuthIndex] = &result
	panelCache.mu.Unlock()
	// 1. 探活结果一并落盘，重启后仍能看到最近一次检查时间。
	//    与刷新路径同样按宿主账号清单过滤，避免写回已删除账号的旧条目。
	m.persistPanelSnapshotForLive()
	return map[string]any{"ok": result.OK, "result": result}
}

// handlePanelModels 返回「测试模型」弹窗里该账号可选的模型。
// [参数] req：管理请求，query 参数 auth_index 指定账号。
// [返回] {ok, inference, models}；所有账号统一返回可选模型供点选。
// 最近修改时间：2026-12-11 18:20:00；改动原因：授权账号也显示可选模型，取消不可推理降级。
func (m *Manager) handlePanelModels(req pluginapi.ManagementRequest) map[string]any {
	// 1. 取查询参数里的账号标识并按宿主账号列表定位。
	authIndex := ""
	if values := req.Query["auth_index"]; len(values) > 0 {
		authIndex = strings.TrimSpace(values[0])
	}
	if _, err := m.singleTarget(authIndex); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	// 2. 返回模型目录里的上游模型 ID，供弹窗点选，授权账号同样可选模型。
	return map[string]any{"ok": true, "inference": true, "models": m.modelIDs()}
}

// modelIDs 返回模型测试可用的上游模型 ID，去重后按字母排序。
// [返回] 上游模型 ID 列表；无动态目录时回退到已加载配置的内置模型。
// 最近修改时间：2026-12-11 18:20:00；改动原因：授权账号无 mgr，回退内置目录提供可选模型。
func (m *Manager) modelIDs() []string {
	m.mu.RLock()
	mgr, cfg := m.mgr, m.cfg
	m.mu.RUnlock()
	records := []catalog.ModelRecord{}
	if mgr != nil {
		records = mgr.Models()
	} else {
		records = catalog.New(cfg, nil).Models()
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(records))
	for _, rec := range records {
		id := strings.TrimSpace(rec.UpstreamID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// handleDelete 删除一个账号：清掉本插件产物，并尽量删除凭据文件。
// [参数] req：管理请求，body 形如 {"auth_index":"..."}。
// [返回] 删除结果。
func (m *Manager) handleDelete(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
	}
	if err := json.Unmarshal(managementBody(req), &body); err != nil {
		return map[string]any{"ok": false, "error": "请求体解析失败"}
	}
	target, err := m.singleTarget(strings.TrimSpace(body.AuthIndex))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if target.Path == "" || !filepath.IsAbs(target.Path) {
		return map[string]any{"ok": false, "error": "账号没有可删除的凭据文件"}
	}
	// 只删本插件自有且 ID 与密钥自洽的记录，避免误删人工维护的账号。
	key := readAuthRecordKey(target.Path)
	if key == "" || credentialID(key) != readAuthRecordID(target.Path) {
		return map[string]any{"ok": false, "error": "该账号不是由本插件创建，拒绝删除"}
	}
	if err := os.Remove(target.Path); err != nil {
		return map[string]any{"ok": false, "error": "删除凭据文件失败"}
	}
	panelCache.mu.Lock()
	delete(panelCache.quota, target.AuthIndex)
	delete(panelCache.test, target.AuthIndex)
	panelCache.mu.Unlock()
	// 1. 删除场景不走键级合并，直接从落盘快照移除该账号。
	if err := deletePanelSnapshotEntry(target.AuthIndex); err != nil {
		debugTrace("panel delete persist failed err=%v", err)
	}
	return map[string]any{"ok": true, "deleted": target.Label}
}

// handlePriority 调整一个账号的调度优先级。
// [参数] req：管理请求，body 形如 {"auth_index":"...","priority":3}。
// [返回] 调整结果；仅允许同一记录内改写 priority 字段。
func (m *Manager) handlePriority(req pluginapi.ManagementRequest) map[string]any {
	var body struct {
		AuthIndex string `json:"auth_index"`
		Priority  int    `json:"priority"`
	}
	if err := json.Unmarshal(managementBody(req), &body); err != nil {
		return map[string]any{"ok": false, "error": "请求体解析失败"}
	}
	if body.Priority < 0 || body.Priority > 99 {
		return map[string]any{"ok": false, "error": "priority 必须在 0-99 之间"}
	}
	target, err := m.singleTarget(strings.TrimSpace(body.AuthIndex))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	raw, err := os.ReadFile(target.Path)
	if err != nil || !filepath.IsAbs(target.Path) {
		return map[string]any{"ok": false, "error": "读取凭据文件失败"}
	}
	// 1. 用 map 承载原始字段，只替换 priority：未建模字段（令牌、续期时间等）
	// 一律原样保留，避免调整优先级时顺带擦掉别的东西。
	var record map[string]any
	if json.Unmarshal(raw, &record) != nil {
		return map[string]any{"ok": false, "error": "凭据文件不是合法 JSON"}
	}
	record["priority"] = body.Priority
	updated, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return map[string]any{"ok": false, "error": "序列化凭据失败"}
	}
	// 2. 走宿主保存接口，让 CPA 的账号索引同步刷新。
	if m.bridge != nil {
		if err := m.bridge.AuthSave(context.Background(), pluginapi.HostAuthSaveRequest{Name: target.Name, JSON: updated}); err != nil {
			return map[string]any{"ok": false, "error": "保存优先级失败"}
		}
	} else if err := os.WriteFile(target.Path, updated, 0o600); err != nil {
		return map[string]any{"ok": false, "error": "写入凭据失败"}
	}
	return map[string]any{"ok": true, "auth_index": target.AuthIndex, "priority": body.Priority}
}

// minimaxAuthEntries 取回宿主里属于 MiniMax 的账号条目。
func (m *Manager) minimaxAuthEntries(ctx context.Context) ([]pluginapi.HostAuthFileEntry, error) {
	if m.bridge == nil {
		return nil, fmt.Errorf("宿主桥不可用")
	}
	entries, err := m.bridge.AuthList(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取账号列表失败: %w", err)
	}
	out := make([]pluginapi.HostAuthFileEntry, 0, len(entries))
	for _, entry := range entries {
		// 面板必须同时认旧 provider 名：存量凭据文件里仍是 type:"minimax"，
		// 只按当前 ProviderID 过滤会让这些账号在面板上凭空消失。
		if !isOwnProvider(entry.Provider) && !isOwnProvider(entry.Type) {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// quotaTargets 选出要刷新的账号；authIndex 为空表示全部。
func (m *Manager) quotaTargets(authIndex string) ([]pluginapi.HostAuthFileEntry, error) {
	entries, err := m.minimaxAuthEntries(context.Background())
	if err != nil {
		return nil, err
	}
	if authIndex == "" {
		return entries, nil
	}
	for _, entry := range entries {
		if entry.AuthIndex == authIndex {
			return []pluginapi.HostAuthFileEntry{entry}, nil
		}
	}
	return nil, fmt.Errorf("未找到账号 %s", authIndex)
}

// singleTarget 按 auth_index 取唯一账号。
func (m *Manager) singleTarget(authIndex string) (pluginapi.HostAuthFileEntry, error) {
	if authIndex == "" {
		return pluginapi.HostAuthFileEntry{}, fmt.Errorf("缺少 auth_index")
	}
	targets, err := m.quotaTargets(authIndex)
	if err != nil {
		return pluginapi.HostAuthFileEntry{}, err
	}
	return targets[0], nil
}

// refreshQuota 拉取一个账号的额度并写入缓存。
// 授权账号没有 API Key，走账号侧额度链路；其余账号走开放平台按密钥鉴权的链路。
// [参数] ctx：调用上下文，供后台任务取消时中断上游请求；entry：宿主账号条目。
// [返回] 拉取与写入错误。
// 最近修改时间：2026-12-12 00:40:00；改动原因：改为接收调用方上下文，使后台刷新任务可被取消。
func (m *Manager) refreshQuota(ctx context.Context, entry pluginapi.HostAuthFileEntry) error {
	record := readAuthRecord(entry.Path)
	if isOAuthRecord(record) {
		snapshot, err := m.fetchOAuthQuota(ctx, record)
		if err != nil {
			return err
		}
		panelCache.mu.Lock()
		panelCache.quota[entry.AuthIndex] = snapshot
		panelCache.mu.Unlock()
		return nil
	}
	if record.APIKey == "" {
		return fmt.Errorf("凭据文件不可读")
	}
	quota, err := m.FetchQuota(ctx, pluginapi.QuotaFetchRequest{
		AuthIndex: entry.AuthIndex,
		AuthID:    entry.ID,
		Provider:  ProviderID,
		Attributes: map[string]string{
			"api_key":  record.APIKey,
			"region":   record.Region,
			"key_type": record.KeyType,
			"base_url": record.BaseURL,
		},
	})
	if err != nil {
		return err
	}
	snapshot := &quotaSnapshot{FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	if quota.Subscription != nil {
		snapshot.Plan = quota.Subscription.Plan
		snapshot.TierName = quota.Subscription.TierName
	}
	for _, group := range quota.Groups {
		view := quotaGroupView{Model: group.DisplayName}
		for _, bucket := range group.Buckets {
			view.Buckets = append(view.Buckets, panelBucket{
				Window:    bucket.Window,
				Remaining: bucket.RemainingFraction,
				ResetTime: bucket.ResetTime,
				Text:      bucket.Description,
			})
		}
		snapshot.Groups = append(snapshot.Groups, view)
	}
	panelCache.mu.Lock()
	panelCache.quota[entry.AuthIndex] = snapshot
	panelCache.mu.Unlock()
	return nil
}

// probeAccount 对一个账号发起最小推理请求，用于面板探活。
// 授权账号没有 API Key，改以签到状态接口检查登录是否有效。
// 最近修改时间：2026-12-11 16:14:00；改动原因：新增授权账号分支，此前点「探活」只会得到「凭据文件不可读」。
func (m *Manager) probeAccount(entry pluginapi.HostAuthFileEntry) testResult {
	return m.probeAccountWithModel(entry, "")
}

// probeAccountWithModel 是 probeAccount 的带模型版本，「测试模型」弹窗按点选的模型探活。
// [参数] entry：宿主账号条目；model：上游模型 ID，为空时按默认策略挑选。
// [返回] 探活结果；授权账号忽略 model，仍以签到状态接口判断登录有效性。
// 最近修改时间：2026-12-11 17:30:00；改动原因：新增指定模型入口，探活语义保持向后兼容。
func (m *Manager) probeAccountWithModel(entry pluginapi.HostAuthFileEntry, model string) testResult {
	started := time.Now().UTC()
	if entry.Disabled {
		return testResult{OK: false, At: started.Format(time.RFC3339), Message: "账号已停用"}
	}
	record := readAuthRecord(entry.Path)
	if isOAuthRecord(record) {
		return m.probeOAuthAccount(record)
	}
	if record.APIKey == "" {
		return testResult{OK: false, At: started.Format(time.RFC3339), Message: "凭据文件不可读"}
	}
	if model = strings.TrimSpace(model); model == "" {
		model = m.probeModel(record)
	}
	if err := m.probeUpstream(context.Background(), record, model); err != nil {
		return testResult{OK: false, At: started.Format(time.RFC3339), Model: model, Message: err.Error()}
	}
	return testResult{OK: true, At: started.Format(time.RFC3339), Model: model, LatencyMs: time.Since(started).Milliseconds()}
}

// 面板使用的辅助函数。

// modelPrefix 返回当前对外暴露的模型前缀。
func (m *Manager) modelPrefix() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg := m.cfg; cfg.ModelPrefix.Enabled {
		return orDefaultStr(cfg.ModelPrefix.Value, ProviderID)
	}
	return ""
}

// orDefaultStr 返回去空白后的值，空值时返回兜底值。
func orDefaultStr(value, fallback string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return fallback
}

// orDefaultRegion 返回去空白后的区域，空值时用插件默认区域。
func orDefaultRegion(value, fallback string) string {
	region, ok := config.NormalizeRegion(orDefaultStr(value, orDefaultStr(fallback, config.DefaultRegion)))
	if !ok {
		return config.DefaultRegion
	}
	return region
}

// orDefaultKeyType 规范化密钥类型，未知值按即付即用处理。
func orDefaultKeyType(value string) string {
	keyType, ok := config.ResolveKeyType("", value)
	if !ok {
		return config.KeyTypeAPI
	}
	return keyType
}

// resolvePanelPriority 计算账号展示优先级，顺序与宿主实际路由一致：
// 凭据文件里的 priority 最先，其次 api-keys 配置值，最后按类型默认。
//
// 文件优先是因为宿主 readAuthFiles 与 host.auth.save 都会调用
// ApplyAuthPriorityMetadata，用凭据文件的 metadata["priority"] 覆盖插件
// ParseAuth 给出的属性值；面板必须显示这个真正生效的值，否则用户改完
// 再打开面板只会看到被重置的 0。
//
// 非法形态（宿主 ApplyAuthPriorityMetadata 会忽略的那些）等同未设定，
// 继续往下回落，不能当成「已设为 0」。
func resolvePanelPriority(cfg config.Config, record authRecord, keyType string) int {
	if record.Priority != nil && record.Priority.Set {
		return record.Priority.Value
	}
	if entry, ok := cfg.Key(record.APIKey); ok {
		return entry.Priority
	}
	return config.DefaultPriority[keyType]
}

// keySuffix 返回密钥末 4 位用于面板辨认，绝不暴露完整密钥。
func keySuffix(key string) string {
	trimmed := strings.TrimSpace(key)
	if len(trimmed) <= 4 {
		return ""
	}
	return trimmed[len(trimmed)-4:]
}

// readAuthRecord 读取一个凭据文件；读取失败返回零值。
func readAuthRecord(path string) authRecord {
	var record authRecord
	if !filepath.IsAbs(path) {
		return record
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return record
	}
	if json.Unmarshal(raw, &record) != nil {
		return authRecord{}
	}
	return record
}

// readAuthRecordID 读取凭据文件里记录的插件自有 ID。
func readAuthRecordID(path string) string {
	var record struct {
		ID string `json:"id"`
	}
	if !filepath.IsAbs(path) {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &record) != nil {
		return ""
	}
	return strings.TrimSpace(record.ID)
}

// probeModel 选择探活使用的模型：优先内置的 M3.1-Flash，其次目录里的第一条。
func (m *Manager) probeModel(record authRecord) string {
	m.mu.RLock()
	mgr := m.mgr
	m.mu.RUnlock()
	preferred := "MiniMax-M3.1-Flash"
	if mgr != nil {
		for _, rec := range mgr.Models() {
			if strings.HasSuffix(rec.UpstreamID, preferred) || strings.HasSuffix(rec.PublicID, preferred) {
				return rec.UpstreamID
			}
		}
		for _, rec := range mgr.Models() {
			if rec.UpstreamID != "" {
				return rec.UpstreamID
			}
		}
	}
	return preferred
}

// probeUpstream 走 Chat Completions 通道发一次最小请求。
// [参数] record：账号凭据；model：上游模型 ID。
// [返回] 失败原因；成功时返回 nil。
func (m *Manager) probeUpstream(ctx context.Context, record authRecord, model string) error {
	if m.bridge == nil {
		return fmt.Errorf("宿主桥不可用")
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	entry, err := resolveCredential(cfg, record.APIKey, record.Region, record.KeyType, record.BaseURL)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 16,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return fmt.Errorf("构造探活请求失败")
	}
	ctx, cancel := context.WithTimeout(withHostCallbackScope(m.workContext(), ""), probeTimeout)
	defer cancel()
	resp, err := m.bridge.Do(ctx, pluginapi.HTTPRequest{
		Method:  http.MethodPost,
		URL:     catalog.JoinUpstreamURL(cfg.UpstreamBaseURL(entry), catalog.RouteChatCompletions.EndpointPath()),
		Headers: upstreamAuthHeaders(catalog.RouteChatCompletions, record.APIKey),
		Body:    body,
	})
	if err != nil {
		return fmt.Errorf("上游连接失败")
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("凭据被拒绝 (http %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("上游返回 http %d", resp.StatusCode)
	}
	if eErr := errclass.BaseRespError(resp.Body); eErr != nil {
		return fmt.Errorf("上游返回错误: %s", eErr.Message)
	}
	return nil
}

// probeTimeout 限定单次探活的等待上限，避免面板请求挂住。
const probeTimeout = 30 * time.Second
