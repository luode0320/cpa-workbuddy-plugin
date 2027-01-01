package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// setupErrorMappingAccount 在隔离账号目录中写入一个命令行测试账号。
// [参数] t: 测试上下文；authID: 账号标识；profileDir: 账号数据目录。
// [返回] 账号文件路径。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，验证登录失效标记的落盘与清除。
func setupErrorMappingAccount(t *testing.T, authID, profileDir string) string {
	t.Helper()
	dir := isolateAccounts(t)
	account := &StoredAuth{
		Type:       providerName,
		Provider:   providerName,
		AuthID:     authID,
		ProfileDir: profileDir,
		Label:      "错误映射测试账号",
		CreatedAt:  "2027-01-01T22:00:00+08:00",
		UpdatedAt:  "2027-01-01T22:00:00+08:00",
	}
	target := filepath.Join(dir, authID+".json")
	if errWrite := writeAuthFileDirect(target, account); errWrite != nil {
		t.Fatalf("写入测试账号失败：%v", errWrite)
	}
	return target
}

// readErrorMappingAccount 读取账号文件中的持久化结构。
// [参数] t: 测试上下文；path: 账号文件路径。
// [返回] 账号结构。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，断言账号失效标记。
func readErrorMappingAccount(t *testing.T, path string) StoredAuth {
	t.Helper()
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		t.Fatalf("读取账号文件失败：%v", errRead)
	}
	var account StoredAuth
	if errUnmarshal := json.Unmarshal(raw, &account); errUnmarshal != nil {
		t.Fatalf("解析账号文件失败：%v", errUnmarshal)
	}
	return account
}

// extractPluginABIError 断言错误为宿主契约错误并返回该对象。
// [参数] t: 测试上下文；err: 待检查错误。
// [返回] 宿主契约错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，统一错误映射断言。
func extractPluginABIError(t *testing.T, err error) *pluginabi.Error {
	t.Helper()
	var abiErr *pluginabi.Error
	if !errors.As(err, &abiErr) || abiErr == nil {
		t.Fatalf("错误应为宿主契约错误：%v", err)
	}
	return abiErr
}

