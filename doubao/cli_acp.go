package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// 本文件实现官方命令行程序会话复用通道客户端、权限拒绝与文件系统请求拒绝。

const (
	// acpJSONRPCVersion 是会话通道使用的 JSON-RPC 版本。
	acpJSONRPCVersion = "2.0"
	// acpProtocolVersion 是会话通道初始化协议版本。
	acpProtocolVersion = 1
	// acpClientName 是会话通道初始化时声明的客户端名称，命令行程序要求该字段非空。
	acpClientName = "cpa-plugin-doubao"
	// acpMethodInitialize 是初始化请求方法。
	acpMethodInitialize = "initialize"
	// acpMethodSessionNew 是创建会话请求方法。
	acpMethodSessionNew = "session/new"
	// acpMethodSessionPrompt 是会话提示请求方法。
	acpMethodSessionPrompt = "session/prompt"
	// acpMethodSessionUpdate 是会话更新通知方法。
	acpMethodSessionUpdate = "session/update"
	// acpMethodRequestPermission 是服务端权限请求方法。
	acpMethodRequestPermission = "session/request_permission"
	// acpErrorCodeMethodNotFound 是拒绝文件系统与终端请求时返回的 JSON-RPC 错误码。
	acpErrorCodeMethodNotFound = -32601
	// acpOutcomeCancelled 是拒绝权限请求时返回的结果状态。
	acpOutcomeCancelled = "cancelled"
	// acpStopReasonCancelled 是权限请求被拒后命令行程序返回的停止原因。
	acpStopReasonCancelled = "cancelled"
	// acpPoolReaperInterval 是会话通道进程池后台空闲回收检查间隔。
	acpPoolReaperInterval = time.Minute
	// acpWarmStartTimeout 是会话通道进程池预热启动超时。
	acpWarmStartTimeout = 15 * time.Second
)

// errACPClosed 表示会话通道已关闭。
var errACPClosed = errors.New("会话通道已关闭")

// acpStartRequest 描述一次会话通道进程的启动参数。
type acpStartRequest struct {
	// BinaryPath 命令行程序路径。
	BinaryPath string
	// WorkDir 独立空工作目录。
	WorkDir string
	// XDGDataHome 账号独立数据根目录。
	XDGDataHome string
	// Model 模型编号或名称。
	Model string
	// Effort 推理强度。
	Effort string
	// PermissionMode 权限模式；为空时使用默认值。
	PermissionMode string
	// MaxOutputBytes 会话通道输出字节上限；<=0 时使用默认值。
	MaxOutputBytes int
}

// acpRPCError 是 JSON-RPC 错误对象。
type acpRPCError struct {
	// Code 错误码。
	Code int `json:"code"`
	// Message 错误说明。
	Message string `json:"message"`
}

// acpMessage 是会话通道收发的一条 JSON-RPC 消息。
type acpMessage struct {
	// JSONRPC 协议版本标记。
	JSONRPC string `json:"jsonrpc"`
	// ID 请求标识；响应按原样回传。
	ID json.RawMessage `json:"id,omitempty"`
	// Method 请求或通知方法名。
	Method string `json:"method,omitempty"`
	// Params 请求或通知参数。
	Params json.RawMessage `json:"params,omitempty"`
	// Result 响应结果。
	Result json.RawMessage `json:"result,omitempty"`
	// Error 错误响应。
	Error *acpRPCError `json:"error,omitempty"`
}

// acpInitializeResult 是初始化响应结果。
type acpInitializeResult struct {
	// ProtocolVersion 协商后的协议版本。
	ProtocolVersion int `json:"protocolVersion"`
}

// acpNewSessionResult 是会话创建响应结果。
type acpNewSessionResult struct {
	// SessionID 会话标识。
	SessionID string `json:"sessionId"`
}

// acpPromptResult 是会话提示响应结果。
type acpPromptResult struct {
	// StopReason 会话停止原因。
	StopReason string `json:"stopReason"`
}

// acpSessionUpdateParams 是会话更新通知参数。
type acpSessionUpdateParams struct {
	// SessionID 会话标识。
	SessionID string `json:"sessionId"`
	// Update 更新内容。
	Update acpSessionUpdate `json:"update"`
}

// acpSessionUpdate 是会话更新内容。
type acpSessionUpdate struct {
	// SessionUpdate 更新类型。
	SessionUpdate string `json:"sessionUpdate"`
	// Content 文本内容块。
	Content *acpContentBlock `json:"content"`
}

// acpContentBlock 是会话更新里的文本内容块。
type acpContentBlock struct {
	// Type 内容类型。
	Type string `json:"type"`
	// Text 文本内容。
	Text string `json:"text"`
}

// acpPermissionOutcome 是权限请求结果里的拒绝结果。
type acpPermissionOutcome struct {
	// Outcome 结果类型。
	Outcome string `json:"outcome"`
}

// acpPermissionResult 是权限请求的响应结果。
type acpPermissionResult struct {
	// Outcome 拒绝结果。
	Outcome acpPermissionOutcome `json:"outcome"`
}

