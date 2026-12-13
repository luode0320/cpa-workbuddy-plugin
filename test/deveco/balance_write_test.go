package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 余额禁用落盘（2026-12-13）。
//
// 判据：只改 disabled、自有归属键与 note；令牌与到期字段逐字不动；
// 写盘必须原子替换且权限为 0600；手动禁用的账号不得被自动解禁。

// sampleCredential 是测试用的凭据样本。
func sampleCredential() []byte {
	return []byte(`{
  "type": "deveco-provider",
  "uid": "u-1",
  "nickname": "dev",
  "disabled": false,
  "expires_at": 1893456000,
  "access_token": "TOKEN-VALUE-abc",
  "refresh_token": "REFRESH-VALUE-xyz",
  "note": "original note",
  "auth": {"accessToken": "TOKEN-VALUE-abc", "jwtToken": "JWT-VALUE", "expiresAt": 1893456000},
  "account": {"uid": "u-1", "name": "dev"}
}`)
}

// TestApplyBalanceStateDisablesCredential 验证禁用落盘后的内容。
func TestApplyBalanceStateDisablesCredential(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	result, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true})
	if err != nil {
		t.Fatalf("applyBalanceState: %v", err)
	}
	if !result.Changed {
		t.Fatal("Changed = false, want true")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if obj["disabled"] != true {
		t.Errorf("disabled = %v, want true", obj["disabled"])
	}
	guard, ok := obj[balanceGuardStateKey].(map[string]any)
	if !ok {
		t.Fatalf("guard key is missing: %v", obj)
	}
	if guard["disabled"] != true {
		t.Errorf("guard.disabled = %v, want true", guard["disabled"])
	}
	if guard["state"] != balanceStateExhausted {
		t.Errorf("guard.state = %v, want %q", guard["state"], balanceStateExhausted)
	}
}

// TestApplyBalanceStateKeepsOtherFieldsVerbatim 验证未受管字段逐字不动。
//
// 令牌与到期字段一旦被改写，账号会当场失效。
func TestApplyBalanceStateKeepsOtherFieldsVerbatim(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true}); err != nil {
		t.Fatalf("applyBalanceState: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if obj["access_token"] != "TOKEN-VALUE-abc" {
		t.Errorf("access_token = %v, want the original value", obj["access_token"])
	}
	if obj["refresh_token"] != "REFRESH-VALUE-xyz" {
		t.Errorf("refresh_token = %v, want the original value", obj["refresh_token"])
	}
	if obj["expires_at"] != float64(1893456000) {
		t.Errorf("expires_at = %v, want 1893456000", obj["expires_at"])
	}
	if obj["uid"] != "u-1" {
		t.Errorf("uid = %v, want u-1", obj["uid"])
	}
	if obj["nickname"] != "dev" {
		t.Errorf("nickname = %v, want dev", obj["nickname"])
	}
	auth, ok := obj["auth"].(map[string]any)
	if !ok {
		t.Fatalf("auth is missing: %v", obj)
	}
	if auth["jwtToken"] != "JWT-VALUE" {
		t.Errorf("auth.jwtToken = %v, want the original value", auth["jwtToken"])
	}
	if obj["note"] != balanceNote(true) {
		t.Errorf("note = %v, want the balance guard fingerprint %q", obj["note"], balanceNote(true))
	}
}

// TestApplyBalanceStateRestoresCredential 验证恢复落盘。
func TestApplyBalanceStateRestoresCredential(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	disabled := strings.Replace(string(sampleCredential()), "\"disabled\": false", "\"disabled\": true", 1)
	if err := os.WriteFile(path, []byte(disabled), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	result, err := applyBalanceState(balanceWriteParams{Path: path, Raw: []byte(disabled), Disabled: false})
	if err != nil {
		t.Fatalf("applyBalanceState: %v", err)
	}
	if !result.Changed {
		t.Fatal("Changed = false, want true")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if obj["disabled"] != false {
		t.Errorf("disabled = %v, want false", obj["disabled"])
	}
	guard, ok := obj[balanceGuardStateKey].(map[string]any)
	if !ok {
		t.Fatalf("guard key is missing: %v", obj)
	}
	if guard["disabled"] != false {
		t.Errorf("guard.disabled = %v, want false", guard["disabled"])
	}
}

// TestApplyBalanceStateIsIdempotent 验证重复写入不重复改动。
func TestApplyBalanceStateIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true}); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	result, err := applyBalanceState(balanceWriteParams{Path: path, Raw: first, Disabled: true})
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if result.Changed {
		t.Error("Changed = true on the second identical write, want false")
	}
}

