//go:build windows

// instance_pid_windows.go 提供 Windows 平台的进程存活判定。
package main

import (
	"os"
	"os/exec"
	"strconv"
)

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

// setCommandProcessGroup 在 Windows 下保持默认启动方式。
// [参数] cmd：待启动的命令。
// [返回] 无。
// 最近修改时间：2027-01-01 18:40:00；改动原因：新增，保持 Windows 构建兼容。
func setCommandProcessGroup(cmd *exec.Cmd) {
	_ = cmd
}

// killProcessGroup 在 Windows 下终止指定进程树。
// [参数] pid：目标进程号。
// [返回] 错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增进程组温和终止信号与存活探测辅助。
func killProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run(); err != nil {
		proc, findErr := os.FindProcess(pid)
		if findErr != nil {
			return findErr
		}
		return proc.Kill()
	}
	return nil
}

// signalProcessGroupTerm 在 Windows 下尝试温和终止指定进程树。
// [参数] pid：目标进程号。
// [返回] 错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增先温和终止进程树的平台辅助。
func signalProcessGroupTerm(pid int) error {
	if pid <= 0 {
		return nil
	}
	return exec.Command("taskkill", "/T", "/PID", strconv.Itoa(pid)).Run()
}

// processGroupAlive 在 Windows 下判断目标进程是否仍存活。
// [参数] pid：目标进程号。
// [返回] true 表示进程仍存在。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增存活探测，用于宽限期后决定是否强制终止。
func processGroupAlive(pid int) bool {
	return processAlive(pid)
}