// acpClient 是会话复用通道客户端。
type acpClient struct {
	// cmd 是会话通道子进程。
	cmd *exec.Cmd
	// stdin 是会话通道标准输入。
	stdin io.WriteCloser
	// stdout 是会话通道标准输出。
	stdout io.ReadCloser
	// stderr 是带字节上限的标准错误缓冲。
	stderr *cappedBuffer
	// maxOutputBytes 是会话通道输出字节上限。
	maxOutputBytes int
	// workDir 是会话独立工作目录。
	workDir string
	// writeMu 保护标准输入写入。
	writeMu sync.Mutex
	// idMu 保护请求标识递增。
	idMu sync.Mutex
	// nextID 是下一个请求标识。
	nextID int64
	// pendingMu 保护等待响应表。
	pendingMu sync.Mutex
	// pending 是请求标识到响应通道的映射。
	pending map[string]chan acpMessage
	// errMu 保护通道错误。
	errMu sync.Mutex
	// readErr 是通道结束错误。
	readErr error
	// stateMu 保护会话状态与增量回调。
	stateMu sync.Mutex
	// sessionID 是当前会话标识。
	sessionID string
	// text 是当前提示聚合文本。
	text strings.Builder
	// thinking 是当前提示聚合思考文本。
	thinking strings.Builder
	// onText 是文本增量回调。
	onText func(string)
	// onThinking 是思考增量回调。
	onThinking func(string)
	// closeOnce 保证关闭流程只执行一次。
	closeOnce sync.Once
	// killOnce 保证进程树终止只执行一次。
	killOnce sync.Once
	// readDone 在读取协程结束时关闭。
	readDone chan struct{}
}

// startACPClient 启动命令行会话通道进程并创建客户端。
// [参数] ctx: 上下文；req: 启动参数。
// [返回] 会话通道客户端与可分类错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测协议启动 doubao acp serve。
func startACPClient(ctx context.Context, req acpStartRequest) (*acpClient, error) {
	if strings.TrimSpace(req.BinaryPath) == "" {
		return nil, mapCLIError(errEmptyCLIBinaryPath)
	}
	if strings.TrimSpace(req.WorkDir) == "" {
		return nil, mapCLIError(fmt.Errorf("会话通道工作目录为空"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if errCtx := ctx.Err(); errCtx != nil {
		return nil, mapCLIError(fmt.Errorf("会话通道启动已取消：%w", errCtx))
	}
	if errMkdir := os.MkdirAll(req.WorkDir, 0o700); errMkdir != nil {
		return nil, mapCLIError(fmt.Errorf(errPrepareCLIWorkdir, errMkdir))
	}
	mode := strings.TrimSpace(req.PermissionMode)
	if mode == "" {
		mode = defaultPermissionMode
	}
	args := []string{"acp", "serve", "-C", req.WorkDir, "--permission-mode", mode}
	if model := strings.TrimSpace(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if effort := strings.TrimSpace(req.Effort); effort != "" {
		args = append(args, "--effort", effort)
	}
	maxOutput := req.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}
	cmd := exec.Command(req.BinaryPath, args...)
	setCommandProcessGroup(cmd)
	cmd.Dir = req.WorkDir
	cmd.Env = applyProfileEnv(os.Environ(), req.XDGDataHome)
	stderrBuf := &cappedBuffer{max: maxOutput}
	cmd.Stderr = stderrBuf
	stdin, errIn := cmd.StdinPipe()
	if errIn != nil {
		return nil, mapCLIError(fmt.Errorf("创建会话通道标准输入管道失败：%w", errIn))
	}
	stdout, errOut := cmd.StdoutPipe()
	if errOut != nil {
		_ = stdin.Close()
		return nil, mapCLIError(fmt.Errorf("创建会话通道标准输出管道失败：%w", errOut))
	}
	if errStart := cmd.Start(); errStart != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, mapCLIError(fmt.Errorf("会话通道启动失败（%s）：%w", req.BinaryPath, errStart))
	}
	client := &acpClient{
		cmd:            cmd,
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderrBuf,
		maxOutputBytes: maxOutput,
		workDir:        req.WorkDir,
		pending:        make(map[string]chan acpMessage),
		readDone:       make(chan struct{}),
	}
	go client.readLoop()
	return client, nil
}

// initialize 完成会话通道握手并校验协议版本。
// [参数] ctx: 上下文。
// [返回] 可分类错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测协议发送 initialize 并校验响应。
func (c *acpClient) initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": acpProtocolVersion,
		"clientInfo": map[string]any{
			"name":    acpClientName,
			"version": version,
		},
		"clientCapabilities": map[string]any{
			"fs": map[string]any{
				"readTextFile":  true,
				"writeTextFile": true,
			},
			"terminal": true,
		},
	}
	raw, errReq := c.request(ctx, acpMethodInitialize, params)
	if errReq != nil {
		return mapCLIError(errReq)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return mapCLIError(fmt.Errorf("会话初始化响应为空"))
	}
	var res acpInitializeResult
	if errUnmarshal := json.Unmarshal(raw, &res); errUnmarshal != nil {
		return mapCLIError(fmt.Errorf("解析会话初始化响应失败：%w", errUnmarshal))
	}
	if res.ProtocolVersion != acpProtocolVersion {
		return mapCLIError(fmt.Errorf("会话通道协议版本不匹配：%d", res.ProtocolVersion))
	}
	return nil
}

