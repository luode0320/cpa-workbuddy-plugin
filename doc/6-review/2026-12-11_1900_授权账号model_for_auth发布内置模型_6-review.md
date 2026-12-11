# 授权账号 model.for_auth 发布内置模型 6-review

- 时间：2026-12-11 19:00
- 来源对象：minimax-provider 0.2.7 修复宿主原生「支持的模型」弹窗对 OAuth 账号为空
- 结论：STYLE: PASS

## 检查范围

- `minimax/internal/plugin/plugin.go`（`MethodModelStatic` 与 `MethodModelForAuth` 分派；
  新增 `handleModelsForAuth`、`modelInfosFromRecords`；`handleModels` 保持 keyless 空语义）
- `minimax/internal/plugin/panel.go`（`handlePanelModels` 统一 `inference:true`；
  `modelIDs` keyless 回退；删除 `oauthNoInferenceNote` 常量）
- `minimax/internal/plugin/panel.html`（测试模型弹窗注释与实际行为对齐）
- `minimax/internal/plugin/panel_models_test.go`（OAuth 用例改为断言可选模型）
- `minimax/internal/plugin/model_for_auth_test.go`（新增，for_auth / static 两分支）
- `minimax/VERSION`（0.2.6 → 0.2.7）

## 跟随依据

- `model.for_auth` 与 `model.static` 分派沿用同文件既有 `switch method` 形态，未新增抽象层。
- `handleModelsForAuth` 复用 `handleModels` 的 `okEnvelope(ModelResponse{...})` 封装与 `modelInfosFromRecords`
  映射，两路径共用同一 ModelInfo 字段集合，未引入局部写法差异。
- keyless 兜底沿用 `modelIDs` 已有的 `mgr==nil → catalog.New(cfg,nil).Models()` 写法，
  且读取 `m.cfg` 快照而非零值配置，保留 `ModelPrefix` 默认值。
- 新增函数沿用「函数头注释 + `[参数]` + `[返回]` + `最近修改时间`」格式；
  步骤编号按 5 行以上流程就近落位（1./2.）。
- 测试沿用 `newTestManager`、`decodeResult`、`lifecycleRequestBody` 脚手架，未为测试新增生产入口。

## 发现位置与处理

- 宿主 `adapters.go:500-509` 确认 `ModelsForAuth` 填入 `AuthID`；插件注册声明 `ExecutorModelScopeOAuth`，
  宿主 `executorScopeAllowsOAuthModels` 返回 true，故 OAuth 账号会真实触发 `model.for_auth`，修复可达。
- `modelInfosFromRecords` 发布 `rec.PublicID`（默认前缀 `minimax/`），测试用 `HasSuffix` 兼容前缀，
  与既有 `TestRegisterSuccessPublishesModels` 的 ID 口径一致。
- 无 AuthID 时 for_auth 回退 `handleModels()` 静态视图，兼容既有调用方。
- CRLF：5 个改动文件均为 CRLF（行数与 `\r$` 计数一致），未整档 gofmt，保持既有行尾。
- 既有 `panelAccount` 对齐不符 gofmt 属仓库既有状态，本轮未顺手格式化。

## 边界

- 本审查不判断业务正确性与需求覆盖，功能判据见 `go build ./...`、
  `go test ./internal/plugin/ ./internal/config/ -count=1` 与定向回归（全绿）。
- OAuth 账号真实推理能力不在本审查范围：托管端点 `agent.minimax.cn/.io` 实测返回 404，
  `executor.go` 仍依赖 `AuthAttributes["api_key"]`，属待定位的独立链路问题，由调试记录承载。
- OCR 审查：`review.sh verify` 输出 `[ocr-evidence-ok] files=5`，无 Critical/High 问题。
