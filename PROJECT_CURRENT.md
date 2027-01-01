# 项目当前状态

## 目标与范围

- 目标：维护 CLIProxyAPI (CPA) 的 Go 原生插件套件 `cpa-workbuddy-plugin`（registry.json 现有 18 插件条目：17 个 Provider + 1 个统一用量统计插件），提供多账号管理、动态模型发现、流式转发、专属现代管理控制台、扫码/Token 登录、保号巡检与统一 token 用量统计分析服务。
- 范围：仓库内 18 插件体系（registry.json 现为 18 条目 / schema_version=2）的代码实现、单元测试、资产构建、发布流水线、registry 元数据同步等。
  - **对外介绍口径**：README.md 自 2026-12-12 起只展开六插件 —— `workbuddy-provider`（腾讯 CodeBuddy 国内版 + Global 版）、`traework-provider`（Trae SOLO）、`opencode-provider`（OpenCode Go / Go Plus）、`minimax-provider`（MiniMax 订阅 + API Key）、`lobster-provider`（有道龙虾 LobsterAI）、`workbuddy-token-usage`（统一 Token 用量统计看板）。**其余插件仍在仓库与生产维护中，仅不在 README 展开** —— `qoderwork-provider`、`qoder-ai-provider`、`workbuddy-ai-provider`、`cursor-provider`、`zcode-provider`、`copilot-provider`、`qwenwork-provider`、`coze-provider`、`safeguard-killer`、`doubao-provider`、`glm-provider`、`free-provider`。
- 非范围：CLIProxyAPI 核心服务本体；跨项目文件修改。

## 项目概况

<!-- 2026-12-14 主线取证续：HTTP 499 通道锁定，Goal 保持 active
- 【2027-01-02 更正】上段「倾向 499 为客户端/用户主动中断」的定性已被证伪：经 api.luode.vip（New-API）的探针客户端全部正常收到 `response.completed`，但旧宿主 a372e61 在 New-API 提前关闭上游连接时把已交付终结 chunk 的请求误记为 499；直连 cpa.luode.vip 全部成功。根因与证据见 `## 当前状态` 与 `doc/4-bugs/` 499 记录。
- 会话突然断开主线（权威 Goal tg_mjnhx280izmxlph6ov）本轮取得新证据：tracker 24h minimax-oauth 14017 条中 499=125（客户端主动断连），全部原生流量、15+ 会话、54 条 output=0，集中 12-13 05/17/18 时；CPA 侧对 499 不记任何 error/warn，用户会话 ID mvs_b02f8849b7ff4d48b8a1096d588dbda5 在 CPA 日志查不到——直接解释「日志无报错但突然停止」。
- 静态核对 0.2.28 双修复完整（wire_profile send/open 全覆盖、terminalSeen 截断判定全覆盖），「截断被当成功」「HTTP/2 漏隔离」两条协议假设在当前代码路径证伪；修复后形态由 connection reset 变为 host.http.do_stream timed out（12-14 仍有 64 条 upstream execution failed）。
- 定性：499 为最可能通道，但触发源（客户端超时/用户中断 vs 上游劣化传导）无法从 CPA 单侧区分，因果未闭环；需客户端 pi-turn-runner/nginx 日志对齐。已追加到 doc/4-bugs/2026-12-13_231500_...md §8。
- 补充判据（12:16）：125 条 499 中 122 条有 ttft 且集中在 3.5–4.0s（上游首字节健康），延迟 2.5–60s 分散、仅 3 组同秒批量 → 排除「上游连不上/超时导致取消」，倾向 499 为客户端/用户主动中断（因），属上层产品行为、非 CPA Bug；见 Bug 文档 §8.7。
- 0.2.30 发布/热重载状态不变（active_version=0.2.30、容器未重启）。本轮无代码改动、无新发布。
-->

- 已下线插件：`gemini-provider`（2026-10-11）、`notion-provider`（2026-10-22）。**`doubao-provider` 2026-10-22 下线、2026-11-14 以工作模式 0.1.7 重新上线；0.1.8 面板重写与导入导出、0.1.9 书签一键授权、0.1.11 测试模型改别名目录 + conversation_mode 改整数、0.1.19 出站 session 组过滤（后被 0.1.21 撤销）、0.1.20 错误码文案改写、0.1.21 真实设备指纹 `s_v_web_id` 采集、0.1.22 新增网页链路别名 `doubao/web`、0.1.31~0.1.38 多账号会话粘性/拒答态/封面图/msToken 自动续期/空闲保活、0.1.39 吸收 ChinaCPA 视频生成逻辑 —— 均已上线并热重载，生产 `active_version=0.1.39`（2026-11-25）。**

