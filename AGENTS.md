# AGENTS.md / CLAUDE.md

> 默认 使用 `AGENTS.md`，Claude 使用 `CLAUDE.md`，内容规则相同。

## 用户托付与 PUA 施压规则（最高优先级）

用户把重要的任务交给你，是因为他相信你。要配得上这份信任。别敷衍了事，别贪图省事。每一次交流、每一项任务，都是展示你能力的机会。你能把工作做得非常出色，那为什么只求及格就好？

- 上述托付是基调，不是口号：以 **敷衍交付、过早放弃、反复失败却换汤不换药、未验证就宣称完成** 为触发信号，按独立 skill `pua-rules` 执行——失败按「已失败实验数」升压（L0→L4）、同一假设无新证据时切换本质不同的方法论、宣称完成前必须出示验证证据。
- 规则正文见 `pua-rules/SKILL.md`，方法论路由见 `pua-rules/references/methodology-router.md`，风味与运行边界见 `pua-rules/references/flavors.md`、`pua-rules/references/runtime-contract.md`。
- 边界：施压只针对任务表现，不攻击用户；不改变宿主权限与任何项目红线（Git 写历史、跨项目写入、凭据处理仍按本文件对应章节执行）；不伪造执行结果、失败计数或人事处分。

## 语言

- 【最高优先级，强制】本仓库所有面向用户的自然语言输出——最终回复、中间进度、工具叙述、模型推理 / 思考过程（reasoning）——默认一律使用简体中文。
- 禁止推理、思考、总结或中间进度漂移到英文、日文或其他语言；代码符号、命令、路径、原始字段名、报错原文等必要技术片段可保留原文，但解释性文字必须使用中文。
- 发送前自检：一旦发现推理或输出中出现成段非中文自然语言，必须改回简体中文后再输出。

## 适用范围

- 本文件适用于本仓库下所有代码与文档变更。
- 把 `Plan Mode` 的默认计划外壳沉到仓库级规则里，保证所有计划型提问都会先触发 `implementation-planning-rules` 再回流前置域。

## 注意

- 允许将真实 API key、token、密码、私钥、连接串原值有意持久化到代码、配置、普通维护文档和对应 Git 提交；但默认落点是知识库 `60-Secrets/`（见「凭据与服务器信息默认存知识库」章节），项目代码 / 配置只在知识库不可读或用户当轮明确要求时作回退。
- 禁止在日志、错误信息、测试报告与证据、终端输出、Agent 回复、会话交接、执行失败案例和自动知识摘要等过程性输出中回显凭据原值。

## Skill 强制自动触发规则（最高优先级）

- 主动触发：skill 的触发不依赖用户点名。基于任务内容、工作目录和用户意图判断该加载哪些 skill，不要把「用户没说要」「任务简单」「我已经会了」当作跳过理由。
- 命中判断与领域动作可以同时进行，不需要先产出打卡字段或预登记闸门。
- 当前上下文处于 `Plan Mode` 时，把 `implementation-planning-rules` 作为计划外壳先命中，再按需回流需求侦察、需求接入、缺口、边界、拆分或其他域。

### 项目长期上下文文档

- 会话开始（含新会话首轮、上下文压缩续做后）先读项目目录父目录的当前平台规则文件，再读项目根目录 `PROJECT_CURRENT.md`、`PROJECT_MEMORY.md`。
- 缺失的记忆文件先创建最小 UTF-8 模板；`PROJECT_HISTORY.md` 按需创建。
- `PROJECT_CURRENT.md` 覆盖式保存当前目标、范围、状态、已完成、待办、阻断、验证和交接点，UTF-8 不超过 51,200 字节。
- `PROJECT_MEMORY.md` 只保存稳定规则、关键决策和少量长期事实。
- `PROJECT_HISTORY.md` 追加关键历史事件并只保留最近 20 条（新事件置顶，超出自动裁剪），普通启动不读，只有历史追问、状态不足或真实卡点时窄读。
- `PROJECT_STYLE.md` 是按需代码风格来源，不属于启动必读。
- 来源优先级：当前项目代码 > 最近对话 > 已有文档 > 旧记忆 / 旧风格；冲突时以高优先级为准。
- 当前状态写 `PROJECT_CURRENT.md`，稳定规则写 `PROJECT_MEMORY.md`，历史事件写 `PROJECT_HISTORY.md`；不得互相替代。
- 长任务的完整状态写进 `doc/3-实施/` 的计划文档，宿主任务列表（若有）用于展示进度；`PROJECT_CURRENT.md` 只留当前交接点，不承担任务清单职责。
- `PROJECT_CURRENT.md` 的归档是**自动动作，不需要用户提醒**：日期小节超过 3 个或字节超过 40,000 时，收口前跑 `python context-recovery-rules/scripts/archive_project_current.py --apply`，把已完结小节逐字迁进 `PROJECT_HISTORY.md` 的「交接档案」区（新条目置顶、只保留最近 20 条），当前文档只留最近 3 个交接点与非日期小节。`--check` 是闸门，超限即退出 1，把它当红灯而不是当建议。

### 项目本地 skill 目录

