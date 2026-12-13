# 项目历史事件

> 本文件追加关键历史事件并只保留最近 20 条（按日期倒序、新事件置顶、追加后自动裁剪）；普通启动默认不读取，只有历史追问、当前状态不足或真实卡点时才窄检索。

## 事件

- 2026-12-12：minimax 存量 OAuth 凭据 provider 名迁移（0.2.20 改名后「模型不见了」修复，已上线验证）**：
  - **需求**：用户报「改了id之后, 好像很多对不上了, 模型也不见了」，附面板截图：认证文件页 Minimax 分组仍有 4 个 `minimax-oauth-*.json` 凭据，但「排除模型 / 模型别名」两项均显示「尚未配置」，模型列表无任何 MiniMax OAuth 模型。
  - **根因（宿主 v8.1.17 源码实证）**：`internal/watcher/synthesizer/file.go` 的 `synthesizeFileAuths` 只按凭据文件 `metadata["type"]` 决定 provider 再调 `ParseAuths`；存量 4 个文件 `type` 仍是旧名 `minimax`，而插件标识符已改 `minimax-oauth`。热重载只对宿主内存已有 auth 对象重新注册 executor 与模型，**不重新解析磁盘文件**，于是 `internal/pluginhost/adapters.go` 的 `ModelsForAuth` 用 `normalizeProviderID(auth.Provider)` 匹配插件标识符不命中 → 不注册模型；`sdk/cliproxy/service_executors.go` 的候选 provider 判定同样不命中 → 推理返回 400 `unknown provider for model`。生产旁证：5 个账号中唯一 `type` 已是新名的 `minimax-oauth-kTnOvDgXmwm7ruf6.json` 能进插件，其余 4 个旧名账号全部缺席。
  - **修复**：新增 `minimax/internal/plugin/auth_migrate.go`，在 `handleLifecycle` 末尾后台把旧 provider 名凭据迁移到当前 `ProviderID`。只替换 `type` 一个字段，令牌/id/label/region/disabled 原样保留；走宿主 `host.auth.save` 回调（`saveAuthFile` → `buildAuthsFromFileData` 重新 `ParseAuths` → `upsertAuthRecordsForPath` 先 Remove 再 Register → `postAuthPersistHook` → `handleAuthUpdate`）重新注册模型与 executor，这是唯一不需重启容器就能让改名生效的正规通道。后台 goroutine 执行，避免宿主等待 `plugin.register` 返回时反向回调宿主持锁路径。幂等；不碰其他插件凭据、`runtime_only` 与无绝对路径条目；单文件损坏只记调试日志。
  - **验证（未重启容器）**：新增 4 用例（只改 type 其余不变 / 幂等 / 不越界 / 非法 JSON 跳过不中断）全 PASS，`go test ./...` 全绿。发布：提交 `052f6f8`（0.2.21），因 tag 重推期间被并发 run 取消导致 0.2.21 Release 资产为空，实际随 **0.2.22（`46dcbc3`，含本修复）** 上线；registry 已指向 0.2.22。
  - **生产证据**：`plugin hot reloaded plugin_id=minimax-provider active_version=0.2.22 retired_version=0.2.20`，`restarts=0`；宿主记录 5 次 `auth file changed (WRITE)`；5 个凭据文件 `type` 全部变为 `minimax-oauth`；`/v1/models` 出现 `minimax/MiniMax-M3` 与 `minimax/MiniMax-M3.1-Flash`；真实推理两模型均 **HTTP 200**（修复前 400）；`/v8/management/routing/model-definitions/minimax-oauth` 由 `unknown channel` 变 200；5 个账号 `inference=true`。
  - **边界**：原生 `openai-compatibility` 的 `name: "minimax"` 条目（`api.minimax.cn/v1`，付费 `sk-cp-…` Key，`alias: minimax` / `name: MiniMax-M4`）一字未改；本插件不实现付费 Key、不声明 `minimax` 标识符，不会抢占付费通道。
  - **文档**：`doc/5-tests/2026-12-12_210000_minimax存量凭据provider名迁移_测试记录.md`。
  - **遗留**：0.2.22 缺 `darwin_arm64` 资产（与 doubao 1.1.0 同属既有已知项，生产为 linux/amd64 不受影响）。

