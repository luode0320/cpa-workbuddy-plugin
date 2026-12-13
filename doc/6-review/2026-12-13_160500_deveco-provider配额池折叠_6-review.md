# 6-review：deveco-provider 配额池折叠（0.1.4）风格回归

- 文档类型：代码风格一致性回归（6-review）
- 时间：2026-12-13 16:05
- 来源对象：`deveco/`（新增 `quota_fold.go`，修改 `upstream_models.go` / `quota.go` / `dashboard.go` / `panel.html` / `config.go` / `VERSION`）、`test/deveco/`（新增 `quota_fold_test.go`，修正 `auth_bridge_test.go`）
- 结论：**STYLE: PASS**

本结论只覆盖代码风格、格式、位置、注释、日志、可读性与目录归位，**不判断业务正确性、需求覆盖或发布放行**。

## 检查范围

- 改动文件：`deveco/quota_fold.go`（新增 112 行）、`deveco/upstream_models.go`（168 行）、`deveco/quota.go`（105 行）、`deveco/dashboard.go`（91 行）、`deveco/panel.html`（667 行）、`deveco/config.go`、`deveco/VERSION`、`test/deveco/quota_fold_test.go`（新增 168 行）、`test/deveco/auth_bridge_test.go`（gofmt 对齐修正 1 行）
- 规则来源：`PROJECT_STYLE.md`、`code-style-consistency-rules`、`naming-rules`、`comment-rules`、`code-quality-rules`、`golang-patterns`、`code-generation-style-rules` 的 references
- 步骤推导：`code-style-consistency-rules/scripts/static_owner_router.py --root "D:/谷歌云盘/luode-skills"`（命中 STYLE-01/02/03/04/08/09 等）
- 全局反例库：`user-style-feedback-library.md` active 条目（规避 STYLE-CASE-GO-001 禁吞 error、STYLE-CASE-GO-002 禁 iota、STYLE-CASE-GO-003 禁函数内 var(...) 分组、STYLE-CASE-ALL-001 禁匿名闭包、STYLE-CASE-ALL-002 禁泛型+高阶函数过度抽象）

## 风格证据

