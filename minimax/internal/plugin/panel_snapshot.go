package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 本文件把面板的额度与探活结果持久化到插件自有 sidecar，参照 workbuddy 的
// credits_snapshot.go：磁盘是跨重启的唯一真相源，进面板只读内存镜像（其内容
// 启动时从磁盘载入），不再要求用户先手动刷新。
//
// 为什么不写进 auth 文件：额度每小时刷新一次，改 auth 文件会触发宿主 fsnotify
// 逐账号整池 reload；sidecar 独立落盘，与宿主账号存储解耦。
// 快照缺失一律按「未刷新」处理，不伪造 0 积分。
//
// 合并语义：宿主热重载不会调用退役实例的 shutdown，旧实例的后台任务会继续存活
// 并继续写盘。两边数据都来自同一上游，合并时按「取回时刻更新者胜出」取舍，避免
// 旧实例用旧取回时刻的数据覆盖新实例刚取回的数据。

const (
	// defaultPanelSnapshotName 是 sidecar 文件名，落在 <CLIProxyAPI root>/data/。
	defaultPanelSnapshotName = "minimax-panel.json"
	// panelSnapshotVersion 是 sidecar 结构版本；版本不认识时按空快照处理。
	panelSnapshotVersion = 1
	// panelSnapshotInterval 是后台刷新并落盘的周期。
	panelSnapshotInterval = time.Hour
	// panelSnapshotTaskTimeout 限定单次刷新遍历的总时长。
	panelSnapshotTaskTimeout = 5 * time.Minute
	// panelSnapshotListTimeout 限定读取宿主账号清单的等待上限。
	// 清单读取只走宿主内存，秒级即可返回；上限取小值，避免拖住面板响应。
	panelSnapshotListTimeout = 5 * time.Second
)

// panelSnapshotEntry 是单个账号持久化的面板数据。
type panelSnapshotEntry struct {
	Quota *quotaSnapshot `json:"quota,omitempty"`
	Test  *testResult    `json:"test,omitempty"`
}

// panelSnapshotFile 是 sidecar 的落盘结构。
type panelSnapshotFile struct {
	Version   int                           `json:"version"`
	UpdatedAt string                        `json:"updated_at"`
	Accounts  map[string]panelSnapshotEntry `json:"accounts"`
}

// panelSnapshotPath 返回 sidecar 的绝对路径，与 workbuddy 共用根目录推导口径。
// [参数] 无。
// [返回] sidecar 路径；无法定位安装根目录时退化为相对路径。
func panelSnapshotPath() string {
	if root, ok := cliProxyRootFromWorkingDir(); ok {
		return filepath.Join(root, "data", defaultPanelSnapshotName)
	}
	if root, ok := cliProxyRootFromExecutable(); ok {
		return filepath.Join(root, "data", defaultPanelSnapshotName)
	}
	return filepath.Join("data", defaultPanelSnapshotName)
}

// cliProxyRootFromWorkingDir 返回工作目录祖先中第一个含 plugins 目录的目录。
// [参数] 无。
// [返回] CPA 安装根目录与是否找到。
func cliProxyRootFromWorkingDir() (string, bool) {
	wd, err := os.Getwd()
	if err != nil {
		return "", false
	}
	absolute, err := filepath.Abs(wd)
	if err != nil {
		return "", false
	}
	return cliProxyRootFromDir(absolute)
}

// cliProxyRootFromExecutable 从插件可执行文件位置推导安装根目录。
// [参数] 无。
// [返回] CPA 安装根目录与是否找到。
func cliProxyRootFromExecutable() (string, bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", false
	}
	return cliProxyRootFromDir(filepath.Dir(exe))
}

// cliProxyRootFromDir 向上逐级查找含 plugins 目录的祖先目录。
// [参数] dir：起始目录。
// [返回] CPA 安装根目录与是否找到。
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

// readPanelSnapshotEntries 读取磁盘快照里的账号条目。
// 文件不存在、内容为空、JSON 损坏、版本不认识都按空快照处理；真实 IO 错误
// 返回 false 以便下次重试。磁盘 IO 不在锁内完成，避免读盘期间阻塞面板访问。
// [参数] 无。
// [返回] 账号条目集合与是否读到了可用数据。
func readPanelSnapshotEntries() (map[string]panelSnapshotEntry, bool) {
	raw, err := os.ReadFile(panelSnapshotPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, true
		}
		return nil, false
	}
	if len(raw) == 0 {
		return nil, true
	}
	var file panelSnapshotFile
	if json.Unmarshal(raw, &file) != nil || file.Version != panelSnapshotVersion {
		return nil, true
	}
	return file.Accounts, true
}

