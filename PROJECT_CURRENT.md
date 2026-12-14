# 项目当前状态

## 目标与范围

- 目标：维护 CLIProxyAPI (CPA) 的 Go 原生插件套件 `cpa-workbuddy-plugin`（registry.json 现有 18 插件条目：17 个 Provider + 1 个统一用量统计插件），提供多账号管理、动态模型发现、流式转发、专属现代管理控制台、扫码/Token 登录、保号巡检与统一 token 用量统计分析服务。
- 范围：仓库内 18 插件体系（registry.json 现为 18 条目 / schema_version=2）的代码实现、单元测试、资产构建、发布流水线、registry 元数据同步等。
  - **对外介绍口径**：README.md 自 2026-12-12 起只展开六插件 —— `workbuddy-provider`（腾讯 CodeBuddy 国内版 + Global 版）、`traework-provider`（Trae SOLO）、`opencode-provider`（OpenCode Go / Go Plus）、`minimax-provider`（MiniMax 订阅 + API Key）、`lobster-provider`（有道龙虾 LobsterAI）、`workbuddy-token-usage`（统一 Token 用量统计看板）。**其余插件仍在仓库与生产维护中，仅不在 README 展开** —— `qoderwork-provider`、`qoder-ai-provider`、`workbuddy-ai-provider`、`cursor-provider`、`zcode-provider`、`copilot-provider`、`qwenwork-provider`、`coze-provider`、`safeguard-killer`、`doubao-provider`、`glm-provider`、`free-provider`。
- 非范围：CLIProxyAPI 核心服务本体；跨项目文件修改。

## 项目概况

<!-- 2026-12-14 主线取证续：HTTP 499 通道锁定，Goal 保持 active
- 会话突然断开主线（权威 Goal tg_mjnhx280izmxlph6ov）本轮取得新证据：tracker 24h minimax-oauth 14017 条中 499=125（客户端主动断连），全部原生流量、15+ 会话、54 条 output=0，集中 12-13 05/17/18 时；CPA 侧对 499 不记任何 error/warn，用户会话 ID mvs_b02f8849b7ff4d48b8a1096d588dbda5 在 CPA 日志查不到——直接解释「日志无报错但突然停止」。
- 静态核对 0.2.28 双修复完整（wire_profile send/open 全覆盖、terminalSeen 截断判定全覆盖），「截断被当成功」「HTTP/2 漏隔离」两条协议假设在当前代码路径证伪；修复后形态由 connection reset 变为 host.http.do_stream timed out（12-14 仍有 64 条 upstream execution failed）。
- 定性：499 为最可能通道，但触发源（客户端超时/用户中断 vs 上游劣化传导）无法从 CPA 单侧区分，因果未闭环；需客户端 pi-turn-runner/nginx 日志对齐。已追加到 doc/4-bugs/2026-12-13_231500_...md §8。
- 补充判据（12:16）：125 条 499 中 122 条有 ttft 且集中在 3.5–4.0s（上游首字节健康），延迟 2.5–60s 分散、仅 3 组同秒批量 → 排除「上游连不上/超时导致取消」，倾向 499 为客户端/用户主动中断（因），属上层产品行为、非 CPA Bug；见 Bug 文档 §8.7。
- 0.2.30 发布/热重载状态不变（active_version=0.2.30、容器未重启）。本轮无代码改动、无新发布。
-->

- 已下线插件：`gemini-provider`（2026-10-11）、`notion-provider`（2026-10-22）。**`doubao-provider` 2026-10-22 下线、2026-11-14 以工作模式 0.1.7 重新上线；0.1.8 面板重写与导入导出、0.1.9 书签一键授权、0.1.11 测试模型改别名目录 + conversation_mode 改整数、0.1.19 出站 session 组过滤（后被 0.1.21 撤销）、0.1.20 错误码文案改写、0.1.21 真实设备指纹 `s_v_web_id` 采集、0.1.22 新增网页链路别名 `doubao/web`、0.1.31~0.1.38 多账号会话粘性/拒答态/封面图/msToken 自动续期/空闲保活、0.1.39 吸收 ChinaCPA 视频生成逻辑 —— 均已上线并热重载，生产 `active_version=0.1.39`（2026-11-25）。**