- `STYLE-01` 静态格式与编码一致性：本轮 7 个改动文件字节级核验全部 UTF-8 无 BOM、纯 LF（`crlf=0`）、无尾随空白、文件末尾换行完整；`gofmt -l deveco/ test/deveco/` 无输出（本轮顺带修正了 0.1.3 遗留的 `test/deveco/auth_bridge_test.go:255` 字段对齐缺空格，修正后重新核验为空）；`deveco/VERSION` 为 ASCII（内容 `0.1.4`），符合版本文件形态。→ PASS
- `STYLE-02` 命名与符号引用一致：新增符号 `quotaPool` / `quotaUsageSignature` / `foldQuotaUsage` / `buildQuotaPool` / `quotaPoolUsage` / `quotaPoolLabel` 全部小驼峰、与同文件既有 `quotaSnapshot` / `quotaModelUsage` 同族前缀归属同一能力域；结构体字段 `Name` / `Total` / `Used` / `Remaining` / `Aliases` 与 `quotaModelUsage` 同名同义，无同义不同名；JSON tag `json:"name"` 等与宿主 `accountRow` 既有 `json:"models"` 契约一致。→ PASS
- `STYLE-03` 注释分层与定义位置：`quota_fold.go` 5 个函数全部带中文元信息（`[参数]` / `[返回]` / `最近修改时间：2026-12-13 15:10:00；改动原因：…`），字段注释为一句话作用说明、未平摊函数格式；`quota.go` 的 `quotaResponse` 元信息更新为 `2026-12-13 15:20:00；改动原因：按配额池输出，去掉同池重复条目。`；类型注释只写语义不写过程；无函数内就地散落变量声明（`foldQuotaUsage` 的局部变量集中在函数开头）。→ PASS
- `STYLE-04` 函数签名与参数结构：新增函数签名均为最小必要——`quotaUsageSignature(usage quotaModelUsage) string`、`foldQuotaUsage(models []quotaModelUsage) []quotaPool`、`buildQuotaPool(members []quotaModelUsage) quotaPool`、`quotaPoolUsage(pool quotaPool) quotaModelUsage`、`quotaPoolLabel(pool quotaPool) string`；参数与返回值均 ≤2；无可变参数、无单实现接口、无同源参数 ≥3 未收敛。→ PASS
- `STYLE-05` 结构与落点：新增 `deveco/quota_fold.go` 承载纯折叠逻辑，与 `deveco/` 既有 `<能力>.go` 平级命名规律一致（对照 `active_ping.go` / `auth_bridge_origin.go`）；未新建目录、未引入跨模块依赖；`quotaPool` 是插件内部快照结构而非对外传输结构，落点未越界到公共层。→ PASS
- `STYLE-06` 公共复用与工具落点：`quotaUsageSignature` / `foldQuotaUsage` 均为 `deveco` 私有（无大写导出），不承担跨插件通用职责，故未登记 `doc/1-架构/3-模块职责.md` 公共工具索引；仓库内无同语义重复实现（检索确认无第二处配额分组逻辑）。→ PASS
- `STYLE-07` 接口契约与数据访问：宿主配额契约 `pluginapi.QuotaFetchResponse` / `QuotaGroup` / `QuotaBucket` / `QuotaMetric` 结构未改动，仅由「逐模型」改为「逐配额池」填充，字段语义与类型保持一致；面板数据契约 `accountRow.Models` 由 `[]quotaModelUsage` 改为 `[]quotaPool`，JSON 键 `models` 不变、前端同步改为读 `aliases`；上游请求形状 `POST /sse/codeGenie/queryUsageQuota` 与会话头未变；错误路径仍由 `fmt.Errorf(... %w)` 包装上抛，无吞错。→ PASS
- `STYLE-08` 语言与框架特异写法：`grep iota deveco/ test/deveco/` 无命中；`var (` 分组全部位于顶层（`auth_bridge.go:38` / `auth_bridge_origin.go:11` / `callback_port.go:14` / `config.go:70` / `dashboard.go:43` / `errors.go:5` / `models.go:40` / `upstream_chat.go:26`），新增文件无函数内 var 分组；浮点格式化统一走 `strconv.FormatFloat(v,'f',6,64)`（Go 惯用写法，未自造精度拼接）；无 `_, _ =` 吞 error、无匿名闭包堆积、无泛型+高阶函数过度抽象；`sort.Slice` / `sort.Strings` 均为标准库用法。→ PASS
- `STYLE-09` 测试资产与编码前契约：新增 `test/deveco/quota_fold_test.go`（168 行，6 个用例：共享池折叠、不同取值不误合并、输出排序、空输入、池标签、宿主配额契约按池输出），位于根 `test/deveco/`（package main）镜像目录，源码目录 `deveco/` 零 `*_test.go`；由 `scripts/cgo-shim-build.py deveco` 镜像复制执行，`go build` / `go vet` / `go test` 全绿（`all green (deveco)`）；另在仓库内临时副本用 `CGO_ENABLED=0 go test -run "Quota" -v ./...` 真实执行 6 个新用例全部 PASS（验证后副本已删除）；生产代码无测试专用分支与环境开关。→ PASS
- `STYLE-脱敏` 日志与错误：本轮无新增日志与错误文案，无凭据回显路径；面板折叠只输出模型名与用量数值。→ PASS

## 跟随依据

- 折叠落在共享快照层（`fetchQuota` 内）而非渲染层：插件面板与宿主配额界面共用同一份快照，一次折叠两处受益，避免只在 `panel.html` 去重导致宿主 UI 仍重复。
- 新实现独立成 `deveco/quota_fold.go`：`deveco/upstream_models.go` 折叠后降至 168 行，避免单文件超过 200 行基线。
- 代表名取字典序最小项、其余进 `Aliases`：排序结果稳定且可复现，便于回归断言与宿主契约键名唯一（`remaining_<sanitizeKey(name)>`）。
- 签名用固定 6 位小数格式化：避免浮点默认格式化差异把同一个池拆成多组。
- 顺带修正 `test/deveco/auth_bridge_test.go` 的 gofmt 对齐：属 0.1.3 遗留格式问题，不修正会使 `gofmt -l` 非空、STYLE-01 判 FIX_REQUIRED；改动仅 1 行空格，不改测试语义。