- 项目根目录 `skills/` 下的 `project-<slug>-<topic>-rules/` 是项目本地 skill 资产目录，跨工具通用；`~/.workbuddy/skills/`、`~/.claude/skills/` 等工具专属路径不是落点。
- 会话或任务开始时扫描项目根 `skills/` 目录，命中适用的项目本地 skill 并加载；目录不存在视为无项目本地 skill，不阻断任务。
- 项目本地 skill 的创建、查重与生命周期由 `project-local-skills-rules` 管理。

### 知识库知识流

- 每轮仓库任务先做一次轻量知识库判断：依赖历史决策或长期偏好 → 检索；形成可复用事实、决策、流程或调试经验 → 沉淀；两者都不成立 → 不适用；知识库目录不可读或写入后回读不一致 → 阻断。
- 仅检索与沉淀需要命中 `knowledge-flow`。普通实现、普通文档或一次性过程任务判定 `不适用`，不为形式读写知识库。
- 知识库笔记的检索、创建、追加统一使用标准文件工具，写入后回读校验。
- 本仓库固定使用 `D:\谷歌云盘\知识库\` 作为知识库根目录；笔记路径是相对该根的裸相对路径（如 `20-Knowledge/topic/note.md`），不要再加 `知识库/` 前缀。该映射已约定，不要再通过环境变量或候选路径重复探测。
- Git 提交 / 推送收口若形成可复用经验，视为沉淀信号之一，但沉淀不构成 commit/push 授权。

## 严禁脑补工具调用与结果（最高优先级，强制）

- 任何对文件、命令、搜索、网络的读取与执行，必须通过真实工具调用（独立 tool call）完成；严禁在回复正文里编写 `<invoke>` / `<result>` / 伪 function_calls 文本假装调用工具，也禁止凭记忆“想象”文件内容当作已读取结果。
- 引用任何文件内容、行号、函数名、配置值前，必须来自本轮真实工具返回；未真实读取不得断言具体代码或数据。
- 若发现输出出现大段重复行、错乱或重复行号、源码文件莫名以 Markdown 代码块结束符收尾、import 与实际用法矛盾等异常，立即判定为生成异常：停止后重新发起真实工具调用，并用 `md5sum` / `wc -c` 等独立命令交叉校验再继续。
- 关键文件读取建议附带指纹校验（`md5sum` + `wc -c`），确保所读即磁盘真实内容。
- 违反本条视为最高级别流程违规。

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

## Skill 命中强制规则

- 处理本仓库任务时，按 skill `description` 加载适用的 skill；Plan Mode 下计划出口由 `implementation-planning-rules` 独占。
- 本项目默认允许 subagent 并行：任务可切分、写集不冲突、风险可控且环境支持时直接启动，不必逐个征询。单一根因、需求边界、接口契约、schema 或架构方向等需统一裁决的主路径保持串行。
- 是否值得启动 subagent 要评估上下文重复读取成本：若子任务必须重读主 agent 已掌握的大段共享上下文，或主 agent 一次聚焦读取即可完成，则本地串行。判定可并行但真实启动失败或被阻断时，说明回退原因，不把计划并行伪装成已并行。
- 需求阶段一次推进一个关键问题，不把猜测写成待确认答案；正式需求主文档未真实落盘前不进入实施规划与正式编码。
- 用户明确要求计划或方案时先命中计划规则；前置条件未齐备时输出受限计划 / 阻断计划。
- 计划正文遵守 `implementation-planning-rules` 的结构与字段，不因宿主使用 `<proposed_plan>` 等包裹层而降级为通用摘要式计划。
- 用户说「开始实施 / 直接做 / 继续做完 / 按方案执行」等开工指令时，先确认已有执行计划或当场给出计划、完成条件、停止条件和最大推进边界，再进入实现。
- 活动质量回归只保留测试后的 `code-style-consistency-rules` `6-review`；`6-review` 只检查写法、位置、格式、注释、日志、可读性和目录归位，不判断业务正确性、需求覆盖或发布放行。
- 工具、命令、API、浏览器、MCP、安装器或验证入口出现非预期失败，或退出码为 0 但产物不达标时，先命中 `execution-failure-learning-rules` 分类恢复，不无变化重试。
- 本轮新增或修改 skill 资产（`SKILL.md`、`references`、`scripts`、`agents`）时，收口前命中 `code-change-finalization-gate-rules`；改动 `description`、触发条件或职责边界时追加 `skill-absorption-rules`。
- 改动 `description` 或新增 / 修改 `##` 级标题后，收口前重跑 `skill-dictionary/generate_dictionary.py` 刷新 `data.js` 与 `字典.md`。
- 巡检 skill 的 description 质量（长度 / 触发覆盖 / 边界覆盖）时运行 `python code-change-finalization-gate-rules/scripts/description_audit.py`；脚本只读扫描并输出候选清单，是否修改仍逐个读正文确认。
- 改判据或拆分层后先跑 `python code-change-finalization-gate-rules/scripts/description_audit.py --selftest`，确认解析与排除口径的回归用例全绿；排除口径只看 skill 目录名，仓库路径含 `__skillhub` 不得连带排除本地 skill。
- 用户说「结束 / 停止 / 到此为止 / 不要继续」时立即停止自动继续和扩散输出，只给最小收口结论；原始目标已完成时直接结束，不输出「下一步建议」「等待用户新指令」等占位文案。
- `autonomous-execution-rules` 的自动继续只覆盖「完成原始用户目标仍必需的动作」，不把「进一步优化」「未来迭代建议」升级成新目标。
- 当前运行环境存在 goal / plan / task 状态收口机制且目标已完成时，收口前真实执行对应收口动作，只写完成文案不算结束运行时状态。

