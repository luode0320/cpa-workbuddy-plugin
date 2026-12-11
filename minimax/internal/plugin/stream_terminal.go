package plugin

import (
	"bytes"
	"sync"
)

// terminalTap 记录上游是否真的发出过客户端协议要求的「终结事件」。流式收尾时
// 转换库会按自己的假设判断终结态是否完整；这个旁路观测不依赖它的判定，直接看
// 上游原始字节，用来区分「上游已完整收尾」与「上游中途断流」。
//
// 支持的协议：
//  1. messages：收到 data 里 type 为 message_stop 的事件即视为终结。
//  2. openai：收到 [DONE] 或带非空 finish_reason 的 chunk 即视为终结。
//  3. openai-response：收到 response.completed / response.incomplete 即视为终结。
//  4. 其他协议不做判定，reached 恒为 false，沿用转换库原有结论。
type terminalTap struct {
	format string

	mu     sync.Mutex
	buf    []byte
	closed bool
}

// newTerminalTap 按客户端输出协议创建终结观测器。
//
// [参数] format：请求的输出协议（openai / claude / openai-response / gemini）。
// [返回] 观测器实例；未知协议返回的实例不会判定终结。
// 最近修改时间：2026-12-12；改动原因：区分上游完整收尾与真实断流。
func newTerminalTap(format string) *terminalTap {
	return &terminalTap{format: format}
}

// observe 把一段上游原始字节喂给观测器，按完整行扫描终结事件；未闭合的尾行
// 留在缓冲里等下一个分片。
//
// [参数] chunk：本次从上游读到的原始字节。
// 最近修改时间：2026-12-12；改动原因：同上。
func (t *terminalTap) observe(chunk []byte) {
	if t == nil || len(chunk) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.buf = append(t.buf, chunk...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			break
		}
		line := string(bytes.TrimSuffix(t.buf[:i], []byte("\r")))
		t.buf = t.buf[i+1:]
		if t.matchLine(line) {
			t.closed = true
			t.buf = nil
			return
		}
	}
}

// matchLine 判定一行上游 SSE 是否携带终结事件。
//
// [参数] line：已去掉行尾换行的一行原始上游数据。
// [返回] true 表示该行就是客户端协议要求的终结事件。
// 最近修改时间：2026-12-12；改动原因：同上。
func (t *terminalTap) matchLine(line string) bool {
	const dataPrefix = "data:"
	if len(line) < len(dataPrefix) || line[:len(dataPrefix)] != dataPrefix {
		return false
	}
	payload := bytes.TrimSpace([]byte(line[len(dataPrefix):]))
	if len(payload) == 0 {
		return false
	}
	switch t.format {
	case "claude":
		// 原生 Messages 流以 message_stop 收尾。
		return bytes.Contains(payload, []byte("\"type\":\"message_stop\""))
	case "openai-response":
		return bytes.Contains(payload, []byte("\"type\":\"response.completed\"")) ||
			bytes.Contains(payload, []byte("\"type\":\"response.incomplete\""))
	default:
		// Chat Completions：以 [DONE] 或非空 finish_reason 收尾。
		if string(payload) == "[DONE]" {
			return true
		}
		return bytes.Contains(payload, []byte("\"finish_reason\":\""))
	}
}

// reached 报告上游是否已经发出客户端协议的终结事件。
//
// [返回] true 表示本次交换在上游侧已完整收尾。
// 最近修改时间：2026-12-12；改动原因：同上。
func (t *terminalTap) reached() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}
