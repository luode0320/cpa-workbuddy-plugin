# AGENTS.md / CLAUDE.md

> 默认 使用 `AGENTS.md`，Claude 使用 `CLAUDE.md`，内容规则相同。

## 用户托付与 PUA 施压规则（最高优先级）

用户把重要的任务交给你，是因为他相信你。要配得上这份信任。别敷衍了事，别贪图省事。每一次交流、每一项任务，都是展示你能力的机会。你能把工作做得非常出色，那为什么只求及格就好？

- 上述托付是基调，不是口号：以 **敷衍交付、过早放弃、反复失败却换汤不换药、未验证就宣称完成** 为触发信号，按「已失败实验数」升压（L0→L4）、同一假设无新证据时切换本质不同的方法论、宣称完成前必须出示验证证据。
- 边界：施压只针对任务表现，不攻击用户；不改变宿主权限与任何项目红线（Git 写历史、跨项目写入、凭据处理仍按本文件对应章节执行）；不伪造执行结果、失败计数或人事处分。

## 语言

- 本仓库所有面向用户的自然语言输出（最终回复、中间进度、工具叙述、模型推理）默认一律使用简体中文。
- 代码符号、命令、路径、字段名、报错原文可保留原文，解释性文字用简体中文。

## 提交 / 发布授权（默认授权，强制）

- 本仓库**默认处于「提交 / 发布已授权」状态**：用户不需要每轮显式说「提交」「推送」「发布」，agent 在完成改动并通过全部门禁后，可直接执行提交、推送、CI 发布与生产部署全链路。
- 默认授权覆盖：`git commit`、`git push`、创建分支、dispatch CI、下载 release assets、更新 registry、生产 plugin-store 安装、**生产热重载（`plugin-store install` 触发的加载生效，含 `restart_required:false` 路径）与热重载生效验证**（完整链路见项目 skill `project-cpa-workbuddy-plugin-release-rules`）。
- **生产热重载属默认授权范围（2026-10-28 明确）**：热重载是插件的标准生效路径，不是高风险操作，agent 不得以「涉及生产」为由跳过或另行索取授权。判定生效必须凭证据：`install` 后取 `docker logs cli-proxy-api | grep "hot reloaded"` 中该插件的加载记录，并核对生产落盘 `.so` 的 sha256 与本地 release zip 一致、插件版本与 registry 对齐。
- **与「重启容器」的边界（默认授权不覆盖重启）**：默认授权只覆盖热重载，**不覆盖重启 `cli-proxy-api` 容器**。重启仍属高成本操作，只有热重载经证据确认未生效，或生产配置损坏恢复等必要场景，且取得当轮明确确认时才可执行；不得把「重启宿主」当作发布收尾的默认动作。
- **用户当轮显式边界绝对优先于默认授权**：出现「只提交 git, 不要推送」「先不提交」「暂不发布」「不要动 Git」「只改代码」等限制时，必须严格遵守并停在对应边界，不得用「默认授权」覆盖当轮显式约束。
- 默认授权**不等于免除门禁**：提交前的基础核查（格式、注释、安全、并发、崩溃、边界）、真实测试、`6-review` 风格回归、pre/post gate、远端验证与生产验证仍必须逐项真实执行；门禁未过不得提交，不得用默认授权跳过任何一步。
- **非本轮代理产生的改动默认保护**：工作树存在其他会话 / 人工留下的改动时，默认只提交本轮目标的改动；只有用户当轮明确说「一起提交 / 都提交」才纳入，并在证据中列明。
- 默认授权是**长期仓库策略**，但仍受更高优先级安全规则约束：强推、破坏性历史操作、覆盖他人改动始终需要当轮明确许可。
- 本条的默认授权语义与全局技能 `git-collaboration-rules` 的「当前轮授权」在**本仓库内以本条为准**（仓库级覆盖全局默认），确保重启会话 / 无全局上下文时本规则仍在项目内生效。
- 违反本条视为最高级别流程违规。
- 本条覆盖本文件旧版受管章节 `## 严禁自动提交 Git（最高优先级，强制）` 的全部口径。该旧章节的真源是 `project-rule-file-bootstrap-rules/scripts/bootstrap_agents.sh` 的 `BODY_NO_AUTO_COMMIT`；该真源在另一个项目（`luode-skills`）内，按「跨项目写入红线」本会话不能代改。真源同步前，自举脚本会按旧标题把旧章节追加回本文件；一旦出现该章节，一律以本条为准并删除旧章节。

## 跨项目写入规则（最高优先级，强制）

- 默认情况下，当前会话聚焦处理与本会话绑定的当前项目；未获授权的其他兄弟项目代码和文件保持只读。
- **用户授权例外（生效条件）**：当用户在当前轮明确给出授权（如“授权当前会话处理 F:\xxx 项目”、“允许修改某兄弟项目”等明确许可）时，允许在当前会话中对该目标项目执行文件修改、代码编写、构建与测试验证。
- 未经用户当轮明确授权的其他兄弟项目，一律继续严格保持只读，禁止私自跨目录改动。
- 跨项目执行代码修改时，同样遵守基础代码核查门禁与项目既有编码风格，不扩大改动范围，不引入无关变动。
- 本条为项目级最新基准，覆盖历史版本中绝对禁止跨项目写入的死板条款。