- **本会话（2026-12-15 00:00 - 00:40）：deveco-provider 0.4.3 —— 书签授权非中国站票据被拒根因修复（热重载生效、容器未重启）**：
  - 用户报「授权 DevEco Code 失败, 出现错误」，回调页显示 `temptoken/check returned a non-jwt payload`。根因：书签在 sg 国际站页面（`sg.devecostudio.huawei.com`，`window.siteId=5`）取 tempToken，提交 `cn` 站 `/authrouter/auth/api/temptoken/check` 返回 HTTP 200 空体，原代码统一判为 non-jwt；CN 同源实测成功（返回 1556 字节 JWT），跨源 SG 被 CORS 拦截、无 SG 真票据直证。
  - 修复：`deveco/auth_bookmarklet.go` 取票前强制 `location.hostname === 'cn.devecostudio.huawei.com'` 且 `window.siteId` 为空或 `'1'`，否则 alert 说明；`deveco/upstream_auth.go` 空体报因并引导回 CN 取票；`auth_bridge_page.go` / `panel.html` 增「仅支持中国站」说明；新增 3 个单测；版本 0.4.2 → 0.4.3（含未发布的零产出流修复）。
  - 发布链：代码 `5b71111` + registry `c8b3e36`；CI run `49331299510` Release job success（run 整体 cancelled 仅 darwin/arm64 取消，与 0.4.1/0.4.2 同为 5 平台）；release `deveco-provider-v0.4.3` id 481948610；`plugin-store install?version=0.4.3&source=source-636fa01121af` 200 → `hot reloaded active_version=0.4.3 retired_version=0.4.2`（00:30:03）；落盘 .so sha256 `05b893d6…be5c` 与 release zip 一致，RestartCount=0，7 插件启用态逐字段一致，panel/accounts 200。
  - 未做：SG 国际站换票链路（SG `site` 参数与模型网关未知，待用户确认华为账号区域与是否开代理后再定）。
