package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// writeTestCLIScript 写入一份可执行的测试命令行脚本。
// [参数] t: 测试上下文；body: 脚本正文。
// [返回] 脚本绝对路径。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，命令行探针夹具。
func writeTestCLIScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("测试脚本仅适用于类 Unix 环境")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "doubao")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("写入测试脚本失败：%v", err)
	}
	return path
}

// TestCLIBinLocateOrder 校验二进制定位顺序与缺失错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，覆盖配置路径、数据目录与 PATH 顺序。
func TestCLIBinLocateOrder(t *testing.T) {
	exeName := "doubao"
	if runtime.GOOS == "windows" {
		exeName = "doubao.exe"
	}
	configured := writeTestCLIScript(t, "exit 0")
	cfg := defaultConfig()
	cfg.CLIPath = configured
	got, errLocate := locateCLIBinary(cfg)
	if errLocate != nil || got != configured {
		t.Fatalf("配置路径应优先：got=%q err=%v", got, errLocate)
	}

	missingConfig := defaultConfig()
	missingConfig.CLIPath = filepath.Join(t.TempDir(), "missing-doubao")
	if _, errMissing := locateCLIBinary(missingConfig); errMissing == nil || !strings.Contains(errMissing.Error(), missingConfig.CLIPath) {
		t.Fatalf("配置路径缺失时错误应包含路径：%v", errMissing)
	}

	xdgRoot := t.TempDir()
	xdgBin := filepath.Join(xdgRoot, "doubao_cli", "app", "current", exeName)
	if errMkdir := os.MkdirAll(filepath.Dir(xdgBin), 0o755); errMkdir != nil {
		t.Fatalf("创建 XDG 目录失败：%v", errMkdir)
	}
	if errWrite := os.WriteFile(xdgBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); errWrite != nil {
		t.Fatalf("写入 XDG 可执行文件失败：%v", errWrite)
	}
	t.Setenv("XDG_DATA_HOME", xdgRoot)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	got, errLocate = locateCLIBinary(defaultConfig())
	if errLocate != nil || got != xdgBin {
		t.Fatalf("应命中 XDG 数据目录：got=%q want=%q err=%v", got, xdgBin, errLocate)
	}

	pathDir := t.TempDir()
	pathBin := filepath.Join(pathDir, exeName)
	if errWrite := os.WriteFile(pathBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); errWrite != nil {
		t.Fatalf("写入 PATH 可执行文件失败：%v", errWrite)
	}
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", pathDir)
	got, errLocate = locateCLIBinary(defaultConfig())
	if errLocate != nil || filepath.Base(got) != exeName {
		t.Fatalf("应命中 PATH：got=%q err=%v", got, errLocate)
	}

	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	emptyCfg := defaultConfig()
	if _, errAllMissing := locateCLIBinary(emptyCfg); errAllMissing == nil || !strings.Contains(errAllMissing.Error(), "已检查路径") {
		t.Fatalf("全部缺失时应返回带检查路径的错误：%v", errAllMissing)
	}
}

// TestCLIBinProbeVersion 校验版本探测与失败错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，锁定版本输出口径。
func TestCLIBinProbeVersion(t *testing.T) {
	script := writeTestCLIScript(t, "printf 'doubao 2.43.1\\n'")
	versionText, errProbe := probeCLIVersion(context.Background(), script)
	if errProbe != nil || versionText != "doubao 2.43.1" {
		t.Fatalf("版本探测结果不符：got=%q err=%v", versionText, errProbe)
	}
	bad := writeTestCLIScript(t, "echo boom >&2\nexit 3")
	if _, errBad := probeCLIVersion(context.Background(), bad); errBad == nil || !strings.Contains(errBad.Error(), "失败") {
		t.Fatalf("失败脚本应返回错误：%v", errBad)
	}
}

