//go:build !cgo

package main

// 非 cgo 构建兜底。
//
// CI 的 test 矩阵直接跑 `go test ./...`，没有 C 工具链，因此 main.go 里带
// `import "C"` 的 c-shared 桥（宿主 RPC 函数表、cliproxy_plugin_* 导出）不参与
// 编译。本文件用纯 Go 补齐这层 seam，让包仍能编译、测试也能打到真实调用点：
//
//   - hostAPI 声明为 nil 指针形状的占位类型，hostBridgeAvailableFn 的
//     `hostAPI != nil && hostAPI.call != nil` 判断在纯 Go 下依然成立（恒 false），
//     语义等同 cgo 路径在 cliproxy_plugin_init 之前的状态。
//   - hostCall 在无宿主 RPC 表时始终返回 "host API unavailable"，与 cgo 实现
//     在 cliproxy_plugin_init 之前的行为一致（调用方都按「宿主不可用 / 下游已
//     断开」处理，因此这里只返回错误，不构造响应字节）。
//
// 它不会进入发布产物：发布构建固定用 -buildmode=c-shared + CGO_ENABLED=1。

import "fmt"

// noCgoHostAPI 复刻 cgo 侧 cliproxy_host_api 的最小字段形状，只用于让
// hostAPI 的空值判断与字段访问在纯 Go 下仍然可编译。
type noCgoHostAPI struct {
	call func()
}

// noCgoHostAPIUnavailable 是 noCgoHostAPI 的空指针值。
var noCgoHostAPIUnavailable *noCgoHostAPI

// hostAPI 在纯 Go 构建下恒为 nil：纯 Go 构建没有 cliproxy_plugin_init 入口，
// 不存在真实宿主函数表。
var hostAPI *noCgoHostAPI = noCgoHostAPIUnavailable

// main 补齐纯 Go 构建下的入口：c-shared 桥里的 main() 随 main.go 一起被排除，
// 而 package main 若无 main 函数会直接报 "function main is undeclared"。
func main() {}

// hostCall 镜像 cgo 实现在 cliproxy_plugin_init 之前的失败语义。
func hostCall(method string, _ []byte) ([]byte, error) {
	return nil, fmt.Errorf("host API unavailable: %s", method)
}