- 2026-12-12：minimax 面板「调用优先级」重写即归零（两处缺陷叠加，已修复发布中）：
  - **需求**：用户报「调用优先级好像没有持久化成功, 我们经常开到默认恢复为0。」附 minimax 面板截图。
  - **根因一（真丢）**：`minimax/internal/plugin/auth.go` 的 `authRecord` 是凭据文件持久化形状，却**没有建模 `priority`**。导入（`accountops.go:116`）、令牌续期（`oauth_refresh.go:277`）、登录首次落盘（`oauth.go:338`）、导出 zip（`accountops.go:185`）全部以它为序列化载体，「读文件 → Unmarshal → Marshal 写回」每走一次就擦一次。续期是 8 小时自动任务，用户什么都不做优先级也会在一天内归零。
  - **根因二（假丢）**：`panel.go` 的 `resolvePanelPriority` 注释写「配置优先，其次记录内值」，实现里没有读记录值这一步，对没有 API Key 的 OAuth 账号恒定返回类型默认值 0。而宿主 `ApplyAuthPriorityMetadata`（`sdk/auth/filestore.go:307`、`internal/pluginhost/auth_callbacks.go:413`）实际以凭据文件的 priority 覆盖插件属性值 —— 真正生效的是文件值，面板必须显示它。
  - **生产实证**：5 个 OAuth 凭据里只有 19:08:59 手工改过的 `minimax-oauth-kTnOvDgXmwm7ruf6.json` 还带 `priority:30`；其余 4 个 mtime 均为 18:00:19、priority 消失，且 `type` 从 `minimax-oauth` 退回旧名 `minimax`（旧结构体整体重写的指纹）。日志显示 17:59:51 `GET .../export` → 17:59:57 `POST .../import` + 四条 `auth file changed (WRITE)` → 18:00:19 再 import。
  - **复现**：临时探针测试（已删除）证明含 `priority:30`/`disabled:false` 的 JSON 经 `authRecord` 往返后两者皆无；`resolvePanelPriority(cfg 空, record 含 priority=30)` 返回 0。
  - **修复（3 处）**：① `authRecord` 补 `Priority *int`（nil 区分「未设定」与「设为 0」）与 `Disabled bool`（同源缺陷：不建模会让「导出再导入」复活停用账号）；② `resolvePanelPriority` 改为 文件值 → 配置值 → 类型默认；③ `handlePriority` 本身实现正确（`map[string]any` 承载原始字段、只替换 priority、走 `host.auth.save`），仅补注释、行为不变。
  - **验证**：新增 `priority_persist_test.go` 四用例全 PASS（结构体往返保留 priority/disabled、文件值优先于配置值、未设定时回落、调优先级不擦其它字段）；`go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿（plugin 包 14.758s）；编码 UTF-8 无 BOM、CRLF 一致、无尾随空白/制表符。
  - **提交**：commit `d185117`（6 文件 +309/-3：auth.go、panel.go、priority_persist_test.go、VERSION 0.2.21→0.2.22、CHANGELOG、Bug 文档），已推送 main。
  - **发布链路（已全部收口）**：dispatch run 48968939053 的 minimax 5 平台构建全 success 但 run 整体被判 cancelled、Release skipped（并行会话的 push run 干扰）；改用 tag `minimax-provider-v0.2.22` 触发 run 48969741404 → 19 个 Test job 全 success、5 平台构建（linux amd64/arm64、windows amd64/arm64、darwin/amd64）全 success、darwin/arm64 cancelled 属常态、**Release job success**（非 Draft，6 资产）→ `gh release download` 取回 5 zip + checksums，`sha256sum -c` 5/5 OK → `publish-assets.py minimax-provider 0.2.22 --allow-missing`（缺 darwin_arm64）→ registry commit `46dcbc3`（52/52 行，仅 minimax 段，`validate-registry.py` 18 插件 schema v2 通过）→ 推送 `da1d215..46dcbc3` → GitHub Contents API 核对远端 version=0.2.22 且 5 平台 sha256/size 与本地一致。
  - **生产部署与端到端验证（已完成）**：install 前快照 minimax 为 `configured/registered/enabled/effective` 全 true、落盘 `minimax-provider-v0.2.20.so`；`POST .../plugin-store/minimax-provider/install?version=0.2.22&source=source-636fa01121af` → 200 `restart_required:false`；25 秒后 `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.22 retired_version=0.2.20`；落盘 `.so` sha256 `7740096e…2761699`（7,796,128 B）与本地 Release zip 内 `minimax-provider.so` **逐字节一致**；`/accounts` 200（version=0.2.22、5 账号全 active）、`/v0/resource/plugins/minimax-provider/panel` 200（32,218 B）；`restarts=0`、`started=2026-12-11T19:35:17Z` 未重启。**端到端实证（真实续期路径）**：给 `1cXb` 设 `priority=7` → 触发 `POST /refresh`（该账号 `refreshed_at` 已超 8 小时，必然走 `refreshOAuthToken → saveOAuthRecord` 整文件重写）→ 返回 `{ok:true,refreshed:1}`，`refreshed_at` 03:51:17→11:53:06、`expires_at`→23:53:06（续期真实发生），**`priority=7` 完整保留、`type` 仍为 `minimax-oauth`**，面板同读 7 → 测试值已还原为 0，令牌保留新续期结果。
  - **遗留**：生产已被擦除的 4 个账号 priority 原值无法从日志/文件恢复（唯一幸存 `kTn` 为 30），需用户在面板重新设置一次，此后不再丢失；未擅自猜测写回原值。config 里同时登记同一 key 的场景（配置值盖文件值）生产当前不存在，**未实测**，本轮不引入配置回写以免扩大改动面。0.2.22 缺 `darwin_arm64` 资产（macos-14 runner 常态取消，与 doubao 1.1.0 同属既有已知项，生产 linux/amd64 不受影响）。
  - **文档**：`doc/4-bugs/2026-12-12_190900_MiniMax面板调用优先级重写归零根因与修复.md`。


- 2026-12-12：glm-provider 与 free-provider 的登记缺口补齐（用户当轮裁决「都修掉」）：
  - **背景**：上一轮修复 `opencode-provider` 时已实证这两处同类缺口并如实上报，用户在收口卡片上选择「都修掉」，本轮据此补齐。
  - **修复（6 行新增 / 0 行删除）**：① `if` 白名单补 `startsWith(github.ref, 'refs/tags/free-provider-v')`（`glm-provider` 该处本已有，第 456 行）；② `elif` 链补 `glm-provider-v*` 分支（插在 `doubao-provider` 与 `opencode-provider` 之间，与 `if` 白名单中 `glm-provider-v` 位于 `opencode-provider-v` 之前的相对顺序一致）；③ `elif` 链补 `free-provider-v*` 分支（插在 `opencode-provider` 与 `lobster-provider` 之间）；④ `DISPLAY` 映射补 `free-provider) DISPLAY="Free Provider"`（`glm-provider` 该处本已有，第 610 行）。
  - **验证（本机无 actionlint / yamllint / shellcheck，改用真实执行）**：① `pyyaml` 解析通过，`jobs` 齐全；② 六处登记点全量交叉审计 —— `on.push.tags` / `dispatch options` / `test matrix dirs` / `prepare PLUGINS` / `release if 白名单` / `DISPLAY case` 均为 18 项且互相无差集，`release elif 链` 为 17 项（缺的 `workbuddy-token-usage` 属既有设计，由 `else` 兜底承接，实测正确）；③ 逐 tag 模拟解析 18 个插件全部正确，**结论 0 个 BAD**（修复前为 2 个 BAD）；④ 用 `pyyaml` 从 `build.yml` 原样抽取 `Resolve plugin + version` 的 `run` 块，以真实 `GITHUB_REF_NAME` 跑真实 bash、回读临时 `GITHUB_OUTPUT`，19 例全 PASS —— `glm-provider-v1.0.0` → `plugin=glm-provider version=1.0.0`、`free-provider-v0.1.1` → `plugin=free-provider version=0.1.1`（修复前两者均落 `else` 兜底被误判成 `workbuddy-token-usage` + 错误 version），上一轮 `opencode-provider` 与其余 15 个插件解析全部不变，`else` 兜底行为未改变；⑤ `prepare` job 的 tag → 源码目录解析：`glm-provider` → `src=glm`、`free-provider` → `src=free-provider` 均正确。
  - **编码与格式**：CRLF 665→671（+6 行）、孤立 LF 恒 0、无 BOM、制表符 0、尾随空白 0，`git diff --numstat` 为 `6 0` 纯新增；`DISPLAY=` 起始列分布为 `{25: 18}`，18 行全部同列对齐。
  - **6-review**：归档 `doc/6-review/2026-12-12_223500_glm与free-provider登记缺口补齐_6-review.md`，结论 STYLE: PASS（STYLE-01/02/03/04/09，路由 5 项）。
  - **收口状态**：18 个插件的六处登记点现已全部齐备（`elif` 链 17 项 + `else` 兜底 1 项 = 18），**无剩余登记缺口**。


- 2026-12-12：build.yml 补登记 opencode-provider 的 Release 触发链（已提交推送，CI 验证通过）：
  - **需求**：用户「修复 .github/workflows/build.yml，让 opencode-provider 标签触发 Release，并验证工作流」。
  - **根因（本轮实证）**：`release` job 用**两份独立的手工清单**判定发布哪个插件 —— ① `if` 里的 `startsWith(github.ref, 'refs/tags/<id>-v')` 白名单链；② `Resolve plugin + version` 的 `elif` 分支链（末尾 `else` 兜底为 `workbuddy-token-usage`）。`on.push.tags` 早已含 `opencode-provider-v*`，所以 tag 能派发 run、能构建出 artifact，但 ① 缺登记使 `release` job 恒被 `skipped`；② 缺分支使 tag 落入 `else` 被误判成 `workbuddy-token-usage` + 错误 version。历史症状实证：`opencode-provider-v1.0.15` 的 tag 推送 run 48601775375 里 Release job 为 `skipped`，其 Release 实由 `workflow_dispatch` 产生。
  - **修复（4 行新增 / 0 行删除，全部插在 glm-provider 与 lobster-provider 之间，沿用既有登记顺序）**：① `if` 白名单补 `startsWith(github.ref, 'refs/tags/opencode-provider-v')`；② `elif` 链补 `opencode-provider-v*` 分支；③ 顺带补 `Publish GitHub release` 的 `DISPLAY` 映射 `opencode-provider) DISPLAY="OpenCode Provider"`（缺失时回退 `${PLUGIN}`，发布标题会显示原始 id）。未采用「把 Release 触发条件改为从 `prepare` outputs 派生」的重构方案 —— 该方案会触及全部 18 个插件且本机无法验证，违反手术式改动原则。
  - **验证（本机无 actionlint / yamllint / shellcheck，改用真实执行三层）**：① `pyyaml` 6.0.3 解析通过，`jobs` = test / prepare / build / build-cross / release；② 解析 `release` job 的 `if` 后逐 tag 模拟 `startsWith` 求值，`opencode-provider` 由未命中转为命中；③ 用 `pyyaml` 从 `build.yml` **原样抽取** `Resolve plugin + version` 的 `run` 块（不手抄），替换 GitHub 表达式插值后以真实 `GITHUB_REF_NAME` 执行并回读临时 `GITHUB_OUTPUT`：`opencode-provider-v1.0.15` → `plugin=opencode-provider` `version=1.0.15`（修复前会落 `else` 兜底），7 个既有插件回归解析不变；④ `prepare` job 的 tag → 源码目录解析 18/18 正确（`opencode-provider` → `src=opencode`）。
  - **6-review**：归档 `doc/6-review/2026-12-12_214000_opencode-provider标签触发Release修复_6-review.md`，结论 STYLE: PASS（STYLE-01/02/03/04/09，路由 5 项）。编码口径保持 CRLF（改动前后 661→665，孤立 LF 恒 0，无 BOM，制表符 0，尾随空白 0），`git diff --numstat` 为 `4 0` 纯新增，无整文件换行翻转。
  - **提交推送**：commit `7f45b2a` `ci: [构建流程] opencode-provider 标签可触发 Release`（3 文件 +58：`build.yml`、`README.md` 改动日志追加、6-review 归档），pre gate `PASS: pre-commit gate`、post gate `PASS: post-commit gate`，已推送 `052f6f8..7f45b2a main -> main`，远端 `ls-remote` 与本地 HEAD 均为 `7f45b2a`。
  - **CI 验证**：推送触发的 run `48967741331`（head_sha `7f45b2a`）**completed / success**，18 个 `Test (<dir>)` job 全部 success；`Prepare matrix` / `build` / `build-cross` / `Release` 为 skipped 属设计预期（这三个 job 仅在 tag 或 dispatch 时运行，main 分支推送只跑 test 矩阵）。
  - **同类未修缺口（本轮如实记录，未纳入改动）**：`free-provider` 四项全缺（`on.push.tags` 有，`if` 白名单 / `elif` 链 / `DISPLAY` 均无）；`glm-provider` 缺 `elif` 分支（`on.push.tags` / `if` 白名单 / `DISPLAY` 三处有，第 610 行 `glm-provider) DISPLAY="GLM Provider"` 确实存在）—— 历史提交 `fb32a71`「补登记 glm-provider 的 tag 触发」当时只补了 `on.push.tags`，`elif` 链这一处即已遗漏，其 tag 推送仍会解析成 `workbuddy-token-usage` + 错误 version。两者修复方式与 `opencode-provider` 完全相同，待用户确认是否另行处理。
  - **未做**：未推送新 tag 做端到端发布验证（需 force 更新既有 tag 或发新版本，属破坏性/越界操作，留给用户决定）。


- 2026-12-12：README.md 介绍范围收敛为六个插件（workbuddy-provider / traework-provider / opencode-provider / minimax-provider / lobster-provider / workbuddy-token-usage）：
  - **需求**：用户「更新 README.md，只介绍 workbuddy-provider / traework-provider / opencode-provider / MiniMax / Lobster / workbuddy-token-usage」。原 README 中 qoderwork / copilot / zcode / coze / cursor / doubao / gemini / free-provider / workbuddy-ai / safeguard-killer / glm 等其它插件介绍全部移除。**只收敛对外介绍口径，未裁剪任何插件代码、registry 条目或 CI 接入点**（registry.json 仍为 18 插件 / schema_version=2）。
  - **改写结果**：README.md 全文重写，340 行 / 36,715 字节；结构 = 概览表 → 六插件深度总览 → 核心架构与工程规范（5 小节）→ 仓库结构树 → 多平台 Release 规范 → 安装与配置 → 本地开发与测试 → 核心文档导航。
  - **事实口径（全部来自本轮真实工具调用）**：六插件版本 workbuddy 1.1.1 / traework 1.0.6 / opencode 1.0.15 / minimax 0.2.17 / lobster 0.4.1 / workbuddy-token-usage 1.0.0；平台产物一律以 registry.json 的 `install.artifacts` 为唯一真源，按各插件实际项数如实列出、不手补缺失平台（workbuddy / traework / workbuddy-token-usage / lobster 各 5 个缺 darwin/arm64；opencode 4 个缺 darwin/arm64 + windows/arm64；minimax 4 个缺 darwin/amd64 + darwin/arm64）。opencode 模型目录刷新周期按源码实况写 10 分钟（`opencode/catalog_fetch.go` 的 `catalogRefreshInterval`，非其 README 其它表述）；minimax 刷新 15 分钟 + OAuth 自动任务 8 小时；workbuddy / traework 动态模型缓存 5 分钟、`context_char_budget` 缺省 0（关闭）；lobster 模型/额度/备注刷新 60/30/180 分钟、签到间隔 480 分钟；workbuddy / traework 签到时刻 00/04/08/12/16/20；usage feed 由 workbuddy-provider 与 traework-provider 写入 `<CLIProxyAPI root>/data/token-usage-feed.ndjson`，消费端 5 秒轮询、128MB 截断续读、默认展示最近 1 小时。
  - **修正四处**：opencode 刷新周期 5 分钟 → 10 分钟；opencode 补上 windows/arm64 缺失平台说明；收口复核另修正两处与实证事实不符的表述 —— ①「首次 install 只落盘新 `.so`、需再执行一次幂等 install」实为**批量并发 install 时宿主异步 config reload 被折叠**（只有第一轮真正执行，其余插件 `.so` 已落盘但运行时仍是旧版、`hot reloaded` 一条都没有），正确做法是安装全部后**再 install 任意一个已安装插件**触发完整一轮 reload，判生效以接口自报版本与 `hot reloaded active_version` 日志为准而非 install 返回 200；②「同步 store 段必须重启容器是默认授权不覆盖的唯一例外场景」不准确 —— **重启容器本身不在默认授权范围内**，须取得用户当轮明确确认。依据 `PROJECT_MEMORY.md`「插件部署三连坑」与「生产发布启用状态保持规则」。复核后原 README 中被移除插件的关键词仅剩两类必要技术事实：`copilot.tencent.com` 是腾讯 CodeBuddy 国内版域名、`Gemini` 是 opencode 支持的上游协议之一。④ 收口前复查 CI 触发口径，发现初稿「`<plugin-id>-provider-v<version>` 形式的 tag」与工作流实际不符 —— 真实 tag 前缀随插件 ID 而变（`workbuddy-token-usage` 无 `-provider` 段），且 `build.yml` 的 Release job `if` 白名单**漏了 `opencode-provider`**（实证 `opencode-provider-v1.0.15` 的 tag 推送运行 run 48601775375 里 Release job 为 `skipped`，其 Release 实由 `workflow_dispatch` 产生），已改为「插件专属 tag」表述并写明白名单与 `on.push.tags` 需同步登记。
  - **验证**：六个插件 `python scripts/cgo-shim-build.py <plugin>` 的 build / vet / test 全绿；`python scripts/validate-registry.py registry.json` → `OK registry.json: 18 plugin(s), schema_version=2`；README 结构自检全过（UTF-8 无 BOM、CRLF 一致、无孤立 LF、无尾随空白、无制表符、代码围栏成对、表格列数一致、本地相对链接 24 处（23 个唯一目标）全部可达、6 个锚点链接按 GitHub slug 规则全部解析成功）。
  - **6-review**：归档 `doc/6-review/2026-12-12_142000_README六插件范围收敛_6-review.md`，结论 STYLE PASS（STYLE-01/02/03/04/08/09）。路由脚本 `static_owner_router.py` 在 luode-skills 原地运行会因该仓库未追踪的 `*/references/INDEX.md` 触发覆盖断言（退出码 2），改用 `git archive HEAD` 导出提交态副本运行（退出码 0），跨项目仓库保持只读未改。
  - **记忆回写**：HISTORY 事件行格式统一为 `- YYYY-MM-DD：`（原 21 条中 20 条因日期后带时间而不被锚点校验器识别），新建「## 计数锚点区」并为 20 条事件逐一建锚点；MEMORY 机器索引区 `entities` 由 `[]` 改为 4 个本轮实际引用的稳定规则实体；校验器 `check_memory_anchors` 现 `ok=true`（memory_entities 4 / style 3 / history 20 / history_entries 20）。裁剪的最旧 2 条事件（doubao 0.1.7 重新上线、Safeguard 0.1.11 免鉴权状态路由）的完整事实仍保留在 PROJECT_MEMORY.md 与 doc/ 归档中。
  - **未提交 git**：用户本轮未要求提交，且工作树含其它会话改动（lobster/README.md、workbuddy/README.md、free-provider/*、大量 `.tmp_*` 未追踪文件），按「非本轮代理产生的改动默认保护」未纳入提交。


- 2026-12-12：workbuddy 1.1.1 / traework 1.0.6 面板新增 token 授权到期时间展示（已发布上线并热重载）：
  - 需求：两个面板的账号卡片都要展示 token 授权过期时间（用户本轮唯一诉求）。
  - 实现（5 文件，均为「已有数据未展示」的最小三处改动）：workbuddy `panel.go` 的 `wbAccount` 加 `ExpiresAt`/`expires_at`（unix 秒 >0 才格式化 RFC3339，`buildDashboardEx` 赋值）+ `panel.html` 加「授权到期」条件行（复用 `fmtCST`）；traework `active_auth.go` 的 `traeAccountView` 加 `ExpiredAt`/`expired_at` + `management.go` 的 `handleAccounts` 赋值 `a.ExpiredAt`（RFC3339）+ `panel.html` 补入同款 `fmtCST` 并加「授权到期」条件行。
  - 验证：`python scripts/cgo-shim-build.py workbuddy` build/vet/test 全绿（46.9s，本机无 gcc 走标准 cgo-shim）；traework `go build ./...` + `go test -count=1 ./...` 全绿（4.0s）；两 panel.html 内联 JS `node --check` 均 OK；5 改动文件等价污染扫描 POLLUTION: PASS；6-review `doc/6-review/2026-12-12_123000_面板授权到期时间展示_6-review.md` STYLE: PASS。
  - 文档：`doc/2-需求/2026-12-12_123000_面板授权到期时间展示需求.md`、`doc/5-tests/2026-12-12_123000_面板授权到期时间展示测试.md`。
  - **发布上线（2026-12-12 13:01，用户当轮显式授权）**：代码 commit `ba1d735`（14 文件，含 3 份研发文档）→ 两次 push（`ba1d735` 代码 + `e15d0ac` registry，中间 `1b13dd4` 为并行会话 minimax registry 更新与本轮无关）→ dispatch run 48932831286/48932829164（Release job 均 success，run 顶层 cancelled 为 allow_partial 预期，各 5 平台 + checksums）→ 两插件 assets ALL CHECKSUMS OK → publish-assets.py 原子更新 registry → 远端验证 5 平台 size/sha256/URL 全 OK。
  - **生产热重载**：`GET /v0/management/plugin-store` 发现 source id `source-636fa01121af`（不硬编码）；cpa_management_key 经 bcrypt 离线验证 True 后 install。workbuddy `hot reloaded active_version=1.1.1 retired_version=1.1.0`，traework `active_version=1.0.6 retired_version=1.0.5`；落盘 .so sha256 与本地 release zip 逐字节一致（workbuddy `8b1ef663…`、traework `8da029b2…`，排除假发布）；两插件启用态 install 前后全 True（STATE_UNCHANGED）；accounts/panel 均 200；容器 `restarts=0` 未重启。
  - **经验吸收**：发布 skill 新增踩坑 62 并修正 Step 11 残留检查脚本口径——旧版本号出现在 `versions[]` 历史块是 publish-assets.py 供宿主回滚的标准产物，不是残留；残留检查只能扫顶层 version + install.artifacts[*].url，扫整个 entry 会误报 FAIL。本次首轮验证即因口径过宽误报，精确定位后确认实际 ALL PASS。
  - 备注：官方污染扫描脚本因仓库根历史遗留 `nul` 保留名文件 rg 报错（os error 1），改用等价正则扫描改动文件；`nul` 已恢复原始 101 字节，未改动。


- 2026-12-12：lobster-provider 0.4.1 八小时周期 + 令牌到期展示（已发布上线并热重载）：
  - 需求：自动签到与自动续期改为 8 小时定时触发一次，账号面板展示 token 过期时间。
  - 实现（5 文件 + CHANGELOG + 6-review）：`config.go` 续期默认 24h→8h（`defaultRefreshIntervalSecs=8*60*60`）、签到默认 30→480 分钟；`config_test.go` 断言同步；`plugin.go` 配置项描述同步；`management.go` 的 `accountCredits` 新增 `token_expiry`（`expiresAt` 回退 JWT `exp`，UTC RFC3339），`creditsForEntry` 透传；`panel.html` 新增 `fmtExpiry` 本地+UTC 对照并在卡片展示令牌到期。
  - 语义澄清：`checkin_interval_minutes` 是「当日未签到时的重试间隔」，改 480 后调度器每 8 小时跑一轮，但每账号每天仍最多签一次（成功后当日跳过）；续期 `refresh_interval_seconds` 默认 28800 秒，宿主据此调度 RefreshAuth。
  - 本地验证：修复 `host_nocgo.go` 漏 `func main()` 后 `cgo-shim-build.py lobster` build/vet/test 全绿（纯 Go seam 门禁恢复；该修复不影响 CGO_ENABLED=1 release）。6-review `doc/6-review/2026-12-12_124000_lobster八小时周期与令牌到期展示_6-review.md` STYLE: PASS。
  - **发布上线（2026-12-12 13:26，本轮）**：版本 0.4.0→0.4.1；代码 commit `6ab5cea` + registry commit `c53bd54`（均两次 push，路径限定提交）；CI run `48935350301` Release success（6 assets，darwin/arm64 被 cancel 属 allow_partial 预期，run 顶层 cancelled 不算失败）；`publish-assets.py ... --allow-missing` 更新 5 平台 registry；远端验证 version=0.4.1、5 平台 size/sha256/URL 全 OK、残留检查 PASS（踩坑 62 口径）。
  - **生产热重载**：`GET /v0/management/plugin-store` 动态发现 source id `source-636fa01121af`（不硬编码）；管理密钥经本机 `.tmp_mkey.txt` 候选 + 容器内 config.yaml bcrypt 离线校验 True 后 install（密钥不回显、用完删 `/tmp/lobster_mkey`）。install 200 `restart_required=false`；`hot reloaded active_version=0.4.1 retired_version=0.4.0`；落盘 `.so` sha256 `5c0bbf93…c0311fe` 与本地 release zip 内逐字节一致；accounts/panel 均 200；容器 RestartCount=0 未重启；启用态 STATE_UNCHANGED；面板 `fmtExpiry`/`token_expiry`/`令牌到期` 三项均已上生产。
  - 注意：生产 config.yaml 若已显式设置 `refresh_interval_seconds`/`checkin_interval_minutes`，默认值改动不覆盖显式配置，需另行同步。时间口径采用本地时间 + UTC 对照（采纳 minimax「到期时间被误读成已过期」已验证修复）。
  - 经验吸收：发布 skill 新增踩坑 63（host_nocgo.go 缺 main 打断 cgo-shim、管理密钥候选来源扩展、完整发布链实测）。


- 2026-12-12：traework-provider 1.0.5 发布收尾 + 生产热重载生效：
  - 归一化代码（role_normalize.go + executor 两条出站路径、7 用例全 PASS、6-review STYLE: PASS、代码 commit c96f1a4）为上一会话成果，已在远端；本轮完成发布链收尾与生产验证。
  - registry：publish-assets.py traework-provider 1.0.5 --allow-missing 新增 versions[1.0.5] 块（脚本标准产物，非误裁历史版本）；validate-registry OK；路径限定 commit 50ed177 + push 成功。GitHub API 确认远端 version=1.0.5、5 平台 artifact size/sha256 全 OK、versions 块一致（raw CDN 短暂缓存延迟属已知现象）。
  - 生产：cpa-server install?version=1.0.5&source=source-636fa01121af → 200 restart_required=false；落盘 .so sha256 9b155680…d94404 与本地 release zip 逐字节一致（排除假发布）；日志 hot reloaded active_version=1.0.5 retired_version=1.0.4；容器 RestartCount=0 未重启。
  - feed 复测（诚实结论）：热重载后 18:59:52Z~19:04:29Z 约 4.5 分钟无 Codex×traework 流量（风暴会话 codex:01a262dc 在 12-11 13:00Z 后已不写 traework，当前 Codex 全走 workbuddy 且成功）⇒ 无法用生产 feed 直接观测「空响应率 93.3%→0」。替代证据：单测 TestTraeOutbound_NoDeveloperSurvives 端到端证明归一化生效；热重载后日志 param is invalid=0/11128=0/unapproved=0；对照通道 workbuddy×header 115 条空响应 0。2 条 emitted=false 均为热重载前旧日志（quota/eligibility 问题，非 param invalid）。
  - 待决策：是否主动构造 developer 角色请求经生产 traework 通道做单变量端到端复测（消耗额度 + 需真实客户端密钥，属 objective 之外的主动测试）。


- 2026-12-12：minimax-provider 0.2.12（补续期重试用例）+ 发布链两处缺陷修复：
  - **registry 历史版本被误裁（已修）**：0.2.11 发布时自写脚本按「只保留最新」重建 `versions`，把 `minimax-provider` 原有 8 条历史版本（0.2.3~0.2.10）全部删掉，`git diff f5600a1..f56fff2` 显示 `-333` 行。宿主按 `versions` 回滚/装旧版会失败。修复 commit `8c85ebe`（恢复 0.2.3~0.2.9）+ `f7a573f`（补回 0.2.10），远端现已 10 条：0.2.12/0.2.11/0.2.10/0.2.3~0.2.9。
  - **假发布判据补齐（已验）**：本地下载 Release `minimax-provider_0.2.11_linux_amd64.zip` 解包 `.so` sha256 = `507c76ff…1eaa52d4`，与生产落盘 `.so` 完全一致 ⇒ 排除「换文件名/假发布」。0.2.12 同样验：zip 内 `.so` = 生产 `3196ee9b…dac945`。
  - **续期重试用例（0.2.12）**：0.2.11 的 401/403 续期重试此前**无任何用例覆盖**，新增 `oauth_retry_test.go` 三条用例锁定「403→续期→新令牌重发一次成功」「续期被拒不再用旧令牌重发」「续期端点与推理端点分开计数」。踩坑：续期去重缓存按凭据 ID 全局共享，续期失败用例必须用独立凭据 ID，否则命中上一条用例缓存，出现「没有真实重试」的假通过。
  - **发布**：代码 commit `c0ac45d` → tag `minimax-provider-v0.2.12` → CI run 48847600914（Test (minimax) success、Release success）→ 仅 4 平台（darwin/amd64 本次被 cancel，与 darwin/arm64 长期缺 runner 同因，无 darwin 产物）→ registry commit `3b33a7d` → 生产 install?version=0.2.12 200 `restart_required=false` → `hot reloaded active_version=0.2.12 retired_version=0.2.11`，容器 `RestartCount=0` 未重启。
  - **0.2.12 生产真机验收**：`/v1/chat/completions` 200（base_resp.status_code=0、usage 含 thinking_tokens 31）；流式 200 完整 SSE（24 条 data:）；`/v1/messages` 200（stop_reason=end_turn）；`/v1/messages/count_tokens` 200 `{"input_tokens":204}`。
  - **仍未定位**：`/v1/responses` 实测 400 `invalid params`（非 401/403，与令牌无关），未确认是插件协议转换缺陷还是该网关不支持 Responses，本轮未改。
  - **Git 推送通道异常**：`ssh://git@ssh.github.com:443` 被本地网络中断（`Connection closed by 198.18.0.30`），HTTPS 推送首包也常 `curl 52`，需重试 1~4 次才成功；临时用 `git -c url.https://github.com/.insteadOf=ssh://git@ssh.github.com:443/ push origin HEAD:refs/heads/main`。`origin` 的 SSH 地址未改动。


