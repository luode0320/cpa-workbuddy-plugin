// failover_state.go 把「账号级永久封禁」这件事落到插件自有的 sidecar 文件，
// 作为跨重启、跨宿主回写的唯一持久化来源。
//
// 语义收窄（2026-12-13 退役写盘禁用）：本文件原先承载「账号被本插件禁用」的
// 路由排除真相源，那条链路（写盘 disabled:true + 10 分钟一轮的禁用探活）已整体
// 退役。现在只剩一种状态需要持久化——上游 11140 账号级永久封禁：凭据已被上游
// 封死，换模型、等冷却、重新登录都不会恢复。永久封禁是硬事实，重启丢失会让被封
// 账号复活并反复消耗上游额度，因此必须落盘。
//
// 落盘位置：`<CPA root>/data/workbuddy-failover.json`，与 usage feed 同级。
// 读取一律容错：文件缺失、JSON 损坏、版本不认识都按空状态处理并继续。
// 状态丢失只会让账号重新接流量（比整池卡死更可接受），绝不能因读取失败
// 让插件 panic 或拒绝服务。
//
// 存量清理：退役前该文件里的条目是「写盘禁用」记录（顶层带 disabled:true）。
// 载入时一律丢弃——那条链路已经不存在，保留它会让路由排除凭空多出一层无法解释
// 的判据，也会让面板显示一个早已失效的「失败禁用」状态。只保留永久封禁条目。
//
// 与积分快照刻意分成两个文件：`workbuddy-credits.json` 是高频写（每轮刷新整份
// 原子替换），若与低频故障态共用一个文件，高频替换会把封禁状态冲掉。
//
// 最近修改时间：2026-12-13；改动原因：退役写盘禁用后语义收窄为永久封禁记录。
package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// failoverStateFileName 是 sidecar 文件名，落在 <CPA root>/data/。
	failoverStateFileName = "workbuddy-failover.json"

	// failoverStateVersion 是 sidecar 结构版本。读到不认识的版本按空状态处理：
	// 旧插件读新文件时宁可当作没有数据，也不要按错误 schema 解释禁用状态。
	failoverStateVersion = 1
)

// failoverStateEntry 是单个账号在 sidecar 里的状态。
type failoverStateEntry struct {
	// Permanent 表示该账号被上游 11140 账号级永久封禁，路由必须跳过它。
	// 退役前这里存的是「写盘禁用」标记（顶层键 disabled），现存条目不再识别。
	Permanent bool `json:"permanent,omitempty"`
	// Model 是触发封禁的上游模型名，供面板与人工诊断。
	Model string `json:"model,omitempty"`
	// At 是封禁写入时刻，供面板与人工诊断。
	At string `json:"at,omitempty"`
}

// failoverStateFile 是 sidecar 的顶层结构。
type failoverStateFile struct {
	Version   int                           `json:"version"`
	UpdatedAt string                        `json:"updated_at"`
	Accounts  map[string]failoverStateEntry `json:"accounts"`
}

var (
	// failoverStateMu 保护 sidecar 的内存镜像与落盘互斥。
	failoverStateMu sync.Mutex
	// failoverStateAccounts 是 sidecar 的内存镜像，键为归一化账号标识。
	// 首次访问时从磁盘载入；每次写操作同步落盘。
	failoverStateAccounts = make(map[string]failoverStateEntry)
	// failoverStateLoaded 标记内存镜像是否已从磁盘载入过。
	failoverStateLoaded bool
	// failoverStatePathOverride 覆盖 sidecar 路径，仅供测试隔离使用。
	// 为空时走 failoverStatePath 的自动推导。
	failoverStatePathOverride string
	// failoverStateRetiredDropped 记录本次载入时丢弃的退役条目数。
	// 丢弃只发生在内存镜像层，磁盘文件里的旧条目要由
	// cleanupRetiredFailoverStateEntries 显式重写才会真正消失。
	failoverStateRetiredDropped int
)

// failoverStatePath 返回 sidecar 的落盘路径。
// [参数] 无。
// [返回] 绝对路径；根目录推导失败时返回相对路径，由写盘错误兜底。
// 最近修改时间：2026-10-27；改动原因：新增。
func failoverStatePath() string {
	if override := strings.TrimSpace(failoverStatePathOverride); override != "" {
		return override
	}
	// 1. 优先按工作目录推导安装根，插件运行时这是最可靠的来源。
	if root, ok := cliProxyRootFromWorkingDir(); ok {
		return filepath.Join(root, "data", failoverStateFileName)
	}
	// 2. 回落到可执行文件所在目录。
	if root, ok := cliProxyRootFromExecutable(); ok {
		return filepath.Join(root, "data", failoverStateFileName)
	}
	// 3. 都拿不到时用相对路径，由调用方的写盘错误兜底。
	return filepath.Join("data", failoverStateFileName)
}

