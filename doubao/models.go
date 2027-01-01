package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

// 本文件声明插件对外暴露的模型目录，目录来自官方命令行 `model list --json`。
// 模型别名由稳定展示名生成，调用时再解析为当期模型编号。

// modelIDPrefix 是对外模型名的前缀。
const modelIDPrefix = "doubao/"

// referenceCreated 是目录条目的固定创建时间。
//
// 用固定值而非 time.Now()：该字段参与客户端缓存判定，每次轮询都变化会让
// 客户端误以为模型目录在不停更新。
const referenceCreated = 1767225600 // 2026-01-01T00:00:00Z

// normalizeModelName 归一化客户端传入的模型名。
//
// 处理三类常见写法：大小写差异、"doubao/" 前缀、":latest" 后缀。
// [参数] requested: 原始模型名。
// [返回] 去掉前缀与后缀的裸别名（保留原大小写，比较时另行忽略大小写）。
// 最近修改时间：2026-10-17；改动原因：新增，模型名归一化入口。
func normalizeModelName(requested string) string {
	name := strings.TrimSpace(requested)
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimSuffix(name, ":latest")
	return name
}

// testableModelIDs 返回面板可选模型 id 列表。
// [参数] 无。
// [返回] 模型 id 列表；尚无成功目录时返回 nil。
// 最近修改时间：2027-01-01 20:10:00；改动原因：模型来源改为命令行模型目录。
func testableModelIDs() []string {
	models := cliCatalogueModels()
	out := make([]string, 0, len(models))
	for _, model := range models {
		out = append(out, model.ID)
	}
	return out
}

// testableModelDetails 返回面板可选模型的展示信息。
// [参数] 无。
// [返回] 每项含 id / name / description。
// 最近修改时间：2027-01-01 20:10:00；改动原因：模型来源改为命令行模型目录。
func testableModelDetails() []map[string]any {
	models := cliCatalogueModels()
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		out = append(out, map[string]any{
			"id":          model.ID,
			"name":        model.DisplayName,
			"description": model.Description,
			"default":     strings.Contains(model.Description, "默认模型"),
		})
	}
	return out
}

// filterExcludedModels 剔除宿主 oauth-excluded-models 中为本插件列出的模型。
// [参数] models: 已解析的模型列表；host: 宿主配置摘要。
// [返回] 过滤后的列表；未配置排除项时原样返回入参。
// 最近修改时间：2026-10-17；改动原因：新增，与既有插件保持一致的排除语义。
func filterExcludedModels(models []pluginapi.ModelInfo, host pluginapi.HostConfigSummary) []pluginapi.ModelInfo {
	if len(host.ExcludedModels) == 0 {
		return models
	}
	excluded := host.ExcludedModels[providerName]
	if len(excluded) == 0 {
		for channel, list := range host.ExcludedModels {
			if strings.EqualFold(strings.TrimSpace(channel), providerName) {
				excluded = list
				break
			}
		}
	}
	if len(excluded) == 0 {
		return models
	}

	excludeSet := make(map[string]struct{}, len(excluded))
	for _, m := range excluded {
		excludeSet[strings.ToLower(strings.TrimSpace(m))] = struct{}{}
	}

	// 返回新切片而非就地压缩：入参可能来自共享缓存，就地写回会把缓存
	// 永久变成「已过滤列表」。
	out := make([]pluginapi.ModelInfo, 0, len(models))
	for _, m := range models {
		if _, skip := excludeSet[strings.ToLower(m.ID)]; skip {
			continue
		}
		out = append(out, m)
	}
	return out
}

// modelStatic 响应 model.register / model.static。
// [参数] request: 宿主请求体。
// [返回] 信封 JSON 与错误。
// 最近修改时间：2027-01-01 20:10:00；改动原因：静态模型目录只读取命令行成功目录。
func modelStatic(request []byte) ([]byte, error) {
	var req pluginapi.StaticModelRequest
	if len(request) > 0 {
		_ = json.Unmarshal(request, &req)
	}
	models := cliCatalogueModels()
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   filterExcludedModels(models, req.Host),
	})
}