- 2026-12-12：Codex 走我们渠道「慢」的持续监控与根因定位（只读生产取证，未改生产、未改插件代码）：
  - **报单**：Codex 用我们渠道（CPA 网关 `api.luode.vip/v1`，Codex 侧 `wire_api=responses`）的模型非常慢，同模型其他 agent 不慢。
  - **结论（已证伪「模型慢」）**：严格同条件（同模型 `deepseek-v4.1-flash`、同输入档 150~300k、只看成功请求）TTFT Codex p50=2465ms vs header:1 p50=2278ms，仅差 8~20%；归一化 ms/1k input 互有高低。模型/上游/prefill 假设排除。
  - **真凶**：用户感知的「慢」是 **Codex 请求被会话亲和钉到 `traework-provider` 后 93.3% 的 HTTP 200 + 0token 空响应，触发客户端 1~2 秒一次无限重试**。决定性 2x2 证据（12-11 07:00-09:00 同窗）：同 traework 通道 Codex 357 条请求空响应 333 条（93.3%）、clientreq 222 条仅 1 条（0.5%）；同 Codex 走 workbuddy 通道 164 条空响应 0 条。风暴会话 `codex:01a262dc` 07 点一小时失败 229 次。单条空响应 latency 仅 1~4s，是重试累积放大成「非常慢」。
  - **代码级根因（2026-12-12 深挖坐实）**：Codex 用 `wire_api=responses`、system prompt 以 `developer` 角色发出（一手抓包 `analysis/tmp/v_orig.json` / `codex_trace.log`）；traework `stream.go:1283 toTraeMessages` 把 role 原样透传、`policy.go:360` 把 developer 判合法，**全链路缺 workbuddy 特有的 `normalizeDeveloperRoleInPlace`**（developer→system）。12-03 一手 A/B：developer→`400/11128`、仅改 system→`response.completed` 成功（out.txt/out2.txt）。12-11 风暴错误文案换成 `We're sorry, the param is invalid`（48h 666 次、全 deepseek-v4.1-flash；精确计数 `code:11128`=0、`unapproved channel`=0），被 `isRequestShapeErrorBody` 判为不换号快速失败→客户端无限重试。决定性交叉：333 条失败全来自同一会话 `codex:01a262dc`、换遍 29 账号全败，同期另两会话同模型同通道 24 条全成功且与失败 auth_index 有交集⇒账号/模型/provider 全排除，唯一因子是请求体 developer 角色。日志口径纠错：SSE event:error 在日志里是 `err=upstream 200: <正文>`、无 event:error 字面量，上一轮 grep event:error=0 是错误口径。修复路径明确（移植 developer→system 归一化），属代码改动+发布，本轮未实施。
  - **口径陷阱**：feed 的 `source` 是 API key 来源、不能区分客户端；唯一可靠字段是 `session_key` 前缀（`codex:` / `clientreq:` / `header:`）。12-02/12-03 的 2904 次 400 为整百倍数测试探针，非真实流量。
  - **产物**：生产取证脚本与导出 feed 已全部清理（服务器 /tmp 与本地 `.tmp-*`）；知识库新增《Codex渠道慢的真实根因-traework空响应重试风暴非模型慢》并挂载「插件体系与扩展架构」MOC。
  - **仍未做**：用户本轮明确选择「深挖代码级根因」而非建定时监控，根因已坐实；把 developer→system 归一化移植到 traework 消除空响应风暴属代码改动+发布，未获实施授权，本轮仅定位未改码。持续监控（cron）机制仍未落地，按用户选择暂缓。


- 2026-12-12：minimax-provider 0.2.9/0.2.10：面板数据持久化，打开面板直读落盘快照，已发布并热重载：
  - **需求**：用户「面板数据，例如授权时间，积分等信息都应该参考 workbuddy 一样持久化，打开面板直接从持久化数据中读取就行」。
  - **根因**：面板额度与探活结果原存在纯内存 `panelCache`（panel.go），进程重启即清空，只有用户手动点「刷新/探活」才填充；重启后打开面板积分、授权到期、签到状态全空。
  - **实现**：新增 `minimax/internal/plugin/panel_snapshot.go`——sidecar `data/minimax-panel.json`（版本化结构、载入一次、键级合并、唯一临时名+原子重命名），参照同仓库 `workbuddy/credits_snapshot.go`；新增后台刷新任务，启动时立即刷新一次、随后每小时刷新全部账号额度并落盘，随插件停止关闭；`panel.go` 的 `buildDashboard` 改为先读落盘快照（缺失才回退内存镜像），刷新/测试/删除三处写入点回写落盘；`refreshQuota` 改为接收调用方 `ctx` 使任务可取消。
  - **合并语义（重要）**：宿主热重载不调用退役实例 shutdown（旧实例后台任务会继续写盘），故合并按「取回时刻更新者胜出」取舍，避免旧实例用旧数据覆盖新实例刚取回的数据；已加 `TestPanelSnapshotMergeKeepsNewerFetchTime` 锁定。删除场景不走键级合并，直接移除条目。
  - **验证**：go build ./...、go test ./internal/plugin/ ./internal/config/ -count=1 全绿（plugin 17.2s）；go test -race 持久化用例全绿；新增 5 例单测（往返、磁盘独有条目合并、取回时刻取新、删除清理、坏文件容错）；OCR `[ocr-evidence-ok] files=7`（快照 sha256:df28de89…2ade3）、6-review STYLE: PASS、7 改动文件 CRLF。
  - **发布与生产**：代码 commit 58d8bf5（8 文件 +709/−8）→ dispatch run 48826715918（Release job success、5 平台、darwin/arm64 cancelled 常态，run 顶层 cancelled 属预期）→ ALL CHECKSUMS OK → registry 034a7df → 远端验证 ALL PASS → 生产 install?version=0.2.9&source=source-636fa01121af 200 restart_required=false → plugin hot reloaded active_version=0.2.9 retired_version=0.2.8（00:51:08）；落盘 .so sha256 8ef6d276…59bb07 与本地 Release zip 内逐字节一致；accounts version=0.2.9 HTTP 200（5 个 OAuth 账号均有 credit/fetched_at）、panel HTTP 200、sidecar 已生成 1685B（version=1、5 账号、不含任何凭据字段）、启用态 install 前后全 True 不变、容器 restarts=0 未重启。
  - **过程中修掉的两个真实缺陷**：① `ensurePanelCacheLoaded` 自带加锁而 `buildDashboard`/`handleLifecycle` 原调用点已持有 `panelCache.mu`，sync.Mutex 不可重入会死锁（测试曾挂起）→ 改为调用点在锁外；② `refreshQuota` 硬编码 `context.Background()` 使后台任务无法取消 → 改为接收调用方 ctx 并向下透传。
  - **0.2.10 边界修复（0.2.9 OCR/6-review 复审后）**：① **遍历超时后不落盘**——`runPanelSnapshotTask` 在 `ctx.Err() != nil` 时直接 `return`，本轮已取回的数据被整体丢弃（账号数增长到单轮超时后快照长期写不进磁盘）→ 改为 `break`，已取回部分仍落盘；② **已删账号被退役实例写回**——宿主热重载不调用退役实例 shutdown，旧实例内存仍持有已删账号键，合并时会被写回磁盘 → `persistPanelSnapshot(live map[string]struct{})` 新增宿主账号清单剔除（磁盘与内存两侧都剔），`panel.go` 三处调用点传 `nil`（拿不到全量清单时不剔除）；③ 新增 `TestBuildDashboardReadsQuotaFromDisk`，锁定「打开面板直读持久化数据」这条核心路径（此前无任何用例经过 `buildDashboard`）。
  - **0.2.10 验证**：go build ./...、go test ./internal/plugin/ ./internal/config/ -count=1 全绿、go test -race 持久化用例全绿；6 个新增用例全 PASS（往返、磁盘独有条目合并、取回时刻取新、删除清理、坏文件容错、面板直读磁盘）；OCR `[ocr-evidence-ok] files=7`（快照 sha256:07336d73…201643）、`doc/6-review/2026-12-12_0125_面板快照边界修复_6-review.md` 结论 STYLE: PASS、7 改动文件 CRLF。
  - **0.2.10 发布与生产**：代码 commit 847129f → dispatch run 48831473045（Release job success、5 平台）→ ALL CHECKSUMS OK → registry 5836c19 → 远端验证 ALL PASS → 生产 install?version=0.2.10&source=source-636fa01121af 200 restart_required=false → plugin loaded / plugin registered / hot reloaded active_version=0.2.10 retired_version=0.2.9（01:18:11）；落盘 .so sha256 e9472b87…dcb6cf52 与本地 Release zip 内逐字节一致；启用态 install 前后全 True 不变、容器 restarts=0 未重启。6-review 归档 commit 67a4d2b 已推送。
  - **0.2.11 已打通授权账号真实推理（2026-12-12 02:01）**：根因是 `resolveExecution` 只认 `AuthAttributes["api_key"]`，OAuth 账号没有该属性 → 一律判 `selected auth has no api key`，宿主 failover 到别的 provider（`/v1/models` 能看到模型但请求全部失败）。修复：① 无 `api_key` 时从宿主下发的 `StorageJSON`（凭据原文）读 `access_token`；② 端点固定为账号网关 `agent.minimaxi.{com,io}/mavis/api/v1/llm/v1/messages`（该网关 `/chat/completions` 实测 503 `direct_route_not_configured`）；③ 非流式/流式/count_tokens 三条路径 401/403 先续期再重发一次；④ keyless 空闲态仅对带 `access_token` 的记录用配置快照兜底目录（API Key 记录仍失败、不触达上游，`TestKeylessIdleBlocksUpstreamOperations` 保持绿）；⑤ `resolveCredential` 不再用空 key 匹配已配置键。
  - **0.2.11 生产验收（真实客户端密钥打到 8317）**：`/v1/chat/completions` MiniMax-M3.1-Flash 非流式 200（含 thinking+text、usage、base_resp.status_code=0）；流式 200 完整 SSE（message_start/ping/content_block_delta…）；`minimax/MiniMax-M3` 200；原生 `/v1/messages` 200；`/v1/messages/count_tokens` 200 `{"input_tokens":204}`。热重载 `active_version=0.2.11 retired_version=0.2.10`，落盘 .so sha256 507c76ff…1eaa52d4。5 个授权账号凭据未被追踪改动（api_key 仍为空、token 长度 60），账号列表全部 active、额度已刷新。
  - **历史待办（已随 0.2.11 关闭）**：OAuth 账号真实推理端点协议此前未接入 executor.go。


- 2026-12-11：minimax-provider 0.2.7/0.2.6/0.2.5/0.2.4/0.2.3 均已发布并热重载**（细节见 minimax/CHANGELOG.md 与 PROJECT_HISTORY.md）：0.2.7 拆分 model.static/model.for_auth 修复宿主原生「支持的模型」弹窗对 OAuth 账号为空（models_count=2）；0.2.6 面板「测试模型」弹窗 + 顶部汇总精简；0.2.5 access_token 自动续期 + 24h 保底（已由 0.2.8 的 8h 自动任务覆盖）；0.2.4 授权保存失败 + 积分/签到/检查；0.2.3 国内区登录失败 + OAuth 默认 cn（教训：darwin/arm64 取消是长期态、allow_partial 需 dispatch、raw CDN 有缓存延迟）。


- 2026-11-29：发布链路「假发布」根因 —— registry artifacts 未更新，插件字节从未真正升级：
  - **发现过程**：token-usage 0.2.10 上线后 `.head` 文件未生成 ⇒ 怀疑新逻辑没跑 ⇒ 对比容器内 `.so` sha256：`v0.2.10` 与 `v0.2.9` **完全相同**（`d2ffba80…`），而本地 zip 内是 `46a99d19…`（与 Release checksums.txt 一致）。回查发现 **qwenwork v0.2.34 ≡ v0.2.32（`96a4fda1…`）、safeguard v0.1.16 ≡ v0.1.15（`7dcfc6f4…`）** ⇒ 三个插件的「升级」都只是换了文件名。
  - **根因链（两处叠加）**：① CI 的 `Sync registry.json version` **只改顶层 `version` 字段**，从不更新 `install.artifacts[*].{url,sha256,size}` ⇒ registry 出现「version=新、artifacts=旧」的矛盾态，宿主按 artifacts 下载旧 zip；② `scripts/publish-assets.py`（本该补这个缺口）要求 registry **凑满 6 个平台**才处理，而 `darwin/arm64`（`macos-14` runner）长期拿不到机器、按 `allow_partial` 发布时被丢弃 ⇒ registry 只有 5 个平台 ⇒ `--all-current` 对**每个**插件都 `continue`，一个都修不了。
  - **实证判据（新增，必须写进巡检）**：判断插件是否真的升级，**不能看 `hot reloaded active_version=`，要看容器内 `.so` 的 sha256 是否与本版本 Release zip 内的 `.so` 一致**。本次三个插件都出现过「日志报新版本、字节是旧版本」。
  - **修复**：`publish-assets.py` 平台校验改为「以 registry 现有平台为集合，必须是 PLATFORMS 的非空子集」；跑 `--all-current` 把 **14 个插件**的 artifacts 全部对齐到各自 version（不一致数 0）。重装后三个插件 sha256 全部变化，token-usage 与本地 zip **逐字节一致**。
  - **Go c-shared 陷阱（新增）**：磁盘 `.so` 换成新字节后，**热重载仍跑旧代码**（`store open: version=0.2.9`）——同版本路径重装时 `dlopen` 返回同一 handle，镜像不可卸载（`loader_unix.go:188-192`）。**必须 `docker restart` 才能加载新字节**；重启后 `plugin loaded version=0.2.10` 且 `.head` 文件（562 字节）立即出现，证明新逻辑生效。
  - **部署后实测（新字节）**：并发 4 个请求首字 1.8/2.3/2.8/8.7s ⇒ **无串行排队**；串行 5 次 16.5/16.3/4.9/6.0/2.8s。慢请求归因证据：`input=204 cached=0` 且 `X-Envoy-Upstream-Service-Time=15974` vs 端到端 16.03s ⇒ 该条 100% 上游侧。
  - **token-usage 0.2.10 修复**：`loadFeedOffset` 只判断 `offset <= size` 识别「同一文件继续追加」，轮转后文件重新长过旧 offset 时会从中间读、前半段新记录永久丢失（新增用例复现：修复前 9 条只得 5 条，丢 4 条）。改为首行指纹 `feedHead`（4KiB）+ `.head` 持久化，两者都对上才采信 offset；读不到指纹时保守判不匹配（宁可重复导入，store 会去重）。
  - **2026-11-29 19:00 官方客户端逆向对照（解包 asar 515MB，分析 `out/main/main.js` 21MB）**：① `x-mm-client-request-id = turnId`（L4072）⇒ 每 turn 一个 ID，0.2.34 的改法方向正确；② `x-mm-client-trace-id = Go || crypto.randomUUID()`（L5868）⇒ 每 turn 随机，非会话级恒定；③ `DESKTOP_CLIENT_REQUEST_SOURCE="qwenwork_desktop"`、`DESKTOP_DEVICE_TYPE=windows`（L2698）与我们的 `maasClientRequestSource`/`maasDeviceType()` **取值完全一致**；④ `ALLOWED_HEADERS`（L3142）含 `x-qwenwork-app-mode` + 7 个 x-mm-* 头，官方也发 `traceparent`/`x-mm-device-ua`，我们的头集合**基本一致**；⑤ 官方走 `maas-v1` 时带 `managedCliAttribution` + `systemPrompt` / `promptText` / `executionMode` / `selectedSkillNames` / `userQuerySource` 等**结构化 CLI 请求体**，而插件发的是裸 `messages` —— 这是目前唯一未对照的结构性差异。**下一步**：需抓官方客户端实际出站请求体（用户交互触发）才能确认上游是否对结构化形态有不同处理成本。


