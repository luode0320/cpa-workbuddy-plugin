// credits_snapshot.go 提供账号积分快照的内存结构、sidecar 文件路径与内存读写能力。
//
// 快照缺失或上游失败一律按「未知」处理（unknownCredits = -1），绝不按 0 解释：
// 0 分会把「没数据」当成「没钱」，导致总积分虚低或误判账号状态。
package main

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// creditsSnapshotName 是积分快照 sidecar 文件名，落在 <root>/data/ 下。
	creditsSnapshotName = providerName + "-credits.json"
	// creditsSnapshotVersion 是 sidecar 结构版本，版本不认识时按空快照处理。
	creditsSnapshotVersion = 1
	// unknownCredits 表示积分未知，不参与总积分累加。
	unknownCredits int64 = -1
	// creditsDataDirMode 是 sidecar 数据目录的权限。
	creditsDataDirMode = 0o755
	// creditsSnapshotFileMode 是 sidecar 文件的权限。
	creditsSnapshotFileMode = 0o644
)

// creditSnapshot 是单个账号的积分快照，字段映射按 DEC-08。
type creditSnapshot struct {
	// Total 是总积分，取上游 total_chargeable_points，缺失时回退 available。
	Total int64 `json:"total"`
	// Available 是可用积分，取上游 available_points。
	Available int64 `json:"available"`
	// Used 是已用积分，取 total - available，缺失或为负时记 unknownCredits。
	Used int64 `json:"used"`
	// UpdatedAt 是快照更新时间（UTC）。
	UpdatedAt time.Time `json:"updated_at"`
}

// creditSnapshotFile 是 sidecar 文件的落盘结构。
type creditSnapshotFile struct {
	// Version 是 sidecar 结构版本。
	Version int `json:"version"`
	// UpdatedAt 是整份 sidecar 最后一次落盘时间（UTC）。
	UpdatedAt time.Time `json:"updated_at"`
	// Accounts 是以账号标识为键的积分快照。
	Accounts map[string]creditSnapshot `json:"accounts"`
}

var (
	// creditsMu 保护下方内存状态，供并发读取与写入互斥。
	creditsMu sync.RWMutex
	// creditsData 是内存中的积分快照镜像，键为账号标识。
	creditsData = map[string]creditSnapshot{}
	// creditsLoaded 标记 sidecar 是否已从磁盘载入（成功或确认无可用数据）。
	creditsLoaded bool
	// creditsLoadErr 记录最近一次载入的真实 IO 错误，供落盘前判断能否安全覆盖磁盘。
	creditsLoadErr error
	// creditsRoot 是最近一次载入或落盘使用的根目录，空串时按进程工作目录推导。
	creditsRoot = ""
	// creditsNow 是快照时间来源，可在测试中替换以锁定时间断言。
	creditsNow = time.Now
)

// unknownCreditSnapshot 返回一份所有数值均为未知的积分快照。
// [参数] 无。
// [返回] creditSnapshot：total、available、used 均等于 unknownCredits 的快照。
// 最近修改时间：2026-12-21；改动原因：TASK-06 统一未知积分取值，避免散落 -1 字面。
func unknownCreditSnapshot() creditSnapshot {
	return creditSnapshot{
		Total:     unknownCredits,
		Available: unknownCredits,
		Used:      unknownCredits,
		UpdatedAt: creditsNow().UTC(),
	}
}

// creditSnapshotFromPoints 按 DEC-08 把上游积分字段映射为快照。
//
// available 取 available_points；total 取 total_chargeable_points，缺失（<= 0）
// 时回退 available；used 取 total - available，缺失或为负时记 unknownCredits。
// 任一分值缺失时对应字段记 unknownCredits，绝不当作 0。
// [参数] availablePoints：上游 available_points，缺失传 nil；totalChargeable：上游 total_chargeable_points，缺失传 nil。
// [返回] creditSnapshot：映射后的积分快照。
// 最近修改时间：2026-12-21；改动原因：TASK-06 实现 DEC-08 的字段映射与未知值判定。
func creditSnapshotFromPoints(availablePoints, totalChargeable *int64) creditSnapshot {
	snap := creditSnapshot{
		Total:     unknownCredits,
		Available: unknownCredits,
		Used:      unknownCredits,
		UpdatedAt: creditsNow().UTC(),
	}
	if availablePoints != nil && *availablePoints >= 0 {
		snap.Available = *availablePoints
	}
	if totalChargeable != nil && *totalChargeable > 0 {
		snap.Total = *totalChargeable
	} else if snap.Available >= 0 {
		snap.Total = snap.Available
	}
	if snap.Total >= 0 && snap.Available >= 0 {
		used := snap.Total - snap.Available
		if used >= 0 {
			snap.Used = used
		}
	}
	return snap
}