// newSession 创建工作目录对应的会话并记录会话标识。
// [参数] ctx: 上下文。
// [返回] 会话标识与可分类错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测协议发送 session/new。
func (c *acpClient) newSession(ctx context.Context) (string, error) {
	params := map[string]any{
		"cwd":        c.workDir,
		"mcpServers": []any{},
	}
	raw, errReq := c.request(ctx, acpMethodSessionNew, params)
	if errReq != nil {
		return "", mapCLIError(errReq)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", mapCLIError(fmt.Errorf("会话创建响应为空"))
	}
	var res acpNewSessionResult
	if errUnmarshal := json.Unmarshal(raw, &res); errUnmarshal != nil {
		return "", mapCLIError(fmt.Errorf("解析会话创建响应失败：%w", errUnmarshal))
	}
	sessionID := strings.TrimSpace(res.SessionID)
	if sessionID == "" {
		return "", mapCLIError(fmt.Errorf("会话创建响应缺少会话标识"))
	}
	c.stateMu.Lock()
	c.sessionID = sessionID
	c.stateMu.Unlock()
	return sessionID, nil
}

// promptSession 在当前会话发送提示、处理增量通知并等待停止原因。
// [参数] ctx: 上下文；prompt: 提示词；onText: 文本增量回调，可为 nil；onThinking: 思考增量回调，可为 nil。
// [返回] 聚合结果与可分类错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测协议发送 session/prompt 并聚合文本与思考增量。
func (c *acpClient) promptSession(ctx context.Context, prompt string, onText, onThinking func(string)) (oneShotResult, error) {
	if strings.TrimSpace(prompt) == "" {
		return oneShotResult{}, mapCLIError(fmt.Errorf("会话提示词为空"))
	}
	c.stateMu.Lock()
	sessionID := c.sessionID
	c.text.Reset()
	c.thinking.Reset()
	c.onText = onText
	c.onThinking = onThinking
	c.stateMu.Unlock()
	if sessionID == "" {
		return oneShotResult{}, mapCLIError(fmt.Errorf("会话尚未创建"))
	}
	params := map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": prompt}},
	}
	raw, errReq := c.request(ctx, acpMethodSessionPrompt, params)
	if errReq != nil {
		return oneShotResult{}, mapCLIError(errReq)
	}
	var res acpPromptResult
	if len(bytes.TrimSpace(raw)) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &res); errUnmarshal != nil {
			return oneShotResult{}, mapCLIError(fmt.Errorf("解析会话提示响应失败：%w", errUnmarshal))
		}
	}
	c.stateMu.Lock()
	result := oneShotResult{
		Text:      c.text.String(),
		Thinking:  c.thinking.String(),
		SessionID: sessionID,
	}
	c.onText = nil
	c.onThinking = nil
	c.stateMu.Unlock()
	if res.StopReason == acpStopReasonCancelled {
		return result, mapCLIError(fmt.Errorf("permission_denied: 会话权限请求被拒绝或会话已取消"))
	}
	return result, nil
}

// handlePermissionRequest 默认拒绝服务端权限请求。
// [参数] msg: 服务端权限请求消息。
// [返回] 拒绝结果响应消息。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测口径返回 cancelled 拒绝权限请求。
func (c *acpClient) handlePermissionRequest(msg acpMessage) acpMessage {
	result, _ := json.Marshal(acpPermissionResult{Outcome: acpPermissionOutcome{Outcome: acpOutcomeCancelled}})
	return acpMessage{JSONRPC: acpJSONRPCVersion, ID: msg.ID, Result: result}
}

// rejectPathRequest 默认拒绝服务端文件系统与终端请求。
// [参数] msg: 服务端请求消息。
// [返回] 带方法不支持错误的响应消息。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按实测口径返回方法不支持错误拒绝文件系统与终端请求。
func (c *acpClient) rejectPathRequest(msg acpMessage) acpMessage {
	return acpMessage{
		JSONRPC: acpJSONRPCVersion,
		ID:      msg.ID,
		Error: &acpRPCError{
			Code:    acpErrorCodeMethodNotFound,
			Message: "not supported",
		},
	}
}