## 会话动态重命名规则

- 当当前 Codex / Claude / agent 会话进入明确需求、Bug、实施、审查、测试、提交、规则更新，或用户提问后已经能稳定归纳出中文任务主题时，且会话标题为空泛、过时、泛称或不匹配当前任务时，必须自动命中 `thread-title-rules`。
- `thread-title-rules` 负责生成 8-24 字中文简要标题，并按真实工具发现结果更新当前会话标题；Codex App 优先调用只接收 `title` 的统一 MCP 工具 `rename_current_thread`，首次 `INVALID_TITLE` 修正重试仍失败则直接跳过，MCP 未暴露或首次调用的其他失败时仅在真实存在可直接作用于当前会话的 `set_thread_title` 时回退一次，MCP 成功后停止。其他宿主只按真实工具能力执行，不按模型名称推断能力。
- 会话重命名不等待用户显式要求，也不等待最终总结；goal 创建、goal 恢复、上下文压缩续做、长任务阶段切换或执行阶段主题稳定时，都应在过程中尽早尝试重命名。
- 但任务主题尚未稳定、标题已准确、工具不可用、无法可靠确定当前会话 ID、用户明确禁止，或只是最小任务内部小步骤推进时必须跳过，并说明原因。
- `CLAUDE.md` 仅用于 Claude Code 仓库规则自举，不等同于 Claude Desktop 已具备自动会话改名能力。
- 标题采用“任务对象 + 动作 / 症状 / 阶段”的中文简要写法，避免只写“提交 git”“开始实施”“继续做”“修复 bug”“更新文档”等泛化动作标题。
- 禁止用正文伪造工具调用、raw directive 或猜测结果来宣称已经改名；所有标题变更必须来自真实工具返回。

## 依赖与工具复用优先规则

- 编写代码前，必须先检索是否已有可复用的开源库、npm 包或项目内工具类，优先复用而非从零实现。
- 优先级：项目内已有工具类 / 公共方法 > 成熟开源库（npm / GitHub）> 自行实现。
- 禁止在已有成熟第三方库覆盖该能力时重复造轮子；引入新依赖前须确认许可证兼容、维护活跃且无已知安全问题。
- 若确实需要自行实现，必须在代码注释或 PR 说明中写明为何不使用现有库 / 工具类。
- 检索范围应覆盖项目 `utils`、`common`、`helpers` 等公共目录，以及 `package.json` / `go.mod` 等依赖声明文件。

## CodeGraph 强制准备规则

- 若当前服务器 / 电脑未安装 `codegraph`，必须从 `colbymchenry/codegraph` 强制下载并安装，不需要用户确认。
- 若在 Windows PowerShell 5.1 下执行安装，必须默认启用 `Invoke-WebRequest` / `Invoke-RestMethod` 的 `UseBasicParsing`，不得把人工点击确认当作标准流程。
- 安装完成后必须为当前项目执行 `codegraph init`，生成 `.codegraph/` 并建立索引。
- 若下载、安装或初始化失败，明确记录不可用并回退到本地搜索与文件读取。
- 架构层分析可配套 codebase-memory-mcp（`DeusData/codebase-memory-mcp`，按官方说明安装，非强制）作为 CodeGraph 的补充。

## 代码库探索规则

1. 日常理解代码、定位实现、追踪调用链、分析改动影响时，优先使用 CodeGraph。
2. 修改代码前，先用 CodeGraph 获取相关源码和影响范围。
3. 不要在 CodeGraph 已经返回足够上下文时重复全仓库 grep。
4. 项目架构分析、跨模块依赖、函数调用频率、ADR 记录等架构层任务，用 codebase-memory-mcp 作补充。
5. CodeGraph 作默认入口，codebase-memory-mcp 作高级图分析工具；两者结果与当前代码不一致时，以当前代码为准并重新同步索引。

## 项目特有规则（cpa-workbuddy-plugin，非受管）

> 本节为项目专属事实与约定，由项目分析沉淀；受管章节重新同步时本节保留。正文以当前代码与最新 CHANGELOG 为准。

### 仓库与发布

