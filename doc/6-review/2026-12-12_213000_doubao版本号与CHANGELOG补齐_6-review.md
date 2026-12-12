# 6-review：doubao 版本号与 CHANGELOG 补齐

- 文档类型：代码风格一致性回归（6-review）
- 时间：2026-12-12 21:30
- 来源对象：`doubao/main.go`（兜底版本号 1.0.0 → 1.1.2 + 注释）、`doubao/CHANGELOG.md`（新增 1.1.2 / 1.1.1 / 1.1.0 三条版本记录）、`PROJECT_CURRENT.md`（v1.1.2 生产验收证据补记）
- 结论：**STYLE: PASS**

本结论只覆盖代码风格、格式、位置、注释、日志、可读性与目录归位，**不判断业务正确性、需求覆盖或发布放行**。

## 检查范围

- 测试证据：`TEST-01`（`python scripts/cgo-shim-build.py doubao` → build / vet / test 全绿，`ok ... 105.443s`）
- 改动文件：`doubao/main.go`、`doubao/CHANGELOG.md`、`PROJECT_CURRENT.md`
- 规则来源：`PROJECT_STYLE.md`、`code-style-consistency-rules` references、`comment-rules`、`naming-rules`、`code-quality-rules`、`package-structure-rules`、`golang-patterns`、`code-generation-style-rules`
- 步骤来源：由 `code-style-consistency-rules/scripts/static_owner_router.py` 按变更路径推导，命中 7 步（STYLE-01 / 02 / 03 / 04 / 05 / 08 / 09）
- 全局反例库：`code-style-consistency-rules/references/user-style-feedback-library.md` 的 active 条目（本轮涉及 STYLE-CASE-ALL-003 同构语句组注释、STYLE-CASE-ALL-004 禁止堆 flag 双轨）

## 风格证据

- `STYLE-01` 静态格式与编码一致性：三个改动文件均 UTF-8 无 BOM、孤立 LF = 0、尾随空白 = 0、全角空格 = 0、末行有换行；`doubao/main.go` 制表符 424 处为 Go 缩进（gofmt 产物），CHANGELOG / PROJECT_CURRENT 制表符 0。`git ls-files --eol` 三者均为 `i/lf w/crlf attr/text=auto`，与仓库 `core.autocrlf=true` 基线一致，工作区换行未被批量翻转。gofmt 复验全仓 `doubao/*.go` 不合规文件数 = 0。→ PASS
- `STYLE-02` 命名与符号引用一致：`version` 变量名与 `cursor/main.go` / `minimax/main.go` / `safeguard-killer/main.go` 等同级插件完全同形，未引入同义不同名；CHANGELOG 三条标题统一收敛为 `### 变更` / `### 修复` / `### 新增`，与该文件内 56 条历史条目的裸类型标题写法一致（此前新增三条曾用「冒号式」标题，属文件内形态不统一，已在本轮修掉）。→ PASS
- `STYLE-03` 注释分层与定义位置：`doubao/main.go` 只改动了包级变量 `version` 上方的一行注释，仍是单行目的说明（说明该值的作用与注入方式），未把函数头元信息平摊到包级变量，未写「因为…所以…」式过程叙述；未新增函数，函数级 `[参数]` / `[返回]` / `最近修改时间` 元信息无缺失。注释说明的是「当前做什么」（本地构建兜底值 + 发布流水线注入），不含改动历史。→ PASS
- `STYLE-04` 函数签名与参数结构：本轮零函数改动，签名与参数结构无变化，不适用。→ PASS
- `STYLE-05` 结构与落点：`doubao/main.go` 与 `doubao/CHANGELOG.md` 均在既有插件目录内原位修改，未新增目录或文件；`PROJECT_CURRENT.md` 仍是仓库根目录既定的项目状态文档，未另起平行状态文件。→ PASS
- `STYLE-08` 语言与框架特异写法：Go 侧未新增 `iota` 枚举、未新增函数内 `var (...)` 分组、未使用 `strings.TrimSpace` 之外的额外归一化；CHANGELOG 三级标题与 Markdown 列表格式沿用文件内既有写法（`- ` 要点 + 末行 `- 涉及文件: …`，与 `workbuddy/CHANGELOG.md` / `traework/CHANGELOG.md` 同款）。未引入任何 flag 双轨或并行分支（命中反例库 STYLE-CASE-ALL-004 的规避要求）。→ PASS
- `STYLE-09` 测试资产与编码前契约：本轮无新增测试资产（改动为版本号与文档），沿用 `doubao/` 包内既有 39 个 `*_test.go` 归位惯例，未把任何程序落进 `doc/`。真实测试入口 `python scripts/cgo-shim-build.py doubao`：build / vet / test 全绿（`ok github.com/luode0320/cpa-workbuddy-plugin/doubao 105.443s`）。→ PASS