// TestErrorMapping 校验登录失效、权限拒绝、启动失败、结果错误与超时的宿主错误映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，覆盖 TEST-04 与 AC-14 的 401、403、5xx 断言。
func TestErrorMapping(t *testing.T) {
	prevCfg := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prevCfg) })
	activeConfig.Store(defaultConfig())

	t.Run("登录失效映射401并标记待重新登录", func(t *testing.T) {
		profileDir := t.TempDir()
		accountPath := setupErrorMappingAccount(t, "doubao-errlogin401", profileDir)
		script := writeTestCLIScript(t, `cat >/dev/null
echo 'login_required: 未登录，请运行 doubao login 登录' >&2
exit 4`)
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(script, profileDir, t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus != http.StatusUnauthorized {
			t.Fatalf("登录失效状态码应为 401，实际 %d", abiErr.HTTPStatus)
		}
		if !abiErr.CredentialScoped {
			t.Fatalf("登录失效应为凭据级错误：%+v", abiErr)
		}
		account := readErrorMappingAccount(t, accountPath)
		if !account.AuthInvalid {
			t.Fatalf("登录失效后账号应标记待重新登录：%+v", account)
		}
		listRaw, errList := handleListAccounts()
		if errList != nil {
			t.Fatalf("账号列表读取失败：%v", errList)
		}
		if body := decodeMgmtBody(t, listRaw); !strings.Contains(body, `"auth_state":"expired"`) {
			t.Fatalf("账号列表应显示待重新登录状态：%s", body)
		}
	})

	t.Run("登录探测失效标记与成功清除", func(t *testing.T) {
		profileDir := t.TempDir()
		accountPath := setupErrorMappingAccount(t, "doubao-errprobe401", profileDir)
		notLogin := writeTestCLIScript(t, "echo 'login_required: 未登录' >&2\nexit 4")
		status, errProbe := probeAuthStatus(context.Background(), notLogin, profileDir)
		if errProbe != nil || status.LoggedIn {
			t.Fatalf("失效探测应返回未登录且无错误：status=%+v err=%v", status, errProbe)
		}
		if account := readErrorMappingAccount(t, accountPath); !account.AuthInvalid {
			t.Fatalf("探测失效后账号应标记待重新登录：%+v", account)
		}
		okScript := writeTestCLIScript(t, "printf '登录成功，账号已通过验证\\n用户 ID：123456\\n'")
		status, errProbe = probeAuthStatus(context.Background(), okScript, profileDir)
		if errProbe != nil || !status.LoggedIn {
			t.Fatalf("成功探测应返回已登录：status=%+v err=%v", status, errProbe)
		}
		if account := readErrorMappingAccount(t, accountPath); account.AuthInvalid {
			t.Fatalf("探测成功后应清除待重新登录标记：%+v", account)
		}
	})

	t.Run("启动失败映射5xx", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-doubao")
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(missing, t.TempDir(), t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus < 500 || abiErr.HTTPStatus >= 600 {
			t.Fatalf("启动失败应映射 5xx，实际 %d", abiErr.HTTPStatus)
		}
	})

	t.Run("结果错误映射5xx", func(t *testing.T) {
		script := writeTestCLIScript(t, `cat >/dev/null
printf '{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["模型不支持"],"error":{"code":"invalid_arguments"}}\n'`)
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(script, t.TempDir(), t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus < 500 || abiErr.HTTPStatus >= 600 {
			t.Fatalf("结果错误应映射 5xx，实际 %d", abiErr.HTTPStatus)
		}
		if !strings.Contains(abiErr.Message, "invalid_arguments") {
			t.Fatalf("结果错误消息应保留命令行错误码：%q", abiErr.Message)
		}
	})

	t.Run("权限拒绝映射403", func(t *testing.T) {
		script := writeTestCLIScript(t, `cat >/dev/null
printf '{"type":"result","subtype":"error_during_execution","is_error":true,"error":{"code":"permission_denied","message":"permission denied"}}\n'`)
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(script, t.TempDir(), t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus != http.StatusForbidden {
			t.Fatalf("权限拒绝状态码应为 403，实际 %d", abiErr.HTTPStatus)
		}
		if abiErr.Code != pluginabi.ErrorCodeRequestScoped || abiErr.CredentialScoped {
			t.Fatalf("权限拒绝应按请求级错误返回：%+v", abiErr)
		}
	})

	t.Run("超时映射5xx", func(t *testing.T) {
		mapped := mapCLIError(fmt.Errorf("命令行程序执行取消或超时：%w", context.DeadlineExceeded))
		abiErr := extractPluginABIError(t, mapped)
		if abiErr.HTTPStatus < 500 || abiErr.HTTPStatus >= 600 {
			t.Fatalf("超时应映射 5xx，实际 %d", abiErr.HTTPStatus)
		}
		if !errors.Is(mapped, context.DeadlineExceeded) {
			t.Fatalf("超时映射后应保留原始错误：%v", mapped)
		}
	})
}

// TestRateLimitMapping 校验限流、容量不足与队列超限的 429 与重试秒数映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，覆盖 TEST-05 与 AC-14 的 429 断言。
func TestRateLimitMapping(t *testing.T) {
	prevCfg := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prevCfg) })
	activeConfig.Store(defaultConfig())

	t.Run("限流映射429并携带重试秒数", func(t *testing.T) {
		script := writeTestCLIScript(t, `cat >/dev/null
printf '{"type":"result","subtype":"error_during_execution","is_error":true,"error":{"code":"rate_limit_exceeded","message":"too many requests, retry_after=7"}}\n'`)
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(script, t.TempDir(), t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus != http.StatusTooManyRequests {
			t.Fatalf("限流状态码应为 429，实际 %d", abiErr.HTTPStatus)
		}
		if abiErr.RetryAfterSeconds != 7 {
			t.Fatalf("应解析错误文本中的重试秒数 7，实际 %d", abiErr.RetryAfterSeconds)
		}
		if !abiErr.Retryable {
			t.Fatalf("限流错误应标记可重试：%+v", abiErr)
		}
		if abiErr.CredentialScoped {
			t.Fatalf("默认限流不应冷却整个凭据：%+v", abiErr)
		}
	})

	t.Run("容量不足映射429默认重试秒数", func(t *testing.T) {
		script := writeTestCLIScript(t, `cat >/dev/null
printf '{"type":"result","subtype":"error_during_execution","is_error":true,"error":{"code":"server_busy","message":"capacity exhausted"}}\n'`)
		_, errRun := runOneShot(context.Background(), newOneShotTestRequest(script, t.TempDir(), t.TempDir()))
		abiErr := extractPluginABIError(t, errRun)
		if abiErr.HTTPStatus != http.StatusTooManyRequests || abiErr.RetryAfterSeconds <= 0 {
			t.Fatalf("容量不足应映射 429 并携带重试秒数：%+v", abiErr)
		}
	})

	t.Run("超过队列上限返回429", func(t *testing.T) {
		cfg := defaultConfig()
		cfg.MaxProcesses = 1
		cfg.MaxQueue = 0
		activeConfig.Store(cfg)
		script := writeTestCLIScript(t, `cat >/dev/null
printf 'start\n' >> "$XDG_DATA_HOME/starts"
while [ ! -f "$XDG_DATA_HOME/go" ]; do
  sleep 0.02
done
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":{"type":"text","content":"ok"}}\n'`)
		xdgDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancel, &wg)
		first := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitForStartLines(t, filepath.Join(xdgDir, "starts"), 1)
		_, errFull := runOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()))
		abiErr := extractPluginABIError(t, errFull)
		if abiErr.HTTPStatus != http.StatusTooManyRequests {
			t.Fatalf("超过队列上限应返回 429，实际 %d", abiErr.HTTPStatus)
		}
		if !abiErr.Retryable || abiErr.RetryAfterSeconds <= 0 {
			t.Fatalf("队列超限应携带可重试提示：%+v", abiErr)
		}
		if errWrite := os.WriteFile(filepath.Join(xdgDir, "go"), []byte("go"), 0o600); errWrite != nil {
			t.Fatalf("写入放行标记失败：%v", errWrite)
		}
		out := waitOneShotOutcome(t, first, "占位请求")
		if out.err != nil {
			t.Fatalf("占位请求应成功：%v", out.err)
		}
	})
}