// TestOneShotParseStreamJSON 校验流式事件解析覆盖文本、思考、终局与错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，锁定事件契约。
func TestOneShotParseStreamJSON(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1"}`,
		`{"type":"stream_event","session_id":"sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先思考"}}}`,
		`{"type":"stream_event","session_id":"sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}}`,
		`{"type":"stream_event","session_id":"sess-1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"。"}}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"sess-1","result":{"type":"text","content":"你好。"}}`,
	}, "\n")
	events := make([]parsedStreamEvent, 0, 4)
	result, errParse := parseStreamJSON(strings.NewReader(input), 4096, func(ev parsedStreamEvent) {
		events = append(events, ev)
	})
	if errParse != nil {
		t.Fatalf("解析成功样本失败：%v", errParse)
	}
	if result.SessionID != "sess-1" || result.Text != "你好。" || result.Thinking != "先思考" || result.FinalText != "你好。" {
		t.Fatalf("聚合结果不符：%+v", result)
	}
	if len(events) != 4 || events[0].Kind != "thinking" || events[1].Kind != "text" || events[2].Kind != "text" || events[3].Kind != "result" {
		t.Fatalf("事件序列不符：%+v", events)
	}

	errorInput := `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["模型不支持"],"error":{"code":"invalid_arguments"}}`
	if _, errError := parseStreamJSON(strings.NewReader(errorInput), 4096, nil); errError == nil || !strings.Contains(errError.Error(), "invalid_arguments") {
		t.Fatalf("错误事件应返回带错误码的错误：%v", errError)
	}

	limitInput := `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"0123456789"}}}`
	if _, errLimit := parseStreamJSON(strings.NewReader(limitInput), 20, nil); errLimit == nil || !strings.Contains(errLimit.Error(), "cli_output_limit") {
		t.Fatalf("超限输出应返回 cli_output_limit：%v", errLimit)
	}
}

// TestOneShotRunCommand 校验一次性执行读取 stdin、注入数据目录并聚合文本。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，覆盖一次性执行主链路。
func TestOneShotRunCommand(t *testing.T) {
	script := writeTestCLIScript(t, `input=$(cat)
printf '{"type":"system","subtype":"init","session_id":"sess-run"}\n'
printf '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"%s|%s"}}}\n' "$XDG_DATA_HOME" "$input"
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-run","result":{"type":"text","content":"done"}}\n'`)
	workDir := filepath.Join(t.TempDir(), "work")
	xdgDir := t.TempDir()
	var textChunks []string
	result, errRun := runOneShot(context.Background(), oneShotRequest{
		BinaryPath:     script,
		WorkDir:        workDir,
		XDGDataHome:    xdgDir,
		Model:          "9",
		Effort:         "low",
		PermissionMode: "ask_always",
		Prompt:         "hi",
		Timeout:        5 * time.Second,
		MaxOutputBytes: 4096,
		OnText:         func(text string) { textChunks = append(textChunks, text) },
	})
	if errRun != nil {
		t.Fatalf("一次性执行失败：%v", errRun)
	}
	if result.SessionID != "sess-run" || result.FinalText != "done" || result.Text != xdgDir+"|hi" {
		t.Fatalf("执行聚合结果不符：%+v", result)
	}
	if len(textChunks) != 1 || textChunks[0] != xdgDir+"|hi" {
		t.Fatalf("文本回调不符：%+v", textChunks)
	}
	if _, errStat := os.Stat(workDir); errStat != nil {
		t.Fatalf("工作目录应自动创建：%v", errStat)
	}
}

// TestOneShotKillProcessTree 校验 killProcessTree 能终止启动的进程。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 18:42:00；改动原因：新增，覆盖进程终止入口。
func TestOneShotKillProcessTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("测试脚本仅适用于类 Unix 环境")
	}
	cmd := exec.Command("sh", "-c", "sleep 30")
	setCommandProcessGroup(cmd)
	if errStart := cmd.Start(); errStart != nil {
		t.Fatalf("启动测试进程失败：%v", errStart)
	}
	if errKill := killProcessTree(cmd); errKill != nil {
		t.Fatalf("终止进程树失败：%v", errKill)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("终止后进程未退出")
	}
}

// oneShotOutcome 汇总一次测试请求的执行结果与错误。
type oneShotOutcome struct {
	result oneShotResult
	err    error
}

// setTestConcurrencyConfig 设置测试用并发配置。
// [参数] maxProcesses: 单账号并发上限；maxQueue: 全局等待队列上限。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，并发用例配置夹具。
func setTestConcurrencyConfig(maxProcesses, maxQueue int) {
	cfg := defaultConfig()
	cfg.MaxProcesses = maxProcesses
	cfg.MaxQueue = maxQueue
	activeConfig.Store(cfg)
}