- **本会话（2026-12-15 00:00 - 01:00）：doubao-provider 1.5.2 + 1.5.3 —— 「回合回一次就断」三条路径补齐并生产验证（热重载生效、容器未重启）**：
  - **1.5.2（补齐 1.5.1 残余缺陷）**：修解析器在「调用块参数含三反引号 / 键无引号」时把整块 JSON 漏成正文（改结构化扫描 + `json.Decoder.InputOffset()` 精确量 JSON 边界）；新增「零调用兜底」（请求声明工具、最后一条 user 后无工具返回、诉求带路径或动作线索 三条同时成立时丢弃正文并按纠正指令重发一次，不递归）+ 异步流式延迟窗口扣留正文（超 512 字节即放行）；提示词补三条。生产 A 场景 6/6 `calls=1 finish=tool_calls`，B 场景 3/3 正确。
  - **1.5.3（第三条根因：额度耗尽提示被当正文下发）**：上游以 HTTP 200 纯文本流回「近 7 天免费额度已用完，预计12月21日 21:56 恢复。开通订阅畅享更多额度。」，而原逻辑只在 `errRun != nil` 时冷却换号。新增 `doubao/quota_text.go`：`isQuotaExhaustedText`（≤120 字 + 开头语 + 「额度已用完」标记）+ `quotaFailureOf` 折算为 `upstreamError{StatusCode: 402}`，复用既有 402 账号级冷却（`classifyCooldownScope`）与 `shouldRotate`；`runWithFailover` 成功分支前做 quota 判定并回调 `OnDiscard` 清残留后走冷却/换号/重试，`attempt > 0` 起点同样清理；`pumpCompletionStream` 增 `quotaGuard`（开头连续文本命中 `quotaOpeners` 才扣留，首字不符立即放行，不增正常回答 TTFT）；`collectStreamResponse` 的 `OnDiscard` 清空累计状态。
  - **代码与门禁**：新增 `quota_text.go`（137 行）/ `quota_text_test.go`（431 行，10 用例）；`CGO_ENABLED=1 go vet ./...` 无输出、`go test -count=1 ./...` ok 117.080s、`go test -race -count=1 ./...` ok 146.903s。
  - **发布链**：1.5.2 代码 `e496113` + registry `52d4de9`（release `doubao-provider-v1.5.2` id 481861264）；1.5.3 代码 `78fb153` + registry `f11eae0`（release `doubao-provider-v1.5.3` id 481933092）；两版均 4 平台（缺 `darwin/amd64`、`darwin/arm64`，macOS runner 15 分钟取不到被 cancelled，经 `--allow-missing` 放行）；资产 sha256 自校验 OK。
  - **生产 1.5.3 闭环（真实证据）**：install 前快照 4 项全 true（启用组）→ `POST /v0/management/plugin-store/doubao-provider/install` 返回 `http 200 / version 1.5.3 / restart_required false`；日志 `hot reloaded active_version=1.5.3 retired_version=1.5.2`；落盘 `.so` sha256 `8be3057a7ef2b5d3b636ff5ce868baaac31020515ec49c31f4f1b61fc43baaa4` 与 release zip 内一致；容器 `Up 16 hours` 未重启。
  - **生产 1.5.3 复测**：5 轮 15 请求全部 HTTP 200，0 次额度提示泄漏；命中账号出现 `cooldown_scope=account`、`cooldown_seconds` 55→50→…→0 / 56→…→0（60s 第一档，与 `failoverCooldownFor(1)=60s` 吻合），期间请求由其他账号成功承载。`/credits` 端点（`remaining=0`、`usage_exhausted=null`）不足以判定额度耗尽，未作主证据。
  - **`/v1/responses` 端点复验（补主流量端点）**：生产 4 小时流量 `/v1/responses` 2331 次 vs `/v1/chat/completions` 94 次（约 96% 走前者）。`/v1/responses` + `tools` + `stream` 3 轮 × 3 步 + 无工具对照共 10/10 HTTP 200：seed 3/3、a_new_task 3/3 均产出 `function_call`（`read_file`），回灌 `function_call_output` 3/3 正文带 `ser736666210288`，0 泄漏；轮间 `doubao-9` cool=104（连续 2 次 → 120s 档）、`doubao-c` cool=47（连续 1 次 → 60s 档）并递减，期间请求全部成功。
  - **文档**：`doc/4-bugs/2026-12-14_234500_doubao忽略tools导致agent回合回一次就断根因.md`（新增 §9、§10）；`doc/5-tests/2026-12-15_002500_doubao-1.5.2至1.5.3一次性回复补全_测试记录.md`（新建，含 §5.1 `/v1/responses` 端点复验）；`doc/6-review/2026-12-15_010500_doubao-1.5.2至1.5.3一次性回复补全_6-review.md`（新建，`STYLE: PASS`，STYLE-01/02/03/06 四项）；提交 `ad9e431`（根因与测试记录）、`4205253`（6-review 与端点复验）均已推送。
  - **残留风险（如实记录）**：① quota 判定为启发式（≤120 字且含「额度已用完」的正常回答会被保守判为失败换号一次，换号后仍可作答）；② 流式只覆盖「开头连续文本」形状，「先正文后额度提示」未覆盖（未观测到）；③ 额度命中处未加日志，验证依据为账号冷却态 + 0 泄漏；④ `darwin/amd64`、`darwin/arm64` 两版均缺，未重跑 dispatch 补齐。

