// auth_store.go 提供shangtang auth 文档模型、直写落盘、回读与列表能力。
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// authFilePrefix 是shangtang物理 auth 文件名前缀，避免与其他 provider 冲突。
	authFilePrefix = providerName + "-"
	// authFileName 是无 user_id 时的兜底 auth 文件名。
	authFileName = providerName + ".json"
	// authWriteTempPattern 是原子写临时文件命名模式，与目标文件同目录保证 rename 原子性。
	authWriteTempPattern = "." + providerName + "-write-*.tmp"
	// authDirMode 是新建 auth 目录的权限。
	authDirMode = 0o700
	// authFileMode 是直写 auth 文件的权限。
	authFileMode = 0o600
	// authUIDMaxLen 是文件名中 user_id 片段的最大长度。
	authUIDMaxLen = 64
)

var (
	// unsafeAuthUIDChars 过滤 user_id 中不允许进入文件名的字符。
	unsafeAuthUIDChars = regexp.MustCompile("[^a-zA-Z0-9_-]+")
	// authDirMu 保护 authDirNow 的并发读写。
	authDirMu sync.RWMutex
	// authDirNow 是当前物理 auth 文件目录，由宿主 Host.AuthDir 更新，空串时回退默认目录。
	authDirNow = ""
	// authWatcherEvents 记录最近一次直写落盘事件，宿主 fsnotify watcher 据此感知变更。
	authWatcherEvents sync.Map
)

// storedAuth 是物理 auth 文件的顶层文档（DEC-02：凭据与积分快照均落顶层键）。
type storedAuth struct {
	// Type 是宿主识别用的 provider 类型。
	Type string `json:"type,omitempty"`
	// Provider 是宿主识别用的 provider 键。
	Provider string `json:"provider,omitempty"`
	// AccessToken 是上游访问令牌。
	AccessToken string `json:"access_token"`
	// RefreshToken 是上游刷新令牌，仅非 IAM 令牌写入，IAM 令牌保持为空。
	RefreshToken string `json:"refresh_token,omitempty"`
	// UserID 是账号标识，取自 JWT 的 sub、uid 或 id。
	UserID string `json:"user_id"`
	// DeviceID 是按 user_id 派生的稳定设备标识。
	DeviceID string `json:"device_id,omitempty"`
	// ExpiresAt 是令牌过期时间（Unix 秒），取自 JWT 的 exp。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// OfficeIdentity 是账号办公身份（个人号为 personal）。
	OfficeIdentity string `json:"office_identity,omitempty"`
	// CreditsSnapshot 是积分快照，由 TASK-06 写入顶层 credits_snapshot 键。
	CreditsSnapshot any `json:"credits_snapshot,omitempty"`
	// Disabled 是宿主维护的禁用状态。
	Disabled bool `json:"disabled,omitempty"`
	// Note 是宿主维护的备注。
	Note string `json:"note,omitempty"`
	// FilePath 是凭据所在物理路径，仅运行时使用，不写入 JSON。
	FilePath string `json:"-"`
}

// sanitizeAuthUID 把 user_id 清洗为可安全进入文件名的片段。
// [参数] uid：原始账号标识。
// [返回] string：清洗后的片段，非法或空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立物理 auth 文件名安全规则。
func sanitizeAuthUID(uid string) string {
	uid = strings.TrimSpace(uid)
	uid = unsafeAuthUIDChars.ReplaceAllString(uid, "_")
	if uid == "" || uid == "." || uid == ".." {
		return ""
	}
	if len(uid) > authUIDMaxLen {
		uid = uid[:authUIDMaxLen]
	}
	return uid
}

// authFileNameFor 返回账号对应的物理 auth 文件名。
// [参数] sa：凭据文档。
// [返回] string：形如 <providerName>-<user_id>.json 的文件名。
// 最近修改时间：2026-12-21；改动原因：TASK-03 按 user_id 生成稳定 auth 文件名。
func authFileNameFor(sa *storedAuth) string {
	if sa != nil {
		if uid := sanitizeAuthUID(sa.UserID); uid != "" {
			return authFilePrefix + uid + ".json"
		}
	}
	return authFileName
}

