package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCLIAuthProfileDir 校验账号独立数据目录生成与非法标识拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:53:00；改动原因：新增，锁定每账号独立 profile_dir。
func TestCLIAuthProfileDir(t *testing.T) {
	root := t.TempDir()
	dir, errResolve := resolveProfileDir(root, "doubao-acct0001.json")
	if errResolve != nil {
		t.Fatalf("生成账号数据目录失败：%v", errResolve)
	}
	if dir != filepath.Join(root, "doubao-acct0001") {
		t.Fatalf("数据目录路径不符：%q", dir)
	}
	if info, errStat := os.Stat(dir); errStat != nil || !info.IsDir() {
		t.Fatalf("数据目录未创建：%v", errStat)
	}
	if _, errBad := resolveProfileDir(root, "../escape"); errBad == nil {
		t.Fatal("路径穿越账号标识应被拒绝")
	}
	if _, errEmpty := resolveProfileDir(root, ""); errEmpty == nil {
		t.Fatal("空账号标识应被拒绝")
	}
}

// TestCLIAuthValidateAccount 校验命令行账号结构与旧 Cookie 凭据拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:53:00；改动原因：新增，覆盖 AC-09 账号字段与凭据校验。
func TestCLIAuthValidateAccount(t *testing.T) {
	valid := &StoredAuth{AuthID: "doubao-acct0002", ProfileDir: t.TempDir(), Label: "命令行账号", UserID: 123, Disabled: false, UpdatedAt: "2027-01-01T18:50:00+08:00"}
	if errValid := validateCLIAccount(valid); errValid != nil {
		t.Fatalf("合法命令行账号不应报错：%v", errValid)
	}
	dir, errProfile := profileDirForAccount(valid)
	if errProfile != nil || dir != valid.ProfileDir {
		t.Fatalf("账号数据目录解析不符：dir=%q err=%v", dir, errProfile)
	}
	if errLegacyOnly := validateCLIAccount(&StoredAuth{AuthID: "doubao-old0001"}); errLegacyOnly == nil {
		t.Fatal("缺少 profile_dir 的旧账号必须被拒绝")
	}
}

// TestCLIAuthProbeStatus 校验命令行登录状态探测的成功、未登录与失败形态。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:53:00；改动原因：新增，覆盖登录状态探测输出解析。
func TestCLIAuthProbeStatus(t *testing.T) {
	profileDir := t.TempDir()
	okScript := writeTestCLIScript(t, "printf '登录成功，账号已通过验证\\n用户 ID：3032885410667130\\n设备 ID：85089597304490\\n'")
	status, errProbe := probeAuthStatus(context.Background(), okScript, profileDir)
	if errProbe != nil || !status.LoggedIn || status.UserID != "3032885410667130" {
		t.Fatalf("登录成功探测结果不符：status=%+v err=%v", status, errProbe)
	}
	notLogin := writeTestCLIScript(t, "echo 'login_required: 当前未登录，请运行 doubao login 登录' >&2\nexit 4")
	status, errProbe = probeAuthStatus(context.Background(), notLogin, profileDir)
	if errProbe != nil || status.LoggedIn || !strings.Contains(status.Message, "login_required") {
		t.Fatalf("未登录状态应返回 false 且无错误：status=%+v err=%v", status, errProbe)
	}
	broken := writeTestCLIScript(t, "echo boom >&2\nexit 3")
	if _, errBroken := probeAuthStatus(context.Background(), broken, profileDir); errBroken == nil {
		t.Fatal("未知执行失败应返回错误")
	}
}

// TestAuthFileCLIAccountRoundTrip 校验命令行账号字段读写往返与旧凭据写入拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:53:00；改动原因：新增，覆盖账号文件新结构往返与兼容读取。
func TestAuthFileCLIAccountRoundTrip(t *testing.T) {
	dir := isolateAccounts(t)
	profileDir, errProfile := profileDirForAuthID("doubao-cli0001")
	if errProfile != nil {
		t.Fatalf("生成账号数据目录失败：%v", errProfile)
	}
	account := &StoredAuth{
		Type:       providerName,
		Provider:   providerName,
		AuthID:     "doubao-cli0001",
		ProfileDir: profileDir,
		Label:      "命令行测试账号",
		UserID:     3032885410667130,
		Disabled:   false,
		UpdatedAt:  "2027-01-01T18:50:00+08:00",
	}
	target := filepath.Join(dir, account.AuthID+".json")
	if errWrite := writeAuthFileDirect(target, account); errWrite != nil {
		t.Fatalf("写入命令行账号失败：%v", errWrite)
	}
	raw, errRead := os.ReadFile(target)
	if errRead != nil {
		t.Fatalf("读取账号文件失败：%v", errRead)
	}
	var disk StoredAuth
	if errUnmarshal := json.Unmarshal(raw, &disk); errUnmarshal != nil {
		t.Fatalf("账号文件 JSON 解析失败：%v", errUnmarshal)
	}
	if disk.AuthID != account.AuthID || disk.ProfileDir != account.ProfileDir || disk.Label != account.Label || disk.UserID != account.UserID || disk.Disabled != account.Disabled || disk.UpdatedAt != account.UpdatedAt {
		t.Fatalf("账号字段往返不一致：%+v", disk)
	}
	if errValidate := validateCLIAccount(&disk); errValidate != nil {
		t.Fatalf("回读账号应通过校验：%v", errValidate)
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		t.Fatalf("列出账号失败：%v", errList)
	}
	found := false
	for _, sa := range accounts {
		if sa.AuthID == account.AuthID {
			found = true
		}
	}
	if !found {
		t.Fatal("新结构账号应被 listAllAuthFiles 列出")
	}

	mixedPath := filepath.Join(dir, "doubao-mix0002.json")
	mixedDoc, _ := json.Marshal(map[string]any{
		"type":                providerName,
		"provider":            providerName,
		"auth_id":             "doubao-mix0002",
		"profile_dir":         t.TempDir(),
		"label":               "混合旧字段账号",
		legacyCredentialKey(): "sessionid=x",
	})
	if errWrite := os.WriteFile(mixedPath, mixedDoc, 0o600); errWrite != nil {
		t.Fatalf("写入混合账号夹具失败：%v", errWrite)
	}
	if _, errRead := readAuthFile(mixedPath); errRead == nil {
		t.Fatal("携带旧 Cookie 字段的账号文件读取必须被拒绝")
	}
}
