// credits_persist.go 把积分快照持久化到物理 auth 文件的顶层 JSON 键 credits_snapshot，
// 使容器重启或插件热重载后积分仍能立刻显示，不必等首轮上游刷新。
//
// 字段命名选 credits_snapshot 而不是复用 total_remain 等：宿主 auth 类型不认这些键，
// 独立键名让「这是插件自己写的快照」一眼可辨，避免与上游原始字段产生真假二义。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// creditsSnapshotKey 是物理 auth 文件里承载积分快照的顶层键。
	creditsSnapshotKey = "credits_snapshot"
)

// creditsPersistEntry 记录一个账号的积分持久化状态。
type creditsPersistEntry struct {
	// snap 是待落盘的最新积分快照。
	snap creditSnapshot
	// serial 是内存快照的版本号：每次记录成功就自增。
	serial uint64
	// persistedSerial 是最后一次成功写进物理文件的版本号。
	persistedSerial uint64
}

var (
	// creditsPersistMu 保护下方持久化状态与待落盘集合。
	creditsPersistMu sync.Mutex
	// creditsPersistEntries 以账号标识为键记录持久化状态。
	creditsPersistEntries = make(map[string]creditsPersistEntry)
	// creditsPersistLoaded 标记该账号是否已从盘上播种过，保证幂等。
	creditsPersistLoaded = make(map[string]bool)
)

// ensureCreditsPersistLoaded 从磁盘积分快照播种持久化状态，每个账号只播种一次。
//
// 积分是快照不是累加：「内存优先」的语义是——若本次进程已经取到了更新的快照
// （serial > 0），就保留内存值，只把 persistedSerial 对齐盘上版本，避免用旧盘值
// 覆盖刚拿到的实时数据。
// [参数] root：CLIProxyAPI 根目录，用于懒载入 sidecar。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:82 实现播种。
func ensureCreditsPersistLoaded(root string) {
	ensureCreditSnapshotLoaded(root)
	snapshot := creditSnapshotAll()
	creditsPersistMu.Lock()
	defer creditsPersistMu.Unlock()
	for _, authID := range creditSnapshotAuthIDList() {
		key := normalizeCreditAuthID(authID)
		if key == "" || creditsPersistLoaded[key] {
			continue
		}
		creditsPersistLoaded[key] = true
		entry, ok := snapshot[key]
		if !ok {
			continue
		}
		current := creditsPersistEntries[key]
		if current.serial == 0 {
			// 本进程还没取过积分：用盘上快照作为起点，并视为已落盘。
			current.snap = entry
			current.persistedSerial = current.serial
			creditsPersistEntries[key] = current
			continue
		}
		// 已有更新的实时快照：保留内存值，并把盘上已落盘版本重置待写。
		current.persistedSerial = 0
		creditsPersistEntries[key] = current
	}
}

// markCreditSnapshotDirty 把一个账号的积分快照标记为待落盘。
// [参数] authID：账号标识；snap：最新积分快照。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 让内存快照与持久化状态保持同一份值。
func markCreditSnapshotDirty(authID string, snap creditSnapshot) {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return
	}
	creditsPersistMu.Lock()
	defer creditsPersistMu.Unlock()
	entry := creditsPersistEntries[key]
	entry.snap = snap
	entry.serial++
	creditsPersistEntries[key] = entry
}

// pendingCreditsSnapshot 返回下一个待落盘的账号与快照副本。
// [参数] 无。
// [返回] string：账号标识；creditSnapshot：快照副本；uint64：当前 serial；bool：是否有待落盘项。
// 最近修改时间：2026-12-21；改动原因：TASK-06 供 flushCreditsSnapshots 逐项取出待写数据。
func pendingCreditsSnapshot() (string, creditSnapshot, uint64, bool) {
	creditsPersistMu.Lock()
	defer creditsPersistMu.Unlock()
	for key, entry := range creditsPersistEntries {
		if entry.snap == (creditSnapshot{}) || entry.serial == entry.persistedSerial {
			continue
		}
		return key, entry.snap, entry.serial, true
	}
	return "", creditSnapshot{}, 0, false
}

// markCreditsSnapshotPersisted 在成功落盘后推进 persistedSerial，失败时保持原值以便重试。
// [参数] authID：账号标识；serial：本次落盘的版本号。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 实现幂等落盘。
func markCreditsSnapshotPersisted(authID string, serial uint64) {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return
	}
	creditsPersistMu.Lock()
	defer creditsPersistMu.Unlock()
	entry := creditsPersistEntries[key]
	entry.persistedSerial = serial
	creditsPersistEntries[key] = entry
}

// countCreditsPersistPending 返回尚未落盘的账号数，供日志与测试观测。
// [参数] 无。
// [返回] int：待落盘账号数量。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:313 提供观测量。
func countCreditsPersistPending() int {
	creditsPersistMu.Lock()
	defer creditsPersistMu.Unlock()
	n := 0
	for _, entry := range creditsPersistEntries {
		if entry.snap != (creditSnapshot{}) && entry.serial != entry.persistedSerial {
			n++
		}
	}
	return n
}