// TestApplyBalanceStateSetsFilePermission 验证落盘文件权限为 0600。
//
// Windows 的 os.Chmod 不实现 Unix 权限位，权限恒为 0666；
// 生产跑在 Linux 容器里，权限位在那里才生效，因此按平台分别断言。
func TestApplyBalanceStateSetsFilePermission(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o644); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true}); err != nil {
		t.Fatalf("applyBalanceState: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat credential: %v", err)
	}
	mode := info.Mode().Perm()
	if runtime.GOOS == "windows" {
		if mode&0o600 != 0o600 {
			t.Errorf("file mode = %o, want the owner bits set", mode)
		}
		return
	}
	if mode != 0o600 {
		t.Errorf("file mode = %o, want 600", mode)
	}
}

// TestApplyBalanceStateLeavesNoTempFile 验证原子替换不留临时文件。
func TestApplyBalanceStateLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true}); err != nil {
		t.Fatalf("applyBalanceState: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("temporary file left behind: %s", entry.Name())
		}
	}
}

// TestApplyBalanceStateRejectsRelativePath 验证相对路径被拒。
//
// 相对路径会写到进程工作目录，不是凭据真实位置。
// 夹具用合法 JSON 且让父目录真实存在：
// 否则写盘会因为「父目录不存在」而失败，
// 断言会变成假通过，路径检查形同虚设。
func TestApplyBalanceStateRejectsRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("relative.json", sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: "relative.json", Raw: sampleCredential(), Disabled: true}); err == nil {
		t.Fatal("want error for a relative path, got nil")
	}
}

// TestApplyBalanceStateRejectsBrokenJSON 验证坏 JSON 被拒。
func TestApplyBalanceStateRejectsBrokenJSON(t *testing.T) {
	if _, err := applyBalanceState(balanceWriteParams{Path: "/tmp/x.json", Raw: []byte(`not-json`), Disabled: true}); err == nil {
		t.Fatal("want error for broken JSON, got nil")
	}
}

// TestWriteAuthFileAtomicReplacesWholeFile 验证整份文件被替换而不是追加。
//
// 直接覆盖写会在文件尾部追加，半写状态下会留下新旧两份凭据；
// 替换写必须让旧内容彻底消失。
func TestWriteAuthFileAtomicReplacesWholeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, []byte("OLD-CONTENT-THAT-MUST-DISAPPEAR"), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := writeAuthFileAtomic(path, []byte("NEW")); err != nil {
		t.Fatalf("writeAuthFileAtomic: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if string(raw) != "NEW" {
		t.Errorf("content = %q, want the replaced content %q", raw, "NEW")
	}
	if strings.Contains(string(raw), "OLD-CONTENT") {
		t.Error("the previous content is still present, want a whole-file replacement")
	}
}

