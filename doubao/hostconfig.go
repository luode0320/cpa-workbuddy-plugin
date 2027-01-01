package main

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// 本文件实现宿主配置文件兜底读：从宿主落盘的 config.yaml 里取本插件的 config_yaml。

const (
	// hostConfigFileName 是宿主配置文件名。
	hostConfigFileName = "config.yaml"
	// hostConfigDirName 是「配置放在子目录」布局下的子目录名。
	hostConfigDirName = "config"
)

// hostConfigPathOverride 让用例把配置文件路径指到临时目录。
var hostConfigPathOverride string

// hostPluginDocument 只取兜底需要的那一层结构。
type hostPluginDocument struct {
	Plugins struct {
		Configs map[string]struct {
			ConfigYAML string `yaml:"config_yaml"`
		} `yaml:"configs"`
	} `yaml:"plugins"`
}

// hostConfigPath 定位宿主配置文件，找不到返回空串。
// [参数] 无。
// [返回] 存在的配置文件路径；都不存在时为空串。
// 最近修改时间：2026-11-22 02:10:00；改动原因：新增，为配置兜底提供文件路径。
func hostConfigPath() string {
	if path := strings.TrimSpace(hostConfigPathOverride); path != "" {
		return path
	}

	candidates := make([]string, 0, 3)
	if wd, errWd := os.Getwd(); errWd == nil {
		candidates = append(candidates, filepath.Join(wd, hostConfigFileName))
		candidates = append(candidates, filepath.Join(wd, hostConfigDirName, hostConfigFileName))
	}
	candidates = append(candidates, filepath.Join(string(os.PathSeparator), "CLIProxyAPI", hostConfigFileName))

	for _, path := range candidates {
		if info, errStat := os.Stat(path); errStat == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

// loadHostConfigYAML 从宿主配置文件读取本插件的 config_yaml 文本。
// [参数] 无。
// [返回] config_yaml 文本与是否读取成功；文件缺失、YAML 非法或插件条目缺失时返回 false。
// 最近修改时间：2027-01-01 20:30:00；改动原因：适配命令行插件配置兜底，移除保活专用读取。
func loadHostConfigYAML() (string, bool) {
	path := hostConfigPath()
	if path == "" {
		return "", false
	}
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		return "", false
	}
	var doc hostPluginDocument
	if errUnmarshal := yaml.Unmarshal(raw, &doc); errUnmarshal != nil {
		return "", false
	}
	item, okItem := doc.Plugins.Configs[providerName]
	if !okItem {
		return "", false
	}
	return strings.TrimSpace(item.ConfigYAML), true
}
