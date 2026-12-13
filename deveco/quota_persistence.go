package main

// quota_persistence.go 定义配额快照的落盘结构与落点。
//
// 快照落在宿主凭据目录下的独立 sidecar 文件，不写进账号凭据文件。
//
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，配额快照持久化。

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// quotaSnapshotFileName 是配额快照的 sidecar 文件名。
	quotaSnapshotFileName = ".deveco-provider-quota"

	// quotaSnapshotVersion 是快照结构版本；读到不认识的版本按空快照处理。
	quotaSnapshotVersion = 1
)

// quotaSnapshotEntry 是单个账号在快照里的一条记录。
type quotaSnapshotEntry struct {
	// Enabled 表示上游周期配额是否生效。
	Enabled bool `json:"enabled"`
	// PeriodHours 是配额周期小时数。
	PeriodHours int `json:"period_hours,omitempty"`
	// NextResetTime 是配额重置时间。
	NextResetTime string `json:"next_reset_time,omitempty"`
	// Pools 是折叠后的真实配额池。
	Pools []quotaPool `json:"pools,omitempty"`
	// FetchedAt 是本次抓取时刻，RFC3339 UTC。
	FetchedAt string `json:"fetched_at"`
}

// quotaSnapshotFile 是快照的落盘结构。
type quotaSnapshotFile struct {
	Version   int                           `json:"version"`
	UpdatedAt string                        `json:"updated_at"`
	Accounts  map[string]quotaSnapshotEntry `json:"accounts"`
}

var (
	// quotaSnapshotMu 保护快照的内存镜像。
	quotaSnapshotMu sync.RWMutex
	// quotaSnapshotLoaded 标记内存镜像是否已完成首次载入。
	quotaSnapshotLoaded bool
	// quotaSnapshotAccounts 是快照的内存镜像，键为凭据索引。
	quotaSnapshotAccounts = map[string]quotaSnapshotEntry{}
	// quotaSnapshotPathOverride 覆盖落点路径，仅供测试隔离使用。
	quotaSnapshotPathOverride string
)

// quotaSnapshotPath 返回快照 sidecar 的绝对路径。
//
// 落点取宿主凭据目录：生产只有该目录确认持久化。
// 取不到时退化为相对路径，由写盘错误兜底，不阻断面板读取。
//
// [参数] 无。
// [返回] sidecar 路径。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，快照落点定位。
func quotaSnapshotPath() string {
	if override := strings.TrimSpace(quotaSnapshotPathOverride); override != "" {
		return override
	}
	if dir := authDirForSidecar(); dir != "" {
		return filepath.Join(dir, quotaSnapshotFileName)
	}
	return filepath.Join("data", quotaSnapshotFileName)
}

// authDirForSidecar 返回宿主凭据目录。
//
// [参数] 无。
// [返回] 凭据目录；取不到时为空串。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，快照落点定位。
func authDirForSidecar() string {
	entries, err := hostAuthList()
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if !isDevEcoAuthEntry(entry) {
			continue
		}
		path := strings.TrimSpace(entry.Path)
		if path == "" {
			continue
		}
		dir := filepath.Dir(path)
		if dir == "" || dir == "." {
			continue
		}
		return dir
	}
	return ""
}

// ensureQuotaSnapshotLoaded 在首次访问时把磁盘快照读进内存镜像。
//
// 文件不存在、内容为空、JSON 损坏、版本不认识时按空快照处理。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，首次访问时载入磁盘快照。
func ensureQuotaSnapshotLoaded() {
	quotaSnapshotMu.RLock()
	loaded := quotaSnapshotLoaded
	quotaSnapshotMu.RUnlock()
	if loaded {
		return
	}
	quotaSnapshotMu.Lock()
	defer quotaSnapshotMu.Unlock()
	if quotaSnapshotLoaded {
		return
	}
	quotaSnapshotLoaded = true
	raw, err := os.ReadFile(quotaSnapshotPath())
	if err != nil || len(raw) == 0 {
		return
	}
	var file quotaSnapshotFile
	if err := jsonUnmarshalQuotaSnapshot(raw, &file); err != nil || file.Version != quotaSnapshotVersion {
		return
	}
	for id, entry := range file.Accounts {
		key := strings.TrimSpace(id)
		if key == "" {
			continue
		}
		quotaSnapshotAccounts[key] = entry
	}
}
