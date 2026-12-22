// keepalive.go 实现shangtang插件的八小时续期：间隔夹取、到期判定、单次续期执行与续期状态查询。
// 续期对启用账号先做一次流式活泼探活，再只对非 IAM 账号调用刷新；IAM 账号跳过刷新并记 renew_skipped_iam。
package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// defaultKeepaliveActiveInterval 是主动续期的承诺间隔缺省值（配置 0 或负值时回落）。
	defaultKeepaliveActiveInterval = 8 * time.Hour
	// maxKeepaliveActiveInterval 是主动续期间隔的硬上限，超过一律夹到该值。
	maxKeepaliveActiveInterval = 8 * time.Hour
	// keepalivePath 是手动触发续期的管理路由路径。
	keepalivePath = "/keepalive"
	// keepaliveStatusPath 是续期状态查询的管理路由路径。
	keepaliveStatusPath = "/keepalive/status"
	// keepaliveStatusIntervalUnit 是状态接口 interval_hours 字段的单位换算基准。
	keepaliveStatusIntervalUnit = time.Hour
	// keepaliveRenewStatusOK 是流式探活成功且正常续期的状态。
	keepaliveRenewStatusOK = "renew_ok"
	// keepaliveRenewSkippedIAM 是 IAM 账号跳过刷新时的状态（DEC-09）。
	keepaliveRenewSkippedIAM = "renew_skipped_iam"
	// keepalivePingStatusOK 是探活成功时的状态。
	keepalivePingStatusOK = "ping_ok"
	// keepaliveAccountStateInit 是账号续期初始状态。
	keepaliveAccountStateInit = "init"
	// keepaliveResultErrorKey 是单账号结果里的错误字段名。
	keepaliveResultErrorKey = "error"
	// keepaliveJSONErrorKey 是状态响应里的错误字段名。
	keepaliveJSONErrorKey = "error"
)

// keepaliveState 保存续期配置与最近一次执行的时间、结果。
type keepaliveState struct {
	// lastRunAt 是最近一次续期完成时间。
	lastRunAt time.Time
	// lastResults 是最近一次续期的逐账号结果。
	lastResults []map[string]any
	// interval 是当前生效的续期间隔（已夹取）。
	interval time.Duration
	// requested 是配置请求的续期间隔（未夹取）。
	requested time.Duration
	// auto 是是否开启自动续期。
	auto bool
}

var (
	// keepaliveMu 保护 keepaliveNow 的读写互斥。
	keepaliveMu sync.RWMutex
	// keepaliveNow 是当前续期状态。
	keepaliveNow = keepaliveState{
		interval:  defaultKeepaliveActiveInterval,
		requested: defaultKeepaliveActiveInterval,
		auto:      true,
	}
)

// clampKeepaliveInterval 把续期间隔夹取到合法区间：非正数回落 8 小时，超上限夹到 8 小时，其余原值。
// [参数] d：配置请求的续期间隔。
// [返回] time.Duration：夹取后的生效间隔。
// 最近修改时间：2026-12-21；改动原因：TASK-08 新增间隔夹取，对齐 workbuddy-ai 的 8 小时红线。
func clampKeepaliveInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultKeepaliveActiveInterval
	}
	if d > maxKeepaliveActiveInterval {
		return maxKeepaliveActiveInterval
	}
	return d
}

// dueForKeepalive 判断距上次续期的时间是否已达续期间隔。
// [参数] last：上次续期时间；now：当前时间；interval：生效间隔。
// [返回] bool：now.Sub(last) 不小于 interval 时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-08 新增到期判定，供单次执行与定时轮共享。
func dueForKeepalive(last, now time.Time, interval time.Duration) bool {
	return now.Sub(last) >= interval
}