- **本会话（2026-12-14 22:00 - 2026-12-15 00:40）：doubao-provider 1.5.1 修掉「回合回一次就断」，工具调用两轮闭环打通 —— 热重载生效、容器未重启**：
  - **用户主诉**：「doubao一次性就回复了导致只要路由到doubao的请求都会断开, 因为doubao的回答会结束本次对话, 这是一个几乎无法使用的问题, 必须解决」。
  - **第一段根因（1.5.0）**：插件把客户端 `tools` 整条链路吞掉，模型永远只回文本；方案改为「提示词协议 + 围栏块解析 + 标准 `tool_calls` / `function_call` 帧」，不依赖上游原生 Function Calling。
  - **第二段根因（1.5.1，本轮）**：`doubao/convert.go` 的 `buildPrompt` 在正文为空时整条丢弃 assistant 消息，而助手发起工具调用的那条消息只有 `tool_calls`、没有 `content` → 提示词里没有「助手已调用 read_file」，模型不记得调过工具，叠加「涉及读文件就必须调用工具」规则后重复调用、永不产出正文。生产表现为第一轮出 `function_call`、回灌 `function_call_output` 后第二轮又调同一个工具、正文为空。
  - **修复**：`chatMessage` 增 `ToolCalls` 字段与 `toolCallsText()`，`buildPrompt` 把调用记录折成「助手：调用工具 read_file({...})」并排在「工具返回：」之前（参数兼容 JSON 字符串与对象两种写法）；`toolPromptSection` 补第 6 条「已有工具返回就必须基于结果作答，禁止重复调用同一个工具」。
  - **代码级**：新增 4 个用例（含 Responses 第二轮端到端三要素有序）+ `TestToolPromptSection` 补断言；`go vet ./...` 无输出；`go test -count=1 ./...` 112.9s、`go test -race -count=1 ./...` 139.3s 全绿；编码逐字节扫描 7 个文件 utf8 no-bom lf clean endnl，`CHANGELOG.md` 1316 CRLF / 0 孤立 LF（编辑过程一度把 `convert.go`、`executor_test.go` 写成 CRLF，已按字节还原后复核）。
  - **发布链**：代码 `e02a263`（8 文件 +218/−9）→ CI（5 平台成功、`darwin/arm64` cancelled 属 allow_partial 常态、`Release` success）→ 资产 5/5 checksums OK → `publish-assets.py doubao-provider 1.5.1 --allow-missing` → `validate-registry.py` OK 19 plugins → registry `96cca01`（32/32 仅动 doubao 段）→ 文档 `25d7509`，全部已推 origin/main。
  - **生产闭环（真实证据）**：install `http=200 / version:1.5.1 / restart_required:false`；日志 `plugin hot reloaded active_version=1.5.1 retired_version=1.5.0`；落盘 `.so` sha256 `3b419025…0f3f22` 与 release zip 内 `doubao-provider.so` 一致；容器 `cli-proxy-api Up 14 hours` 未重启；`configured/registered/enabled/effective` 四项均 true。行为实测：`/v1/responses` 第 1 轮 `function_call` 3 处 + 正文空 + 无围栏泄漏，第 2 轮 `function_call` 0 处 + 正文含工具结果（换 marker 复跑同样通过）；`/v1/chat/completions` 两轮同结论；8 工具场景第 2 轮正文给出「一共 5 个 .go 文件」。
  - **未复现（如实记）**：1.5.0 首次 `/v1/responses` 探测返回「很抱歉，我没有可用的 read_file 工具」，同形态请求后续复测均正常产出 `function_call`，该次失败未复现、不归因代码。
  - **文档**：`doc/4-bugs/2026-12-14_234500_doubao忽略tools导致agent回合回一次就断根因.md`（新增 §8 第二段根因）、`doc/5-tests/2026-12-15_003000_doubao-1.5.0至1.5.1工具调用桥接_测试记录.md`。
  - **遗留**：`darwin/arm64` 运行器池取不到 runner（5 平台口径与 1.4.3 一致）；工具极多时提示词与首字延迟会上升，未做工具数量上限。