- 2026-11-29：qwenwork 0.2.34 首字慢真根因（会话级恒定 trace ⇒ 上游串行排队）+ 失败账号控制 + safeguard-killer 0.1.16 污点头剔除失效**：官方客户端直连同一账号无此问题 ⇒ 残余首字慢属插件侧。决定性证据：同会话同模型 `cached=166656`（缓存命中 99.94%）首字仍 40.3s，上游自报服务时间仅 19.9s ⇒ 差额 20s 只能是等待；同一 `X-Mm-Trace-Id` 被 86 条慢请求复用 ⇒ 上游把不同请求当同一 turn 并发串行排队；命中 ≥90% 组首字 >8s 占 33.0%、高命中并不更快 ⇒ 排除 KV 与输入规模（压到 50K 内仍占 12.4%）。根因是 0.2.25 把 `x-mm-client-request-id`/`x-mm-client-trace-id` 改成会话级恒定 ⇒ 改回官方语义（每请求唯一，request-set 保持会话级），修复后并发 4 请求首字 2.0/2.1/4.8/7.6s 无排队。同批：`balance_insufficient`/`insufficient_quota` 补入硬限流判据、新增 `failoverQuarantineAfter=8` 与绝对 TTFT 判据 `slow_absolute_ttft_ms`（默认 8000）、safeguard-killer 新增 `deleteHeaderFold`/`headerFoldValues` 遍历大小写变体（`http.Header.Del` 只作用于 `CanonicalMIMEHeaderKey` 那一个 map key，插件 headers 来自 JSON 反序列化保留原始大小写 ⇒ 污点头与危险 beta 外泄上游）。**发布链踩坑**：宿主重启把 `.git/refs/heads/main` 写成 41 个 NUL 字节；本地 CGO_ENABLED=0 shim 会掩盖 cgo 测试竞态（须 `golang:1.26` + CGO_ENABLED=1 复现）；tag 触发的 Release 永远 skipped，须 `workflow_dispatch` + `allow_partial=true`（boolean，传字符串 422）。**⚠️ 后续修正（0.2.35/0.2.36 真上线后推翻本条「真根因」判断）：本条写于「0.2.34 已部署」的错误前提下——当时 registry artifacts 仍指向 0.2.32，实际未升级。** 文档：`doc/3-实施/2026-11-28_162000_qwenwork推理慢与排队修复_实施总览.md`、`doc/5-tests/2026-11-28_175000_qwenwork推理慢与排队修复代码级与生产验证.md`。


- 2026-11-29：glm-provider 0.2.15 / 0.3.0 / 0.3.1 / 0.3.2 —— 模型名全部虚构、每日 200 积分全自动、access_token 缺失修复**：① 0.2.x 暴露的 `glm-4-plus`/`glm-5.1`/`glm/zero` 全是编造的（把上游内部 `chat_mode` 取值误当模型标识；字段注入取证显示 17 个 `meta_data` + 5 个顶层候选里只有 `chat_mode`/`if_plus_model` 被读取，其余含 `model`/`subscribe_id` 全忽略且传垃圾不报错）⇒ 0.3.0 目录只留两个真实模型、`if_plus_model` 区分 GLM-5.3 / Flash、模式与模型正交、未知名回落 GLM-5.3、`is_networking` 改 false；0.3.1 修我自己造成的二次污染（用历史 `chat_mode` 拼后缀做「动态发现」，把协议探测塞的 `zzz-bogus` 等垃圾收录，线上目录从 7 项炸到 27 项）⇒ 改 `isKnownChatMode` 白名单 + 发现只告警不扩目录；0.3.2 修非流式回答重复三遍（上游每帧 `parts` 是全量快照，`convertNonStream` 逐帧拼接）⇒ 复用增量算法。生产验证：目录恰好 2 项、两模型 × 流式/非流式均只返回一份 `收到`、单测 41 全 PASS。② 每日 200 积分全自动、**无签到端点**（26 条候选路径 GET/POST 全 404；`user/info` 的 `result` 仅 17 键；`member_info.score_rule` 原文「免费用户，登录赠送200积分/天」；实测 02:10 读 199.01 → 02:44 读 399.01，期间只做只读操作）⇒ **面板不应设签到按钮**，workbuddy 的「全部签到」无法平移。③ access_token 缺失是自己 bug 而非 GLM 限制：`StoredAuth` 早有 `access_token`/`expires_at` 字段，但 `acquireToken` 刷新成功后只写内存 `globalTokenCache`、从不回写账号对象，加 `omitempty` 后空值不进文件 ⇒ 磁盘永远只有 refresh_token；0.2.15 加 `persistAccessToken`（刷新成功后按 refresh_token 反查账号并落盘 access_token/expires_at/轮换 refresh_token/updated_at，失败只记日志不阻断）、`findAuthByRefreshToken`、`handleMgmtExport` 导出前补刷一次。**教训**：三轮迭代同一个病根——**用「调用成功」代替「行为正确」**，必须断言具体值。文档：`doc/3-实施/2026-11-28_214000_glm-provider已实现状态收敛与发布对齐_实施总览.md`、`doc/5-tests/2026-11-28_233000_glm-provider真实令牌端到端验证.md`。


- 2026-11-28：qwenwork-provider 0.2.31 / 0.2.32「保留摘要」上下文压缩 —— 把被裁掉的语义还回模型**：0.2.30 纯本地裁剪消除了用户原话场景（45~71 万 token、首字 30s/160s）但长会话持续「失忆」。官方真实做法（逆向 opencode harness `SessionCompaction`）不是本地裁剪，而是调模型做一次锚定摘要再注回历史。实现 `qwenwork/context_summary.go`（摘要缓存容量 256、内容签名判定失效、官方对齐的提示词与注入形态、后台异步摘要）+ `context_budget.go` 抽出 `planContextTrim` + `payload.go` 的 `prepareUpstreamBody` 改为返回 `{Body, Origin, SessionKey, Summary}`（会话键在裁剪前、基于客户端原文派生）+ 新增 `context_summary_enabled`/`context_summary_model`/`context_summary_max_chars`。**关键取舍：摘要绝不阻塞首字**（当前请求照旧裁剪，摘要后台生成，下一轮同会话命中并注入 checkpoint）。0.2.32 修 0.2.31 生产暴露的缺陷——同一会话 3 秒内生成两份摘要（`covered=1169` 两次），根因是 `enqueueContextSummary` 无会话级去重（**全局并发上限是限流不是去重**），代价是每次带整段待摘要历史（约 46 万字符 / 13 万 token）重复烧额度且抢账号在跑槽位，直接抵消设计目标 ⇒ `claimContextSummarySlot`/`releaseContextSummarySlot` 成对管理 `contextSummaryRunning`。同期修掉三个实现缺陷：按字节截断切坏 UTF-8（改按 rune）、`context_summary_model` 读取未接线、哨兵脚本 GBK 打印崩溃与异常时源码不还原。生产验证 0.2.31 `.so` sha256 与本地 zip 逐字节一致、14 插件 STATE_UNCHANGED、容器未重启、摘要全链路日志闭环（`pending_summary=true` → `context summary ready` → `summary_injected=true`）。**未闭环**：摘要质量未做人工评读（需同会话开/关 A/B）、`context_summary_model` 生产未配置、部署后 TTFT 样本仅 31 条 ⇒ 「无回归」只是方向性结论。文档：`doc/3-实施/2026-11-29_003000_qwenwork保留摘要上下文压缩_实施总览.md`。


- 2026-11-28：qwenwork-provider 0.2.30 稳态复核 —— 「残余首字 >10s」判定属上游侧**：0.2.30 生效后 49 分钟内 515 次裁剪事件、440 次与用量流 ±6s 对齐；TTFT p50 3,136ms / p90 11,396ms。分段计时显示上游模型服务本体占 94%~97%，边缘 CDN ~0.4~0.5% ⇒ 残余长尾属上游侧，插件侧无干预空间。用户原话场景（45~71 万 token 输入、首字 30s/160s）结构性消除（924 条 → 0 条；首字 >30s 0 条；max 20.5s）。**纪律**：并行会话共享 git index，commit 前必须 `git diff --cached --name-only` 核对暂存范围，只提交自己产生的文件。文档：`doc/5-tests/2026-11-28_234000_qwenwork首字延迟_0.2.30稳态复核.md`。


- 2026-11-28：热更新内存基线累积根因检查（只查未改码）**：用户判断成立——不是请求级泄漏，是 Go c-shared 镜像不可卸载导致常驻基线被逐版抬高（`loader_unix.go:188-192`）；shadow 是内容寻址（`shadow.go:576-581`），同 digest 复用同路径、`dlopen` 返回同一 handle ⇒ 只有版本变更才 +1 image。`memory_limit.go` 的设计假设是 8 个 runtime × 128MiB ≈ 1GiB（容器 2GiB），实际 30 image ⇒ 3.84GiB 软上限远大于容器上限。修法三层：插件侧补 qwenwork 5 个守卫 + 新增静态接线测试。**未闭环**：生产实测未做（SSH 公钥未授权 `Permission denied (publickey,password)`，端口 18998），本轮未改任何代码。文档：`doc/4-bugs/2026-11-28_231500_插件热更新Go-cshared镜像不可卸载致内存基线累积根因与修复方案.md`。


- 2026-11-28：traework-provider 0.5.63 —— 「推理请求很慢」根因（open 看门狗超时后重发上游请求），已上线**：TTFT 锐利集中在 33~36s（台阶率 8.97%）。排除七项后定位根因：宿主 `host.http.do_stream` 同步阻塞到上游响应头才返回 `stream_id`（`internal/pluginhost/http_bridge.go` 的 `doHTTP → client.Do`，宿主 `ResponseHeaderTimeout` 与 `client.Timeout` 双为 0，open 可无限等），插件 `hostBridgeOpenTimeout` 是唯一兜底，而旧降级路径超时后**放弃宿主侧仍在等待的 open 并重发一次完整上游请求**（1.2~2.5MB 全量重传）⇒ 同一逻辑请求在上游变两份；生产 8/8 降级事件逐条满足 `ttft ≈ 预算 + 第二次直连耗时`，台阶随预算移动（30s→33~36s、120s→123~126s）是决定性判据。修复：0.5.62 看门狗 30s→120s + 补显式降级日志；0.5.63 区分「看门狗超时如实报错、不重发（交 executor 换号）」与「非超时桥故障仍降级直连（只发一次不放大）」，默认预算 120s→180s（高于上游尾部 101s，只兜永久挂起），新增配置项 `host_bridge_open_timeout_seconds`。该看门狗此前在全部 `*_test.go` 零引用，是 30s 白等长期无人发现的根因。生产按部署时刻 09:42:47Z 切分：部署前 open 异常 19 条、部署后 0 条，120s 档 6.4%→3.7%。**教训**：install 路由是 `POST /v0/management/plugin-store/{id}/install`（`/plugin-store/install?id=` 恒 404）；registry 推送后 raw CDN 有延迟但宿主 store 可能已更新，带 `?version=` 直接装即可；`grep`/`awk` 在 PowerShell 双引号 ssh 里会被本地解析，复杂逻辑一律写脚本传上去执行；直测上游复用连接会因 body 未读净产生 `ResponseNotReady: Request-sent`，测响应头须每次新建连接；`darwin/arm64` 矩阵常态 cancelled，需 `allow_partial=true` 才让 Release 跑起来。文档：`doc/4-bugs/2026-11-29_014500_traework首字长尾归因_连接级响应头压制与预算未覆盖上传.md`。

- 状态：活跃维护中。registry.json 现为 18 插件全景（17 Provider + 1 用量统计）；README 介绍范围已收敛为六插件。**2026-11-14 doubao-provider 以工作模式管线 0.1.7 重新上线，0.1.8 面板重写与账号导入导出、0.1.9 书签一键授权（替代手工粘贴 Cookie）、0.1.11 面板测试模型改插件别名目录并修 conversation_mode 整数类型均已上线并热重载**。
- **生产主机（2026-11-07 起）= 45.207.222.65（`cpa-server`，端口 18998），254（`cpa-server-new`）已弃用**：用户明示「254 已经放弃，改回 65 为主服务器」，全部域名已解析到 65，254 只剩 mysql+nginx（CPA 已停）。部署/验收一律打 65，管理密钥用插件配置 `cpa_management_key`，账号在 `auth-dir=/CLIProxyAPI/mysqlstore/mysqlstore/auths`（62 个）。
- **2026-11-07 ~ 11-08 生产历史批（已过期，仅存档）**：11-07 01:27 在 65 完成 11 插件全量对齐启用（workbuddy 0.21.9 / coze 0.7.4 / qoderwork 0.12.6 / workbuddy-ai 0.1.35 / token-usage 0.2.8 / traework 0.5.7 / qoder-ai 0.1.35 / zcode 0.3.5 / copilot 0.1.12 / qwenwork 0.2.13 / cursor 0.1.7 首次安装；install 前 5 个 `registered=false` 是「该版本 .so 从未加载」）；11-07 19:40 max_tokens 最小干预批次（workbuddy-ai 0.1.37 / qoder-ai 0.1.37 / qoderwork 0.13.5 / traework 0.5.13 / zcode 0.3.7 / qwenwork 0.2.15）；11-07 20:33 workbuddy 0.21.12→0.21.13；11-07 21:25 workbuddy-ai 0.1.38 / traework 0.5.14 / qoderwork 0.13.7；11-08 14:51 traework 0.5.18→0.5.19。**管理 API 端口是 8317（18998 是 sshd）**。2026-10-25 更早批次（zcode 0.3.1 / qoderwork 0.12.1 / traework 0.5.1 / workbuddy 0.21.2 / cursor 0.1.6 / qoder-ai 0.1.31 / coze 0.6.2 / qwenwork 0.2.9 / copilot 0.1.11 / workbuddy-ai 0.1.30）已过期。
- 活动工作区：F:\cpa-plugin
- 当前时间：2026-12-12 (GMT+8)

## 活动会话进展摘要


- 2026-11-28：glm-provider 0.2.9 / 0.2.10 —— 面板测试可选模型 + 积分展示**：GLM 积分端点只有 `GET /chatglm/user-api/user/info` 命中（`result.member_info.left_score`），无 workbuddy 那套 billing API ⇒ 照搬「懒加载 + 卡片形态」；`/credits?auth_id=` 恒报 `auth_id required`——`normalizeMgmtSubPath` 只从 `url.Parse(req.Path)` 取查询串，宿主可能只下发纯路径、查询在 `req.Query` ⇒ 0.2.10 加 `mergeRequestQuery` 合并两源。后端 `handleMgmtTest` 早已支持 `model` 字段，只是面板没传 ⇒ 加 `.modelsel` 下拉随 `/test-active` 提交。**注意**：积分实时回源未缓存，账号多时会并发请求，量大需加短 TTL。