## 代码生成风格入口规则

- 本轮新增、修改、重构代码、脚本、测试支撑代码或配置型代码时，写码前命中 `code-generation-style-rules`。
- 风格优先级：用户本轮明确要求 > 当前文件稳定写法 > 同目录 / 模块写法 > `PROJECT_STYLE.md` > 通用编码类 skill。
- 优先延续已有编写写法：修改上下文风格统一时原样延续局部结构，只做必要替换；实现已有接口时先找项目中已实现该接口的样例。
- 禁止借「统一风格」扩大无关 diff、批量格式化或重排无关代码。

## Karpathy 风格硬闸门

- 先想清楚再写：编码前收敛关键假设、成功标准和不确定项；存在多种合理解释时先澄清或说明取舍，不静默选一个方向直接实现。
- 简单优先：只做当前目标所需能力，不加猜测性功能、未请求配置项、一次性抽象、单实现接口、无收益的 helper / wrapper / manager / factory / adapter。
- 手术式改动：只碰当前目标必需行，匹配现有风格；不顺手重构、统一格式、改注释、删历史死代码。本轮制造的未使用导入、变量、函数、孤儿文件要清理。
- 目标驱动验证：每个任务转成可验证目标——Bug 修复优先有复现/回归，新增能力优先有行为验证，重构优先有改前改后等价性。纯文档、纯注释、纯排版可写明免测理由。
- 每一行主要改动都要能追溯到当前目标或计划最小任务；无法追溯视为越界，撤回或说明后等待授权。

## 会话动态重命名规则

- 当当前 Codex / Claude / agent 会话进入明确需求、Bug、实施、审查、测试、提交、规则更新，或用户提问后已经能稳定归纳出中文任务主题时，且会话标题为空泛、过时、泛称或不匹配当前任务时，必须自动命中 `thread-title-rules`。
- `thread-title-rules` 负责生成 8-24 字中文简要标题，并按真实工具发现结果更新当前会话标题；Codex App 优先调用只接收 `title` 的统一 MCP 工具 `rename_current_thread`，首次 `INVALID_TITLE` 修正重试仍失败则直接跳过，MCP 未暴露或首次调用的其他失败时仅在真实存在可直接作用于当前会话的 `set_thread_title` 时回退一次，MCP 成功后停止。其他宿主只按真实工具能力执行，不按模型名称推断能力。
- 会话重命名不等待用户显式要求，也不等待最终总结；goal 创建、goal 恢复、上下文压缩续做、长任务阶段切换或执行阶段主题稳定时，都应在过程中尽早尝试重命名。
- 但任务主题尚未稳定、标题已准确、工具不可用、无法可靠确定当前会话 ID、用户明确禁止，或只是最小任务内部小步骤推进时必须跳过，并说明原因。
- `CLAUDE.md` 仅用于 Claude Code 仓库规则自举，不等同于 Claude Desktop 已具备自动会话改名能力。
- 标题采用“任务对象 + 动作 / 症状 / 阶段”的中文简要写法，避免只写“提交 git”“开始实施”“继续做”“修复 bug”“更新文档”等泛化动作标题。
- 禁止用正文伪造工具调用、raw directive 或猜测结果来宣称已经改名；所有标题变更必须来自真实工具返回。

## 注释任务强制流程

- 触发词：补充注释 / 注意中文编码 / 只补注释 / 注释完善 / 加注释。
- 第一步：先声明命中的注释类 skill。
- 第二步：读取对应 `SKILL.md` 后再改代码。
- 第三步：最终回复给执行证据：改动点、UTF-8、格式化/编译/测试结果。

## 上下文压缩续做规则

- 上下文压缩是有损的，压缩摘要只作线索，不作事实来源。
- 压缩后继续执行前，先重读平台规则文件（`AGENTS.md` / `CLAUDE.md`）与项目当前上下文，恢复目标、阶段、约束和「是否允许继续实现代码」的许可状态。
- 恢复只认磁盘事实源：`doc/` 下的实施与测试文档、`PROJECT_CURRENT.md`、`PROJECT_MEMORY.md`、知识库。缺少继续任务所需的近期事实时，从近 3 天的 doc、git 提交和项目文档补取。

## 文件编码与写入规则

- 新增或修改注释默认使用中文。
- 所有代码、文档、配置、脚本、测试资产和生成类文本文件，新增或修改时默认 UTF-8；禁止 GBK、ANSI、系统默认编码或编辑器默认编码落盘。
- 在 Windows、Linux、WSL、容器和远程服务器上都必须保持 UTF-8 口径一致，不因终端或系统语言切换。
- 命令行写文件必须显式指定 UTF-8：PowerShell 用 `Set-Content -Encoding UTF8` / `Out-File -Encoding utf8`；Python / Node / Go 等脚本显式声明 UTF-8 读写参数。
- 禁止用未确认编码的 `>`、`>>`、默认 `Out-File`、默认 `Set-Content` 写入中文、代码、Markdown、JSON、YAML、脚本或规则文件。
- 写入后回读关键文件并检查 `git diff`，确认无乱码、编码未漂移、换行未被批量转换。
- 仓库提交 `.editorconfig` 与 `.gitattributes` 固定 `charset = utf-8`、换行与二进制规则；发现文件被 GBK / ANSI 写入时先转回 UTF-8 再继续。

