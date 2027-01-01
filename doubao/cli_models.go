package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件解析官方模型目录、生成稳定别名并按账号缓存。

// cliModelEntry 是官方 model list --json 返回的单条模型。
type cliModelEntry struct {
	// ID 是当期模型编号。
	ID string `json:"id"`
	// Name 是稳定展示名，用于生成对外别名。
	Name string `json:"name"`
	// IsDefault 标记默认模型。
	IsDefault bool `json:"is_default"`
	// Efforts 是可用推理强度列表。
	Efforts []string `json:"efforts"`
	// DefaultEffort 是默认推理强度。
	DefaultEffort string `json:"default_effort"`
}

// cliModelCacheEntry 是单个账号的模型目录缓存。
type cliModelCacheEntry struct {
	// models 是上次成功获取的模型列表。
	models []cliModelEntry
	// expiresAt 是缓存到期时间。
	expiresAt time.Time
}

var (
	// cliModelCacheMu 保护模型目录缓存。
	cliModelCacheMu sync.Mutex
	// cliModelCache 按账号数据目录缓存模型目录。
	cliModelCache = make(map[string]*cliModelCacheEntry)
	// cliLastModelCatalog 保存最近一次成功目录，供无账号静态目录兜底。
	cliLastModelCatalog []cliModelEntry
)

// decodeModelList 解析官方 model list --json 输出。
// [参数] raw: 命令行标准输出。
// [返回] 模型列表与错误。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，解析模型目录并识别错误形态。
func decodeModelList(raw []byte) ([]cliModelEntry, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("模型目录输出为空")
	}
	var outer struct {
		Type    string           `json:"type"`
		IsError bool             `json:"is_error"`
		Errors  []string         `json:"errors"`
		Error   *streamJSONError `json:"error"`
		Result  json.RawMessage  `json:"result"`
		Models  []cliModelEntry  `json:"models"`
	}
	if errUnmarshal := json.Unmarshal(raw, &outer); errUnmarshal != nil {
		return nil, fmt.Errorf("解析模型目录失败：%w", errUnmarshal)
	}
	if outer.IsError || outer.Error != nil {
		message := strings.Join(outer.Errors, "；")
		code := "model_list_error"
		if outer.Error != nil {
			if outer.Error.Code != "" {
				code = outer.Error.Code
			}
			if message == "" {
				message = outer.Error.Message
			}
		}
		if message == "" {
			message = "命令行返回错误"
		}
		return nil, fmt.Errorf("%s: %s", code, message)
	}

	models := make([]cliModelEntry, 0, len(outer.Models))
	if len(outer.Result) > 0 {
		var container struct {
			Type   string          `json:"type"`
			Models []cliModelEntry `json:"models"`
		}
		if errUnmarshal := json.Unmarshal(outer.Result, &container); errUnmarshal != nil {
			return nil, fmt.Errorf("解析模型目录 result 失败：%w", errUnmarshal)
		}
		models = append(models, container.Models...)
	}
	if len(models) == 0 {
		models = append(models, outer.Models...)
	}
	out := make([]cliModelEntry, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, entry := range models {
		entry.ID = strings.TrimSpace(entry.ID)
		entry.Name = strings.TrimSpace(entry.Name)
		if entry.ID == "" {
			continue
		}
		if entry.Name == "" {
			entry.Name = entry.ID
		}
		if _, dup := seen[strings.ToLower(entry.ID)]; dup {
			continue
		}
		seen[strings.ToLower(entry.ID)] = struct{}{}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("模型目录为空")
	}
	return out, nil
}

// modelAliasForEntry 根据稳定展示名生成对外别名。
// [参数] entry: 模型条目。
// [返回] 别名标识（不含 doubao/ 前缀）。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，别名与带日期后缀的模型编号解耦。
func modelAliasForEntry(entry cliModelEntry) string {
	base := strings.TrimSpace(entry.Name)
	if base == "" {
		base = strings.TrimSpace(entry.ID)
	}
	base = strings.ToLower(base)
	replacer := strings.NewReplacer(
		" ", "-", "\t", "-", "_", "-", "/", "-", "\\", "-", ":", "-",
		"(", "-", ")", "-", "（", "-", "）", "-",
	)
	alias := replacer.Replace(base)
	for strings.Contains(alias, "--") {
		alias = strings.ReplaceAll(alias, "--", "-")
	}
	alias = strings.Trim(alias, "-")
	if alias == "" {
		alias = "model"
	}
	return alias
}

// resolveModelAlias 把客户端模型别名解析为当期模型编号。
// [参数] requested: 客户端模型名；catalog: 当期模型目录。
// [返回] 模型编号与是否命中。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，支持别名、展示名与编号三种匹配。
func resolveModelAlias(requested string, catalog []cliModelEntry) (string, bool) {
	name := normalizeModelName(requested)
	if name == "" {
		return "", false
	}
	for _, entry := range catalog {
		if strings.EqualFold(name, modelAliasForEntry(entry)) ||
			strings.EqualFold(name, strings.TrimSpace(entry.ID)) ||
			strings.EqualFold(name, strings.TrimSpace(entry.Name)) {
			return entry.ID, true
		}
	}
	return "", false
}

// cliCatalogueModels 把最近一次成功模型目录转换为宿主模型结构。
// [参数] 无。
// [返回] 宿主模型列表；尚无成功目录时返回 nil。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，供模型静态与按账号入口读取。
func cliCatalogueModels() []pluginapi.ModelInfo {
	cliModelCacheMu.Lock()
	catalog := append([]cliModelEntry(nil), cliLastModelCatalog...)
	cliModelCacheMu.Unlock()
	if len(catalog) == 0 {
		return nil
	}
	return modelInfosFromCatalog(catalog)
}