// reconfigExecOutcome 汇总一次热更新测试执行结果。
type reconfigExecOutcome struct {
	// raw 是执行响应字节。
	raw []byte
	// err 是执行错误。
	err error
}

// TestReconfigure 校验配置热更新后新请求立即使用新值、既有请求按原配置运行。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，覆盖 AC-14 配置热更新。
func TestReconfigure(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "reconfig.log")
	goPath := filepath.Join(dir, "reconfig.go")
	workRoot := filepath.Join(dir, "work")
	t.Setenv("TEST_RECONFIG_LOG", logPath)
	t.Setenv("TEST_RECONFIG_GO", goPath)

	scriptBody := `if [ "$1" = "model" ] && [ "$2" = "list" ]; then
cat <<'JSON'
` + testCLIModelListJSON + `
JSON
exit 0
fi
printf 'args=%s\n' "$*" >> "$TEST_RECONFIG_LOG"
cat >/dev/null
while [ ! -f "$TEST_RECONFIG_GO" ]; do
  sleep 0.02
done
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-reconfig","result":{"type":"text","content":"ok"}}\n'`
	script := writeTestCLIScript(t, scriptBody)

	prevCfg := currentConfig()
	baseCfg := defaultConfig()
	baseCfg.CLIPath = script
	baseCfg.CLIWorkdir = workRoot
	baseCfg.PermissionMode = permissionModeAskAlways
	baseCfg.DefaultEffort = "low"
	activeConfig.Store(baseCfg)
	resetCLIModelCache()
	t.Cleanup(func() {
		activeConfig.Store(prevCfg)
		resetCLIModelCache()
	})

	profileDir := t.TempDir()
	storage, errStorage := json.Marshal(StoredAuth{AuthID: "doubao-reconfig01", ProfileDir: profileDir})
	if errStorage != nil {
		t.Fatalf("序列化账号失败：%v", errStorage)
	}
	payload := `{"model":"doubao/deepseek-v4.1-flash","messages":[{"role":"user","content":"请回答"}]}`
	raw := cliTestRequest(t, "openai", payload, storage, "")

	firstCh := make(chan reconfigExecOutcome, 1)
	go func() {
		out, errExec := executorExecute(raw)
		firstCh <- reconfigExecOutcome{raw: out, err: errExec}
	}()
	waitForStartLines(t, logPath, 1)

	reconfigYAML := strings.Join([]string{
		"cli_path: " + script,
		"cli_workdir: " + workRoot,
		"permission_mode: ask_risky",
		"default_effort: high",
		"max_processes: 4",
		"max_queue: 16",
	}, "\n")
	if errReconfig := configurePlugin(mustJSON(t, map[string]any{"config_yaml": []byte(reconfigYAML)})); errReconfig != nil {
		t.Fatalf("配置热更新失败：%v", errReconfig)
	}
	secondCh := make(chan reconfigExecOutcome, 1)
	go func() {
		out, errExec := executorExecute(raw)
		secondCh <- reconfigExecOutcome{raw: out, err: errExec}
	}()
	waitForStartLines(t, logPath, 2)

	if errWrite := os.WriteFile(goPath, []byte("go"), 0o600); errWrite != nil {
		t.Fatalf("写入放行标记失败：%v", errWrite)
	}
	first := waitReconfigureOutcome(t, firstCh, "既有请求")
	second := waitReconfigureOutcome(t, secondCh, "新请求")
	firstEnv := decodeCLIEnvelope(t, first.raw)
	secondEnv := decodeCLIEnvelope(t, second.raw)
	if !strings.Contains(string(firstEnv.Result.Payload), "ok") || !strings.Contains(string(secondEnv.Result.Payload), "ok") {
		t.Fatalf("两个请求都应返回成功文本：first=%s second=%s", string(firstEnv.Result.Payload), string(secondEnv.Result.Payload))
	}

	logRaw, errRead := os.ReadFile(logPath)
	if errRead != nil {
		t.Fatalf("读取调用日志失败：%v", errRead)
	}
	lines := nonEmptyLines(string(logRaw))
	if len(lines) < 2 {
		t.Fatalf("应记录两次调用参数，实际 %d 行：%v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "--permission-mode ask_always") || !strings.Contains(lines[0], "--effort low") {
		t.Fatalf("既有请求应继续使用旧配置：%s", lines[0])
	}
	if !strings.Contains(lines[1], "--permission-mode ask_risky") || !strings.Contains(lines[1], "--effort high") {
		t.Fatalf("热更新后的新请求应立即使用新配置：%s", lines[1])
	}
}

// waitReconfigureOutcome 等待热更新测试的执行结果。
// [参数] t: 测试上下文；ch: 结果通道；name: 请求名称。
// [返回] 执行输出与错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，带超时的执行结果等待。
func waitReconfigureOutcome(t *testing.T, ch <-chan reconfigExecOutcome, name string) reconfigExecOutcome {
	t.Helper()
	select {
	case out := <-ch:
		if out.err != nil {
			t.Fatalf("%s 执行失败：%v", name, out.err)
		}
		return out
	case <-time.After(5 * time.Second):
		t.Fatalf("%s 等待结果超时", name)
		return reconfigExecOutcome{}
	}
}

// nonEmptyLines 返回文本中的非空行。
// [参数] text: 原始文本。
// [返回] 非空行切片。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，解析热更新调用日志。
func nonEmptyLines(text string) []string {
	lines := make([]string, 0, 2)
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}