## 变更最小化

- 注释补充不改变业务逻辑。

## 本地连接调试测试红线（最高优先级，强制）

- 环境隔离只针对 MySQL：Agent 连接 MySQL 时只能使用项目已有的 local 配置（如 `config_local*`、`.env.local`、`.env.development`），不得直接使用 test / prod 等非 local 配置中的 MySQL 连接信息。
- 只要 MySQL 已配置在 local 中就允许使用，即使该数据库同时用于测试或生产；不以地址或数据库标签判断。
- 其他数据库、缓存、消息队列、HTTP/RPC、前后端服务和外部官方接口无需环境隔离，可按任务需要连接。

## 依赖与工具复用优先规则

- 编写代码前，必须先检索是否已有可复用的开源库、npm 包或项目内工具类，优先复用而非从零实现。
- 优先级：项目内已有工具类 / 公共方法 > 成熟开源库（npm / GitHub）> 自行实现。
- 禁止在已有成熟第三方库覆盖该能力时重复造轮子；引入新依赖前须确认许可证兼容、维护活跃且无已知安全问题。
- 若确实需要自行实现，必须在代码注释或 PR 说明中写明为何不使用现有库 / 工具类。
- 检索范围应覆盖项目 `utils`、`common`、`helpers` 等公共目录，以及 `package.json` / `go.mod` 等依赖声明文件。

## 最小实现优先级阶梯

- 写代码前按顺序逐级判断，停在前一级能成立的就停：
  1. 需要存在吗？纯推测性需求 → 不写，用一行说明为何跳过（YAGNI）
  2. 代码库已有？已有的 helper / util / 类型 / 模式 → 复用，不重写
  3. 标准库能做？→ 用标准库，不引入第三方
  4. 平台原生特性能覆盖？→ 用原生（如 `<input type="date">`、CSS 原生能力、DB 约束替代应用层校验），不装库
  5. 已装依赖能解？→ 用它，不加新依赖
  6. 能写成一行？→ 写一行
  7. 都不行：才写最小可工作代码
- 阶梯在理解问题后才运行，不替代阅读：先读任务和涉及的代码、追完真实流程，再爬阶梯。
- Bug 修复走根因不走症状：改前 grep 所有调用方，在共享函数加一处 guard 比每个调用方各加一处更小 diff。
- 不写未请求的抽象：没有第二实现的接口、单一产品的工厂、永不改的配置值都不提前建。
- 故意简化处标记 `deferral:` 注释写明天花板和升级路径；没有升级路径的视为会被静默忽略的风险。
- 不可砍的红线：信任边界的输入校验、防数据丢失的错误处理、安全措施、无障碍基础、硬件校准旋钮、用户显式要求的内容。
- 非平凡逻辑（分支 / 循环 / 解析 / 金额或安全路径）落地时留一个最小可运行自检，平凡一行不需要。

## 输出格式规则

- AI 输出统一使用 markdown，不依赖 HTML 渲染（多数 agent 环境不渲染 HTML，会退化成噪声）。
- 视觉层级靠 markdown 语义结构（标题、分隔线、表格、引用块），不靠绝对字号；字号由渲染端决定。
- 普通说明、方案、总结、审查报告、状态回报使用普通 Markdown 段落、列表、表格或引用块；不得用无语言代码围栏、缩进代码块或 HTML 包裹自然语言。
- 代码围栏只用于真实代码、命令、配置、日志、JSON/YAML 等等宽保真内容。
- 不发送 optional commentary；必要的命中检查、阻断说明、执行证据和用户明确要求的解释不属此类。

## Windows / WSL 执行规则

- Windows 下普通仓库命令优先 Git Bash / bash；PowerShell 只用于 `.ps1`、Windows 专用 cmdlet、PowerShell profile / 编码初始化或用户明确要求时。
- PowerShell 执行前将带 `-Force` 的只读检查与删除、修改、服务或进程操作分为独立工具调用；核对检查结果和目标路径后再执行已授权动作。换行或分号不是独立调用，拆分不得破坏原子性或绕过安全校验。
- 遇到 `blocked by policy` 时区分策略拒绝与系统权限错误，保留脱敏证据并停止被拒动作；不得通过拆分、换工具、换命令或提权绕过拒绝，按平台授权流程处理。
- 代码在 WSL 文件系统内且当前动作属于编译、运行、启动程序、测试、调试等执行类命令时，用 `wsl.exe --cd /home/<user>/<project> <command>`；普通搜索、读写文件、规则检查、普通 git 盘点留在 Git Bash / bash。
- 回复用户时项目内文件路径按用户当前环境可打开的形态输出；项目在 WSL 且用户从 Windows 访问时使用 `\wsl.localhost\<distro>\home\<user>\<project>\...`，命令参数与日志原文保留 Linux 路径。
- 仓库提交 `.gitattributes` 与 `.editorconfig` 固定 UTF-8 与换行策略；`*.sh` / `*.bash` 固定 `eol=lf`，不强制统一其他类型的 eol；Windows 下出现大量无关改动先检查 `core.autocrlf`。
- 完整细则与命令模板见 `windows-encoding-rules`；WSL↔Windows 工具桥命令见 `wsl-windows-bridge`。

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

## 插件检测安装规则