// keepaliveInterval 返回当前生效的续期间隔。
// [参数] 无。
// [返回] time.Duration：已夹取的续期间隔。
// 最近修改时间：2026-12-21；改动原因：TASK-08 为配置解析与状态响应提供统一读取入口。
func keepaliveInterval() time.Duration {
	keepaliveMu.RLock()
	interval := keepaliveNow.interval
	keepaliveMu.RUnlock()
	if interval <= 0 {
		return defaultKeepaliveActiveInterval
	}
	return clampKeepaliveInterval(interval)
}

// setKeepaliveConfig 按配置保存续期间隔与自动续期开关，间隔经 clampKeepaliveInterval 夹取。
// [参数] interval：配置请求的间隔；auto：是否开启自动续期。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 让 plugin.reconfigure 解析的配置落到续期状态。
func setKeepaliveConfig(interval time.Duration, auto bool) {
	requested := interval
	if requested <= 0 {
		requested = defaultKeepaliveActiveInterval
	}
	effective := clampKeepaliveInterval(requested)
	keepaliveMu.Lock()
	keepaliveNow.requested = requested
	keepaliveNow.interval = effective
	keepaliveNow.auto = auto
	keepaliveMu.Unlock()
}

// keepaliveAutoEnabled 返回自动续期开关的当前值。
// [参数] 无。
// [返回] bool：true 表示开启自动续期。
// 最近修改时间：2026-12-21；改动原因：TASK-08 供配置解析与状态查询读取开关。
func keepaliveAutoEnabled() bool {
	keepaliveMu.RLock()
	auto := keepaliveNow.auto
	keepaliveMu.RUnlock()
	return auto
}

// runKeepaliveOnce 对启用账号执行一次续期：先流式探活，再对非 IAM 账号刷新令牌；IAM 账号跳过刷新。
// [参数] ctx：本次续期的上下文。
// [返回] []map[string]any：逐账号结果列表。
// 最近修改时间：2026-12-21；改动原因：TASK-08 实现续期主流程并更新 lastRunAt。
func runKeepaliveOnce(ctx context.Context) []map[string]any {
	results := make([]map[string]any, 0)
	files, err := listAuthFiles()
	if err != nil {
		results = append(results, map[string]any{"auth_index": "", keepaliveResultErrorKey: redactErrorMessage(err.Error())})
		return results
	}
	for _, path := range files {
		sa, loadErr := loadAuthFile(path)
		if loadErr != nil || sa == nil {
			results = append(results, map[string]any{"auth_index": path, keepaliveResultErrorKey: "load auth failed"})
			continue
		}
		if sa.Disabled {
			continue
		}
		row := runKeepaliveAccount(ctx, sa)
		results = append(results, row)
	}
	keepaliveMu.Lock()
	keepaliveNow.lastRunAt = time.Now()
	keepaliveNow.lastResults = results
	keepaliveMu.Unlock()
	return results
}

// runKeepaliveAccount 对单个账号执行续期：流式探活成功后，再按令牌类型决定是否刷新。
// [参数] ctx：续期上下文；sa：账号凭据。
// [返回] map[string]any：该账号的续期结果（含 auth_index 与 status）。
// 最近修改时间：2026-12-21；改动原因：TASK-08 拆分单账号流程以便逐账号失败不影响后续账号。
func runKeepaliveAccount(ctx context.Context, sa *storedAuth) map[string]any {
	authIndex := firstNonEmptyString(strings.TrimSpace(sa.UserID), strings.TrimSpace(sa.FilePath))
	row := map[string]any{
		"auth_index": authIndex,
		"status":     keepaliveAccountStateInit,
	}
	if err := sendActivePing(sa, defaultExecutorModel); err != nil {
		row["status"] = keepaliveJSONErrorKey
		row[keepaliveResultErrorKey] = redactErrorMessage(err.Error())
		return row
	}
	if isIamToken(sa.AccessToken) {
		row["status"] = keepaliveRenewSkippedIAM
		return row
	}
	refreshed, refreshErr := refreshAuthToken(ctx, sa)
	if refreshErr != nil {
		row["status"] = keepaliveJSONErrorKey
		row[keepaliveResultErrorKey] = redactErrorMessage(refreshErr.Error())
		return row
	}
	if persisted := persistRefreshedAuth(sa, refreshed); persisted != nil {
		row["status"] = keepaliveJSONErrorKey
		row[keepaliveResultErrorKey] = redactErrorMessage(persisted.Error())
		return row
	}
	row["status"] = keepaliveRenewStatusOK
	return row
}