## 生产验收补记（2026-12-13 14:40）

- **折叠生效实测**：生产 `/v0/management/plugins/deveco-provider/accounts` 返回 `models` 长度 **1**、代表名 `DeepSeek-V4.1-Flash-1017`、`aliases` **24 个**、`total=100000000 / used=357 / remaining=99999643`（折叠前为 25 条独立行）。
- **面板渲染实测**：在公网页面 `https://cpa.luode.vip/v0/resource/plugins/deveco-provider/panel` 内用**生产真实 `/accounts` 负载**驱动面板原生 `renderSummary()` + `card()` 渲染（生产面板需管理密钥才能取数，整页受登录墙限制；此处走等效路径取证，全程未接触任何凭据），DOM 实测 `.pb` 配额行 **1 行**、`.pb-alias-list` **1 行**、徽章含「账号级共享额度」、1920×919 视口 `overflowX=false`；桌面尺寸截图确认无重复行、折叠别名区布局正常。
- **授权入口首屏实测**：公网 `https://cpa.luode.vip/v0/resource/plugins/deveco-provider/login?state=…` 返回 HTTP 200 / 6,244 B、`<title>DevEco 账号授权</title>`；桌面尺寸截图确认「安装授权书签 → 打开华为授权页 → 在 DevEco 控制台页点一下书签」三步引导完整，授权页地址与「复制授权页地址」按钮正常显示。
- **热重载与二进制一致性**：日志 `plugin hot reloaded plugin_id=deveco-provider active_version=0.1.4 retired_version=0.1.3`；落盘 `/CLIProxyAPI/plugins/linux/amd64/deveco-provider-v0.1.4.so` sha256 `33ef272e87a9ebbd…f62d3f` 与本地 Release zip 内 `deveco-provider.so` 逐字节一致；启用态四字段不变；容器 `RestartCount=0`、`StartedAt` 仍是 `2026-12-11T19:35:17Z`，未重启。
- **折叠口径的诚实边界**：按 `(total,used,remaining)` 签名分组，若两个**真正独立**的配额池恰好三者完全相同会被合并为一条；取值不同的池不会被误合并（已由 `TestFoldQuotaUsageKeepsDistinctPools` 覆盖）。这是签名折叠法的固有取舍，不宣称绝对去重。

## 发现位置与处理

1. **`gofmt -l` 报出 `test/deveco/auth_bridge_test.go`（0.1.3 遗留，非本轮引入，已修正）**：第 255 行 `BaseURL:` 字段对齐缺一个空格（应为 `BaseURL:  `）。已修正并重新核验 `gofmt -l deveco/ test/deveco/` 无输出。
2. **混合换行疑点已用字节级核验排除（如实记录）**：初查 `grep -c '\r$'` 报 `quota.go` 105 行 / `upstream_models.go` 168 行全为 CRLF，与 `git config core.autocrlf=true` 的读取行为一致；改用 Python 逐字节统计确认工作树与 `HEAD` 版本均为 `crlf=0`、纯 LF，属 grep 在 `core.autocrlf=true` 下的读取假象，非真实 CRLF 漂移，未做批量转换。
3. **已知功能局限（如实记录，非风格问题）**：若两个真正独立的配额池恰好 `(total,used,remaining)` 完全相同，会被误合并为一条；取值不同的池不会被误合并，已由 `TestFoldQuotaUsageKeepsDistinctPools` 覆盖。上游当前仅 `userHourly` 生效，`userMonthly` / `userWeekly` 为 `enabled=false`，插件按 hour 窗口输出。
4. **CI test 矩阵未覆盖镜像测试（长期现状，非本轮引入）**：`.github/workflows/build.yml` 的 `go test ./...` working-directory 为 `matrix.dir`，根 `test/deveco/` 不在其 module 内；仓库 18 插件同构，本轮本地 shim 已真实覆盖，未改 CI 结构。