// ensurePanelCacheLoaded 在首次访问时把磁盘快照灌入内存镜像。
// 磁盘条目与内存条目按取回时刻取新者，避免旧快照覆盖刚刷新的内存值。
// 本函数自行加锁，调用方不得持有 panelCache.mu。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，面板打开时从持久化数据读取。
func ensurePanelCacheLoaded() {
	// 1. 快路径：已载入过直接返回，避免每次读取都读盘。
	panelCache.mu.Lock()
	loaded := panelCache.loaded
	panelCache.mu.Unlock()
	if loaded {
		return
	}
	// 2. 磁盘 IO 在锁外完成。
	entries, ok := readPanelSnapshotEntries()
	if !ok {
		return
	}
	panelCache.mu.Lock()
	defer panelCache.mu.Unlock()
	// 3. 二次确认：并发调用时以先完成者为准。
	if panelCache.loaded {
		return
	}
	for authIndex, entry := range entries {
		if entry.Quota != nil {
			if current, exists := panelCache.quota[authIndex]; !exists || newerQuotaSnapshot(entry.Quota, current) {
				panelCache.quota[authIndex] = entry.Quota
			}
		}
		if entry.Test != nil {
			if current, exists := panelCache.test[authIndex]; !exists || newerTestResult(entry.Test, current) {
				panelCache.test[authIndex] = entry.Test
			}
		}
	}
	panelCache.loaded = true
}

// newerQuotaSnapshot 判断候选额度快照是否比当前快照更新。
// [参数] candidate：候选快照；current：当前快照。
// [返回] true 表示候选的取回时刻不早于当前快照，应当取代它。
func newerQuotaSnapshot(candidate, current *quotaSnapshot) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	return candidate.FetchedAt >= current.FetchedAt
}

// newerTestResult 判断候选探活结果是否比当前结果更新。
// [参数] candidate：候选结果；current：当前结果。
// [返回] true 表示候选的发生时刻不早于当前结果，应当取代它。
func newerTestResult(candidate, current *testResult) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	return candidate.At >= current.At
}

// persistPanelSnapshot 把内存镜像与磁盘按账号键合并后原子写回。
// 合并按取回时刻取新者：磁盘有、内存没有的条目保留下来；两边都有时取更新者，
// 避免多实例并存时用旧数据覆盖新数据。临时名带 pid 与纳秒防止并发写者互删。
// [参数] live：宿主当前仍存在的账号索引集合；为 nil 表示不剔除（调用方拿不到全量清单时）。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-12 01:20:00；改动原因：增加 live 剔除，宿主已删除的账号不再被写回。
func persistPanelSnapshot(live map[string]struct{}) error {
	path := panelSnapshotPath()
	file := panelSnapshotFile{
		Version:   panelSnapshotVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:  map[string]panelSnapshotEntry{},
	}
	// 1. 读磁盘做键级合并，保留本实例内存里没有的账号条目。
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		var disk panelSnapshotFile
		if json.Unmarshal(raw, &disk) == nil && disk.Version == panelSnapshotVersion {
			for authIndex, entry := range disk.Accounts {
				// 1. 宿主已删除的账号不再保留：否则退役实例仍持有该键，
				//    合并时会把已删账号写回磁盘。
				if live != nil {
					if _, ok := live[authIndex]; !ok {
						continue
					}
				}
				file.Accounts[authIndex] = entry
			}
		}
	}
	// 2. 叠加内存镜像，缩短持锁时间；同键时只保留取回更新的一方。
	panelCache.mu.Lock()
	for authIndex, quota := range panelCache.quota {
		if live != nil {
			if _, ok := live[authIndex]; !ok {
				continue
			}
		}
		entry := file.Accounts[authIndex]
		if newerQuotaSnapshot(quota, entry.Quota) {
			entry.Quota = quota
		}
		file.Accounts[authIndex] = entry
	}
	for authIndex, test := range panelCache.test {
		if live != nil {
			if _, ok := live[authIndex]; !ok {
				continue
			}
		}
		entry := file.Accounts[authIndex]
		if newerTestResult(test, entry.Test) {
			entry.Test = test
		}
		file.Accounts[authIndex] = entry
	}
	panelCache.mu.Unlock()
	return writePanelSnapshotFile(path, file)
}

