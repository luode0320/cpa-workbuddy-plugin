package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// setTestACPConfig 设置会话通道测试配置并在测试结束时恢复配置与关闭进程池。
// [参数] t: 测试上下文；transport: 传输方式；maxProcesses: 单账号并发上限；warmProcesses: 预热进程数；idleMinutes: 空闲回收分钟；maxQueue: 队列上限。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，进程池用例统一配置夹具与清理。
func setTestACPConfig(t *testing.T, transport string, maxProcesses, warmProcesses, idleMinutes, maxQueue int) {
	t.Helper()
	prevCfg := currentConfig()
	t.Cleanup(func() {
		activeConfig.Store(prevCfg)
		acpProcessPool.closeAll()
	})
	cfg := defaultConfig()
	cfg.CLITransport = transport
	cfg.MaxProcesses = maxProcesses
	cfg.WarmProcesses = warmProcesses
	cfg.IdleTimeoutMinutes = idleMinutes
	cfg.MaxQueue = maxQueue
	activeConfig.Store(cfg)
	acpProcessPool.closeAll()
}

// acpPoolEntryCount 返回当前进程池条目总数。
// [参数] 无。
// [返回] 条目总数。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，上限断言读取池内常驻条目。
func acpPoolEntryCount() int {
	acpProcessPool.mu.Lock()
	defer acpProcessPool.mu.Unlock()
	count := 0
	for _, list := range acpProcessPool.entries {
		count += len(list)
	}
	return count
}

// acpPoolAccountResident 返回指定账号当前常驻与创建中的池条目数。
// [参数] account: 账号数据目录。
// [返回] 条目数。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，按账号断言常驻进程上限。
func acpPoolAccountResident(account string) int {
	acpProcessPool.mu.Lock()
	defer acpProcessPool.mu.Unlock()
	return acpProcessPool.accountResidentLocked(account)
}