- **本会话（2026-12-14 20:48 - 21:05）：opencode-provider 1.0.16 发布并修复 HTTP 499 误报 —— 热重载生效、生产行为验收通过、容器未重启**：
  - **根因**：`opencode/executor_stream.go` 流式收尾顺序为「先同步落盘用量、再关闭下游流」；用量快照落盘实测约 62ms，客户端收到 `response.completed` 后立即断开，关闭动作落入取消后的请求上下文，宿主记为 499。minimax 同路径空窗约 1ms 记为成功，故定性为 tracker 统计误报，不是上游不可用。
  - **修复**：调换顺序 —— 先 `MethodHostStreamClose`（约 236 行）再 `commitUsage`（约 241 行）；不采用「忽略所有 downstream closed」的宽泛忽略。新增 `executor_stream_test.go`（100 行）断言关闭时 usage 事件为 0；变异验证（把 commitUsage 前置）测试立即失败，证明可捕获旧顺序。`cgo-shim-build.py opencode` build/vet/test 全绿。
  - **发布链**：代码 `9e3779d`（5 文件 +146/−4）→ CI run `49262843741`（`Test (opencode)` success、5 平台 go-cross success、darwin/arm64 cancelled 属 allow_partial 常态）→ Release `481452671`（6 assets）→ 5/5 `sha256sum -c` OK → `publish-assets.py opencode-provider 1.0.16 --allow-missing`（sha256/size 本地计算，规避 GitHub API 未认证限流）→ `validate-registry.py` OK 19 plugins → registry `c06b61c`（66/14，仅动 opencode 条目）推送 `986e530..c06b61c`。
  - **远端 raw 回读**：version=1.0.16、artifacts=5、`versions[]` 含 1.0.16、无旧版 URL 残留；平台 linux/amd64、linux/arm64、darwin/amd64、windows/amd64、windows/arm64（darwin/arm64 缺失、未保留槽位）。
  - **生产 install 踩坑（重要运维结论）**：直接 `install?version=1.0.16` 返回 `plugin_manifest_invalid: direct plugin version "1.0.16" not found`，而宿主侧 curl 同一 raw URL 已拿到 1.0.16 —— 属宿主进程内 registry 视图滞后。宿主源码提供 `pluginStoreForceRefresh`（读 `refresh` 查询参数），加 `&refresh=true` 后 install 成功。**今后 install 新版本建议一律带 `refresh=true`。**
  - **热重载生效（未重启容器）**：install 返回 `version=1.0.16 / restart_required:false`；日志 `20:55:31 hot reloaded active_version=1.0.16 retired_version=1.0.15`；回读 path=`opencode-provider-v1.0.16.so`、四项启用态全 true；容器 `RestartCount=0`、`StartedAt=2026-12-14T00:30:42Z` 未变；落盘 .so sha256 `a4f6f896…1b43d1` 与 release zip 内 `opencode-provider.so` 逐字节一致。
  - **行为验收（499 复现）**：同款硬断客户端 `saw_completed=True elapsed_ms=2748 bytes=7637`，tracker 对应行 `failed=false / failure_status=0`（修复前同场景为 499）。
  - **口径更正（24h 全窗口分通道复核，12,762 条分页聚集）**：opencode 在 tracker 里是**两个 provider id**，混合过滤会掩盖差异 —— `opencode-provider`（OAuth，两个 gmail 凭据）222 条 / **181 条 499（81.5%）**，集中 08:53:29–10:57:35 UTC，**该通道 10:57:35 之后零流量**（19:01 凭据 CREATE 重建后也未承流），故修复无法在该通道取得行为验证；`openai-compatible-opencode1` 270 条 / 1 失败；`opencode2` 111 条 / 0 失败。
  - **修复后唯一 499 已定性为真实取消**：`sequence 227913 / 13:00:46 UTC / opencode1 / output_tokens=1 / ttft=911ms / generation=1.7ms` —— 流刚建立即被下游切断，语义正确的 499。**误报形态判据**：修复前 181 条中 168 条 `output_tokens > 60`（含 2103/1355/208）、median TTFT 3.4s，属长响应生成完毕后才断开；修复后唯一 499 的 output=1。**「完整响应后断开被误记失败」形态在修复后未再出现。**
  - **未验证（不得宣称全绿）**：OAuth 通道零流量待恢复后取证；两条 api-key 通道修复前本就 0–1 次失败，样本不足以证明改善幅度；已启动持续监控，后续 499 按「output_tokens 是否远大于 1」区分误报与真实取消。
  - **口径边界**：tracker 窗口仅最近 500 条，长期成功率需后续复看；本次为人工单次构造流量，不等于自然流量统计；`darwin/arm64` 本版缺失。
  - **文档**：`doc/3-实施/2026-12-14_210000_opencode-provider_1.0.16发布与499误报修复_生产验收记录.md`。
