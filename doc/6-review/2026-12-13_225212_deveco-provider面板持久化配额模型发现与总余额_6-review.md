# 6-review：deveco-provider 面板持久化配额、模型发现与总余额 风格回归

- 文档类型：代码风格一致性回归（6-review）
- 时间：2026-12-13 22:52
- 来源对象：`deveco/`（新增 9 个文件，修改 7 个文件）、`test/deveco/`（新增 4 个测试文件，修改 1 个）
- 关联测试：`doc/5-tests/2026-12-13_225212_deveco-provider面板持久化配额模型发现与总余额_测试记录.md`
- 结论：**STYLE: PASS**

本结论只覆盖代码风格、格式、位置、注释、日志、可读性与目录归位，**不判断业务正确性、需求覆盖或发布放行**。

## 检查范围

- 改动文件（21 个）：
  - 新增生产文件：`dashboard_quota.go`、`model_discovery.go`、`model_discovery_views.go`、`model_spec.go`、`model_specs.go`、`quota_persistence.go`、`quota_persistence_write.go`、`quota_total.go`、`quota_totals_apply.go`
  - 修改生产文件：`balance_scan.go`、`dashboard.go`、`dashboard_accounts.go`、`management.go`、`models.go`、`panel.html`、`upstream_models.go`
  - 新增测试文件：`test/deveco/dashboard_contract_test.go`、`test/deveco/model_discovery_test.go`、`test/deveco/quota_persistence_test.go`、`test/deveco/quota_total_test.go`
  - 修改测试文件：`test/deveco/config_models_test.go`
- 规则来源：`PROJECT_STYLE.md`、`code-style-consistency-rules`、`naming-rules`、`comment-rules`、`code-quality-rules`、`golang-patterns`、`frontend-ui-visual-rules`、`test-program-rules`、`code-generation-style-rules` 的 references
- 步骤推导：`code-style-consistency-rules/scripts/static_owner_router.py --root "D:/谷歌云盘/luode-skills" --changed "<21 个变更路径>" --json`（退出码 0，命中 STYLE-01/02/03/04/08/09 共 6 步；STYLE-05/06/07/10 本轮未在路由中出现）
- 全局反例库：`user-style-feedback-library.md` active 条目（STYLE-CASE-GO-001 禁吞 error、STYLE-CASE-GO-002 禁 iota、STYLE-CASE-GO-003 禁函数内 var(...) 分组、STYLE-CASE-ALL-001 匿名闭包改具名、STYLE-CASE-ALL-002 禁过度抽象、STYLE-CASE-GO-006 模型字段上方禁多行块注释、STYLE-CASE-ALL-003 同构语句组内禁插多行块注释）

## 风格证据

