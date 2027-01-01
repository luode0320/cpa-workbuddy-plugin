package main

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// installHostConfigDir 建一个临时目录并把兜底读的路径指向其中的 config.yaml。
// [参数] t: 测试上下文。
// [返回] 配置文件路径，供后续改写同一份文件。
// 最近修改时间：2026-11-22 02:20:00；改动原因：宿主配置文件夹具。
func installHostConfigDir(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), hostConfigFileName)
	prev := hostConfigPathOverride
	hostConfigPathOverride = path
	t.Cleanup(func() { hostConfigPathOverride = prev })
	return path
}

// writeHostConfigFile 把配置文本写到指定路径。
// [参数] t: 测试上下文；path: 目标路径；body: 完整配置文本。
// [返回] 无。
// 最近修改时间：2026-11-22 02:20:00；改动原因：支持在同一路径上改写配置。
func writeHostConfigFile(t *testing.T, path, body string) {
	t.Helper()
	if errWrite := os.WriteFile(path, []byte(body), 0o600); errWrite != nil {
		t.Fatalf("写宿主配置失败：%v", errWrite)
	}
}

// hostConfigWith 拼一份含本插件条目的宿主配置。
// [参数] pluginYAML: 缩进好的 config_yaml 内容，空串表示留空。
// [返回] 宿主配置文本。
// 最近修改时间：2026-11-22 02:20:00；改动原因：配置文本构造。
func hostConfigWith(pluginYAML string) string {
	if pluginYAML == "" {
		return "plugins:\n  configs:\n    doubao-provider:\n      config_yaml: \"\"\n      enabled: true\n"
	}
	return "plugins:\n  configs:\n    doubao-provider:\n      config_yaml: |\n" + pluginYAML + "      enabled: true\n"
}

// TestLoadHostConfigYAMLReadsPluginConfig 校验能解析配置里的命令行项。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:45:00；改动原因：宿主配置兜底改为读取命令行配置文本。
func TestLoadHostConfigYAMLReadsPluginConfig(t *testing.T) {
	path := installHostConfigDir(t)
	writeHostConfigFile(t, path, hostConfigWith("        cli_path: /opt/doubao/doubao\n        max_processes: 6\n"))

	text, ok := loadHostConfigYAML()
	if !ok {
		t.Fatal("合法配置应读取成功")
	}
	if text == "" {
		t.Fatal("config_yaml 文本不应为空")
	}
	var decoded configOverride
	if errUnmarshal := yaml.Unmarshal([]byte(text), &decoded); errUnmarshal != nil {
		t.Fatalf("配置文本解析失败：%v", errUnmarshal)
	}
	if decoded.CLIPath != "/opt/doubao/doubao" || decoded.MaxProcesses == nil || *decoded.MaxProcesses != 6 {
		t.Fatalf("配置解析结果不符：%+v", decoded)
	}
}

// TestLoadHostConfigYAMLMissingPlugin 校验本插件条目缺失时返回未读到。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:45:00；改动原因：缺条目不能误判为配置存在。
func TestLoadHostConfigYAMLMissingPlugin(t *testing.T) {
	path := installHostConfigDir(t)
	writeHostConfigFile(t, path, "plugins:\n  configs:\n    other-provider:\n      enabled: true\n")

	if _, ok := loadHostConfigYAML(); ok {
		t.Fatal("没有本插件条目时应返回未读到")
	}
}

// TestLoadHostConfigYAMLBrokenFile 校验文件不存在或 YAML 非法时返回未读到。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2027-01-01 20:45:00；改动原因：兜底读失败不得影响配置加载。
func TestLoadHostConfigYAMLBrokenFile(t *testing.T) {
	path := installHostConfigDir(t)
	if _, ok := loadHostConfigYAML(); ok {
		t.Fatal("文件不存在时应返回未读到")
	}

	writeHostConfigFile(t, path, "plugins: [broken\n")
	if _, ok := loadHostConfigYAML(); ok {
		t.Fatal("YAML 非法时应返回未读到")
	}
}
