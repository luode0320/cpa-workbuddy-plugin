package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// 本文件实现官方命令行程序的定位与版本探测。

// cliVersionCache 缓存按二进制路径探测到的版本输出。
var cliVersionCache sync.Map

// errEmptyCLIBinaryPath 是命令行程序路径缺失的统一错误。
var errEmptyCLIBinaryPath = errors.New("命令行程序路径为空")

// errPrepareCLIWorkdir 是工作目录准备失败的统一文案。
const errPrepareCLIWorkdir = "准备工作目录失败：%w"

// locateCLIBinary 按配置路径、常见数据目录、系统 PATH 的顺序定位命令行程序。
// [参数] cfg: 当前插件配置。
// [返回] 可执行文件路径；找不到时返回包含已检查路径的错误。
// 最近修改时间：2027-01-01 18:36:00；改动原因：新增，支撑命令行执行器定位官方二进制。
func locateCLIBinary(cfg Config) (string, error) {
	exeName := "doubao"
	if runtime.GOOS == "windows" {
		exeName = "doubao.exe"
	}

	checked := make([]string, 0, 4)
	if configured := strings.TrimSpace(cfg.CLIPath); configured != "" {
		checked = append(checked, configured)
		if isCLIExecutable(configured) {
			return configured, nil
		}
		return "", fmt.Errorf("配置的 cli_path 不可执行：%s", configured)
	}

	for _, candidate := range commonCLIBinaryCandidates(exeName) {
		checked = append(checked, candidate)
		if isCLIExecutable(candidate) {
			return candidate, nil
		}
	}
	if path, errLook := exec.LookPath(exeName); errLook == nil && path != "" && isCLIExecutable(path) {
		return path, nil
	}
	checked = append(checked, "PATH 中的 "+exeName)
	return "", fmt.Errorf("未找到官方命令行程序，已检查路径：%s；请配置 cli_path 或安装官方 @bytedance/doubao-cli", strings.Join(checked, "、"))
}

// commonCLIBinaryCandidates 列出常见数据目录下的命令行程序候选路径。
// [参数] exeName: 平台对应的可执行文件名。
// [返回] 去重后的候选路径列表。
// 最近修改时间：2027-01-01 18:36:00；改动原因：新增，按 Linux、macOS、Windows 数据根列出候选。
func commonCLIBinaryCandidates(exeName string) []string {
	candidates := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	add := func(base string) {
		base = strings.TrimSpace(base)
		if base == "" {
			return
		}
		path := filepath.Join(base, "doubao_cli", "app", "current", exeName)
		if seen[path] {
			return
		}
		seen[path] = true
		candidates = append(candidates, path)
	}

	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		add(xdg)
	}
	home, errHome := os.UserHomeDir()
	if errHome == nil && home != "" {
		switch runtime.GOOS {
		case "windows":
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				add(local)
			} else {
				add(filepath.Join(home, "AppData", "Local"))
			}
		case "darwin":
			add(filepath.Join(home, "Library", "Application Support"))
			add(filepath.Join(home, ".local", "share"))
		default:
			add(filepath.Join(home, ".local", "share"))
		}
	}
	return candidates
}

// isCLIExecutable 判断路径是否为可执行的普通文件。
// [参数] path: 待检查路径。
// [返回] true 表示存在且可执行。
// 最近修改时间：2027-01-01 18:36:00；改动原因：新增，定位候选前校验文件可执行性。
func isCLIExecutable(path string) bool {
	info, errStat := os.Stat(path)
	if errStat != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

// probeCLIVersion 执行命令行程序版本探测并缓存结果。
// [参数] ctx: 上下文；binaryPath: 命令行程序路径。
// [返回] 版本输出文本与错误。
// 最近修改时间：2027-01-01 18:36:00；改动原因：新增，统一版本探测入口。
func probeCLIVersion(ctx context.Context, binaryPath string) (string, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return "", errEmptyCLIBinaryPath
	}
	if cached, ok := cliVersionCache.Load(binaryPath); ok {
		return cached.(string), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, binaryPath, "--version")
	out, errRun := cmd.Output()
	if errRun != nil {
		detail := ""
		if exitErr, ok := errRun.(*exec.ExitError); ok {
			detail = strings.TrimSpace(string(exitErr.Stderr))
		}
		if detail != "" {
			return "", fmt.Errorf("探测命令行程序版本失败（%s）：%w；%s", binaryPath, errRun, detail)
		}
		return "", fmt.Errorf("探测命令行程序版本失败（%s）：%w", binaryPath, errRun)
	}
	versionText := strings.TrimSpace(string(out))
	if versionText == "" {
		return "", fmt.Errorf("命令行程序版本输出为空（%s）", binaryPath)
	}
	cliVersionCache.Store(binaryPath, versionText)
	return versionText, nil
}
