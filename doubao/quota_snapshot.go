package main

// quota_snapshot.go 把订阅额度持久化到插件自有的 sidecar 文件，作为上游不可达时的回显基线。
//
// 为什么不写进 auth 文件：额度要按周期刷新，改 auth 文件会触发宿主 fsnotify 逐账号整池 reload；
// sidecar 独立落盘，与宿主账号存储解耦，刷新额度不会引起账号池抖动。
//
// 落点与账号目录完全分离：快照文件名叫 cpa-doubao-credits.json，既不以 doubao- 开头，
// 又不在 getAccountsDir 下，listAllAuthFiles 不可能把它当成账号。
//
// 缺失一律按「未知」处理，绝不按 0 解释：0 会被读成「额度已耗尽」，与「查不到」是不同结论。
//
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，额度快照持久化与总积分汇总。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// quotaSnapshotFileName 是额度快照的 sidecar 文件名，落在 <CPA root>/data/ 下。
	//
	// 不能用 doubao- 前缀：账号扫描按 doubao-*.json 判定命名空间，
	// 一旦撞名，快照会被当成一个账号拉进账号池。
	quotaSnapshotFileName = "cpa-doubao-credits.json"

	// quotaSnapshotVersion 是快照结构版本；读到不认识的版本按空快照处理。
	quotaSnapshotVersion = 1

	// quotaSnapshotStaleWindow 是快照的陈旧阈值：距上次抓取超过这个时长就重新打上游。
	//
	// 取 30 分钟是权衡：额度端点有账号闸门排队，刷新太勤会把上游配额与账号在途位占满；
	// 太疏则面板长时间显示旧额度，用户看不出消耗。
	quotaSnapshotStaleWindow = 30 * time.Minute
)

// quotaSnapshotFile 是额度快照的落盘结构。
type quotaSnapshotFile struct {
	Version   int                  `json:"version"`
	UpdatedAt string               `json:"updated_at"`
	Accounts  map[string]quotaInfo `json:"accounts"`
}

// quotaSnapshotStore 是额度快照的内存镜像与载入状态。
type quotaSnapshotStore struct {
	// mu 保护 loaded / loadErr / accounts 三份状态。
	mu sync.RWMutex
	// loaded 标记磁盘快照是否已完成载入（成功或确认无可用数据）。
	//
	// 它表达的是「已完成」而不是「已开始」：读盘遇到真实 IO 错误时保持 false，
	// 让下一次调用重新尝试，而不是把一次瞬时故障固化成永久空快照。
	loaded bool
	// loadErr 记录最近一次载入的真实 IO 错误。
	loadErr error
	// accounts 是内存镜像，键为账号标识。
	accounts map[string]quotaInfo
}

// quotaSnapshots 是全局额度快照存储。
var quotaSnapshots = &quotaSnapshotStore{accounts: map[string]quotaInfo{}}

// quotaSnapshotPathOverride 让用例把快照落点指到临时目录；非空时优先使用。
var quotaSnapshotPathOverride string

// quotaTotalSummary 是可用账号的额度汇总结果。
type quotaTotalSummary struct {
	// Remaining 是已知额度的合计；没有任何已知额度时为 nil（面板显示「—」）。
	Remaining *float64 `json:"remaining"`
	// KnownCount 是参与合计的账号数。
	KnownCount int `json:"known_count"`
	// UnknownCount 是额度未知、未参与合计的账号数。
	UnknownCount int `json:"unknown_count"`
	// StaleCount 是回显上次快照的账号数。
	StaleCount int `json:"stale_count"`
}

// quotaSnapshotPath 返回额度快照 sidecar 的绝对路径。
//
// 落点优先取宿主配置文件所在目录：hostConfigPath 已能定位宿主安装根（生产为 /CLIProxyAPI），
// data 目录就在同一层下。宿主配置读不到时回落到「祖先目录含 plugins」的安装根推导，
// 两者都拿不到才退化为相对路径，由调用方的写盘错误兜底。
// [参数] 无。
// [返回] sidecar 绝对路径。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，快照落点定位。
func quotaSnapshotPath() string {
	// 0. 测试覆盖点优先：单测必须落在临时目录，不能污染仓库或生产安装根。
	if override := strings.TrimSpace(quotaSnapshotPathOverride); override != "" {
		return override
	}
	// 1. 宿主配置文件所在目录是最可靠来源。
	if configPath := hostConfigPath(); configPath != "" {
		return filepath.Join(filepath.Dir(configPath), "data", quotaSnapshotFileName)
	}
	// 2. 回落到安装根推导：宿主挂载 plugins 目录的层级即安装根。
	for _, start := range quotaSnapshotSearchDirs() {
		if root, ok := cliProxyRootFromDir(start); ok {
			return filepath.Join(root, "data", quotaSnapshotFileName)
		}
	}
	return filepath.Join("data", quotaSnapshotFileName)
}