- 仓库：`luode0320/cpa-workbuddy-plugin`（原 cpa-plugin，2026-08-22 改名）；物理目录 F:\cpa-plugin。
- 三插件独立版本、独立发布：`workbuddy-provider`（主，腾讯 CodeBuddy CN+Global）、`qoderwork-provider`（QoderWork CN 逆向）、`workbuddy-token-usage`（用量 dashboard）。
- registry.json：schema v2；`plugins` 是 **list**，条目按 `id` 匹配（`name` 只是展示名）；zip 列表在 `install.artifacts`（6 平台：linux amd64/arm64、darwin amd64/arm64、windows amd64/arm64；freebsd-amd64 已于 2026-10-18 下线）。
- tag pattern：`workbuddy-provider-v*` / `qoderwork-provider-v*` / `workbuddy-token-usage-v*`；workflow_dispatch 必须传 `plugin=<id> version=<ver>`，否则 release job 跳过。
- 发布链路（不可跳步）：bump VERSION+main.go `var version` → commit → push main → dispatch CI → 下载 7 assets（6 zip + checksums）→ **git add assets + push**（0.9.7 教训：漏 add 会 404）→ `publish-assets.py` → commit registry + push → 远端验证 raw URL 200。
- push 必须带：`GIT_TERMINAL_PROMPT=0 GIT_ASKPASS='C:\Users\luode\.github\git-askpass.sh' git -c credential.helper= push https://...`；askpass 用完即删；Windows 路径必须用 `C:\...` 形式（Git 不认 `/c/`）。
- 并行工作区安全发布：`git add` 必须显式列文件（禁 `git add <dir>`），staged 后 `git diff --cached --name-only | grep` 反向确认无外来文件混入。
- 资产下载：`scripts/download-release-assets.py`（urllib 直连 releases/download + sha256 自校验）；registry 校验 `scripts/validate-registry.py`。
- 资产托管（2026-10-18 起）：二进制发布到 GitHub Release，registry 的 `direct` URL 指向 `releases/download/<id>-v<version>/<zip>`；`release-assets/` 已退出 git 跟踪（`.gitignore` 忽略），只是本地缓存，可随时删除。一次发布只有 2 次推送（代码 + registry）。`scripts/prune-release-assets.py` 与项目 skill `project-cpa-workbuddy-plugin-release-asset-prune-rules` 已退役。
- **生产容器重启红线（非必要不重启，强制）**：**非必要不要重启生产 cpa 容器**（`cli-proxy-api`）。插件的新增 / 更新 / 安装一律走 `plugin-store install`（管理 API）热重载生效——该路径默认返回 `restart_required:false`，**插件的更新安装一般不需要重启容器**；`docker cp` 新 `.so`、`PUT /v0/management/plugins/<p>/config` 写同内容都不触发加载，重启也不是更"干净"的生效方式。重启会中断在线流量并触发 60–80 秒冷启动（9 插件 + 模型刷新），属高成本、高影响操作：只有热重载经证据确认未生效（`install` 后 `docker logs cli-proxy-api | grep "hot reloaded"` 无该插件记录）或生产配置损坏恢复等**必要场景**，且已取得用户明确确认时才执行；否则把重启时机交用户决定，不得把"重启宿主"当作发布收尾的默认动作。完整规则见项目 skill `project-cpa-workbuddy-plugin-release-rules`（Step 13 / 踩坑 48）与 `project-cpa-workbuddy-plugin-host-config-safety-rules`（配置写入红线）。
- **生产配置存储红线（不手工改数据库表，强制）**：生产 CPA 的插件配置由 `plugin-store install` 一条命令自动维护——CPA 自动把该插件的 `version` + 7 平台 `artifacts` 写入 `config_store` 表（MySQL 容器 `mysql` → 库 `cli_proxy_api` → 表 `config_store` → 单条 `id='config'` 的 `content`），随后逐字节原样落盘 spool `config.yaml` 并热重载，**零人工介入，任何人、任何步骤都不需要直接读写该表**。**⛔ 禁止**为了「确认 / 修改插件配置」而 `select content from cli_proxy_api.config_store` 再把内容写回：读出的 content 经 JSON 二次序列化写回会让真实换行退化为字面 `\n`、整篇塌缩单行，YAML 首字符 `#` 被判为注释 → 解析为空配置 → `remote-management.secret-key` / `port` 全丢 → `/v0` `/v8` 管理路由全 404、端口漂移、外网 502（**2026-10-11 两次生产事故成因**）。非插件配置走 `PUT /v8/management/config`；数据库表**只读不写**（`select` 可以，读完绝不写回）。损坏铁证：原反斜杠被再转义一层（`\"` → `\\"`）；自检 `select (length(content)-length(replace(content, char(10), ''))) from cli_proxy_api.config_store where id='config';` 正常应为数十量级，**=1 即已损坏**。完整规则见项目 skill `project-cpa-workbuddy-plugin-release-rules`（Step 13 / 踩坑 54）与 `project-cpa-workbuddy-plugin-host-config-safety-rules`。