// creditSnapshotPath 返回 sidecar 文件的落盘路径，并在目录不存在时创建数据目录。
// [参数] root：CLIProxyAPI 根目录；空串时按进程工作目录推导。
// [返回] string：<root>/data/<providerName>-credits.json 形态的路径。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_snapshot.go:138 建立 sidecar 路径规则。
func creditSnapshotPath(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		}
	}
	path := filepath.Join(root, "data", creditsSnapshotName)
	_ = os.MkdirAll(filepath.Dir(path), creditsDataDirMode)
	return path
}

// currentCreditsRoot 返回最近一次载入或落盘使用的根目录。
// [参数] 无。
// [返回] string：根目录，尚未设置时返回空串（由 creditSnapshotPath 回退工作目录）。
// 最近修改时间：2026-12-21；改动原因：TASK-06 让 persistCreditSnapshot 与 flushCreditsSnapshots 复用同一根目录。
func currentCreditsRoot() string {
	creditsMu.RLock()
	defer creditsMu.RUnlock()
	return creditsRoot
}

// setCreditsRoot 记录后续 sidecar 读写使用的根目录。
// [参数] root：CLIProxyAPI 根目录，空串忽略。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 支持宿主根目录在懒载入时传入。
func setCreditsRoot(root string) {
	root = strings.TrimSpace(root)
	if root == "" {
		return
	}
	creditsMu.Lock()
	creditsRoot = root
	creditsMu.Unlock()
}

// ensureCreditSnapshotLoaded 在首次访问时把 sidecar 快照读进内存。
//
// 文件不存在、内容为空、JSON 损坏、版本不认识均按「磁盘无可用的数据」定稿为空快照并
// 继续；真实 IO 错误保持未载入并记录错误，交给下一次调用重试。
// [参数] root：CLIProxyAPI 根目录；空串时沿用已记录的根目录，都没有时按工作目录推导。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_snapshot.go:159 实现懒载入，
// 并保证空根目录的懒载入不会覆盖调用方已记录的内存镜像。
func ensureCreditSnapshotLoaded(root string) {
	root = strings.TrimSpace(root)
	// 1. 快路径：已载入且根目录未变化时直接返回，避免每次读取都加写锁。
	creditsMu.RLock()
	loaded := creditsLoaded
	loadedRoot := creditsRoot
	hasMemory := len(creditsData) > 0
	creditsMu.RUnlock()
	if loaded && (root == "" || root == loadedRoot) {
		return
	}
	if root == "" {
		root = loadedRoot
	}
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		}
	}
	// 2. 慢路径加写锁并二次确认，防止并发读者各读一次。
	creditsMu.Lock()
	defer creditsMu.Unlock()
	if creditsLoaded && creditsRoot == root {
		return
	}
	// 3. 空根目录的懒载入只用于补齐磁盘条目：内存里已有数据时绝不重置镜像。
	if root == "" && hasMemory {
		creditsLoaded = true
		creditsLoadErr = nil
		return
	}
	creditsRoot = root
	// 4. 读盘。只有拿到确定结论才置位，真实 IO 错误保持 false 以便下次重试。
	raw, err := os.ReadFile(creditSnapshotPath(root))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if !hasMemory {
				creditsData = map[string]creditSnapshot{}
			}
			creditsLoaded = true
			creditsLoadErr = nil
			return
		}
		creditsLoadErr = err
		return
	}
	if len(raw) == 0 {
		if !hasMemory {
			creditsData = map[string]creditSnapshot{}
		}
		creditsLoaded = true
		creditsLoadErr = nil
		return
	}
	var file creditSnapshotFile
	if err := json.Unmarshal(raw, &file); err != nil {
		if !hasMemory {
			creditsData = map[string]creditSnapshot{}
		}
		creditsLoaded = true
		creditsLoadErr = nil
		return
	}
	if file.Version != creditsSnapshotVersion {
		if !hasMemory {
			creditsData = map[string]creditSnapshot{}
		}
		creditsLoaded = true
		creditsLoadErr = nil
		return
	}
	// 5. 逐条归一化键后装入内存镜像：内存里已有同键时保留内存值，避免旧盘值倒灌。
	for id, entry := range file.Accounts {
		key := normalizeCreditAuthID(id)
		if key == "" {
			continue
		}
		if _, exists := creditsData[key]; exists {
			continue
		}
		creditsData[key] = entry
	}
	creditsLoaded = true
	creditsLoadErr = nil
}