// writePanelSnapshotFile 把快照内容原子写回磁盘。
// 唯一临时名 + 原子重命名：避免并发写者互删临时文件，也避免崩溃时留下半截文件。
// [参数] path：sidecar 路径；file：待写入的快照内容。
// [返回] 写盘错误；成功返回 nil。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，刷新与删除共用同一套原子写。
func writePanelSnapshotFile(path string, file panelSnapshotFile) error {
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		tmp2 := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
		if werr := os.WriteFile(tmp2, raw, 0o644); werr != nil {
			return werr
		}
		if rerr := os.Rename(tmp2, path); rerr != nil {
			_ = os.Remove(tmp2)
			return rerr
		}
	}
	return nil
}

// deletePanelSnapshotEntry 从落盘快照中移除一个账号，避免删除后数据残留。
// 删除场景不走键级合并（合并会把磁盘旧条目保留回来），直接读改写。
// [参数] authIndex：宿主账号索引。
// [返回] 删除错误；文件不存在或无需删除时返回 nil。
// 最近修改时间：2026-12-12 00:40:00；改动原因：新增，删除账号时同步清理持久化快照。
func deletePanelSnapshotEntry(authIndex string) error {
	path := panelSnapshotPath()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var file panelSnapshotFile
	if json.Unmarshal(raw, &file) != nil || file.Version != panelSnapshotVersion {
		return nil
	}
	if _, ok := file.Accounts[authIndex]; !ok {
		return nil
	}
	delete(file.Accounts, authIndex)
	return writePanelSnapshotFile(path, file)
}

// startPanelSnapshotTask 启动面板数据的后台刷新与落盘任务。
// [参数] stop：退出通知通道；done：任务退出后关闭的通道。
// [返回] 无。
func (m *Manager) startPanelSnapshotTask(stop, done chan struct{}) {
	go func() {
		defer close(done)
		// 1. 启动时立即刷新一次，让面板首次打开就有数据。
		m.safePanelSnapshotRun()
		ticker := time.NewTicker(panelSnapshotInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				m.safePanelSnapshotRun()
			}
		}
	}()
}

// safePanelSnapshotRun 单次刷新统一捕获 panic，避免后台任务拖垮宿主进程。
// [参数] 无。
// [返回] 无。
func (m *Manager) safePanelSnapshotRun() {
	defer func() {
		if r := recover(); r != nil && m.bridge != nil {
			_ = m.bridge.Log("error", "panel snapshot task panicked", nil)
		}
	}()
	m.runPanelSnapshotTask()
}

// closePanelSnapshotTask 停止快照任务并返回其 done 通道供调用方等待。
// [参数] 无。
// [返回] done 通道；未运行时返回 nil。
func (m *Manager) closePanelSnapshotTask() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshotStop == nil {
		return nil
	}
	done := m.snapshotDone
	close(m.snapshotStop)
	m.snapshotStop, m.snapshotDone = nil, nil
	return done
}

// runPanelSnapshotTask 刷新全部账号的额度快照并落盘。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:20:00；改动原因：新增实例守卫，避免热重载后旧实例继续写盘。
func (m *Manager) runPanelSnapshotTask() {
	// 1. 已被新实例取代时退出本轮：宿主热重载不调用 plugin_shutdown，
	//    旧实例的 goroutine 会一直跑到进程结束，多代实例同时写盘会互相覆盖。
	if retireIfSuperseded("panel snapshot loop") {
		return
	}
	ctx, cancel := context.WithTimeout(m.workContext(), panelSnapshotTaskTimeout)
	defer cancel()
	entries, err := m.minimaxAuthEntries(ctx)
	if err != nil {
		debugTrace("panel snapshot list failed err=%v", err)
		return
	}
	live := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		live[entry.AuthIndex] = struct{}{}
	}
	for _, entry := range entries {
		// 1. 任务被取消时停止遍历，不继续打上游；已取回的部分仍要落盘，
		// 否则账号数增长到单轮超时后，快照会长期写不进磁盘。
		if ctx.Err() != nil {
			debugTrace("panel snapshot canceled err=%v", ctx.Err())
			break
		}
		if err := m.refreshQuota(ctx, entry); err != nil {
			debugTrace("panel snapshot refresh failed index=%s err=%v", entry.AuthIndex, err)
		}
	}
	// 2. 落盘时按宿主当前账号清单剔除已删除的账号。
	if err := persistPanelSnapshot(live); err != nil {
		debugTrace("panel snapshot persist failed err=%v", err)
	}
}

// resetPanelCacheForTest 清空内存镜像并允许重新从磁盘载入，仅供测试使用。
// [参数] 无。
// [返回] 无。
func resetPanelCacheForTest() {
	panelCache.mu.Lock()
	panelCache.quota = map[string]*quotaSnapshot{}
	panelCache.test = map[string]*testResult{}
	panelCache.working = map[string]struct{}{}
	panelCache.loaded = false
	panelCache.mu.Unlock()
}
