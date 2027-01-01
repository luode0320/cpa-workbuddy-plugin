package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 本文件实现一次性命令行执行、流式事件解析与进程树终止。

// errCLIIdleTimeout 是流式输出空闲超时的哨兵错误。
var errCLIIdleTimeout = errors.New("命令行程序空闲超时")

// cliTerminateGracePeriod 是进程组先温和终止的等待宽限期。
const cliTerminateGracePeriod = 200 * time.Millisecond

// cliTerminatePollInterval 是等待进程组退出的轮询间隔。
const cliTerminatePollInterval = 20 * time.Millisecond

// oneShotRequest 描述一次一次性命令行执行。
type oneShotRequest struct {
	// BinaryPath 命令行程序路径。
	BinaryPath string
	// WorkDir 工作目录。
	WorkDir string
	// XDGDataHome 账号独立数据根目录；为空时沿用当前进程环境。
	XDGDataHome string
	// Model 模型编号或名称。
	Model string
	// Effort 推理强度。
	Effort string
	// PermissionMode 权限模式。
	PermissionMode string
	// Prompt 提示词，经标准输入传入。
	Prompt string
	// Timeout 总超时；<=0 时不设置额外超时。
	Timeout time.Duration
	// IdleTimeout 流式输出空闲超时；<=0 时不启用空闲超时。
	IdleTimeout time.Duration
	// MaxOutputBytes 输出字节上限；<=0 时使用默认值。
	MaxOutputBytes int
	// OnText 文本增量回调，可为 nil。
	OnText func(string)
	// OnThinking 思考增量回调，可为 nil。
	OnThinking func(string)
}

// oneShotResult 汇总一次命令行执行的解析结果。
type oneShotResult struct {
	// Text 聚合后的文本。
	Text string
	// Thinking 聚合后的思考文本。
	Thinking string
	// FinalText 终局结果文本。
	FinalText string
	// SessionID 会话标识。
	SessionID string
}

// parsedStreamEvent 是解析后的单个流式事件。
type parsedStreamEvent struct {
	// Kind 事件类型：text、thinking 或 result。
	Kind string
	// Text 文本内容。
	Text string
	// SessionID 会话标识。
	SessionID string
}

// streamJSONOuter 对应一次 stream-json 事件的外层结构。
type streamJSONOuter struct {
	Type      string             `json:"type"`
	Subtype   string             `json:"subtype"`
	SessionID string             `json:"session_id"`
	IsError   bool               `json:"is_error"`
	Errors    []string           `json:"errors"`
	Error     *streamJSONError   `json:"error"`
	Result    json.RawMessage    `json:"result"`
	Event     *streamJSONEvent   `json:"event"`
	Message   *streamJSONMessage `json:"message"`
}

// streamJSONError 对应错误对象。
type streamJSONError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// streamJSONEvent 对应 stream_event 的内层事件。
type streamJSONEvent struct {
	Type  string                `json:"type"`
	Delta *streamJSONEventDelta `json:"delta"`
}

// streamJSONEventDelta 对应事件增量。
type streamJSONEventDelta struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Thinking string `json:"thinking"`
}

// streamJSONMessage 对应 assistant 或 user 事件的 message 对象。
type streamJSONMessage struct {
	// Role 是消息角色。
	Role string `json:"role"`
	// Content 是消息内容块列表。
	Content []streamJSONContentBlock `json:"content"`
}

// streamJSONContentBlock 对应消息里的工具调用或工具返回内容块。
type streamJSONContentBlock struct {
	// Type 是内容块类型。
	Type string `json:"type"`
	// ID 是工具调用标识。
	ID string `json:"id"`
	// Name 是工具名。
	Name string `json:"name"`
	// Input 是工具调用入参原文。
	Input json.RawMessage `json:"input"`
	// ToolUseID 是工具返回对应的工具调用标识。
	ToolUseID string `json:"tool_use_id"`
	// IsError 表示工具返回是否为错误。
	IsError bool `json:"is_error"`
}

