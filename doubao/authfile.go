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

// 本文件管理豆包直连账号文件的读写、兼容旧 Cookie 账号字段与不失效标记维护。

// doubaoAuthFilePrefix 是豆包账号文件名与账号标识的统一前缀。
const doubaoAuthFilePrefix = "doubao-"

const (
	// errMsgAccountEmpty 是账号结构为空的统一错误文案。
	errMsgAccountEmpty = "账号为空"
	// errMsgUnsafeAuthPath 是不安全账号路径的统一错误格式。
	errMsgUnsafeAuthPath = "不安全的账号文件路径：%s"
	// errMsgMissingLoginState 是缺少登录会话标识的统一错误文案。
	errMsgMissingLoginState = "缺少登录会话标识"
	// errMsgAuthIDRequired 是缺少账号标识的统一错误文案。
	errMsgAuthIDRequired = "auth_id 不能为空"
	// errMsgAccountNotFound 是账号不存在的统一错误文案。
	errMsgAccountNotFound = "账号不存在"
	// errMsgCookieMissing 是账号缺少有效会话 Cookie 的统一错误文案。
	errMsgCookieMissing = "账号缺少含 sessionid 的登录 Cookie，请重新扫码登录"
)

var (
	authFilesMu sync.RWMutex
	accountsDir string
)

// StoredAuth 是落盘的豆包直连账号结构。
//
// CookieHeader 是主站业务接口与 passport 身份探测使用的登录 Cookie；DeviceID 等
// 设备字段保证同一账号的请求指纹稳定。旧版 1.5.8 的 cookies/ms_token 等字段
// 原样保留但不再参与新协议，以便需要回滚旧版本时不破坏其账号文件。
type StoredAuth struct {
	Type          string          `json:"type"`
	Provider      string          `json:"provider"`
	AuthID        string          `json:"auth_id"`
	CookieHeader  string          `json:"cookie_header"`
	FlowSecUserID string          `json:"flow_cur_user_sec_id,omitempty"`
	SecUserID     string          `json:"sec_user_id,omitempty"`
	UserID        int64           `json:"user_id,omitempty"`
	ScreenName    string          `json:"screen_name,omitempty"`
	Mobile        string          `json:"mobile,omitempty"`
	DeviceID      string          `json:"device_id,omitempty"`
	WebID         string          `json:"web_id,omitempty"`
	FP            string          `json:"fp,omitempty"`
	IID           string          `json:"iid,omitempty"`
	SVWebID       string          `json:"s_v_web_id,omitempty"`
	BotID         string          `json:"bot_id,omitempty"`
	WebTabID      string          `json:"web_tab_id,omitempty"`
	MsToken       string          `json:"ms_token,omitempty"`
	Cookies       json.RawMessage `json:"cookies,omitempty"`
	LastRenewAt   string          `json:"last_renew_at,omitempty"`
	// AuthorizedAt 是最近一次授权（扫码登录）的时间；旧账号缺失时以 CreatedAt 兜底。
	AuthorizedAt string `json:"authorized_at,omitempty"`
	// ExpiresAt 是会话主 Cookie 的过期时间（RFC3339）；无法从旧快照或登录回调取得时为空。
	ExpiresAt string `json:"expires_at,omitempty"`
	// AuthInvalid 标记登录态失效、待重新扫码登录。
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

// setAccountsDir 设置账号存储目录（供测试覆盖）。
// [参数] dir: 目标目录。
// [返回] 无。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用测试目录注入点。
func setAccountsDir(dir string) {
	authFilesMu.Lock()
	defer authFilesMu.Unlock()
	accountsDir = dir
}

// getAccountsDir 获取账号存储目录，默认 ~/.antigravity_cockpit/doubao_accounts/。
// [参数] 无。
// [返回] 账号目录绝对路径。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用账号目录解析。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用命名空间隔离判定。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用账号路径安全判据。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用宿主路径优先判据。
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
	if hostPath := hostAuthFilePathByName(fileName); hostPath != "" {
		return hostPath
	}
	return filepath.Join(getAccountsDir(), fileName)
}

// hostAuthFilePathByName 按文件名向宿主回查账号文件绝对路径。
// [参数] fileName: 账号文件名（含 .json）。
// [返回] 命中时返回宿主路径，未命中或宿主不可用返回空串。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用宿主账号目录定位。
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

// validateDirectAccount 校验账号是否符合直连账号结构。
// [参数] sa: 账号结构。
// [返回] 校验错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连账号必需字段校验。
func validateDirectAccount(sa *StoredAuth) error {
	if sa == nil {
		return fmt.Errorf(errMsgAccountEmpty)
	}
	if strings.TrimSpace(sa.AuthID) == "" {
		return fmt.Errorf("账号缺少 auth_id")
	}
	if !directCookieHasSessionID(directNormalizeCookie(sa.CookieHeader)) {
		return fmt.Errorf(errMsgCookieMissing)
	}
	return nil
}

// storedAuthUsable 判断账号是否具备可用登录 Cookie。
// [参数] sa: 账号结构。
// [返回] Cookie 含 sessionid 时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，兼容旧 Cookie 账号可用性判定。
func storedAuthUsable(sa *StoredAuth) bool {
	if sa == nil {
		return false
	}
	return directCookieHasSessionID(directNormalizeCookie(sa.CookieHeader))
}