// modelInfosFromCatalog 把模型目录转换为宿主模型条目。
// [参数] catalog: 模型目录。
// [返回] 宿主模型列表。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，对外模型名使用 doubao/ 前缀。
func modelInfosFromCatalog(catalog []cliModelEntry) []pluginapi.ModelInfo {
	out := make([]pluginapi.ModelInfo, 0, len(catalog))
	seen := make(map[string]struct{}, len(catalog))
	for _, entry := range catalog {
		alias := modelAliasForEntry(entry)
		id := modelIDPrefix + alias
		if _, dup := seen[strings.ToLower(id)]; dup {
			continue
		}
		seen[strings.ToLower(id)] = struct{}{}
		description := "通过官方命令行程序调用"
		if entry.IsDefault {
			description = "官方命令行默认模型"
		}
		info := pluginapi.ModelInfo{
			ID:          id,
			Object:      "model",
			Created:     referenceCreated,
			OwnedBy:     providerName,
			Type:        "chat",
			DisplayName: entry.Name,
			Name:        alias,
			Description: description,
		}
		if len(entry.Efforts) > 0 {
			info.Thinking = &pluginapi.ThinkingSupport{Levels: append([]string(nil), entry.Efforts...)}
		}
		out = append(out, info)
	}
	return out
}

// refreshModelCatalog 按账号数据目录缓存并刷新官方模型目录。
// [参数] ctx: 上下文；binaryPath: 命令行程序路径；profileDir: 账号数据根目录。
// [返回] 模型列表与错误；刷新失败且存在上次成功目录时返回兜底列表与错误。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，带 TTL 缓存与上次成功兜底。
func refreshModelCatalog(ctx context.Context, binaryPath, profileDir string) ([]cliModelEntry, error) {
	key := strings.TrimSpace(profileDir)
	if key == "" {
		key = strings.TrimSpace(binaryPath)
	}
	ttl := time.Duration(currentConfig().ModelCacheSecs) * time.Second
	if ttl <= 0 {
		ttl = 300 * time.Second
	}
	now := time.Now()
	cliModelCacheMu.Lock()
	entry := cliModelCache[key]
	if entry != nil && now.Before(entry.expiresAt) {
		cached := append([]cliModelEntry(nil), entry.models...)
		cliModelCacheMu.Unlock()
		return cached, nil
	}
	var fallback []cliModelEntry
	if entry != nil {
		fallback = append([]cliModelEntry(nil), entry.models...)
	}
	cliModelCacheMu.Unlock()

	models, errFetch := fetchModelCatalog(ctx, binaryPath, profileDir)
	if errFetch != nil {
		if len(fallback) > 0 {
			return fallback, fmt.Errorf("刷新模型目录失败，已使用上次成功目录：%w", errFetch)
		}
		return nil, errFetch
	}
	cliModelCacheMu.Lock()
	cliModelCache[key] = &cliModelCacheEntry{models: append([]cliModelEntry(nil), models...), expiresAt: now.Add(ttl)}
	cliLastModelCatalog = append([]cliModelEntry(nil), models...)
	cliModelCacheMu.Unlock()
	return models, nil
}

// forceRefreshModelCatalog 忽略 TTL 强制刷新模型目录并保留失败时的上次成功目录。
// [参数] ctx: 上下文；binaryPath: 命令行程序路径；profileDir: 账号数据根目录。
// [返回] 模型列表与错误；刷新失败且存在上次成功目录时返回兜底列表与错误。
// 最近修改时间：2027-01-02 00:15:00；改动原因：新增，供面板刷新模型目录绕过缓存 TTL。
func forceRefreshModelCatalog(ctx context.Context, binaryPath, profileDir string) ([]cliModelEntry, error) {
	key := strings.TrimSpace(profileDir)
	if key == "" {
		key = strings.TrimSpace(binaryPath)
	}
	cliModelCacheMu.Lock()
	if entry := cliModelCache[key]; entry != nil {
		entry.expiresAt = time.Time{}
	}
	cliModelCacheMu.Unlock()
	return refreshModelCatalog(ctx, binaryPath, profileDir)
}

// fetchModelCatalog 执行 model list --json 并解析结果。
// [参数] ctx: 上下文；binaryPath: 命令行程序路径；profileDir: 账号数据根目录。
// [返回] 模型列表与错误。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，隔离单次命令执行与解析。
func fetchModelCatalog(ctx context.Context, binaryPath, profileDir string) ([]cliModelEntry, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return nil, errEmptyCLIBinaryPath
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, binaryPath, "model", "list", "--json")
	cmd.Env = applyProfileEnv(os.Environ(), profileDir)
	var stdout cappedBuffer
	stdout.max = defaultMaxOutputBytes
	var stderr cappedBuffer
	stderr.max = 16 * 1024
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if errRun := cmd.Run(); errRun != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("获取模型目录失败（%s）：%w；%s", binaryPath, errRun, detail)
		}
		return nil, fmt.Errorf("获取模型目录失败（%s）：%w", binaryPath, errRun)
	}
	return decodeModelList([]byte(stdout.String()))
}

// resetCLIModelCache 清空模型目录缓存（仅测试使用）。
// [参数] 无。
// [返回] 无。
// 最近修改时间：2027-01-01 18:45:00；改动原因：新增，避免测试间缓存串扰。
func resetCLIModelCache() {
	cliModelCacheMu.Lock()
	defer cliModelCacheMu.Unlock()
	cliModelCache = make(map[string]*cliModelCacheEntry)
	cliLastModelCatalog = nil
}