// modelForAuth 响应 model.for_auth。
// [参数] request: 宿主请求体。
// [返回] 信封 JSON 与错误。
// 最近修改时间：2027-01-01 20:10:00；改动原因：按账号刷新命令行模型目录后再返回模型列表。
func modelForAuth(request []byte) ([]byte, error) {
	var req pluginapi.AuthModelRequest
	if len(request) > 0 {
		_ = json.Unmarshal(request, &req)
	}
	models := cliCatalogueModels()
	if len(models) == 0 {
		if sa, errAuth := authForModelRequest(&req); errAuth == nil {
			if binaryPath, errBin := locateCLIBinary(currentConfig()); errBin == nil {
				if profileDir, errProfile := profileDirForAccount(sa); errProfile == nil {
					if catalog, errRefresh := refreshModelCatalog(context.Background(), binaryPath, profileDir); errRefresh == nil && len(catalog) > 0 {
						models = modelInfosFromCatalog(catalog)
					}
				}
			}
		}
	}
	return okEnvelope(pluginapi.ModelResponse{
		Provider: providerName,
		Models:   filterExcludedModels(models, req.Host),
	})
}

// authForModelRequest 从宿主请求中解析出要查询模型的账号。
// [参数] req: 宿主按账号请求。
// [返回] 账号与错误。
// 最近修改时间：2026-10-17；改动原因：新增，模型发现的账号解析。
func authForModelRequest(req *pluginapi.AuthModelRequest) (*StoredAuth, error) {
	if req == nil {
		return nil, fmt.Errorf("请求为空")
	}
	if len(req.StorageJSON) > 0 {
		var sa StoredAuth
		if errUnmarshal := json.Unmarshal(req.StorageJSON, &sa); errUnmarshal == nil && storedAuthUsable(&sa) {
			if sa.AuthID == "" {
				sa.AuthID = strings.TrimSuffix(req.AuthID, ".json")
			}
			return &sa, nil
		}
	}
	authID := strings.TrimSuffix(strings.TrimSpace(req.AuthID), ".json")
	if authID == "" {
		return nil, fmt.Errorf("缺少账号标识")
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return nil, errList
	}
	for _, account := range accounts {
		if account.AuthID == authID {
			return account, nil
		}
	}
	return nil, fmt.Errorf("账号不存在：%s", authID)
}

// handleModelsQuery 返回面板可选的命令行模型列表。
// [参数] req: 宿主管理请求。
// [返回] 含 models 数组的结果对象。
// 最近修改时间：2027-01-01 20:10:00；改动原因：接管原旧探测模块中的模型查询路由。
func handleModelsQuery(req pluginapi.ManagementRequest) map[string]any {
	return map[string]any{
		"models": testableModelDetails(),
	}
}

// handleTestActive 对单个账号发起一次真实文本请求；命令行路径沿用命令行执行器。
// [参数] req: 宿主管理请求（body 含 auth_index 与可选 model）。
// [返回] 含 ok 与说明的结果对象。
// 最近修改时间：2027-01-01 20:20:00；改动原因：接管旧探测模块管理路由，未知模型直接报明确错误。
func handleTestActive(req pluginapi.ManagementRequest) map[string]any {
	authID := strings.TrimSpace(extractAuthID(req.Body))
	if authID == "" {
		return map[string]any{"ok": false, "error": errMsgAuthIDRequired}
	}
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return map[string]any{"ok": false, "error": errList.Error()}
	}
	sa := findAccountByID(accounts, strings.TrimSuffix(authID, ".json"))
	if sa == nil {
		sa = findAccountByID(accounts, authID)
	}
	if sa == nil {
		return map[string]any{"ok": false, "error": errMsgAccountNotFound}
	}
	model := strings.TrimSpace(gjson.GetBytes(req.Body, "model").String())
	storage, _ := json.Marshal(sa)
	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{"role": "user", "content": "你好，请回复确认。"},
		},
	}
	body, _ := json.Marshal(payload)
	execReq := pluginapi.ExecutorRequest{
		AuthID:          sa.AuthID,
		StorageJSON:     storage,
		Model:           model,
		Format:          "openai",
		SourceFormat:    "openai",
		Payload:         body,
		OriginalRequest: body,
	}
	raw, errExec := json.Marshal(execReq)
	if errExec != nil {
		return map[string]any{"ok": false, "error": errExec.Error()}
	}
	out, errExec := executorExecute(raw)
	if errExec != nil {
		return map[string]any{"ok": false, "error": errExec.Error()}
	}
	return map[string]any{"ok": true, "result": json.RawMessage(out)}
}