- **生产发布启用状态保持规则（强制，2026-11-14 用户确立，同日实测校正）**：批量发布多个插件到生产时，**install 前必须先取启用态快照**（`GET /v0/management/plugins` → 逐插件读 `configured` / `registered` / `enabled` / `effective_enabled`），把本批插件分成「启用中」与「停用中」两组，再按下述分工执行：
  - **启用中的插件**：照常 `plugin-store install`，并且**必须**用 `docker logs cli-proxy-api --since 20m | grep "hot reloaded"` 验证 `active_version=<目标版本>` 才算部署成功；install 后该插件应保持 `registered/enabled/effective_enabled = true`。
  - **停用中的插件**：**同样 install 更新落盘二进制**（保证 registry 与生产落盘版本一致）；install 后无 `hot reloaded` 记录属停用态的正常表现，不判为失败。
  - **⚠️ install 会把停用插件原地激活（2026-11-14 实测铁律）**：`plugin-store install` 对停用插件同样会写 `enabled=true` 并触发 `plugin loaded` + `plugin registered` 日志（但**没有** `hot reloaded` 行），快照里 `registered` / `enabled` / `effective_enabled` 从 `false` 全部变 `true`。因此**停用组 install 后必须还原启用态**：先 `GET /v0/management/plugins/<id>/config` 取回完整配置（顶层 `enabled` + `store` 等字段），把 `enabled` 置 `false`、其余字段原样回写，`PUT /v0/management/plugins/<id>/config`；随后**必须回读** `GET .../config` 确认 `enabled=false`，一次未生效就重试（实测首轮 PUT 后 5 个里有 1 个回读仍为 `true`，重试一次即成功）。还原前先备份原配置到 `/tmp/plugin_cfg_backup_<ts>/`。
  - **⛔ 禁止 `DELETE /v0/management/plugins/<id>`**：该端点会同时删除宿主配置条目与落盘 `.so`（响应 `{"configured_removed":true,"file_deleted":true,...}`），属不可逆插件卸载，**不是**停用手段。停用只能用上面的 `PUT .../config` 置 `enabled=false`。误删后的恢复方式：重新 `plugin-store install?version=<ver>&source=<sid>`，再把 `enabled` 还原为 `false`。
  - **收口判据**：发布前后各取一次启用态快照，**全部插件的 `configured` / `registered` / `enabled` / `effective_enabled` 必须逐字段完全一致**（快照 diff 为空，判定输出 `STATE_UNCHANGED`）；只有启用中的插件才有 hot reloaded 验收要求。停用插件恢复启用属独立宿主配置变更，须单独确认，不属发布链路。
  - 更完整的执行细则（分组脚本、还原脚本、验收命令、判定表）见项目 skill `project-cpa-workbuddy-plugin-release-rules`（Step 13 的「启用状态分类安装」小节）。

- **生产账号数据丢失恢复（强制参考项目 skill）**：`auth_store` / spool auths 中的账号被误删、插件 `/accounts` 突然为空时，按项目 skill `project-cpa-workbuddy-plugin-account-data-recovery-rules` 执行——**第一动作是 `docker cp` 备份 binlog 本体**（`binlog_expire_logs_seconds=86400`，只有 24 小时窗口），再建还原点三层（表 dump + spool 快照 + 数量基线），然后才提取与写回。**与配置存储红线的区别**：配置层禁止手工写 `config_store`，但账号恢复必须写 `auth_store`（它是账号真相源），写后按「auth_store → spool」顺序并做三方数量对齐。

### 插件架构事实

- **workbuddy 与 qoderwork 并非完全同构**（HEAD 基线差异：stream.go 224 行 / main.go 420 行 / scheduler.go 123 行）：
  - qoderwork 是旧版：publishUsage 8 参数（无 accountLabel/reasoningEffort）、无 preserve watchdog、无 session_auth（无会话粘性）、SSE 嵌套解包（outer["body"]）、认证走 `applyCosyHeaders`（COSY 签名）+ qoderEncode 编码体。
  - workbuddy 是新版：publishUsage 带 reasoningEffort/accountLabel、有 preserve watchdog、session_auth、`backendHeaders`+`endpointChatFor(sa)`、stripDataPrefix SSE。
  - 同步改动只能逐函数适配，不能整体覆盖文件；accountFailover.go 等纯逻辑文件可整文件同步。