// quotaSnapshotSearchDirs 返回向上查找安装根的候选起点目录。
// [参数] 无。
// [返回] 候选目录列表。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，安装根查找起点。
func quotaSnapshotSearchDirs() []string {
	dirs := make([]string, 0, 2)
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd)
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	return dirs
}

// cliProxyRootFromDir 向上逐级查找含 plugins 子目录的祖先目录。
//
// 判定依据与宿主侧一致：plugins 目录是宿主与插件的交界点，
// 它的父目录即安装根（生产为 /CLIProxyAPI）。
// [参数] dir: 起始目录。
// [返回] 安装根目录与是否找到。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，安装根推导。
func cliProxyRootFromDir(dir string) (string, bool) {
	dir = filepath.Clean(dir)
	for {
		info, err := os.Stat(filepath.Join(dir, "plugins"))
		if err == nil && info.IsDir() && filepath.Dir(dir) != dir {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// ensureQuotaSnapshotsLoaded 在首次访问时把磁盘快照读进内存镜像。
//
// 文件不存在、内容为空、JSON 损坏、版本不认识都按空快照定稿并继续：快照只是回显基线，
// 缺失时下一次刷新会重新填满；若在这里 panic 或阻塞，等于让一个可自愈的数据缺失拖垮面板。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，首次访问时载入磁盘快照。
func ensureQuotaSnapshotsLoaded() {
	// 1. 快路径：已载入过直接返回，避免每次读取都加写锁。
	quotaSnapshots.mu.RLock()
	loaded := quotaSnapshots.loaded
	quotaSnapshots.mu.RUnlock()
	if loaded {
		return
	}
	// 2. 慢路径加写锁并二次确认，防止并发读者各读一次。
	quotaSnapshots.mu.Lock()
	defer quotaSnapshots.mu.Unlock()
	if quotaSnapshots.loaded {
		return
	}
	raw, err := os.ReadFile(quotaSnapshotPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			quotaSnapshots.loaded = true
			quotaSnapshots.loadErr = nil
			return
		}
		quotaSnapshots.loadErr = err
		return
	}
	if len(raw) == 0 {
		quotaSnapshots.loaded = true
		quotaSnapshots.loadErr = nil
		return
	}
	var file quotaSnapshotFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != quotaSnapshotVersion {
		// 损坏或版本不认识的快照按空快照定稿：下一次刷新会覆盖写回正确内容。
		quotaSnapshots.loaded = true
		quotaSnapshots.loadErr = nil
		return
	}
	// 3. 逐条归一化键后装入内存镜像，坏键直接跳过。
	for id, info := range file.Accounts {
		key := strings.TrimSpace(id)
		if key == "" {
			continue
		}
		quotaSnapshots.accounts[key] = info
	}
	quotaSnapshots.loaded = true
	quotaSnapshots.loadErr = nil
}

// quotaSnapshotAll 返回全部快照的副本，供调用方安全遍历而不持锁。
// [参数] 无。
// [返回] 键为账号标识的额度视图副本。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，读取快照全量副本。
func quotaSnapshotAll() map[string]quotaInfo {
	ensureQuotaSnapshotsLoaded()
	quotaSnapshots.mu.RLock()
	defer quotaSnapshots.mu.RUnlock()
	out := make(map[string]quotaInfo, len(quotaSnapshots.accounts))
	for key, info := range quotaSnapshots.accounts {
		out[key] = info
	}
	return out
}

// recordQuotaSnapshot 记录某个账号最近一次成功抓到的额度。
//
// 只记成功值：失败不是额度变化，把失败态写进快照会让「上次成功的额度」永久丢失。
// [参数] info: 成功抓到的额度视图。
// [返回] 无。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，记录成功额度。
func recordQuotaSnapshot(info quotaInfo) {
	key := strings.TrimSpace(info.AuthID)
	if key == "" {
		return
	}
	entry := info
	entry.Error = ""
	entry.Stale = false
	quotaSnapshots.mu.Lock()
	quotaSnapshots.accounts[key] = entry
	quotaSnapshots.mu.Unlock()
}

// persistQuotaSnapshots 把内存镜像合并写回磁盘（唯一临时名 + 原子重命名）。
//
// 写盘前先与磁盘做键级合并：并存的另一个实例刚写进去的账号不会因为本实例镜像里
// 没有它而被抹掉。临时文件名带 pid 与纳秒，避免并发写者互删临时文件。
// [参数] 无。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，合并写盘。
func persistQuotaSnapshots() error {
	ensureQuotaSnapshotsLoaded()
	quotaSnapshots.mu.RLock()
	loadErr := quotaSnapshots.loadErr
	quotaSnapshots.mu.RUnlock()
	if loadErr != nil {
		// 载入失败时不用不完整的镜像覆盖磁盘：磁盘上的旧快照比残缺镜像更可信。
		return fmt.Errorf("载入额度快照失败：%w", loadErr)
	}

	path := quotaSnapshotPath()
	file := quotaSnapshotFile{
		Version:   quotaSnapshotVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:  map[string]quotaInfo{},
	}
	// 1. 读磁盘做键级合并，保留本实例镜像里没有的账号条目。
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		var disk quotaSnapshotFile
		if json.Unmarshal(raw, &disk) == nil && disk.Version == quotaSnapshotVersion {
			for id, info := range disk.Accounts {
				key := strings.TrimSpace(id)
				if key == "" {
					continue
				}
				file.Accounts[key] = info
			}
		}
	}
	// 2. 叠加内存镜像，同键时以内存为准（本轮刷新的值更新）。
	quotaSnapshots.mu.RLock()
	for key, info := range quotaSnapshots.accounts {
		file.Accounts[key] = info
	}
	quotaSnapshots.mu.RUnlock()

	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// 3. 唯一临时名 + 原子重命名：崩溃时不会留下半截文件。
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		// 临时文件清理失败不阻断主流程：它只是残留文件，下一轮会再写新的。
		removeErr := os.Remove(tmp)
		if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			log.Printf("[doubao] 清理额度快照临时文件失败：%v", removeErr)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// 目标目录被并发替换时重试一次。
		tmp2 := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
		if writeErr := os.WriteFile(tmp2, raw, 0o644); writeErr != nil {
			return writeErr
		}
		if renameErr := os.Rename(tmp2, path); renameErr != nil {
			removeErr2 := os.Remove(tmp2)
			if removeErr2 != nil && !errors.Is(removeErr2, os.ErrNotExist) {
				log.Printf("[doubao] 清理额度快照临时文件失败：%v", removeErr2)
			}
			return renameErr
		}
	}
	return nil
}

