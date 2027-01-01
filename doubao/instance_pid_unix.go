//go:build !windows

// instance_pid_unix.go 提供 Unix 平台的进程存活判定，供孤儿实例标记接管使用。
package main

import (
	"errors"
	"os/exec"
	"syscall"
)

// processAlive 报告 pid 对应的进程是否仍然存在。
//
// 用途：实例标记文件里的 pid 可能属于一个早已退出的短命进程（例如在容器内
// 执行过一次 ./CLIProxyAPI --version，它会加载全部插件、写标记、然后退出）。
// 这种「孤儿标记」不代表存在更新实例，长驻实例必须能识别并接管，否则常驻
// 循环会被永久压死。
// [参数] pid：目标进程号。
// [返回] true 表示进程仍在运行，或存在但无权探测（EPERM）。
// 最近修改时间：2026-12-13 19:30:00；改动原因：新增，支撑孤儿实例标记接管。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	// EPERM 说明进程确实存在、只是不属于当前用户，按存活处理。
	return errors.Is(err, syscall.EPERM)
}

// setCommandProcessGroup 让命令行进程以独立进程组启动。
// [参数] cmd：待启动的命令。
// [返回] 无。
// 最近修改时间：2027-01-01 18:40:00；改动原因：新增，便于按进程组终止命令行进程树。
func setCommandProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killProcessGroup 强制终止指定进程组。
// [参数] pid：进程组首进程号。
// [返回] 错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增进程组温和终止信号与存活探测辅助。
func killProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// signalProcessGroupTerm 向指定进程组发送温和终止信号 SIGTERM。
// [参数] pid：进程组首进程号。
// [返回] 错误。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增先温和终止进程组的平台辅助。
func signalProcessGroupTerm(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// processGroupAlive 判断指定进程组内是否仍有进程。
// [参数] pid：进程组首进程号。
// [返回] true 表示进程组仍存在。
// 最近修改时间：2027-01-01 22:00:00；改动原因：新增进程组存活探测，用于宽限期后决定是否强制终止。
func processGroupAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
