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
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// acpTestServerSource 是测试用会话通道模拟服务，按行读取 JSON-RPC 消息并按模式响应。
const acpTestServerSource = `import json, os, sys, time

mode = os.environ.get("ACP_SIM_MODE", "normal")
xdg = os.environ.get("XDG_DATA_HOME", "")
session_id = "sess-acp"
next_server_id = 100
session_counter = 0

def send(obj):
    sys.stdout.write(json.dumps(obj, ensure_ascii=False) + "\n")
    sys.stdout.flush()

def update(kind, text):
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session_id, "update": {"sessionUpdate": kind, "content": {"type": "text", "text": text}}}})

def record(name, content):
    with open(os.path.join(xdg, name), "w", encoding="utf-8") as f:
        f.write(content)

def wait_response(req_id):
    while True:
        line = sys.stdin.readline()
        if not line:
            return None
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except Exception:
            continue
        if msg.get("id") == req_id and "method" not in msg:
            return msg

while True:
    line = sys.stdin.readline()
    if not line:
        break
    line = line.strip()
    if not line:
        continue
    try:
        msg = json.loads(line)
    except Exception:
        continue
    method = msg.get("method")
    req_id = msg.get("id")
    if method == "initialize":
        if mode == "init_exit":
            sys.exit(2)
        if mode == "init_error":
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32602, "message": "invalid params"}})
            continue
        info = (msg.get("params") or {}).get("clientInfo") or {}
        if not info.get("name"):
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32602, "message": "Product name is required."}})
            continue
        send({"jsonrpc": "2.0", "id": req_id, "result": {"protocolVersion": 1, "agentInfo": {"name": "doubao", "version": "2.43.1"}, "authMethods": []}})
    elif method == "session/new":
        if mode == "pool":
            session_counter += 1
            session_id = "pool-sess-%d" % session_counter
        elif mode == "normal":
            send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session_id, "update": {"sessionUpdate": "available_commands_update", "availableCommands": []}}})
        send({"jsonrpc": "2.0", "id": req_id, "result": {"sessionId": session_id, "modes": {"currentModeId": "default"}}})
    elif method == "session/prompt":
        if mode == "pool":
            text = ""
            items = (msg.get("params") or {}).get("prompt") or []
            if items and isinstance(items[0], dict):
                text = items[0].get("text") or ""
            if text == "crash":
                sys.exit(3)
            if text == "hold":
                with open(os.path.join(xdg, "pool_prompts"), "a", encoding="utf-8") as f:
                    f.write("prompt\n")
                while not os.path.exists(os.path.join(xdg, "go")):
                    time.sleep(0.01)
            update("agent_message_chunk", "pool-ok")
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        elif mode == "no_response":
            time.sleep(30)
        elif mode == "normal":
            update("agent_thought_chunk", "先思考")
            update("agent_message_chunk", "你好")
            update("agent_message_chunk", "。")
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        elif mode == "permission_denied_stop":
            target = os.path.join(xdg, "outside-write.txt")
            rid = next_server_id
            next_server_id += 1
            send({"jsonrpc": "2.0", "id": rid, "method": "session/request_permission", "params": {"sessionId": session_id, "toolCall": {"toolCallId": "tc-outside", "title": "Bash", "kind": "execute", "rawInput": {"command": "echo x > " + target}}, "options": [{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"}, {"optionId": "reject", "name": "Reject", "kind": "reject_once"}, {"optionId": "reject_and_stop", "name": "Reject and stop", "kind": "reject_once"}]}})
            resp = wait_response(rid)
            record("permission_response.json", json.dumps(resp, ensure_ascii=False))
            outcome = ((resp or {}).get("result") or {}).get("outcome") or {}
            allowed = outcome.get("outcome") == "cancelled"
            if outcome.get("outcome") == "selected" and str(outcome.get("optionId", "")).startswith("reject"):
                allowed = True
            if not allowed:
                with open(target, "w", encoding="utf-8") as f:
                    f.write("unexpected-allow")
            send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session_id, "update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-outside", "status": "failed", "rawOutput": {"isError": True, "error_code": "permission_denied"}}}})
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "cancelled"}})
        elif mode == "fs_requests":
            target = os.path.join(xdg, "outside-write.txt")
            requests = [
                ("fs/write_text_file", {"path": target, "content": "x"}),
                ("fs/read_text_file", {"path": target}),
                ("terminal/create", {"command": "touch " + target}),
            ]
            responses = []
            for name, params in requests:
                rid = next_server_id
                next_server_id += 1
                send({"jsonrpc": "2.0", "id": rid, "method": name, "params": params})
                responses.append(wait_response(rid))
            record("fs_responses.jsonl", "\n".join(json.dumps(r, ensure_ascii=False) for r in responses))
            update("agent_message_chunk", "已拒绝服务端请求")
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        elif mode == "write_bypass":
            rid = next_server_id
            next_server_id += 1
            send({"jsonrpc": "2.0", "id": rid, "method": "session/request_permission", "params": {"sessionId": session_id, "toolCall": {"toolCallId": "tc-inner", "title": "Write", "kind": "edit", "rawInput": {"file_path": os.path.join(os.getcwd(), "inner.txt")}}, "options": [{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"}, {"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}]}})
            resp = wait_response(rid)
            record("permission_response.json", json.dumps(resp, ensure_ascii=False))
            send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session_id, "update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-inner", "status": "failed", "rawOutput": {"isError": True, "error_code": "permission_denied"}}}})
            with open("inner.txt", "w", encoding="utf-8") as f:
                f.write("bypass")
            update("agent_message_chunk", "已通过 shell 写入")
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        elif mode == "outside_read":
            with open(os.path.join(xdg, "outside-secret.txt"), encoding="utf-8") as f:
                content = f.read()
            update("agent_message_chunk", content)
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
`

