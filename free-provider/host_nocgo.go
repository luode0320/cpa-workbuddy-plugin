//go:build !cgo

package main

// 非 cgo 构建兜底。
//
// CI 的 test 矩阵直接跑 `go test ./...`，没有 C 工具链，因此 main.go 里带
// `import "C"` 的 c-shared 桥（host RPC 表、cliproxy_plugin_* 导出）不参与编译。
// 本文件用纯 Go 补齐这些 seam，让包仍能编译、测试也能打到真实调用点：
// host RPC 返回与 cgo 路径在 cliproxy_plugin_init 之前一致的「host API 不可用」错误，
// 信封辅助函数保持与 cgo 路径完全相同的输出格式。
// 它不会进入发布产物：发布构建固定用 -buildmode=c-shared + CGO_ENABLED=1。

import (
	"encoding/json"
	"fmt"
)

// goHostCall 在无宿主 RPC 表时始终失败，镜像 cgo 实现在 cliproxy_plugin_init 之前的行为。
// 调用方（auth.go 的 bootstrapAuthOnce、executor.go 的 stream emit）都把该错误当作
// 「宿主不可用 / 下游已断开」处理，因此这里只返回错误，不构造响应字节。
func goHostCall(method string, _ []byte) ([]byte, error) {
	return nil, &ocError{Code: "host_call_failed", Message: fmt.Sprintf("host API unavailable: %s", method)}
}

// goHostCallJson 与 cgo 路径同构：先序列化请求，再复用 goHostCall 的失败语义。
func goHostCallJson(method string, request any) (json.RawMessage, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return goHostCall(method, payload)
}

// 以下信封辅助类型与函数从 main.go 复制（CGO_ENABLED=1 时它们在 cgo 文件里）。

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

// marshalErrorEnvelope 与 cgo 路径保持一致：HTTP 状态为 0 时省略 http_status 字段。
func marshalErrorEnvelope(code, message string, httpStatus ...int) []byte {
	status := 0
	if len(httpStatus) > 0 {
		status = httpStatus[0]
	}
	raw, _ := json.Marshal(envelope{
		OK:    false,
		Error: &envelopeError{Code: code, Message: message, HTTPStatus: status},
	})
	return raw
}

// marshalOKEnvelope 与 cgo 路径一致：结果再包一层，得到 {"ok":true,"result":<result>}。
func marshalOKEnvelope(result any) []byte {
	raw, err := json.Marshal(result)
	if err != nil {
		return marshalErrorEnvelope(pluginErrorCode, err.Error())
	}
	out, err := json.Marshal(envelope{OK: true, Result: json.RawMessage(raw)})
	if err != nil {
		return marshalErrorEnvelope(pluginErrorCode, err.Error())
	}
	return out
}

func main() {}