// persistRefreshedAuth 把刷新后的凭据写回物理 auth 文件。
// [参数] before：刷新前的凭据文档；after：刷新后的凭据文档。
// [返回] error：缺少写入路径或写盘失败时的错误；成功时为 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-08 续期成功后直写落盘并通知宿主 watcher。
func persistRefreshedAuth(before, after *storedAuth) error {
	if after == nil {
		return fmt.Errorf("keepalive: nil refreshed auth")
	}
	path := strings.TrimSpace(after.FilePath)
	if path == "" && before != nil {
		path = strings.TrimSpace(before.FilePath)
	}
	if path == "" {
		dir := currentAuthDir()
		if dir == "" {
			return fmt.Errorf("keepalive: auth dir unavailable")
		}
		path = dir + "/" + authFileNameFor(after)
	}
	raw, err := buildAuthDoc(after)
	if err != nil {
		return err
	}
	return writeAuthFileDirect(path, raw)
}

// handleKeepaliveNow 处理手动续期请求：遍历启用账号执行一次续期并返回逐账号结果。
// [参数] req：宿主管理请求（请求体暂不参与筛选）。
// [返回] map[string]any：含 when 与 results 的执行结果。
// 最近修改时间：2026-12-21；改动原因：TASK-08 提供 /keepalive 管理入口。
func handleKeepaliveNow(req pluginapi.ManagementRequest) map[string]any {
	_ = req
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	results := runKeepaliveOnce(ctx)
	return map[string]any{
		"when":    time.Now().UTC().Format(time.RFC3339),
		"results": results,
	}
}

// handleKeepaliveStatus 返回续期配置与最近一次执行的状态。
// [参数] req：宿主管理请求（未使用）。
// [返回] map[string]any：含 interval_hours、requested_interval_hours、auto 与 last_run_at 的状态。
// 最近修改时间：2026-12-21；改动原因：TASK-08 提供 /keepalive/status 管理入口。
func handleKeepaliveStatus(req pluginapi.ManagementRequest) map[string]any {
	_ = req
	keepaliveMu.RLock()
	lastRunAt := keepaliveNow.lastRunAt
	requested := keepaliveNow.requested
	auto := keepaliveNow.auto
	keepaliveMu.RUnlock()
	interval := keepaliveInterval()
	lastRunText := ""
	if !lastRunAt.IsZero() {
		lastRunText = lastRunAt.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"interval_hours":           int(interval / keepaliveStatusIntervalUnit),
		"requested_interval_hours": int(clampKeepaliveInterval(requested) / keepaliveStatusIntervalUnit),
		"auto":                     auto,
		"last_run_at":              lastRunText,
	}
}

// registerKeepaliveRoutes 向路由表登记 /keepalive 与 /keepalive/status，由 managementRegistration() 重建时调用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 把续期路由并入 managementRegistration() 的统一重建，避免 init() 登记被清空。
func registerKeepaliveRoutes() {
	registerManagementRoute(http.MethodPost, managementBase+keepalivePath, "Manually run keepalive for all enabled accounts.", func(req pluginapi.ManagementRequest) any {
		return handleKeepaliveNow(req)
	})
	registerManagementRoute(http.MethodGet, managementBase+keepaliveStatusPath, "Last keepalive run summary and config.", func(req pluginapi.ManagementRequest) any {
		return handleKeepaliveStatus(req)
	})
}

// init 在插件加载时登记续期路由，保证管理接口注册前路由表已包含续期条目。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-08 在 init() 里经 registerManagementRoute 登记 /keepalive 与 /keepalive/status。
func init() {
	registerKeepaliveRoutes()
}