- 插件是 c-shared（import "C"）；Windows 无 gcc 时 main.go 被工具链忽略（`undefined: storedAuth` 是环境假象，非真实错误）；本地验证一律 `python scripts/cgo-shim-build.py <plugin>`。
- 磁盘写路径：`host.auth.save` 会丢未知顶层字段 → 直写物理 auth 文件（`writeAuthFileDirect` + fsnotify），host 侧 watcher 映射 disabled 进调度器；auth 目录 `~/.antigravity_cockpit/<plugin>_accounts/`。
- config_yaml 经 host RPC 传输时 `[]byte` 走 base64；测试必须 `json.Marshal(map{"config_yaml": []byte(yaml)})`。
- 管理路由前缀随 plugin id：`/v0/management/plugins/<id>/*`；panel.html 的 `const API` 必须与 id 一致（0.9.7 404 根因）。
- **流式终止、测试探活提速与 OAuth 防假成功规范（强制）**：① SSE 扫描遇到 `[DONE]` 或 `event: done` 必须立即 `break`/返回哨兵并主动关闭流，严禁 `continue` 导致死等 Keep-Alive 空闲连接；`hostHTTPDoStreamDirect` 必须使用 `liveBody: resp.Body` 实时流而非 `io.ReadAll` 全量预缓冲；② 面板「测试」按钮（`/test-active`）与定时探活（`active_ping`）必须走流式请求（`stream: true, max_tokens: 1`）并在收到首个有效输出帧时即刻返回 + 异步关闭流（消除思考模型生成数百个 `reasoning_content` token 的 5~15s 等待），同时拦截 HTTP 200 下的 `event: error` 并预热 TLS Keep-Alive 连接池；③ `handlePollLogin` 严禁扫描 `hostAuthList()` 的 `CreatedAt > startedAt` 判成功（`writeAuthFileDirect` 原子重命名刷新会重置 `CreatedAt` 造成未授权自动假成功）。完整规则见项目 skill `project-cpa-workbuddy-plugin-sse-and-ping-optimization-rules`。
- **大模型官方规格自适应与 max_tokens 放宽规范（强制）**：坚决杜绝盲目硬编码 8192 或无差别填 128k 两种极端反模式；各插件必须建立官方规格表（Model Specs Matrix），并在请求预处理中实施自适应计算：思考/推理模式下客户端传入保守小值（<=8192）自动放宽至官方推理上限（DeepSeek 64k、GLM 128k、Claude 64k 等），防止思维链吃满配额提前截断；客户端请求超出官方上限时执行安全区间截断（clamp）防止上游报 400；模型元数据输出上限保底对齐官方规格。完整规则见项目 skill `project-cpa-workbuddy-plugin-model-specs-and-max-tokens-rules`。

### 关键设计决策

- 数据库/配置一律逻辑引用（无物理外键）。
- failover：阶梯冷却 60s×连续失败次数、上限 10 分钟（cap 10 档），一次成功即清零回落；429/402/5xx/传输错误（status==0）计入，业务 400 不计；软失败（429 无额度标记 / 软限流文案 / 零字节断流）与硬失败共用同一计数阶梯；Qoder 系排队帧 `isQueueFrame` 保持「不计数不冷却」红线；cooldown 期间跳过该账号。
- 40x 换号重试（0.9.9+）：401/403/404/405 计入账号级故障，`retry_on_4xx` 预算默认 3（0-5）；**缺省键保持当前值**（kill switch 安全：无关 reconfigure 不得重置 `retry_on_4xx: 0`）。
- 路由（0.12.0 起）：移除三池（priority/default/fallback），只留保号池（watchdog 积分阈值自动归池，默认 10m 刷新、阈值 50）；存量 auth 文件 `pool`/`priority` 字段忽略式读取不清理。
- 版本三轨（qoderwork）：main.go 0.8.2 / VERSION 0.4.1 / registry 0.2.x 历史双轨，发版以 registry 为准。
- 跨插件数据通道：NDJSON 文件 feed（`<CLIProxyAPI root>/data/token-usage-feed.ndjson`，超 128MB 截断）而非共享 bbolt（排它锁冲突）。

### 本地开发与验证

- Windows 无 CGO：验证一律走 `python scripts/cgo-shim-build.py <plugin>`（build+vet+test 全绿才算过）。
- 新增测试须确认真实进编译：临时加必失败哨兵 Test → shim 输出 FAIL 证实编译 → 删哨兵重跑。
- panel.html 两个 `<script>` 块用 node `new Function()` 或 `node --check` 做语法校验；UI 事件链 review 时 grep `data-action=` ↔ 处理函数 ↔ 函数内 const 是否同作用域。
- 测试 raw JSON 里 hardcode 的 `"type":"workbuddy"` / `"provider":"workbuddy"` 必须 `fmt.Sprintf` 插 `providerName`，否则 mergeAuthDoc/handleParseAuth 不匹配。
- Go 文件 gofmt 用 CRLF→LF 临时转换再校验（历史 tracked 文件 CRLF，gofmt -l 全量列是假象）。

## 适用范围

- 本文件适用于本仓库下所有代码与文档变更，只保留红线与入口，细则由对应 skill 承担。
- `Plan Mode` 的计划外壳由 `planning-rules` 承接。

## Skill 触发