- **本会话（2026-12-17 00:15 - 14:35）：doubao 会话锚点与降职观测重构 —— 五个周期十二个最小任务全部闭环（实现 + 真实测试 + 变异验证 + 6-review + 计划回写），本轮未 bump 版本、未 dispatch CI、未发布、未重启生产容器**：
  - **交付物**：生产代码 8 个文件（新增 `doubao/session_anchor.go`、`doubao/upstream_session.go`、`doubao/degrade_probe.go`；修改 `doubao/scheduler.go`、`doubao/executor.go`、`doubao/completion.go`、`doubao/convert.go`、`doubao/work_model_discovery.go`）；测试 5 个文件（`test/doubao/` 下 `session_anchor_test.go`、`upstream_session_test.go`、`degrade_probe_test.go`、`work_model_cache_test.go`、`cross_cycle_regression_test.go`）；6-review 5 份（`doc/6-review/`）；实施总览 1 份（`doc/3-实施/2026-12-17_001516_doubao会话锚点与降职观测重构_实施总览.md`）。
  - **CYCLE-01 会话锚点（TASK-01 至 TASK-03）**：新增 `doubao/session_anchor.go`，会话键按执行元数据、显式会话头、宿主派生身份三级优先级取值并做低熵剔除；绑定表 TTL 30 分钟，绑定命中优先于负载平摊，绑定账号冷却后换号并重绑；执行侧账号与调度侧不一致时按会话键回钉，回钉失败降级为原选号逻辑。改 `doubao/scheduler.go` 与 `doubao/executor.go`。8 个用例与 4 条变异通过。
  - **CYCLE-02 上游会话增量续接（TASK-04 至 TASK-06）**：新增 `doubao/upstream_session.go`，同一会话复用同一条上游会话并只发送新增用户轮；增量计数落在折叠之前（`doubao/convert.go`），锚点不连续或续接报错一律安全回退全量历史并重记锚点。改 `doubao/convert.go`、`doubao/executor.go`、`doubao/completion.go`。16 个用例与 4 条变异通过。
  - **CYCLE-03 降职观测（TASK-07 至 TASK-08）**：新增 `doubao/degrade_probe.go`，`completionResult` 增 `HasReasoning` 与 `Degraded` 字段，高推理档连续 2 次无推理块判降级并进入 30 分钟冷却，简单短请求与技能管线不判降级，冷却窗口内重复样本不重复计数。改 `doubao/completion.go`、`doubao/convert.go`、`doubao/executor.go`。13 个用例与 3 条变异通过。**归因红线未破**：本轮只把「推理能力是否被静默剥夺」变成可判定事实，「会话不固定导致降职」的因果仍未证实。
  - **CYCLE-04 目录账号对齐与未投放账号排除（TASK-09 至 TASK-10）**：工作模式目录缓存改按账号分桶，桶键用 `anchorAuthKey(authID)` 与账号锚点统一归一化；后拉账号不覆盖前账号目录，同账号并发刷新单飞、不同账号各有独立通道；失败刷新不清空该账号已有成功目录。「被记为未投放」是观测事实、「此刻被排除出候选集」是执行动作，两者分离；排除须同时满足开关打开、占比不超过 0.5、排除后仍有可用账号，任一不满足即回滚为只告警不排除；开关默认关闭（`CPA_PLUGIN_DOUBAO_WORK_MODEL_EXCLUDE_UNASSIGNED=1` 门控）。改 `doubao/work_model_discovery.go`。排除行为测试经真实 `handleSchedulerPick` 路径断言。
  - **CYCLE-05 跨周期回归与发布收口（TASK-11 至 TASK-12）**：新增 `test/doubao/cross_cycle_regression_test.go` 六个用例；视频链路用归一化投影断言（请求体含六处非确定字段：随机标识三处、`option.unique_key`、时间戳两处），归一化后其余字段逐字节相等，并自检首轮与确认轮投影互不相同、同形态两次构造投影相等。**TEST-24 口径修正**：原「逐字节比对」被实测证伪，改为归一化投影。视频两段式链路确认未被本轮改动触碰。
  - **验证证据**：镜像目录 `.cpa-verify/doubao` 执行 `CGO_ENABLED=1 go vet ./...` 通过、`CGO_ENABLED=1 go test -count=1 ./...` 通过（末行 `ok github.com/luode0320/cpa-workbuddy-plugin/doubao 131.331s`）；`gofmt -l` 本轮文件零输出；`static_owner_router.py` 命中 STYLE-01/02/04/06，结论 `STYLE: PASS`；计划文档三个门禁全过（`validate_engineering_docs.py` 退出码 0、`check_punctuation.py` 输出 `punctuation: ok`、`check_plan_readiness.py --tier full` 输出 `PLAN READINESS: READY (tier=full)`）；五份 6-review 结论均为 `STYLE: PASS`。
  - **变异验证**：CYCLE-01 四条、CYCLE-02 四条、CYCLE-03 三条、CYCLE-04 五条、CYCLE-05 三条，全部在镜像目录注入、确认目标用例失败、还原后逐文件比对一致。**编译失败不算有效捕获**，注入点必须保留被删代码引用的变量。
  - **本轮明确未做**：不 bump `doubao/VERSION` 与 `doubao/main.go:70` 的 version（当前均 1.5.6）、不 dispatch CI、不发布版本、不重启生产容器；不修改 `doubao/executor_failover.go`、`doubao/executor_stream.go`、`doubao/protocol.go`、`doubao/session_sticky.go`、`doubao/main.go`、`doubao/cooldown_model.go`、`doubao/failover.go`、`doubao/models.go`；不引入第三方依赖；不新增生产代码中仅测试可达的函数、字段、数据或第二入口；不读取、不回显任何真实凭据；不处置外来约 205 个未跟踪条目。
