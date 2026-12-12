//go:build windows

// instance_pid_windows.go 提供 Windows 平台的进程存活判定。
package plugin

import (
	"log"
	"os"
)

// processAlive 报告 pid 对应的进程是否仍然存在。
// [参数] pid：目标进程号。
// [返回] true 表示进程仍然存在。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Release 仅释放句柄，失败不改变 FindProcess 已确认的存活结论。
	if releaseErr := proc.Release(); releaseErr != nil {
		log.Printf("[minimax] release process handle for pid %d failed: %v", pid, releaseErr)
	}
	return true
}