// ensureFailoverStateLoadedLocked 在首次访问时把磁盘状态读进内存。
// 读失败、文件不存在、JSON 损坏、版本不认识一律按空状态处理并继续。
// 调用方必须持有 failoverStateMu。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-10-27；改动原因：新增。
// 最近修改时间：2026-12-13；改动原因：载入时丢弃退役前的「写盘禁用」存量条目。
func ensureFailoverStateLoadedLocked() {
	if failoverStateLoaded {
		return
	}
	failoverStateLoaded = true
	raw, err := os.ReadFile(failoverStatePath())
	if err != nil {
		return
	}
	var doc failoverStateFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return
	}
	if doc.Version != failoverStateVersion {
		return
	}
	dropped := 0
	for id, entry := range doc.Accounts {
		key := normalizeFailoverStateKey(id)
		if key == "" {
			continue
		}
		// 存量清理（2026-12-13）：退役前的条目记录的是「写盘禁用」，顶层键是
		// disabled:true。那条链路已经整体退役，继续认它等于凭空多出一层无法
		// 解释的路由排除，也会让面板显示一个早已失效的「失败禁用」状态。
		// 只有 permanent 条目是仍然有效的硬事实，予以保留。
		if !entry.Permanent {
			dropped++
			continue
		}
		failoverStateAccounts[key] = entry
	}
	failoverStateRetiredDropped = dropped
	if dropped > 0 {
		log.Printf("[workbuddy] failover sidecar cleanup: dropped %d retired disable entries", dropped)
	}
}

// cleanupRetiredFailoverStateEntries 把退役前的「写盘禁用」存量条目从 sidecar
// 文件里物理删除。
//
// 为什么必须真正改盘：载入时只在内存镜像里丢弃条目，磁盘文件里的旧条目仍然
// 留着。它们对应的账号要么已不存在、要么早已恢复可用，留着只会让 sidecar
// 继续背着一份早已失效的「禁用账本」，人工排查时也会误以为还有号在禁用态。
//
// 写盘时机刻意与载入分开：ensureFailoverStateLoadedLocked 在持有
// failoverStateMu 时被调用，磁盘 IO 必须在锁外做，否则会把 sidecar 锁的
// 持有时间拖到一次完整文件写上。
//
// [参数] 无。
// [返回] 被物理清除的条目数；没有退役条目时返回 0 且不写盘。
// 最近修改时间：2026-12-13；改动原因：新增，把启动清理从内存过滤升级为落盘清理。
func cleanupRetiredFailoverStateEntries() int {
	failoverStateMu.Lock()
	ensureFailoverStateLoadedLocked()
	dropped := failoverStateRetiredDropped
	failoverStateMu.Unlock()
	if dropped == 0 {
		return 0
	}
	// persistFailoverState 按当前内存镜像整份重写：退役条目已不在镜像里，
	// 写回的文件自然只剩 permanent 条目。
	if err := persistFailoverState(); err != nil {
		log.Printf("[workbuddy] failover sidecar cleanup persist failed: %v", err)
		return 0
	}
	return dropped
}

// normalizeFailoverStateKey 把账号标识归一化成 sidecar 的键。
// 与冷却机制共用 normalizeFailoverKey，保证两套判据对同一账号得到同一个键。
//
// 令牌形态被显式拒绝：sidecar 是落盘文件，凭据明文不该出现在那里（口径见
// account_key.go）。拿不到稳定键时返回空串，调用方据此放弃该次读写。
//
// [参数] authID：账号标识（可为文件名、UID、auth_index 任一形态）。
// [返回] 归一化后的键；输入为空或疑似令牌时返回空串。
// 最近修改时间：2026-10-27；改动原因：新增。
// 最近修改时间：2026-12-13；改动原因：令牌形态不再允许入键。
func normalizeFailoverStateKey(authID string) string {
	key := normalizeFailoverKey(authID)
	if key == "" {
		key = strings.TrimSpace(strings.ToLower(authID))
	}
	if !accountKeyAllowed(key) {
		return ""
	}
	return key
}

// failoverStateGet 读取账号的 sidecar 状态。
// [参数] authID：账号标识。
// [返回] 状态条目与是否存在。
// 最近修改时间：2026-10-27；改动原因：新增。
func failoverStateGet(authID string) (failoverStateEntry, bool) {
	key := normalizeFailoverStateKey(authID)
	if key == "" {
		return failoverStateEntry{}, false
	}
	failoverStateMu.Lock()
	defer failoverStateMu.Unlock()
	ensureFailoverStateLoadedLocked()
	entry, ok := failoverStateAccounts[key]
	return entry, ok
}