- `STYLE-01` 静态格式与编码一致性：21 个改动文件逐字节核验，全部 UTF-8 无 BOM、纯 LF（`crlf=0`）、无尾随空白、无 U+FFFD 替换字符、以换行结尾；`gofmt -l deveco/ test/deveco/` 无输出。→ PASS
- `STYLE-02` 命名与符号引用一致：新增符号沿用既有前缀族划分能力域——`quota*`（配额持久化与汇总）、`model*`（模型发现与规格）、`dashboard*`（面板装配）；结构体与字段均为插件内部小写形态（`quotaSnapshotFile` / `quotaSnapshotEntry` / `quotaTotalSummary` / `quotaApplyParams` / `quotaSlot` / `modelViewRequest` / `modelViewResult` / `modelViewSlot` / `modelViewsResult` / `modelSpec`），与既有 `storedAuth` / `featureConfig` 同族；无同义不同名（`quotaSnapshotEntry` 与 `quotaTotalSummary` 分属快照条目与汇总结果两个语义层，注释已写明区分）。→ PASS
- `STYLE-03` 注释分层与定义位置：本轮新增与修改的函数全部带中文元信息（`[参数]` / `[返回]` / `最近修改时间：yyyy-MM-dd HH:mm:ss；改动原因：…`），且 `最近修改时间` 保持唯一一行覆盖式维护；结构体字段一律一句话作用说明、未平摊函数格式；局部变量集中在函数开头声明；包级变量分组集中在文件顶部。首轮存在多处过程性块注释（实测数据、因果推演、落点论证、规格可信度论证），已按 `comment-rules` 硬约束「只写结论不写过程」下沉到 `doc/3-实施/`，代码里只保留单行目的注释，共收敛 22 处。→ PASS
- `STYLE-04` 函数签名与参数结构：本轮引入的 5 处超阈值签名已全部收敛为结构体——`fetchViewWithRetry` / `fetchViewOnce`（`modelViewRequest`）、`fetchBothViews` 返回值（`modelViewsResult`）、`applyQuotas`（`quotaApplyParams`）、`fetchViewSlot`（`modelViewSlot`）、`fillQuotaSlot`（`quotaSlot`）；结构体字段命名遵循 `XxxParams` / `XxxSlot` 口径且全部必填。复检 `deveco/` 后剩余 11 处 3 参及以上函数（`writeBridgeHead`、`handleCallback`、`releaseUpstreamSession`、`logWith`、`buildLoginURL`、`cliproxyPluginCall`、`exchangeJWTToken`、`chatHeaders`、`postChatJSON`、`postChatStream`、`releaseSession`）经与 `HEAD` 版本逐字比对确认为 0.2.0 遗留、非本轮引入，未纳入本轮改动范围。→ PASS
- `STYLE-08` 语言与框架特异写法：本轮新增与修改文件 `grep iota` 无命中、无函数内 `var (...)` 分组、无 `context.TODO()`、无吞 error（本轮唯一的 `_ = os.Remove(tmp)` 已改为显式判断并 `logWarn`；测试夹具的 `_, _ = w.Write(...)` 8 处已改为具名辅助函数 `writeFixture` 并显式检查 error）；匿名闭包已全部具名化（`go c.fetchViewSlot(...)` / `go fillQuotaSlot(...)`），符合反例库 STYLE-CASE-ALL-001。`deveco/` 内剩余的吞 error 与匿名闭包命中项经与 `HEAD` 逐字比对确认为 0.2.0 遗留、非本轮引入。Go 侧文件行数全部 ≤200（最大 `deveco/dashboard_quota.go` 153 行）。前端侧 `.summary-grid` 用 `repeat(5, minmax(0,1fr))` 固定五列，1100px 与 720px 断点分别降为 3 列与 2 列，未使用 `auto-fit` 导致卡片数不可控；`quota_remaining` 的存在性判断用 `!== undefined && !== null`，未把已知的 0 当假值丢弃。→ PASS
- `STYLE-09` 测试资产与编码前契约：4 个新增测试文件与 1 个修改测试文件全部落在根 `test/deveco/` ASCII 镜像目录（package main），`deveco/` 目录零 `*_test.go`；新增测试文件复用项目既有 `setConfigForTest` / `resetConfigForTest` 助手切换配置，未在生产代码里新增「仅测试可达」的入口；`scripts/cgo-shim-build.py deveco` 全绿（`all green (deveco)`，退出码 0）；本地 `go test -race -count=1 ./...` 无竞争报告；生产 Linux 真实执行 **215 PASS / 0 FAIL / 0 SKIP**，退出码 0；11 个变异体中 10 个非等价变异体全部 KILLED，1 个等价变异体已逐项论证。→ PASS

## 本轮修正项

1. **`deveco/dashboard_accounts.go` 超行数基线**：补齐编号步骤注释后涨到 202 行，超 200 行基线。已把配额装配部分拆到 `deveco/dashboard_quota.go`，原文件回到 71 行。
2. **`deveco/model_discovery.go` 超行数基线**：用具名方法替换匿名闭包后涨到 215 行。已把单视图抓取与重试拆到 `deveco/model_discovery_views.go`，原文件回到 139 行。
3. **参数超基线**：`fetchViewSlot` 与 `fillQuotaSlot` 引入时各带 3 参（含 `ctx`），已把等待组收敛进槽位结构体的 `Wait` 字段。
4. **吞 error**：`deveco/quota_persistence_write.go` 的 `_ = os.Remove(tmp)` 改为显式判断并 `logWarn`；测试夹具的 8 处 `_, _ = w.Write(...)` 改为具名辅助函数。
5. **匿名闭包**：双视图抓取与多账号回源的 `go func()` 全部具名化。
6. **注释风格**：22 处过程性块注释下沉到实施文档。