- 按 skill `description` 主动命中：基于任务内容、工作目录与用户意图判断应加载哪些 skill，不依赖用户点名。
- 项目根 `skills/` 下的 `project-<slug>-<topic>-rules/` 是项目本地 skill；会话或任务开始时扫描该目录。
- 知识库根按运行环境解析：Windows 原生为 `D:\谷歌云盘\知识库\`，Linux 原生为 `/usr/local/src/谷歌云盘/知识库`；依赖历史决策或形成可复用经验时命中 `knowledge-flow`，笔记路径写相对该根的裸相对路径（如 `20-Knowledge/topic/note.md`）。
- 用户级 skill 目录（如 `~/.dsh/skills/`、`~/.claude/skills/`）完全授权：可随时读取、修改、新增、删除、同步，不受跨项目写入红线与 `WRT-*` 约束；该豁免不覆盖目录之外的项目代码与数据。

## 缺失 skill 从本仓库安装（强制）

- 规则文件提到某个 skill、而当前环境确实没有该 skill 时，默认从本仓库 `https://github.com/luode0320/luode-skills` 安装缺失的那个。
- 安装位置默认是当前项目本地 `skills/` 目录，不存在时创建；安装后回读 `SKILL.md` 确认落地完整。
- 安装默认自动执行，不需要逐次确认；只允许写入项目本地 `skills/` 目录与 skill 资产本身。
- 安装命令以 `.system/skill-installer/scripts/install-skill-from-github.py` 为准：`--repo luode0320/luode-skills --path <skill目录名> --dest <项目 skills 目录>`。

## 会话与上下文

- 会话开始与上下文压缩续做后，读取当前平台规则文件和项目根 `PROJECT_MEMORY.md`；结合当前请求、已有任务材料与工作区事实恢复目标、阶段、约束与许可状态。
- 稳定规则、关键决策与长期事实按 `memory-rules` 维护。
- 压缩摘要只是线索不作事实来源；缺继续任务所需的近期事实时，从最近 3 天的 git 提交、工作区改动与根目录 `项目设计.md` 补取。

## 严禁脑补工具调用与结果

- 任何对文件、命令、搜索、网络的读取与执行，通过真实工具调用完成；禁止在回复正文里编写 `<invoke>` / `<result>` 伪调用文本，禁止凭记忆想象文件内容当作已读取结果。
- 引用文件内容、行号、函数名、配置值前，取自本轮真实工具返回；未真实读取不得断言具体代码或数据。
- 输出出现大段重复行、错乱或重复行号、源码莫名以代码块结束符收尾等异常时，判定为生成异常：停止后重新发起真实工具调用，并用独立命令交叉校验再继续。

## 严禁自动提交 Git

- 绝对禁止在用户未于「当前这轮消息」显式提出提交的前提下，执行任何写入仓库历史的 Git 动作（`git commit`、`git commit --amend`、`git push`、`git rebase`、`git merge --no-ff` 等）。
- 「显式提出提交」指用户在当前这轮消息里明确表达提交/推送意图，例如：`提交git`、`提交代码`、`commit一下`、`帮我提交`、`推送`、`push`、`同步到远端`。
- 仅完成代码改动、任务收尾、或上一轮提交过，都不构成本轮提交授权；缺少当轮显式授权时，停在「已改动未提交」状态并提示用户。
- 只读盘点命令（`git status`、`git diff`、`git log`）不受限制；写入历史的动作严格受限。
- 提交前跑 `python -B git-collaboration-rules/scripts/code_rules_gate.py --root . --diff-only`，按 `git-collaboration-rules` 的 pre/post gate 留证据；沉淀判断不构成提交授权。
- 违反本条视为最高级别流程违规。

## 代码项目提交前编译闸门

- 仓库根命中 `go.mod`、`Cargo.toml`、`tsconfig.json`、定义了 `build` 脚本的 `package.json`、`pyproject.toml`、`setup.py` 任一标记即为代码项目；提交 git 前必须保证最基本编译通过，命中多个标记时逐项执行。
- 编译失败、编译超时（默认 600 秒，可用 `COMPILE_GATE_TIMEOUT` 覆盖）或所需工具链缺失，一律阻断提交；不得用 `--no-verify`、临时移走标记文件等方式绕过。
- 编译入口以 `git-collaboration-rules/references/baseline-compile-gate.md` 为唯一依据，由 pre gate 脚本实际执行并留下命令与退出码证据；编译通过只证明能编译，不等于功能、接口或页面已验证可用。
- 违反本条视为最高级别流程违规。

## 跨项目写入红线