- **本会话（2026-12-14 20:45 - 21:00）：生产修复版被 08:30 重启抹掉后已重新装回 —— traework 1.0.8 / workbuddy 1.2.2 热重载生效，自动续期与 refreshedAt 落盘均已实测**：
  - **回退机制查清（日志原证）**：容器 08:30:42/43 启动时宿主配置已指向旧版，日志 `plugin loaded ... traework-provider version=1.0.6`、`workbuddy-provider version=1.1.1`；随后 08:30:55 平台按「旧文件清理」删掉 `traework-provider-v1.0.7/v1.0.8`、`workbuddy-provider-v1.2.0/v1.2.1/v1.2.2`（`old plugin file removed`）。即：重启 + 配置指向旧版 → 新二进制被当孤儿删除。**运维结论：容器一旦重启，必须复核版本并按需重装**。
  - **重装（未重启容器）**：`plugin-store/traework-provider/install?version=1.0.8`、`.../workbuddy-provider/install?version=1.2.2` 均返回 `installed` + `restart_required:false`；日志 `hot reloaded active_version=1.0.8 retired_version=1.0.6`（20:49:06）、`active_version=1.2.2 retired_version=1.1.1`（20:50:55）。**踩坑**：workbuddy 首次 install 只落盘不加载（无 hot reload 记录、`/keepalive/status` 仍是旧字段），**同版本再 install 一次才触发热重载**；traework 一次即生效。
  - **调度口径回读（两插件一致）**：`active_interval_hours=8 / check_interval_hours=1 / refresh_threshold_hours=7 / requested_interval_hours=8`。
  - **自动续期实测（定时轮，非手动 force）**：traework `last_run.when=2026-12-14T20:50:08+08:00`，29 账号 28 refreshed / 1 session-dead；workbuddy `20:51:58`，2/2 refreshed。凭据 `refreshedAt` 已落盘：traework 28 个 = `2026-12-14T12:50:08~10Z`（session-dead 账号无此字段，符合预期，session-dead 策略仍为 manual-toggle-only）、workbuddy 2 个 = `12:51:58Z`（此前缺字段的问题已消除）。落盘 `.so` sha256 与 release 一致：traework `c5a62cd6…561f02`、workbuddy `a94adf00…3c8b4d`。
  - **容器未重启**：`StartedAt=2026-12-14T00:30:42Z`、`RestartCount=0`；宿主机 `config/config.yaml` mtime=20:48:54，版本元数据已持久化到 bind mount。
  - **待取证（红线仍未闭环）**：以 12:50Z 为基准，下一轮自动续期应落在 19:50Z–20:50Z（12-15 03:50–04:50 CST），届时以 `refreshedAt` 差值确认实际间隔 ≤8h；已设自查提醒。容器若在此期间被重启，取证需重新起算。
  - **旁证（非本轮改动，未处理）**：宿主机 `/auths` 有 3 个 workbuddy 凭据文件，CPA 清单只列 2 个（`700fd592…` 于 20:53:46 被外部写入，未进清单）。
