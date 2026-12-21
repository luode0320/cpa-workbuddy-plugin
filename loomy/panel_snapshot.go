package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// panelSnapshotName 是面板数据 sidecar 文件名，落在 <CLIProxyAPI root>/data/。
	panelSnapshotName = "loomy-panel-snapshot.json"
	// panelSnapshotVersion 是 sidecar 结构版本；读到不认识的版本按空快照处理。
	panelSnapshotVersion = 1
)

// panelSnapshot 是面板跨重启保留的账号数据快照。
//
// 落盘内容与面板接口回包形状一致（积分概览 + 活动概览），面板进入页面
// 只读这份快照渲染，不触发任何上游调用；手动「刷新」才回源。
type panelSnapshot struct {
	Version    int                    `json:"version"`
	UpdatedAt  time.Time              `json:"updated_at"`
	Points     *pointsOverview        `json:"points,omitempty"`
	Activities *activityOverviewView  `json:"activities,omitempty"`
}

var (
	// panelSnapshotMu 保护内存镜像与载入标记。
	panelSnapshotMu sync.RWMutex
	// panelSnapshotData 是内存镜像。
	panelSnapshotData = &panelSnapshot{Version: panelSnapshotVersion}
	// panelSnapshotLoaded 标记磁盘快照是否已完成载入，避免每次读取都读盘。
	panelSnapshotLoaded bool
	// panelSnapshotPath 是测试可覆盖的快照路径；空串走自动推导。
	panelSnapshotPathOverride string
)

// panelSnapshotPath 返回 sidecar 的绝对路径。
//
// 与 workbuddy 一致，按工作目录与可执行文件目录向上查找含 plugins 的
// CPA 安装根，落在 <root>/data/ 下；都拿不到时退化为相对路径。
//
// [参数] 无。
// [返回] string 快照文件路径。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 面板快照路径推导。
func panelSnapshotPath() string {
	if p := strings.TrimSpace(panelSnapshotPathOverride); p != "" {
		return p
	}
	if root, ok := cliProxyRootFromWorkingDir(); ok {
		return filepath.Join(root, "data", panelSnapshotName)
	}
	if root, ok := cliProxyRootFromExecutable(); ok {
		return filepath.Join(root, "data", panelSnapshotName)
	}
	return filepath.Join("data", panelSnapshotName)
}

// cliProxyRootFromWorkingDir 从工作目录向上查找 CPA 安装根。
//
// [参数] 无。
// [返回] string 安装根；bool 是否找到。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 安装根推导。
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

// cliProxyRootFromExecutable 从可执行文件所在目录向上查找 CPA 安装根。
//
// [参数] 无。
// [返回] string 安装根；bool 是否找到。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 安装根推导。
func cliProxyRootFromExecutable() (string, bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", false
	}
	return cliProxyRootFromDir(filepath.Dir(exe))
}

// cliProxyRootFromDir 自 dir 向上查找首个含 plugins 目录的祖先目录。
//
// [参数] dir 起始目录。
// [返回] string 安装根；bool 是否找到。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 安装根推导。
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

// ensurePanelSnapshotLoaded 首次访问时把磁盘快照读进内存。
//
// 文件不存在、JSON 损坏或版本不认识都按空快照处理并继续，不 panic、不阻塞；
// 真实 IO 错误保持未载入状态，让下一次调用重试。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 面板快照载入。
func ensurePanelSnapshotLoaded() {
	panelSnapshotMu.RLock()
	loaded := panelSnapshotLoaded
	panelSnapshotMu.RUnlock()
	if loaded {
		return
	}
	panelSnapshotMu.Lock()
	defer panelSnapshotMu.Unlock()
	if panelSnapshotLoaded {
		return
	}
	raw, err := os.ReadFile(panelSnapshotPath())
	if err != nil {
		if os.IsNotExist(err) {
			panelSnapshotLoaded = true
		}
		return
	}
	var file panelSnapshot
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != panelSnapshotVersion {
		panelSnapshotLoaded = true
		return
	}
	file.Version = panelSnapshotVersion
	panelSnapshotData = &file
	panelSnapshotLoaded = true
}

// currentPanelSnapshot 返回快照的内存镜像副本。
//
// [参数] 无。
// [返回] panelSnapshot 快照副本。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 面板快照读取。
func currentPanelSnapshot() panelSnapshot {
	ensurePanelSnapshotLoaded()
	panelSnapshotMu.RLock()
	defer panelSnapshotMu.RUnlock()
	if panelSnapshotData == nil {
		return panelSnapshot{Version: panelSnapshotVersion}
	}
	return *panelSnapshotData
}

// recordPanelSnapshot 更新内存快照并原子落盘。
//
// [参数] points 积分概览，nil 表示不改该字段；activities 活动概览，nil 表示不改该字段。
// [返回] 无。写盘失败只记日志，不回滚内存镜像。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 面板快照落盘。
func recordPanelSnapshot(points *pointsOverview, activities *activityOverviewView) {
	ensurePanelSnapshotLoaded()
	panelSnapshotMu.Lock()
	next := panelSnapshot{Version: panelSnapshotVersion, UpdatedAt: time.Now()}
	if panelSnapshotData != nil {
		next.Points = panelSnapshotData.Points
		next.Activities = panelSnapshotData.Activities
	}
	if points != nil {
		cp := *points
		next.Points = &cp
	}
	if activities != nil {
		cp := *activities
		next.Activities = &cp
	}
	panelSnapshotData = &next
	raw, err := json.Marshal(next)
	panelSnapshotMu.Unlock()
	if err != nil {
		logWarn("面板快照序列化失败", map[string]any{"error": err.Error()})
		return
	}
	path := panelSnapshotPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		logWarn("面板快照目录创建失败", map[string]any{"error": err.Error()})
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		logWarn("面板快照写入失败", map[string]any{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		logWarn("面板快照替换失败", map[string]any{"error": err.Error()})
	}
}

// resetPanelSnapshotForTest 清空内存快照与载入标记，供测试隔离使用。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 07:10:00；改动原因：新增 Loomy 面板快照测试隔离。
func resetPanelSnapshotForTest() {
	panelSnapshotMu.Lock()
	panelSnapshotData = &panelSnapshot{Version: panelSnapshotVersion}
	panelSnapshotLoaded = false
	panelSnapshotMu.Unlock()
}