// normalizeCreditAuthID 归一化账号标识键，去除首尾空白与路径分隔符。
// [参数] authID：账号标识。
// [返回] string：归一化后的键，空或非法时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-06 统一快照读写键。
func normalizeCreditAuthID(authID string) string {
	authID = strings.TrimSpace(authID)
	authID = strings.ReplaceAll(authID, `\\`, "/")
	authID = strings.Trim(authID, "/")
	if authID == "" || authID == "." || authID == ".." {
		return ""
	}
	return authID
}

// creditSnapshotGet 读取单个账号的积分快照。
// [参数] authID：账号标识（auth.ID、user_id 等任一形态）。
// [返回] creditSnapshot：快照副本；bool：是否存在。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_snapshot.go:225 提供读取入口。
func creditSnapshotGet(authID string) (creditSnapshot, bool) {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return creditSnapshot{}, false
	}
	creditsMu.RLock()
	entry, ok := creditsData[key]
	loaded := creditsLoaded
	loadedRoot := creditsRoot
	creditsMu.RUnlock()
	if !loaded {
		ensureCreditSnapshotLoaded(loadedRoot)
		creditsMu.RLock()
		entry, ok = creditsData[key]
		creditsMu.RUnlock()
	}
	return entry, ok
}

// creditSnapshotAll 返回内存中全部积分快照的副本。
// [参数] 无。
// [返回] map[string]creditSnapshot：键为归一化账号标识的快照副本。
// 最近修改时间：2026-12-21；改动原因：TASK-06 供汇总与落盘读取整表。
func creditSnapshotAll() map[string]creditSnapshot {
	creditsMu.RLock()
	loaded := creditsLoaded
	loadedRoot := creditsRoot
	creditsMu.RUnlock()
	if !loaded {
		ensureCreditSnapshotLoaded(loadedRoot)
	}
	creditsMu.RLock()
	defer creditsMu.RUnlock()
	out := make(map[string]creditSnapshot, len(creditsData))
	for key, entry := range creditsData {
		out[key] = entry
	}
	return out
}

// creditSnapshotAuthIDList 返回当前有快照的账号标识列表。
// [参数] 无。
// [返回] []string：账号标识列表（顺序不保证）。
// 最近修改时间：2026-12-21；改动原因：TASK-06 供 credits_persist.go 的 ensureCreditsPersistLoaded 预载。
func creditSnapshotAuthIDList() []string {
	all := creditSnapshotAll()
	ids := make([]string, 0, len(all))
	for key := range all {
		ids = append(ids, key)
	}
	return ids
}

// recordCreditSnapshot 把单个账号的最新积分写进内存镜像（只写内存，不落盘）。
//
// 账号标识为空时不写，避免用无效键污染镜像；snap 用值传递，zero 快照也允许记录。
// [参数] authID：账号标识；snap：本次拉到的积分快照。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_snapshot.go:264 建立内存写入入口。
func recordCreditSnapshot(authID string, snap creditSnapshot) {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return
	}
	if snap.UpdatedAt.IsZero() {
		snap.UpdatedAt = creditsNow().UTC()
	}
	creditsMu.Lock()
	creditsData[key] = snap
	creditsMu.Unlock()
}