## 跟随依据

- `version` 注释写法对齐仓库内既有的同款注释（`cursor/main.go`：`// version 由构建期通过 -ldflags "-X main.version=..." 注入；默认值仅用于本地。`），保持「说明注入方式 + 兜底用途」的一句话形态，不引入新的注释流派。
- CHANGELOG 三级标题形态按**文件自身**先例裁决而非全仓平均：`doubao/CHANGELOG.md` 内 56 条历史条目全为裸类型标题，冒号式先例为 0，故新增三条收敛为 `### 变更` / `### 修复` / `### 新增`。
- 标题收敛后同步把 v1.1.2 首条要点改成 `- **面板首屏新增「下次续期」独立行**：…` 的粗体结论形态，与该文件既有 `### 新增` 条目下的 `- **…**，…` 写法一致，避免「标题裸类型 + 正文无结论头」造成的双重信息缺失。
- 版本号三处一致性按发布规则 Step 1 核对：`doubao/VERSION` = `1.1.2`、`doubao/main.go` `version = "1.1.2"`、`registry.json` 顶层 `doubao-provider.version` = `1.1.2`，三者一致。
- CHANGELOG 条目内容逐条对代码核实后才落笔：`catalogIDAliases` 实测 16 条别名（`catalog.go`）、负缓存 `catalogFailureTTL = 45 * time.Second`、`need_upgrade` 跳过判定在 `work_model_discovery.go:335`、`workModelExtra` 两字段确为 `MemoryProfile` / `TotalWindow` 且均用 `catalogFlexString`、`catalogFlexString` 的 `null` 收敛在 `catalog.go:79-84`、`accountSummary` 的 `renew_due_at` / `renew_age_seconds` / `renew_interval_seconds` 三字段位置在 `management.go:253-298`、samantha 通道的 `dialog_endpoint` 配置项与 `useSamanthaDialog` 的续接请求排除在 `main.go:366` 与 `protocol.go:162-168`。

## 发现位置与处理

1. **CHANGELOG 三级标题形态不统一（已修）**：新增的三条曾写成 `### 变更：面板首屏新增…` / `### 修复：…` / `### 新增：…` 的冒号式，而 `doubao/CHANGELOG.md` 内 56 条历史条目一律是 `### 变更` / `### 修复` / `### 新增` 的裸类型。属文件内局部风格跳变，已按文件自身先例收敛为裸类型。
2. **CHANGELOG 首条要点缺结论头（已修）**：v1.1.2 条目首条原为纯现象描述，在裸类型标题下读者需读完才知道本版做了什么。已按文件内既有形态改为「粗体结论 + 冒号 + 现象」的复合写法。
3. **兜底版本号与发布版本脱节（已修）**：`doubao/main.go` 的 `version` 长期停留在 `1.0.0`，与 `doubao/VERSION`（1.1.2）及 registry（1.1.2）不一致。本地构建若不经 `-ldflags` 注入就会以 1.0.0 自报版本。已对齐为 `1.1.2` 并补注释说明注入方式。

## 未覆盖

- 本次未做业务正确性审查：CHANGELOG 条目所述功能由阶段 1 / 阶段 2 的真实测试与生产验收负责，证据见 `TEST-01` ~ `TEST-03`（见 `doc/5-tests/2026-12-12_201500_doubao阶段2_菜单目录与续期观测_测试记录.md`）。
- 本次未做发布放行判断：v1.1.2 的 CI 发布、registry 同步与生产 `plugin-store install` 热重载生效属发布流程事实，不在 6-review 职责内。
- 本次未取生产面板整页浏览器截图：生产面板需 management key 才能取数，未注入凭据绕过；改用「生产真实 `/accounts` 负载 + 面板原生 `renewRow` 脚本」等效取证，该结论属功能验收范畴，不属风格判据。
- 工作树中 `AGENTS.md`、`CLAUDE.md`、`free-provider/*`、`lobster/README.md`、`minimax/internal/plugin/*` 及 `.tmp_*` / `*.exe` / `analysis/` 等改动来自其他会话，本轮未触碰、未纳入提交。