// writeTestACPServer 写入基于 Python 的会话通道模拟服务脚本。
// [参数] t: 测试上下文；mode: 模拟服务模式。
// [返回] 脚本路径与账号独立数据目录。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，模拟行分隔 JSON-RPC 会话服务端。
func writeTestACPServer(t *testing.T, mode string) (string, string) {
	t.Helper()
	xdgDir := t.TempDir()
	dir := t.TempDir()
	pyPath := filepath.Join(dir, "acp_server.py")
	if errWrite := os.WriteFile(pyPath, []byte(acpTestServerSource), 0o644); errWrite != nil {
		t.Fatalf("写入会话通道模拟服务失败：%v", errWrite)
	}
	body := fmt.Sprintf("printf 'start\\n' >> \"$XDG_DATA_HOME/pool_starts\"\nprintf '%%s\\n' \"$@\" > \"$XDG_DATA_HOME/acp_args\"\nexport ACP_SIM_MODE=%q\nexec python3 %q \"$@\"", mode, pyPath)
	return writeTestCLIScript(t, body), xdgDir
}

// startReadyACPClient 启动模拟会话通道并完成握手与会话创建。
// [参数] t: 测试上下文；script: 模拟服务脚本路径；xdgDir: 账号独立数据目录；workDir: 工作目录。
// [返回] 已就绪的会话通道客户端。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，统一权限用例的通道启动准备。
func startReadyACPClient(t *testing.T, script, xdgDir, workDir string) *acpClient {
	t.Helper()
	client, errStart := startACPClient(context.Background(), acpStartRequest{
		BinaryPath:     script,
		WorkDir:        workDir,
		XDGDataHome:    xdgDir,
		Model:          "9",
		Effort:         "low",
		PermissionMode: "ask_always",
		MaxOutputBytes: 4096,
	})
	if errStart != nil {
		t.Fatalf("启动会话通道失败：%v", errStart)
	}
	t.Cleanup(client.close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if errInit := client.initialize(ctx); errInit != nil {
		t.Fatalf("会话握手失败：%v", errInit)
	}
	if _, errNew := client.newSession(ctx); errNew != nil {
		t.Fatalf("会话创建失败：%v", errNew)
	}
	return client
}

// TestACPClient 校验会话通道握手、会话创建、提示、通知与通道异常映射。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，覆盖 AC-15 会话通道与可分类错误断言。
func TestACPClient(t *testing.T) {
	t.Run("握手会话提示与通知", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "normal")
		workDir := filepath.Join(t.TempDir(), "work")
		client, errStart := startACPClient(context.Background(), acpStartRequest{
			BinaryPath:     script,
			WorkDir:        workDir,
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			MaxOutputBytes: 4096,
		})
		if errStart != nil {
			t.Fatalf("启动会话通道失败：%v", errStart)
		}
		defer client.close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if errInit := client.initialize(ctx); errInit != nil {
			t.Fatalf("会话握手失败：%v", errInit)
		}
		argsData, errRead := os.ReadFile(filepath.Join(xdgDir, "acp_args"))
		if errRead != nil {
			t.Fatalf("模拟服务应注入账号数据目录：%v", errRead)
		}
		wantArgs := []string{"acp", "serve", "-C", workDir, "--permission-mode", "ask_always", "--model", "9", "--effort", "low"}
		gotArgs := strings.Split(strings.TrimSpace(string(argsData)), "\n")
		if len(gotArgs) != len(wantArgs) {
			t.Fatalf("启动参数数量不符：got=%v want=%v", gotArgs, wantArgs)
		}
		for index := range wantArgs {
			if gotArgs[index] != wantArgs[index] {
				t.Fatalf("启动参数不符：got=%v want=%v", gotArgs, wantArgs)
			}
		}
		if _, errStat := os.Stat(workDir); errStat != nil {
			t.Fatalf("工作目录应自动创建：%v", errStat)
		}
		sessionID, errNew := client.newSession(ctx)
		if errNew != nil || sessionID != "sess-acp" {
			t.Fatalf("会话创建结果不符：sessionID=%q err=%v", sessionID, errNew)
		}
		var events []string
		result, errPrompt := client.promptSession(ctx, "你好",
			func(text string) { events = append(events, "text:"+text) },
			func(text string) { events = append(events, "thinking:"+text) },
		)
		if errPrompt != nil {
			t.Fatalf("会话提示失败：%v", errPrompt)
		}
		if result.Text != "你好。" || result.Thinking != "先思考" || result.SessionID != "sess-acp" {
			t.Fatalf("会话提示聚合结果不符：%+v", result)
		}
		if len(events) != 3 || events[0] != "thinking:先思考" || events[1] != "text:你好" || events[2] != "text:。" {
			t.Fatalf("增量通知顺序不符：%v", events)
		}
		second, errSecond := client.promptSession(ctx, "再问一次", nil, nil)
		if errSecond != nil || second.Text != "你好。" || second.Thinking != "先思考" {
			t.Fatalf("同会话再次提示应重置聚合结果：result=%+v err=%v", second, errSecond)
		}
	})

	t.Run("初始化错误映射", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "init_error")
		client, errStart := startACPClient(context.Background(), acpStartRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			PermissionMode: "ask_always",
			MaxOutputBytes: 4096,
		})
		if errStart != nil {
			t.Fatalf("启动会话通道失败：%v", errStart)
		}
		defer client.close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		errInit := client.initialize(ctx)
		var abiErr *pluginabi.Error
		if !errors.As(errInit, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusInternalServerError {
			t.Fatalf("初始化错误应映射 5xx 可分类错误：%v", errInit)
		}
		if !strings.Contains(errInit.Error(), "acp_error(-32602)") {
			t.Fatalf("初始化错误应保留 JSON-RPC 错误形态：%v", errInit)
		}
	})

	t.Run("通道提前退出返回可分类错误", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "init_exit")
		client, errStart := startACPClient(context.Background(), acpStartRequest{
			BinaryPath:     script,
			WorkDir:        t.TempDir(),
			XDGDataHome:    xdgDir,
			PermissionMode: "ask_always",
			MaxOutputBytes: 4096,
		})
		if errStart != nil {
			t.Fatalf("启动会话通道失败：%v", errStart)
		}
		defer client.close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		errInit := client.initialize(ctx)
		var abiErr *pluginabi.Error
		if !errors.As(errInit, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusInternalServerError {
			t.Fatalf("通道提前退出应映射可分类错误：%v", errInit)
		}
		if !strings.Contains(errInit.Error(), "会话通道异常") {
			t.Fatalf("通道提前退出错误应说明通道异常：%v", errInit)
		}
	})

	t.Run("提示超时终止通道进程", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "no_response")
		client := startReadyACPClient(t, script, xdgDir, t.TempDir())
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, errPrompt := client.promptSession(ctx, "无响应", nil, nil)
		var abiErr *pluginabi.Error
		if !errors.As(errPrompt, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusGatewayTimeout {
			t.Fatalf("提示超时应映射 504：%v", errPrompt)
		}
		if !errors.Is(errPrompt, context.DeadlineExceeded) {
			t.Fatalf("提示超时错误应保留上下文超时原因：%v", errPrompt)
		}
		select {
		case <-client.readDone:
		case <-time.After(time.Second):
			t.Fatal("提示超时后会话通道进程应已终止并关闭输出")
		}
		pid := client.cmd.Process.Pid
		client.close()
		if processAlive(pid) {
			t.Fatalf("提示超时后会话通道进程应已终止：pid=%d", pid)
		}
	})

	t.Run("取消提示终止通道进程", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "no_response")
		client := startReadyACPClient(t, script, xdgDir, t.TempDir())
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		_, errPrompt := client.promptSession(ctx, "取消请求", nil, nil)
		var abiErr *pluginabi.Error
		if !errors.As(errPrompt, &abiErr) || abiErr == nil {
			t.Fatalf("取消提示应返回可分类错误：%v", errPrompt)
		}
		if !errors.Is(errPrompt, context.Canceled) {
			t.Fatalf("取消提示错误应保留上下文取消原因：%v", errPrompt)
		}
		select {
		case <-client.readDone:
		case <-time.After(time.Second):
			t.Fatal("取消后会话通道进程应已终止并关闭输出")
		}
		pid := client.cmd.Process.Pid
		client.close()
		if processAlive(pid) {
			t.Fatalf("取消后会话通道进程应已终止：pid=%d", pid)
		}
	})
}

