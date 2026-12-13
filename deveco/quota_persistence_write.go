package main

// quota_persistence_write.go 实现配额快照的写入路径。
//
// 写盘用「唯一临时名 + 原子重命名」。
//
// 最近修改时间：2026-12-13 22:35:00；改动原因：新增，快照写入。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// jsonUnmarshalQuotaSnapshot 解析快照正文。
//
// [参数] raw 快照正文；file 输出结构。
// [返回] error 解析失败原因。
// 最近修改时间：2026-12-13 22:35:00；改动原因：新增，快照解析。
func jsonUnmarshalQuotaSnapshot(raw []byte, file *quotaSnapshotFile) error {
	if err := json.Unmarshal(raw, file); err != nil {
		return fmt.Errorf("quota snapshot: decode: %w", err)
	}
	return nil
}

// quotaSnapshotLookup 读取某账号的快照条目。
//
// [参数] key 凭据索引。
// [返回] 快照条目；ok 为 false 表示没有快照。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，快照读取。
func quotaSnapshotLookup(key string) (quotaSnapshotEntry, bool) {
	ensureQuotaSnapshotLoaded()
	key = strings.TrimSpace(key)
	if key == "" {
		return quotaSnapshotEntry{}, false
	}
	quotaSnapshotMu.RLock()
	defer quotaSnapshotMu.RUnlock()
	entry, ok := quotaSnapshotAccounts[key]
	return entry, ok
}

// recordQuotaSnapshot 记录某账号最近一次成功抓到的配额。
//
// 只记录成功抓到的配额值。
//
// [参数] key 凭据索引；snapshot 配额快照。
// [返回] 无。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，记录成功配额。
func recordQuotaSnapshot(key string, snapshot *quotaSnapshot) {
	key = strings.TrimSpace(key)
	if key == "" || snapshot == nil {
		return
	}
	entry := quotaSnapshotEntry{
		Enabled:       snapshot.Enabled,
		PeriodHours:   snapshot.PeriodHours,
		NextResetTime: snapshot.NextResetTime,
		Pools:         snapshot.Models,
		FetchedAt:     snapshot.FetchedAt.UTC().Format(time.RFC3339),
	}
	quotaSnapshotMu.Lock()
	quotaSnapshotAccounts[key] = entry
	quotaSnapshotMu.Unlock()
}

// persistQuotaSnapshot 把内存镜像合并写回磁盘（唯一临时名 + 原子重命名）。
//
// 写盘前先与磁盘做键级合并，磁盘上多出的账号条目予以保留。
//
// [参数] 无。
// [返回] error 写盘失败原因。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，合并写盘。
func persistQuotaSnapshot() error {
	ensureQuotaSnapshotLoaded()
	path := quotaSnapshotPath()
	file := quotaSnapshotFile{
		Version:   quotaSnapshotVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:  map[string]quotaSnapshotEntry{},
	}
	// 1. 读磁盘做键级合并，保留本实例镜像里没有的账号条目。
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		var disk quotaSnapshotFile
		if jsonUnmarshalQuotaSnapshot(raw, &disk) == nil && disk.Version == quotaSnapshotVersion {
			for id, entry := range disk.Accounts {
				key := strings.TrimSpace(id)
				if key == "" {
					continue
				}
				file.Accounts[key] = entry
			}
		}
	}
	// 2. 叠加内存镜像，同键时以内存为准（本轮刷新的值更新）。
	quotaSnapshotMu.RLock()
	for key, entry := range quotaSnapshotAccounts {
		file.Accounts[key] = entry
	}
	quotaSnapshotMu.RUnlock()

	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("quota snapshot: encode: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("quota snapshot: mkdir: %w", err)
	}
	// 3. 唯一临时名 + 原子重命名：崩溃时不会留下半截文件。
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("quota snapshot: write temp file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		if removeErr := os.Remove(tmp); removeErr != nil {
			logWarn("quota snapshot temp file cleanup failed", map[string]any{
				"path":  tmp,
				"error": truncate(removeErr.Error(), 200),
			})
		}
		return fmt.Errorf("quota snapshot: replace file: %w", err)
	}
	return nil
}

// resetQuotaSnapshotForTest 清空内存镜像并允许重新载入，仅供测试使用。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，测试隔离。
func resetQuotaSnapshotForTest() {
	quotaSnapshotMu.Lock()
	quotaSnapshotAccounts = map[string]quotaSnapshotEntry{}
	quotaSnapshotLoaded = false
	quotaSnapshotMu.Unlock()
}