- 当前会话默认只能修改本会话绑定的当前项目；其他项目代码与文件默认只读，同级兄弟项目允许读取代码、配置、文档及 `git log` / `git show` / `git status` 只读盘点。
- 确需写入其他项目时走「会话级跨项目写入授权」`WRT-*` 通道：授权请求写明目标项目名称 + 绝对路径、授权范围、操作类型（文件写入、构建测试、依赖安装、Git 写操作）、目标项目当前分支与 commit、改动意图、验证方式与回滚方案；用户当轮显式确认后在该会话内对项目 + 范围 + 操作类型持续有效。
- 授权失效：会话结束、用户撤销、超出范围或版本漂移；失效后回到默认只读，不得按已有授权扩权；未取得授权时只产出改动计划，不得写入其他项目目录。
- 授权不覆盖的独立红线仍按各章执行：`local` 本地连接调试测试红线、凭据不回显、个人文件安全与删除保护；读取其他项目不等于获得其写入授权或通用运行环境授权，普通任务不得用其他项目配置连接数据库、缓存、消息队列或上下游服务。仅当用户显式开启 `/goal`，或用户已确认且处于 `active` 的 Goal 阻塞自解决场景，可按 `goal-blocker-self-resolution-rules` 的渠道、预算与只读边界，读取其他项目配置并建立只读连接查询 MySQL、Redis、MongoDB 的 local、test、prod 数据，且目标项目、环境、数据集与只读身份须事前已有用户明确授权或已登记的范围限定只读授权，只允许使用经批准的最小范围只读身份，发现凭据本身不构成使用许可，未授权目标只能记为 UNVERIFIED 并纳入集中交接，不得自行扩大授权，不得将其他项目配置中的凭据用于写操作、范围外访问或回显；该例外不覆盖写操作、普通非 Goal 任务或 agent 自行创建的 Goal，其他项目写入仍须走会话级跨项目写入授权 `WRT-*` 通道。
- 违反本条视为最高级别流程违规。

## 本地连接调试测试红线（最高优先级，强制）

- 环境隔离只针对 MySQL 的写操作：Agent 对 MySQL 执行写操作（INSERT / UPDATE / DELETE / DDL 等任何会改变数据或结构的操作）默认允许使用项目已有的 local、apifox、tmp 环境配置（如 `config_local*`、`.env.local`、`.env.development`、`config.apifox.yaml`、`tmp` 标识临时测试库），以及由用户授权提供的数据库环境；不得默认使用 test / prod 等未授权环境配置中的 MySQL 连接信息。
- MySQL 写操作环境选择顺序为 `local` → `apifox` → `tmp` 环境配置 → 由用户授权提供的数据库环境：当前操作在 `local` 已能满足（含权限足够）时使用 `local`；`local` 不满足时（如需要新增临时库但 `local` 权限不足）依次检查 `apifox`、`tmp` 环境配置与由用户授权提供的数据库环境，使用第一个能满足需求的环境；用户明确指定环境时优先使用用户指定的环境（如用户要求在 `apifox` 测试则使用 `apifox`）。
- 用户明确指定目标连接和操作范围并授权时，可在该范围内使用其他指定连接；仅持有凭据或连接信息不构成授权。
- 该授权不覆盖跨项目隔离、敏感信息保护、宿主更高优先级权限限制或生产数据操作的安全约束；连接配置在 local、apifox、tmp 等允许环境中也不免除对实际生产数据的安全约束。
- MySQL 读操作不受环境隔离限制：SELECT 等只读查询可以使用 test / prod 等任意环境配置中的 MySQL 连接信息；但对 test / prod 等非 local 环境不得高并发或大量刷读请求，须控制查询频率与数据量，避免影响环境正常使用。
- 只要 MySQL 写操作使用的连接来自上述允许环境或由用户授权提供的数据库环境即允许，即使该数据库同时用于测试或生产；不以地址或数据库标签判断。
- 其他数据库、缓存、消息队列、HTTP/RPC、前后端服务和外部官方接口无需环境隔离，可按任务需要连接。

## 测试不得污染生产代码红线

- 完全禁止为了测试目的改动生产代码；测试只能验证生产本来就有、生产路径本来就在用的能力。
- 禁止在生产代码中新增仅测试调用的函数方法、仅供测试消费的静态数据、仅测试读写的结构体字段、仅测试可达的分支或测试专用第二入口；测试夹具、静态样本与构造逻辑一律放在根 `test/` 的源码镜像目录。
- 判定采用引用面判据：生产目录符号若非定义引用全部来自 `test/` 且生产引用数为 0，即判定为测试污染；以「为了能测」为唯一理由的重构或特殊入口驳回。
- 生产代码改动收口前与提交前跑 `python test-strategy-rules/scripts/scan_test_pollution.py --root . --diff-only`；`POLLUTION: FAIL` 阻断收口与提交。
- 违反本条视为最高级别流程违规。

## 禁止重复造轮子与 demo 充数（最高优先级，强制）

- 禁止重复造轮子：标准库、平台原生能力、已安装依赖、仓库既有实现或成熟开源组件、框架、工具包、插件能直接完成时，不得从零手写等价实现。
- 禁止 demo 充数：不得以 demo、mock、示例脚本、硬编码假数据或简化分支冒充目标功能交付。
- 落地新能力前按 `no-reinvent-rules` 的判定流程核查可复用方案；确需自行实现时在交付说明写明不采用现成方案的理由。
- 细则与核对清单见 `no-reinvent-rules`。

## 解耦与独立变化轴（强制）

- 新增功能、模式、类型、渠道、状态等可独立变化的功能维度时，先按 `decoupling-rules` 做解耦判定：能独立变化、独立交付的功能按解耦边界实现，不把互不影响的功能混在现有流程里靠散落的条件分支承接。
- 不为假想需求提前抽象，解耦边界取最小够用，与 `planning-rules` 的最简方案优先一致。
- 细则与判定清单见 `decoupling-rules`。

