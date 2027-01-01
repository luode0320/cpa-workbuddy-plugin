package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// 本文件实现命令行账号结构、登录数据目录解析与登录状态探测。

// cliAuthStatus 是一次命令行登录状态探测结果。
type cliAuthStatus struct {
	// LoggedIn 表示登录态可用。
	LoggedIn bool
	// Message 是状态探测输出摘要。
	Message string
	// UserID 是从探测输出解析出的账号标识。
	UserID string
}

// cliProfilesRoot 返回命令行账号数据根目录。
// [参数] 无。
// [返回] profiles 目录路径。
// 最近修改时间：2027-01-01 18:50:00；改动原因：新增，集中管理账号独立数据目录。
func cliProfilesRoot() string {
	return filepath.Join(getAccountsDir(), "profiles")
}

// resolveProfileDir 解析并创建指定账号的独立数据目录。
// [参数] root: 数据根目录；authID: 账号标识。
// [返回] 账号数据目录与错误。
// 最近修改时间：2027-01-01 18:50:00；改动原因：新增，每账号一个独立登录数据目录。
func resolveProfileDir(root, authID string) (string, error) {
	cleanID := strings.TrimSpace(strings.TrimSuffix(authID, ".json"))
	if cleanID == "" {
		return "", fmt.Errorf("账号标识为空")
	}
	if cleanID == "." || cleanID == ".." || strings.ContainsAny(cleanID, `/\`) {
		return "", fmt.Errorf("账号标识不安全：%q", authID)
	}
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("账号数据根目录为空")
	}
	dir := filepath.Join(root, cleanID)
	if errMkdir := os.MkdirAll(dir, 0o700); errMkdir != nil {
		return "", fmt.Errorf("创建账号数据目录失败：%w", errMkdir)
	}
	return dir, nil
}

// profileDirForAuthID 为新账号生成独立数据目录。
// [参数] authID: 账号标识。
// [返回] 数据目录与错误。
// 最近修改时间：2027-01-01 18:50:00；改动原因：新增，登录流程按账号隔离数据目录。
func profileDirForAuthID(authID string) (string, error) {
	return resolveProfileDir(cliProfilesRoot(), authID)
}

// validateCLIAccount 校验账号是否符合命令行账号结构。
// [参数] sa: 账号结构。
// [返回] 校验错误。
// 最近修改时间：2027-01-01 18:50:00；改动原因：新增，拒绝缺少 profile_dir 或残留旧 Cookie 凭据的账号。
func validateCLIAccount(sa *StoredAuth) error {
	if sa == nil {
		return fmt.Errorf(errMsgAccountEmpty)
	}
	if strings.TrimSpace(sa.AuthID) == "" {
		return fmt.Errorf("账号缺少 auth_id")
	}
	if strings.TrimSpace(sa.ProfileDir) == "" {
		return fmt.Errorf("账号缺少 profile_dir，旧 Cookie 账号需重新扫码登录命令行")
	}
	return nil
}

// profileDirForAccount 返回已校验账号的独立数据目录。
// [参数] sa: 账号结构。
// [返回] 数据目录与错误。
// 最近修改时间：2027-01-01 18:50:00；改动原因：新增，执行器与登录流程统一取账号数据目录。
func profileDirForAccount(sa *StoredAuth) (string, error) {
	if errValidate := validateCLIAccount(sa); errValidate != nil {
		return "", errValidate
	}
	return strings.TrimSpace(sa.ProfileDir), nil
}

// storedAuthUsable 判断账号是否具备可用凭据字段。
// [参数] sa: 账号结构。
// [返回] 存在 profile_dir 时返回 true。
// 最近修改时间：2027-01-01 20:10:00；改动原因：旧 Cookie 账号不再被识别为可用账号。
func storedAuthUsable(sa *StoredAuth) bool {
	if sa == nil {
		return false
	}
	return strings.TrimSpace(sa.ProfileDir) != ""
}

// isLoginInvalidText 判断错误文本是否表示命令行登录态失效。
// [参数] text: 错误文本。
// [返回] 命中登录失效形态时返回 true。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，集中识别登录失效错误文本。
func isLoginInvalidText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	for _, marker := range []string{"login_required", "login required", "not logged in", "未登录", "登录态已失效", "重新扫码登录", "登录已过期", "登录失效", "authentication required"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// setProfileAuthInvalid 按账号数据目录设置或清除待重新登录标记并落盘。
// [参数] profileDir: 账号独立数据目录；invalid: true 标记失效，false 清除标记。
// [返回] 落盘错误；账号目录未登记时不做任何操作并返回 nil。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，登录失效时持久化账号待重新登录状态。
func setProfileAuthInvalid(profileDir string, invalid bool) error {
	profileDir = strings.TrimSpace(profileDir)
	if profileDir == "" {
		return nil
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return errList
	}
	for _, acc := range accounts {
		if acc == nil || strings.TrimSpace(acc.ProfileDir) != profileDir {
			continue
		}
		if acc.AuthInvalid == invalid {
			return nil
		}
		acc.AuthInvalid = invalid
		acc.UpdatedAt = time.Now().Format(time.RFC3339)
		path := strings.TrimSpace(acc.PhysicalPath)
		if path == "" {
			path = filepath.Join(getAccountsDir(), authFileNameOf(acc.AuthID))
		}
		return writeAuthFileDirect(path, acc)
	}
	return nil
}

// probeAuthStatus 执行命令行登录状态探测。
// [参数] ctx: 上下文；binaryPath: 命令行程序路径；profileDir: 账号数据目录。
// [返回] 登录状态与错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：探测到登录失效时标记账号待重新登录，探测成功时清除标记。
func probeAuthStatus(ctx context.Context, binaryPath, profileDir string) (cliAuthStatus, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return cliAuthStatus{}, errEmptyCLIBinaryPath
	}
	if strings.TrimSpace(profileDir) == "" {
		return cliAuthStatus{}, fmt.Errorf("账号数据目录为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, binaryPath, "auth", "status", "--verify")
	setCommandProcessGroup(cmd)
	cmd.Env = applyProfileEnv(os.Environ(), profileDir)
	var stdout cappedBuffer
	stdout.max = 64 * 1024
	var stderr cappedBuffer
	stderr.max = 64 * 1024
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	errRun := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return cliAuthStatus{}, fmt.Errorf("探测登录状态取消或超时：%w", ctxErr)
	}
	outText := strings.TrimSpace(stdout.String())
	errText := strings.TrimSpace(stderr.String())
	combined := strings.TrimSpace(strings.Join([]string{outText, errText}, "\n"))
	if errRun != nil {
		if isLoginInvalidText(combined) {
			if errMark := setProfileAuthInvalid(profileDir, true); errMark != nil {
				return cliAuthStatus{LoggedIn: false, Message: combined}, errMark
			}
			return cliAuthStatus{LoggedIn: false, Message: combined}, nil
		}
		return cliAuthStatus{}, fmt.Errorf("探测登录状态失败：%w；%s", errRun, combined)
	}
	if !strings.Contains(outText, cliLoginSuccessStatus) && !strings.Contains(outText, "已通过验证") && !strings.Contains(outText, "已登录") {
		return cliAuthStatus{}, fmt.Errorf("无法确认登录状态：%s", combined)
	}
	if errClear := setProfileAuthInvalid(profileDir, false); errClear != nil {
		return cliAuthStatus{}, errClear
	}
	status := cliAuthStatus{LoggedIn: true, Message: outText}
	for _, line := range strings.Split(outText, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"用户 ID：", "用户 ID:", "用户ID：", "用户ID:"} {
			if strings.HasPrefix(line, prefix) {
				status.UserID = strings.TrimSpace(strings.TrimPrefix(line, prefix))
			}
		}
	}
	return status, nil
}
