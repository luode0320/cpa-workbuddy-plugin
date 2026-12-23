// credits_handler.go 实现管理接口 /credits：遍历启用账号读取上游积分、
// 写入积分快照，并输出逐账号积分与总积分汇总。
//
// 总积分与 unknown_count 在服务端统一计算，面板只负责渲染，避免多端口径不一致（DEC-02）。
package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// creditsQueryAuthIndexKey 是 /credits 查询参数里指定单个账号的键名。
	creditsQueryAuthIndexKey = "auth_index"
)

// creditsItem 是 /credits 响应里的单个账号条目。
type creditsItem struct {
	// AuthIndex 是账号在面板与宿主侧使用的索引（user_id 或文件名片段）。
	AuthIndex string `json:"auth_index"`
	// ExpiresAt 是授权令牌到期时间（RFC3339，UTC），未知时为空。
	ExpiresAt string `json:"expires_at,omitempty"`
	// UID 是账号 user_id。
	UID string `json:"uid,omitempty"`
	// Name 是账号展示名。
	Name string `json:"name,omitempty"`
	// File 是账号物理 auth 文件名。
	File string `json:"file,omitempty"`
	// Credits 是本账号积分快照，未知时为 -1。
	Credits creditSnapshot `json:"credits"`
	// Channel 是本次命中的上游积分通道，失败时为空。
	Channel string `json:"channel,omitempty"`
	// DailyPointClaim 是每日领取状态，balance 通道或失败时为 nil。
	DailyPointClaim *dailyPointClaim `json:"daily_point_claim,omitempty"`
	// Error 是本账号读取失败的原因，成功时为空。
	Error string `json:"error,omitempty"`
}

// creditsResponse 是 /credits 的响应结构。
type creditsResponse struct {
	// Items 是逐账号积分条目。
	Items []creditsItem `json:"items"`
	// Total 是非 -1 账号可用积分之和。
	Total int64 `json:"total"`
	// UnknownCount 是积分未知（-1）的账号条数。
	UnknownCount int `json:"unknown_count"`
	// UpdatedAt 是本次汇总时间（UTC，字符串形态）。
	UpdatedAt string `json:"updated_at"`
}

// creditsSnapshotFromResource 把上游通道结果映射为积分快照（DEC-08）。
// [参数] res：上游通道读取结果，可为 nil。
// [返回] creditSnapshot：映射后的快照；res 为 nil 时返回全未知快照。
// 最近修改时间：2026-12-21；改动原因：TASK-07 把通道结果与快照映射解耦，便于 TASK-08/09 复用。
func creditsSnapshotFromResource(res *userResource) creditSnapshot {
	if res == nil {
		return unknownCreditSnapshot()
	}
	return creditSnapshotFromPoints(res.AvailablePoints, res.TotalChargeablePoints)
}

// creditsAuthIndex 返回账号在面板侧使用的索引：优先 user_id，其次文件名主体。
// [参数] sa：账号凭据；path：物理文件路径。
// [返回] string：账号索引。
// 最近修改时间：2026-12-21；改动原因：TASK-07 让 /credits 条目与面板 auth_index 对齐。
func creditsAuthIndex(sa *storedAuth, path string) string {
	if sa != nil {
		if uid := strings.TrimSpace(sa.UserID); uid != "" {
			return uid
		}
	}
	if path != "" {
		base := path[strings.LastIndexAny(path, "/\\")+1:]
		return strings.TrimSuffix(base, ".json")
	}
	return ""
}

// authExpiresAtRFC3339 把凭据里的令牌到期时间（Unix 秒）格式化为 RFC3339 UTC 文本。
// [参数] sa：账号凭据，可为 nil。
// [返回] string：到期时间 RFC3339，Unix 秒非正数时返回空串。
// 最近修改时间：2026-12-24；改动原因：面板账号卡展示授权到期时间（对齐 workbuddy 卡片）。
func authExpiresAtRFC3339(sa *storedAuth) string {
	if sa == nil || sa.ExpiresAt <= 0 {
		return ""
	}
	return time.Unix(sa.ExpiresAt, 0).UTC().Format(time.RFC3339)
}

// handleCreditsQuery 处理管理接口 /credits：遍历启用账号读取上游积分并写快照，返回逐账号与总积分。
//
// 单账号读取失败记 unknownCredits（-1）并带 error 文本，不中断其他账号；
// 账号索引为空时遍历全部启用账号，指定 auth_index 时只处理该账号。
// [参数] req：管理请求，Query 可带 auth_index 与 track。
// [返回] creditsResponse：逐账号积分与汇总；无法列出账号时返回空条目与 0 汇总。
// 最近修改时间：2026-12-21；改动原因：TASK-07 实现 /credits 管理接口（对照 workbuddy-ai/credits_handler.go:359）。
func handleCreditsQuery(req pluginapi.ManagementRequest) creditsResponse {
	authIndex := ""
	if vals := req.Query[creditsQueryAuthIndexKey]; len(vals) > 0 {
		authIndex = strings.TrimSpace(vals[0])
	}
	files, err := listAuthFiles()
	if err != nil {
		log.Printf("[%s] credits query list auth files failed: %v", providerName, err)
		return creditsResponse{Items: []creditsItem{}, UpdatedAt: creditsNow().UTC().Format(time.RFC3339)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), upstreamTimeout)
	defer cancel()
	items := make([]creditsItem, 0, len(files))
	snaps := make([]creditSnapshot, 0, len(files))
	for _, path := range files {
		sa, loadErr := loadAuthFile(path)
		if loadErr != nil || sa == nil {
			continue
		}
		// 1. 指定 auth_index 时只处理匹配账号。
		if authIndex != "" {
			if creditsAuthIndex(sa, path) != authIndex && authFileNameFor(sa) != authIndex && strings.TrimSuffix(authFileNameFor(sa), ".json") != authIndex {
				continue
			}
		}
		item := creditsItem{
			AuthIndex: creditsAuthIndex(sa, path),
			ExpiresAt: authExpiresAtRFC3339(sa),
			UID:       strings.TrimSpace(sa.UserID),
			Name:      firstNonEmptyString(strings.TrimSpace(sa.Note), shortAuthUID(sa.UserID)),
			File:      authFileNameFor(sa),
			Credits:   unknownCreditSnapshot(),
		}
		// 3. 读取上游积分：成功更新快照与持久化状态，失败记 -1。
		res, fetchErr := fetchUserResource(ctx, sa)
		if fetchErr != nil {
			item.Error = redactErrorMessage(fetchErr.Error())
			log.Printf("[%s] credits query failed for %s: %s", providerName, item.AuthIndex, item.Error)
		} else {
			snap := creditsSnapshotFromResource(res)
			item.Credits = snap
			item.Channel = res.Channel
			item.DailyPointClaim = res.DailyPointClaim
			recordCreditSnapshot(item.AuthIndex, snap)
			markCreditSnapshotDirty(item.AuthIndex, snap)
		}
		items = append(items, item)
		snaps = append(snaps, item.Credits)
	}
	// 4. 汇总：总积分跳过 -1，未知条数单独统计。
	unknown := 0
	for _, snap := range snaps {
		if snap.Available < 0 || snap.Total < 0 || snap.Used < 0 {
			unknown++
		}
	}
	if len(snaps) > 0 {
		flushCreditsSnapshots()
	}
	return creditsResponse{
		Items:        items,
		Total:        totalCredits(snaps),
		UnknownCount: unknown,
		UpdatedAt:    creditsNow().UTC().Format(time.RFC3339),
	}
}
