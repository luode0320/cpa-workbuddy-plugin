//go:build windows

// instance_pid_windows.go 提供 Windows 平台的进程存活判定。
package main

import "os"

// processAlive 报告 pid 对应的进程是否仍然存在。
//
// Windows 不是插件的生产宿主平台（生产为 linux/amd64），这里用 os.FindProcess
// 完成探测：Windows 实现会真正 OpenProcess，pid 不存在时返回 error，因此本地
// 开发机上也能覆盖孤儿标记接管逻辑。
// [参数] pid：目标进程号。
// [返回] true 表示进程仍然存在。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增，支撑孤儿实例标记接管。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Release 只释放进程句柄，句柄无效说明进程已退出。
	if errRelease := proc.Release(); errRelease != nil {
		return false
	}
	return true
}