// cappedBuffer 是带字节上限的输出缓冲。
type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

// runOneShot 执行一次性命令行请求并把错误映射为宿主契约错误。
// [参数] ctx: 上下文；req: 执行请求。
// [返回] 聚合结果与映射后的错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增按 cli_transport 选择一次性流式或会话通道进程池路径，并统一顶层错误映射与登录失效记账。
func runOneShot(ctx context.Context, req oneShotRequest) (oneShotResult, error) {
	var result oneShotResult
	var errRun error
	if currentConfig().CLITransport == cliTransportACP {
		result, errRun = executeOneShotACP(ctx, req)
	} else {
		result, errRun = executeOneShot(ctx, req)
	}
	if errRun == nil {
		return result, nil
	}
	mapped := mapCLIError(errRun)
	var abiErr *pluginabi.Error
	if errors.As(mapped, &abiErr) && abiErr != nil && abiErr.HTTPStatus == http.StatusUnauthorized {
		_ = setProfileAuthInvalid(req.XDGDataHome, true)
	}
	return result, mapped
}

// validateOneShotRequest 校验一次性命令行执行的公共参数。
// [参数] req: 执行请求。
// [返回] 参数校验错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，供流式与会话通道两种传输共用参数校验。
func validateOneShotRequest(req oneShotRequest) error {
	if strings.TrimSpace(req.BinaryPath) == "" {
		return errEmptyCLIBinaryPath
	}
	if strings.TrimSpace(req.WorkDir) == "" {
		return fmt.Errorf("工作目录不能为空")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return fmt.Errorf("提示词不能为空")
	}
	return nil
}

// executeOneShot 启动一次性命令行进程并解析流式事件。
// [参数] ctx: 上下文；req: 执行请求。
// [返回] 聚合结果与错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：参数校验抽为共用函数，保持原有执行语义。
func executeOneShot(ctx context.Context, req oneShotRequest) (oneShotResult, error) {
	if errValidate := validateOneShotRequest(req); errValidate != nil {
		return oneShotResult{}, errValidate
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	cfg := currentConfig()
	release, errSlot := cliProcessGate.acquire(ctx, req.XDGDataHome, cfg.MaxProcesses, cfg.MaxQueue)
	if errSlot != nil {
		return oneShotResult{}, errSlot
	}
	defer release()
	if errMkdir := os.MkdirAll(req.WorkDir, 0o700); errMkdir != nil {
		return oneShotResult{}, fmt.Errorf(errPrepareCLIWorkdir, errMkdir)
	}
	mode := strings.TrimSpace(req.PermissionMode)
	if mode == "" {
		mode = defaultPermissionMode
	}
	args := []string{"-C", req.WorkDir, "-p", "-"}
	if model := strings.TrimSpace(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if effort := strings.TrimSpace(req.Effort); effort != "" {
		args = append(args, "--effort", effort)
	}
	args = append(args, "--permission-mode", mode, "--output-format", "stream-json")

	maxOutput := req.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}
	cmd := exec.Command(req.BinaryPath, args...)
	setCommandProcessGroup(cmd)
	cmd.Dir = req.WorkDir
	cmd.Env = applyProfileEnv(os.Environ(), req.XDGDataHome)
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stderrBuf cappedBuffer
	stderrBuf.max = maxOutput
	cmd.Stderr = &stderrBuf
	stdout, errPipe := cmd.StdoutPipe()
	if errPipe != nil {
		return oneShotResult{}, fmt.Errorf("创建命令行标准输出管道失败：%w", errPipe)
	}
	if errStart := cmd.Start(); errStart != nil {
		_ = stdout.Close()
		return oneShotResult{}, fmt.Errorf("启动命令行程序失败（%s）：%w", req.BinaryPath, errStart)
	}

	activityCh := make(chan struct{}, 1)
	doneCh := make(chan struct{})
	var idleTimedOut atomic.Bool
	var terminateOnce sync.Once
	terminate := func() {
		terminateOnce.Do(func() {
			_ = killProcessTree(cmd)
		})
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		var idleTimer *time.Timer
		var idleC <-chan time.Time
		if req.IdleTimeout > 0 {
			idleTimer = time.NewTimer(req.IdleTimeout)
			defer idleTimer.Stop()
			idleC = idleTimer.C
		}
		resetIdle := func() {
			if idleTimer == nil {
				return
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(req.IdleTimeout)
		}
		for {
			select {
			case <-doneCh:
				return
			case <-ctx.Done():
				terminate()
				return
			case <-activityCh:
				resetIdle()
			case <-idleC:
				// 同一时刻到达的输出活跃信号优先，避免边界误判超时。
				select {
				case <-activityCh:
					resetIdle()
					continue
				default:
				}
				idleTimedOut.Store(true)
				terminate()
				return
			}
		}
	}()

	onEvent := func(ev parsedStreamEvent) {
		switch ev.Kind {
		case "text":
			if req.OnText != nil {
				req.OnText(ev.Text)
			}
		case "thinking":
			if req.OnThinking != nil {
				req.OnThinking(ev.Text)
			}
		}
	}
	var reader io.Reader = stdout
	if req.IdleTimeout > 0 {
		reader = &cliActivityReader{r: stdout, activity: activityCh}
	}
	result, parseErr := parseStreamJSON(reader, maxOutput, onEvent)
	if parseErr != nil {
		terminate()
	}
	waitErr := cmd.Wait()
	close(doneCh)
	<-monitorDone
	_ = stdout.Close()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, fmt.Errorf("命令行程序执行取消或超时：%w", ctxErr)
	}
	if parseErr != nil {
		return result, parseErr
	}
	if idleTimedOut.Load() {
		return result, fmt.Errorf("%w：连续 %s 无输出：%w", errCLIIdleTimeout, req.IdleTimeout, context.DeadlineExceeded)
	}
	if waitErr != nil {
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			return result, fmt.Errorf("命令行程序退出异常：%w；stderr：%s", waitErr, detail)
		}
		return result, fmt.Errorf("命令行程序退出异常：%w", waitErr)
	}
	return result, nil
}