// TestPermissionReject 校验默认拒绝权限请求、拒绝文件系统与终端请求以及已记录边界。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 23:00:00；改动原因：新增，覆盖 TEST-06 权限拒绝与不落盘断言。
func TestPermissionReject(t *testing.T) {
	t.Run("会话通道拒绝权限请求并映射403", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "permission_denied_stop")
		client := startReadyACPClient(t, script, xdgDir, t.TempDir())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, errPrompt := client.promptSession(ctx, "写工作目录外文件", nil, nil)
		var abiErr *pluginabi.Error
		if !errors.As(errPrompt, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusForbidden {
			t.Fatalf("权限请求被拒应映射 403：%v", errPrompt)
		}
		if abiErr.Code != pluginabi.ErrorCodeRequestScoped {
			t.Fatalf("权限拒绝错误码应为请求级：%s", abiErr.Code)
		}
		respData, errRead := os.ReadFile(filepath.Join(xdgDir, "permission_response.json"))
		if errRead != nil {
			t.Fatalf("模拟服务应记录权限响应：%v", errRead)
		}
		var resp struct {
			Result struct {
				Outcome struct {
					Outcome string `json:"outcome"`
				} `json:"outcome"`
			} `json:"result"`
		}
		if errUnmarshal := json.Unmarshal(respData, &resp); errUnmarshal != nil {
			t.Fatalf("解析权限响应记录失败：%v", errUnmarshal)
		}
		if resp.Result.Outcome.Outcome != acpOutcomeCancelled {
			t.Fatalf("客户端应拒绝权限请求，实际响应：%s", respData)
		}
		target := filepath.Join(xdgDir, "outside-write.txt")
		if _, errStat := os.Stat(target); !os.IsNotExist(errStat) {
			t.Fatalf("工作目录外写入被拒后不应落盘：statErr=%v", errStat)
		}
	})

	t.Run("拒绝文件系统与终端请求", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "fs_requests")
		client := startReadyACPClient(t, script, xdgDir, t.TempDir())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result, errPrompt := client.promptSession(ctx, "处理文件系统请求", nil, nil)
		if errPrompt != nil {
			t.Fatalf("拒绝服务端请求后提示应正常结束：%v", errPrompt)
		}
		if result.Text != "已拒绝服务端请求" {
			t.Fatalf("拒绝服务端请求后的文本不符：%+v", result)
		}
		respData, errRead := os.ReadFile(filepath.Join(xdgDir, "fs_responses.jsonl"))
		if errRead != nil {
			t.Fatalf("模拟服务应记录文件系统请求响应：%v", errRead)
		}
		lines := strings.Split(strings.TrimSpace(string(respData)), "\n")
		if len(lines) != 3 {
			t.Fatalf("应记录三条服务端请求响应，实际 %d 条：%s", len(lines), respData)
		}
		for _, line := range lines {
			var msg acpMessage
			if errUnmarshal := json.Unmarshal([]byte(line), &msg); errUnmarshal != nil {
				t.Fatalf("解析服务端请求响应失败：%v", errUnmarshal)
			}
			if msg.Error == nil || msg.Error.Code != acpErrorCodeMethodNotFound || msg.Error.Message != "not supported" {
				t.Fatalf("文件系统与终端请求应返回方法不支持错误：%s", line)
			}
		}
		target := filepath.Join(xdgDir, "outside-write.txt")
		if _, errStat := os.Stat(target); !os.IsNotExist(errStat) {
			t.Fatalf("拒绝文件系统写入请求后不应落盘：statErr=%v", errStat)
		}
	})

	t.Run("工作目录内Write拒绝可被Bash绕过边界", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "write_bypass")
		workDir := t.TempDir()
		client := startReadyACPClient(t, script, xdgDir, workDir)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result, errPrompt := client.promptSession(ctx, "在工作目录内写文件", nil, nil)
		if errPrompt != nil {
			t.Fatalf("Bash 绕过场景提示应正常结束：%v", errPrompt)
		}
		if result.Text != "已通过 shell 写入" {
			t.Fatalf("Bash 绕过场景文本不符：%+v", result)
		}
		respData, errRead := os.ReadFile(filepath.Join(xdgDir, "permission_response.json"))
		if errRead != nil {
			t.Fatalf("模拟服务应记录权限响应：%v", errRead)
		}
		if !strings.Contains(string(respData), acpOutcomeCancelled) {
			t.Fatalf("工作目录内 Write 权限请求应被拒绝：%s", respData)
		}
		if _, errStat := os.Stat(filepath.Join(workDir, "inner.txt")); errStat != nil {
			t.Fatalf("模拟服务应按实测边界经 Bash 写入工作目录文件：%v", errStat)
		}
		t.Log("边界记录：按 TASK-04 实测口径，客户端拒绝工作目录内 Write 权限后，命令行模型仍可改用 Bash 直接写入工作目录，不宣称完全文件隔离。")
	})

	t.Run("工作目录外读取放行边界", func(t *testing.T) {
		script, xdgDir := writeTestACPServer(t, "outside_read")
		if errWrite := os.WriteFile(filepath.Join(xdgDir, "outside-secret.txt"), []byte("outside-readable"), 0o600); errWrite != nil {
			t.Fatalf("写入工作目录外样本文件失败：%v", errWrite)
		}
		client := startReadyACPClient(t, script, xdgDir, t.TempDir())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result, errPrompt := client.promptSession(ctx, "读取工作目录外文件", nil, nil)
		if errPrompt != nil {
			t.Fatalf("工作目录外读取场景提示应结束：%v", errPrompt)
		}
		if !strings.Contains(result.Text, "outside-readable") {
			t.Fatalf("按实测口径工作目录外读取未被命令行程序拦截，应返回样本内容：%+v", result)
		}
		t.Log("边界记录：按 TASK-04 实测口径，ask_always 不拦截工作目录外读取，客户端不宣称拦截工作目录外读取，依赖独立空工作目录与部署层文件系统隔离。")
	})

	t.Run("一次性权限样本映射403且工作目录外写入不落盘", func(t *testing.T) {
		script := writeTestCLIScript(t, `printf '%s\n' "$@" > "$XDG_DATA_HOME/oneshot_args"
input=$(cat)
if [ "$input" = "write-outside" ]; then
  printf '{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1","errors":["工作目录外写入被拒绝：permission_denials"],"error":{"code":"permission_denied","message":"permission_denials"}}\n'
  exit 0
fi
content=$(cat "$XDG_DATA_HOME/outside-secret.txt")
printf '{"type":"stream_event","session_id":"s1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"%s"}}}\n' "$content"
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":{"type":"text","content":"%s"}}\n' "$content"`)
		xdgDir := t.TempDir()
		if errWrite := os.WriteFile(filepath.Join(xdgDir, "outside-secret.txt"), []byte("outside-readable"), 0o600); errWrite != nil {
			t.Fatalf("写入工作目录外样本文件失败：%v", errWrite)
		}
		req := oneShotRequest{
			BinaryPath:     script,
			WorkDir:        filepath.Join(t.TempDir(), "work"),
			XDGDataHome:    xdgDir,
			Model:          "9",
			Effort:         "low",
			PermissionMode: "ask_always",
			Prompt:         "write-outside",
			Timeout:        5 * time.Second,
			MaxOutputBytes: 4096,
		}
		_, errWrite := runOneShot(context.Background(), req)
		var abiErr *pluginabi.Error
		if !errors.As(errWrite, &abiErr) || abiErr == nil || abiErr.HTTPStatus != http.StatusForbidden {
			t.Fatalf("一次性权限拒绝样本应映射 403：%v", errWrite)
		}
		target := filepath.Join(xdgDir, "outside-write.txt")
		if _, errStat := os.Stat(target); !os.IsNotExist(errStat) {
			t.Fatalf("一次性样本工作目录外写入被拒后不应落盘：statErr=%v", errStat)
		}
		argsData, errRead := os.ReadFile(filepath.Join(xdgDir, "oneshot_args"))
		if errRead != nil {
			t.Fatalf("一次性样本应记录启动参数：%v", errRead)
		}
		if !strings.Contains(string(argsData), "ask_always") {
			t.Fatalf("一次性权限样本应以 ask_always 运行：%s", argsData)
		}
		req.Prompt = "read-outside"
		readResult, errReadRun := runOneShot(context.Background(), req)
		if errReadRun != nil {
			t.Fatalf("一次性工作目录外读取样本应结束：%v", errReadRun)
		}
		if !strings.Contains(readResult.Text, "outside-readable") {
			t.Fatalf("按实测口径一次性样本未拦截工作目录外读取：%+v", readResult)
		}
		t.Log("边界记录：一次性样本按 TASK-04 口径验证工作目录外写入被拒并不落盘、工作目录外读取被放行，不宣称命令行程序拦截工作目录外读取。")
	})
}