// request 发送 JSON-RPC 请求并等待对应标识的响应。
// [参数] ctx: 上下文；method: 方法名；params: 请求参数。
// [返回] 响应结果原文与错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，统一会话通道请求发送与响应等待。
func (c *acpClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	paramsRaw, errMarshal := json.Marshal(params)
	if errMarshal != nil {
		return nil, fmt.Errorf("序列化会话请求参数失败：%w", errMarshal)
	}
	c.idMu.Lock()
	c.nextID++
	id := c.nextID
	c.idMu.Unlock()
	rawID, errID := json.Marshal(id)
	if errID != nil {
		return nil, fmt.Errorf("序列化会话请求标识失败：%w", errID)
	}
	key := acpIDKey(rawID)
	ch := make(chan acpMessage, 1)
	c.pendingMu.Lock()
	c.pending[key] = ch
	c.pendingMu.Unlock()
	msg := acpMessage{JSONRPC: acpJSONRPCVersion, ID: rawID, Method: method, Params: paramsRaw}
	if errWrite := c.writeMessage(msg); errWrite != nil {
		c.removePending(key)
		return nil, errWrite
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, c.channelError()
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("acp_error(%d): %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.removePending(key)
		errWait := fmt.Errorf("等待会话响应取消或超时：%w", ctx.Err())
		c.abort(errWait)
		return nil, errWait
	}
}

// writeMessage 把一条 JSON-RPC 消息写入标准输入。
// [参数] msg: 待写入消息。
// [返回] 写入错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，串行写入行分隔 JSON-RPC 消息。
func (c *acpClient) writeMessage(msg acpMessage) error {
	data, errMarshal := json.Marshal(msg)
	if errMarshal != nil {
		return fmt.Errorf("序列化会话消息失败：%w", errMarshal)
	}
	data = append(data, '\n')
	_, errWrite := func() (int, error) {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		return c.stdin.Write(data)
	}()
	if errWrite != nil {
		err := fmt.Errorf("写入会话通道失败：%w", errWrite)
		c.abort(err)
		return err
	}
	return nil
}

// readLoop 持续读取会话通道输出并分发响应、通知与服务端请求。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，逐行读取 JSON-RPC 消息并处理输出上限。
func (c *acpClient) readLoop() {
	defer close(c.readDone)
	scanner := bufio.NewScanner(c.stdout)
	scanLimit := c.maxOutputBytes
	if scanLimit < 64*1024 {
		scanLimit = 64 * 1024
	}
	scanner.Buffer(make([]byte, 0, 64*1024), scanLimit+1)
	totalBytes := 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		totalBytes += len(line) + 1
		if totalBytes > c.maxOutputBytes {
			c.abort(fmt.Errorf("cli_output_limit: 会话通道输出超过上限 %d 字节", c.maxOutputBytes))
			return
		}
		if len(line) == 0 {
			continue
		}
		var msg acpMessage
		if errUnmarshal := json.Unmarshal(line, &msg); errUnmarshal != nil {
			c.abort(fmt.Errorf("解析会话消息失败：%w", errUnmarshal))
			return
		}
		c.dispatchMessage(msg)
	}
	if errScan := scanner.Err(); errScan != nil {
		if errors.Is(errScan, bufio.ErrTooLong) {
			c.abort(fmt.Errorf("cli_output_limit: 会话通道单行超过上限 %d 字节", c.maxOutputBytes))
			return
		}
		c.fail(fmt.Errorf("读取会话通道失败：%w", errScan))
		return
	}
	c.fail(fmt.Errorf("%w：%w", errACPClosed, io.EOF))
}

// dispatchMessage 按消息类型分发响应、通知与服务端请求。
// [参数] msg: 已解析消息。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，统一处理会话通知与默认拒绝服务端请求。
func (c *acpClient) dispatchMessage(msg acpMessage) {
	if msg.Method == "" {
		c.resolvePending(msg)
		return
	}
	if !acpHasID(msg.ID) {
		if msg.Method == acpMethodSessionUpdate {
			c.handleSessionUpdate(msg.Params)
		}
		return
	}
	var resp acpMessage
	if msg.Method == acpMethodRequestPermission {
		resp = c.handlePermissionRequest(msg)
	} else {
		resp = c.rejectPathRequest(msg)
	}
	_ = c.writeMessage(resp)
}

// handleSessionUpdate 解析会话更新通知并聚合文本与思考增量。
// [参数] params: 通知参数原文。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，处理 agent_message_chunk 与 agent_thought_chunk 回调。
func (c *acpClient) handleSessionUpdate(params json.RawMessage) {
	var payload acpSessionUpdateParams
	if errUnmarshal := json.Unmarshal(params, &payload); errUnmarshal != nil {
		c.abort(fmt.Errorf("解析会话更新通知失败：%w", errUnmarshal))
		return
	}
	update := payload.Update
	if update.Content == nil || update.Content.Type != "text" || update.Content.Text == "" {
		return
	}
	var callback func(string)
	c.stateMu.Lock()
	switch update.SessionUpdate {
	case "agent_message_chunk":
		c.text.WriteString(update.Content.Text)
		callback = c.onText
	case "agent_thought_chunk":
		c.thinking.WriteString(update.Content.Text)
		callback = c.onThinking
	default:
		c.stateMu.Unlock()
		return
	}
	c.stateMu.Unlock()
	if callback != nil {
		callback(update.Content.Text)
	}
}

// resolvePending 把响应消息投递给对应的等待请求。
// [参数] msg: 响应消息。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，按标识匹配并唤醒等待协程。
func (c *acpClient) resolvePending(msg acpMessage) {
	key := acpIDKey(msg.ID)
	if key == "" {
		return
	}
	c.pendingMu.Lock()
	ch, ok := c.pending[key]
	if ok {
		delete(c.pending, key)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}
	ch <- msg
	close(ch)
}

// removePending 移除等待响应表里的指定请求。
// [参数] key: 请求标识键。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，请求取消后清理等待表。
func (c *acpClient) removePending(key string) {
	c.pendingMu.Lock()
	delete(c.pending, key)
	c.pendingMu.Unlock()
}

// fail 记录通道错误并唤醒全部等待请求。
// [参数] err: 通道错误。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，通道结束时避免等待请求永久阻塞。
func (c *acpClient) fail(err error) {
	if err == nil {
		err = errACPClosed
	}
	c.errMu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.errMu.Unlock()
	c.pendingMu.Lock()
	for key, ch := range c.pending {
		delete(c.pending, key)
		close(ch)
	}
	c.pendingMu.Unlock()
}