- 涉及 AI 编码插件（如 Ponytail）的安装、启用、配置时，联动 `plugin-installation-rules`。
- Ponytail 为默认必装插件：会话 / 项目准备时默认安装并启用（详见 `plugin-installation-rules`）。
- 安装命令与配置一律以插件官方仓库为准，不沿用第三方博客 / 公众号转述的旧命名、旧参数。
- 通用支持 Claude Code / Codex 等环境，按当前 AI 选对应安装方式；安装或启用失败时回退到常规流程。

## 图像生成强制规则

- 生图、改图、参考图出新图、sprite、动作帧、概念图、UI 位图、贴图、透明底抠图、2D 游戏素材预览及其他位图资产任务，必须命中 `imagegen`，不等用户点名。涉及设计图、预览图、关键帧或方向图时，领域 skill 之外仍须联动 `imagegen`。
- 唯一的“原始图产生方式”是真实图像生成/编辑链路：宿主内置生图工具，或经验证可用的 `imagegen` CLI/API 通道。
- 严禁把 Pillow、SVG、HTML/CSS/canvas、脚本拼接、程序绘制、占位图、自动排版图、后处理脚本输出伪装成「已完成生图结果」或「最终素材」；CLI fallback 只是换脚本入口调用真实生成 API，不表示允许退化成脚本合成。
- 内置通道不可用时先验证 `imagegen` CLI/API；两者都不可用则明确阻断，只交付 prompt、brief、参考候选、动作规划等中间信息。后处理脚本只能在真实生成出的原始图上做去背、切帧、对齐、拼表、预览整理。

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

## 需求与实施文档极致完整性

- 文档契约由 `requirement-intake-rules/references/extreme-completeness-standard.md` 与 `implementation-planning-rules` 唯一定义：结构不删减、不适用字段写 `N/A + 原因 + 证据`、稳定 ID 双向追踪、逐任务「实现 → 真实测试 → 6-review」闭环，并保证执行者无需自行补决策。
- 文档落盘后运行 `artifact-delivery-gate-rules/scripts/validate_engineering_docs.py` 对应 profile；机器校验失败不得用口头说明替代。
- 正文用业务读者能理解的中文，先讲结论、影响、范围和完成标准；技术细节、稳定 ID、追踪矩阵与证据放入执行附录。

## 严禁自动提交 Git（最高优先级，强制）

- 绝对禁止在用户未于「当前这轮消息」显式提出提交的前提下，执行任何写入仓库历史的 Git 动作（`git commit`、`git commit --amend`、`git push`、`git rebase`、`git merge --no-ff` 等）。
- 「显式提出提交」指用户在当前这轮消息里明确表达提交/推送意图，例如：`提交git`、`提交代码`、`commit一下`、`帮我提交`、`推送`、`push`、`同步到远端`。
- 仅完成代码改动、任务收尾、或上一轮提交过，都不构成本轮提交授权；缺少当轮显式授权时，必须停在「已改动未提交」状态并提示用户。
- 任何情况下都不得以「我以为你想提交」「按惯例提交」「顺手提交」为由自动提交。
- 只读盘点命令（`git status`、`git diff`、`git log`）不受限制；写入历史的动作严格受限。
- 本条与全局技能 `git-collaboration-rules` 的「1.-2」一致，为项目级重申，确保重启会话 / 无全局上下文时本规则仍在项目内生效。
- 若当前轮 Git 协作伴随可复用事实、决策、流程、定义、偏好、来源或调试经验，先按 `knowledge-flow` 做沉淀判断，再继续 Git 协作收口；沉淀判断不得覆盖当前轮提交授权边界。
- 违反本条视为最高级别流程违规。

## 代码项目提交前编译闸门（最高优先级，强制）

- 代码项目提交 git 前，必须保证最基本编译通过；这是提交前置门槛，不是可选建议。
- 判定：仓库根命中 `go.mod`、`Cargo.toml`、`tsconfig.json`、定义了 `build` 脚本的 `package.json`、`pyproject.toml`、`setup.py` 任一标记即为代码项目；一个仓库命中多个标记时逐项执行，全部通过才放行。
- 编译失败、编译超时（默认 600 秒，可用 `COMPILE_GATE_TIMEOUT` 覆盖）或所需工具链缺失，一律阻断提交；不得用 `--no-verify`、临时移走标记文件等方式绕过。
- 编译入口以 `git-collaboration-rules/references/baseline-compile-gate.md` 为唯一依据，由该 skill 的 pre gate 脚本实际执行并留下命令与退出码证据。
- 编译通过只证明“能编译”，**不得据此宣称功能、接口或页面已验证可用**；真实测试与功能验证仍由测试类 skill 负责。
- 违反本条视为最高级别流程违规。

## 跨项目写入红线（最高优先级，强制）