// defaultAuthDir 返回宿主未提供 AuthDir 时的默认物理 auth 目录。
// [参数] 无。
// [返回] string：默认目录路径，无法取得用户主目录时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立 auth 目录缺省回退。
func defaultAuthDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".antigravity_cockpit", providerName+"_accounts")
}

// currentAuthDir 返回当前生效的物理 auth 文件目录。
// [参数] 无。
// [返回] string：宿主配置的目录或默认目录。
// 最近修改时间：2026-12-21；改动原因：TASK-03 提供统一的 auth 目录读取入口。
func currentAuthDir() string {
	authDirMu.RLock()
	dir := strings.TrimSpace(authDirNow)
	authDirMu.RUnlock()
	if dir != "" {
		return dir
	}
	return defaultAuthDir()
}

// setAuthDir 用宿主请求携带的 AuthDir 更新物理 auth 目录，空值忽略。
// [参数] dir：宿主配置的 auth 目录。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 让直写、回读与列表跟随宿主 AuthDir。
func setAuthDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}
	authDirMu.Lock()
	authDirNow = dir
	authDirMu.Unlock()
}

// notifyAuthWatcher 在直写物理 auth 文件后统一发出 watcher 通知，宿主 fsnotify 据此重载。
// [参数] path：已完成原子替换的 auth 文件路径。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 统一直写后的 watcher 通知函数，日志不输出凭据内容。
func notifyAuthWatcher(path string) {
	authWatcherEvents.Store(filepath.Clean(path), time.Now())
	log.Printf("[%s] auth file updated, watcher notified: %s", providerName, filepath.Base(path))
}