## 交接档案（自 PROJECT_CURRENT 迁入）
### - **本会话（2026-12-13 12:00 - 15:45）：doubao-provider 1.3.3 请求阶段模型重构，修掉「带续接字段即被拼成视频确认形态」导致的 503 auth_unavailable（已发布上线、热重载生效、未重启容器）**：
  - **需求**：用户原话「修复一下doubao的问题, 我们之前对于推理请求的处理肯定有问题, 参考doujie-oauth重新实现一下, 我们之前写的逻辑不规范。」报错原文 `503 auth_unavailable: no auth available (providers=doubao-provider, model=test; last upstream error: 上游拒绝了请求参数：请确认 Content-Type 为 application/json 且请求体结构完整)`。
  - **根因（真实上游逐形态探针 12 组决定性确认）**：`doubao/completion.go` 旧 `buildCompletionRequest` 用 `!resume.isZero()` 反推「视频确认轮」，客户端带任意续接字段即把工作 / 文本形态换成确认形态（`option` 换 `buildConfirmOption`、`ext` 换 `confirmExt()`、`client_meta` 丢 `local_conversation_id`），上游回 `710020202 common invalid param`，宿主呈现 503。实测硬性事实：工作形态任何续接点组合都不触发 710020202；确认形态硬性要求 `conversation_id` 非空（`section_id` / `last_message_index` 由上游自行补齐）。
  - **实现（架构重构，非补丁）**：新增 `doubao/request_stage.go`——`requestStage` 三态（`stageFirstTurn`/`stageContinuation`/`stageVideoConfirm`）、`requestIntent{Stage, NeedCreate}`、`newRequestIntent`、`validateRequestIntent`、`requestInput`、`newRequestInput`；形态只由 `intent.Stage` 决定，形态与续接点彻底解耦。同时消除两处同源反模式：needCreate 与阶段双轨推导（收进 `requestIntent`）、阶段硬编码却仍接受续接点实参（`buildCompletionRequest` 只接受 `requestInput`）。同步改 `executor_failover.go`（`failoverParams`）、`video_chain.go`、`protocol.go`、`active_ping.go`、`executor.go`、`executor_stream.go`。
  - **验证**：新增 `doubao/request_stage_test.go`（5 用例）；`go build`/`go vet`/全量 `go test` 全绿（约 113s）；19 文件字节级 UTF-8/LF/无 BOM 核验 + `gofmt` 内容比对一致；**变异证明**（把 `stageContinuation` 改回 `stageVideoConfirm` 还原旧缺陷 → 新测试立即失败并精确指向 `chat_ability` 混入 / `agent_mode` 为 nil / `model_item_key` 为空）证明测试非恒绿；重构中途引入的真实回归（删 `videoParamsOf` 后确认轮 duration 变 0）被 `TestBuildConfirmOptionUsesRequestedParams` 抓出并在入口统一 `normalizeVideoParams` 修复；**真实上游复验**走完整 `collectCompletionWithResume`：`CHAIN first` 与 `CHAIN work-resume` 的 conv 相同（真续接）、`CHAIN work-sectOnly` 成功（旧实现必报 710020202）。6-review `doc/6-review/2026-12-13_152000_doubao请求阶段模型重构_6-review.md` → **STYLE: PASS**。
  - **发布链路**：代码 commit `99c65b1` 已推送 → tag `doubao-provider-v1.3.3` 已推送 → CI run `49079984848`（`Test (doubao)` success 含 race、5 平台构建 success、`darwin/arm64` 因 macos-14 runner 缺失被取消属 allow_partial 常态、**Release job success**）→ Release `480175437` 6 资产 → `download-release-assets.py` **ALL CHECKSUMS OK**（5/5）→ `publish-assets.py --allow-missing` 写 registry version=1.3.3 + 5 平台 sha256/size → `validate-registry.py` 19 插件 schema v2 通过 → registry commit `a33a1c4` 已推送 → 经 GitHub API 复验远端 `main` registry version=1.3.3、5 平台资产 URL 全部 206 且 Content-Length 与 registry size 逐条一致。
  - **生产生效（未重启容器）**：install 前启用态快照 `configured/registered/enabled/effective_enabled` 全 true、落盘 v1.3.2 → `POST /v0/management/plugin-store/doubao-provider/install` HTTP 200 `version=1.3.3` `restart_required=false` → 日志 `plugin hot reloaded plugin_id=doubao-provider active_version=1.3.3 retired_version=1.3.2` → 落盘 `.so` sha256 `4b7eee2ce3a5517c0c19d820f74020685bb89c03f336da74d15afb82987f6b99` 与 Release zip 内 `doubao-provider.so` 逐字节一致 → install 后启用态四字段仍全 true → 容器 `restart=0`、`StartedAt` 仍是 `2026-12-11T19:35:17Z`。
  - **生产复验（503 消除）**：宿主 `POST /v1/chat/completions` model=`test` 首轮 200「我还没有你的名字记录，你可以告诉我，我帮你记住。」；带 `conversation_id` 续接 200「我叫豆包。」；**两轮 `conversation_id` 完全相同**（`38460154078564866`，证明真续接同一上游会话而非新开会话恰好成功）；复验窗口内 `auth_unavailable`/`710020202` 命中计数 **0**；`/v1/models` 17 条、doubao 侧 `test`/`doubao/deepseek-v4-flash`/`test2` 无异常。
  - **生产复验第二轮（多形态覆盖，顾问要求补证）**：首轮复验只覆盖「仅带 `conversation_id`」，本轮逐个复验 5 种原始失败可能形态 —— A 完整三元组顶层 200 且 conv 与首轮相同「我是豆包。」、B 完整三元组放 `metadata` 200 且 conv 相同「豆包」、C 仅 `section_id` 200 上游另建会话但**不报 710020202**、D 仅 `conversation_id` 200 且 conv 相同、E `POST /v1/responses` + 续接点 200 且 `metadata` 带回 `conversation_id`/`section_id`/`last_message_index`；首轮响应实测带回完整三元组（`conversation_id=38460184678663938`、`section_id=38460184678664194`、`message_index=1`）；第二轮窗口内 503/710020202 命中计数仍 **0**。
  - **文档计数修正**：经 `git show --name-only --format= 99c65b1` 复核，真实改动为 **20 个 Go 文件**（新增 2、修改 18，生产代码 9 / 测试 11）+ 2 份文档 + VERSION/CHANGELOG；此前 Bug 文档写「19 个改动文件」、6-review 写「18 个 Go 文件（生产 7 个）」，均已按 git 真值改正。
  - **文档**：Bug 主文档 `doc/4-bugs/2026-12-13_140000_doubao推理请求带续接字段即被拼成视频确认形态503根因与修复.md`、6-review `doc/6-review/2026-12-13_152000_doubao请求阶段模型重构_6-review.md`、测试记录 `doc/5-tests/2026-12-13_154000_doubao-provider1.3.3请求阶段模型重构_测试记录.md`。
  - **遗留**：视频确认轮（`stageVideoConfirm`）生产端到端未实测（需真实视频链路触发）；doujie-oauth 的 `aid`/UA/CSRF/端点参数差异未验证未吸收；**生产目录历史 `.so` 清理已于 2026-12-13 15:32 完成（见下方「生产插件目录历史 .so 清理」条目）**；**生产管理密钥与第三方 api-key 经用户裁定不轮换，保持原样**。


### **本会话（2026-12-13 13:30 - 14:35）：deveco-provider 0.1.4 折叠共享配额池，消除面板重复条目（已发布上线、热重载生效、未重启容器）**：
  - **需求**：用户原话「这个面板好像有重复, 并且我们好像无法使用: bad response status code 400, message: unknown provider for model test2 … (model_not_found)」。
  - **面板重复根因（生产原始 JSON 全字段探针决定性确认）**：上游 `POST https://cn.devecostudio.huawei.com/sse/codeGenie/queryUsageQuota` 的 `data.userHourly.usage` 是 **25 键 map**；value 字段 union 仅 `["remaining","total","used"]`；25 键的取值签名只有 **1 个**（`{total:100000000, used:282, remaining:99999718}`）；`data.userMonthly.enabled=false`、`data.userWeekly.enabled=false`，只有 `data.userHourly.enabled=true`、`periodHours=24`。即 25 个模型名是**同一个账号级 24 小时配额池的命名变体**，字符归一化无法消除。
  - **修复**：新增 `deveco/quota_fold.go`（112 行）：`quotaUsageSignature` 用 `strconv.FormatFloat(v,'f',6,64)` 三值拼签名（避免浮点格式化差异拆组）→ `foldQuotaUsage` 按签名分组 → `buildQuotaPool` 代表名取字典序最小项、其余进 `Aliases` → `quotaPoolLabel` 输出「{Name}（与 N 个模型名共用）」。折叠落在**共享快照层**（`fetchQuota` 内，`quotaSnapshot.Models` 类型由 `[]quotaModelUsage` 改 `[]quotaPool`），使插件面板（`panel.html`）与宿主配额契约（`quota.go`）同时受益，避免只在渲染层去重导致宿主 UI 仍重复。`panel.html` 新增 `.pb-alias` / `.pb-alias-list` 样式，别名以「、」连接折叠展示，单池时标注「账号级共享额度」徽章。
  - **验证**：`python -X utf8 scripts/cgo-shim-build.py deveco` → build / vet / test 全绿（`all green (deveco)`）；新增 `test/deveco/quota_fold_test.go`（168 行，6 用例：共享池折叠 25→1、不同取值不误合并、输出排序、空输入、池标签、宿主配额契约按池输出）；另在仓库内临时副本用 `CGO_ENABLED=0 go test -run "Quota" -v ./...` 真实执行 6 个新用例全部 PASS（验证后副本已删除）。行数基线：`deveco/` 最大 `stream.go` 195 行，无文件超 200 行；`gofmt -l deveco/ test/deveco/` 无输出（顺带修正 0.1.3 遗留的 `test/deveco/auth_bridge_test.go:255` 字段对齐缺空格，1 行）。6-review `doc/6-review/2026-12-13_160500_deveco-provider配额池折叠_6-review.md` → **STYLE: PASS**。
  - **发布链路**：代码 commit `0053563`（8 文件 +318/−44）已推送 → tag `deveco-provider-v0.1.4`（annotated，指向 `0053563`）已推送 → CI run `49075740813`（`Test (deveco)` success、5 平台构建 success、`darwin/arm64` cancelled 属 allow_partial 常态、**Release job success**）→ Release `480147833` 产出 6 资产（5 平台 zip + checksums）→ `download-release-assets.py 0.1.4 deveco-provider` 下载并 `ALL CHECKSUMS OK` → `publish-assets.py deveco-provider 0.1.4 --allow-missing` 写入 registry 5 平台 size/sha256 → registry commit `b903ed8` 已推送（`validate-registry.py` 19 插件 schema v2 通过）。
  - **生产生效（未重启容器）**：install 前 `configured/registered/enabled/effective_enabled` 全 true、落盘 `deveco-provider-v0.1.3.so`；`POST /v0/management/plugin-store/deveco-provider/install` → HTTP 200 `restart_required:false`；日志 `plugin hot reloaded plugin_id=deveco-provider active_version=0.1.4 retired_version=0.1.3`；落盘 `/CLIProxyAPI/plugins/linux/amd64/deveco-provider-v0.1.4.so` sha256 `33ef272e87a9ebbd…f62d3f` 与本地 Release zip 内 `deveco-provider.so` **逐字节一致**；install 后启用态四字段不变；容器 `RestartCount=0`、`StartedAt` 仍是 `2026-12-11T19:35:17Z`，**未重启**。
  - **生产验收（折叠生效已实测）**：`/accounts` 返回 `models` 长度 **1**、代表名 `DeepSeek-V4.1-Flash-1017`、`aliases` **24 个**、`total=100000000 / used=357 / remaining=99999643`；公网面板 `https://cpa.luode.vip/v0/resource/plugins/deveco-provider/panel` 返回 200 / 35,407 B；浏览器在公网面板页内用**生产真实 `/accounts` 负载**驱动面板原生 `renderSummary()` + `card()` 渲染（绕过管理密钥登录墙，不接触任何凭据），DOM 实测 `.pb` 配额行 **1 行**、`.pb-alias-list` **1 行**、徽章含「账号级共享额度」、1920×919 视口 `overflowX=false`；桌面尺寸截图确认面板无重复行、折叠别名区布局正常。宿主 `auth-url` 返回公网地址 `https://cpa.luode.vip/v0/resource/plugins/deveco-provider/login?state=…`，该公网桥接页实测 **HTTP 200 / 6,244 B**、`<title>DevEco 账号授权</title>`。
  - **`test2` 400 的责任边界（宿主行为，非插件缺陷，插件侧未做任何缓解）**：宿主 OAuth 模型别名保存后**异步重注册模型路由表**，与别名表发布是两条独立链路，存在 **3~8 秒传播窗口**。决定性实验：新增 `test3` 后立刻调用 → `unknown provider for model test3`，3 秒后同一别名 → 成功；第二次实验（`test4`/`test5`）复现同现象。new-api 日志（13:34:34）记录该 400，cpa 容器日志 13:35 区间无 `model_not_found` 关键字。**当前生产 `test2` 已完全可用**：cpa 内网 `POST /v1/chat/completions` model=`test2` 连续 3 次 200（返回 `DeepSeek_4_1_Flash_1017_w8a8_clone-1.0.0`，内容 `Hello! How can I help you today?`）；cpa 公网 `https://cpa.luode.vip/v1/chat/completions` 连续 2 次 200；`GET /v1/models` 共 17 条、`test2` 存在、`test*` 仅剩 `test2` 与 doubao 自带 `test`（实验残留 `test3`/`test4`/`test5`/`test6` 已移除并通过 `touch` 凭据文件触发重载验证全部恢复 NOT_FOUND）。未实现 credential-file-touch 类胶水补丁。
  - **文档**：`doc/6-review/2026-12-13_160500_deveco-provider配额池折叠_6-review.md`（STYLE: PASS）。
  - **未验证/遗留**：仍无真实华为账号在浏览器侧完成「打开桥接页 → 安装书签 → 华为页面取票 → 换票落盘」的端到端成功证据（需用户实际点击）；固定书签不带 state，靠 `adoptPendingBridgeSession` 认领最近待完成会话，多用户/多弹窗并发仍有理论串号风险，本轮未扩大改动处理；折叠的已知局限是若两个**真正独立**的配额池恰好 `(total,used,remaining)` 完全相同会被误合并（取值不同的池不会被误合并，已由 `TestFoldQuotaUsageKeepsDistinctPools` 覆盖）；上游 `userMonthly`/`userWeekly` 当前 `enabled=false`，插件按 hour 窗口输出。



### **本会话（2026-12-13 05:35 - 05:46）：deveco-provider 0.1.2 书签一键授权替代 F12 复制 tempToken（已上线、热重载生效、未重启容器）**：
  - **根因/实现**：宿主 SDK 在 `MethodAuthLoginStart`/`Poll` 返回错误时统一报 `failed to generate authorization url`，入口必须返回桥接页 URL + 轮询状态；新增 `auth_bridge*.go` 等书签闭环（TTL 15 分钟），token 走 URL fragment + 同源头 `X-DevEco-TempToken` 不入 query，`bridgeURL` 优先宿主 BaseURL，删 `manual_*.go` 链路，面板改三步引导。
  - **验证/发布**：`cgo-shim-build.py deveco` 全绿（含 `auth_bridge_test.go`）；代码 `18cb18f` + registry `a2086e7` 已推送，CI `49029183111`、Release `479860497` 6 资产 OK，5 平台（缺 darwin_arm64 用 `--allow-missing`）。
  - **生产生效**：install 200 `restart_required:false`，`hot reloaded active_version=0.1.2 retired_version=0.1.1`，落盘 `.so` sha256 `1359a9c9…` 与 zip 一致，accounts/panel 200，`RestartCount=0`。**遗留**：无真实华为账号端到端换票证据；固定书签靠 `adoptPendingBridgeSession` 认领，多弹窗并发有理论串号风险。

### **本会话（2026-12-13 05:00 - 05:25）：doubao-provider 宿主模型目录排除不可路由上游代号（v1.3.2，已发布上线并热重载生效，未重启容器）**：
  - **需求**：用户报「模型好像不对，再检查一下」并附两张截图，确认宿主模型下拉框出现 doubao/anceba、doubao/ances brs、doubao/4tbp 等乱码代号；用户确认「按方案修复并发布」。
  - **根因**：`model.for_auth` 的 `catalogueWithUpstream` 把上游 `/alice/basic/launch` 的 `model_list` 代号经 `mergeModelInfo` 合并进宿主可见目录，这些代号不可路由、选中即失败；只应作为测试弹窗 `upstream_models` 诊断字段。
  - **实现**：`catalogueWithUpstream` 删除 `cachedUpstreamModels` 合并与 `mergeModelInfo`，只返回 `catalogueModels()`；保留 `refreshWorkModels(sa)` 让工作模式新增模型仍进别名目录；`model_discovery_test.go` 旧合并测试改写为排除契约，`models_test.go` 新增 `TestModelForAuthExcludesUpstreamCodes`。
  - **验证**：`cgo-shim-build.py doubao` 全绿（go test 106.738s），3 个改动 .go CRLF/UTF-8 无 BOM、bareLF=0、git diff --check exit 0；变异证明（混入 doubao/ogt 后定向测试失败、字节备份恢复后通过）；6-review STYLE: PASS（router 推导 STYLE-01/02/03/04/08/09）；版本 1.3.1→1.3.2。
  - **发布链**：代码 commit `16bc827` + registry commit `1f935c2` 已推送，tag `doubao-provider-v1.3.2` 已推送；dispatch CI run `49027082677`（Test(doubao) success、5 平台构建 success、darwin/arm64 按 allow_partial cancelled 属常态、Release success），Release `479847176` 6 资产、下载 `ALL CHECKSUMS OK`；registry 按 commit SHA `1f935c2` 经 GitHub API 远端核对 version=1.3.2。
  - **生产生效（未重启）**：install 200 `restart_required:false`，日志 `hot reloaded active_version=1.3.2 retired_version=1.3.1`，落盘 `.so` sha256 `84bb7a57…f05f` 与本地 Release zip 内 `.so` 逐字节一致；启用态全 true，容器 `RestartCount=0`。
  - **生产复验**：宿主 `/v1/models` 修复前 doubao 前缀 28 个（含 17 个乱码代号），修复后仅 2 个干净条目、`garbled_codes=0`；插件 `/models` 返回 19 个干净别名、`garbled_in_clickable=0`、`upstream_models` 保留 26 条。用户报告现象已消除。