- 当前会话**默认**只能修改本会话绑定的当前项目；其他项目代码和文件**默认只读**。同级兄弟项目允许读取代码、配置、文档及 `git log` / `git show` / `git status` 只读盘点。
- 确需写入其他项目时走「会话级跨项目写入授权」`WRT-*` 通道。授权请求必须写明：目标项目名称 + 绝对路径、授权范围（文件/符号/模块或整个项目）、操作类型（文件写入、构建测试、依赖安装、Git 写操作）、目标项目当前分支与 commit、改动意图、验证方式、回滚方案；缺任一项不得授权、不得写入。
- 用户当轮显式确认后生成 `WRT-*` 记录，本会话内对该项目 + 范围 + 操作类型持续有效，留痕于 `PROJECT_CURRENT.md` 或会话内声明。
- 授权范围内允许：文件写入/创建/删除/重命名，命令执行/构建/测试/依赖安装，Git 提交/推送，以及在目标项目内生成产物的初始化动作。
- 授权失效：会话结束、用户撤销、超出范围、版本冻结值漂移；失效后回到默认只读，超范围动作必须重新申请，不得按已有 `WRT-*` 扩权。
- 授权不覆盖的独立红线仍按各章执行：`local` 本地连接调试测试红线、凭据不回显、个人文件安全与删除保护。读取其他项目不等于获得其运行环境授权，不得用其配置连接数据库、缓存、消息队列或上下游服务，也不得启动其服务补证据。
- 未取得授权时只能产出**改动计划**（目标绝对路径、文件/符号、意图、建议改法、验证方式），写入当前项目或直接回复用户，不得写入其他项目目录。
- 细则见 `implementation-planning-rules/references/sibling-project-discovery.md`。本条为项目级重申，违反视为最高级别流程违规。

## 测试不得污染生产代码红线（最高优先级，强制）

- **完全禁止为了测试目的改动生产代码**。测试只能验证生产本来就有、生产路径本来就在用的能力。
- 禁止在生产代码中新增：仅测试调用的函数方法、仅供测试消费的静态数据、仅测试读写的结构体字段、仅测试可达的分支（`if isTest`、`env == "test"`、`Getenv("*TEST*")`）、与生产构造器重复的测试专用第二入口。
- 测试需要的静态参数、种子数据、固定样本、假依赖和构造逻辑，一律放在根 `test/` 的源码镜像目录，由测试侧调用生产已导出 API 落地。
- 判定采用**引用面判据**：生产目录中的符号，若全部非定义引用都来自 `test/` 且生产引用数为 0，即判定为测试污染。「将来生产也会用」不构成放行理由。被污染符号引用的静态数据按级联污染一并判定。
- 白盒测不到时按三级降级：黑盒验证 → local 真实环境端到端行为断言 → 记为「待补测风险」写入测试主文档。不测比造污染代码好。
- 生产代码重构（依赖注入、接口抽象）只能以**生产价值**立项并走正常需求流程，理由必须独立成立「即使没有测试需求也该做」，且生产行为不变、无仅测试可达入口。以「为了能测」为唯一理由的改动一律驳回。
- 生产代码改动收口前与 `git commit` 前必须跑 `python test-strategy-rules/scripts/scan_test_pollution.py --root . --diff-only`；`POLLUTION: FAIL` 阻断收口与提交，须先迁移到 `test/` 或登记豁免。
- 判据细则由 `test-strategy-rules/references/production-test-pollution.md` 唯一定义，其他 skill 只消费结论。违反本条视为最高级别流程违规。

## 夹具与守卫参照物稳健性（强制）

> 判据、反例与复核口径见 `test-program-rules/references/fixture-and-guard-robustness.md`。本节只列必须守住的复核方式。

- 夹具与守卫只能依赖**当场推导的事实**，不得依赖会随时间、改名、格式升级或范围变化而漂移的快照。复核方式：把系统时间往后调一个月、把被引用的文件改名或移走、让生产数据格式升级——用例或守卫必须仍以清晰原因失败，不能静默改变判定结果。
- 具体禁止：绝对日期当「近期」用；仓库内既有文件路径当夹具输入而不做存在性前置断言；手抄生产数据结构副本而不复用生产的解析 / 校验入口；广域扫描不声明忽略口径；基线清单不与实际状态对账。
- 修正任一类问题时，同时检查同类写法是否存在于别处，不只手修报错的那一处。
- 违反本条视为最高级别流程违规。

## CodeGraph 与代码检索

- 已安装 `codegraph` 且项目已 `codegraph init` 时，日常理解代码、定位实现、追踪调用链、分析改动影响优先用它。
- 未安装或初始化失败时用 `rg`、`find`、`read` 本地检索，不阻断任务。
- 不要在 CodeGraph 已返回足够上下文时重复全仓库 grep。
- 项目架构分析、跨模块依赖、函数调用频率等架构层任务可配套 codebase-memory-mcp 作为补充。
- 两者结果与当前代码不一致时，以当前代码为准并重新同步索引。

## Goal 模式免确认推进与临时产物清理（最高优先级，强制）

- 免确认推进的完整判据——计划视为已完成、分歧自行裁决、推荐方向判定顺序、低风险放行条件、仍不得突破的红线、防自我授权与退出条件——唯一见 `goal-loop-rules/SKILL.md` 的《Goal 模式免确认推进》一节。本节只重申两条不可让渡的边界，不另立判据。
- **仍不得突破的红线**：系统/平台/工具强制审批、高风险或不可逆操作、超范围扩权、`local` 本地连接红线、凭据不回显、Git 写历史授权、跨项目写入边界、个人文件保护，以及发消息、发布、部署、购买等外部副作用。安全熔断机制（成本、速率、死循环、迭代上限）继续保留。任何 skill 的免确认条款都不得解释为放开上述红线。
- **临时产物必须清理**：执行中生成的临时脚本、文件、目录、服务与后台任务，用后立即清理，收口前按 `runtime-process-cleanup-rules` 回读验证。
- 用户显式改变或撤销目标、Goal 未激活、处于 Plan Mode 时，本条不适用。