- **本会话（2026-12-14 19:30）：豆包思考推理能力实测 —— 「上游本来就不支持」被推翻，决定字段锁定为 `option.need_deep_think`**：
  - **用户问题**：「我们测试了豆包的模型，发现好像还是没有开启思考推理能力，是上游本来就不支持吗」。本轮结论：**不是上游不支持**。
  - **决定性证据（浏览器原始 SSE，真实点击发送，非重放）**：豆包网页端「专家」模式原始请求 `option.need_deep_think=3`、`ext.use_deep_think="3"`，原始 SSE 实测 `block_type={10000:8, 10040:2}`、`cot_switch=3,3`，UI 出现「已完成思考」折叠块 —— **上游确实会下发独立思考块 10040**。
  - **严格单变量双向验证（每轮只改一个字段）**：仅改 `option.need_deep_think` 为 `10001` → `10040` 消失（`cot_switch=10001`）；仅改 `ext.use_deep_think` 为 `"10001"` 而 ndt 保持 3 → `10040` 仍在。**决定字段是 option.need_deep_think，ext.use_deep_think 不是决定项**。（附：ext.use_deep_think 必须写成字符串，写数字回 710020202。）
  - **插件侧现状**：工作形态下发 `need_deep_think=10001`（completion.go:413）、文本形态下发 `0`（completion.go:518）、视频确认轮 `0`（completion.go:605），**三者都落在上游抑制区间** —— 这是插件拿不到思考块的直接原因。needDeepThinkOn=10001 定义在 doubao/protocol.go:141。
  - **未闭环（故未宣称已修复）**：生产账号「用户194105」在 ndt=3 时仍不下发 10040；浏览器账号「用户35650007802」在服务器侧被风控拒（710022002），**无法构造同账号同环境对照组**。剩余可查维度：账号思考权益、cookie 会话族、请求头族（x-flow-trace / last-event-id / 双 Agw-Js-Conv）、浏览器运行时。
  - **已排除维度**：flow_im_arch、各 option 字段、reasoning_effort 取值、签名（a_bogus + msToken）、请求头 UA、出口 IP、设备标识与 fp。（反向证据：生产账号**去掉签名反而被风控拒** 710022004，说明签名是必需项，与思考块无关。）
  - **产出**：根因文档 doc/4-bugs/2026-12-14_003000_doubao思考推理表现为不支持的根因.md 已改写为窄结论（撤回「上游不下发 10040」，新增第六节浏览器实测、第七节未闭环清单）；新增 doc/5-tests/2026-12-14_193000_豆包思考推理能力实测_测试记录.md。提交 8b1372b 已推送 origin/main（HEAD=origin/main）。
  - **本轮未改动 doubao/ 任何正式文件**（protocol.go 等属另一会话在改的范围）；临时凭据与实验产物本地/服务器均已清理；浏览器分组已 group_done(keep=true)。
  - **下一步**：先在生产账号上打通「ndt=3 → 出 10040」，再改 needDeepThinkOn 并发布验证；在此之前不动正式代码。