// cliActivityReader 在读取命令行输出时向空闲监控发送活跃信号。
type cliActivityReader struct {
	// r 是底层输出流。
	r io.Reader
	// activity 是活跃信号通道。
	activity chan<- struct{}
}

// Read 读取输出并在有数据时上报活跃信号。
// [参数] p: 读取缓冲。
// [返回] 读取字节数与错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增，流式输出活跃时重置空闲超时。
func (a *cliActivityReader) Read(p []byte) (int, error) {
	n, errRead := a.r.Read(p)
	if n > 0 {
		select {
		case a.activity <- struct{}{}:
		default:
		}
	}
	return n, errRead
}

const (
	// cliErrorCodeLoginRequired 是登录失效映射给宿主的错误码。
	cliErrorCodeLoginRequired = "login_required"
	// cliErrorCodeTimeout 是命令行执行超时映射给宿主的错误码。
	cliErrorCodeTimeout = "cli_timeout"
	// cliErrorCodeExecution 是命令行执行通用失败映射给宿主的错误码。
	cliErrorCodeExecution = "cli_error"
	// cliRateLimitDefaultRetryAfterSeconds 是限流错误未给出重试时长时的默认建议间隔（秒）。
	cliRateLimitDefaultRetryAfterSeconds = 5
	// cliRetryAfterMarker 是错误文本中重试时长标记。
	cliRetryAfterMarker = "retry_after"
)

// cliPermissionDeniedMarkers 是权限拒绝错误的识别特征。
var cliPermissionDeniedMarkers = []string{
	"permission_denied",
	"permission denied",
	"permission_denials",
	"权限拒绝",
	"没有权限",
	"access denied",
}