- **本会话（2026-12-17 00:15 - 00:50）：doubao 会话锚点与降职观测重构 —— 零提问可开工实施总览已落盘并过三门禁（本轮只写计划，插件代码未动、版本未 bump、未发布）**：
  - **交付物**：`doc/3-实施/2026-12-17_001516_doubao会话锚点与降职观测重构_实施总览.md`（776 行 / 76,140 字节，UTF-8 无 BOM、LF、无控制字符）。来源方案文档仍是 `doc/3-实施/2026-12-16_150000_doubao会话锚点与降职观测重构方案.md`（做什么与为什么），本实施总览是「按什么顺序做、怎么验证做对了」，同一来源对象只维护这一套实施计划。
  - **计划骨架**：五个周期十二个最小任务。CYCLE-01 会话锚点（TASK-01~03，新增 `doubao/session_anchor.go`，改 `doubao/scheduler.go:119` 与 `doubao/executor.go:217`）；CYCLE-02 上游会话增量（TASK-04~06，新增 `doubao/upstream_session.go`，改 `doubao/request_stage.go:115`、`doubao/completion.go:321-324/:417/:536/:618`、`doubao/convert.go:136`）；CYCLE-03 降职观测（TASK-07~08，新增 `doubao/degrade_probe.go`，改 `doubao/completion.go:1361`）；CYCLE-04 目录账号对齐（TASK-09~10，改 `doubao/work_model_discovery.go:112/:124/:470/:530/:562`）；CYCLE-05 联调收口（TASK-11~12）。
  - **编号体系**：REQ-01~05、AC-01~12、CYCLE-01~05、TASK-01~12、TEST-01~24、PROBE-B-01/B-02/C-01/V-01、STYLE-01~06、FEAS-001~006、GAP-B-001/C-001/D-001/V-001、DEP-01~09、RSK-01~08、ROLLBACK-01~05、STOP-01~07、EXT-001~010、BASELINE-01~06。
  - **归因纪律（红线，未破）**：用户命题拆两段 —— A「请求不固定在同账号同会话」**已证实**（源码层：`doubao/main.go:432` 注册 `pluginabi.MethodSchedulerPick` 后接管选号，`doubao/scheduler.go:44` 的 `pickAccount` 与 `doubao/usage_rotation.go:85` 的 `pickByLeastServing` 全程不读会话标识）；B「这导致降职」**未证实**，交给 CYCLE-03 用数据判定。CYCLE-03 判定口径只表述为「推理能力是否被静默剥夺」，依据 `doubao/protocol.go:95` 的 `blockTypeDeepThink` 推理块存在性，**不引入等价于上游实际模型的字段**（`PROJECT_MEMORY.md` 0.1.22 实测 `model_id`/`model_type` 恒为 `"38"`）。
  - **增量红线（未破）**：增量计数必须落 `doubao/convert.go:136` 的 `buildPromptWithReserve` **折叠之前**（折叠调用点 `doubao/executor.go:245` 与 `doubao/executor_stream.go:45`，折叠后已无法区分新增用户轮）；复用与增量必须同时做；锚点不连续一律安全回退全量历史（宁可重复不能丢上下文）。
  - **已知限制（如实登记，未写成已验证）**：① `doubao/.local_cookie.txt` 本轮实测不存在 → 真实链路探针不可执行，登记 GAP-B-001，CYCLE-02 标为受限计划（先落计数与回退，续接行为以观测开关默认关闭）；② 生产近 6h 无豆包推理流量 → 降级代理指标无样本，登记 GAP-C-001，CYCLE-03 第一步只观测不降档；③ 值为 `-1` 的未投放账号占比本轮未取数 → 登记 GAP-D-001，CYCLE-04 排除动作带回滚分支（可用账号不足时回滚为仅告警）；④ 上游实际模型不可观测 → 登记 GAP-V-001，明确放弃该方向。
  - **反方批判（4 段，含最强反对论点与缓解）**：① 豆包网页协议无多轮结构，`wjmboss/ChinaCPA` 的 `internal/provider/doubao/doubao.go:654` 的 `flattenMessages` 与 `linuxhsj/doubao-free-api` 的 `src/api/controllers/chat.ts` 恒新建并删会话 → 不取消阶段 B，理由是 `wangchuxiaoji-oss/doubao2api` 的 `doubao2api/unified_server.py:82-134` 的 `ExpertQuotaTracker` 以会话为单位追踪额度，且本插件 `doubao/completion.go:82/:83` 已有续接点字段并在 `:330/:331` 透传；阶段 B 第一步设计为「先做再按结果推进」，方向由 L2 探针裁决。② 会话键取值不当会造成跨用户串号（比不复用更严重）→ 缓解靠长度与熵双门槛（移植 `traework/session_auth.go:110` 的 `minSessionEntropyChars`）、日志只写指纹、上游会话锚点以「会话键加账号」为键。③ 无推理块可能是上游短请求表现而非降级 → 第一步只观测，判定收紧为「高推理档且非平凡请求」，技能管线（`doubao/completion.go:518/:520` 恒 `AgentMode` 2 与 `NeedDeepThink` 0）排除在外。④ 排除未投放账号可能清空账号池 → 先统计占比，排除带回滚分支。
  - **门禁（三个脚本实测退出码全 0）**：`check_plan_readiness.py` → `PLAN READINESS: READY (tier=full)` 退出码 0（九项全 OK）；`validate_engineering_docs.py --profile implementation_overview` → `"valid": true` / `"status": "PASS"` / errors 空 / 67 个 ID / 图块 `flowchart: 2, sequenceDiagram: 1` / 图片决策 `na` / `warnings` 为空 退出码 0；`check_punctuation.py --lang zh` → `punctuation: ok` 退出码 0。
  - **本轮明确未做**：不改 `doubao/` 生产代码、不改配置、不 bump `doubao/VERSION` 与 `doubao/main.go:70` 的 version、不 dispatch CI、不发布、不触碰生产容器；`traework/` 与 `D:\谷歌云盘\luode-skills\` 跨项目只读；不读取、不回显任何真实凭据。
- **本会话（2026-12-17 01:05 - 01:28）：doubao 实施总览一致性修正 —— 测试层级口径统一、文件交叉引用对齐、状态记录更正、基线表述更正（本轮只改计划文档与状态记录，插件代码未动、版本未 bump、未发布）**：
  - **修正起因**：上一笔提交 `b99c982` 推送后复核发现三处一致性问题，均已在本轮修正并重新过门禁。
  - **修正一（测试层级口径）**：10.2 的「层级」列原先混装「边界 / 异常 / 哨兵 / 接口级」四种取值，性质分类占了层级位置。已拆成两列：「层级」固定为单元级、接口级、页面级三档，「用例性质」单列为行为、边界、异常、哨兵，并在 10.2 开头写明口径定义与「本轮不产生页面级用例」的原因（落点全在 Go 内部逻辑，面板降级状态展示在 6.3 已归为独立变更）。裁决依据是 Goal 原文 G5 R9 规定的三档口径，与压缩摘要里的「集成级 / 端到端级」表述冲突，以 Goal 原文为准并在文档内显式写明。
  - **修正二（文件交叉引用）**：12.3 原写「10.2 登记的四个测试文件」，而测试文件实际登记在 6.2。已把 12.3 与 AC-12 的引用统一指向 6.2 的文件与符号落点清单。核对源码后确认测试文件实为六个而非四个：新增 `session_anchor_test.go`、`upstream_session_test.go`、`degrade_probe_test.go`，修改 `work_model_discovery_test.go`、`request_stage_test.go`、`video_chain_test.go`；TEST-23 是全量合跑命令，不落单个文件，已在 6.2 表尾写明。frontmatter 的 `complexity` 同步改为「5 周期 12 任务 9 生产文件 6 测试文件」。
  - **修正三（状态记录）**：本文件原写「764 行 / 74,317 字节」与「唯一 warning 是新文件未跟踪」，与实际不符，已改为实测值「776 行 / 76,140 字节」与门禁实测 `warnings` 为空。
  - **门禁（三个脚本本轮实测退出码全 0）**：`check_plan_readiness.py` → `PLAN READINESS: READY (tier=full)` 九项全 OK 退出码 0；`validate_engineering_docs.py --profile implementation_overview` → `"valid": true` / `"status": "PASS"` / `errors` 空 / `warnings` 空 / 67 个 ID / 图块 `flowchart: 2, sequenceDiagram: 1` / 图片决策 `na` 退出码 0；`check_punctuation.py --lang zh` → `punctuation: ok` 退出码 0。编码复扫：UTF-8 无 BOM、CRLF 与 CR 均为 0、控制字符 0、无 em dash 与 en dash 与全角空格；三个门禁正则（未决、空话、方向级未验证）与 placeholder 词表全文命中数均为 0。
  - **修正四（基线表述，01:22 - 01:28 收口复核）**：计划文档第 49 行的「代码基线」原写成 `HEAD = ae85234...`，第 381 行的 DEP-01 原写成「仓库 `main` 分支 `HEAD` 为 `ae85234...`，`origin/main` 与本地一致」，第 362 至 366 行的 EXT-001 至 EXT-005 原把基线写成「仓库当前工作树 `ae85234`」，frontmatter 的 `updated_at` 原停在 `2026-12-17 00:44`。这四处把基线提交写成了「当前 HEAD」，与本会话连续三笔提交后的真实仓库状态不符，会让接手者按错误基线核对行号。已改为：基本信息与 DEP-01 一律写「基线提交 `ae85234f4ad407646762bd128fff03bc2ca1a891`」并注明「全部行号引用以该提交为准，本计划落盘时 `doubao/` 源码自该提交起未发生任何变更」；EXT-001 至 EXT-005 的版本列改为「基线提交 `ae85234`」；`updated_at` 更新为 `2026-12-17 01:22`。修正依据是实测命令 `git diff --stat ae85234..HEAD -- doubao/` 输出为空，证明插件源码自基线提交起零变更，全部行号引用仍然成立。修正后文档为 776 行 / 76,260 字节，编码复扫仍为 UTF-8 无 BOM、CRLF 与 CR 为 0、控制字符 0，三个门禁正则与 placeholder 词表全文命中数仍为 0。
  - **过程事实（如实登记）**：本轮首次调用文档质量门禁时脚本自身报 SyntaxError，原因是 `D:\谷歌云盘\luode-skills\delivery-rules\scripts\validate_engineering_docs.py` 于 01:13 被其他会话改写且当时处于语法损坏状态（该仓库对本会话跨项目只读，未做任何修改）；该文件随后被其他会话修复，重跑即通过并返回 `warnings` 为空。
  - **本轮明确未做**：不改 `doubao/` 生产代码、不改配置、不 bump 版本、不 dispatch CI、不发布、不触碰生产容器；未提交其他会话的遗留改动与未跟踪 `.tmp_*` 文件。

- **本会话（2026-12-16 14:31 - 16:40）：doubao 请求→响应链路重构调研 —— 「会话不复用」机制缺陷已证实、降职因果未证实，四阶段重构方案已落盘（本轮仅调研与方案，未改代码、未提交、未发布）**：
  - **用户诉求**：「doubao插件的请求推理到响应的过程还是有问题, 要重构, 找一下github的豆包反代, 看看是怎么回事? 有可能是请求不会固定再一个号的一个会话中, 导致请求降职很厉害。」
  - **反代对照（修正先前粗略说法）**：普通文本主路径，**主流反代与本插件都不复用上游会话** —— doubao2api 有 `conversation_id` 续接能力但主路径按请求透传；doubao-free-api 恒 `need_create_conversation:true` 且流结束删会话；ChinaCPA `doubao.go:506` 每轮新建（仅视频确认轮续接）。**本插件在这一维度不是异常**；真正差异是 doubao2api 有降级探测与自愈（`ExpertQuotaTracker` 连续 2 次无 reasoning 判降级、30 分钟冷却、`/health` 暴露 `expert_degraded`），本插件完全没有。
  - **已证实的机制缺陷**：① `doubao/completion.go:321-324` 非确认轮一律新随机 `local_conversation_id` + `request_stage.go:117-128` 普通文本恒 `NeedCreate:true`，而普通 OpenAI 客户端不回传上游 `conversation_id` → `stageContinuation` 永不触发；② 插件注册 `scheduler.pick`（`doubao/main.go:432-433`）后宿主 `SessionAffinitySelector` 会话亲和被完全绕过（宿主 SDK `conductor_selection.go:831/2790/3132/1410`：`hasPluginScheduler()` 时 `LookupSessionAffinity` 直接返回 `unsupported`，插件 `Handled:true` 直接采用），同会话请求被按承载次数平摊到 12 个账号；③ `doubao/work_model_discovery.go:124/476/530` 工作模式目录是**单账号全局缓存**，后拉账号覆盖前一个 → **目录与执行账号错配**（更高可信的降职候选）；④ `doubao/completion.go:1361-1374` `completionResult` 无「上游实际模型」与「是否降级」字段 → **降级完全不可观测**；⑤ 技能管线恒低配（`completion.go:518-533` `AgentMode:2` + `NeedDeepThink:0` + `ModelItemKey:"0"`）。
  - **归因纪律**：用户命题「会话不复用 → 降职」拆成两段 —— A「请求不固定在同账号同会话」**已证实**，B「这导致降职」**未证实**（无生产流量证据）。B 必须等阶段 C 的降职观测能力落地后用数据判定，**不得写成已证实结论**。
  - **生产取证现状**：账号池 12 个；近 6h 日志**无 doubao 推理流量**（只有保活、msToken 续期、`工作模式菜单刷新失败`、`cooldown probe failed`）；同期真实流量在 traework；`token-usage-feed.ndjson` executor_type 分布 workbuddy 53681 / traework 23373 / qwenwork 8121 / glm-provider 26，**无 doubao 记录**（该 feed 不含 doubao，非查询失败）。→ 无法用生产日志证明跨账号分布与降职发生率。
  - **重构方案（四阶段）**：A 会话锚点（新增 `doubao/session_anchor.go`，复用 `traework/session_auth.go` 会话键优先级链 + 低熵剔除，绑定表 TTL 30 分钟，绑定优先于负载平摊、绑定失效换号并重绑）→ B 上游会话复用（新增 `doubao/upstream_session.go`，同会话固定 `local_conversation_id` + 按已发送 user 轮数**只发增量**，锚点不连续或上游过期则**安全回退全量历史**）→ C 降职观测（新增 `doubao/degrade_probe.go`，`completionResult` 增 `UpstreamModel`/`HasReasoning`/`Degraded`，高推理档连续 2 次无 reasoning 判降级、30 分钟冷却）→ D 目录账号对齐（`workAliasCache` 改按账号分桶、`-1` 未投放账号移出工作模式候选集）。顺序 A→B→C→D，C 可与 A 并行。
  - **待验证项**：V1 宿主运行时是否真下发 `execution_session_id`/`derived_session_id`（**阶段 A 前置**，需执行侧脱敏打印 `req.Metadata` 键名集合）；V2 同会话跨账号分布；V3 上游实际模型是否等于请求档位；V4 `-1` 账号占比；V5 上游静默降级真实触发条件。
  - **明确不做**：不重启生产容器；不动视频两段式请求形态；不改工作模式三处 `model_item_key` 一致性；技能管线档位先观测再决定；不把「会话不复用」写成已证实降职结论。
  - **文档**：`doc/3-实施/2026-12-16_150000_doubao会话锚点与降职观测重构方案.md`（含反代对照表、根因清单 P0-1/P0-2/P1-1/P1-2/P2-1、四阶段方案、门禁与发布链路、风险与停止条件）。

## 当前状态

- 目标：持续监控生产 `minimax-oauth` / `minimax/MiniMax-M3.1-Flash` 的失败流量并解决 499 失败；当前焦点是旧宿主 adapter 的 499 记账误判。
- 生产插件：`minimax-provider` 已上线 `0.2.32`（close 顺序改为先关下游流再关上游流，带测试断言），启用态 `configured/registered/enabled/effective_enabled` 全 true，未重启容器，`logging-to-file=false`。
- 生产宿主：实际运行 commit `a372e61d5de4bdd3286956a8019e2e319633f5cb`（`X-Cpa-Build-Date=2026-11-27T13:47:56Z`），早于上游 `terminalDelivered` 修复；仓库 go.mod 的 v8.0.32 不能当作生产版本。
- 499 根因（已验证）：旧宿主 `internal/pluginhost/adapters_executors.go` 的 `observeAndTranslateExecutorStream` 在 `ctx.Err()!=nil` 时无条件 `PublishFailure(ctx, ctx.Err())`（`context.Canceled` → 499）；经 New-API（api.luode.vip）转发时，New-API 收到 `response.completed` 后立刻关闭到 CPA 的上游连接，CPA handler 取消 attemptCtx，触发旧逻辑误记失败；客户端实际已收到完整 200 + `response.completed`。
- 误判证据：经 api.luode.vip 的 12 条探针客户端 12/12 正常 completed，CPA 同期 12 条记录中 5 条 499；直连 cpa.luode.vip 同形态探针（包括读到 completed 即关闭）全部成功、0 个 499；0.2.32 前后同形态 api 探针均出现 25%–40% 随机 499，说明 0.2.32 不足以消除。
- 现状（2027-01-02 03:50 CST 只读查询最近 2 小时）：minimax/MiniMax-M3.1-Flash 500 条中成功 317、失败 429=111、失败 499=69，499 误记仍在发生。
- 修复层面：上游 CLIProxyAPI v8.1.20+（v8.1.44/v8.2.0/main 已确认）在 `adapters_executors.go` / `handlers_stream.go` 引入 `terminalDelivered`、`ObservePluginExecutorTerminalChunk`、`SupportStreamDelivery`，终结 chunk 已交付后的取消改为按成功记账；生产 `a372e61` 不含该修复。需要升级生产 CPA 宿主或等价补丁，本仓库（仅插件）无法修改宿主二进制。
- 非范围：CLIProxyAPI 宿主本体；其他插件；GitHub 历史 Release/tag 与生产落盘文件清理。

## 已完成

- 2027-01-02：minimax-provider 0.2.32 发布与 499 根因取证：
  - 代码改动（0.2.32）：`minimax/internal/plugin/executor.go` 的 `closeStreams` 改为先 `StreamCloseDownstream` 再 `StreamClose(upstream)`，附中文原因注释；`minimax/internal/plugin/executor_test.go` 在 `TestExecuteStreamHappyPathClaudeSource` 末尾增加 close 顺序断言（旧代码失败、新代码通过）；`minimax/VERSION=0.2.32`、`minimax/CHANGELOG.md` 更新。
  - 门禁与发布：`go build/vet/test/race`、`scripts/cgo-shim-build.py minimax`、`gofmt`、STYLE `6-review`、HEADER/HARDCODE/POLLUTION/CODE RULES GATE 均通过；代码提交 `3019798` → CI run `53187871732` success（6 平台 + Release job）→ Release `minimax-provider-v0.2.32` 7 资产、下载校验 `ALL CHECKSUMS OK` → `publish-assets.py minimax-provider 0.2.32` → registry 提交 `a94f7f7` → 远端 raw 6 平台 size+sha 全通过。
  - 生产部署：`POST /v0/management/plugin-store/minimax-provider/install?version=0.2.32&source=source-636fa01121af`（首次因 raw CDN 缓存 502，等待 15s 重试）返回 200 `installed`、`restart_required=false`、path `plugins/linux/amd64/minimax-provider-v0.2.32.so`；等待 40s 后 `/v0/management/plugins` 启用态与 install 前快照逐字段一致（全 true），accounts 返回 `version=0.2.32`，panel 200；`logging-to-file` 恢复 false；未重启容器。
  - 499 取证：生产宿主按响应头确认为 `a372e61`（不是 go.mod v8.0.32）；其 `adapters_executors.go` 的 `publishResult` 在 `ctx.Err()!=nil` 时 `PublishFailure`；`conductor_stream.go` 的 attemptCtx 被 handler 在下游上游连接关闭时取消；上游 v8.1.20+ 已以 `terminalDelivered` / `ObservePluginExecutorTerminalChunk` / `SupportStreamDelivery` 修复该误判。
  - 行为验证：经 api.luode.vip 的 12 条短探针客户端 12/12 收到 200 + `response.completed`，CPA 同期 12 条记录出现 5 条 499（lat 1.5–1.8s），证明 0.2.32 的 close 顺序调整不足以消除；直连 cpa.luode.vip 探针全部成功。
- 2027-01-03：按用户要求移除 `doubao-provider` 插件：
  - 仓库删除：`doubao/` 源码与测试目录、`test/doubao/`、`assets/icons/Doubao.png`、`registry.json` 中 `doubao-provider` 条目（21→20）、`.github/workflows/build.yml` 的标签触发、dispatch 选项、测试矩阵、PLUGINS 映射、Release 条件与 tag 解析、DISPLAY 映射、头部注释和仅针对 doubao 的 race 步骤、118 份 `doc/**/*doubao*|*豆包*` 专属文档、本地 `release-assets/doubao-provider-*` 缓存。
  - 校验：`python3 scripts/validate-registry.py` 输出 `OK registry.json: 20 plugin(s), schema_version=2`；`.github/workflows/build.yml` YAML 可解析；`grep -rn -i doubao .github/workflows/build.yml registry.json` 无命中；预提交门禁通过。
  - 生产：`PUT /v0/management/plugins/doubao-provider/config` 将 `enabled` 置为 `false` 并回读成功；`/v0/management/plugins` 返回 `configured=true`、`registered=false`、`enabled=false`、`effective_enabled=false`、`path=plugins/linux/amd64/doubao-provider-v3.0.1.so`；未调用 DELETE，未删除落盘 `.so` 与 10 个豆包账号文件，未重启容器。
  - 保留项：GitHub `doubao-provider-v*` 历史 tag/Release 未删除；如需彻底清理生产落盘 `.so` 与账号文件需另行确认。
- 2027-01-03：doubao-provider `3.0.1` 面板授权时间、授权过期时间与测试响应时间：
  - 代码：`StoredAuth` 新增 `authorized_at` 与 `expires_at`；直连登录回调解析 `Set-Cookie` 的 `Max-Age`/`Expires` 并记录会话主 Cookie 过期时间；旧账号以 `created_at` 回退授权时间、从旧 `cookies` 快照的 `sessionid`/`sessionid_ss`/`sid_tt` 取最晚非零 `Expires`；`/accounts` 返回两个新字段；`/test-active` 返回 `duration_ms`；面板账号卡展示授权时间与授权过期时间、排序改为授权时间，测试结果显示响应时间。
  - 本地验证：`CGO_ENABLED=1 go test -count=1 ./...`、`go test -race -count=1 ./...`、`cgo-shim-build.py doubao` 通过；`gofmt -l doubao/*.go` 无输出；`CODE RULES GATE`、`POLLUTION` 与风格路由 `STYLE: PASS`；6-review 与计划文档门禁通过。
  - 发布：代码提交 `7c7e539`、registry 提交 `2ac6761` 已推送；CI run `53184821916` success（29 作业），6 平台 zip + checksums 下载 `ALL CHECKSUMS OK`；`validate-registry.py` OK，远端 raw version=3.0.1、槽位保留 3.0.0/2.0.0/1.5.8，linux zip HEAD 200。
  - 生产：`plugin-store install` 返回 `installed`、`restart_required=false`、落盘 `doubao-provider-v3.0.1.so`；overview `version=3.0.1`、10 账号可用、21 模型；`/accounts` 10 个账号均返回非空授权时间与过期时间；`/test-active` `ok=true`、`duration_ms=3011`；面板资源页 200 且含新增文案；未重启容器。
- 2027-01-03：doubao-provider `3.0.0` 直连改造与发布闭环：
  - 代码：新增 `doubao/direct_auth.go`、`doubao/direct_api.go`、`doubao/direct_exec.go`、`doubao/direct_error.go`，重写 `authfile.go`、`models.go`、`login.go`、`executor.go`、`executor_stream.go`、`main.go`、`management.go`、`panel.html` 与直连测试，删除旧命令行源文件与测试；代码提交 `ecaba71`。
  - 验证：`CGO_ENABLED=1 go test -count=1 ./...`、`go test -race -count=1 ./...`、`cgo-shim-build.py doubao` 全绿；`gofmt -l` 无输出；编码扫描 41 文件无问题；`CODE RULES GATE`、`POLLUTION` 均 PASS；计划文档与 6-review 文档三门禁通过。
  - 发布：CI run `53171503117` success（29 作业），6 平台 zip + checksums，下载校验 `ALL CHECKSUMS OK`；registry 提交 `02ca1d2`，`validate-registry.py` OK，远端 raw 与资产 URL 均 200。
  - 生产：`plugin-store install` 返回 `installed`、`restart_required=false`、落盘 `doubao-provider-v3.0.0.so`；overview `direct`/`3.0.0`/10 账号可用/21 模型；模型刷新与 test-active 成功；非流式与流式真实请求 HTTP 200；未重启容器。
- 2027-01-02：minimax-provider 0.2.31 —— 生产 `minimax-oauth` / `MiniMax-M3.1-Flash` 成片 HTTP 400 修复与发布闭环：
  - 根因判据：生产监控显示 400 呈账号级波次（15:52–15:56 成功账号 7 个与 400 账号 22 个不重合；16:14–16:17 又有 16 个不同账号连续 400 后恢复）；本机探测复现上游 HTTP 400 `当前功能被限制，请联系客服获取详情`，按普通 400 不可重试透传会让客户端反复重试、无法触发宿主冷却。
  - 代码改动（2 文件 +12 行）：`minimax/internal/errclass/upstream.go` 识别「当前功能被限制」并映射 `ClassRateLimit`/429/`Retryable=true`；`minimax/internal/errclass/minimax_test.go` 增加该场景用例。
  - 本地验证：`go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1`、`python3 scripts/cgo-shim-build.py minimax` 全绿；`gofmt -l` 两个 Go 文件无输出；`static_owner_router.py` 命中 STYLE-01/02/04/06 输出 `STYLE: PASS`；`HEADER/HARDCODE/POLLUTION/CODE RULES GATE` 均 PASS。
  - 发布链：代码提交 `ef9b829`；CI run `53166418995` success（minimax Test、6 平台构建与 Release job 全 success）；Release `minimax-provider-v0.2.31`（id 506670168）6 zip + checksums 下载 `ALL CHECKSUMS OK`；registry 提交 `9260c3d`；远端 raw version=0.2.31、6 平台 size+sha 复算 `ALL PASS`、无旧版残留（versions[] 历史块按标准保留）。
  - 生产部署：`POST /v0/management/plugin-store/minimax-provider/install?version=0.2.31&source=source-636fa01121af` 返回 HTTP 200 `installed` / `restart_required=false`（首次因 raw CDN 5 分钟缓存报 502 `direct plugin version "0.2.31" not found`，按踩坑 28 等待重试成功）；`/v0/management/plugins` 显示 path 更新为 v0.2.31.so、启用态字段与 install 前快照逐字段一致；`/v0/management/plugin-store` 显示 `installed_version=0.2.31`；`/v0/management/plugins/minimax-provider/accounts` 返回 `version=0.2.31` 且 HTTP 200；panel 200。
  - 证据缺口：无法读取宿主机 `docker logs` 的 `hot reloaded` 行与落盘 `.so` sha256（本环境 SSH 18998 被对端关闭，`/v0/management/logs` 因 `logging to file disabled` 返回 400）；未重启容器。
- 删除 `traework/context_budget.go` 及裁剪专用测试（`context_budget_test.go` / `head_clamp_test.go` / `partial_pair_test.go`）：移除 `trimMessagesToBudget`、头尾保留、工具调用成对清理、`context_char_budget` 配置解析与面板字段；`executor.go` 流式/非流式不再裁剪 `messages`，历史全量透传。
- 删除 `traework/agent_v3.go` 中全部请求截断逻辑：移除 460 KiB 完整请求体预算二分截断、`fitAgentV3Transcript`、`agentV3TruncateUTF8`、`agentV3TailUTF8`、`utf8ValidPrefix`、省略提示；`buildTraeAgentV3Body` 始终用完整 transcript 构造请求体。
- 新增 `TestBuildTraeAgentV3BodyPreservesFullTranscript`：验证序列化超过旧 460 KiB 上限时最早与最新消息仍完整保留。
- 单测与隔离构建：`python3 scripts/cgo-shim-build.py traework` 全绿（`go test ./...` 85.333s）。
- Release：`traework-provider-v1.0.12`（id 505635994），官方 GitHub Actions run `53005159379` 构建发布成功（28 job success，darwin/arm64 runner 被取消，`allow_partial=true`），资产为 5 平台（linux amd64/arm64、windows amd64/arm64、darwin amd64）+ checksums，checksums 全匹配。
- registry 已指向 Release URL 并推送（提交 `de86b8d`）；远端 raw registry 核对 `version=1.0.12`、5 平台 URL/size 全部匹配且 HEAD 200。
- 生产部署：`POST /v0/management/plugin-store/traework-provider/install?version=1.0.12&source=source-636fa01121af` 返回 `status=installed`、`restart_required=false`、path=`plugins/linux/amd64/traework-provider-v1.0.12.so`；生产 `/v0/management/plugins` 复核启用态全 true，`/v0/management/plugin-store` 显示 `installed_version=1.0.12`，`context_char_budget` 已从 `config_fields` 与插件配置中消失。
- 生产复核（2027-01-01，当前可用 traework 别名模型 `GPT-6-Luna1`）：短请求 HTTP 200（1.7s / 2.1s）、流式短请求 HTTP 200（12 行、`[DONE]`）、带早期暗号的 13k token 普通长历史请求 HTTP 200 且 `content='蓝色凤凰'`（完整上下文可用）；29 个 traework 账号仍全 active。
- 移除截断后的长请求边界：`x
` 重复 38,000 次（CLI 请求体 114,120 bytes，agent-v3 完整请求体约 4 倍）被上游返回 U002，插件按 400 `invalid_request_error` 返回（不进入账号冷却）；随后短请求与短流式均 HTTP 200，无 503。

## 待办

- 解决 499 需升级生产 CLIProxyAPI 宿主到包含 `terminalDelivered` 修复的版本（v8.1.20+，建议最新稳定版），或由用户提供宿主升级/操作通道（SSH 或控制台）。升级可能涉及容器重启，需用户明确确认后再执行。
- 宿主升级后复测：经 api.luode.vip 同形态探针，确认客户端正常完成且 CPA 不再记 499；同时只读复核 minimax/MiniMax-M3.1-Flash 的 499 占比是否归零。
- `doubao-provider` 已移除，其他插件不受影响。

## 阻断

- 生产宿主机 SSH 不可达（`172.81.101.229` / `45.207.222.65` 的 22/18998 均 `kex_exchange_identification: Connection closed` 或超时），本环境无法读取 `docker logs`、落盘 `.so` sha256，也无法升级/重启生产容器。
- 当前仓库只包含插件，无法修改生产宿主二进制；生产 commit `a372e61` 早于上游修复，宿主机升级或等价补丁需用户侧决定/操作。
- 生产 `doubao-provider` 的落盘 `.so` 与历史 Release 保留未清理，彻底清除需另行确认。

## 验证

- 0.2.32 本地与发布：`go test`/`go test -race`/`cgo-shim-build.py minimax` 通过；STYLE `6-review` PASS；Release 7 资产校验通过；registry 远端 raw 6 平台核对通过。
- 0.2.32 生产：`plugin-store install` 200、`restart_required=false`；启用态与 pre snapshot 一致；accounts 返回 `version=0.2.32`；panel 200；`logging-to-file=false` 已回读确认。
- 499 误判复现：经 api.luode.vip 12 条短探针客户端 12/12 completed，CPA 记 5 条 499；直连 cpa.luode.vip 同形态探针 0 条 499。
- 最近 2 小时只读统计（2027-01-02 03:50 CST）：minimax/MiniMax-M3.1-Flash 500 条中成功 317、429=111、499=69、其余 3。
- 仓库清理检查：`python3 scripts/validate-registry.py` 输出 `OK registry.json: 20 plugin(s), schema_version=2`。

## 交接点

- 本轮提交：代码 `3019798`（0.2.32 close 顺序 + 测试断言）、registry `a94f7f7`；当前 HEAD 为此后的文档更新提交（若已提交）。
- 生产状态：`minimax-provider` 运行 `0.2.32`（启用态全 true）；生产宿主 `a372e61`；未重启容器；`logging-to-file=false`。
- 499 结论：不是用户主动断连，而是旧宿主 `a372e61` 的 pluginhost adapter 在 `response.completed` 已交付后收到 New-API 提前关闭触发的取消，仍按 `ctx.Err()` 记失败 499 的记账竞态；0.2.32 不足以修复。
- 下一步门：升级生产 CPA 宿主到 v8.1.20+（或等价补丁），需用户确认/提供操作通道；未升级前 499 仍会继续发生，不应把统计中的 499 解读为用户断开。
- `doubao-provider` 已停用但插件文件与账号文件保留；删除详情见此前交接（118 份专属文档与源码在回收站，Git 历史未改写）。