- **本会话（2026-12-14 11:47 - 12:05）：minimax-provider 签到恢复链路修复 —— 0.2.30 已发布生产（热重载生效、未重启容器）**：
  - **来源目标**：权威 Goal `tg_mjnhx280izmxlph6ov` 仍 active（持续监控生产 minimax-oauth、排查「CPA 日志无报错但会话突然断开」）。本轮聚焦签到/积分恢复链路可复现缺陷，**不把余额耗尽冒充会话中断根因**。
  - **根因**：① 自动签到只有 8h 固定 ticker，签到时刻随插件启动时间漂移，导致「过了凌晨 0 点仍未签到」；② 批量并发签到触发 429（实测 23/50），失败账号当天补不回积分；③ 恢复闸门复用 `fetchSignin(false)` 探活，签到 429 被误判为「凭据失效」，账号永久锁死 disabled（生产实证 a4c68a4bef5f6cfa 补回 400 分后仍停 disabled）。
  - **修复**：共享签到限速器（占用式串行闸门 + 最小间隔 + 429 退避 + Retry-After + 错误分级）；探活改会员信息接口 + 三态（401/403 失效、429/5xx/网络未知、200 有效），仅「明确有效」放行恢复；保活只续令牌，签到按 UTC+8 00:05 触发 + 全池启动补签 + 30 分钟失败重试；签到后即时刷新额度并判档；手动签到 claimed 口径修正 + 429 标记。
  - **偏离披露（必须显式说明）**：硬禁用线保持 **20**（不抬到 100，否则生产可用账号被全部移除造成 503），用户「低于 100 提前处理」落成**保活线 100（降权让位）**；恢复线维持 **>=100 滞回**（不按字面改成 `>0`，否则禁用/恢复振荡）。
  - **门禁与风格**：go build/vet/test/race 全绿（RACE_COUNT=0），cgo-shim 全绿；6-review 发现两处 iota 改为显式赋值后复验 PASS；测试 double `fakeCaller.responder` 最小加锁消除基线既有 race。
  - **发布链**：代码 `360bac2`（17 文件 +1840/-64）、registry `739189c`；tag `minimax-provider-v0.2.30`、CI run `49208163359`（Release job success，darwin/arm64 cancelled 属常态）、Release `481087507`（6 assets）→ 5 平台资产 ALL CHECKSUMS OK → validate-registry OK 19 plugins → 远端 raw version=0.2.30、逐条 size+sha 复算 ALL PASS。
  - **生产热重载（未重启容器）**：install HTTP 200 / restart_required:false；日志 `plugin hot reloaded active_version=0.2.30 retired_version=0.2.29`；落盘 .so sha256 `776f2c09f49fafc4d889facc52c3e998ea961fa166413c27f2086b01c16d386e` 与 release zip 逐字节一致；容器 RestartCount=0、StartedAt=2026-12-14T00:30:42Z 未变；启用态 install 前后全 true。
  - **行为取证**：热重载后 12:00:30~32 大量 auth WRITE（启动补签写回）；账号快照 total=50、enabled=41/disabled=9、credit 分布 <20=9 / 20-100=16 / >=100=25，disabled 数恰等于 <20 数（硬禁用线 20 生效）；出现 400/668/767/1026 等签到入账特征余额。面板顶层 credit=null 而 quota.credit 有值，再次印证「积分快照全为 None 是读数路径错」。
  - **文档**：`doc/3-实施/2026-12-14_120000_..._实施总览.md`、`doc/5-tests/2026-12-14_120000_..._测试记录.md`、`doc/6-review/2026-12-14_114700_..._6-review.md` 均已落盘，机器校验 release_status=allowed。
  - **未结案**：会话突然断开主线未定性 —— usage 499 指纹跨 provider 共有、非 minimax 特有，因果待排除自我流量后确认；21:13 样本仍无新证据；`571a9ae85c9a719d` 恢复后又 disabled 原因未查清。Goal 保持 active。
- **本会话（2026-12-14 11:22）：doubao-provider 生产停用根因定位与恢复（用户报「生产 doubao 好像停用了」）**：
  - **根因**：08:30 容器 stop/start 后，宿主按 config.yaml 里 doubao 的 `store.version=1.0.0` 去加载，但插件目录里只有 1.3.3~1.4.3 的 `.so`、没有 `1.0.0.so`，加载失败 → 管理 API 回读 `path=""` / `registered=false` / `effective_enabled=false`（`configured=true, enabled=true`）。同批 traework/workbuddy 也被抹回旧版、deveco 因 09:04 重装幸存，doubao 与 lobster 则因 config 版本指向不存在的旧 `.so` 而彻底未注册。registry 早已是 1.4.3、release 1.4.3 资产齐全、服务器 `doubao-provider-v1.4.3.so`（02:10 落盘）也在，纯粹是宿主 config 版本指针陈旧。
  - **恢复**：走标准 `plugin-store install`（热重载，不重启容器）→ `POST /v0/management/plugin-store/doubao-provider/install?version=1.4.3` 返回 `version=1.4.3 / restart_required:false / path=plugins/linux/amd64/doubao-provider-v1.4.3.so`；回读四项全 true、`path` 指向 1.4.3、meta version=1.4.3；config 内 store version 由 1.0.0 刷成 1.4.3；日志 `11:22:57 pluginhost: plugin loaded + registered plugin_id=doubao-provider version=1.4.3`。容器 `RestartCount=0 StartedAt=2026-12-14T00:30:42Z` 未重启。
  - **附带发现**：恢复后日志仍每 1-2 分钟 `[doubao] 工作模式菜单刷新失败：菜单刷新协调失败`（根因 `work_model_discovery.go:458` 单飞竞争，即思考推理根因文档的 TASK-122），与本次停用无关，待另行修。另 11:21:15 minimax-provider 0.2.29 也被（非本会话）重装恢复。
