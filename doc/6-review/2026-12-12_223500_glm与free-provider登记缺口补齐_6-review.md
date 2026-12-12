# glm-provider 与 free-provider 登记缺口补齐 6-review

- 时间：2026-12-12 22:35
- 来源对象：`.github/workflows/build.yml` 补齐 `glm-provider` 与 `free-provider` 的 Release 触发链登记
- 结论：STYLE: PASS

## 检查范围

- `.github/workflows/build.yml`（本轮唯一改动目标，6 行新增 / 0 行删除）
- 引用真源（只读取，不修改）：`registry.json`、`glm/VERSION`、`free-provider/VERSION`、`.github/workflows/build.yml` 自身的 `on.push.tags` 与 `prepare` job 的 `PLUGINS` 映射

## 检查步骤与证据（路由脚本来源映射推导，5 项）

- STYLE-01 静态格式与编码一致性：`git ls-files --eol .github/workflows/build.yml` 为 `i/lf w/crlf attr/text=auto`，与仓库 CRLF 工作区口径一致；改动前后工作区 CRLF 由 665 增至 671、孤立 LF 恒为 0、UTF-8 BOM 无、制表符 0 处、尾随空白 0 处；`git diff --numstat` 为 `6 0`（纯新增，无整文件换行翻转）。→ PASS
- STYLE-02 命名与符号引用一致：新增的 `glm-provider`、`free-provider` 与 `registry.json` 的 `plugins[].id`、`glm/` 与 `free-provider/` 源码目录、`on.push.tags` 的对应 pattern、`workflow_dispatch` 的选项逐项一致；`P="<id>"` 与 `DISPLAY="<Name>"` 的大小写和连字符与既有 16 条同构条目完全同形（`free-provider)         DISPLAY="Free Provider"` 与 `glm-provider)          DISPLAY="GLM Provider"` 均对齐至 `DISPLAY=` 起始列 25）。→ PASS
- STYLE-03 注释分层与定义位置：本轮未新增任何注释。四处改动全部落在既有同构清单内部（`if` 白名单链、`elif` 链、`case` 映射），未引入行内说明性注释，符合「同构语句组内禁止插入多行块注释」的既有约束。→ PASS
- STYLE-04 函数签名与参数结构：不适用（YAML 工作流，无函数签名）。新增 `elif` 分支与相邻分支结构完全同构（条件 `[[ "${GITHUB_REF_NAME}" == <id>-v* ]]` + `P="<id>"; V="${GITHUB_REF_NAME#<id>-v}"`），未改变任何既有分支顺序与 `else` 兜底语义。→ PASS
- STYLE-09 测试资产与编码前契约：本轮无测试资产改动，免测理由为「纯 CI 配置登记项补齐，不改构建/测试逻辑」；但已用真实执行验证（见下节），非仅静态声明。→ PASS

## 跟随依据

- 登记顺序沿用文件既有约定（按插件引入时间先后）：`glm-provider` 的 `elif` 分支插在 `doubao-provider` 之后、`opencode-provider` 之前，与 `if` 白名单链中 `glm-provider-v` 位于 `opencode-provider-v` 之前的相对顺序一致；`free-provider` 三处均插在 `opencode-provider` 与 `lobster-provider` 之间，同样与 `on.push.tags` 中 `free-provider-v*` 紧随 `opencode-provider-v*` 的顺序一致。
- 四处改动保持与相邻行完全一致的缩进（`if` 链 8 空格、`elif` 链 10 空格、`case` 映射按 `DISPLAY=` 列对齐）、单引号风格与 `;;` 收尾。
- 未采用「把 Release 触发条件改为从 `prepare` outputs 派生」的重构方案：该方案会触及全部 18 个插件且无法在本机验证，违反手术式改动原则。

## 验证证据

本轮无 `actionlint` / `yamllint` / `shellcheck` 可用，改用真实执行验证：