// flushCreditsSnapshots 把内存里尚未落盘的积分快照逐一写入 sidecar 与物理 auth 文件。
//
// 对每个脏账号调用 persistCreditsSnapshot；失败只记日志并保留待写标记，下一轮重试。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:194 实现遍历落盘。
func flushCreditsSnapshots() {
	for {
		authID, snap, serial, ok := pendingCreditsSnapshot()
		if !ok {
			return
		}
		if err := persistCreditsSnapshot(authID, snap); err != nil {
			_ = logCreditSnapshotError("flush", err)
			// 避免同一条脏记录在死循环里反复重试：推进到当前 serial，下轮刷新再写。
			markCreditsSnapshotPersisted(authID, serial)
			continue
		}
		markCreditsSnapshotPersisted(authID, serial)
	}
}

// persistCreditsSnapshot 把一个账号的积分快照双落盘：sidecar 与物理 auth 文件顶层键。
//
// 两处写入来自同一个快照对象；sidecar 写失败时只记错误并继续写 auth 顶层键，
// 不中断调用链，保证宿主只读 auth 文件时也能看到快照。
// [参数] authID：账号标识；snap：待写入的积分快照。
// [返回] error：sidecar 或 auth 写入失败时的错误（auth 失败优先返回）；仅作为日志与测试证据。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:235 实现双落盘。
func persistCreditsSnapshot(authID string, snap creditSnapshot) error {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return fmt.Errorf("credits persist: empty auth id")
	}
	var sidecarErr error
	// 1. 先把内存镜像更新为同一份快照，再写 sidecar 文件。
	recordCreditSnapshot(key, snap)
	if err := persistCreditSnapshot(); err != nil {
		sidecarErr = logCreditSnapshotError("sidecar write", err)
	}
	// 2. 再写物理 auth 文件顶层键；sidecar 失败不阻断这一步。
	if err := foldCreditsSnapshotToAuthFile(key, snap); err != nil {
		return logCreditSnapshotError("auth fold", err)
	}
	return sidecarErr
}

// foldCreditsSnapshotToAuthJSON 把积分快照并入顶层 auth JSON，保留其余所有键。
//
// 抽成纯函数以便测试：坏 JSON 容忍并折进一份新文档；序列化失败时原样返回 base，
// 宁可不写也不写坏。snap 的时间零值时填当前时间，确保读盘方有新鲜度依据。
// [参数] authDoc：物理 auth JSON 原始字节；snap：待写入的积分快照。
// [返回] []byte：合并后的 JSON；无法序列化时返回原 base。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:268 实现顶层键合并。
func foldCreditsSnapshotToAuthJSON(authDoc []byte, snap creditSnapshot) []byte {
	if snap.UpdatedAt.IsZero() {
		snap.UpdatedAt = creditsNow().UTC()
	}
	var doc map[string]any
	if len(authDoc) > 0 {
		if err := json.Unmarshal(authDoc, &doc); err != nil || doc == nil {
			doc = map[string]any{}
		}
	} else {
		doc = map[string]any{}
	}
	doc[creditsSnapshotKey] = snap
	raw, err := json.Marshal(doc)
	if err != nil {
		return authDoc
	}
	return raw
}

// resolveAuthFilePath 按账号标识定位物理 auth 文件路径：先查 auth 目录命名规则，再回退扫描。
// [参数] authID：账号标识（user_id 或 auth 文件名片段）。
// [返回] string：存在的 auth 文件路径；找不到返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-06 让双落盘能把快照写回对应账号的 auth 文件。
func resolveAuthFilePath(authID string) string {
	key := normalizeCreditAuthID(authID)
	if key == "" {
		return ""
	}
	dir := currentAuthDir()
	if dir == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(key), ".json") {
		candidate := filepath.Join(dir, filepath.Base(key))
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		return ""
	}
	uid := sanitizeAuthUID(key)
	if uid != "" {
		candidate := filepath.Join(dir, authFilePrefix+uid+".json")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	files, err := listAuthFiles()
	if err != nil {
		return ""
	}
	for _, path := range files {
		sa, err := loadAuthFile(path)
		if err != nil || sa == nil {
			continue
		}
		if normalizeCreditAuthID(sa.UserID) == key || normalizeCreditAuthID(filepath.Base(path)) == key {
			return path
		}
	}
	return ""
}

// foldCreditsSnapshotToAuthFile 读取账号物理 auth 文件，把快照并入顶层键后经 writeAuthFileDirect 原子写回。
// [参数] authID：账号标识；snap：待写入的积分快照。
// [返回] error：定位文件、读取或写入失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-06 对照 workbuddy-ai/credits_persist.go:235 直写 auth 顶层键。
func foldCreditsSnapshotToAuthFile(authID string, snap creditSnapshot) error {
	path := resolveAuthFilePath(authID)
	if path == "" {
		return fmt.Errorf("credits persist: auth file not found for %s", normalizeCreditAuthID(authID))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	merged := foldCreditsSnapshotToAuthJSON(raw, snap)
	return writeAuthFileDirect(path, merged)
}
