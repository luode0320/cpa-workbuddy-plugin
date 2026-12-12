//go:build !windows

// instance_pid_unix.go 提供 Unix 平台的进程存活判定，供孤儿实例标记接管使用。
package plugin

import (
	"errors"
	"syscall"
)

// processAlive 报告 pid 对应的进程是否仍然存在。
// [参数] pid：目标进程号。
// [返回] true 表示进程仍在运行，或存在但无权探测（EPERM）。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}