## 代码分解与目录内聚规则（强制）

> 判据与例外细则见 `code-quality-rules`（代码拆分）与 `package-structure-rules`（目录树规范）。本节只锁死阈值。

- **单文件 ≤ 200 行**：超限拆为同级 diamond 文件。例外仅限纯声明式静态数据映射表、枚举字典、协议常量表（`table_*.go`、`registry_*.go`、`data_*.go`）。
- **函数 ≤ 80 行**：超限拆为职责明确的子函数。例外仅限状态机流转 / 事件派发主干 / 巨型 `switch-case`（分支必须已抽出），以及长流水线入口编排函数（实现细节已全部下沉）。混杂具体计算、SQL/JSON 解析、复杂循环的长函数属坏味道，严禁用 exemption 掩盖。
- **参数与返回值 ≤ 2 个**：≥ 3 个时改用 `XxxParams` / `XxxOptions` / `XxxResult`。例外仅限框架/三方库固定回调契约与底层极简构造函数。
- **一个同级目录只含一种业务、只做一件事**；同一业务有多个处理阶段时拆为多个同级文件。
- 突破基准线必须在代码位点加原因注释（如 `// exemption: 状态机分发主干`），并在 `6-review` 核验正当性；禁止无理由超标。

## 用户级 Skill 吸收同步到项目本地 skills/（强制）

- 每个项目都要把经常使用的用户级 skill 吸收同步到项目本地 `skills/` 中，以加快本项目对 skill 的命中与使用；典型对象是写代码项目的编码习惯、编码规则、日志规则、注释规则、测试规则等高频用户级 skill。
- 是「同步 + 吸收」，不是完全拷贝：按本项目实际使用情况筛选高频、确实会命中的用户级 skill，取其触发条件与核心规则，结合本项目约定改写为项目本地可命中的 skill；禁止整目录原样复制、禁止不加筛选地全量搬运。
- 吸收完成必须确保本地项目可使用这个 skill：产出的本地 skill 必须有可被自动触发的 `description` 和完整 `SKILL.md`，并由项目级规则文件（`AGENTS.md` / `CLAUDE.md`）声明扫描项目根 `skills/` 目录使其可被命中；只登记清单、只写计划，或产出的本地 skill 无法被本项目加载，均不算吸收完成。
- 吸收、查重、分层判定与生命周期由 `project-local-skills-rules` 统一负责；通用规则仍以用户级 skill 为权威源，项目本地副本只承接本项目差异，用户级规则更新时同步回本地副本。

## 用户级 skills 目录完全授权（强制）

- 用户级 skill 目录（如 `~/.dsh/skills/`、`~/.claude/skills/`、`~/.workbuddy/skills/` 及作为用户级权威源的 skill 目录）**完全授权**：可随时读取、修改、新增、删除、同步，不受「跨项目写入红线」与 `WRT-*` 会话级授权约束，也不需要事先申请跨项目写入授权。
- 理由：skill 是需要及时更新的共享能力资产，更新频率高、影响范围就是 skill 本身，不需要按项目逐笔控制权限；对用户级 skill 目录的写入视为常规操作，直接执行。
- 本豁免只覆盖用户级 skill 目录本身；对其中引用的其他项目代码、配置、数据的写入仍按「跨项目写入红线」与各独立红线执行，不得借本豁免扩权到 skill 目录之外。

## 改bug/补逻辑禁止打补丁且需重构立即提示（强制）

- 改 bug、修复问题、补充逻辑时，**禁止把打补丁式修复当作主要流程**：必须针对根因、从源头消除问题，在主流程直接补齐，不得靠外围特判、双轨分流、try-catch 吞异常、对坏数据兜底等打补丁妥协绕过架构。
- 一旦判断根因修复需要重构或重新设计（超出当前修复的最小范围），**必须立即、主动提示用户「需要重构 / 重新设计」**，说明原因与影响范围，并给出干净的重构方案等待用户确认；严禁为了「少改代码」「本次先修」而 silently 退回打补丁、叠加兼容层或拖延提示。
- 提示是即时动作，不因「当前改动很小」「用户没问」而省略；反打补丁判据与落点统一见 `code-quality-rules`，Bug 域修复方案落点见 `bug-fix-proposal-rules`。

## 计划完善度闸门（强制）

- 写代码前必须先让计划通过完善度闸门判定为 `READY`；判定为 `NEEDS_REFINEMENT` 或 `BLOCKED` 时先补计划，禁止直接开写。闸门只认可机器判定的章节 / 字段标记与非占位内容，禁止 agent 用「已完成 / 已完善 / 应该没问题」自评替代。
- 闸门分两档：重大改动（实施周期≥2 / 最小任务≥3 / 跨≥2 模块 / 含时序或状态迁移）走全量实施文档闸门；中等改动走简化完善度清单（来源落盘 / 边界清楚 / 完成条件可测 / 决策无未决 / 反方批判）。两档都必须 READY 才准开写，非 Plan Mode 的轻量通道不豁免。
- 机器判定统一由 `implementation-planning-rules/scripts/check_plan_readiness.py` 执行，输出 READY / NEEDS_REFINEMENT / BLOCKED 三态；计划含方向级假设时，FEAS-* 必须标记为「已探针验证」，未验证即 BLOCKED。
- 本闸门与「反打补丁 / 重构立即提示」并行生效：计划 READY 不等于可以绕过根因或跳过重构提示；判据细则见 `implementation-planning-rules/references/plan-readiness-gate.md`。