// abort 终止通道并记录错误。
// [参数] err: 触发终止的错误。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，超时取消与输出异常时统一终止进程树。
func (c *acpClient) abort(err error) {
	c.fail(err)
	c.terminate()
}

// terminate 终止会话通道进程树。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，复用进程组温和到强制终止逻辑。
func (c *acpClient) terminate() {
	c.killOnce.Do(func() {
		_ = killProcessTree(c.cmd)
	})
}

// channelError 返回带标准错误摘要的通道错误。
// [参数] 无。
// [返回] 可分类的通道错误。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，通道异常时保留对端关闭原因与标准错误摘要。
func (c *acpClient) channelError() error {
	c.errMu.Lock()
	errRead := c.readErr
	c.errMu.Unlock()
	if errRead == nil {
		errRead = errACPClosed
	}
	detail := strings.TrimSpace(c.stderr.String())
	if detail != "" {
		return fmt.Errorf("会话通道异常：%w；%s", errRead, detail)
	}
	return fmt.Errorf("会话通道异常：%w", errRead)
}

// close 关闭会话通道并回收子进程。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，关闭标准输入后等待退出并兜底终止进程树。
func (c *acpClient) close() {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		select {
		case <-c.readDone:
		case <-time.After(cliTerminateGracePeriod):
			c.terminate()
			select {
			case <-c.readDone:
			case <-time.After(cliTerminateGracePeriod):
				_ = c.stdout.Close()
				<-c.readDone
			}
		}
		waitDone := make(chan struct{})
		go func() {
			_ = c.cmd.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(cliTerminateGracePeriod):
			c.terminate()
			select {
			case <-waitDone:
			case <-time.After(time.Second):
			}
		}
	})
}

// acpIDKey 把 JSON-RPC 标识归一化为等待表键。
// [参数] raw: 标识原文。
// [返回] 归一化键；空标识返回空串。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，兼容数字与字符串标识匹配。
func acpIDKey(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var number json.Number
	if errNum := json.Unmarshal(raw, &number); errNum == nil {
		return number.String()
	}
	var text string
	if errStr := json.Unmarshal(raw, &text); errStr == nil {
		return text
	}
	return trimmed
}

// acpHasID 判断消息是否带有有效标识。
// [参数] raw: 标识原文。
// [返回] 存在非空标识时返回 true。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，区分通知与服务端请求。
func acpHasID(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

// acpPoolKey 标识账号下可复用同一会话通道进程的配置键。
type acpPoolKey struct {
	// BinaryPath 命令行程序路径。
	BinaryPath string
	// XDGDataHome 账号独立数据根目录。
	XDGDataHome string
	// Model 模型编号或名称。
	Model string
	// Effort 推理强度。
	Effort string
	// PermissionMode 归一化后的权限模式。
	PermissionMode string
	// MaxOutputBytes 归一化后的输出字节上限。
	MaxOutputBytes int
}

// acpPooledEntry 是进程池内一个已完成握手的会话通道进程。
type acpPooledEntry struct {
	// key 是进程所属池键。
	key acpPoolKey
	// start 是创建进程时的启动参数模板。
	start acpStartRequest
	// client 是会话通道客户端。
	client *acpClient
	// workDir 是该进程独占的空工作目录。
	workDir string
	// lastUsed 是最近一次取用或归还时间。
	lastUsed time.Time
	// inUse 表示进程是否正被请求占用。
	inUse bool
}

// acpPool 管理每个账号下有界的会话通道常驻进程。
type acpPool struct {
	// mu 保护条目表与预留计数。
	mu sync.Mutex
	// entries 是池键到常驻条目的映射。
	entries map[acpPoolKey][]*acpPooledEntry
	// pendingAccount 是各账号正在创建中的条目数。
	pendingAccount map[string]int
	// pendingKey 是各池键正在创建中的条目数。
	pendingKey map[acpPoolKey]int
	// reaperOnce 保证后台空闲回收协程只启动一次。
	reaperOnce sync.Once
}

// acpProcessPool 是插件全局会话通道进程池。
var acpProcessPool = &acpPool{
	entries:        make(map[acpPoolKey][]*acpPooledEntry),
	pendingAccount: make(map[string]int),
	pendingKey:     make(map[acpPoolKey]int),
}

// acpPoolKeyFor 把启动参数归一化为池键，排除每次请求独立的工作目录。
// [参数] start: 启动参数。
// [返回] 归一化池键。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，按账号与模型配置复用会话通道进程。
func acpPoolKeyFor(start acpStartRequest) acpPoolKey {
	mode := strings.TrimSpace(start.PermissionMode)
	if mode == "" {
		mode = defaultPermissionMode
	}
	maxOutput := start.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}
	return acpPoolKey{
		BinaryPath:     strings.TrimSpace(start.BinaryPath),
		XDGDataHome:    strings.TrimSpace(start.XDGDataHome),
		Model:          strings.TrimSpace(start.Model),
		Effort:         strings.TrimSpace(start.Effort),
		PermissionMode: mode,
		MaxOutputBytes: maxOutput,
	}
}