// failoverStateIsPermanent 判定账号是否被上游账号级永久封禁。
//
// 这是 sidecar 唯一参与路由判据的状态：11140 表示凭据已被上游封死，
// 换模型、等冷却、重新登录都不会恢复，路由必须跳过它。
//
// 与退役前的 failoverStateIsDisabled 的差别：后者判的是「本插件写盘禁用」，
// 那条链路已随禁用探活整体退役，语义不复存在。
//
// [参数] authID：账号标识。
// [返回] true 表示该账号被永久封禁，路由必须跳过。
// 最近修改时间：2026-12-13；改动原因：语义收窄为永久封禁判据。
func failoverStateIsPermanent(authID string) bool {
	entry, ok := failoverStateGet(authID)
	return ok && entry.Permanent
}

// failoverStateMarkPermanent 记录账号的永久封禁并立即落盘。
// [参数] authID：账号标识；model：触发封禁的上游模型名，可为空。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增，取代退役前的 failoverStateMarkDisabled。
func failoverStateMarkPermanent(authID, model string) {
	key := normalizeFailoverStateKey(authID)
	if key == "" {
		return
	}
	failoverStateMu.Lock()
	ensureFailoverStateLoadedLocked()
	entry := failoverStateAccounts[key]
	// 已封禁且模型未变时不重复落盘：同一账号可能连续命中 11140，
	// 每次都写盘等于把高频失败放大成高频磁盘 IO。
	if entry.Permanent && entry.Model == strings.TrimSpace(model) {
		failoverStateMu.Unlock()
		return
	}
	entry.Permanent = true
	entry.Model = strings.TrimSpace(model)
	entry.At = time.Now().UTC().Format(time.RFC3339)
	failoverStateAccounts[key] = entry
	failoverStateMu.Unlock()
	persistFailoverState()
}

// failoverStateClearPermanent 清除账号的永久封禁标记并立即落盘。
//
// 落盘失败会返回错误而不是静默吞掉：清除永久封禁是用户显式操作，
// 若盘上标记没被抹掉（宿主下次回存会把它带回来），用户会看到「点了没反应」。
// 内存集合已经清掉，路由排除已解除，但盘上残留必须让调用方能观测到。
//
// [参数] authID：账号标识。
// [返回] 写盘错误；未命中条目时返回 nil。
// 最近修改时间：2026-12-13；改动原因：新增，取代退役前的 failoverStateClearDisabled。
func failoverStateClearPermanent(authID string) error {
	key := normalizeFailoverStateKey(authID)
	if key == "" {
		return nil
	}
	failoverStateMu.Lock()
	ensureFailoverStateLoadedLocked()
	entry, ok := failoverStateAccounts[key]
	if !ok {
		failoverStateMu.Unlock()
		return nil
	}
	entry.Permanent = false
	entry.Model = ""
	entry.At = ""
	delete(failoverStateAccounts, key)
	failoverStateMu.Unlock()
	return persistFailoverState()
}

// failoverStatePermanentIDs 返回当前全部被永久封禁的账号键。
// [参数] 无。
// [返回] 归并排序后的键列表；无封禁账号时返回 nil。
// 最近修改时间：2026-12-13；改动原因：新增，取代退役前的 failoverStateDisabledIDs。
func failoverStatePermanentIDs() []string {
	failoverStateMu.Lock()
	defer failoverStateMu.Unlock()
	ensureFailoverStateLoadedLocked()
	var out []string
	for key, entry := range failoverStateAccounts {
		if entry.Permanent {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// persistFailoverState 把内存镜像整体写回磁盘。
//
// 写盘失败只记日志不阻断：sidecar 是加速与跨重启记忆，写失败最多让状态丢一次，
// 若在这里返回错误会让禁用判定在写盘失败时整体失效，反而更危险。
//
// [参数] 无。
// [返回] 写盘错误，供测试断言；生产调用方忽略。
// 最近修改时间：2026-10-27；改动原因：新增。
func persistFailoverState() error {
	failoverStateMu.Lock()
	doc := failoverStateFile{
		Version:   failoverStateVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:  make(map[string]failoverStateEntry, len(failoverStateAccounts)),
	}
	for key, entry := range failoverStateAccounts {
		// 全空条目不值得占盘。
		if !entry.Permanent && entry.Model == "" && entry.At == "" {
			continue
		}
		doc.Accounts[key] = entry
	}
	failoverStateMu.Unlock()

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	path := failoverStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".workbuddy-failover-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		os.Remove(tempName)
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(tempName)
		return err
	}
	// 原子替换：读者要么看到旧文件要么看到新文件，不会读到写一半的 JSON。
	if err := os.Rename(tempName, path); err != nil {
		os.Remove(tempName)
		return err
	}
	return nil
}