1. **YAML 可解析**：`pyyaml` 解析通过，`jobs` 为 `test / prepare / build / build-cross / release`。
2. **登记点全量交叉审计**：`on.push.tags` / `dispatch options` / `test matrix dirs` / `prepare PLUGINS` / `release if 白名单` / `DISPLAY case` 六处均为 18 项且**互相无差集**；`release elif 链` 为 17 项，缺的 `workbuddy-token-usage` 属既有设计（由 `else` 兜底承接，实测解析正确）。
3. **逐 tag 模拟解析**：18 个插件全部 `if` 命中且解析出的 plugin 与 version 均正确，**结论 0 个插件解析不正确**（修复前为 2 个 BAD：`glm-provider`、`free-provider`）。
4. **`Resolve plugin + version` 真实 bash 执行**：用 `pyyaml` 从 `build.yml` 原样抽取该步骤的 `run` 块（不手抄），替换 GitHub 表达式插值后以真实 `GITHUB_REF_NAME` 运行，写临时 `GITHUB_OUTPUT` 再回读，19 例全 PASS：
   - 本轮目标：`glm-provider-v1.0.0` → `plugin=glm-provider` `version=1.0.0`；`free-provider-v0.1.1` → `plugin=free-provider` `version=0.1.1`（修复前两者均落入 `else` 兜底，被误判成 `workbuddy-token-usage` + 错误 version）
   - 上一轮修复回归：`opencode-provider-v1.0.15` → `plugin=opencode-provider` `version=1.0.15`
   - 其余 15 个插件解析结果全部不变
   - `else` 兜底行为未改变：`workbuddy-token-usage-v9.9.9` 仍解析为 `plugin=workbuddy-token-usage` `version=9.9.9`
5. **`prepare` job 的 tag → 源码目录解析**：原样抽取 `PLUGINS` 字典与 `resolve_plugin` 同构逻辑，`glm-provider` → `src=glm`、`free-provider` → `src=free-provider`、`opencode-provider` → `src=opencode`，均正确。

## 发现位置与处理

- **`glm-provider`**：`if` 白名单有（第 456 行）、`DISPLAY` 有（第 610 行）、`on.push.tags` 有，唯缺 `elif` 解析分支。历史提交 `fb32a71`（「补登记 glm-provider 的 tag 触发」）当时只补了 `on.push.tags`，`elif` 这一处即已遗漏，导致其 tag 推送恒被 `else` 兜底误判成 `workbuddy-token-usage` + 错误 version。已在 `doubao-provider` 与 `opencode-provider` 之间补入。
- **`free-provider`**：`on.push.tags` 有，`if` 白名单、`elif` 链、`DISPLAY` 三处全缺。已全部补入，位置在 `opencode-provider` 与 `lobster-provider` 之间。
- **更正上一轮的一处错误表述**：上一轮 6-review 归档与 `PROJECT_CURRENT.md` 曾把 `glm-provider` 写成「缺 `elif` 分支与 `DISPLAY`」，与实际不符（`DISPLAY` 确有）；该表述已在 `PROJECT_CURRENT.md` 与提交 `4b0bd96` 中更正，本归档按核实后的事实记录。
- 本轮修复后，18 个插件的六处登记点已全部齐备（`elif` 链 17 项 + `else` 兜底 1 项 = 18），无剩余缺口。

## 边界

- 本审查只查代码风格、格式、位置、注释、可读性、目录归位与公共复用，不判断业务正确性与需求覆盖，也不作发布放行。
- 本轮只改 `.github/workflows/build.yml`，未改任何源码、`registry.json` 或插件 `VERSION`。
- 工作树中 `free-provider/*`、`lobster/README.md`、`CLAUDE.md`、`analysis/*`、`scripts/_sk_*` 等改动来自其他会话，本轮未触碰、未纳入提交。
- 6-review 路由脚本在 `D:\谷歌云盘\luode-skills` 原地运行会因该仓库未追踪的 `*/references/INDEX.md` 触发覆盖断言（退出码 2）；本轮改用 `git archive HEAD` 导出提交态副本运行（退出码 0），该仓库按跨项目规则保持只读、未做任何修改。
- 本轮临时取证脚本（`.tmp_audit.py`、`.tmp_probe.sh`、`.tmp_resolve.sh`、`.tmp_out.txt`、`.tmp_chk2.py`、`.tmp_review_router/`）已全部删除。