// acpEntryAlive 判断池条目对应的会话通道进程是否仍在运行。
// [参数] entry: 池条目。
// [返回] 进程与读取协程仍存活时返回 true。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，复用前识别已退出进程。
func acpEntryAlive(entry *acpPooledEntry) bool {
	if entry == nil || entry.client == nil || entry.client.readDone == nil {
		return false
	}
	select {
	case <-entry.client.readDone:
		return false
	default:
	}
	entry.client.errMu.Lock()
	failed := entry.client.readErr != nil
	entry.client.errMu.Unlock()
	return !failed
}

// acpPoolLimits 从当前配置解析进程池上限、预热目标与空闲回收时长。
// [参数] cfg: 插件配置。
// [返回] 账号常驻进程上限、单个池键的预热目标与空闲回收时长。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，集中处理配置热更新后的池约束。
func acpPoolLimits(cfg Config) (int, int, time.Duration) {
	maxProcesses := cfg.MaxProcesses
	if maxProcesses <= 0 {
		maxProcesses = defaultMaxProcesses
	}
	warmTarget := cfg.WarmProcesses
	if warmTarget < 0 {
		warmTarget = 0
	}
	if warmTarget > maxProcesses {
		warmTarget = maxProcesses
	}
	minutes := cfg.IdleTimeoutMinutes
	if minutes <= 0 {
		minutes = defaultIdleTimeoutMinutes
	}
	return maxProcesses, warmTarget, time.Duration(minutes) * time.Minute
}

// startReaper 启动后台空闲进程回收协程。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，按当前配置周期回收空闲超时的常驻进程。
func (p *acpPool) startReaper() {
	p.reaperOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(acpPoolReaperInterval)
			defer ticker.Stop()
			for range ticker.C {
				cfg := currentConfig()
				maxProcesses, warmTarget, idleTimeout := acpPoolLimits(cfg)
				p.mu.Lock()
				toClose := p.trimLocked(time.Now(), maxProcesses, warmTarget, idleTimeout)
				p.mu.Unlock()
				p.closeEntries(toClose)
			}
		}()
	})
}

// acquire 从进程池获取一个已握手的会话通道进程，没有空闲时按上限新建。
// [参数] ctx: 上下文；start: 启动参数。
// [返回] 被占用的池条目与可分类错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，支持预热复用、上限淘汰与容量不足 429 分类。
func (p *acpPool) acquire(ctx context.Context, start acpStartRequest) (*acpPooledEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := currentConfig()
	maxProcesses, warmTarget, idleTimeout := acpPoolLimits(cfg)
	p.startReaper()
	key := acpPoolKeyFor(start)
	now := time.Now()
	var toClose []*acpPooledEntry
	p.mu.Lock()
	toClose = append(toClose, p.trimLocked(now, maxProcesses, warmTarget, idleTimeout)...)
	entry := p.takeIdleLocked(key, now)
	if entry != nil {
		p.mu.Unlock()
		p.closeEntries(toClose)
		return entry, nil
	}
	if p.accountResidentLocked(key.XDGDataHome) >= maxProcesses {
		evicted := p.evictOldestIdleLocked(key.XDGDataHome, nil)
		if evicted == nil {
			p.mu.Unlock()
			p.closeEntries(toClose)
			return nil, mapCLIError(fmt.Errorf("rate_limit: 会话通道进程池已满"))
		}
		toClose = append(toClose, evicted)
	}
	p.pendingAccount[key.XDGDataHome]++
	p.pendingKey[key]++
	p.mu.Unlock()
	p.closeEntries(toClose)
	created, errCreate := p.createEntry(ctx, start, key, now)
	p.mu.Lock()
	p.pendingAccount[key.XDGDataHome]--
	if p.pendingAccount[key.XDGDataHome] <= 0 {
		delete(p.pendingAccount, key.XDGDataHome)
	}
	p.pendingKey[key]--
	if p.pendingKey[key] <= 0 {
		delete(p.pendingKey, key)
	}
	if errCreate != nil {
		p.mu.Unlock()
		return nil, errCreate
	}
	created.inUse = true
	created.lastUsed = time.Now()
	p.entries[key] = append(p.entries[key], created)
	p.mu.Unlock()
	return created, nil
}

// release 归还池条目；存活进程回到空闲复用，退出进程被清理后按预热目标补位。
// [参数] entry: 被归还的池条目。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，处理空闲复用、异常退出清理与预热补位。
func (p *acpPool) release(entry *acpPooledEntry) {
	if entry == nil {
		return
	}
	cfg := currentConfig()
	maxProcesses, warmTarget, idleTimeout := acpPoolLimits(cfg)
	now := time.Now()
	var toClose []*acpPooledEntry
	p.mu.Lock()
	if acpEntryAlive(entry) {
		entry.inUse = false
		entry.lastUsed = now
		toClose = append(toClose, p.trimLocked(now, maxProcesses, warmTarget, idleTimeout)...)
	} else {
		p.removeEntryLocked(entry)
		toClose = append(toClose, entry)
		toClose = append(toClose, p.trimLocked(now, maxProcesses, warmTarget, idleTimeout)...)
	}
	p.mu.Unlock()
	p.closeEntries(toClose)
	if warmTarget > 0 {
		warmCtx, cancel := context.WithTimeout(context.Background(), acpWarmStartTimeout)
		defer cancel()
		p.warmKey(warmCtx, entry.start, entry.key, maxProcesses, warmTarget)
	}
}

