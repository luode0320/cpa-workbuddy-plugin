package main

import (
	"io"
)

// readLimited 读取响应正文，最多 1 MiB。
//
// [参数] r 响应体。
// [返回] []byte 正文；error 读取错误。
// 最近修改时间：2026-12-13 03:00:00；改动原因：新增上游正文读取工具。
func readLimited(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, 1<<20))
}