// writeAuthFileDirect 原子落盘写入账号 JSON 文件，并在宿主在线时同步。
// [参数] filePath: 目标文件路径，可为空（此时按账号标识解析真实路径）；auth: 账号结构。
// [返回] 写入错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：账号结构改为直连 Cookie 与设备字段。
func writeAuthFileDirect(filePath string, auth *StoredAuth) error {
	if auth == nil {
		return fmt.Errorf(errMsgAccountEmpty)
	}
	if errValidate := validateDirectAccount(auth); errValidate != nil {
		return errValidate
	}
	if auth.Type == "" {
		auth.Type = providerName
	}
	if auth.Provider == "" {
		auth.Provider = providerName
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
	if errWrite := writeCredentialFile(targetPath, data); errWrite != nil {
		return errWrite
	}

	// 2. 宿主尚未接管该账号时先注册，再回填宿主路径。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用原子写入。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用宿主账号注册通道。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：读取不再拒绝旧 Cookie 字段，旧账号可直接识别。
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
	var auth StoredAuth
	if errUnmarshal := json.Unmarshal(data, &auth); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	if auth.AuthID == "" {
		auth.AuthID = strings.TrimSuffix(filepath.Base(filePath), ".json")
	}
	auth.PhysicalPath = filePath
	return &auth, nil
}

// listHostAuthFiles 从宿主 host.auth.list 获取所有豆包账号。
// [参数] 无。
// [返回] 账号列表；宿主不可用时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：兼容读取旧 Cookie 账号。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：本地目录同样兼容旧 Cookie 账号。
func listAllAuthFiles() ([]*StoredAuth, error) {
	hostAccounts := dedupeAuthByID(listHostAuthFiles())
	seen := make(map[string]*StoredAuth, len(hostAccounts))
	list := make([]*StoredAuth, 0, len(hostAccounts))
	for _, sa := range hostAccounts {
		seen[sa.AuthID] = sa
		list = append(list, sa)
	}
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
		if errRead != nil {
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用重复注册收敛。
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
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用展示层脱敏。
func maskIdentifier(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 8 {
		return "******"
	}
	return id[:4] + "...." + id[len(id)-4:]
}

// legacyCookieSnapshot 是旧版 cookies 字段中用于过期时间解析的最小快照片段。
type legacyCookieSnapshot struct {
	Cookie struct {
		Name    string
		Expires time.Time
	} `json:"cookie"`
}

// legacySessionExpiresAt 从旧版 cookies 快照中读取会话主 Cookie 的最晚过期时间。
// [参数] raw: 旧账号文件的 cookies 字段。
// [返回] 非零过期时间；无法解析或没有带过期时间的会话 Cookie 时返回零值。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，兼容旧账号展示授权过期时间。
func legacySessionExpiresAt(raw json.RawMessage) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	var snapshots []legacyCookieSnapshot
	if err := json.Unmarshal(raw, &snapshots); err != nil {
		return time.Time{}
	}
	var latest time.Time
	for _, snapshot := range snapshots {
		if !isDirectSessionCookieName(snapshot.Cookie.Name) || snapshot.Cookie.Expires.IsZero() {
			continue
		}
		if latest.IsZero() || snapshot.Cookie.Expires.After(latest) {
			latest = snapshot.Cookie.Expires
		}
	}
	return latest
}

// accountAuthorizedAt 返回账号对外展示的授权时间。
// [参数] acc: 账号。
// [返回] 授权时间；旧账号缺失时返回创建时间，账号为空时返回空串。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，统一新旧账号授权时间口径。
func accountAuthorizedAt(acc *StoredAuth) string {
	if acc == nil {
		return ""
	}
	if strings.TrimSpace(acc.AuthorizedAt) != "" {
		return acc.AuthorizedAt
	}
	return acc.CreatedAt
}

// accountExpiresAt 返回账号对外展示的授权过期时间。
// [参数] acc: 账号。
// [返回] RFC3339 过期时间；账号显式记录优先，其次解析旧 cookies 快照，未知时返回空串。
// 最近修改时间：2027-01-03 13:00:00；改动原因：新增，统一新旧账号过期时间口径。
func accountExpiresAt(acc *StoredAuth) string {
	if acc == nil {
		return ""
	}
	if strings.TrimSpace(acc.ExpiresAt) != "" {
		return acc.ExpiresAt
	}
	if expires := legacySessionExpiresAt(acc.Cookies); !expires.IsZero() {
		return expires.Format(time.RFC3339)
	}
	return ""
}

// findAccountByID 按账号标识查找账号。
// [参数] accounts: 账号列表；authID: 账号标识。
// [返回] 命中的账号；没有时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：从旧登录模块迁入账号查找复用。
func findAccountByID(accounts []*StoredAuth, authID string) *StoredAuth {
	authID = strings.TrimSpace(strings.TrimSuffix(authID, ".json"))
	for _, account := range accounts {
		if account == nil {
			continue
		}
		if strings.TrimSpace(strings.TrimSuffix(account.AuthID, ".json")) == authID {
			return account
		}
	}
	return nil
}

// markAccountAuthInvalidByID 按账号标识设置或清除登录失效标记并落盘。
// [参数] authID: 账号标识；invalid: true 标记失效，false 清除标记。
// [返回] 落盘错误；账号不存在时返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，直连登录失效时持久化账号状态。
func markAccountAuthInvalidByID(authID string, invalid bool) error {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return errList
	}
	account := findAccountByID(accounts, authID)
	if account == nil {
		return nil
	}
	if account.AuthInvalid == invalid {
		return nil
	}
	account.AuthInvalid = invalid
	account.UpdatedAt = time.Now().Format(time.RFC3339)
	path := strings.TrimSpace(account.PhysicalPath)
	if path == "" {
		path = resolveAuthFilePath(account.AuthID, "")
	}
	return writeAuthFileDirect(path, account)
}

// deleteAuthFileDirect 删除指定账号文件（同时清理宿主物理路径与本地目录）。
// [参数] authID: 账号标识。
// [返回] 删除错误；目标不存在时返回 os.ErrNotExist。
// 最近修改时间：2027-01-03 10:00:00；改动原因：沿用账号删除入口。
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