// cliRateLimitMarkers 是限流与容量不足错误的识别特征。
var cliRateLimitMarkers = []string{
	"rate_limit",
	"rate limit",
	"rate-limit",
	"too many requests",
	"429",
	"请求过于频繁",
	"当前服务访问频繁",
	"访问频繁",
	"限流",
	"容量不足",
	"overloaded",
	"server busy",
	"server_busy",
	"capacity",
	"quota_exceeded",
	"quota exhausted",
	"insufficient_quota",
	"额度不足",
}

// cliMappedError 同时携带宿主契约错误与原错误原因。
type cliMappedError struct {
	// abi 是映射后的宿主契约错误。
	abi *pluginabi.Error
	// cause 是映射前的原始错误。
	cause error
}

// Error 返回宿主契约错误的说明文本。
// [参数] 无。
// [返回] 错误文本。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，保留宿主错误消息。
func (e *cliMappedError) Error() string {
	if e == nil || e.abi == nil {
		return ""
	}
	return e.abi.Error()
}

// Unwrap 返回宿主错误与原错误，支持 errors.As 与 errors.Is 判断。
// [参数] 无。
// [返回] 可展开的错误列表。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，映射后仍可回溯原始取消与超时错误。
func (e *cliMappedError) Unwrap() []error {
	if e == nil {
		return nil
	}
	if e.abi == nil {
		return []error{e.cause}
	}
	return []error{e.abi, e.cause}
}

// mapCLIError 把命令行执行错误映射为宿主契约错误，已有契约错误原样保留。
// [参数] err: 命令行执行错误。
// [返回] 宿主契约错误与原错误组合；nil 输入返回 nil。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，集中错误分类出口。
func mapCLIError(err error) error {
	if err == nil {
		return nil
	}
	var existing *pluginabi.Error
	if errors.As(err, &existing) && existing != nil {
		return err
	}
	abiErr := classifyCLIError(err)
	if abiErr == nil {
		return nil
	}
	return &cliMappedError{abi: abiErr, cause: err}
}

// classifyCLIError 按错误文本与错误类型生成宿主契约错误。
// [参数] err: 待分类错误。
// [返回] 宿主契约错误。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，覆盖登录失效 401、权限拒绝 403、限流 429 与其余 5xx。
func classifyCLIError(err error) *pluginabi.Error {
	if err == nil {
		return nil
	}
	var existing *pluginabi.Error
	if errors.As(err, &existing) && existing != nil {
		return existing
	}
	text := err.Error()
	lower := strings.ToLower(text)
	switch {
	case isLoginInvalidText(text):
		abiErr := pluginabi.NewError(cliErrorCodeLoginRequired, text, http.StatusUnauthorized)
		abiErr.CredentialScoped = true
		return abiErr
	case isPermissionDeniedText(lower):
		return pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, text, http.StatusForbidden)
	case isRateLimitText(lower):
		abiErr := pluginabi.NewError(pluginabi.ErrorCodeTransientRateLimit, text, http.StatusTooManyRequests)
		abiErr.Retryable = true
		abiErr.RetryAfterSeconds = retryAfterSecondsFromText(text)
		return abiErr
	case isTimeoutError(err, lower):
		abiErr := pluginabi.NewError(cliErrorCodeTimeout, text, http.StatusGatewayTimeout)
		abiErr.Retryable = true
		return abiErr
	default:
		return pluginabi.NewError(cliErrorCodeExecution, text, http.StatusInternalServerError)
	}
}