// newOneShotTestRequest 构造测试用一次性执行请求。
// [参数] binaryPath: 测试脚本路径；xdgDir: 账号数据目录；workDir: 工作目录。
// [返回] 一次性执行请求。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，统一并发用例请求参数。
func newOneShotTestRequest(binaryPath, xdgDir, workDir string) oneShotRequest {
	return oneShotRequest{
		BinaryPath:     binaryPath,
		WorkDir:        workDir,
		XDGDataHome:    xdgDir,
		Model:          "9",
		Effort:         "low",
		PermissionMode: "ask_always",
		Prompt:         "hi",
		MaxOutputBytes: 4096,
	}
}

// launchOneShot 在后台启动一次测试请求。
// [参数] ctx: 上下文；req: 请求；wg: 等待组。
// [返回] 结果通道。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，后台并发发起执行请求。
func launchOneShot(ctx context.Context, req oneShotRequest, wg *sync.WaitGroup) <-chan oneShotOutcome {
	ch := make(chan oneShotOutcome, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		result, err := runOneShot(ctx, req)
		ch <- oneShotOutcome{result: result, err: err}
	}()
	return ch
}

// waitOneShotOutcome 等待一次后台请求返回结果。
// [参数] t: 测试上下文；ch: 结果通道；name: 请求名称。
// [返回] 执行结果与错误。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，带超时的结果等待。
func waitOneShotOutcome(t *testing.T, ch <-chan oneShotOutcome, name string) oneShotOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(5 * time.Second):
		t.Fatalf("%s 等待返回超时", name)
		return oneShotOutcome{}
	}
}

// registerOneShotCleanup 注册并发用例清理，确保失败时取消并等待后台请求退出。
// [参数] t: 测试上下文；cancel: 取消函数；wg: 等待组。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，避免失败用例遗留占用名额。
func registerOneShotCleanup(t *testing.T, cancel context.CancelFunc, wg *sync.WaitGroup) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("并发用例清理时后台请求未及时退出")
		}
	})
}

