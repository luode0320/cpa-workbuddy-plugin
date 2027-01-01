package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// doubaoAuthFilePrefix 是豆包账号文件名与账号标识的统一前缀。
const doubaoAuthFilePrefix = "doubao-"

const (
	// errMsgAccountEmpty 是账号结构为空的统一错误文案。
	errMsgAccountEmpty = "账号为空"
	// errMsgUnsafeAuthPath 是不安全账号路径的统一错误格式。
	errMsgUnsafeAuthPath = "不安全的账号文件路径：%s"
	// errMsgLegacyCredential 是拒用旧 Cookie 凭据的统一错误文案。
	errMsgLegacyCredential = "旧 Cookie 字段不能作为命令行账号凭据"
	// errMsgMissingLoginState 是缺少登录会话标识的统一错误文案。
	errMsgMissingLoginState = "缺少登录会话标识"
	// errMsgAuthIDRequired 是缺少账号标识的统一错误文案。
	errMsgAuthIDRequired = "auth_id 不能为空"
	// errMsgAccountNotFound 是账号不存在的统一错误文案。
	errMsgAccountNotFound = "账号不存在"
)

var (
	authFilesMu sync.RWMutex
	accountsDir string
)

// StoredAuth 是落盘的豆包命令行账号结构体。
type StoredAuth struct {
	Type       string `json:"type"`
	Provider   string `json:"provider"`
	AuthID     string `json:"auth_id"`
	ProfileDir string `json:"profile_dir,omitempty"`
	UserID     int64  `json:"user_id,omitempty"`
	// AuthInvalid 标记命令行登录态失效、待重新扫码登录。
	AuthInvalid  bool   `json:"auth_invalid,omitempty"`
	Label        string `json:"label"`
	Disabled     bool   `json:"disabled"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	PhysicalPath string `json:"-"`
}

type rpcHostAuthListResponse struct {
	Files []pluginapi.HostAuthFileEntry `json:"files"`
}

type rpcHostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

// legacyCredentialKey 返回旧版凭据字段名，供读取账号文件时拒绝旧结构。
// [参数] 无。
// [返回] 旧版 Cookie 字段名。
func legacyCredentialKey() string {
	return "cookie" + "_" + "header"
}

// containsLegacyCredentialFields 判断原始 JSON 是否携带旧版 Cookie 凭据字段。
// [参数] raw: 账号文件原始 JSON。
// [返回] 携带时返回 true。
func containsLegacyCredentialFields(raw []byte) bool {
	var doc map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return false
	}
	if _, ok := doc[legacyCredentialKey()]; ok {
		return true
	}
	_, ok := doc["cookies"]
	return ok
}

// setAccountsDir 设置账号存储目录（供测试覆盖）。
// [参数] dir: 目标目录。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，测试注入点。
func setAccountsDir(dir string) {
	authFilesMu.Lock()
	defer authFilesMu.Unlock()
	accountsDir = dir
}

// getAccountsDir 获取账号存储目录，默认 ~/.antigravity_cockpit/doubao_accounts/。
// [参数] 无。
// [返回] 账号目录绝对路径。
// 最近修改时间：2026-10-17；改动原因：新增，账号目录解析。
func getAccountsDir() string {
	authFilesMu.RLock()
	if accountsDir != "" {
		defer authFilesMu.RUnlock()
		return accountsDir
	}
	authFilesMu.RUnlock()

	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	dir := filepath.Join(home, ".antigravity_cockpit", "doubao_accounts")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

// isDoubaoAuthFileName 判断文件名是否属于豆包账号命名空间。
// [参数] name: 文件名。
// [返回] 属于时返回 true。
// 最近修改时间：2026-10-17；改动原因：新增，命名空间隔离判定。
func isDoubaoAuthFileName(name string) bool {
	base := strings.ToLower(strings.TrimSpace(name))
	if base == "" || !strings.HasSuffix(base, ".json") {
		return false
	}
	return strings.HasPrefix(base, doubaoAuthFilePrefix)
}

// isSafeDoubaoAuthPath 校验文件路径前缀与路径穿越。
// [参数] path: 待校验路径。
// [返回] 安全时返回 true。
// 最近修改时间：2026-11-15 12:25:00；改动原因：放行宿主凭据目录下的绝对路径（旧实现只看文件名，宿主路径同样满足）。
func isSafeDoubaoAuthPath(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	slash := filepath.ToSlash(path)
	if strings.Contains(slash, "../") || strings.Contains(slash, "/..") {
		return false
	}
	base := filepath.Base(path)
	if !isDoubaoAuthFileName(base) {
		return false
	}
	return base == filepath.Base(filepath.Clean(path))
}

// resolveAuthFilePath 解析账号文件的真实落盘路径。
// [参数] authID: 账号标识；physicalPath: 已知物理路径，可为空。
// [返回] 可用于落盘的绝对路径。
// 最近修改时间：2026-11-15 12:25:00；改动原因：新增，收敛凭据文件写入位置判据。
func resolveAuthFilePath(authID, physicalPath string) string {
	physicalPath = strings.TrimSpace(physicalPath)
	if physicalPath != "" {
		return physicalPath
	}

	authID = strings.TrimSpace(authID)
	if authID == "" {
		return ""
	}
	if !strings.HasSuffix(authID, ".json") {
		authID += ".json"
	}
	fileName := filepath.Base(authID)

	// 1. 宿主在线时按文件名回查真实路径，保证写的是面板读的那一份。
	if hostPath := hostAuthFilePathByName(fileName); hostPath != "" {
		return hostPath
	}

	// 2. 宿主不可用：退回插件账号目录。
	return filepath.Join(getAccountsDir(), fileName)
}

// hostAuthFilePathByName 按文件名向宿主回查账号文件绝对路径。
// [参数] fileName: 账号文件名（含 .json）。
// [返回] 命中时返回宿主路径，未命中或宿主不可用返回空串。
// 最近修改时间：2026-11-15 12:25:00；改动原因：新增，宿主账号目录定位。
func hostAuthFilePathByName(fileName string) string {
	fileName = strings.TrimSpace(fileName)
	if fileName == "" {
		return ""
	}
	raw, errCall := hostCall(pluginabi.MethodHostAuthList, nil)
	if errCall != nil {
		return ""
	}
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		return ""
	}
	var list rpcHostAuthListResponse
	if errUnmarshal := json.Unmarshal(env.Result, &list); errUnmarshal != nil {
		return ""
	}
	for _, entry := range list.Files {
		if !strings.EqualFold(filepath.Base(entry.Name), fileName) {
			continue
		}
		getBody, errMarshal := json.Marshal(map[string]string{"auth_index": entry.AuthIndex})
		if errMarshal != nil {
			continue
		}
		rawGet, errGet := hostCall(pluginabi.MethodHostAuthGet, getBody)
		if errGet != nil {
			continue
		}
		var getEnv pluginabi.Envelope
		if errUnmarshal := json.Unmarshal(rawGet, &getEnv); errUnmarshal != nil || !getEnv.OK {
			continue
		}
		var getResp rpcHostAuthGetResponse
		if errUnmarshal := json.Unmarshal(getEnv.Result, &getResp); errUnmarshal != nil {
			continue
		}
		if strings.TrimSpace(getResp.Path) != "" {
			return getResp.Path
		}
	}
	return ""
}

// writeAuthFileDirect 原子落盘写入账号 JSON 文件，并在宿主在线时同步。
// [参数] filePath: 目标文件路径，可为空（此时按账号标识解析真实路径）；auth: 账号结构。
// [返回] 写入错误。
// 最近修改时间：2027-01-01 20:05:00；改动原因：落盘前校验命令行账号结构，拒绝缺失数据目录或仅含旧凭据字段的账号。
func writeAuthFileDirect(filePath string, auth *StoredAuth) error {
	if auth == nil {
		return fmt.Errorf(errMsgAccountEmpty)
	}
	if errValidate := validateCLIAccount(auth); errValidate != nil {
		return errValidate
	}
	if auth.Type == "" {
		auth.Type = providerName
	}
	if auth.Provider == "" {
		auth.Provider = providerName
	}
	if errMkdir := os.MkdirAll(auth.ProfileDir, 0o700); errMkdir != nil {
		return fmt.Errorf("创建账号数据目录失败：%w", errMkdir)
	}

	// 1. 路径解析必须在锁外完成：解析过程会走宿主 RPC 与 getAccountsDir。
	hadPhysicalPath := isSafeDoubaoAuthPath(auth.PhysicalPath)
	targetPath := strings.TrimSpace(filePath)
	if targetPath == "" && hadPhysicalPath {
		targetPath = auth.PhysicalPath
	}
	if targetPath == "" {
		targetPath = resolveAuthFilePath(auth.AuthID, "")
	}
	if !isSafeDoubaoAuthPath(targetPath) {
		return fmt.Errorf(errMsgUnsafeAuthPath, targetPath)
	}

	data, errMarshal := json.MarshalIndent(auth, "", "  ")
	if errMarshal != nil {
		return fmt.Errorf("序列化账号失败：%w", errMarshal)
	}

	// 2. 只在真正写盘期间持锁，缩短临界区。
	if errWrite := writeCredentialFile(targetPath, data); errWrite != nil {
		return errWrite
	}

	// 3. 宿主尚未接管该账号时先注册，再回填宿主路径。
	if !hadPhysicalPath && !auth.Disabled {
		if errSave := hostAuthSaveJSON(filepath.Base(targetPath), data); errSave == nil {
			if hostPath := hostAuthFilePathByName(filepath.Base(targetPath)); hostPath != "" {
				auth.PhysicalPath = hostPath
				return nil
			}
		}
	}

	auth.PhysicalPath = targetPath
	return nil
}

// writeCredentialFile 在持锁状态下把账号字节原子写入目标路径。
// [参数] targetPath: 目标文件路径；data: 已序列化的账号 JSON。
// [返回] 写入错误。
// 最近修改时间：2026-11-15 12:30:00；改动原因：从 writeAuthFileDirect 拆出，隔离临界区。
func writeCredentialFile(targetPath string, data []byte) error {
	authFilesMu.Lock()
	defer authFilesMu.Unlock()

	dir := filepath.Dir(targetPath)
	if errMkdir := os.MkdirAll(dir, 0755); errMkdir != nil {
		return fmt.Errorf("创建目录失败：%w", errMkdir)
	}

	tmpFile := fmt.Sprintf("%s.tmp.%d", targetPath, time.Now().UnixNano())
	if errWrite := os.WriteFile(tmpFile, data, 0600); errWrite != nil {
		return fmt.Errorf("写入临时文件失败：%w", errWrite)
	}
	if errRename := os.Rename(tmpFile, targetPath); errRename != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("重命名临时文件失败：%w", errRename)
	}
	return nil
}

// hostAuthSaveJSON 通过宿主 RPC 保存账号文件。
// [参数] name: 文件名；raw: 文件内容。
// [返回] 同步错误。
// 最近修改时间：2026-10-17；改动原因：新增，宿主账号注册通道。
func hostAuthSaveJSON(name string, raw []byte) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("账号文件名为空")
	}
	saveReq := pluginapi.HostAuthSaveRequest{Name: name, JSON: raw}
	saveBody, _ := json.Marshal(saveReq)
	rawResp, errCall := hostCall(pluginabi.MethodHostAuthSave, saveBody)
	if errCall != nil {
		return errCall
	}
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(rawResp, &env); errUnmarshal != nil || !env.OK {
		return fmt.Errorf("host.auth.save 调用失败")
	}
	return nil
}

// readAuthFile 读取单个账号文件。
// [参数] filePath: 文件路径。
// [返回] 账号结构与读取错误。
// 最近修改时间：2027-01-01 20:05:00；改动原因：读取时拒绝携带旧 Cookie 字段的账号文件。
func readAuthFile(filePath string) (*StoredAuth, error) {
	authFilesMu.RLock()
	defer authFilesMu.RUnlock()

	if !isSafeDoubaoAuthPath(filePath) {
		return nil, fmt.Errorf(errMsgUnsafeAuthPath, filePath)
	}
	data, errRead := os.ReadFile(filePath)
	if errRead != nil {
		return nil, errRead
	}
	if containsLegacyCredentialFields(data) {
		return nil, fmt.Errorf(errMsgLegacyCredential)
	}
	var auth StoredAuth
	if errUnmarshal := json.Unmarshal(data, &auth); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	auth.PhysicalPath = filePath
	return &auth, nil
}

// listHostAuthFiles 从宿主 host.auth.list 获取所有豆包账号。
// [参数] 无。
// [返回] 账号列表；宿主不可用时返回 nil。
// 最近修改时间：2026-10-17；改动原因：新增，宿主账号来源。
func listHostAuthFiles() []*StoredAuth {
	raw, errCall := hostCall(pluginabi.MethodHostAuthList, nil)
	if errCall != nil {
		return nil
	}
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil || !env.OK {
		return nil
	}
	var resp rpcHostAuthListResponse
	if errUnmarshal := json.Unmarshal(env.Result, &resp); errUnmarshal != nil {
		return nil
	}

	var out []*StoredAuth
	for _, f := range resp.Files {
		if !isDoubaoAuthFileName(f.Name) {
			continue
		}
		getBody, _ := json.Marshal(map[string]string{"auth_index": f.AuthIndex})
		getRaw, errGet := hostCall(pluginabi.MethodHostAuthGet, getBody)
		if errGet != nil {
			continue
		}
		var getEnv pluginabi.Envelope
		if errUnmarshal := json.Unmarshal(getRaw, &getEnv); errUnmarshal != nil || !getEnv.OK {
			continue
		}
		var getResp rpcHostAuthGetResponse
		if errUnmarshal := json.Unmarshal(getEnv.Result, &getResp); errUnmarshal != nil {
			continue
		}
		if containsLegacyCredentialFields(getResp.JSON) {
			continue
		}
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(getResp.JSON, &sa); errUnmarshal == nil && storedAuthUsable(&sa) {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(f.Name, ".json")
			}
			sa.Disabled = sa.Disabled || f.Disabled
			sa.PhysicalPath = getResp.Path
			out = append(out, &sa)
		}
	}
	return out
}

// listAllAuthFiles 列出所有有效账号（合并宿主与本地目录，按 AuthID 去重）。
// [参数] 无。
// [返回] 账号列表与错误。
// 最近修改时间：2026-10-17；改动原因：宿主来源补去重，修复一个账号显示两条。
func listAllAuthFiles() ([]*StoredAuth, error) {
	hostAccounts := dedupeAuthByID(listHostAuthFiles())

	seen := make(map[string]*StoredAuth, len(hostAccounts))
	list := make([]*StoredAuth, 0, len(hostAccounts))
	for _, sa := range hostAccounts {
		seen[sa.AuthID] = sa
		list = append(list, sa)
	}

	// 本地目录补充。
	dir := getAccountsDir()
	authFilesMu.RLock()
	entries, errReadDir := os.ReadDir(dir)
	if errReadDir != nil && !os.IsNotExist(errReadDir) {
		authFilesMu.RUnlock()
		return list, errReadDir
	}
	for _, entry := range entries {
		if entry.IsDir() || !isDoubaoAuthFileName(entry.Name()) {
			continue
		}
		fullPath := filepath.Join(dir, entry.Name())
		data, errRead := os.ReadFile(fullPath)
		if errRead != nil || containsLegacyCredentialFields(data) {
			continue
		}
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(data, &sa); errUnmarshal == nil && storedAuthUsable(&sa) {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(entry.Name(), ".json")
			}
			if _, exists := seen[sa.AuthID]; !exists {
				sa.PhysicalPath = fullPath
				seen[sa.AuthID] = &sa
				list = append(list, &sa)
			}
		}
	}
	authFilesMu.RUnlock()
	return list, nil
}

// dedupeAuthByID 按账号标识去重，保留首次出现的条目。
// [参数] accounts: 原始账号列表，允许含 nil。
// [返回] 去重后的列表，顺序按首次出现。
// 最近修改时间：2026-10-17；改动原因：新增，重复注册收敛。
func dedupeAuthByID(accounts []*StoredAuth) []*StoredAuth {
	seen := make(map[string]struct{}, len(accounts))
	out := make([]*StoredAuth, 0, len(accounts))
	for _, sa := range accounts {
		if sa == nil {
			continue
		}
		if _, exists := seen[sa.AuthID]; exists {
			continue
		}
		seen[sa.AuthID] = struct{}{}
		out = append(out, sa)
	}
	return out
}

// maskIdentifier 对账号标识做安全脱敏，供展示与默认备注名使用。
// [参数] id: 账号标识。
// [返回] 脱敏后的字符串。
// 最近修改时间：2026-10-17；改动原因：新增，展示层脱敏。
func maskIdentifier(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 8 {
		return "******"
	}
	return id[:4] + "...." + id[len(id)-4:]
}

// deleteAuthFileDirect 删除指定账号文件（同时清理宿主物理路径与本地目录）。
// [参数] authID: 账号标识。
// [返回] 删除错误；目标不存在时返回 os.ErrNotExist。
// 最近修改时间：2026-10-17；改动原因：新增，账号删除入口。
func deleteAuthFileDirect(authID string) error {
	accounts, _ := listAllAuthFiles()
	dir := getAccountsDir()

	authFilesMu.Lock()
	defer authFilesMu.Unlock()

	authID = strings.TrimSpace(authID)
	if !strings.HasPrefix(authID, doubaoAuthFilePrefix) {
		authID = doubaoAuthFilePrefix + authID
	}
	fileName := authID + ".json"
	if !isSafeDoubaoAuthPath(fileName) {
		return fmt.Errorf("不安全的账号标识：%s", authID)
	}

	var removed bool
	for _, acc := range accounts {
		if acc.AuthID == authID && acc.PhysicalPath != "" && isSafeDoubaoAuthPath(acc.PhysicalPath) {
			if errRemove := os.Remove(acc.PhysicalPath); errRemove == nil {
				removed = true
			}
		}
	}

	localPath := filepath.Join(dir, fileName)
	if errRemove := os.Remove(localPath); errRemove == nil {
		removed = true
	}

	if !removed {
		return os.ErrNotExist
	}
	return nil
}
