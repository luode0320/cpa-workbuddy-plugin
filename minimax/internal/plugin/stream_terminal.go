package plugin

import (
	"bytes"
	"encoding/json"
	"sync"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
)

// terminalTap 旁路观测上游原始字节里的协议终结事件，用来区分「上游已完整收尾」
// 与「上游中途断流」，不依赖转换库自己的终结态判断。
//
// 判定以实际上游协议为准，客户端输出协议只在上游协议未知时兜底：
//  1. Messages：data 里 type 为 message_stop 的事件。
//  2. Chat Completions：[DONE] 或带非空 finish_reason 的 chunk。
//  3. Responses：response.completed / response.incomplete。
//  4. 上游协议未知时按输出协议对应的终结事件兜底；仍无法判定则 reached
//     恒为 false，沿用转换库原有结论。
type terminalTap struct {
	route        catalog.Route
	outputFormat string

	mu     sync.Mutex
	buf    []byte
	closed bool
}

// newTerminalTap 按上游协议与客户端输出协议创建终结观测器。已知上游协议是唯一
// 权威判据，输出协议仅在上游协议未知时兜底，不得推翻上游事实。
//
// [参数] route：实际请求的上游协议。
// [参数] outputFormat：客户端要求的输出协议，用于兜底判定。
// [返回] 观测器实例；两种协议都无法判定时不判定终结。
// 最近修改时间：2026-12-12；改动原因：补齐输出协议兜底与上游协议权威判定。
func newTerminalTap(route catalog.Route, outputFormat string) *terminalTap {
	return &terminalTap{route: route, outputFormat: outputFormat}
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

// flush 扫描缓冲区里最后一个没有换行结尾的尾行。上游发出终结事件后可能直接
// 关流，尾行不带换行，收流时必须补一次判定。
// 最近修改时间：2026-12-12；改动原因：修复无换行终结行滞留缓冲区导致漏判。
func (t *terminalTap) flush() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || len(t.buf) == 0 {
		return
	}
	line := string(bytes.TrimSuffix(t.buf, []byte("\r")))
	t.buf = nil
	if t.matchLine(line) {
		t.closed = true
	}
}

// matchLine 判定一行上游 SSE 是否携带终结事件：已知上游协议为唯一判据，
// 仅当上游协议未知时按客户端输出协议兜底。
//
// [参数] line：已去掉行尾换行的一行原始上游数据。
// [返回] true 表示该行携带终结事件。
// 最近修改时间：2026-12-12；改动原因：补齐输出协议兜底判定。
func (t *terminalTap) matchLine(line string) bool {
	const dataPrefix = "data:"
	if len(line) < len(dataPrefix) || line[:len(dataPrefix)] != dataPrefix {
		return false
	}
	payload := bytes.TrimSpace([]byte(line[len(dataPrefix):]))
	if len(payload) == 0 {
		return false
	}
	// 1. 已知上游协议是唯一判据，输出协议不得压过上游事实。
	switch t.route {
	case catalog.RouteMessages, catalog.RouteChatCompletions, catalog.RouteResponses:
		return terminalByProtocol(payload, t.route)
	}
	// 2. 上游协议未知时才用客户端输出协议兜底。
	fallback := outputFallbackRoute(t.outputFormat)
	if fallback != "" {
		return terminalByProtocol(payload, fallback)
	}
	return false
}

// terminalByProtocol 按一种协议的规则判定一段 data 载荷是否为终结事件。
//
// [参数] payload：已去掉 data: 前缀与首尾空白的 SSE 载荷。
// [参数] route：用于匹配的协议。
// [返回] true 表示该载荷是该协议的终结事件。
// 最近修改时间：2026-12-13 23:05:00；改动原因：改为按 JSON 解析判定 type，容忍合法 JSON 的空白差异。
func terminalByProtocol(payload []byte, route catalog.Route) bool {
	switch route {
	case catalog.RouteMessages:
		return payloadHasType(payload, "message_stop")
	case catalog.RouteResponses:
		return payloadHasType(payload, "response.completed") ||
			payloadHasType(payload, "response.incomplete")
	case catalog.RouteChatCompletions:
		if string(payload) == "[DONE]" {
			return true
		}
		return nonemptyFinishReason(payload)
	}
	return false
}

// payloadHasType 判定一段 SSE 载荷的 type 字段取值。
//
// 上游 JSON 的空白与键序并不固定："type":"message_stop" 与
// "type": "message_stop" 都是合法 JSON，按字节匹配会把后者漏判成「没有终结
// 事件」，进而把一次完整收尾的流误判成断流。这里按 JSON 解码取 type 字段，
// 与转换库判定终结事件的口径一致。
//
// [参数] payload：SSE 载荷。
// [参数] want：期望的 type 取值。
// [返回] true 表示该载荷是 type 为 want 的 JSON 对象。
// 最近修改时间：2026-12-13 23:05:00；改动原因：新增，修复合法 JSON 空白导致终结事件漏判。
func payloadHasType(payload []byte, want string) bool {
	var probe struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &probe) != nil {
		return false
	}
	return probe.Type == want
}

// nonemptyFinishReason 判定 Chat Completions 载荷是否带非空 finish_reason；
// 空串表示上游尚未给出终结状态，不能当终结事件。
//
// 上游 JSON 的空白并不固定："finish_reason":"stop" 与 "finish_reason": "stop"
// 都是合法 JSON，按字节匹配会把后者漏判成「没有终结事件」，进而把一次完整
// 收尾的流误判成断流。这里按 JSON 解码取 finish_reason 字段。
//
// Chat Completions 的 finish_reason 挂在 choices 数组的每一项上，不在顶层；
// 只看顶层字段会把带 choices 的正常 chunk 误判成「没有终结事件」。
//
// [参数] payload：SSE data 载荷。
// [返回] true 表示 finish_reason 有非空取值。
// 最近修改时间：2026-12-13 23:05:00；改动原因：改为按 JSON 解析判定，容忍合法 JSON 空白差异。
func nonemptyFinishReason(payload []byte) bool {
	var probe struct {
		FinishReason *string `json:"finish_reason"`
		Choices      []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(payload, &probe) != nil {
		return false
	}
	if probe.FinishReason != nil && *probe.FinishReason != "" {
		return true
	}
	for _, choice := range probe.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			return true
		}
	}
	return false
}

// outputFallbackRoute 返回客户端输出协议对应的原生上游协议，用作终结事件
// 兜底判据；未知输出协议返回空串表示不兜底。
//
// [参数] format：客户端要求的输出协议。
// [返回] 该输出协议对应的上游协议，未知时为空串。
// 最近修改时间：2026-12-12；改动原因：复用路由首选项映射，避免重复定义。
func outputFallbackRoute(format string) catalog.Route {
	prefs := routePreference[format]
	if len(prefs) == 0 {
		return ""
	}
	return prefs[0]
}

// reached 报告上游是否已经发出其协议的终结事件。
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