// readNonEmptyLineCount 统计文件中的非空行数。
// [参数] path: 文件路径。
// [返回] 非空行数；文件不存在时返回 0。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，读取假执行脚本的启动记录。
func readNonEmptyLineCount(path string) int {
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

// waitForStartLines 等待假执行脚本记录到指定数量的启动行。
// [参数] t: 测试上下文；path: 启动记录文件；want: 期望行数。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，确认进程已真正启动。
func waitForStartLines(t *testing.T, path string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readNonEmptyLineCount(path) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待进程启动记录超时：期望至少 %d 条，实际 %d 条", want, readNonEmptyLineCount(path))
}

// waitGateWaiting 等待全局等待队列计数达到指定值。
// [参数] t: 测试上下文；want: 期望等待数。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，确认请求已进入或退出等待队列。
func waitGateWaiting(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	got := -1
	for time.Now().Before(deadline) {
		cliProcessGate.mu.Lock()
		got = cliProcessGate.waiting
		cliProcessGate.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待队列计数不符：期望 %d，实际 %d", want, got)
}

// TestConcurrencyQueue 校验并发上限、队列超限 429 与成功失败取消三条路径释放名额。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，覆盖 TEST-08 与 AC-12。
func TestConcurrencyQueue(t *testing.T) {
	prevCfg := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prevCfg) })

	blockingBody := `cat >/dev/null
printf 'start\n' >> "$XDG_DATA_HOME/starts"
while [ ! -f "$XDG_DATA_HOME/go" ]; do
  sleep 0.02
done
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"sess","result":{"type":"text","content":"ok"}}\n'`
	successBody := `cat >/dev/null
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"sess","result":{"type":"text","content":"ok"}}\n'`
	failingBody := `cat >/dev/null
echo 'boom' >&2
exit 1`

	t.Run("并发上限与队列超限429", func(t *testing.T) {
		setTestConcurrencyConfig(1, 2)
		script := writeTestCLIScript(t, blockingBody)
		xdgDir := t.TempDir()
		startsPath := filepath.Join(xdgDir, "starts")
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancel, &wg)

		first := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitForStartLines(t, startsPath, 1)
		second := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		third := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitGateWaiting(t, 2)
		time.Sleep(150 * time.Millisecond)
		if got := readNonEmptyLineCount(startsPath); got != 1 {
			t.Fatalf("等待中的请求不应启动新进程：启动记录=%d", got)
		}

		_, errFull := runOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()))
		var abiErr *pluginabi.Error
		if !errors.As(errFull, &abiErr) || abiErr == nil {
			t.Fatalf("队列超限应返回宿主契约错误：%v", errFull)
		}
		if abiErr.HTTPStatus != http.StatusTooManyRequests {
			t.Fatalf("队列超限状态码应为 429，实际 %d", abiErr.HTTPStatus)
		}
		if !abiErr.Retryable || abiErr.RetryAfterSeconds <= 0 {
			t.Fatalf("队列超限应携带可重试提示：%+v", abiErr)
		}
		if got := readNonEmptyLineCount(startsPath); got != 1 {
			t.Fatalf("队列超限请求不应启动进程：启动记录=%d", got)
		}

		if errWrite := os.WriteFile(filepath.Join(xdgDir, "go"), []byte("go"), 0o600); errWrite != nil {
			t.Fatalf("写入放行标记失败：%v", errWrite)
		}
		for name, ch := range map[string]<-chan oneShotOutcome{"第一个": first, "第二个": second, "第三个": third} {
			out := waitOneShotOutcome(t, ch, name)
			if out.err != nil {
				t.Fatalf("%s 请求应执行成功：%v", name, out.err)
			}
			if out.result.Text != "ok" && out.result.FinalText != "ok" {
				t.Fatalf("%s 请求结果不符：%+v", name, out.result)
			}
		}
		if got := readNonEmptyLineCount(startsPath); got != 3 {
			t.Fatalf("排队请求释放后应全部启动：启动记录=%d", got)
		}
	})

	t.Run("成功与失败路径释放名额", func(t *testing.T) {
		setTestConcurrencyConfig(1, 0)
		successScript := writeTestCLIScript(t, successBody)
		failingScript := writeTestCLIScript(t, failingBody)
		xdgDir := t.TempDir()

		_, errFail := runOneShot(context.Background(), newOneShotTestRequest(failingScript, xdgDir, t.TempDir()))
		if errFail == nil {
			t.Fatal("失败脚本应返回错误")
		}
		if got := pluginabiErrorStatus(errFail); got == http.StatusTooManyRequests {
			t.Fatalf("失败路径本身不应返回队列 429：%v", errFail)
		}
		first, errFirst := runOneShot(context.Background(), newOneShotTestRequest(successScript, xdgDir, t.TempDir()))
		if errFirst != nil {
			t.Fatalf("失败路径释放名额后应可执行：%v", errFirst)
		}
		second, errSecond := runOneShot(context.Background(), newOneShotTestRequest(successScript, xdgDir, t.TempDir()))
		if errSecond != nil {
			t.Fatalf("成功路径释放名额后应可执行：%v", errSecond)
		}
		if first.Text != "ok" || second.Text != "ok" {
			t.Fatalf("成功结果不符：%+v %+v", first, second)
		}
	})

	t.Run("运行中取消释放名额", func(t *testing.T) {
		setTestConcurrencyConfig(1, 0)
		script := writeTestCLIScript(t, blockingBody)
		successScript := writeTestCLIScript(t, successBody)
		xdgDir := t.TempDir()
		startsPath := filepath.Join(xdgDir, "starts")
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancel, &wg)

		ch := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitForStartLines(t, startsPath, 1)
		cancel()
		out := waitOneShotOutcome(t, ch, "取消请求")
		if out.err == nil || !errors.Is(out.err, context.Canceled) {
			t.Fatalf("取消请求应返回 context canceled 错误：%v", out.err)
		}
		next, errNext := runOneShot(context.Background(), newOneShotTestRequest(successScript, xdgDir, t.TempDir()))
		if errNext != nil {
			t.Fatalf("运行中取消后名额应释放：%v", errNext)
		}
		if next.Text != "ok" {
			t.Fatalf("取消后新请求结果不符：%+v", next)
		}
	})

	t.Run("排队中取消释放队列位置", func(t *testing.T) {
		setTestConcurrencyConfig(1, 1)
		script := writeTestCLIScript(t, blockingBody)
		xdgDir := t.TempDir()
		startsPath := filepath.Join(xdgDir, "starts")
		baseCtx, cancelAll := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancelAll, &wg)

		first := launchOneShot(baseCtx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitForStartLines(t, startsPath, 1)
		queueCtx, cancelQueue := context.WithCancel(baseCtx)
		second := launchOneShot(queueCtx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitGateWaiting(t, 1)
		cancelQueue()
		outSecond := waitOneShotOutcome(t, second, "排队取消请求")
		if outSecond.err == nil || !errors.Is(outSecond.err, context.Canceled) {
			t.Fatalf("排队取消应返回 context canceled 错误：%v", outSecond.err)
		}
		waitGateWaiting(t, 0)

		third := launchOneShot(baseCtx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		waitGateWaiting(t, 1)
		select {
		case out := <-third:
			t.Fatalf("第三个请求应在排队等待而非提前返回：err=%v", out.err)
		default:
		}
		if errWrite := os.WriteFile(filepath.Join(xdgDir, "go"), []byte("go"), 0o600); errWrite != nil {
			t.Fatalf("写入放行标记失败：%v", errWrite)
		}
		outFirst := waitOneShotOutcome(t, first, "首个请求")
		outThird := waitOneShotOutcome(t, third, "第三个请求")
		if outFirst.err != nil || outThird.err != nil {
			t.Fatalf("放行后请求应成功：first=%v third=%v", outFirst.err, outThird.err)
		}
	})
}

// pluginabiErrorStatus 读取错误中的宿主 HTTP 状态码。
// [参数] err: 待检查错误。
// [返回] 状态码；非契约错误返回 0。
// 最近修改时间：2027-01-01 21:30:00；改动原因：新增，区分队列 429 与普通执行失败。
func pluginabiErrorStatus(err error) int {
	var abiErr *pluginabi.Error
	if errors.As(err, &abiErr) && abiErr != nil {
		return abiErr.HTTPStatus
	}
	return 0
}

// readProcessIDs 从记录文件读取进程号列表。
// [参数] path: 进程号文件路径。
// [返回] 进程号列表；文件缺失或行非法时返回已解析部分。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增，读取假执行脚本记录的进程树进程号。
func readProcessIDs(path string) []int {
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return nil
	}
	ids := make([]int, 0, 2)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, errParse := strconv.Atoi(line)
		if errParse == nil && pid > 0 {
			ids = append(ids, pid)
		}
	}
	return ids
}