// isPermissionDeniedText 判断错误文本是否属于权限拒绝。
// [参数] lower: 小写错误文本。
// [返回] 命中时返回 true。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，权限拒绝识别。
func isPermissionDeniedText(lower string) bool {
	for _, marker := range cliPermissionDeniedMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isRateLimitText 判断错误文本是否属于限流或容量不足。
// [参数] lower: 小写错误文本。
// [返回] 命中时返回 true。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，限流与容量不足识别。
func isRateLimitText(lower string) bool {
	for _, marker := range cliRateLimitMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isTimeoutError 判断错误是否属于执行超时。
// [参数] err: 原始错误；lower: 小写错误文本。
// [返回] 命中时返回 true。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，总超时与空闲超时识别。
func isTimeoutError(err error, lower string) bool {
	if errors.Is(err, errCLIIdleTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	for _, marker := range []string{"deadline exceeded", "timed out", "timeout"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// retryAfterSecondsFromText 从错误文本提取重试秒数，缺失或非法时返回默认值。
// [参数] text: 错误文本。
// [返回] 建议重试秒数。
// 最近修改时间：2027-01-01 22:30:00；改动原因：新增，解析限流错误携带的重试时长。
func retryAfterSecondsFromText(text string) int {
	lower := strings.ToLower(text)
	marker := cliRetryAfterMarker
	index := strings.Index(lower, marker)
	if index < 0 {
		marker = "retry-after"
		index = strings.Index(lower, marker)
	}
	if index < 0 {
		return cliRateLimitDefaultRetryAfterSeconds
	}
	rest := strings.TrimSpace(lower[index+len(marker):])
	if sep := strings.IndexAny(rest, "=:"); sep >= 0 {
		rest = strings.TrimSpace(rest[sep+1:])
	}
	rest = strings.TrimLeft(rest, `'" `)
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return cliRateLimitDefaultRetryAfterSeconds
	}
	seconds, errParse := strconv.Atoi(rest[:digits])
	if errParse != nil || seconds <= 0 {
		return cliRateLimitDefaultRetryAfterSeconds
	}
	return seconds
}

// parseStreamJSON 逐行解析 stream-json 输出并回调增量事件。
// [参数] r: 输出流；maxOutputBytes: 输出字节上限；emit: 事件回调，可为 nil。
// [返回] 聚合结果与错误。
// 最近修改时间：2027-01-01 23:45:00；改动原因：按 TASK-17 方案二把命令行内部工具调用与返回事件降级为思考块。
func parseStreamJSON(r io.Reader, maxOutputBytes int, emit func(parsedStreamEvent)) (oneShotResult, error) {
	if r == nil {
		return oneShotResult{}, fmt.Errorf("事件输出流为空")
	}
	if maxOutputBytes <= 0 {
		maxOutputBytes = defaultMaxOutputBytes
	}
	var result oneShotResult
	toolNames := make(map[string]string)
	scanner := bufio.NewScanner(r)
	scanLimit := maxOutputBytes
	if scanLimit < 64*1024 {
		scanLimit = 64 * 1024
	}
	scanner.Buffer(make([]byte, 0, 64*1024), scanLimit+1)
	totalBytes := 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		totalBytes += len(line) + 1
		if totalBytes > maxOutputBytes {
			return result, fmt.Errorf("cli_output_limit: 输出超过上限 %d 字节", maxOutputBytes)
		}
		if len(line) == 0 {
			continue
		}
		var outer streamJSONOuter
		if errUnmarshal := json.Unmarshal(line, &outer); errUnmarshal != nil {
			return result, fmt.Errorf("解析命令行事件失败：%w", errUnmarshal)
		}
		if outer.SessionID != "" {
			result.SessionID = outer.SessionID
		}
		switch outer.Type {
		case "stream_event":
			if outer.Event == nil || outer.Event.Delta == nil {
				continue
			}
			delta := outer.Event.Delta
			switch delta.Type {
			case "text_delta":
				if delta.Text == "" {
					continue
				}
				result.Text += delta.Text
				if emit != nil {
					emit(parsedStreamEvent{Kind: "text", Text: delta.Text, SessionID: result.SessionID})
				}
			case "thinking_delta":
				thinking := delta.Thinking
				if thinking == "" {
					thinking = delta.Text
				}
				if thinking == "" {
					continue
				}
				result.Thinking += thinking
				if emit != nil {
					emit(parsedStreamEvent{Kind: "thinking", Text: thinking, SessionID: result.SessionID})
				}
			}
		case "assistant", "user":
			for _, line := range toolThinkingLines(outer, toolNames) {
				if line == "" {
					continue
				}
				text := line + "\n"
				result.Thinking += text
				if emit != nil {
					emit(parsedStreamEvent{Kind: "thinking", Text: text, SessionID: result.SessionID})
				}
			}
		case "result":
			if outer.IsError || strings.Contains(outer.Subtype, "error") || outer.Error != nil {
				code := ""
				if outer.Error != nil {
					code = outer.Error.Code
				}
				message := strings.Join(outer.Errors, "；")
				if message == "" && outer.Error != nil {
					message = outer.Error.Message
				}
				if message == "" {
					message = outer.Subtype
				}
				if code == "" {
					code = "cli_error"
				}
				return result, fmt.Errorf("%s: %s", code, message)
			}
			finalText := extractResultText(outer.Result)
			if finalText != "" {
				result.FinalText = finalText
				if result.Text == "" {
					result.Text = finalText
				}
				if emit != nil {
					emit(parsedStreamEvent{Kind: "result", Text: finalText, SessionID: result.SessionID})
				}
			}
		case "error":
			code := "cli_error"
			message := outer.Subtype
			if outer.Error != nil {
				if outer.Error.Code != "" {
					code = outer.Error.Code
				}
				if outer.Error.Message != "" {
					message = outer.Error.Message
				}
			}
			if message == "" {
				message = "命令行程序返回错误事件"
			}
			return result, fmt.Errorf("%s: %s", code, message)
		}
	}
	if errScan := scanner.Err(); errScan != nil {
		if errors.Is(errScan, bufio.ErrTooLong) {
			return result, fmt.Errorf("cli_output_limit: 单行输出超过上限 %d 字节", maxOutputBytes)
		}
		return result, fmt.Errorf("读取命令行事件失败：%w", errScan)
	}
	return result, nil
}

// extractResultText 从 result 字段提取文本内容。
// [参数] raw: result 原始 JSON。
// [返回] 文本内容；无法解析时返回空串。
// 最近修改时间：2027-01-01 18:38:00；改动原因：新增，兼容对象与字符串两种结果形态。
func extractResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var textObject struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &textObject); err == nil && textObject.Content != "" {
		return textObject.Content
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return ""
}

// applyProfileEnv 为命令行进程注入账号独立数据目录环境变量。
// [参数] base: 基础环境变量；profileDir: 账号数据根目录。
// [返回] 修改后的环境变量切片。
// 最近修改时间：2027-01-01 18:38:00；改动原因：新增，账号级数据目录隔离。
func applyProfileEnv(base []string, profileDir string) []string {
	if strings.TrimSpace(profileDir) == "" {
		return base
	}
	key := "XDG_DATA_HOME"
	if runtime.GOOS == "windows" {
		key = "LOCALAPPDATA"
	}
	prefix := key + "="
	env := make([]string, 0, len(base)+1)
	for _, item := range base {
		if strings.HasPrefix(item, prefix) {
			continue
		}
		env = append(env, item)
	}
	return append(env, prefix+profileDir)
}

// killProcessTree 终止命令行进程所在的进程组：先温和信号，宽限期后强制终止。
// [参数] cmd: 已启动或正在启动的命令。
// [返回] 错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：改为先温和终止再强制终止进程组。
func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return nil
	}
	_ = signalProcessGroupTerm(pid)
	deadline := time.Now().Add(cliTerminateGracePeriod)
	for time.Now().Before(deadline) {
		if !processGroupAlive(pid) {
			return nil
		}
		time.Sleep(cliTerminatePollInterval)
	}
	if !processGroupAlive(pid) {
		return nil
	}
	return killProcessGroup(pid)
}

// Write 把字节写入带上限的缓冲；超过上限的部分丢弃。
// [参数] p: 写入字节。
// [返回] 写入字节数与错误。
// 最近修改时间：2027-01-01 18:38:00；改动原因：新增，限制标准错误缓冲增长。
func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	remaining := b.max - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

// String 返回缓冲内容。
// [参数] 无。
// [返回] 缓存的字符串。
// 最近修改时间：2027-01-01 18:38:00；改动原因：新增，读取标准错误摘要。
func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