// TestWriteAuthFileAtomicReplacesSymlinkInsteadOfFollowingIt 验证替换不跟随符号链接。
//
// rename 不跟随符号链接：它把链接本身换成一个普通文件，
// 链接指向的旧凭据原封不动。
// 直接覆盖写会跟随链接：改掉的是链接目标的真实凭据。
//
// 这条判据把「原子替换」和「就地覆盖」区分开：
// 前者只动目标路径这一项，后者会改到路径背后真正的凭据文件。
func TestWriteAuthFileAtomicReplacesSymlinkInsteadOfFollowingIt(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	link := filepath.Join(dir, "deveco-u-1.json")
	const original = "OLD-CONTENT-MUST-SURVIVE"
	if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink is not available: %v", err)
	}
	if err := writeAuthFileAtomic(link, []byte("NEW")); err != nil {
		t.Fatalf("writeAuthFileAtomic: %v", err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(raw) != original {
		t.Errorf("target content = %q, want the original content %q", raw, original)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Error("the link must be replaced by a regular file, want the symlink itself replaced")
	}
}

// TestWriteAuthFileAtomicKeepsOldFileWhenReplaceFails 验证替换失败时旧凭据完好。
//
// 原子替换的关键收益：写盘中途失败时凭据文件仍是旧内容，
// 而不是半截新内容。直接覆盖写会在写失败后留下被截断的文件，
// 凭据就此报废。
//
// 判据依赖「非 root 用户 + 目录不可写」：
// root 会绕过目录权限，两条路径都会成功，断言会失去区分力。
func TestWriteAuthFileAtomicKeepsOldFileWhenReplaceFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has no unix directory permission semantics")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions; run this case as a non-root user")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	const original = "OLD-CONTENT-MUST-SURVIVE"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700)
	})
	if err := writeAuthFileAtomic(path, []byte("NEW")); err == nil {
		t.Fatal("want error when the target directory is read-only, got nil")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if string(raw) != original {
		t.Errorf("content = %q, want the original content %q", raw, original)
	}
}

// TestWriteAuthFileAtomicKeepsOwnerOnlyPermission 验证替换后权限仍是 0600。
//
// 覆盖写沿用目标文件原有权限，rename 替换在部分平台同样保留旧权限；
// 凭据因此可能变成 0644，必须由替换后的 chmod 收口。
func TestWriteAuthFileAtomicKeepsOwnerOnlyPermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows does not implement unix permission bits")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := writeAuthFileAtomic(path, []byte("new")); err != nil {
		t.Fatalf("writeAuthFileAtomic: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat credential: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("file mode = %o, want 600", mode)
	}
}

// TestApplyBalanceStateKeepsFirstExhaustedAt 验证重复写入保留首次耗尽时刻。
//
// 耗尽时刻记录的是首次判定时刻；若每次落盘都刷新成当前时间，
// 同一状态的内容会在跨秒后变成不同正文，幂等写入被误判成已变化。
// 用例不依赖真实时钟：先落一次耗尽，再读回正文比对 exhausted_at 是否保持不变。
func TestApplyBalanceStateKeepsFirstExhaustedAt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deveco-u-1.json")
	if err := os.WriteFile(path, sampleCredential(), 0o600); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if _, err := applyBalanceState(balanceWriteParams{Path: path, Raw: sampleCredential(), Disabled: true}); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	var firstObj map[string]any
	if err := json.Unmarshal(first, &firstObj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	firstGuard, ok := firstObj[balanceGuardStateKey].(map[string]any)
	if !ok {
		t.Fatalf("guard key is missing: %v", firstObj)
	}
	firstAt, _ := firstGuard["exhausted_at"].(string)
	if firstAt == "" {
		t.Fatal("exhausted_at is missing after the first apply")
	}
	// 第二次写入读取的是上一次的正文，保留首次耗尽时刻后内容必须完全一致。
	result, err := applyBalanceState(balanceWriteParams{Path: path, Raw: first, Disabled: true})
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if result.Changed {
		t.Error("Changed = true on the second identical write, want false")
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credential: %v", err)
	}
	var secondObj map[string]any
	if err := json.Unmarshal(second, &secondObj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	secondGuard, ok := secondObj[balanceGuardStateKey].(map[string]any)
	if !ok {
		t.Fatalf("guard key is missing: %v", secondObj)
	}
	secondAt, _ := secondGuard["exhausted_at"].(string)
	if secondAt != firstAt {
		t.Errorf("exhausted_at = %q, want the first value %q", secondAt, firstAt)
	}
}

// TestWriteAuthFileAtomicRejectsRelativePath 验证原子写盘拒绝相对路径。
//
// 父目录必须真实存在，否则写盘会因为目录缺失而失败，
// 断言会变成假通过。
func TestWriteAuthFileAtomicRejectsRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := writeAuthFileAtomic("relative.json", []byte("x")); err == nil {
		t.Fatal("want error for a relative path, got nil")
	}
}
