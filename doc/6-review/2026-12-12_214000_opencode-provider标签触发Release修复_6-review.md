# opencode-provider tag 触发 Release 修复 6-review

- 时间：2026-12-12 21:40
- 来源对象：`.github/workflows/build.yml` 补登记 `opencode-provider` 的 Release 触发链
- 结论：STYLE: PASS

## 检查范围

- `.github/workflows/build.yml`（本轮唯一改动目标，4 行新增 / 0 行删除）
- 引用真源（只读取，不修改）：`registry.json`、`opencode/VERSION`、`.github/workflows/build.yml` 自身的 `on.push.tags` 与 `prepare` job 的 `PLUGINS` 映射

## 检查步骤与证据（路由脚本来源映射推导，5 项）

- STYLE-01 静态格式与编码一致性：`git ls-files --eol .github/workflows/build.yml` 为 `i/lf w/crlf attr/text=auto`，与仓库 CRLF 工作区口径一致；改动前后工作区 CRLF 由 661 增至 665、孤立 LF 恒为 0、UTF-8 BOM 无、制表符 0 处、尾随空白 0 处；`git diff --numstat` 为 `4 0`（纯新增，无整文件换行翻转）。→ PASS
- STYLE-02 命名与符号引用一致：新增的 `opencode-provider` 与 `registry.json` 的 `plugins[].id`、`opencode/` 源码目录、`on.push.tags` 的 `"opencode-provider-v*"`、`workflow_dispatch` 的 `opencode-provider` 选项逐项一致；`P="opencode-provider"` 与 `DISPLAY="OpenCode Provider"` 的大小写和连字符与既有 17 条同构条目完全同形。→ PASS
- STYLE-03 注释分层与定义位置：本轮未新增任何注释。三处改动全部落在既有同构清单内部（白名单链、`elif` 链、`case` 映射），未引入行内说明性注释，符合「同构语句组内禁止插入多行块注释」的既有约束。→ PASS
- STYLE-04 函数签名与参数结构：不适用（YAML 工作流，无函数签名）。新增 `elif` 分支与相邻分支结构完全同构（条件 `[[ "${GITHUB_REF_NAME}" == <id>-v* ]]` + `P="<id>"; V="${GITHUB_REF_NAME#<id>-v}"`），未改变任何既有分支顺序与兜底语义。→ PASS
- STYLE-09 测试资产与编码前契约：本轮无测试资产改动，免测理由为「纯 CI 配置登记项补齐，不改构建/测试逻辑」；但已用真实执行验证（见下节），非仅静态声明。→ PASS

## 跟随依据

- 三处改动均插在「glm-provider」与「lobster-provider」之间，沿用文件既有的插件登记顺序（按引入时间先后），不重排任何既有条目。
- 白名单链与 `elif` 链保持与相邻行完全一致的缩进（8 空格 / 10 空格）与单引号风格；`case` 映射保持 `DISPLAY=` 起始列对齐（实测三处新增行与全表同列）。
- 未采用「把 Release 触发条件改为从 `prepare` outputs 派生」的重构方案：该方案会触及全部 18 个插件且无法在本机验证，违反手术式改动原则。

## 验证证据

本轮无 `actionlint` / `yamllint` / `shellcheck` 可用，改用三层真实执行验证：

1. **YAML 可解析**：`pyyaml` 6.0.3 解析通过，`jobs` 为 `test / prepare / build / build-cross / release`。
2. **Release `if` 白名单命中**：解析 `release` job 的 `if` 条件后逐 tag 模拟 `startsWith` 求值，18 个 tag 中 `opencode-provider` 由修复前的未命中变为命中。
3. **`Resolve plugin + version` 真实 bash 执行**：用 `pyyaml` 从 `build.yml` 原样抽取该步骤的 `run` 块（不手抄），替换 GitHub 表达式插值后以真实 `GITHUB_REF_NAME` 运行，写临时 `GITHUB_OUTPUT` 再回读：
   - `opencode-provider-v1.0.15` → `plugin=opencode-provider` `version=1.0.15`（本轮目标，修复前会落入 `else` 兜底解析成 `workbuddy-token-usage` + `version=opencode-provider-v1.0.15`）
   - 回归 7 例全部保持原解析结果：`lobster-provider-v0.4.1`、`minimax-provider-v0.2.17`、`workbuddy-provider-v1.1.1`、`safeguard-killer-v1.0.1`、`workbuddy-token-usage-v1.0.0`、`doubao-provider-v1.0.0` 均解析正确；`glm-provider-v1.0.0` 仍按既有缺陷落入兜底（本轮未改动，见下节）。
4. **`prepare` job 的 tag → 源码目录解析**：原样抽取 `PLUGINS` 字典与 `resolve_plugin` 同构逻辑，18 个 tag 全部解析正确，`opencode-provider-v1.0.15` → `src=opencode`。

## 发现位置与处理

- **修复点一**：`release` job 的 `if` 白名单链缺 `opencode-provider`。该链与 `on.push.tags` 是两份独立清单，`on.push.tags` 已含 `opencode-provider-v*`，所以 tag 能派发 run、能构建出 artifact，但 `release` job 恒被 `skipped`。已在 `glm-provider-v` 与 `lobster-provider-v` 之间补入。
- **修复点二**：`release` job「Resolve plugin + version」的 `elif` 链缺 `opencode-provider`，会落入 `else` 兜底被误判为 `workbuddy-token-usage`。已补入同构分支。
- **修复点三**：`Publish GitHub release` 的 `DISPLAY` 映射缺 `opencode-provider`，缺失时回退 `${PLUGIN}`，发布标题会显示原始 id 而非 `OpenCode Provider`。已补入并对齐列位。
- **同类未修缺口（本轮不改，仅记录）**：
  - `free-provider`：`on.push.tags` 有、`if` 白名单无、`elif` 链无、`DISPLAY` 无，四项全缺。
  - `glm-provider`：`if` 白名单有、`elif` 链无、`DISPLAY` 有。历史提交 `fb32a71`（「补登记 glm-provider 的 tag 触发」）只补了 `on.push.tags`，`elif` 链这一处当时即已遗漏，导致其 tag 推送仍会解析成 `workbuddy-token-usage` + 错误 version。
  - 上述两项已在本轮审计中实证（`glm-provider-v1.0.0` 实测解析为 `plugin=workbuddy-token-usage`、`version=glm-provider-v1.0.0`），修复方式与 `opencode-provider` 完全相同，但不在本轮用户指定范围内。

## 边界

- 本审查只查代码风格、格式、位置、注释、可读性、目录归位与公共复用，不判断业务正确性与需求覆盖，也不作发布放行。
- 本轮只改 `.github/workflows/build.yml`，未改任何源码、`registry.json` 或插件 `VERSION`。
- 工作树中 `free-provider/*`、`lobster/README.md`、`CLAUDE.md`、`analysis/*`、`scripts/_sk_*` 等改动来自其他会话，本轮未触碰、未纳入提交。
- 6-review 路由脚本在 `D:\谷歌云盘\luode-skills` 原地运行会因该仓库未追踪的 `*/references/INDEX.md` 触发覆盖断言（退出码 2）；本轮改用 `git archive HEAD` 导出提交态副本运行（退出码 0），该仓库按跨项目规则保持只读、未做任何修改。
- 本轮临时取证脚本（`.tmp_ci_registry_audit.py`、`.tmp_resolve_probe.sh`、`.tmp_if_probe.py`、`.tmp_prepare_probe.py`、`.tmp_review_router/`）已全部删除。
