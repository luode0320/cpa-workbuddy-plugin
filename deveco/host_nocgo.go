//go:build !cgo

package main

import (
	"fmt"
)

// 非 cgo 兜底：CI 的 test 矩阵在没有 C 工具链的环境里跑 go test ./...，
// 此时 main.go 的 cgo 桥被排除，本文件补齐同一组接缝，让调用点与测试仍可编译。
// 发布产物始终是 CGO_ENABLED=1 的 -buildmode=c-shared，本文件不进入产物。

// cgoHostAPI 镜像 cgo 侧的宿主调用表；无宿主时保持零值。
type cgoHostAPI struct {
	call interface{}
}

var hostAPI *cgoHostAPI

// hostCall 在没有宿主调用表时统一报不可用，与 cgo 侧 init 之前的行为一致。
//
// [参数] method 宿主方法名；request 请求字节。
// [返回] []byte 恒为 nil；error 固定为不可用。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增非 cgo 构建接缝。
func hostCall(method string, _ []byte) ([]byte, error) {
	return nil, fmt.Errorf("%s: host API unavailable", method)
}

// main 让本包在 CGO_ENABLED=0 下仍然是一个完整可构建的 main 包。
func main() {}