// quotaSnapshotNeedsRefresh 判断某账号的快照是否需要重新打上游。
//
// 没有快照、上次抓取时刻不可解析、距上次抓取已超过新鲜期，三种情况都要刷新。
// [参数] entry: 快照条目；ok: 快照是否存在。
// [返回] true 表示需要重新抓取。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，新鲜度判定。
func quotaSnapshotNeedsRefresh(entry quotaInfo, ok bool) bool {
	if !ok {
		return true
	}
	fetchedAt := strings.TrimSpace(entry.FetchedAt)
	if fetchedAt == "" {
		return true
	}
	parsed, err := time.Parse(time.RFC3339, fetchedAt)
	if err != nil {
		return true
	}
	return time.Since(parsed) >= quotaSnapshotStaleWindow
}

// parseQuotaAmount 解析额度原文为数值。
//
// 豆包额度是带千分位的字符串（形如 "2,128"），求和前必须剥掉分隔符再解析；
// 带单位、负数、空串与非法文本都按未知处理，不能当 0 计入合计。
// [参数] raw: 额度原文。
// [返回] 解析出的数值与是否可解析。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，千分位额度解析。
func parseQuotaAmount(raw string) (float64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	cleaned := strings.ReplaceAll(trimmed, ",", "")
	value, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

// sumAvailableQuota 汇总可用账号的剩余额度。
//
// 口径与兄弟插件对齐：只统计未停用账号的已知额度，未知不参与求和；
// 全部未知时返回 nil（面板显示「—」），不伪造 0 积分。
// [参数] views: 可用账号的额度视图。
// [返回] 汇总结果。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，总积分汇总口径。
func sumAvailableQuota(views []*quotaInfo) quotaTotalSummary {
	summary := quotaTotalSummary{}
	total := 0.0
	for _, view := range views {
		if view == nil {
			continue
		}
		if view.Stale {
			summary.StaleCount++
		}
		value, ok := parseQuotaAmount(view.RemainingAmount)
		if !ok {
			summary.UnknownCount++
			continue
		}
		total += value
		summary.KnownCount++
	}
	if summary.KnownCount > 0 {
		rounded := float64(int64(total*1000+0.5)) / 1000
		summary.Remaining = &rounded
	}
	return summary
}

// resetQuotaSnapshotsForTest 清空内存镜像并允许重新从磁盘载入，仅供测试使用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:30:00；改动原因：新增，测试隔离。
func resetQuotaSnapshotsForTest() {
	quotaSnapshots.mu.Lock()
	quotaSnapshots.accounts = map[string]quotaInfo{}
	quotaSnapshots.loaded = false
	quotaSnapshots.loadErr = nil
	quotaSnapshots.mu.Unlock()
}