> 由 cpa-plugin 本地归档脚本自动迁入，新条目置顶、只保留最近 20 条。当前交接点仍以 `PROJECT_CURRENT.md` 为准。

### **本会话（2026-12-13 05:00 - 05:10）：deveco-provider 0.1.1 授权修复 + 面板改进，已发布上线并热重载生效（未重启容器）**：
  - **需求**：用户四项反馈 —— ①授权回调没成功/登录失败；②面板不再展示「当前配置」；③补插件图标；④面板加导入导出且账号数据持久化。用户明确授权修复方向选「手动复制回调」。
  - **逆向结论**：官方浏览器授权最后一跳把 tempToken 回投到用户**本机** loopback（回调 host 硬编码 `http://localhost:`、port 仅纯数字），华为服务端不会把 tempToken 发到远程服务器；远程部署下插件监听的 loopback 端口用户浏览器不可达，这是原始登录失败根因。tempToken 换取链（temptoken/check → jwToken/check）完全在服务器侧完成，只需人工搬运 tempToken。
  - **实现**：删缺陷桥接（曾把 code 当 tempToken）；新增 `manual_login.go`/`manual_parse.go`/`manual_submit.go` 手动回调链路，支持回调 URL/query/表单/裸 token/temptoken XHR JSON；`checkManualCallback` 校验 siteId 出现必须为 1、code 仅作归属校验绝不当票据；原生 `handleStartLogin`/`handlePollLogin` 改为引导面板（不再监听不可达 loopback），loopback 子系统保留给本地部署；面板加手动 tempToken 粘贴 UI（`login/submit`）、删「当前配置」（后端 `/config` 路由同删）、补导入导出且导出 JSON 用 `exportPayload` 包裹可回灌。
  - **验证**：`gofmt` + `python scripts/cgo-shim-build.py deveco` build/vet/test 全绿；镜像测试覆盖 URL/裸 token/JSON 解析、code 不作票据、siteId==1、导入导出 round-trip；面板首屏截图确认手动授权框/导入导出/无配置卡。
  - **发布链路**：代码 commit `955a873`（16 文件显式列出，避开并行会话改动）→ dispatch CI run `49024993852`（Test 全 success、5 平台构建 success、darwin/arm64 cancelled 属 allow_partial 常态、Release job success，Release id `479833039`）→ 下载 6 资产 `ALL CHECKSUMS OK` → registry commit `a8c6116`（5 平台 sha256/size 同步）→ 远端 raw registry version=0.1.1、logo 正确、5 URL 全 200。
  - **生产生效（未重启）**：install HTTP 200 `restart_required:false`（source `source-636fa01121af`）；日志 `plugin hot reloaded plugin_id=deveco-provider active_version=0.1.1 retired_version=0.1.0`；落盘 `.so` sha256 `dc7d04bc…c5c80c5c` 与 release zip 内逐字节一致；accounts/panel 均 200；启用态 `configured/registered/enabled/effective_enabled` 全 true 保持不变；logo 更新为 `https://developer.huawei.com/favicon.ico`；生产面板与本地 `deveco/panel.html` 字节级一致（sha256 `b0dc4515…41bcb8`）；容器 `RestartCount=0`、started 仍 `2026-12-11T19:35:17Z`。
  - **未验证/遗留**：手动 tempToken 流程尚无真实账号端到端换票成功证据（仅本地编译/单测 + 协议探针验证过换取链）；图标尚无宿主侧栏渲染截图（URL 200 + registry logo 已验证）。工作树含多会话改动，本轮提交只纳入 deveco 文件与 registry。

### **本会话（2026-12-13 03:41 - 04:55）：doubao-provider 推理模型测试误用视频文案修复（v1.3.1，已完成发布、热重载与生产复验）**：
  - **需求**：用户报「我们用的是推理模型，不是视频生成，不应该出现这个」，截图为生产面板对 `doubao/deepseek-v4-flash` 测试返回「视频两段式…能否真出片」。
  - **根因**：面板测试内核原只为生视频设计，工作模式推理模型加入测试目录后未分流——提示词池只有 video、成功判据是视频专用 ACK、文案写死视频两段式、`testModeForModel` 走 `modeForAlias` 丢失 WorkMode 字段。
  - **实现**：`active_ping.go` 加 text 提示词组 + `isVideo` 分流判据 + `activeTestSuccessMessage`；`models.go` 的 `testModeForModel` 复用 `modeForModel`；`panel.html` 注释改能力中性。
  - **验证**：`cgo-shim-build.py doubao`（build/vet/test）全绿约 108s；新增 `active_ping_work_model_test.go` 覆盖文案无视频词、文本提示词、工作模式模型键、纯思考块判成功，变异证明通过；6-review STYLE: PASS。版本 1.3.0→1.3.1。
  - **补强**：评审发现推理模型可能只回思考块，原 `runActiveTest` 仅凭非空文本判输出会误判失败——新增独立 `sawOutput` 命中位（输出与预览分开记），历史 `var(...)` 块改逐行声明，并补纯思考块回归用例。
  - **提交**：`9a33a4f`（首轮 10 文件）+ `233673c`（纯 reasoning 补强）已推送；registry 发布 1.3.1 资产索引 `b88c177` 已推送（对象级替换仅暂存 doubao 条目，其它会话 deveco logo 改动保留在工作区未纳入）；Bug 文档生产验证结论本轮补记后一并提交。
  - **发布与生产验证（已完成）**：CI dispatch run `49023164448`（`Test (doubao)` success、5 平台构建 success、`darwin/arm64` 按 `allow_partial` cancelled 属常态、Release job success），Release `doubao-provider-v1.3.1` 6 资产 `ALL CHECKSUMS OK`，registry `b88c177` 经 commit SHA 远端核对 version=1.3.1。生产 install 200 `restart_required:false`，日志 `hot reloaded active_version=1.3.1 retired_version=1.3.0`，落盘 `.so` sha256 `cf9c31f4…c77dbb` 与本地 Release zip 逐字节一致；启用态全 true、容器 `RestartCount=0` 未重启。面板资源 200/61772 B。**生产实测复验**：`POST /test-active` 用 `doubao/deepseek-v4-flash` 返回 `ok:true`，文案 `测试成功 (模型: doubao/deepseek-v4-flash, 能力: text, 耗时: 3.878s)：模型已正常返回结果：391**` —— 明确标注「能力: text」，不含「视频/两段式/出片/续接点」，用户报告现象已消除。

### **本会话（2026-12-13 04:00 - 04:55）：minimax-provider 积分耗尽自动禁用与签到恢复闭环（v0.2.26，已发布上线并热重载生效）**：
  - **需求**：用户原话「MiniMax 积分额度用完就应该禁用账号, 等签到后积分够了再自动开启, 就和workbuddy、trae这些插件一样。」用户问答卡两项均选推荐项（阈值沿用 workbuddy、只管 OAuth 账号），并明确「开始实施」。
  - **实现**：新增 `minimax/internal/plugin/credit_disable.go`（20/50 三档分级 + 归属标记直写物理 auth 文件 + `fetchSignin` 探活恢复 + 2h 陈旧快照校验 + 10min 周期扫描）；新增 `instance_guard.go` 与 `instance_pid_{unix,windows}.go`（tmpfs 标记 `cpa-minimax-provider-instance`，`main.go` init 登记）；`auth.go` 建模三归属键防续期擦除；`oauth_quota.go` 的 `strOrNumField` 兼容数字形态积分（避免积分 0 不禁用）；`plugin.go` 并列启动/注销积分扫描任务。
  - **验证**：`gofmt` + `go build ./...` + `go vet ./...` + `go test ./... -count=1` 全绿（BUILD/VET/TEST_EXIT=0，internal/plugin 15.196s）；新增 `credit_disable_test.go` 12 顶层用例覆盖 VP-2~VP-9 与保活档恢复/陈旧快照/字段保留/归属隔离。
  - **文档**：需求主文档、实施总览（状态回填已完成）、测试记录、`6-review`（STYLE: PASS）均已落盘。
  - **发布链路（全链收口）**：VERSION/CHANGELOG bump 0.2.25→0.2.26（`main.go` 保持 `0.0.0-dev` 由 CI `-ldflags` 注入）；代码 commit `9a12ee8`（16 文件显式列出，避开 doubao/free/lobster 等并行改动）→ push → dispatch CI run `49023678933`（`Test (minimax)` success、5 平台构建 success、`darwin/arm64` cancelled 属 `allow_partial` 预期、**Release job success**）→ Release tag `minimax-provider-v0.2.26`（ID 479824819，5 平台 zip + checksums）→ 下载资产 `sha256sum -c` 5/5 OK → registry commit `46b2e43` push → 远端 raw 验证 version=0.2.26、5 平台 size/sha256 全 OK、无 0.2.25 残留 **FINAL ALL PASS**。
  - **生产部署与验收（已完成，未重启容器）**：install 前快照 `configured/registered/enabled/effective_enabled` 全 true（启用组）；宿主 registry 缓存延迟约 4 分钟（前 7 次 502 `version 0.2.26 not found`，第 8 次 HTTP 200），source `source-636fa01121af` 动态取得且未硬编码；日志 `plugin loaded` + `plugin registered` + `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.26 retired_version=0.2.25`；落盘 `minimax-provider-v0.2.26.so` sha256 `b0c0f12d0fc2a6a0b0b374b716aca1029c43a8ac61a21a94e9b83f67259fc6b9` 与本地 release zip 内 `.so` **逐字节一致**；启用态快照逐字段 diff 为空（`STATE_UNCHANGED`）；accounts 200（4,957 B）/ panel 200（33,514 B）；容器 `Up 25 hours`（**未重启**）。
  - **交接点**：生产真实禁用/恢复行为待自然流量观测（按「等自然流量，先收手」约定，不主动造流量）；本轮临时脚本（本地 10 + 宿主 11）已清理。

### **本会话（2026-12-13 03:20 - 03:40）：deveco-provider 0.1.0 首次发布 + 生产热重载生效**：
  - **需求**：用户原话「请按仓库发布链路生成 deveco-provider 产物、补 registry 条目并通过宿主热重载生效」。
  - **发布链**：dispatch CI `plugin=deveco-provider version=0.1.0 allow_partial=true`（run 49015737405，head 9704e724），Release 479768698 建 tag `deveco-provider-v0.1.0`，5 平台 zip + checksums（darwin/arm64 因 runner 取消按 allow_partial 丢弃）；`sha256sum -c` 5/5 OK；registry 条目由本地带真实 sha256 一次写入（`7a92bb3`），远端验证 FINAL ALL PASS。
  - **生产生效**：`plugin-store install` HTTP 200 `restart_required=false`（source `source-636fa01121af` 动态取得）；新插件首次安装走 `plugin loaded` + `plugin registered`（非 hot reloaded 属正常），`configured/registered/enabled/effective_enabled` 全 True；落盘 `.so` sha256 `ba7e1d87…4a5ee` 与 release zip 内逐字节一致；accounts/panel 均 200；容器 RestartCount=0（未重启）。
  - **插曲（已闭环）**：本轮曾误把空 artifacts 的 registry 占位条目推上远端（`7d827d7` 由并发会话修复移除）；生产源经探测（minimax/lobster 0.4.1 install 200）确认未整体失效，仅在 assets 就绪后才写入带真实 sha256 的完整条目，最终态正确。

### **本会话（2026-12-13 03:30 - 03:55）：lobster-provider 模型别名路由修复（v0.4.2，已发布上线并热重载生效）**：
  - **需求**：用户原话「Lobster-provider的模型别名设置好像有问题, 我们这样设置后, free、deepseek-v4.1-flash好像无法使用。」
    附带检查：用户追问「opencode是不是也有这个别名不生效的问题, 也检查一下」。
  - **根因**：宿主把同名客户端模型合并为跨 provider 候选池，再按凭据级 `auth.Attributes["priority"]` 最高档筛选；
    lobster 凭据未设 priority（等价 0），在选路阶段即被剔除 —— 不是上游调用失败。
    `plugins.configs.lobster-provider.priority: 100` 是插件实例注册配置，不写入凭据 priority，不参与凭据选路。
  - **实现**：用宿主 ModelRouter 能力（capability key `model_router`，RPC `model.route`）把执行 provider 锁定为 lobster；
    新增 `lobster/router.go`（355 行）+ `router_test.go`（11 用例），`plugin.go` 声明能力与分派，
    `oauth.go` / `models.go` 在 `auth.parse`、`model.for_auth`、`model.static` 三处刷新别名快照（整体替换，空表不留旧快照）。
    只认领 lobster 频道独占且上游可服务的别名；多频道同声明的 `free` 不争抢（用户裁决），宿主排除的 `MiniMax-M4` 不认领。
    `TargetModel` 填客户端可见别名（thinking 后缀保留），宿主执行期自动反解回上游模型。宿主第三方模块保持只读。
  - **发布链路**：代码 commit `455cb47` → CI run `49015171444`（`Test (lobster)` success、5 平台构建 success、
    `darwin/arm64` cancelled 属 `allow_partial` 已知形态、**Release job success**）→ 资产 5 zip + checksums `ALL CHECKSUMS OK` →
    registry commit `0ab7b19` → 远端验证 version=0.4.2、5 平台 size/sha256 **ALL PASS**、无旧版残留。
  - **生产部署与验收（已完成，未重启容器）**：install 前启用态快照 `configured/registered/enabled/effective_enabled` 全 true；
    `POST /v0/management/plugin-store/lobster-provider/install?version=0.4.2&source=source-636fa01121af` → 200 `restart_required:false`；
    日志 `plugin hot reloaded plugin_id=lobster-provider active_version=0.4.2 retired_version=0.4.1`；
    落盘 `lobster-provider-v0.4.2.so` sha256 `6f03312e…6685d`（8,462,720 B）与本地 Release zip 内 `.so` **逐字节一致**；
    容器 `RestartCount=0`、`started` 仍是 `2026-12-11T19:35:17Z`，**未重启**。
  - **生产行为验证**：请求 `deepseek-v4.1-flash` → tracker 记录 `provider=lobster-provider model=deepseek-flash alias=deepseek-v4.1-flash failed=false`，
    **执行 provider 为 lobster、客户端别名已正确还原为上游模型 `deepseek-flash`**（单看 HTTP 200 不足以证明承接方，故以 tracker 归属为准）；
    请求 `free` → 仍为 `provider=minimax-oauth model=minimax/MiniMax-M3.1-Flash alias=free`，符合「不抢 `free`」裁决。
  - **附带修复：registry 坏数据阻断整店安装**：首次 install 报 502 `plugins[18]: direct install requires at least one artifact`。
    根因：`deveco-provider`（并行会话占位条目，`install.artifacts` 为空数组）随本轮 registry 提交进入远端；
    宿主对**每个**条目执行 `ValidateInstallPlan`（`internal/pluginstore/registry.go:220`，报错在 `:293`），
    `type=direct` 且 artifacts 为空即判整份 registry 无效，阻断本商店**所有**插件安装。
    处置：移除该未发布条目（无 release 资产、不可安装；并行会话 deveco 源码未动），commit `7d827d7`；
    `scripts/validate-registry.py` → `OK registry.json: 18 plugin(s), schema_version=2`。
    随后并行会话自行完成 deveco 正式发布（`7a92bb3`，release 5 平台资产齐全、条目 5 artifacts），整店校验条件已恢复。
  - **opencode 附带检查（生产实测，结论与上轮一致）**：别名表有 `deepseek-v4.1-flash → deepseek-flash`（fork）与 `minimax-m4 → minimax`（非 fork）；
    两个凭据 `luode0320@gmail.com` / `luode0321@gmail.com` 均 `disabled=true`，停用原因日志为
    `OpenCode Go usage limit reached (weekly, resets in 2d 14h)` —— 官方周配额耗尽，**非别名机制问题**，恢复账号后即可生效，不需照搬 ModelRouter；
    `minimax-m4 → minimax` 为**死配置**（opencode 模型目录 44 条中不含 `minimax-m4`，实测 `contains minimax-m4: False`），本轮只报告未改生产配置。
  - **文档**：新增 `doc/2-需求/2026-12-13_040000_lobster模型别名路由失效修复需求.md`、
    `doc/5-tests/2026-12-13_040000_lobster模型别名路由_测试记录.md`（含生产验收证据）、
    `doc/6-review/2026-12-13_040000_lobster模型别名路由_6-review.md`（STYLE: PASS），后续以 commit `af1abcb` 补记发布与验收证据。
  - **未验证/遗留**：thinking 后缀别名（`deepseek-v4.1-flash(high)`）的生产端行为未单独实测；
    本轮与上一轮的 lobster / alias 一次性探针脚本已清理（本地 + `cpa-server:/tmp`），生产其余历史资产未动；
    早期部分临时脚本曾打印 OAuth token / 客户端 API key 原值（`.tmp_lobster_prio2.py`、`.tmp_lobster_cfgsweep.py`、`.tmp_lobster_aliassweep.py`），**是否轮换凭据待用户决定**。