// warmKey 为指定池键补充空闲预热进程，失败时记录日志并停止补充。
// [参数] ctx: 上下文；template: 启动参数模板；key: 池键；maxProcesses: 账号上限；warmTarget: 预热目标。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，按预热目标与账号上限有界补位。
func (p *acpPool) warmKey(ctx context.Context, template acpStartRequest, key acpPoolKey, maxProcesses, warmTarget int) {
	for {
		p.mu.Lock()
		if p.keyResidentLocked(key) >= warmTarget || p.accountResidentLocked(key.XDGDataHome) >= maxProcesses {
			p.mu.Unlock()
			return
		}
		p.pendingAccount[key.XDGDataHome]++
		p.pendingKey[key]++
		p.mu.Unlock()
		entry, errCreate := p.createEntry(ctx, template, key, time.Now())
		p.mu.Lock()
		p.pendingAccount[key.XDGDataHome]--
		if p.pendingAccount[key.XDGDataHome] <= 0 {
			delete(p.pendingAccount, key.XDGDataHome)
		}
		p.pendingKey[key]--
		if p.pendingKey[key] <= 0 {
			delete(p.pendingKey, key)
		}
		if errCreate != nil {
			p.mu.Unlock()
			log.Printf("[doubao] 会话通道预热进程失败：%v", errCreate)
			return
		}
		entry.inUse = false
		entry.lastUsed = time.Now()
		p.entries[key] = append(p.entries[key], entry)
		p.mu.Unlock()
	}
}

// trimLocked 清理已退出、空闲超时与超过上限的空闲池条目，返回需关闭的条目列表。
// [参数] now: 当前时间；maxProcesses: 账号常驻上限；warmTarget: 单池键空闲上限；idleTimeout: 空闲回收时长。
// [返回] 需要移出集合并关闭的条目。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，统一处理进程退出、空闲超时与配置缩容。
func (p *acpPool) trimLocked(now time.Time, maxProcesses, warmTarget int, idleTimeout time.Duration) []*acpPooledEntry {
	var toClose []*acpPooledEntry
	for key, list := range p.entries {
		kept := make([]*acpPooledEntry, 0, len(list))
		for _, entry := range list {
			expired := !entry.inUse && idleTimeout > 0 && now.Sub(entry.lastUsed) > idleTimeout
			if !acpEntryAlive(entry) || expired {
				toClose = append(toClose, entry)
				continue
			}
			kept = append(kept, entry)
		}
		if len(kept) == 0 {
			delete(p.entries, key)
		} else {
			p.entries[key] = kept
		}
	}
	keys := make([]acpPoolKey, 0, len(p.entries))
	for key := range p.entries {
		keys = append(keys, key)
	}
	for _, key := range keys {
		keyCopy := key
		idleCount := 0
		for _, entry := range p.entries[keyCopy] {
			if !entry.inUse {
				idleCount++
			}
		}
		for idleCount > warmTarget {
			evicted := p.evictOldestIdleLocked("", &keyCopy)
			if evicted == nil {
				break
			}
			toClose = append(toClose, evicted)
			idleCount--
		}
	}
	accounts := make(map[string]struct{})
	for key := range p.entries {
		accounts[key.XDGDataHome] = struct{}{}
	}
	for account := range accounts {
		for p.accountResidentLocked(account) > maxProcesses {
			evicted := p.evictOldestIdleLocked(account, nil)
			if evicted == nil {
				break
			}
			toClose = append(toClose, evicted)
		}
	}
	return toClose
}

// takeIdleLocked 从指定池键取最近使用的空闲存活进程并标记占用。
// [参数] key: 池键；now: 当前时间。
// [返回] 可用池条目；没有空闲时返回 nil。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，优先复用最近使用的空闲进程。
func (p *acpPool) takeIdleLocked(key acpPoolKey, now time.Time) *acpPooledEntry {
	var candidate *acpPooledEntry
	for _, entry := range p.entries[key] {
		if entry.inUse || !acpEntryAlive(entry) {
			continue
		}
		if candidate == nil || entry.lastUsed.After(candidate.lastUsed) {
			candidate = entry
		}
	}
	if candidate == nil {
		return nil
	}
	candidate.inUse = true
	candidate.lastUsed = now
	return candidate
}