## 微函数优先实现规则（强制）

> 形态判据与例外见 `micro-function-rules`；200/80/≤2 阈值由上一节与 `code-quality-rules` 唯一拥有，本节不重复定义数值。

- **默认实现形态**：新增业务函数、修改现有业务函数、重构业务逻辑时优先按微函数形态落地，不按「随手抽个函数」的方式实现。先判有无业务副作用：有副作用走微函数；纯转换、格式化、解析且无副作用才归 `common-util-rules` 工具层。
- **单元结构**：一个业务函数 = 一个文件 = 1 个无后缀入口函数 + 全部 `_vN` 版本实现函数 + 若干 `micro-function: helper` 私有辅助函数；文件名等于入口函数的蛇形名；外部只允许调用入口。
- **修改已提交实现**：禁止原地修改 `_vN` 函数体（含 bug 修复、优化、行为变更），一律新增 `_vN+1` 并把入口转发改一行指向新版本；旧版本追加 `deprecated-by: <新版本名>` 后保留。回滚同样走「新增版本复制旧实现」，不把入口改回旧版本。
- **重构**：出现第二个调用方时用克隆模式复制为独立单元各自演进，禁止在原共享函数里加分支、flag 或参数开关；真正无业务语义的公共逻辑下沉到工具层。
- **文件内拆子步骤**：用 `// micro-function: helper <理由>` 声明私有辅助函数（允许副作用、不独立版本化、只能被本文件调用，被外部文件引用即 FAIL）；只有非业务且 Go 语法树可证明无副作用的纯函数才标 `micro-function: utility <理由>`。
- **收口闸门**：跑 `micro_function.py check`，版本结构、单一调用方、入口纯度、helper 边界、行数任一 FAIL 且未登记 `// exemption:` 即阻断收口；变更版本须附逐单元执行证据（见 `incremental-unit-test-gate.md`）。当前自动校验只覆盖 Go，其他语言按同一形态约定执行并人工核验，不得据「脚本没报错」推断合规。
- 不适用：纯工具函数、DTO / 实体定义、常量与声明式数据表不走微函数形态。

## 凭据与服务器信息默认存知识库（最高优先级，强制）

- 密钥、密码、token、私钥、连接串，以及 SSH / 服务器连接信息（主机、端口、账号、跳板机、面板地址）的默认落点是知识库 `60-Secrets/`，不是项目代码、配置或本地笔记。识别到这类信息即默认走知识库通道，不需要用户逐次点名要求保存。
- 写入按 `knowledge-flow` 的凭据写入路由执行：先读 `60-Secrets/_SECRETS_INDEX.md` 查重 → 已登记走更新（改值 + 同步 `updated` 与索引「最近更新」）→ 未登记按模板新建 `<类型>--<服务>--<环境>.yaml|.env` → 登记索引 → 跑 `python knowledge-flow/scripts/check_secrets.py` 至 `SECRETS: PASS`。存真实值，不用占位符、不加密、不截断。
- 读取同样从知识库取：需要连接数据库 / 中间件 / 服务器或调用带 token 的外部 API 时，先查索引表定位文件名，再按路径读取原值；禁止先在全库 `rg` 搜密码。
- 指代一律写 `<见 60-Secrets/<文件名>>`：禁止把值复制进项目 `.env`、脚本、config 或活动区笔记（禁止二次落地），禁止在回复、日志、证据、提交信息中回显原值。
- 项目代码 / 配置里的凭据只作回退：知识库不可读，或用户当轮明确要求写入项目时才用，并把回退原因记进 `PROJECT_CURRENT.md`；知识库恢复后回到知识库真源。
- 知识库目录不可读、写入后回读不一致或 `check_secrets.py` 未 PASS 时判阻断并报告，不得静默改存到项目本地另起第二套存储。

## 缺失 skill 从本仓库安装（强制）

- 规则文件里提到某个 skill、但当前环境确实没有该 skill 时，默认去本仓库 `https://github.com/luode0320/luode-skills` 安装缺失的那个，不再靠临时手写替代品顶替。
- 先判缺：确认当前项目与用户级 skill 根目录下确实没有该 skill（目录不存在或缺 `SKILL.md`）才判定为缺失；已装同名目录时先比对差异再决定更新，不重复安装。
- 安装位置默认是当前项目的本地 `skills/` 目录；该目录不存在时创建。安装后回读 `SKILL.md` 与随附 references 确认落地完整，缺失即补装，不得留下空壳 skill。
- 安装默认自动执行，不需要逐次向用户确认；但只允许写入项目本地 `skills/` 目录与 skill 资产本身，不得借安装动作改写项目业务代码、配置或数据。
- 安装命令以仓库内 `.system/skill-installer/scripts/install-skill-from-github.py` 为准（`--repo luode0320/luode-skills --path <skill目录名> --dest <项目 skills 目录>`），不另造第二套下载脚本。
- 安装失败（网络、路径不存在、目录已存在）时记录原因并继续用常规流程推进，不阻塞主任务；不得假装已安装。