// currentCreditsLoadErr 读取最近一次载入的真实 IO 错误。
// [参数] 无。
// [返回] error：载入失败时的错误；无错误时返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-06 供落盘前判断能否安全覆盖磁盘。
func currentCreditsLoadErr() error {
	creditsMu.RLock()
	defer creditsMu.RUnlock()
	return creditsLoadErr
}

// persistCreditSnapshot 把内存镜像合并写盘到 sidecar 文件（唯一临时文件 + 原子重命名）。
//
// 写盘前先读磁盘做键级合并：磁盘有、内存没有的条目保留下来，把整文件覆盖降级为
// 合并覆盖；载入遇到真实 IO 错误时重试一次，仍失败则放弃本次落盘，避免用不完整
// 内存镜像覆盖磁盘。
// [参数] 无。
// [返回] error：写盘错误；成功返回 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_snapshot.go:313 实现 sidecar 原子落盘。
func persistCreditSnapshot() error {
	root := currentCreditsRoot()
	ensureCreditSnapshotLoaded(root)
	if err := currentCreditsLoadErr(); err != nil {
		ensureCreditSnapshotLoaded(root)
		if err := currentCreditsLoadErr(); err != nil {
			return err
		}
	}
	raw, err := marshalCreditSnapshotFile()
	if err != nil {
		return err
	}
	return writeCreditsFileAtomic(creditSnapshotPath(currentCreditsRoot()), raw)
}

// marshalCreditSnapshotFile 组装 sidecar 落盘内容：磁盘条目保留、内存镜像叠加覆盖。
// [参数] 无。
// [返回] []byte：JSON 字节；error：序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-06 抽成独立步骤便于测试验证合并语义。
func marshalCreditSnapshotFile() ([]byte, error) {
	path := creditSnapshotPath(currentCreditsRoot())
	file := creditSnapshotFile{
		Version:   creditsSnapshotVersion,
		UpdatedAt: creditsNow().UTC(),
		Accounts:  make(map[string]creditSnapshot),
	}
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		var disk creditSnapshotFile
		if err := json.Unmarshal(raw, &disk); err == nil && disk.Version == creditsSnapshotVersion {
			for id, entry := range disk.Accounts {
				key := normalizeCreditAuthID(id)
				if key == "" {
					continue
				}
				file.Accounts[key] = entry
			}
		}
	}
	creditsMu.RLock()
	for key, entry := range creditsData {
		file.Accounts[key] = entry
	}
	creditsMu.RUnlock()
	return json.MarshalIndent(file, "", "  ")
}

// writeCreditsFileAtomic 以唯一临时文件加原子重命名写入 sidecar 文件。
// [参数] path：目标文件路径；raw：完整文件字节。
// [返回] error：创建目录、写临时文件或重命名失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-06 避免多个写者共用固定临时名互删。
func writeCreditsFileAtomic(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), creditsDataDirMode); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), "."+providerName+"-credits-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, creditsSnapshotFileMode); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// resetCreditsSnapshotForTest 清空内存镜像并允许重新从磁盘载入。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 供测试隔离上一条用例状态。
func resetCreditsSnapshotForTest() {
	creditsMu.Lock()
	creditsData = map[string]creditSnapshot{}
	creditsLoaded = false
	creditsLoadErr = nil
	creditsRoot = ""
	creditsMu.Unlock()
}

// logCreditSnapshotError 记录快照读写错误并保留错误对象，避免错误路径静默吞掉。
// [参数] action：操作描述；err：错误。
// [返回] error：原样返回 err，便于调用方继续返回。
// 最近修改时间：2026-12-21；改动原因：TASK-06 统一错误日志格式，且不输出任何凭据内容。
func logCreditSnapshotError(action string, err error) error {
	if err == nil {
		return nil
	}
	log.Printf("[%s] credits snapshot %s failed: %v", providerName, action, err)
	return err
}