### **本会话（2026-12-13 02:56 - 03:26）：minimax 调度器改为全池按积分降序加权轮询（v0.2.25，已发布上线并热重载）**：
  - **需求**：用户原话「积分高的优先使用，并不是其他账号就不使用了，而是积分高的优先使用，这样改积分前3高的优先使用，不要堆积一个账号使用。」「那我们改成按照积分高到底轮询使用呢?」「不能插件内部控制吗?」「插件内连从积分高的开始轮询都做不到吗?」
    经问答卡确认为**全池按积分加权轮询**（非仅限前 3 名）+ **按积分高低加权**；
    用户后两轮追问针对的是「能否在插件内部完成选号」的**能力可得性**，不是「是否接受占用全局调度槽」的代价取舍。
  - **生产根因（实测取证）**：宿主内建 `round-robin` 只在**最高可用 priority 档内**轮询（`highestPriorityAuths`）。
    生产 9 个 minimax 账号 priority 被手工分成 50/30/20/0 四档，最高档欠费降级后流量压在 30 档两号上
    （success 4671 / 2190），priority=0 的 4 个健康号 success 仅 27~29 次——含积分最高的 `ed9b`=1951.583。
  - **实现**：`minimax/internal/plugin/scheduler.go`（新增，415 行）+ `scheduler_test.go`（新增，13 个用例）
    + `plugin.go`（`MethodSchedulerPick` 分发、声明 `Scheduler` 与 `SchedulerAcrossPriorities`）。
    五步调度口径：解析 → 过滤本 provider 且未停用 → 候选 ID↔积分映射 → 积分降序排名 → 全池平滑加权轮询。
    权重 = 积分 + 池级基数（池内最大积分的一成，至少 1）；积分 ≤0 压到权重 1，积分未知按「基数/10」参与。
  - **宿主契约（SDK v8.0.32 源码 + 生产二进制双向核实）**：调度槽**排他单槽**——`schedulerRecord()` 遍历到第一个
    声明 `Capabilities.Scheduler` 的插件即返回，`Handled:false` 只回退内建 selector、不转问第二个插件；
    槽位归属按 `sortRecords()`（priority 降序 → id 字典序）。生产声明 Scheduler 的插件为 workbuddy / traework /
    doubao / minimax（lobster priority=100 但未声明 Scheduler，不参与竞争），`minimax-provider` 字典序最靠前。
    生产宿主二进制实测含 `scheduler_across_priorities` 与 `availableAuthsForRouteModelAcrossPriorities`，跨档能力可用。
  - **副作用（如实记录）**：占用全局调度槽后 workbuddy / traework 的「面板选中账号 + 会话粘性（1h TTL）+ 失效切号」
    能力失效，退回宿主内建 round-robin。二者对非本 provider 候选本就返回 `Handled:false`，
    故**不影响不同 provider 之间的流量分配**。
  - **发布链路（全链路已收口）**：代码 commit `37dfa74`（8 文件 +1311/−1）→ tag `minimax-provider-v0.2.25` →
    CI run `49014331924`（`Test (minimax)` success、5 平台构建 success、`darwin/arm64` cancelled 属既有常态、
    **Release job success**）→ 资产下载 5 zip + checksums `ALL CHECKSUMS OK` → registry commit `9704e72` 推送 →
    远端验证 version=0.2.25、5 平台 size/sha256 `ALL PASS`、无旧版残留。
  - **生产部署与验收（已完成，未重启容器）**：install 前启用态快照 `configured/registered/enabled/effective_enabled` 全 true；
    `POST /v0/management/plugin-store/minimax-provider/install?version=0.2.25&source=source-636fa01121af` → 200
    `restart_required:false`；日志 `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.25 retired_version=0.2.24`；
    落盘 `minimax-provider-v0.2.25.so` sha256 `983a0e999825d377dc824ac4acf49c303ff6ffe3130e8508ef2cf9468b7bb057`
    （7,821,984 B）与本地 Release zip 内 `.so` **逐字节一致**；启用态逐字段 diff 为空（`STATE_UNCHANGED`）；
    面板资源 200 / 33,514 B；容器 `Up 24 hours`（**未重启**）。
  - **生产行为验证（跨档调度已生效）**：部署前 priority=0 的 4 个健康号 success 仅 27~29；
    部署后两次快照（间隔 90 秒）分别涨到 150~154 与 159~166（各 +9~14），
    而 priority=50/30/20 的账号**全部 +0** —— 流量正从 priority 分层挡住的低档健康账号流向积分排序池。
  - **文档**：新增 `doc/2-需求/2026-12-13_030000_minimax调度器积分加权轮询需求.md`、
    `doc/5-tests/2026-12-13_030000_minimax调度器积分加权轮询_测试记录.md`（TEST-1 ~ TEST-20）、
    `doc/6-review/2026-12-13_030000_minimax调度器积分加权轮询_6-review.md`（STYLE: PASS）。
  - **遗留**：`creditByAuthID` 每次调度复制整份 auth 快照，生产 3343 次/2h 量级下建议加短 TTL 缓存；
    workbuddy / traework 的账号切换行为回落宿主 round-robin 需一并观测；未主动造流量复测（按「等自然流量」约定）。

### **本会话（2026-12-13 02:10 - 03:15）：新增正式插件 `deveco-provider`（华为 DevEco Code 登录代理）完成实现 + 本地单测全绿**：
  - **需求**：用户原话「请把已验证的 DevEco 登录流程实现为正式插件，并补齐模型代理接口与本地测试。插件名称 deveco-provider，有账号面板（参考 workbuddy），支持授权登录账号」。
  - **交付**：`deveco/` 38 个 .go（≤200 行基线，总 4231 行）+ panel.html（608 行）+ 根 `test/deveco/` 7 个测试文件（56 用例）+ `.github/workflows/build.yml` 7 处 CI 接入 + `scripts/deveco_login_probe.py` 协议探针；需求主文档 `doc/2-需求/2026-12-13_021000_deveco-provider_需求主文档.md`、实施计划 `doc/3-实施/2026-12-13_021000_deveco-provider_实施总览.md`、测试记录 `doc/5-tests/2026-12-13_021000_deveco-provider_测试记录.md`、6-review `doc/6-review/2026-12-13_021000_deveco-provider_6-review.md` 全部落盘。
  - **能力**：loopback 回调授权登录（GET+POST `/callback`、code/state 校验）+ token 换取/30 天续期 + 模型动态发现（`modelConfig`，静态表仅兜底三模型）+ 流式/非流式代理 + 账号面板（授权登录入口 / 账号卡 / 配额 / 只读配置 / 模型测试 / 删除确认 / 明暗主题）+ 管理路由 `login/start` 与 `login/poll`。
  - **验证**：`python scripts/cgo-shim-build.py deveco` 三步全绿（build / vet / test ok 0.024s，SHIM_EXIT=0）；哨兵测试证明镜像测试真实进入编译后已删除；6 个本轮自写缺陷（SSE 终止契约 / host_nocgo 错误文案 / Client.Timeout 截断流式 / 槽位释放死代码 / 探活改首包即停 / 大小写断言写反）全部修复并回归。
  - **交接点**：代码与本地测试完成，已提交并推送 `6a3c136`（57 文件显式列出，避开其他会话改动，askpass 用完即删），本地与 `origin/main` 同步（0/0）；最终 shim 复验全绿。`registry.json` 条目延后到产物就绪；本轮未发布、未重启生产容器。生产真实流量项（Session-Id ≤32、并发 1 槽、多模态回退、固定回调端口白名单）待上线后观测。
- 已下线插件：`gemini-provider`（2026-10-11）、`notion-provider`（2026-10-22）。**`doubao-provider` 2026-10-22 下线、2026-11-14 以工作模式 0.1.7 重新上线；0.1.8 面板重写与导入导出、0.1.9 书签一键授权、0.1.11 测试模型改别名目录 + conversation_mode 改整数、0.1.19 出站 session 组过滤（后被 0.1.21 撤销）、0.1.20 错误码文案改写、0.1.21 真实设备指纹 `s_v_web_id` 采集、0.1.22 新增网页链路别名 `doubao/web`、0.1.31~0.1.38 多账号会话粘性/拒答态/封面图/msToken 自动续期/空闲保活、0.1.39 吸收 ChinaCPA 视频生成逻辑 —— 均已上线并热重载，生产 `active_version=0.1.39`（2026-11-25）。**

### **本会话（2026-12-13 00:01 - 00:05）：生产宿主 /tmp 历史探针脚本清理（用户裁定授权）**：
  - **用户指令**：承接上一轮 wrap_up 选择「清理宿主 /tmp 历史探针脚本」。
  - **清理前边界核查（关键，避免误删生产资产）**：
    - 容器 `cli-proxy-api` 的 bind mount 源是 `/usr/local/src/cli-proxy-api/{auths,config,log,static,plugins,gitstore,objectstore,pgstore,mysqlstore}`，**不是** `/tmp`；`/usr/local/src/cli-proxy-api/CLIProxyAPI` **不存在** —— 生产二进制只存在于容器镜像层 + `/tmp/cpa-host-bin/CLIProxyAPI`。
    - `/tmp/cpa-host-bin/`（723MB）与 `/tmp/cpabin/`（77MB）内二进制 sha256 均为 `d4a08bb8…c265`，与容器内 `/CLIProxyAPI/CLIProxyAPI` 完全一致，属冗余拷贝；`cpa-host-bin` 另含源目录没有的 4 份 config 备份 + credits 快照。
    - 无 cron / systemd unit / 容器 entrypoint 引用 `/tmp` 下任何脚本。
  - **执行动作**：① 打包 830 个一次性文件（脚本 + 产物，排除 `apikeys.json`）到 `/root/tmp-probe-archive-20261213.tar.gz`（2.5MB，`tar -tzf` 校验通过）；② 删除 `/tmp` 下全部 `.py`/`.sh`/`.log`/`.txt`/`.sse`/`.json`；③ 删除 CI 工作目录（`qw-ci`/`qw-credit`/`qw-credit2`/`sk-ci`/`tut-ci`/`tw-ci`/`g30`/`lob_probe`/`wbx`/`cfg_bak_*`/`plugin_cfg_backup_*`/`deploy66_*`/`__pycache__`）；④ 删除冗余二进制副本 `/tmp/cpabin`、`/tmp/cpa-bin2` 与 `cpa-host-bin` 下的 `data`/`logs`/`plugins`/`static` 等数据副本；⑤ `cpa-host-bin` 的独有资产（4 份 config 备份 + 3 个 credits 快照）先备份到 `/root/keep/cpa-host-bin/`（8 个文件）再删副本。
  - **保留项（有意不动）**：`/tmp/cpa-host-bin/CLIProxyAPI`（主机唯一二进制副本）、`/tmp/cpa-host-bin/config*.yaml`、`/tmp` 残留的 config 快照（`cfg-*.yaml`/`*.yaml`）与含凭据小文件（`mkey`/`client_key`/`mk3`/`k`/`apikeys.json`/`o`/`mm_entry.b64`）。
  - **结果**：宿主 `/tmp` 从 **1000MB → 79MB**，根分区可用 6.4G（79% 使用率）。清理后 feed 中 `input_tokens:5` 记录数 = 0，**小输入请求归零**，归因闭环。
  - **生产验证（全部通过）**：容器 `restarts=0`、`started` 仍是 `2026-12-11T19:35:17Z`（未重启）；11 个容器全部 Up；`config.yaml` 1141 行可读；tracker 面板 `/v0/resource/plugins/workbuddy-token-usage/stats` 返回 200 且 schema 正常；清理时段 CPA 日志无 error/panic/fatal。

### **本会话（2026-12-12 22:38 - 23:56）：生产「零零碎碎小输入」请求的只读归因（未改任何生产配置）**：
  - **用户问题**：面板上看到生产有零散小输入请求，问是什么请求。
  - **结论（高置信度）**：这些是**生产服务器本机上的临时调试/路由探测脚本**发出的测试请求，不是业务流量，也不是面板统计误差。请求体固定为 `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":false}`（以及 content 为 `ping` / `route-probe-*` 的变体），直连 `http://127.0.0.1:8317/v1/chat/completions`，**绕过 nginx vhost**（22:35 该分钟 nginx 原始 JSON 日志中 `chat/completions` 计数 = 0）。
  - **直接证据**：宿主 `/tmp` 下 `lobster_route.py`（mtime 23:31:56）循环 `['deepseek-v4.1-flash','free','MiniMax-M4']` 各 `post(m, 4)`，请求体 `content:"hi"` + `max_tokens:16`；`lobster_route2.py`（23:32:05）同款并多一个模型。另有 `probe_usage_flow.sh`（content `ping`）、`probe_quotaflow.sh` / `probe_keymatch.sh`（content `hi`）、`probe_collision.sh`（content `route-probe-20261209`）、`cache_probe.py` / `conn_reuse.py` / `h2_probe.py`（`max_tokens:8` + `deepseek-v4.1-flash`）。
  - **数值对应关系（22:33~22:35 窗口 feed 实测）**：workbuddy-provider 侧 19/8 × 8（content `hi`）+ 9/8 × 6（content `ping`）+ 5/8 × 8（content 极短，如 `route-probe`）；minimax-oauth 侧 203/8 × 8、210/8 × 8、207/8 × 6（alias `free` → `minimax/MiniMax-M3.1-Flash`，输入被 minimax 插件注入的系统提示膨胀）。**输出恒为 8 是 `max_tokens:8` 截断的强指纹**。
  - **「6~8 次重复」的来源**：脚本本身就是循环 N 次（`post(m, 4)` × 3 模型 = 12 次/轮；单模型 8 次来自 `for i in range(4)` 叠加多脚本），**不是 provider 故障重试**，也不是面板重复渲染。
  - **重要附带发现 —— tracker 双路记账**：同一物理请求在 tracker 明细中同时落两条：`auth:<authIndex>:<provider>:<alias>:w<bucket>`（宿主 UsagePlugin 广播）与 `derived:ctx:v1:<sha256>`（feed ingest 派生）。两者 token 数完全相同。因此**面板请求数会被放大约 2 倍**，统计口径必须区分「物理请求数」与「tracker 落库行数」。workbuddy 走 feed 路径、minimax-oauth 走宿主广播路径，故 feed 中 `minimax-oauth` 命中为 0 属正常（feed 文件内 `minimax-oauth` 计数 = 0，但 tracker 里有）。
  - **未坐实项**：22:35 批次未捕获到当次运行的脚本文件（宿主 `/tmp` 在 22:00-22:40 窗口无新建文件），判定依据是请求形状与脚本源码一致 + 23:32 批次有 mtime 直接命中；23:32 批次归因**确定**，22:35 批次为**高度可能**。`max_tokens:8` 脚本实际写 `max_tokens:16`，上游/中间层截断到 8 的具体环节未逐一验证。
  - **取证纪律**：全程只读；未造流量、未改配置、未重启容器。已删除生产 `/tmp/tt_probe.db`、`/tmp/probe_db.py` 与本地 `.probe_*` 探测文件。宿主 `/tmp` 下大量历史探针脚本（`lobster_*.py`、`probe*.sh`、`f*.py` 等）为用户调试资产，**未擅自删除**，建议用户自行清理。