// waitProcessIDs 等待进程号文件记录到指定数量的进程。
// [参数] t: 测试上下文；path: 进程号文件路径；want: 期望进程数。
// [返回] 进程号列表。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增，确认进程树已启动再触发超时或取消。
func waitProcessIDs(t *testing.T, path string, want int) []int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ids := readProcessIDs(path); len(ids) >= want {
			return ids
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待进程号记录超时：期望至少 %d 个，实际 %d 个", want, len(readProcessIDs(path)))
	return nil
}

// assertProcessesDead 断言给定进程号在超时内全部退出。
// [参数] t: 测试上下文；pids: 进程号列表。
// [返回] 无。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增，验证终止后进程组无残留。
func assertProcessesDead(t *testing.T, pids []int) {
	t.Helper()
	if len(pids) == 0 {
		t.Fatal("进程号列表为空，无法验证进程树已清理")
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, pid := range pids {
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatalf("进程 %d 在终止后仍存活", pid)
		}
	}
}

// TestProcessTree 校验超时、取消与输出超限路径的进程组清理和空闲超时。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增，覆盖 TEST-07 与 AC-13。
func TestProcessTree(t *testing.T) {
	prevCfg := currentConfig()
	t.Cleanup(func() { activeConfig.Store(prevCfg) })
	setTestConcurrencyConfig(defaultMaxProcesses, defaultMaxQueue)

	trappingTreeBody := `trap 'printf "term\n" >> "$XDG_DATA_HOME/term"' TERM
cat >/dev/null
sleep 60 &
child=$!
printf '%s\n' $$ "$child" >> "$XDG_DATA_HOME/pids"
wait "$child"
while true; do
  sleep 0.05
done`

	t.Run("总超时终止进程组", func(t *testing.T) {
		script := writeTestCLIScript(t, trappingTreeBody)
		xdgDir := t.TempDir()
		pidsPath := filepath.Join(xdgDir, "pids")
		req := newOneShotTestRequest(script, xdgDir, t.TempDir())
		req.Timeout = 600 * time.Millisecond
		startedAt := time.Now()
		_, errRun := runOneShot(context.Background(), req)
		if !errors.Is(errRun, context.DeadlineExceeded) {
			t.Fatalf("总超时应返回 DeadlineExceeded：%v", errRun)
		}
		if elapsed := time.Since(startedAt); elapsed > 3*time.Second {
			t.Fatalf("总超时终止耗时过长：%s", elapsed)
		}
		pids := waitProcessIDs(t, pidsPath, 2)
		if _, errTerm := os.Stat(filepath.Join(xdgDir, "term")); errTerm != nil {
			t.Fatalf("应先发送温和终止信号：%v", errTerm)
		}
		assertProcessesDead(t, pids)
	})

	t.Run("流式空闲超时终止进程组", func(t *testing.T) {
		body := `trap 'printf "term\n" >> "$XDG_DATA_HOME/term"' TERM
cat >/dev/null
sleep 60 &
child=$!
printf '%s\n' $$ "$child" >> "$XDG_DATA_HOME/pids"
printf '{"type":"stream_event","session_id":"s","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}}\n'
wait "$child"
while true; do
  sleep 0.05
done`
		script := writeTestCLIScript(t, body)
		xdgDir := t.TempDir()
		pidsPath := filepath.Join(xdgDir, "pids")
		req := newOneShotTestRequest(script, xdgDir, t.TempDir())
		req.Timeout = 3 * time.Second
		req.IdleTimeout = 300 * time.Millisecond
		startedAt := time.Now()
		_, errRun := runOneShot(context.Background(), req)
		if !errors.Is(errRun, errCLIIdleTimeout) {
			t.Fatalf("流式空闲超时应返回空闲超时错误：%v", errRun)
		}
		if elapsed := time.Since(startedAt); elapsed >= 2*time.Second {
			t.Fatalf("空闲超时不应等待总超时：%s", elapsed)
		}
		pids := waitProcessIDs(t, pidsPath, 2)
		assertProcessesDead(t, pids)
	})

	t.Run("持续输出重置空闲超时", func(t *testing.T) {
		body := `cat >/dev/null
i=0
while [ $i -lt 10 ]; do
  printf '{"type":"stream_event","session_id":"s","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}}\n'
  sleep 0.05
  i=$((i+1))
done
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":{"type":"text","content":"ok"}}\n'`
		script := writeTestCLIScript(t, body)
		req := newOneShotTestRequest(script, t.TempDir(), t.TempDir())
		req.Timeout = 3 * time.Second
		req.IdleTimeout = 300 * time.Millisecond
		result, errRun := runOneShot(context.Background(), req)
		if errRun != nil {
			t.Fatalf("持续输出期间不应触发空闲超时：%v", errRun)
		}
		if result.Text == "" || result.FinalText != "ok" {
			t.Fatalf("持续输出结果不符：%+v", result)
		}
	})

	t.Run("取消终止进程组", func(t *testing.T) {
		script := writeTestCLIScript(t, trappingTreeBody)
		xdgDir := t.TempDir()
		pidsPath := filepath.Join(xdgDir, "pids")
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		registerOneShotCleanup(t, cancel, &wg)
		ch := launchOneShot(ctx, newOneShotTestRequest(script, xdgDir, t.TempDir()), &wg)
		pids := waitProcessIDs(t, pidsPath, 2)
		cancel()
		out := waitOneShotOutcome(t, ch, "取消请求")
		if out.err == nil || !errors.Is(out.err, context.Canceled) {
			t.Fatalf("取消应返回 context canceled 错误：%v", out.err)
		}
		if _, errTerm := os.Stat(filepath.Join(xdgDir, "term")); errTerm != nil {
			t.Fatalf("应先发送温和终止信号：%v", errTerm)
		}
		assertProcessesDead(t, pids)
	})

	t.Run("输出超限终止进程组", func(t *testing.T) {
		body := `trap 'printf "term\n" >> "$XDG_DATA_HOME/term"' TERM
cat >/dev/null
sleep 60 &
child=$!
printf '%s\n' $$ "$child" >> "$XDG_DATA_HOME/pids"
i=0
while [ $i -lt 200 ]; do
  printf '{"type":"stream_event","session_id":"s","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"0123456789012345678901234567890123456789"}}}\n'
  i=$((i+1))
done
while true; do
  sleep 0.05
done`
		script := writeTestCLIScript(t, body)
		xdgDir := t.TempDir()
		pidsPath := filepath.Join(xdgDir, "pids")
		req := newOneShotTestRequest(script, xdgDir, t.TempDir())
		req.Timeout = 3 * time.Second
		req.MaxOutputBytes = 1024
		_, errRun := runOneShot(context.Background(), req)
		if errRun == nil || !strings.Contains(errRun.Error(), "cli_output_limit") {
			t.Fatalf("输出超限应返回 cli_output_limit 错误：%v", errRun)
		}
		pids := waitProcessIDs(t, pidsPath, 2)
		assertProcessesDead(t, pids)
	})
}