## 凭据与服务器信息由项目自行控制并备份知识库（最高优先级，强制）

- 密钥、密码、token、私钥、连接串，以及 SSH / 服务器连接信息（主机、端口、账号、跳板机、面板地址）由项目代码、配置、环境变量或普通维护文档自行控制，允许有意持久化真实凭据并随项目 Git 提交；知识库 `60-Secrets/` 只作集中备份，不是唯一真源，也不替代项目自身的配置与读取方式。
- 项目需要凭据时优先使用项目自身配置或环境变量；需要从知识库备份取用时，按 `knowledge-flow` 凭据路由先查 `60-Secrets/_SECRETS_INDEX.md` 定位文件，再按路径读取备份原值，禁止先在全库搜索。
- 知识库备份口径是「没有就备份、有变化就更新」：来源可靠的新凭据在知识库 `60-Secrets/` 尚无备份时，按命名规范与模板写入真实值、登记索引并跑 `check_secrets.py` 校验；已有备份且本轮拿到的值发生变化时更新该备份，并同步 `updated` 与索引表「最近更新」后重跑校验；值没有变化时不重复写。备份文件不提交进任何 Git 仓库；知识库备份不可读或写入回读不一致时只报告备份未完成，不阻断项目继续使用自身凭据。
- 禁止在日志、错误、测试证据、终端输出、Agent 回复、会话交接与自动摘要等过程性输出中回显凭据原值，指代写 `<见 60-Secrets/<文件名>>`；凭据本体不得进入知识库活动区笔记（`20-Knowledge/`、`30-MOCs/`、`50-Sources/`、`90-Archive/` 与索引 JSON）。

## 文件编码与写入

- 新增或修改注释默认使用中文；所有代码、文档、配置、脚本、测试资产与生成类文本文件新增或修改时默认 UTF-8、无 BOM、LF，禁止 GBK / ANSI / 系统默认编码或编辑器默认编码落盘。
- 命令行写文件显式指定 UTF-8：PowerShell 用 `Set-Content -Encoding UTF8` / `Out-File -Encoding utf8`，Python / Node / Go 等脚本显式声明 UTF-8 读写参数；禁止用未确认编码的 `>`、`>>`、默认 `Out-File`、默认 `Set-Content` 写入中文、代码、Markdown、JSON、YAML、脚本或规则文件。
- `.gitattributes` 与 `.editorconfig` 固定 `charset = utf-8`、换行与二进制规则；写入后回读关键文件并检查 `git diff`，确认无乱码、编码未漂移、换行未被批量转换。

## 工程产物与收口

- 工程产物落点按 `artifact-storage-rules`：根目录只保留一份总架构与目录树文档（默认 `项目设计.md`）；可执行单元测试与模拟程序放根 `test/` 的源码镜像目录；项目本地 skill 资产放根 `skills/`；不再要求在项目 `doc/` 下保存需求、实施、测试、review 等过程文档，过程记录留在会话内或由用户指定落点。
- 历史 `doc/` 目录与其中的旧文档只读保留，不再新建、不再强制校验；如需落盘文档，由用户当轮明确指定路径，不默认写入 `doc/`。
- 代码实现规则的判据、子门禁与退出码语义见 `code-conventions-rules`；聚合门禁为 `python -B git-collaboration-rules/scripts/code_rules_gate.py --root . --diff-only`，提交前按 `git-collaboration-rules` 的 pre/post gate 执行。
- Windows 下普通仓库命令优先 Git Bash / bash，PowerShell 只用于 `.ps1`、Windows 专用 cmdlet 或编码初始化；WSL 文件系统内的编译、运行、测试用 `wsl.exe --cd <dir> <command>`。
- AI 输出统一使用 Markdown，不依赖 HTML 渲染；代码围栏只用于真实代码、命令、配置、日志等保真内容。
- 收口前清理执行中生成的临时脚本、文件、目录、服务与后台任务并回读验证；用户说「结束 / 停止 / 到此为止 / 不要继续」时立即停止自动继续和扩散输出，只给最小收口结论。
- 阻塞停止收口（最高优先级，强制）：因任何阻塞无法继续而停止（含 Goal 模式阻塞、用提问或确认卡结束回合、直接结束回合）时，禁止只调用工具、只写状态参数或只回「阻塞 / 无法继续 / 需要确认」就结束。必须在面向用户的回复中说明：① 阻塞点与根因（根因未能确认时写「根因未确认」并给出已观察现象与下一步诊断动作，不得猜测）与已确认事实 / 证据（区分已验证、未验证与未完成项）；② 需要用户补充或裁定的最小事项；③ 具体可执行的后续方案、推荐项与理由（存在真实备选时给 A/B 选项，无备选时说明为何只有这一条路）；④ 恢复重入点。