// TestACPPool 校验传输开关默认值、进程池预热、复用、上限约束、空闲回收与异常退出补位。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，覆盖 AC-16 进程池与传输灰度断言。
func TestACPPool(t *testing.T) {
	t.Run("默认传输为stream-json", func(t *testing.T) {
		setTestACPConfig(t, cliTransportStreamJSON, defaultMaxProcesses, defaultWarmProcesses, defaultIdleTimeoutMinutes, defaultMaxQueue)
		if defaultConfig().CLITransport != cliTransportStreamJSON || defaultCLITransport != cliTransportStreamJSON {
			t.Fatalf("默认传输应为 stream-json：default=%q const=%q", defaultConfig().CLITransport, defaultCLITransport)
		}
		script := writeTestCLIScript(t, `cat >/dev/null
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"stream","result":{"type":"text","content":"stream-ok"}}\n'`)
		result, errRun := runOneShot(context.Background(), oneShotRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    t.TempDir(),
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "hi",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		})
		if errRun != nil || result.Text != "stream-ok" {
			t.Fatalf("默认传输应走一次性流式路径：result=%+v err=%v", result, errRun)
		}
		if got := acpPoolEntryCount(); got != 0 {
			t.Fatalf("默认传输不应创建会话通道池进程：%d", got)
		}
	})

	t.Run("acp开关启用预热与进程复用", func(t *testing.T) {
		setTestACPConfig(t, cliTransportACP, 4, 2, 30, 4)
		script, xdgDir := writeTestACPServer(t, "pool")
		startsPath := filepath.Join(xdgDir, "pool_starts")
		req := oneShotRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "hi",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		}
		first, errFirst := runOneShot(context.Background(), req)
		if errFirst != nil || first.Text != "pool-ok" || first.SessionID != "pool-sess-1" {
			t.Fatalf("首次会话通道请求失败：result=%+v err=%v", first, errFirst)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("预热后常驻进程应为 2，实际 %d", got)
		}
		if got := acpPoolAccountResident(xdgDir); got != 2 {
			t.Fatalf("预热后账号常驻条目应为 2，实际 %d", got)
		}
		second, errSecond := runOneShot(context.Background(), req)
		if errSecond != nil || second.Text != "pool-ok" {
			t.Fatalf("第二次会话通道请求应复用预热进程：result=%+v err=%v", second, errSecond)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("第二次请求不应新建进程：starts=%d", got)
		}
		third, errThird := runOneShot(context.Background(), req)
		if errThird != nil || third.Text != "pool-ok" {
			t.Fatalf("第三次会话通道请求应复用预热进程：result=%+v err=%v", third, errThird)
		}
		if third.SessionID != "pool-sess-2" {
			t.Fatalf("复用进程应按每次请求重新创建会话：sessionID=%q", third.SessionID)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("第三次请求不应新建进程：starts=%d", got)
		}
	})

	t.Run("常驻进程上限与并发排队", func(t *testing.T) {
		setTestACPConfig(t, cliTransportACP, 2, 5, 30, 2)
		script, xdgDir := writeTestACPServer(t, "pool")
		startsPath := filepath.Join(xdgDir, "pool_starts")
		promptsPath := filepath.Join(xdgDir, "pool_prompts")
		holdReq := oneShotRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "hold",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		}
		baseCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancel, &wg)
		first := launchOneShot(baseCtx, holdReq, &wg)
		second := launchOneShot(baseCtx, holdReq, &wg)
		waitForStartLines(t, promptsPath, 2)
		waitForStartLines(t, startsPath, 2)
		if got := acpPoolAccountResident(xdgDir); got > 2 {
			t.Fatalf("常驻进程不应超过 max_processes：%d", got)
		}
		third := launchOneShot(baseCtx, holdReq, &wg)
		waitGateWaiting(t, 1)
		time.Sleep(150 * time.Millisecond)
		if got := readNonEmptyLineCount(promptsPath); got != 2 {
			t.Fatalf("第三个请求应在并发闸排队而非启动新进程：%d", got)
		}
		if got := acpPoolEntryCount(); got > 2 {
			t.Fatalf("排队期间常驻条目不应超限：%d", got)
		}
		if errWrite := os.WriteFile(filepath.Join(xdgDir, "go"), []byte("go"), 0o600); errWrite != nil {
			t.Fatalf("写入放行标记失败：%v", errWrite)
		}
		for name, ch := range map[string]<-chan oneShotOutcome{"第一个": first, "第二个": second, "第三个": third} {
			out := waitOneShotOutcome(t, ch, name)
			if out.err != nil || out.result.Text != "pool-ok" {
				t.Fatalf("%s 请求结果不符：result=%+v err=%v", name, out.result, out.err)
			}
		}
		if got := acpPoolAccountResident(xdgDir); got > 2 {
			t.Fatalf("完成后常驻进程不应超过上限：%d", got)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("预热与常驻上限应限制启动进程数：starts=%d", got)
		}
	})

	t.Run("空闲超时回收进程", func(t *testing.T) {
		setTestACPConfig(t, cliTransportACP, 2, 2, 30, 2)
		script, xdgDir := writeTestACPServer(t, "pool")
		startsPath := filepath.Join(xdgDir, "pool_starts")
		req := oneShotRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "hi",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		}
		if result, errFirst := runOneShot(context.Background(), req); errFirst != nil || result.Text != "pool-ok" {
			t.Fatalf("首次会话通道请求失败：result=%+v err=%v", result, errFirst)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("预热后常驻进程应为 2，实际 %d", got)
		}
		acpProcessPool.mu.Lock()
		for _, list := range acpProcessPool.entries {
			for _, entry := range list {
				entry.lastUsed = time.Now().Add(-5 * time.Minute)
			}
		}
		acpProcessPool.mu.Unlock()
		if result, errSecond := runOneShot(context.Background(), req); errSecond != nil || result.Text != "pool-ok" {
			t.Fatalf("未超时空闲进程应被复用：result=%+v err=%v", result, errSecond)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("未超过空闲上限不应新建进程：starts=%d", got)
		}
		var oldPids []int
		acpProcessPool.mu.Lock()
		for _, list := range acpProcessPool.entries {
			for _, entry := range list {
				oldPids = append(oldPids, entry.client.cmd.Process.Pid)
				entry.lastUsed = time.Now().Add(-31 * time.Minute)
			}
		}
		acpProcessPool.mu.Unlock()
		if len(oldPids) != 2 {
			t.Fatalf("回收前应有 2 个空闲进程：%d", len(oldPids))
		}
		if result, errThird := runOneShot(context.Background(), req); errThird != nil || result.Text != "pool-ok" {
			t.Fatalf("空闲回收后请求应重建进程：result=%+v err=%v", result, errThird)
		}
		if got := readNonEmptyLineCount(startsPath); got != 4 {
			t.Fatalf("空闲超时回收后应重建并预热进程：starts=%d", got)
		}
		for _, pid := range oldPids {
			if processAlive(pid) {
				t.Fatalf("空闲超时进程应已回收：pid=%d", pid)
			}
		}
	})

	t.Run("进程异常退出返回分类错误并补位", func(t *testing.T) {
		setTestACPConfig(t, cliTransportACP, 2, 1, 30, 2)
		script, xdgDir := writeTestACPServer(t, "pool")
		startsPath := filepath.Join(xdgDir, "pool_starts")
		crashReq := oneShotRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "crash",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		}
		_, errCrash := runOneShot(context.Background(), crashReq)
		var abiErr *pluginabi.Error
		if !errors.As(errCrash, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusInternalServerError {
			t.Fatalf("进程异常退出应返回可分类 5xx 错误：%v", errCrash)
		}
		if abiErr.Code != cliErrorCodeExecution {
			t.Fatalf("进程异常退出错误码应为通用执行失败：%s", abiErr.Code)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("异常退出后应立即补位预热进程：starts=%d", got)
		}
		okReq := crashReq
		okReq.Prompt = "hi"
		result, errOk := runOneShot(context.Background(), okReq)
		if errOk != nil || result.Text != "pool-ok" {
			t.Fatalf("补位进程应处理后续请求：result=%+v err=%v", result, errOk)
		}
		if got := readNonEmptyLineCount(startsPath); got != 2 {
			t.Fatalf("后续请求应复用补位进程：starts=%d", got)
		}
	})
}