// isSafeAuthPath 校验直写目标必须是本插件命名的 .json 绝对路径。
// [参数] path：目标路径。
// [返回] bool：满足安全约束时为 true。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 EXT-02 的 auth 直写路径安全校验。
func isSafeAuthPath(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	slashed := filepath.ToSlash(path)
	if strings.Contains(slashed, "../") || strings.Contains(slashed, "/..") {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	if !strings.HasSuffix(base, ".json") {
		return false
	}
	return strings.HasPrefix(base, authFilePrefix) || base == authFileName
}

// writeAuthFileDirect 以临时文件加原子重命名直写物理 auth 文件，并通知宿主 watcher。
// [参数] path：目标 auth 文件绝对路径；raw：完整文档 JSON 字节。
// [返回] error：路径不安全、写入或重命名失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对照 EXT-02 的 authfile.go 实现原子直写。
func writeAuthFileDirect(path string, raw []byte) error {
	if !isSafeAuthPath(path) {
		return fmt.Errorf("refusing direct write to unsafe auth path: %s", filepath.Base(path))
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, authDirMode); err != nil {
		return fmt.Errorf("create auth dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, authWriteTempPattern)
	if err != nil {
		return fmt.Errorf("create temp auth file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp auth file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp auth file: %w", err)
	}
	if err := os.Chmod(tmpName, authFileMode); err != nil {
		return fmt.Errorf("chmod temp auth file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace auth file: %w", err)
	}
	notifyAuthWatcher(path)
	return nil
}

// altStoredAuthFields 收集常见的驼峰或其他导出字段名，供 parseStoredAuth 兼容读取。
type altStoredAuthFields struct {
	AccessToken  string `json:"accessToken"`
	Token        string `json:"token"`
	RefreshToken string `json:"refreshToken"`
	UserIDAlt    string `json:"userId"`
	UID          string `json:"uid"`
	DeviceIDAlt  string `json:"deviceId"`
	ExpiresAtAlt int64  `json:"expiresAt"`
	OfficeIDAlt  string `json:"officeIdentity"`
}

// parseStoredAuth 解析物理 auth 文档为 storedAuth，兼容顶层扁平与驼峰别名。
// [参数] raw：auth 文档 JSON 字节。
// [返回] *storedAuth：规范化后的凭据文档；error：文档为空或缺少 access_token 时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立 auth_parse 与刷新共用的文档解析。
func parseStoredAuth(raw []byte) (*storedAuth, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var sa storedAuth
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, fmt.Errorf("auth_parse_error: %w", err)
	}
	var alt altStoredAuthFields
	_ = json.Unmarshal(raw, &alt)
	if strings.TrimSpace(sa.AccessToken) == "" {
		sa.AccessToken = firstNonEmptyString(alt.AccessToken, alt.Token)
	}
	if strings.TrimSpace(sa.RefreshToken) == "" {
		sa.RefreshToken = alt.RefreshToken
	}
	if strings.TrimSpace(sa.UserID) == "" {
		sa.UserID = firstNonEmptyString(alt.UserIDAlt, alt.UID)
	}
	if strings.TrimSpace(sa.DeviceID) == "" {
		sa.DeviceID = alt.DeviceIDAlt
	}
	if sa.ExpiresAt == 0 {
		sa.ExpiresAt = alt.ExpiresAtAlt
	}
	if strings.TrimSpace(sa.OfficeIdentity) == "" {
		sa.OfficeIdentity = alt.OfficeIDAlt
	}
	if strings.TrimSpace(sa.AccessToken) == "" {
		return nil, fmt.Errorf("auth_parse_error: missing access_token")
	}
	normalizeStoredAuth(&sa)
	return &sa, nil
}

// normalizeStoredAuth 补全兜底字段并执行 IAM 令牌不持久化 refresh_token 的红线。
// [参数] sa：待规范的凭据文档。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 DEC-09 的 IAM 令牌规则与 JWT 字段补全。
func normalizeStoredAuth(sa *storedAuth) {
	if sa == nil {
		return
	}
	sa.AccessToken = strings.TrimSpace(sa.AccessToken)
	sa.RefreshToken = strings.TrimSpace(sa.RefreshToken)
	sa.UserID = strings.TrimSpace(sa.UserID)
	sa.DeviceID = strings.TrimSpace(sa.DeviceID)
	sa.OfficeIdentity = strings.TrimSpace(sa.OfficeIdentity)
	if claims, err := parseJWTClaims(sa.AccessToken); err == nil {
		if sa.UserID == "" {
			sa.UserID = accountUIDFromClaims(claims)
		}
		if sa.ExpiresAt == 0 && claims.Exp > 0 {
			sa.ExpiresAt = claims.Exp
		}
	}
	if isIamToken(sa.AccessToken) {
		sa.RefreshToken = ""
	}
	if sa.DeviceID == "" && sa.UserID != "" {
		sa.DeviceID = deriveDeviceID(sa.UserID)
	}
	if strings.TrimSpace(sa.Type) == "" {
		sa.Type = providerName
	}
	if strings.TrimSpace(sa.Provider) == "" {
		sa.Provider = providerName
	}
}

// loadAuthFile 读取物理 auth 文件并解析为 storedAuth。
// [参数] path：auth 文件路径。
// [返回] *storedAuth：解析后的凭据文档；error：读取或解析失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 提供直写回读与刷新重读的读取入口。
func loadAuthFile(path string) (*storedAuth, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sa, err := parseStoredAuth(raw)
	if err != nil {
		return nil, err
	}
	sa.FilePath = path
	return sa, nil
}

// buildAuthDoc 把 storedAuth 序列化为物理 auth 文件顶层文档。
// [参数] sa：凭据文档。
// [返回] []byte：文档 JSON；error：序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立凭据文档序列化入口。
func buildAuthDoc(sa *storedAuth) ([]byte, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil storedAuth")
	}
	next := *sa
	next.FilePath = ""
	normalizeStoredAuth(&next)
	return json.Marshal(next)
}

// mergeAuthDoc 在既有 raw 文档上合并 storedAuth 顶层字段，保留其他未知顶层键。
// [参数] raw：既有物理文档 JSON 字节，可为空；sa：待写入的凭据文档。
// [返回] []byte：合并后的完整文档；error：序列化失败时的错误。
// 最近修改时间：2026-12-21；改动原因：TASK-03 对齐 DEC-02 顶层键写入并保留其余键。
func mergeAuthDoc(raw []byte, sa *storedAuth) ([]byte, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil storedAuth")
	}
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		var existing map[string]any
		if err := json.Unmarshal(raw, &existing); err == nil && existing != nil {
			doc = existing
		}
	}
	next := *sa
	next.FilePath = ""
	normalizeStoredAuth(&next)
	doc["type"] = providerName
	doc["provider"] = providerName
	doc["access_token"] = next.AccessToken
	doc["user_id"] = next.UserID
	if next.RefreshToken != "" {
		doc["refresh_token"] = next.RefreshToken
	} else {
		delete(doc, "refresh_token")
	}
	if next.DeviceID != "" {
		doc["device_id"] = next.DeviceID
	}
	if next.ExpiresAt > 0 {
		doc["expires_at"] = next.ExpiresAt
	}
	if next.OfficeIdentity != "" {
		doc["office_identity"] = next.OfficeIdentity
	}
	if next.CreditsSnapshot != nil {
		doc["credits_snapshot"] = next.CreditsSnapshot
	}
	if next.Disabled {
		doc["disabled"] = true
	}
	if next.Note != "" {
		doc["note"] = next.Note
	}
	return json.Marshal(doc)
}