// removeEntryLocked 从条目表移除指定池条目。
// [参数] entry: 池条目。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，移除退出或被淘汰的池条目。
func (p *acpPool) removeEntryLocked(entry *acpPooledEntry) {
	list := p.entries[entry.key]
	kept := make([]*acpPooledEntry, 0, len(list))
	removed := false
	for _, item := range list {
		if item == entry {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed {
		return
	}
	if len(kept) == 0 {
		delete(p.entries, entry.key)
	} else {
		p.entries[entry.key] = kept
	}
}

// evictOldestIdleLocked 从条目表移除并返回最久未用的空闲条目。
// [参数] account: 账号数据目录；onlyKey: 指定池键，为 nil 时按账号范围匹配。
// [返回] 被移除的空闲条目；没有空闲条目时返回 nil。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，超限时优先淘汰最久未用空闲进程。
func (p *acpPool) evictOldestIdleLocked(account string, onlyKey *acpPoolKey) *acpPooledEntry {
	var oldest *acpPooledEntry
	for key, list := range p.entries {
		if onlyKey != nil {
			if key != *onlyKey {
				continue
			}
		} else if key.XDGDataHome != account {
			continue
		}
		for _, entry := range list {
			if entry.inUse {
				continue
			}
			if oldest == nil || entry.lastUsed.Before(oldest.lastUsed) {
				oldest = entry
			}
		}
	}
	if oldest == nil {
		return nil
	}
	p.removeEntryLocked(oldest)
	return oldest
}

// accountResidentLocked 返回指定账号的常驻与创建中条目总数。
// [参数] account: 账号数据目录。
// [返回] 条目总数。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，计数账号常驻进程上限。
func (p *acpPool) accountResidentLocked(account string) int {
	count := p.pendingAccount[account]
	for key, list := range p.entries {
		if key.XDGDataHome == account {
			count += len(list)
		}
	}
	return count
}

// keyResidentLocked 返回指定池键的常驻与创建中条目总数。
// [参数] key: 池键。
// [返回] 条目总数。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，计数单池键预热目标。
func (p *acpPool) keyResidentLocked(key acpPoolKey) int {
	return len(p.entries[key]) + p.pendingKey[key]
}

// createEntry 为池创建独立工作目录并启动完成握手的会话通道进程。
// [参数] ctx: 上下文；template: 启动参数模板；key: 池键；now: 创建时间。
// [返回] 新池条目与可分类错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，池条目独占工作目录并预完成 initialize。
func (p *acpPool) createEntry(ctx context.Context, template acpStartRequest, key acpPoolKey, now time.Time) (*acpPooledEntry, error) {
	cfg := currentConfig()
	baseDir := strings.TrimSpace(cfg.CLIWorkdir)
	if baseDir != "" {
		if errMkdir := os.MkdirAll(baseDir, 0o700); errMkdir != nil {
			return nil, mapCLIError(fmt.Errorf(errPrepareCLIWorkdir, errMkdir))
		}
	}
	created, errTemp := os.MkdirTemp(baseDir, "doubao-acp-pool-*")
	if errTemp != nil {
		return nil, mapCLIError(fmt.Errorf("创建会话通道进程工作目录失败：%w", errTemp))
	}
	startReq := template
	startReq.BinaryPath = key.BinaryPath
	startReq.WorkDir = created
	startReq.XDGDataHome = key.XDGDataHome
	startReq.Model = key.Model
	startReq.Effort = key.Effort
	startReq.PermissionMode = key.PermissionMode
	startReq.MaxOutputBytes = key.MaxOutputBytes
	client, errStart := startACPClient(ctx, startReq)
	if errStart != nil {
		_ = os.RemoveAll(created)
		return nil, errStart
	}
	if errInit := client.initialize(ctx); errInit != nil {
		client.close()
		_ = os.RemoveAll(created)
		return nil, errInit
	}
	return &acpPooledEntry{
		key:      key,
		start:    startReq,
		client:   client,
		workDir:  created,
		lastUsed: now,
	}, nil
}

// closeEntries 关闭并回收指定池条目对应的进程与工作目录。
// [参数] entries: 待关闭池条目列表。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，统一回收会话通道进程与独立工作目录。
func (p *acpPool) closeEntries(entries []*acpPooledEntry) {
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if entry.client != nil {
			entry.client.close()
		}
		if strings.TrimSpace(entry.workDir) != "" {
			_ = os.RemoveAll(entry.workDir)
		}
	}
}

// closeAll 关闭进程池内全部条目，供测试与收尾清理使用。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，避免测试夹具遗留常驻进程。
func (p *acpPool) closeAll() {
	p.mu.Lock()
	var all []*acpPooledEntry
	for key, list := range p.entries {
		all = append(all, list...)
		delete(p.entries, key)
	}
	p.pendingAccount = make(map[string]int)
	p.pendingKey = make(map[acpPoolKey]int)
	p.mu.Unlock()
	p.closeEntries(all)
}

// executeOneShotACP 按会话通道进程池执行一次提示请求并聚合结果。
// [参数] ctx: 上下文；req: 一次性执行请求。
// [返回] 聚合结果与可分类错误。
// 最近修改时间：2027-01-01 23:30:00；改动原因：新增，供 cli_transport 为 acp 时复用进程池执行请求。
func executeOneShotACP(ctx context.Context, req oneShotRequest) (oneShotResult, error) {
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
	releaseSlot, errSlot := cliProcessGate.acquire(ctx, req.XDGDataHome, cfg.MaxProcesses, cfg.MaxQueue)
	if errSlot != nil {
		return oneShotResult{}, errSlot
	}
	defer releaseSlot()
	startReq := acpStartRequest{
		BinaryPath:     req.BinaryPath,
		WorkDir:        req.WorkDir,
		XDGDataHome:    req.XDGDataHome,
		Model:          req.Model,
		Effort:         req.Effort,
		PermissionMode: req.PermissionMode,
		MaxOutputBytes: req.MaxOutputBytes,
	}
	entry, errAcquire := acpProcessPool.acquire(ctx, startReq)
	if errAcquire != nil {
		return oneShotResult{}, errAcquire
	}
	defer acpProcessPool.release(entry)
	if _, errSession := entry.client.newSession(ctx); errSession != nil {
		return oneShotResult{}, errSession
	}
	return entry.client.promptSession(ctx, req.Prompt, req.OnText, req.OnThinking)
}