## 遗留问题（如实记录，不计入本轮结论）

1. **既有 11 处函数参数超阈值**：`deveco/auth_bridge_page.go:98` `writeBridgeHead`、`deveco/callback.go:52` `handleCallback`、`deveco/executor.go:113` `releaseUpstreamSession`、`deveco/log.go:24` `logWith`、`deveco/login_setup.go:50` `buildLoginURL`、`deveco/main.go:77` `cliproxyPluginCall`、`deveco/upstream_auth.go:74` `exchangeJWTToken`、`deveco/upstream_chat.go:43` `chatHeaders`、`deveco/upstream_chat.go:103` `postChatJSON`、`deveco/upstream_chat.go:129` `postChatStream`、`deveco/upstream_chat.go:148` `releaseSession`。经与 `HEAD` 逐字比对确认为 0.2.0 遗留、非本轮引入。
2. **既有 7 处吞 error 与 8 处裸赋值**：分布在 `callback.go`、`export.go`、`host_rpc.go`、`log.go`、`active_ping.go`、`auth_bridge_handlers.go`、`balance_write.go`、`login_session.go`、`management_actions.go`、`management_login.go`、`upstream_chat.go` 及 3 个既有测试文件。经比对确认为 0.2.0 遗留、非本轮引入。
3. **既有 1 处匿名闭包**：`deveco/host_bridge.go:166`，本轮未修改该文件。
4. **既有函数元信息缺失**：`deveco/auth_data.go` 的 `isDevEcoAuthEntry`、`deveco/config.go` 的 `defaultFeatureConfig` / `currentConfig` / `loadConfig` / `modelExcluded`，与上一轮 6-review 记录一致，非本轮引入。
5. **STYLE-05 / STYLE-06 / STYLE-07 / STYLE-10 本轮未在 owner 路由中出现**：本轮改动集中在 `deveco/` 单模块内部，`package-structure-rules` / `common-util-rules` / `api-contract-rules` 等的触发信号未命中，未做对应步骤；不据「未命中」推断这些维度已自动合规。
6. **`deveco/host_bridge.go` 205 行**：历史遗留超基线，本轮未修改该文件。

## 验证证据

- 本地：`python -X utf8 scripts/cgo-shim-build.py deveco` → `go build` / `go vet` / `go test` 全绿，退出码 0（`all green (deveco)`）。
- 竞态：`go test -race -count=1 ./...` → `ok github.com/luode0320/cpa-workbuddy-plugin/deveco 1.117s`，退出码 0，无竞争报告。首轮报出测试夹具的共享计数器竞争，修复后重跑通过。
- 生产 Linux（`cpa-server`，交叉编译 `GOOS=linux GOARCH=amd64` 后执行）：**215 PASS / 0 FAIL / 0 SKIP**，退出码 0。Linux 专属权限用例在 Windows 上跳过、在 Linux 上真实执行并通过。
- 变异验证（11 个变异体）：`discovery-alt-first` / `discovery-no-dedupe` / `discovery-drop-alt-view` / `persistence-drop-merge` / `total-count-disabled` / `snapshot-marks-unusable` / `dashboard-leak-models` / `specs-trust-all-groups` / `spec-guess-missing-limits` / `panel-always-refresh` —— **10/10 全部 KILLED**。`total-zero-as-unknown` 经独立复核确认为等价变异（`remaining == 0` 时累加 0 与跳过累加结果相同，`ok` 标志不变），不可被测试杀死属预期。

## 边界声明

- 业务正确性：N/A + 原因：由真实测试负责 + 证据：`doc/5-tests/2026-12-13_225212_deveco-provider面板持久化配额模型发现与总余额_测试记录.md`
- 需求覆盖与发布放行：N/A + 原因：不属于 6-review 职责 + 证据：`doc/2-需求/2026-12-13_225212_deveco-provider面板持久化配额模型发现与总余额需求.md`