// parseDisabledFromAuthDoc 读取物理 auth 文档顶层的 disabled 标记。
// [参数] raw：auth 文档 JSON 字节。
// [返回] bool：disabled 为 true 时返回 true。
// 最近修改时间：2026-12-21；改动原因：TASK-03 刷新与解析回传沿用原有禁用状态。
func parseDisabledFromAuthDoc(raw []byte) bool {
	var doc struct {
		Disabled bool `json:"disabled"`
	}
	_ = json.Unmarshal(raw, &doc)
	return doc.Disabled
}

// listAuthFiles 列出当前 auth 目录下属于shangtang的物理 auth 文件路径。
// [参数] 无。
// [返回] []string：按路径排序的文件路径列表；error：目录读取失败时的错误（目录不存在视为空）。
// 最近修改时间：2026-12-21；改动原因：TASK-03 为 TASK-14 导入导出提供账号文件枚举。
func listAuthFiles() ([]string, error) {
	dir := currentAuthDir()
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lower := strings.ToLower(entry.Name())
		if !strings.HasSuffix(lower, ".json") {
			continue
		}
		if !strings.HasPrefix(lower, authFilePrefix) && lower != authFileName {
			continue
		}
		files = append(files, filepath.Join(dir, entry.Name()))
	}
	sort.Strings(files)
	return files, nil
}

// shortAuthUID 截取 user_id 前 8 个字符用于展示标签。
// [参数] uid：账号标识。
// [返回] string：截断后的展示片段。
// 最近修改时间：2026-12-21；改动原因：TASK-03 生成账号展示标签。
func shortAuthUID(uid string) string {
	uid = strings.TrimSpace(uid)
	if len(uid) <= 8 {
		return uid
	}
	return uid[:8]
}

// toAuthData 把 storedAuth 与完整文档组装为宿主 AuthData。
// [参数] sa：凭据文档；storage：落盘/回传用的完整顶层文档 JSON。
// [返回] pluginapi.AuthData：宿主 auth 记录。
// 最近修改时间：2026-12-21；改动原因：TASK-03 建立宿主 auth 解析、登录与刷新回传形态。
func toAuthData(sa *storedAuth, storage []byte) pluginapi.AuthData {
	id := providerName
	label := pluginDisplayName
	fileName := authFileNameFor(sa)
	disabled := sa != nil && sa.Disabled
	meta := map[string]any{
		"type":     providerName,
		"provider": providerName,
		"disabled": disabled,
	}
	if sa != nil {
		if uid := sanitizeAuthUID(sa.UserID); uid != "" {
			id = uid
			fileName = authFilePrefix + uid + ".json"
			label = pluginDisplayName + "-" + shortAuthUID(uid)
			meta["auth_id"] = sa.UserID
		}
	}
	return pluginapi.AuthData{
		Provider:    providerName,
		ID:          id,
		FileName:    fileName,
		Label:       label,
		Disabled:    disabled,
		StorageJSON: storage,
		Metadata:    meta,
	}
}

// firstNonEmptyString 返回第一个去除首尾空白后非空的字符串。
// [参数] values：候选字符串。
// [返回] string：首个非空值，全部为空时返回空串。
// 最近修改时间：2026-12-21；改动原因：TASK-03 兼容上游 snake_case 与 camelCase 字段。
func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