### **本会话（2026-12-12 21:26 - 21:50）：minimax 面板统计行新增「可用积分」汇总卡（v0.2.24，已发布上线并热重载）**：
  - **需求**：用户原话「可以这一行, 加一个卡片, 展示可用积分, 一行5个卡片。」附面板截图，红框落在顶部统计行（账号总数 / 启用 / 停用 / 授权账号）。经问答卡由用户裁定为「统计行补第 5 张汇总卡」——在原统计行新增第 5 张卡展示全部账号可用积分合计，不新增独立行、不拆成每账号一张卡。
  - **改动落点**：`minimax/internal/plugin/panel.html`（纯前端，后端 `/accounts` 契约未变——积分早已随 `quota.credit` 下发）。`.summary` 栅格由 `repeat(4,…)` 改为 `repeat(5,minmax(0,1fr))`；新增 `.stat .v .unit` 样式；新增前端函数 `sumAvailableCredit(accounts)`；`renderSummary(sum, total, accounts)` 增加 accounts 入参并渲染第 5 项「可用积分 / <合计> 积分」。
  - **汇总口径**：① 只累加未停用账号的积分（停用账号不参与路由，对齐 coze 面板既有 `if(!a.disabled && …)` 过滤）；② 只累加纯数字形态，带单位或说明文字的形态（如签到积分「100 积分」）量纲不同、按未知处理；③ 负数按无效处理；④ 没有任何已知积分时返回 `null`、界面显示「—」，**不伪造 0 积分**（沿用 `panel_snapshot.go` 既有约定）；⑤ 合计保留 3 位小数（`Math.round(sum*1000)/1000`）避免浮点尾数。
  - **测试**：新增 `TestPanelSummarySumsAvailableCredit`（口径边界）与 `TestPanelSummaryRendersAvailableCreditCard`（桩 document 驱动真实 `renderSummary`，断言渲染出 5 张卡、含标签/合计/单位、未知时渲染「—」且不带单位）两个用例；连同既有 `TestPanelTimeRendersLocalZoneWithUTCNote`、`TestPanelTimeFormatterOutput` 共 4 个用例全 PASS；`go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿（internal/plugin 14.932s）。
  - **测试写法调整**：初版用例把生产实时积分写进注释与断言（20961.457）。生产积分随用量实时变化（同批早前快照 15815.908、验收时 14283.134），会把「会过期的生产值」固化成断言依据，已改为夹具值并在注释中写明「生产积分随用量实时变化，不作为断言依据」；同时把既有用例的内联抽函数逻辑收敛为共用 helper `extractPanelFunc`，新增 `runPanelNode` / `panelRenderStub`。
  - **发布链路（全链路已收口）**：代码 commit `94ba5db`（7 文件 +409/−6）→ tag `minimax-provider-v0.2.24` → CI run `48980562170`（18 个 Test job 全 success、5 平台构建 success、darwin/arm64 cancelled 属既有常态、Release job success）→ `gh release download` 取回 5 zip + checksums，`sha256sum -c` 5/5 OK → registry commit `430267a`（`publish-assets.py minimax-provider 0.2.24 --allow-missing`，缺 darwin_arm64 属既有已知形态）→ 远端 Contents API 与 raw.githubusercontent CDN 均确认 version=0.2.24、5 平台 size/sha256 一致。
  - **生产部署与验收（已完成，未重启容器）**：install 前快照 `configured/registered/enabled/effective_enabled` 全 true；`POST /v0/management/plugin-store/minimax-provider/install?source=source-636fa01121af&version=0.2.24` → 200 `restart_required:false`；日志 `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.24 retired_version=0.2.22`；落盘 `minimax-provider-v0.2.24.so` sha256 `4fa7ab5c4ba3bbe05cf81824fa8aa3d46822a36edc08c00d53efb4833c562281`（7,801,504 B）与本地 Release zip 内 `.so` **逐字节一致**；生产面板资源 `/v0/resource/plugins/minimax-provider/panel` 200 / 33,514 B，sha256 与本地 `panel.html`（LF 归一后）**完全一致**；容器 `restarts=0`、started 仍是 `2026-12-11T19:35:17Z`，**未重启**。
  - **生产真实负载渲染验证**：以生产 `/accounts` 真实返回体驱动面板自身 `renderSummary`，渲染出 5 张卡，第 5 张为「可用积分 14283.134 积分」，与独立计算的期望值 `Math.round(sum*1000)/1000` 一致；标签与单位断言均 true。
  - **文档**：新增 `doc/2-需求/2026-12-12_214500_minimax面板可用积分汇总卡需求.md`、`doc/5-tests/2026-12-12_214500_minimax面板可用积分汇总卡_测试记录.md`（TEST-1 ~ TEST-10）、`doc/6-review/2026-12-12_214500_minimax面板可用积分汇总卡_6-review.md`（STYLE: PASS）。
  - **记忆归档（本轮一并执行）**：`PROJECT_CURRENT.md` 原有 25 个日期小节 / 76,669 字节，超出「最多 3 个交接点」阈值，已把其中 22 个已完结小节逐字迁进 `PROJECT_HISTORY.md` 事件区（新事件置顶、只保留最近 20 条），当前文档只留最近 3 个交接点与非日期小节。
  - **未验证/遗留**：浏览器整页截图未取（生产面板需 management key 才能取数，走「生产真实负载 + 面板原生脚本」等效路径取证）；生产账号 priority 复原（4 个账号原值不可恢复，唯一幸存 kTn=30）仍待用户重新设定；按积分路由的 Scheduler 方向用户已暂缓，其代码（`scheduler.go` / `scheduler_test.go` / `plugin.go` 的 Scheduler 声明）保留在工作树但**本轮未提交**，避免抢占生产 `traework-provider` 的全局调度槽。

### **本会话（2026-12-12 22:10 - 22:50）：doubao-provider 阶段 2 收口 —— 文档归档补齐、gofmt 修正、面板到期时间补首屏**：
  - **承接**：阶段 2（菜单驱动目录 + 续期观测）的代码、发布、生产验收在上一轮已全部完成；本轮负责补齐本仓库要求的收口门禁（6-review 归档、文档一致性、风格回归）并修复过程中发现的真实缺陷。
  - **6-review 缺失（已补）**：阶段 2 此前没有 `doc/6-review/` 归档。按 `code-style-consistency-rules` 的静态 Owner 路由（`scripts/static_owner_router.py`，命中 6 步：STYLE-01/02/03/04/08/09）逐步检查后归档为 `doc/6-review/2026-12-12_223000_doubao阶段2_菜单驱动目录与续期观测_6-review.md`，结论 `STYLE: PASS`。
  - **gofmt 对齐不合规（本轮修复）**：`catalog_flex_test.go` / `catalog_test.go` / `completion.go` / `management.go` / `work_model_discovery.go` 在 CRLF 归一后暴露纯空白对齐差异，`management.go` 另缺一个函数间空行。对照父提交 `d2921ed^` 同文件（经 LF 归一后 gofmt-clean）确认是阶段 2 引入而非历史遗留，已按 gofmt 修正并转回 CRLF 落盘；复验全仓 `doubao/*.go` gofmt 不合规文件数 = 0，`build / vet / test` 全绿（104.899s）。提交 `32e5d32`。
  - **文档内部矛盾（本轮修正）**：阶段 2 实施/测试文档里写于发布前的「未验证项」小节与后文生产验收结论互相打架 → 改标题为「阶段 2 实施时点的未验证项（发布前）」并加时效说明，测试文档同步收敛；需求文档状态行与非范围表述、实施总览四个阶段标题（仍写「本轮/次轮/第三轮/第四轮」）与实施总览头部过期版本号（1.0.0 / 0.1.39）一并按实际进度修正。
  - **面板到期时间补首屏（本轮新功能，v1.1.2）**：原实现把 `renew_due_at` 只放在「上次续期」行的悬浮提示（`title`）里，用户必须悬停才能看到什么时候该再续一次 —— 用户的原始诉求「面板要加上账号的过期时间」在首屏并不可见。现把「下次续期」拆成独立首屏行，与「上次续期 / 已过时长」并列；超期判定沿用既有 `stale` 口径（超过续期周期 1.5 倍标红）。后端契约未变：`renew_due_at` 仍是按 `renew_interval_seconds` 推算的**预计续期时间**（豆包上游不提供真实会话到期时刻，此点已在代码注释与文档中写明）。提交 `a2ad3e5`，版本 1.1.1 → 1.1.2。
  - **生产复核（v1.1.1 态，本轮实时）**：容器 `RestartCount=0`；插件路径 `plugins/linux/amd64/doubao-provider-v1.1.1.so`、`registered/enabled/effective_enabled` 全为 true；插件侧模型目录仍返回 **19 条**；面板账号卡片真实渲染「上次续期 2026-12-12 20:00:23（32 分前）」（浏览器首屏截图已留证）。
  - **本轮提交**：`32e5d32`（gofmt 修正）、`e1cb92e`（阶段 1/2 需求+实施+测试+Bug+6-review 共 10 份文档 + PROJECT_CURRENT）、`a2ad3e5`（面板到期时间行 + VERSION bump）、`b2c73cc`（本轮收口证据 + v1.1.2 面板改动补记）、`b8f447c`（registry 发布 v1.1.2 资产索引）。均已推送 origin/main（远端 head `b8f447c`）；工作树其余改动（`CLAUDE.md` / `free-provider/*` / `lobster/README.md` / `minimax/internal/plugin/plugin.go` / `.tmp_*` / `*.exe`）属其它会话，本轮**未纳入**。
  - **v1.1.2 发布与生产验收（已完成）**：CI dispatch run `48975558417`（head_sha `a2ad3e5`，`allow_partial=true`），`Test (doubao)` success、5 平台跨平台构建 success、`darwin/arm64` cancelled（既有已知形态）、`Release` success；Release `doubao-provider-v1.1.2`（id `479470109`）实际 **assets=6**（checksums.txt + 5 平台 zip），本地下载 `ALL CHECKSUMS OK`。registry 提交 `b8f447c` 已推送，远端验证顶层 `version=1.1.2`、5 平台 size/sha256 **ALL PASS**、无旧版本残留。生产 install `POST /v0/management/plugin-store/doubao-provider/install?version=1.1.2&source=source-636fa01121af` → HTTP 200 `restart_required=false`；日志 `plugin hot reloaded plugin_id=doubao-provider active_version=1.1.2 retired_version=1.1.1`；落盘 `doubao-provider-v1.1.2.so` sha256 `c6a30a8d88f9590e8d89f6f121bc48369a36d1a2cfb224ac3cf79dfa539251ac`（17,671,136 B）与本地 Release zip 内 `.so` **逐字节一致**；容器 `RestartCount=0` **未重启**；启用态 install 前后逐字段一致（`configured/registered/enabled/effective_enabled` 全 true，STATE_UNCHANGED）。
  - **v1.1.2 面板生产验收（已完成）**：生产面板资源 `GET /v0/resource/plugins/doubao-provider/panel` 返回 200 / 57,186 B，与本地 `doubao/panel.html` 经 **LF 归一后 sha256 完全一致**（`0fbdbd27cf8314db8b41de5de4200b59e078d0d4bf2243fb77fff43d7329cd76`），确认生产跑的就是新版面板；生产真实 `/accounts` 返回 `renew_interval_seconds=14400`、`last_renew_at=2026-12-12T20:55:36+08:00`、`renew_due_at=2026-12-13T00:55:36+08:00`；以该真实负载驱动面板自身 `renewRow` 脚本渲染出两行独立首屏内容：「上次续期 2026-12-12 20:55:36（2 分前）」与「**下次续期 2026-12-13 00:55:36**」，5 项断言全 PASS（面板两个 `<script>` 块语法 OK，block 0 len 1633 / block 1 len 34070）。浏览器整页渲染因生产面板需 management key 才能取数而停在登录墙，**未取首屏截图**，改用上述「生产真实负载 + 面板原生脚本」等效路径取证。
  - **版本号与 CHANGELOG 一致性补齐（本轮修复）**：发布链路 Step 1 要求版本号 bump **两处**（`doubao/VERSION` 与 `doubao/main.go` 的 `var version`），Step 2 要求 CHANGELOG 补条目 —— 此前 `doubao/main.go` 的兜底版本号长期停在 `1.0.0`（本地构建不经 `-ldflags` 注入时即以 1.0.0 自报版本），且 CHANGELOG 缺 1.1.0 / 1.1.1 / 1.1.2 三条记录。现已把 `main.go` 对齐为 `1.1.2` 并补注释说明注入方式，CHANGELOG 补齐三条（1.1.2 面板「下次续期」独立行 / 1.1.1 上游菜单数字形态字段兼容 / 1.1.0 菜单驱动目录 + 续期观测 + samantha 免签名通道）。三处版本号现一致（`VERSION` = `main.go` = registry = `1.1.2`）。已核实 push 触发的 CI `Release` job 为 `skipped`，不会误发布；6-review 归档 `doc/6-review/2026-12-12_213000_doubao版本号与CHANGELOG补齐_6-review.md`（STYLE: PASS），真实测试 `python scripts/cgo-shim-build.py doubao` build / vet / test 全绿（`ok ... 105.443s`）。
  - **未验证/遗留**：samantha 免签名通道真实出字仍未实测（生产账号已带 `ms_token`，未进入该通道）；浏览器首屏整页截图未取（管理密钥登录墙，未注入凭据）；阶段 3（SDK 升 v8 + 凭证级风控）、阶段 4（面板配额 + 三协议格式）未启动。

### **本会话（2026-12-12 19:38 - 22:10）：doubao-provider 阶段 2 生产验收收口 —— 菜单驱动目录已生效，解析报错定位为旧实例残留**：
  - **承接**：阶段 2（服务端菜单驱动目录 + 续期观测）代码已完成（`catalog.go` 345 行 / `catalog_test.go` / `renew_view_test.go`），本轮负责发布到生产并完成验收。
  - **真实缺陷（本轮修复）**：上游 `/alice/slot/action_bar_v3/brief_list` 的 `item_id` 以**数字**返回（`9`/`10001`/`0`），结构体声明成 `string` ⇒ 整份菜单 `json.Unmarshal` 失败，阶段 2 核心功能在生产完全取不到数据。修复：新增 `catalogFlexString`（自定义 `UnmarshalJSON`，兼容 string/number/null，布尔与对象报错），`workMenuEntry.ItemID`/`ModelItemKey`、`workModeGroup.ModeID`、`workModelExtra` 两字段全部改用；新增 `catalog_flex_test.go`（117 行 2 用例）。提交 `da1d215`（版本 1.1.0→1.1.1）。测试二次发现 `mode_id` 兼容缺口（真实返回是字符串，上轮夹具误写数字），一并放宽。
  - **关键定位教训**：报错文案 `of type string` 是 Go 内置 `string` 的专属特征，而自定义 `UnmarshalJSON` 的报错是「无法解析为字符串或数字」——**格式对不上 ⇒ 跑的不是这份代码**。四步排除：生产 `.so` 内 `main.catalogFlexString` 符号在 1.1.1 存在（1.1.0 shadow 为 0）、CI head_sha 与本地提交一致、回归用例 PASS、全仓库仅一处 `workMenuEntry` 定义。**真正根因是旧实例残留 goroutine**：热重载只加载新 `.so`，旧实例代码段仍被映射（maps 里同时驻留 3 个 shadow 文件），其定时任务继续跑到自然结束——最后一条报错停在 20:05:14（= hot reload 后 2 秒），此后 20:09/20:10/20:13 三次拉目录无任何报错。
  - **生产发布链路**：v1.1.0 的 CI Release 作业**报 success 但 assets=0**（release `479415166`），已手动补传 6 个资产；v1.1.1（run `48970139537`，head_sha `da1d215`）Release `479429175` 正常自动上传 6 个资产，5 平台 zip 的 sha256 与远端 `checksums.txt` 逐条一致；registry 提交 `564932c` 已推送；install 首次遇 CDN 双层缓存 `direct plugin version "1.1.1" not found`，约 200s 后成功；热重载 `active_version=1.1.1 retired_version=1.1.0`；落盘 `.so` sha256 与本地 zip 内文件一致；**容器 `RestartCount=0`，未重启**。
  - **阶段 2 功能验收（已生效）**：插件侧 `GET /v0/management/plugins/doubao-provider/models` 返回 **19 条**（16 静态 + `doubao/video` + 动态 `minimax-m4`/`step-5`），其中动态两条描述「由上游模型菜单实时提供。」只由 `work_model_discovery.go:424` 产出 ⇒ 动态链路真跑通。用生产真实返回体（146391 字节）在本地复现产出 17 条别名，与上游 `agent_mode=1` 分组 18 项差 1 项（`豆包 2.1 Pro` 的 `need_upgrade=true` 按既有规则过滤，设计意图）。
  - **宿主目录缺 17 条的归因（关键）**：宿主日志 `oauth-excluded-models[doubao-provider]: added (17 entries)`，生产 `config.yaml` 的 `oauth-excluded-models.doubao-provider` 恰有 17 条 `doubao/*` 排除项 ⇒ 19 − 17 = 2，与宿主目录现状完全吻合。**属运维配置主动排除，非插件缺陷**；放开会波及跨 provider 同名模型去重，本轮不改。
  - **续期观测（用户明确要求，已生效）**：生产面板 `/v0/resource/plugins/doubao-provider/panel` 账号卡片渲染「上次续期 2026-12-12 20:00:23（17 分前）」，超期 1.5 倍标红；后端 `/accounts` 返回 `last_renew_at`/`renew_due_at`/`renew_age_seconds`/`renew_interval_seconds=14400`；日志多轮 `session renewed`（17:35/17:46/17:58/18:03/18:59/19:04/19:55/20:00，其中 20:05:13 一轮由 v1.1.1 进程执行）。
  - **文档**：新增 `doc/4-bugs/2026-12-12_202000_doubao菜单数字字段解析失败与生产目录缺口归因.md`；补写 `doc/3-实施/2026-12-12_201500_doubao阶段2_菜单驱动目录与续期观测_实施记录.md`（发布与验收补记）与 `doc/5-tests/2026-12-12_201500_doubao阶段2_菜单目录与续期观测_测试记录.md`（生产验收 7 小节）。
  - **未验证/遗留**：samantha 免签名通道真实出字仍未实测（账号已带 `ms_token`，未走到该通道）；阶段 3（SDK 升 v8 + 凭证级风控）、阶段 4（面板配额 + 三协议格式）未启动。
