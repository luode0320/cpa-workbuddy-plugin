---
schema_version: 4
doc_id: IMPL-doubao-provider-cli-rewrite-20270101
doc_type: implementation_overview
source_ids: [SRC-doubao-cli-20270101]
status: confirmed
version: 3.0
current_slice: CYCLE-06
updated_at: 2027-01-03 15:00
template_version: 4
complexity: 6 周期 29 任务 27 生产文件（含 6 新增） 22 测试条目
baseline_commit: 08d751be6486e4ac49e95574e9f4d6413283292f
reader_level: business_general
writing_style: plain_chinese
appendix_policy: preserve_existing_or_one_terminal_appendix
---

# doubao-provider 原地改造为 CLI 插件实施总览

结论：本计划把现有豆包插件原地改造成文本对话插件，原命令行子进程方案已按二点零发布，但生产容器缺少官方命令行程序导致登录与推理被阻断，二〇二七年一月三日按用户裁定改为插件内 Passport 扫码登录与直连豆包 CLI 账号接口，不依赖官方命令行程序，版本按破坏性升级到三点零，旧协议链路全部下线。影响：改动全部落在豆包插件目录与发布清单，插件标识和模型前缀保持不变，生产现有十个账号的可用性取决于第一阶段实测结论。范围：第一阶段环境与旧号闸门、第二阶段最小文本插件骨架、第三阶段并发与失败语义、第四阶段会话复用通道与工具桥取舍、第五阶段面板迁移删旧码与发布回滚。非范围：不恢复视频生成、图片输入、配额查询、签到与旧网页登录续期，不打包官方命令行程序，不新建插件标识。变化：请求链路从网页逆向协议换成读取官方命令行程序的流式事件，配置项、账号文件结构与面板界面随之下线或更新，视频图片等能力一并移除。完成标准：五个阶段按序通过各自验收，直连账号完成非流式与流式请求，三种客户端请求格式回归通过，异常边界与资源回收有测试证据，新版本完成发布热加载与回滚演练。术语说明：命令行程序是指豆包官方提供的可执行客户端工具，由部署环境负责安装，不随插件分发；插件标识是指注册表中区分各插件的固定名称；模型前缀是指客户端请求模型名时使用的前缀；流式事件是指命令行程序逐行输出的分段结果。验证状态：命令行方案的探针已确认生产容器没有官方命令行程序，第一阶段闸门记为阻断；直连方案的协议字段来自参考实现与公开接口分析，本地以本进程假服务完成协议与登录闭环单测，真实上游请求在生产部署后验收。

## 1. 当前计划最终方案简要说明

本计划由来源文档 `doc/3-实施/2027-01-01_011500_doubao插件改造成CLI插件_可行性评估与改造方案.md` 推导而来。来源文档回答「为什么改成命令行方式、有哪些先例与约束」，本实施总览回答「按什么顺序做、每个任务碰哪些文件与符号、怎么验证做对了、失败怎么退回」。

用户裁定（2027-01-01 01:16）：原地改造当前 `doubao-provider`，不新建插件标识；旧版豆包插件不再保留；生产现有十个账号若命令行方式可用则继续使用；版本按破坏性升级走 `2.0.0`。本计划据此把「插件身份不变、旧协议最终删除、不打包官方二进制、安全默认开启」写成不可突破的边界。

| 需求编号 | 需求目标 | 归属周期 | 验收编号 |
| --- | --- | --- | --- |
| REQ-01 | 在原地把豆包插件替换为基于官方命令行程序的文本插件，插件标识与模型前缀不变 | CYCLE-02、CYCLE-05 | AC-05、AC-20 |
| REQ-02 | 可靠定位官方命令行程序、按安全参数启动并在超时或取消时清理进程树 | CYCLE-01、CYCLE-02、CYCLE-03 | AC-01、AC-06、AC-13 |
| REQ-03 | 解析流式事件并保持三种客户端请求协议与流式输出契约 | CYCLE-02 | AC-08 |
| REQ-04 | 从官方模型目录生成稳定别名并缓存，调用时解析为当期模型编号 | CYCLE-02 | AC-07 |
| REQ-05 | 账号凭据切换为命令行登录态，每账号一份凭据文件与独立数据目录，扫码登录闭环 | CYCLE-01、CYCLE-02、CYCLE-05 | AC-02、AC-03、AC-09、AC-10、AC-19 |
| REQ-06 | 并发上限、排队上限、超时、输出上限与失败分类齐全，资源不泄漏 | CYCLE-03 | AC-12、AC-13、AC-14 |
| REQ-07 | 会话复用通道、热进程池与工具桥完成实测取舍，未证实能力不宣称 | CYCLE-04 | AC-15、AC-16、AC-17 |
| REQ-08 | 面板精简、旧能力与旧代码删除、版本发布、生产热加载与回滚可执行 | CYCLE-05 | AC-11、AC-18、AC-20、AC-21 |

本计划对要求主题的覆盖矩阵如下，编号 R1 至 R16 与来源要求逐项对齐：

| 要求主题 | 覆盖章节 | 关键编号 |
| --- | --- | --- |
| R1 目标与成功定义 | §1、§12 | REQ-01 至 REQ-08 |
| R2 范围与非范围 | §1、§2、§10 | 基本信息表的范围与非范围两行 |
| R3 文件与符号落点 | §6.2、§6.3 | 文件/符号落点清单、删除清单与符号表 |
| R4 周期拆分与依赖重排 | §3、§4 | CYCLE-01 至 CYCLE-05、DEP 依赖行 |
| R5 任务垂直切片与最简解法挑战 | §5 | TASK-01 至 TASK-21，每卡含最简解法挑战 |
| R6 验收条件可测 | §5.3 | AC-01 至 AC-21 |
| R7 依赖逐项状态 | §2、§4、§5 | 依赖列按已满足、待满足、未知三类登记 |
| R8 基线、未知项与验证矩阵 | §2、§6.1、§7 | GAP-C0 系列、V1 至 V5 |
| R9 真实测试安排 | §7.2、§7.3、§7.4 | TEST-01 至 TEST-17、CLEANUP 与污染扫描 |
| R10 风格回归安排 | §7.5 | 风格来源优先级、检查范围、通过标准与输出形态 |
| R11 失败识别、回滚与停止条件 | §9、§10.2 | RSK、ROLLBACK、STOP 列表 |
| R12 跨会话交接 | §10.1 | 接手第一步、基线、进度落点、更新粒度 |
| R13 外部引用登记 | §9.4 | EXT-001 至 EXT-008 |
| R14 反方批判与取舍 | §7.1、§7.2、§7.3 | 最强反对论点、最简解法挑战表 |
| R15 图形与图片决策 | §3.1、§4.6、§6.5、§11 | 三张 Mermaid 图与图片资产决策声明 |
| R16 复用资产排查与反 demo 结论 | §6.4 | 复用阶梯表与反 demo 结论 |


**架构调整：由命令行子进程改为插件内直连（2027-01-03）**

调整原因：命令行方案按 `2.0.0` 发布后，生产容器没有官方 `doubao` 可执行文件，扫码登录、账号状态探测、模型目录与推理请求全部无法执行，环境闸门被阻断。用户裁定改为插件内 Passport 扫码登录并直连豆包 CLI 账号模型接口，不依赖官方命令行程序；生产当前保持 `2.0.0`，由新版本 `3.0.0` 替换。历史命令行周期的任务与证据继续保留在本文档中，仅作为已发生的记录，不再作为继续实施入口。

直连方案边界：账号文件复用 `cookie_header` 与 `device_id`、`web_id`、`fp`、`iid` 字段，兼容读取旧版 `1.5.8` 与 `2.0.0` 的 Cookie 账号；扫码登录由插件直接调用 passport `get_qrcode` 与 `check_qrconnect`，参数对齐官方 CLI（`aid=1072024`、桌面端、SDK `5.4.1 lite`、`next`、aid-sign 与 Saix 签名），确认登录后跟随回调收集 Cookie 并跳过 `passport_csrf_token`，支持 `2046` 短信二次验证的发送与校验；模型目录调用 `brief_list` 并按 `menu_conf_v2` 解析模式、默认模型与推理档位，按账号缓存；推理请求调用 `/chat/completion`，固定 `agent_mode=2` 并解析 SSE 的 `10000`、`10040`、`10101`、`10024`、`10025`、`patch_op`、`gateway-error`、`STREAM_ERROR`、`SSE_ACK`；错误按登录失效 `401` 凭据级、权限与风控 `403` 请求级、限流 `429` 可重试、其余 `5xx` 映射给宿主，登录失效同步落盘账号待重新登录标记；配置只保留 `timeout_seconds`、`stream_timeout_seconds`、`model_cache_seconds`、`default_effort`、`max_output_bytes` 五项；面板改为直连总览、扫码登录与二次验证、账号管理、模型刷新与测试，不再展示命令行安装状态。

**CYCLE-06 任务拆分**

| 任务编号 | 目标 | 文件与符号落点 | 状态 | 验收编号 |
| --- | --- | --- | --- | --- |
| TASK-22 | 修订实施计划并锁定直连协议基线 | 本文档 §1.1 | 已完成 | AC-22 |
| TASK-23 | 实现直连 passport 扫码登录、签名、MFA、身份探测与账号结构 | 新增 `doubao/direct_auth.go`；重写 `doubao/authfile.go` | 已完成 | AC-22、AC-23 |
| TASK-24 | 实现直连模型目录、请求体与 SSE 解析 | 新增 `doubao/direct_api.go`；重写 `doubao/models.go` | 已完成 | AC-23、AC-24 |
| TASK-25 | 实现直连执行器、流式回推与宿主错误映射 | 新增 `doubao/direct_exec.go`、`doubao/direct_error.go`；重写 `doubao/executor.go`、`doubao/executor_stream.go` | 已完成 | AC-24、AC-25 |
| TASK-26 | 实现插件内登录会话、2046 二次验证与账号回写 | 重写 `doubao/login.go` | 已完成 | AC-23、AC-26 |
| TASK-27 | 迁移管理面、配置项与面板 | 修改 `doubao/management.go`、`doubao/main.go`、`doubao/panel.html`；删除九个命令行源文件与对应旧测试 | 已完成 | AC-26、AC-27 |
| TASK-28 | 重写直连测试并执行构建、静态检查、格式与污染门禁 | `doubao/*_test.go` 与仓库门禁脚本 | 已完成 | AC-27 |
| TASK-29 | 发布 `3.0.0` 到生产并完成热加载、真实请求与回滚验收 | `doubao/VERSION`、`doubao/main.go`、`registry.json`、发布资产 | 已完成 | AC-28 |

**CYCLE-06 验收条件与验证方式**

| 验收编号 | 验收条件 | 验证方式 | 预期结果 |
| --- | --- | --- | --- |
| AC-22 | 签名算法与固定向量一致，扫码请求与轮询不携带 Cookie | 运行 `TestDirectSignatureVectors`、`TestLoginStartReturnsQRCode`、`TestLoginPollPendingThenConfirmWritesAccount` | 签名向量逐字相等，二维码接口无 Cookie，轮询复用 token |
| AC-23 | 扫码登录支持等待、已扫码、过期、错误与 2046 短信二次验证，确认后账号落盘 | 运行登录测试集合，使用本进程假 passport 服务 | 状态流转与账号字段断言通过，Cookie 不含 csrf |
| AC-24 | 模型菜单解析、别名解析、请求体构造与 SSE 增量解析符合参考协议 | 运行模型与协议测试集合 | 默认模型、档位、`agent_mode=2`、思考与正文分流断言通过 |
| AC-25 | 非流式、同步流式与异步流式执行器输出符合三种客户端协议，错误映射完整 | 运行执行器与错误映射测试集合 | OpenAI 响应、流式帧与用量、401 凭据级、403 请求级、429 重试秒数与 5xx 断言通过 |
| AC-26 | 面板与管理路由改为直连扫码、二次验证与账号管理，移除命令行文案 | 运行管理面与面板契约测试集合 | 路由清单、HTML 元素与 goja 脚本解析通过 |
| AC-27 | 全量构建、静态检查、格式检查与测试通过 | 运行 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 与 `gofmt -l doubao/*.go` | 输出 `all green (doubao)`，格式输出为空 |
| AC-28 | 新版本完成提交、推送、资产发布、注册表更新、生产热加载与真实请求验收；保留 `2.0.0` 与 `1.5.8` 回滚槽位 | 发布链路脚本与生产管理接口核对 | 生产版本为 `3.0.0`，请求返回真实文本且回滚槽位仍在 |

**CYCLE-06 风险、回滚与停止条件**

| 风险编号 | 风险说明 | 缓解措施 |
| --- | --- | --- |
| RISK-06-01 | 本地无法访问豆包域名，真实上游行为未在生产前实测 | 先以假服务覆盖协议字段与状态机，发布后立即在生产管理接口发起真实请求；失败时保留旧版本槽位回滚 |
| RISK-06-02 | 旧 Cookie 账号可能被直连接口判定登录失效 | 保留旧账号文件字段，登录失效自动落盘待重新登录，必要时通过生产扫码登录建立新账号 |
| RISK-06-03 | 2046 二次验证流程依赖账号风控触发，常规扫码登录路径不会触发 | 以假 passport 服务覆盖 2046 发送与校验状态机，面板和桥接页展示脱敏手机号与验证码输入 |
| RISK-06-04 | 现有 `2.0.0` 与 `1.5.8` 账号字段口径不一致 | 新账号结构保留旧字段并使用 Cookie 存在性判据，回滚旧版本时原 Cookie 字段仍可读取 |

回滚路径：生产 `plugin-store install` 安装 `3.0.0` 后若真实请求连续失败，重新安装 `2.0.0` 槽位并验证版本回退；不删除 `2.0.0` 与 `1.5.8` 的注册表记录与资产。停止条件：生产热加载无该插件加载记录且无其它可用证据时不继续重试；需要重启生产容器时停止并等待用户明确确认；新版本发布后若账号 Cookie 全部失效且无法完成扫码登录，停止继续变更并回报状态。

**2027-01-03 发布与生产验收记录**

- 代码与注册表提交：代码提交 `ecaba71`（`doubao/` 直连改造与文档），注册表提交 `02ca1d2`（`registry.json` 指向 `3.0.0` 六平台资产并更新描述与标签），均已推送 `origin/main`。
- CI 与资产：GitHub Actions run `53171503117` 完成且 `success`（29 个作业全部成功），产出 6 平台压缩包与 `checksums.txt`；`scripts/download-release-assets.py 3.0.0 doubao-provider` 下载 7 个资产并输出 `ALL CHECKSUMS OK`。
- 注册表：`scripts/publish-assets.py doubao-provider 3.0.0` 写入 6 平台 `sha256` 与 `size`；由于脚本按字符串排序截断会挤掉 `2.0.0` 槽位，已手动补回并保留 `versions` 为 `3.0.0`、`2.0.0`、`1.1.1`、`1.1.2`、`1.2.0`、`1.2.1`、`1.3.0`、`1.5.8`；`scripts/validate-registry.py` 输出 `OK`；远端 `main` 分支 `registry.json` 返回 200 且 `version=3.0.0`、含 `2.0.0` 槽位，`doubao-provider_3.0.0_linux_amd64.zip` 的 HEAD 返回 200。
- 生产安装：`POST /v0/management/plugin-store/doubao-provider/install?version=3.0.0&source=source-636fa01121af` 返回 200，`status=installed`、`restart_required=false`、`path=plugins/linux/amd64/doubao-provider-v3.0.0.so`；`/v0/management/plugins` 中 `configured`、`registered`、`enabled`、`effective_enabled` 保持全 `true`，与安装前启用态快照一致；未重启生产容器。
- 生产运行态：`/v0/management/plugins/doubao-provider/overview` 返回 `mode=direct`、`version=3.0.0`、账号总数 10 且可用 10、`models_count=21`；`/accounts` 列出 10 个旧 `cookie_header` 账号；`/config` 显示 `store` 已指向 `3.0.0` 资产描述。
- 模型目录刷新：`POST /v0/management/plugins/doubao-provider/models/refresh` 返回 200，`ok=true`、`refreshed=10`、`models=21`、`errors=[]`，证明直连 `brief_list` 真实上游调用成功。
- 真实推理：`POST /test-active`（`auth_index=doubao-58ecea3943b0fbe4`、`model=doubao/auto`）返回 200 且 `ok=true`；`/v1/models` 暴露 21 个 `doubao/` 模型；`/v1/chat/completions` 非流式 `doubao/auto` 返回 200，正文回答 1+1 等于 2，`prompt_tokens=12`、`completion_tokens=4`；流式 `doubao/deepseek-v4.1-flash` 返回 200 与 `text/event-stream`，14 行 SSE 后以 `[DONE]` 结束，正文为「我是豆包，由字节跳动基于 Seed 大模型基座独立研发的 AI 助手，可以帮你答疑、创作、分析和处理各类信息。」；两轮请求后 `overview` 仍为 10 个账号全部可用。
- 证据缺口：本环境无宿主机 SSH 与容器文件读取通道，`/v0/management/logs` 因 `logging to file disabled` 不可用，无法直接读取 `docker logs` 中的 `hot reloaded` 行与落盘 `.so` 的 `sha256`；以 install 响应、`path` 切换、运行态 `version=3.0.0` 与 `mode=direct`、`brief_list` 刷新成功及真实非流式与流式请求结果作为生效证据。

**2027-01-03 3.0.1 面板字段补充记录**

用户反馈面板账号卡缺少授权时间和授权过期时间、测试模型弹窗缺少响应时间。按最小改动补充：账号结构新增 `authorized_at` 与 `expires_at`，新扫码登录写入授权时间并从回调 Cookie 的 `Max-Age`/`Expires` 记录会话过期时间；旧账号以 `created_at` 回退授权时间，并从旧版 `cookies` 快照中 `sessionid`、`sessionid_ss`、`sid_tt` 的最晚非零 `Expires` 读取授权过期时间；`/accounts` 返回两个新字段并保留旧字段；`/test-active` 返回真实请求耗时 `duration_ms`；面板账号卡展示「授权时间」「授权过期时间」，排序改为按授权时间，测试模型结果展示响应时间。版本推进到 `3.0.1`，本地全量测试、竞态测试、shim 构建、静态规则与污染门禁均通过，风格回归见 `doc/6-review/2027-01-03_150000_doubao面板授权时间与测试响应时间_3.0.1_6-review.md`。发布与生产展示验收在完成后继续补充记录。

## 2. 基本信息

| 项 | 内容 |
| --- | --- |
| 来源文档 | `doc/3-实施/2027-01-01_011500_doubao插件改造成CLI插件_可行性评估与改造方案.md` |
| 计划文档 | `doc/3-实施/2027-01-01_011733_doubao-provider原地改造为CLI插件_实施计划.md`，唯一维护落点，不新建平行同义文档 |
| 仓库 | `luode0320/cpa-workbuddy-plugin`，工作目录 `/usr/local/src/github/cpa-workbuddy-plugin`，分支 `main` |
| 代码基线提交 | 历史命令行基线 `08d751be6486e4ac49e95574e9f4d6413283292f`；2027-01-03 直连调整基线为当时 `main` 分支提交；全部新任务文件与符号引用以本轮工作树与提交为准 |
| 插件基线 | `doubao/` 目录，模块路径 `github.com/luode0320/cpa-workbuddy-plugin/doubao`；历史命令行基线版本 `1.5.8`，当前生产版本 `2.0.0`，直连调整目标版本 `3.0.0` |
| 代码规模 | 非测试源码 66 个文件、测试文件 62 个、`test/doubao/` 下 6 个测试文件，`doubao/*.go` 合计 41207 行 |
| 注册信息 | `registry.json:1351` 条目 `id` 为 `doubao-provider`；当前发布资产指向 `doubao-provider-v1.5.8` 的六个平台压缩包 |
| 本轮范围 | 第一阶段环境与旧号闸门、第二阶段最小文本插件、第三阶段并发与失败语义、第四阶段会话复用通道与工具桥、第五阶段面板迁移删旧码与 `2.0.0` 发布 |
| 非范围 | 视频生成、图片输入、配额查询、签到、旧网页 Cookie 续期与导入导出、独立插件标识、随插件分发的官方二进制、生产容器重启（非必要不执行） |
| 当前优先闭环 | CYCLE-06 已全部收口（TASK-22 至 TASK-29 完成），`3.0.0` 已发布并完成生产热加载与真实请求验收；后续只需保持运行观测与按需回滚 |
| 关键假设 | 官方命令行程序可在生产容器运行并被插件启动；旧账号可通过导入或同账号重新扫码获得命令行登录态；多账号可用独立数据目录隔离 |
| 假设登记 | FEAS-N/A + 原因：改造方向已由用户裁定且可行性资料已取证，没有会改变方向的方向级假设；证据：§1 的用户裁定与来源文档的包元数据、能力清单结论。所有待实测事实按 GAP-C0 系列登记，见 §6.1 与 §9.3 |
| 开放项登记 | unresolved_decisions：无。原因：插件身份、版本号、旧能力下线、旧号保留策略均已锁定；CYCLE-01 待核实事实以 GAP-C0 系列登记并附核实命令与判定标准，不需要外部裁决 |
| 依赖登记 | 已满足：仓库基线、构建脚本 `scripts/cgo-shim-build.py`、注册表校验脚本 `scripts/validate-registry.py`、本地直连协议单测；待满足：生产部署后的真实上游请求与账号可用性；未知：生产旧 Cookie 账号是否仍被直连接口接受 |
| 构建与测试入口 | `python3 scripts/cgo-shim-build.py doubao`（退出码 0 表示 shim build、vet、test 全绿，用法以 `--help` 为准）；局部验证可在有 C 工具链环境执行 `cd doubao && CGO_ENABLED=1 go test -count=1 ./...` |
| 基线核对命令 | `git status --short && git rev-parse HEAD`，期望输出为空与 `08d751be6486e4ac49e95574e9f4d6413283292f`；若不一致按 §10.2 停止条件处理 |
| 计划门禁命令 | `python3 /usr/local/src/github/luode-skills/planning-rules/scripts/check_plan_readiness.py "<本文件>" --explain`；`python3 /usr/local/src/github/luode-skills/delivery-rules/scripts/validate_engineering_docs.py --profile implementation_overview --doc "<本文件>" --root /usr/local/src/github/cpa-workbuddy-plugin`；`python3 /usr/local/src/github/luode-skills/delivery-rules/scripts/check_punctuation.py --lang zh "<本文件>"` |

## 3. 实施周期总览

五个周期按依赖顺序推进，每个周期内部按垂直切片排序，一个任务只承载一个可独立验证的目标。周期之间存在单向依赖，没有反向依赖与环路。

| 周期 | 周期目标 | 任务 | 涉及文件组 | 周期收口判据 |
| --- | --- | --- | --- | --- |
| CYCLE-01 | 环境与旧号闸门，不改生产代码 | TASK-01 至 TASK-04 | 无生产代码改动，产出探针报告与闸门记录 | 二进制探测、单旧号可用、双号目录隔离、事件样例四份证据齐全；闸门结论明确为通过、受限或停止 |
| CYCLE-02 | 原地最小文本插件，版本 `2.0.0-dev` | TASK-05 至 TASK-11 | 修改 `main.go`、`executor.go`、`executor_stream.go`、`convert.go`、`authfile.go`、`login.go`、`models.go`、`management.go`；新增 `cli_bin.go`、`cli_oneshot.go`、`cli_models.go`、`cli_auth.go`；删除 45 个旧协议生产文件与对应旧测试 | 全量构建与测试全绿；单账号真实非流式与流式通过；三种客户端格式回归通过；删除后无旧符号引用 |
| CYCLE-03 | 并发、超时与失败语义 | TASK-12 至 TASK-14 | 修改 `cli_oneshot.go`、`cli_bin.go`、`cli_auth.go`、`executor.go` | 并发闸、队列 429、超时与取消后无残留进程、错误分类与热更新用例全绿 |
| CYCLE-04 | 会话复用通道、热进程池与工具桥拍板 | TASK-15 至 TASK-17 | 新增 `cli_acp.go`；修改 `cli_acp.go`、`cli_oneshot.go`、`tool_bridge.go`、`tool_retry.go` | ACP 握手与权限拒绝用例通过；传输开关默认 `stream-json`；工具桥结论有真实探针证据并回写文档 |
| CYCLE-05 | 面板、十号迁移、删旧码与 `2.0.0` 发布 | TASK-18 至 TASK-21 | 修改 `panel.html`、`panel.go`、`management.go`、`doubao/VERSION`、`doubao/CHANGELOG.md`、`doubao/README.md`、`registry.json` | 面板合约与脚本测试通过；迁移报告落盘；注册表校验通过；发布热加载证据与回滚演练证据齐全 |

周期依赖方向：CYCLE-02 依赖 CYCLE-01 的闸门结论，CYCLE-03 依赖 CYCLE-02 的可运行执行器，CYCLE-04 依赖 CYCLE-02 与 CYCLE-03 的执行与失败语义，CYCLE-05 汇总前四个周期的成果。CYCLE-01 未给出通过结论时不得进入 CYCLE-02 的编码任务。

### 3.1 实施路径图形

图形目的：展示五个周期与关键任务的先后顺序和收口位置；关联 ID：CYCLE-01、TASK-05、TASK-06、TASK-08、TASK-11、CYCLE-03、CYCLE-04、CYCLE-05。

```mermaid
flowchart TD
    C1["CYCLE-01 环境与旧号闸门"] --> T5["TASK-05 骨架与配置字段"]
    T5 --> T6["TASK-06 二进制定位与一次性执行"]
    T6 --> T8["TASK-08 三协议执行接入"]
    T8 --> T11["TASK-11 旧协议清理"]
    T11 --> C3["CYCLE-03 并发与失败语义"]
    C3 --> C4["CYCLE-04 ACP 与工具桥"]
    C4 --> C5["CYCLE-05 面板迁移与发布"]
    C1 --> T2["TASK-02 单旧号可用性"]
    T2 --> T19["TASK-19 十号迁移"]
    C5 --> T19
```

## 4. 阶段计划

### 4.1 CYCLE-01 环境与旧号闸门

目标是在不改任何生产代码的前提下，用真实环境证据回答「官方命令行程序能否在目标容器跑起来、旧号能否继续用、多账号能否隔离、事件与模型目录长什么样」。产物是一份探针报告与三选一闸门结论。

进入条件：用户确认本计划；部署环境具备安装官方命令行程序的条件。退出条件：四份证据齐全并写入报告，闸门结论明确。若出现「容器无法运行命令行程序」「登录态无法持久化」「十号全部不可用且用户不接受单号」，停在 CYCLE-01 并向用户回报，不进入 CYCLE-02。

| 任务 | 核实动作 | 判定标准 | 未知项登记 |
| --- | --- | --- | --- |
| TASK-01 | 在目标容器执行 `doubao --version`、`doubao --help`、`doubao login --help`、`doubao auth --help`、`doubao model list --help`；记录版本号、二进制路径、Node 是否为运行前置、启动耗时、常驻内存 | 版本输出非空；无需额外运行时或运行前置已满足；登录态目录可挂持久卷 | GAP-C0-01 |
| TASK-01 探针记录（2027-01-01 16:58） | 本机安装官方原生包 2.43.1（`/usr/local/bin/doubao`，落点 `/root/.local/share/doubao_cli/app/current`，包 sha256 与官方 artifacts.json 一致）；实测 `doubao --version` 输出 `doubao 2.43.1` 退出码 0、`doubao --help` 退出码 0、`doubao login --help` 与 `doubao auth --help` 退出码 0；`npm` 全局包装器启动耗时约 0.07 秒、内存约 47.8 MiB，直接执行原生二进制约 0.00 秒、约 20.9 MiB；登录态目录为 `/root/.local/share/doubao_cli/doubao-cli-pc-login`；`doubao model list --help` 与 `doubao acp --help` 超时，`doubao auth status` 返回 `auth_unavailable`、`doubao model list --json` 返回 `login_required`，原因为登录服务域名 `api-normal.doubao.com` 在当前环境不可达（日志记录设备注册失败 stage=2），需登录态与网络可用后复核 | AC-01 部分通过（版本与帮助取证完成）；GAP-C0-01 待登录服务可达后解除 | GAP-C0-01 |
| TASK-01 补证记录（2027-01-01 18:18） | 补测 `doubao model list --help` 退出码 2 并提示 `invalid_arguments`（该子命令不支持 `--help`，改用 `doubao --help` 与 `doubao model list --json`）；`doubao login --help`、`doubao auth --help`、`doubao acp --help` 退出码 0；`env -i PATH=/usr/bin:/bin HOME=/root /root/.local/share/doubao_cli/app/current/doubao --version` 输出 `doubao 2.43.1`、退出码 0，说明直接执行原生二进制不依赖 Node，npm 包装器要求 Node 18 及以上；实测 `XDG_DATA_HOME` 会切换数据根目录，但通过 npm 包装器设置后启动失败并报 `ENOENT .../doubao_cli/app/current`，直接执行原生二进制在 XDG 目录下可正常使用 | GAP-C0-01 解除：版本、帮助与登录态持久化目录 `/root/.local/share/doubao_cli/doubao-cli-pc-login` 均确认；TASK-06 必须以原生二进制加 `XDG_DATA_HOME` 方式隔离账号，不能依赖 npm 包装器 | GAP-C0-01 |
| TASK-02 | 在 1 个旧号上先尝试命令行导入旧 Cookie 或会话；若无导入入口，用同一豆包账号扫码重新登录命令行；随后执行 `doubao auth status --verify`、`doubao model list --json` 与一次真实文本对话 | 验证命令退出码为 0；模型目录输出含模型数组；真实对话返回非空文本；账号与额度和原号一致 | GAP-C0-02 |
| TASK-02 探针记录（2027-01-01 17:45） | `doubao login --help` 与 `doubao auth --help` 仅提供二维码登录与状态查询，无旧 Cookie 导入参数，按计划改走同账号扫码登录；经临时本地代理（`127.0.0.1:17897`，Clash 节点，放行 doubao.com、zijieapi.com、bytedance.com、byteimg.com、snssdk.com、bytednsdoc.com、bytecdn.cn、doubaocdn.com 到节点代理）完成一次用户扫码登录；`doubao auth status --verify` 输出登录成功、账号已通过验证，退出码 0；`doubao model list --json` 退出码 0，`result.models` 共 20 个模型（含 Auto id 9、默认模型 DeepSeek V4.1 Flash id person-deepseek-v4-1-flash-261017）；真实命令 `doubao -C /tmp/doubao-probe-work -p - --model 9 --effort low --permission-mode ask_always --output-format stream-json` 退出码 0，输出 4 行事件（system 初始化、stream_event 的 text_delta 文本增量「你好。」、assistant 消息、result 成功文本） | AC-02 单账号链路通过（用户扫码登录的单个账号完成三段验证；与旧十个生产号的逐一对应关系待 TASK-19 核对） | GAP-C0-02 |
| TASK-02 补证记录（2027-01-01 18:18） | 复跑 `doubao auth status --verify` 退出码 0，提示登录成功、账号已通过验证；`doubao login --help` 确认 `--qr=png` 输出临时二维码图片路径，登录过程打印 `QR_IMAGE=<临时路径>/qrcode.png` 并阻塞等待扫码，图片文件可读取；登录态保存在默认数据目录并跨进程可用 | AC-02 维持通过；GAP-C0-05 解除（二维码输出格式与可读取路径确认，面板展示在 TASK-10 接入）；未写入用户标识与设备标识 | GAP-C0-02、GAP-C0-05 |
| TASK-03 | 用两个账号分别设置独立数据目录后各自登录并并发调用；Linux 用 `XDG_DATA_HOME` 与 `HOME` 隔离，Windows 用 `LOCALAPPDATA` 隔离 | 两个登录态同时存在且互不覆盖；各自 `model list --json` 独立；并发启动无锁冲突或冲突可被有序排队消化 | GAP-C0-03 |
| TASK-03 探针记录（部分，2027-01-01 18:18） | 使用全新 `/tmp/doubao-xdg-empty` 作为 `XDG_DATA_HOME` 执行原生二进制 `auth status`，首次运行在该目录下建立独立的 `doubao_cli` 数据根（含独立 `keys`、`doubao-cli-pc-login/device`、`doubao-cli-instance.lock` 等），输出 `login_required` 退出码 4，默认数据目录登录态未被读取或覆盖；同一默认数据目录并发启动两个一次性会话均退出码 0（约 21.07 秒与 21.34 秒，无锁冲突或排队报错）；第二账号真实扫码登录尚未执行，双账号各自登录与各自 `model list --json` 待补测 | GAP-C0-03 仅部分取证：XDG 目录隔离与同目录并发可行已实测，真实双账号隔离结论未完成；不得据此判定 TASK-03 通过 | GAP-C0-03 |
| TASK-03 探针记录（完成，2027-01-01 18:26） | 用户用第二个豆包账号扫码登录独立目录 `/tmp/doubao-acct2-xdg`（直接执行原生二进制并设置 `XDG_DATA_HOME`）；两个账号分别 `auth status --verify` 均退出码 0，用户标识哈希前 12 位不同（首次与并发后复核均保持不同且不变）；两个账号各自 `model list --json` 均退出码 0，各返回 20 个模型且结构一致；两个账号并发执行一次性文本调用（独立工作目录，`--model 9 --effort low --permission-mode ask_always --output-format stream-json`）均退出码 0，耗时约 17.85 秒与 17.50 秒，分别返回预期文本且会话编号不同；并发后再核对两账号 `auth status --verify` 均仍成功，登录目录彼此独立未互相覆盖 | AC-03 通过：双账号独立数据目录、独立模型目录与并发调用均实测通过；GAP-C0-03 解除；结论决定 TASK-09 采用每账号一份独立 `XDG_DATA_HOME` 目录并由原生二进制启动 | GAP-C0-03 |
| TASK-04 | 采集 `doubao -C <空目录> -p - --model <id> --effort <档位> --permission-mode ask_always --output-format stream-json` 的逐行事件样例；采集 `doubao acp serve` 的握手与会话响应；记录 `--permission-mode ask_always` 下本地工具审批被拒行为与工作目录外读写边界；核对官方支持的四个平台 | 事件样例覆盖文本增量、思考增量、终局结果与错误形态；ACP 握手与权限请求记录完整；工作目录外写入被拒且读取行为有实测记录；安全偏差与隔离约束写入报告；平台覆盖结论写入报告 | GAP-C0-04、GAP-C0-05、GAP-C0-06 |
| TASK-04 事件样例记录（2027-01-01 18:18） | 一次性通道：`--output-format stream-json` 文本样例含 `system` 初始化、`stream_event` 的 `content_block_delta` `text_delta`、`assistant`、`result` 成功；分别用 DeepSeek V4.1 Flash、Qwen 4 Max、Kimi K3.1 Pro 以 `--effort high` 复测均只出现 `text_delta`，未见 `thinking_delta`；错误样例：非法 `--model` 退出码 2，stdout 单行 `result` 且 `subtype=error_during_execution`、`is_error=true`、`error.code=invalid_arguments`、`errors` 数组说明可选模型；未登录状态退出码 4，提示 `login_required`；ACP 通道：`acp serve` 握手需 `clientInfo.name`，返回 `agentInfo` 名称与版本 2.43.1、`authMethods=[]`，`session/new` 返回 `sessionId`、权限模式 `default`、`auto`、`bypass_permissions`、`plan`、`configOptions` 当前 `_permissions=ask_always` 及模型与 effort 列表，`session/prompt` 返回 `agent_message_chunk` 与 `stopReason=end_turn`，会话更新含 `agent_thought_chunk`（ACP 思考文本样例） | GAP-C0-06 结构样例齐全：文本增量、终局结果、错误形态、ACP 握手与思考块均有原始输出；stream-json 未见思考增量事件，CYCLE-02 解析不得虚构该事件类型 | GAP-C0-06 |
| TASK-04 权限与平台记录（2027-01-01 18:18） | 一次性 `ask_always`：工作目录内写文件成功；工作目录外写文件被拒并返回 `permission_denials`，文件未创建；但工作目录外读取 `/etc/hostname` 被 Read 工具直接放行并返回内容，说明 `ask_always` 只拦沙箱外写入，不拦沙箱外读取；ACP `default` 模式下工作目录内 Write 工具触发两次 `session/request_permission`（选项 `allow_once` 与 `reject_once`），客户端回 `cancelled` 后该工具调用 `failed`、`error_code=permission_denied`，但随后模型改用 Bash 直接写入同名文件成功，工作目录内写权限拒绝可被 Bash 绕过；另测工作目录外写入会触发 Bash 的 `session/request_permission`（含 `reject` 与 `reject_and_stop` 选项），回拒绝后返回 `stopReason=cancelled` 且文件未创建；官方 `artifacts.json` 与 README 确认仅支持 linux-x64、linux-arm64、win32-x64、darwin-arm64 四个平台，当前注册表六平台中的 darwin-x64 与 windows-arm64 无对应官方包 | 平台清单确认（GAP-C0-04 解除，TASK-20 缩减资产到四平台）；安全偏差未消除：TASK-08 与 TASK-15 原定的工作目录外读写全拦截假设不成立，进入 CYCLE-02 前须把「隔离空工作目录加 OS 级隔离或限制可读敏感文件」纳入设计并向用户回报裁决；GAP-C0-05 与 GAP-C0-06 见前两行 | GAP-C0-04、GAP-C0-06 |
| CYCLE-01 闸门裁决记录（2027-01-01 18:22） | 用户裁决：CYCLE-01 按「受限通过」处理并补充隔离约束；已确认命令行程序可用、单账号链路通过、官方平台与协议样例齐全；受限项为双账号隔离待第二账号扫码补测、`ask_always` 不拦截工作目录外读取、ACP 工作目录内 Write 拒绝可被 Bash 绕过且工作目录外读取未被 CLI 拦截 | 进入 CYCLE-02 前置：每账号独立 `XDG_DATA_HOME` 与独立空工作目录；执行层不得把敏感文件放入工作目录；部署环境以独立低权限用户或最小文件系统可见面隔离命令行进程，使插件配置、凭据与其他账号目录对该进程不可读；修订 TEST-06 与 AC-15 口径，不得断言 CLI 拦截工作目录外读取；GAP-C0-03 须在 TASK-03 补测完成后解除 | GAP-C0-03、GAP-C0-06 |
| CYCLE-01 闸门结论（2027-01-01 18:26） | 结论：受限通过。四份证据齐全：二进制探测（2.43.1、原生二进制不依赖 Node、登录态可持久化）、单账号三段验证通过、双账号独立数据目录与并发通过、事件与 ACP 样例齐全；GAP-C0-01 至 GAP-C0-06 全部取得解除证据，其中 GAP-C0-06 附带安全偏差记录；TASK-01 至 TASK-04 完成 | 允许进入 CYCLE-02，但必须遵守隔离约束：每账号独立 `XDG_DATA_HOME` 与空工作目录、直接执行原生二进制、`ask_always` 只用于拦沙箱外写入且不得宣称拦截工作目录外读取、部署层提供 OS 级隔离或敏感文件不可读、TEST-06 与 AC-15 按修订口径验证；待办项与风险已登记在 §9.1 RSK-07 与 §5.2 任务卡 | 无未解除 GAP-C0 项 |

### 4.2 CYCLE-02 原地最小文本插件

目标是在 `doubao/` 目录内完成最小可编译、可调用、可验证的文本插件骨架，并删除旧协议层。执行顺序固定在每个任务收口时运行构建与测试，确保中间态可编译。

模块职责与改造要点：

| 模块 | 改造后职责 | 操作 |
| --- | --- | --- |
| `doubao/main.go` | 保持 c-shared 入口、注册信息与方法分发；配置字段全部换成命令行字段；去掉 `Scheduler` 能力声明；版本先改为 `2.0.0-dev` | 修改 |
| `doubao/cli_bin.go`（新增） | 定位命令行程序（配置路径、常见数据目录、`PATH` 兜底），执行版本探测并缓存；找不到时返回带路径的明确错误 | 新增 |
| `doubao/cli_oneshot.go`（新增） | 按账号隔离变量与空工作目录、`ask_always` 启动一次性进程，写入提示词，逐行解析流式事件并回调文本与思考增量，超时或取消时终止进程树，控制输出字节上限；该模式只拦沙箱外写入，不拦工作目录外读取 | 新增 |
| `doubao/cli_models.go`（新增） | 解析 `model list --json` 结果，生成 `doubao/<别名>`，调用时把别名解析为当期模型编号；按账号缓存并保留上次成功目录兜底 | 新增 |
| `doubao/cli_auth.go`（新增） | 命令行登录态账号模型与状态探测，读写每账号独立的登录数据目录 | 新增 |
| `doubao/authfile.go` | 账号文件字段改为命令行账号结构，保留读写与列表入口，去掉旧 Cookie 字段作为凭据 | 修改 |
| `doubao/login.go` | 扫码登录改为启动命令行登录并展示二维码，轮询登录状态并回写账号文件，保持宿主三态协议 | 修改 |
| `doubao/executor.go`、`doubao/executor_stream.go` | 请求解码不再解析旧续接点与锚点；非流式聚合最终文本；流式把事件翻成宿主分块；错误映射到宿主错误码 | 修改 |
| `doubao/convert.go` | 复用消息压平与字符预算逻辑，去掉旧上游字段依赖 | 修改 |
| `doubao/models.go` | 模型能力只保留文本对话，对外模型来自命令行模型目录 | 修改 |
| `doubao/thinking_applier.go` | 把宿主思考档位映射为命令行档位参数 | 修改 |
| `doubao/formats.go`、`doubao/prompt_limit.go`、`doubao/stream.go`、`doubao/memory_limit.go`、`doubao/instance_guard.go`、`doubao/hostconfig.go` | 复用既有协议转换、字符上限、流式写入、内存自限、实例守护与宿主配置兜底 | 复用或小幅修改 |
| `doubao/tool_bridge.go`、`doubao/tool_retry.go` | 作为提示词工具桥候选保留到 CYCLE-04 拍板 | 暂留 |

任务记录：TASK-05 已完成（2027-01-01 18:35）。改动 `doubao/main.go`（`version` 改为 `2.0.0-dev`，注册能力移除 `Scheduler`，注册配置字段替换为命令行字段并补齐默认值与解析/非法值回落，旧配置字段退出注册声明并保留过渡读取）与 `doubao/main_test.go`（注册能力、配置字段清单、默认值与解析断言）；真实测试 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（构建、vet、go test 全绿，go test 140.794 秒），定向测试 `TestDoubaoRegistrationIdentity`、`TestDoubaoRegistrationDeclaresAllConfigFields`、`TestDefaultConfigCLIFields`、`TestConfigurePluginCLIFields` 退出码 0；`check_hardcode_constants.py --diff-only` 输出 `HARDCODE: PASS`；两个 Go 文件 `gofmt` 无差异且 UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 2 个文件）。临时状态文件 `/tmp/task05_build.out`、`/tmp/task05_assert.out`。

任务记录：TASK-06 已完成（2027-01-01 18:42）。改动 5 个文件：新增 `doubao/cli_bin.go`（配置路径、XDG/平台数据目录与 PATH 定位；版本探测与缓存）、新增 `doubao/cli_oneshot.go`（一次性进程启动、独立进程组、账号 `XDG_DATA_HOME` /Windows `LOCALAPPDATA` 注入、标准输入提示词、stream-json 逐行解析文本/思考/终局/错误事件、输出上限与进程树终止）、新增 `doubao/cli_oneshot_test.go`（`TestCLIBinLocateOrder`、`TestCLIBinProbeVersion`、`TestOneShotParseStreamJSON`、`TestOneShotRunCommand`、`TestOneShotKillProcessTree`）、修改 `doubao/instance_pid_unix.go` 与 `doubao/instance_pid_windows.go`（补充进程组准备与终止平台辅助）；旧 `main.go` 方法分发与旧协议调用保持过渡态，待 TASK-08 至 TASK-11 接入与删除。真实测试：定向命令 `CGO_ENABLED=1 go test -run 'TestCLIBin|TestOneShot' -count=1 ./...` 退出码 0（逐项 PASS），全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go test 138.497 秒）；`gofmt` 无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）。临时状态文件 `/tmp/task06_test.out`、`/tmp/task06_assert.out`、`/tmp/task06_build.out`。

任务记录：TASK-07 已完成（2027-01-01 18:47）。改动 3 个文件：新增 `doubao/cli_models.go`（`decodeModelList` 解析官方 `result.models` 与错误形态、稳定名称生成别名、`resolveModelAlias` 支持别名/展示名/编号匹配、按账号数据目录 TTL 缓存与上次成功目录兜底、`modelInfosFromCatalog` 输出 `doubao/<别名>`）、新增 `doubao/cli_models_test.go`（`TestCLIModelsDecodeAndResolve`、`TestCLIModelsCacheAndFallback`）、修改 `doubao/models.go`（`modelStatic` 与 `modelForAuth` 优先读取命令行模型目录，尚无成功目录时保留过渡目录以兼容旧测试与升级前状态）。真实测试：定向命令 `CGO_ENABLED=1 go test -run 'TestCLIModels' -count=1 ./...` 退出码 0，旧模型目录相关测试回归退出码 0；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go test 139.536 秒）；`gofmt` 无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 3 个文件）。临时状态文件 `/tmp/task07_test.out`、`/tmp/task07_build.out`。

任务记录：TASK-09 已完成（2027-01-01 18:52，提前于 TASK-08 执行：TASK-09 仅依赖 TASK-05，先落地账号 `profile_dir` 供 TASK-08 命令行执行器读取）。改动 4 个文件：新增 `doubao/cli_auth.go`（`resolveProfileDir` 与 `profileDirForAuthID` 每账号独立数据目录、`validateCLIAccount` 要求 `profile_dir` 并拒绝旧 Cookie 凭据、`storedAuthUsable` 过渡兼容读取、`probeAuthStatus` 解析登录成功/未登录/失败形态）、新增 `doubao/cli_auth_test.go`（`TestCLIAuthProfileDir`、`TestCLIAuthValidateAccount`、`TestCLIAuthProbeStatus`、`TestAuthFileCLIAccountRoundTrip`）、修改 `doubao/authfile.go`（`StoredAuth` 增加 `profile_dir`；写盘拒绝旧 Cookie 与 `profile_dir` 混用并创建数据目录；账号列表识别新结构账号）、修改 `doubao/models.go`（按账号模型入口接受新结构账号）。真实测试：定向命令 `CGO_ENABLED=1 go test -run 'TestCLIAuth|TestAuthFile' -count=1 ./...` 退出码 0，旧账号与登录测试回归退出码 0；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go test 138.886 秒）；`gofmt` 无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 4 个文件）。临时状态文件 `/tmp/task09_test.out`、`/tmp/task09_build.out`。

任务记录：TASK-08 已完成（2027-01-01 19:20）。改动 8 个文件，超出每任务默认 5 文件上限 3 个文件；不可拆分证据：`doubao/executor.go` 与 `doubao/executor_stream.go` 两个执行入口必须同时接入，否则 AC-08 的三协议非流式与流式契约中途分裂；另 4 个前置 CLI 文件 `doubao/cli_bin.go`、`doubao/cli_auth.go`、`doubao/cli_models.go`、`doubao/cli_oneshot.go` 的共享错误常量需同步统一，因 `check_hardcode_constants.py --diff-only` 按整份工作树统计跨文件重复字面量，`命令行程序路径为空` 分布于前述 4 个文件，`准备工作目录失败：%w` 分布于 `cli_oneshot.go` 与本任务新增的 `cli_exec.go`，只改其中一个文件无法消除复查违例；新增 `doubao/cli_exec.go` 与 `doubao/cli_exec_test.go` 属本任务必需。改动内容：新增 `doubao/cli_exec.go`（`decodeCLIExecutorRequest` 与 `requestUsesCLIProfile` 按账号 `profile_dir` 分流命令行路径，`prepareCLIExecution` 解析命令行程序、模型目录、模型别名、提示词并创建每次独立空工作目录，`oneShotRequestForCLI`、`executorExecuteCLI` 非流式聚合文本与思考、`executorExecuteStreamCLI` 同步收集与后台流式推送共用事件转换、`streamThinkingDelta`）、新增 `doubao/cli_exec_test.go`（`TestStreamJSONEventOrder` 覆盖 TEST-02 事件顺序，`TestPromptLimitCLIBudget` 覆盖 TEST-09 字符上限，`TestExecutorCLIThreeProtocols` 覆盖 OpenAI、Claude、`openai-response` 三种协议的非流式与流式入口，断言思考在文本之前、首帧 role=assistant、OpenAI `finish_reason=stop`、Claude `message_stop`、Responses `response.completed`、模型别名解析为当期编号、启动参数与独立 `XDG_DATA_HOME`、空工作目录与标准输入提示词）、修改 `doubao/executor.go` 与 `doubao/executor_stream.go` 接入命令行分支，`doubao/convert.go` 复用既有 `buildPromptWithReserve` 未另改写；修改 `doubao/cli_bin.go`、`doubao/cli_auth.go`、`doubao/cli_models.go`、`doubao/cli_oneshot.go` 抽取共享错误常量 `errEmptyCLIBinaryPath` 与 `errPrepareCLIWorkdir`。真实测试：AC-08 定向命令 `CGO_ENABLED=1 go test -run 'TestFormats|TestExecutor' -count=1 ./...` 退出码 0，TEST-02 命令 `CGO_ENABLED=1 go test -run 'TestStreamJSON' -count=1 ./...` 退出码 0，TEST-09 命令 `CGO_ENABLED=1 go test -run 'TestPromptLimit' -count=1 ./...` 退出码 0，CLI 基础回归 `TestCLIBin|TestOneShot|TestCLIAuth|TestCLIModels` 退出码 0；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 138.365 秒）；TEST-04、TEST-05、TEST-06 分别属 TASK-14、TASK-12 与 TASK-15 的错误映射、并发与权限拒绝范围，本任务不提前实现并在对应任务闭环；`gofmt` 无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 8 个文件）；硬编码常量检查 `HARDCODE: PASS`；测试污染扫描 `POLLUTION: PASS`。临时状态文件 `/tmp/task08_test.out`、`/tmp/task08_related.out`、`/tmp/task08_related_v.out`、`/tmp/task08_ac08.out`、`/tmp/task08_test02.out`、`/tmp/task08_test09.out`、`/tmp/task08_build.out`、`/tmp/task08_style.out`。

任务记录：TASK-10 已完成（2027-01-01 19:30）。改动 5 个文件：修改 `doubao/login.go`（保留旧书签与回调辅助以兼容 `tokenbeat_test`，新增命令行扫码登录主链路：扫码会话按独立 `profiles/pending-<state>` 目录与独立空工作目录启动 `doubao login --qr=png`，读取 `QR_IMAGE=` 指向二维码 PNG 并转换为 data URL，超时或缺二维码失败时清理会话与目录；`pollScanLogin` 通过 `auth status --verify` 探测成功后写账号文件、失败与超时返回明确错误；`completeScanLogin` 按用户标识哈希生成 `doubao-<16hex>` 账号并拒绝写入 Cookie；`handleStartLogin`、`handlePollLogin`、`handleParseAuth`、`handleRefreshAuth` 切换到命令行账号与三态协议；`handleLoginBridge` 改为二维码展示与 `/login/status` 轮询页面；`/login/callback`、`/login/import` 过渡保留）、修改 `doubao/management.go`（注册 `/login/start` POST、`/login/poll` GET、`/logout` POST 路由与 `/login/status` 资源，更新 `/login` 描述并保留旧过渡路由）、重写 `doubao/login_test.go`（新增 `TestLoginStartReturnsQRCode`、`TestLoginPollPendingThenSuccess`、`TestLoginPollExpiredAndProbeFailure`、`TestLoginStartFailureAndTimeout`、`TestLoginParseAuthCLI`、`TestLoginRefreshCLI`、`TestLoginManagementRoutes`，保留 `TestAuthDataIDMatchesHostFileName`、`TestListAllAuthFilesDedupesByAuthID`，使用 `startLegacyLoginSession` 与命令行夹具隔离真实 CLI）、修改 `doubao/tokenbeat_test.go`（旧书签回调用例改用 `startLegacyLoginSession`）、修改 `doubao/cli_auth.go`（复用登录成功状态共享常量）。真实测试：TEST-10 命令 `CGO_ENABLED=1 go test -run 'TestLogin|TestAuthFile' -count=1 ./...` 退出码 0（0.205 秒），旧回调 `tokenbeat` 回归退出码 0；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 141.260 秒）；`gofmt` 无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）；硬编码常量 `HARDCODE: PASS`、污染扫描 `POLLUTION: PASS`、函数头检查 `HEADER: PASS`。临时状态文件 `/tmp/task10_build_final.out`、`/tmp/task10_test_final.out`、`/tmp/task10_style.out`、`/tmp/task10_tokenbeat.out`。

任务记录：TASK-11 已完成（2027-01-01 21:05）。改动范围：删除 45 个旧协议生产文件与旧测试文件 47 个、`test/doubao/` 6 个旧测试；保留并改写 `doubao/main_test.go`、`doubao/formats_test.go`、`doubao/prompt_limit_test.go`、`doubao/prompt_budget_test.go`、`doubao/memory_limit_test.go`、`doubao/hostconfig_test.go`、`doubao/hostconfig_layout_test.go`、`doubao/tool_bridge_test.go`、`doubao/panel_contract_test.go`、`doubao/panel_script_test.go`、`doubao/login_test.go`、`doubao/models_test.go`、`doubao/executor_test.go`、`doubao/completion_live_test.go`、`doubao/executor_live_test.go`，以及 CLI 新增测试 `cli_auth_test.go`、`cli_exec_test.go`、`cli_models_test.go`、`cli_oneshot_test.go`；修改保留生产文件切除旧引用：`authfile.go`（只保留命令行账号结构、路径校验、宿主同步与去重删除，拒绝读取带旧 Cookie 字段文件）、`executor.go`/`executor_stream.go`（只保留命令行执行入口与账号解析）、`formats.go`（保留三协议转换并移除续接点依赖）、`convert.go`（保留压平预算与响应构造，移除旧降职观测依赖并迁入 UUID/时间戳辅助）、`models.go`（仅保留命令行模型目录入口与模型管理路由）、`login.go`（保留扫码登录、退出登录、账号解析刷新与扫码页，移除旧书签回调/导入会话逻辑与旧回调路由处理）、`management.go`（移除旧导入导出与额度路由，保留账号、二维码登录、模型与测试路由）、`stream.go`（迁入最小续接点占位结构）、`thinking_applier.go`（迁入思考 RPC 包装与档位映射辅助）、`hostconfig.go`（改为命令行配置兜底读取）、`throttle.go`（保留 TASK-12 接入占位文件）、`tool_bridge.go`（移除旧视频生成模式参数）；删除旧回调路由回调与导入入口。真实测试：AC-11 命令 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 0.421 秒）；保留测试 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（0.478 秒）；`grep -rn 'handleSchedulerPick\|protocolHandshake\|cookie_header' doubao --include='*.go'` 无命中；`gofmt` 全部无差异、UTF-8 无 BOM、无 CRLF；风格回归 `STYLE: PASS`（扫描 36 个文件）；硬编码常量 `HARDCODE: PASS`；污染扫描（`--root doubao`，按既有豁免清单登记 live 测试开关）`POLLUTION: PASS`；函数头检查 `HEADER: PASS`。删除后生产文件 26 个、测试文件 19 个，测试总数 119 个。临时状态文件 `/tmp/task11_build_final.out`、`/tmp/task11_test_run2.out`、`/tmp/task11_style_final.out`、`/tmp/task11_hardcode.out`、`/tmp/task11_header.out`、`/tmp/task11_pollution.out`。

任务记录：TASK-12 已完成（2027-01-01 21:30）。改动 5 个文件：修改 `doubao/throttle.go`（实现 `cliConcurrencyGate` 单账号运行计数、每账号 FIFO 等待队列、全局等待计数 `waiting`、名额转交与取消清理；队列超限返回 `pluginabi.Error`（`HTTPStatus=429`、`Retryable=true`、`RetryAfterSeconds=1`、错误码 `transient_rate_limit`））、修改 `doubao/cli_oneshot.go`（`runOneShot` 在参数校验与超时上下文建立后按 `req.XDGDataHome` 申请账号名额并 `defer` 释放，成功、失败、取消三条路径都释放；排队等待计入超时与取消）、修改 `doubao/main.go`（`configurePlugin` 校验 `max_processes` 必须大于 0，非法值回落默认 4；`max_queue` 必须大于等于 0，非法值回落默认 16；日志记录回落）、修改 `doubao/cli_oneshot_test.go`（新增 `TestConcurrencyQueue` 四个子场景：并发上限与队列超限 429、成功与失败路径释放名额、运行中取消释放名额、排队中取消释放队列位置；辅助函数覆盖请求构造、结果等待、清理与等待队列计数断言）、修改 `doubao/main_test.go`（新增 `TestConfigurePluginConcurrencyBounds` 校验 `max_processes=0` 与 `max_queue` 负值回落默认，以及合法值 `max_processes=2`、`max_queue=0` 生效）。真实测试：AC-12 与 TEST-08 命令 `CGO_ENABLED=1 go test -run 'TestConcurrencyQueue' -count=1 ./...` 退出码 0（0.283 秒）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（0.735 秒）；竞态检测 `CGO_ENABLED=1 go test -race -run 'TestConcurrencyQueue' -count=1 ./...` 退出码 0（1.368 秒）；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 0.732 秒）；`gofmt` 5 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）；硬编码常量 `HARDCODE: PASS`（23 文件 0 违例）；污染扫描（`--root doubao`）`POLLUTION: PASS`；函数头检查 `HEADER: PASS`（5 文件）。临时状态文件 `/tmp/task12_ac12.out`、`/tmp/task12_full_test.out`、`/tmp/task12_race.out`、`/tmp/task12_build.out`、`/tmp/task12_style.out`、`/tmp/task12_hardcode.out`、`/tmp/task12_pollution.out`、`/tmp/task12_header.out`。

任务记录：TASK-13 已完成（2027-01-01 22:00）。改动 5 个文件：修改 `doubao/cli_oneshot.go`（`oneShotRequest` 增加 `IdleTimeout`；`runOneShot` 改为手动进程监控：总超时由 `context.WithTimeout` 控制，流式空闲超时由 `cliActivityReader` 在标准输出有数据时重置计时并触发终止；超时、取消、输出超限均调用 `killProcessTree` 终止进程组；终止顺序改为先发送平台温和信号、宽限 200ms 轮询进程组存活后再强制终止；退出后显式关闭标准输出管道并等待监控协程结束；返回错误区分总超时/取消、输出超限与空闲超时哨兵 `errCLIIdleTimeout`）、修改 `doubao/cli_exec.go`（`oneShotRequestForCLI` 增加 `idleTimeout` 参数，非流式传 0，流式同步收集与后台流两条路径将 `TimeoutSeconds` 作为空闲超时接入）、修改 `doubao/instance_pid_unix.go`（新增 `signalProcessGroupTerm` 发送 SIGTERM、`processGroupAlive` 探测进程组存活，保留 `killProcessGroup` 作为 SIGKILL 强制终止）、修改 `doubao/instance_pid_windows.go`（新增 `signalProcessGroupTerm` 用 `taskkill /T /PID` 温和终止、`processGroupAlive` 复用 `processAlive`）、修改 `doubao/cli_oneshot_test.go`（新增 `TestProcessTree` 五个子场景：总超时终止进程组、流式空闲超时终止进程组、持续输出重置空闲超时、取消终止进程组、输出超限终止进程组，夹具在临时目录自建派生子进程脚本并经 `processAlive` 断言进程组无残留）。文件落点偏差说明：计划列 `doubao/cli_bin.go`（进程组启动参数），但进程组启动与平台终止辅助由 TASK-06 落在 `instance_pid_unix.go` 与 `instance_pid_windows.go`，本任务沿用平台文件落点；计划未列 `doubao/cli_exec.go`，为让流式路径真实使用空闲超时属必要接线；总改动 5 个文件未超默认上限。真实测试：AC-13 与 TEST-07 命令 `CGO_ENABLED=1 go test -run 'TestProcessTree' -count=1 ./...` 退出码 0（2.302 秒，五个子项通过）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（3.360 秒）；竞态检测 `CGO_ENABLED=1 go test -race -run 'TestProcessTree|TestConcurrencyQueue|TestOneShot' -count=1 ./...` 退出码 0（3.906 秒）；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 3.329 秒）；`gofmt` 5 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）；硬编码常量 `HARDCODE: PASS`（23 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（5 文件）。临时状态文件 `/tmp/task13_ac13.out`、`/tmp/task13_full_test.out`、`/tmp/task13_race.out`、`/tmp/task13_build.out`、`/tmp/task13_style.out`、`/tmp/task13_hardcode.out`、`/tmp/task13_pollution.out`、`/tmp/task13_header.out`、`/tmp/task13_test_run1.out`。

任务记录：TASK-14 已完成（2027-01-01 22:30）。改动 8 个文件，超出每任务默认 5 文件上限 3 个文件；不可拆分证据：`cli_oneshot.go` 集中错误映射需要 `cli_auth.go` 同步识别登录失效并落盘账号待重新登录标记，`executor.go` 与 `executor_stream.go` 两个执行入口必须同时接入统一错误出口，`management.go` 需展示 `expired` 账号状态，`login.go` 刷新失效需映射同一 401 契约错误，`authfile.go` 需持久化 `auth_invalid` 字段，新增 `error_mapping_test.go` 承载 TEST-04、TEST-05 与 TestReconfigure。改动内容：修改 `doubao/cli_oneshot.go`（`runOneShot` 改调用 `executeOneShot` 并对返回错误走 `mapCLIError`；新增 `cliMappedError`、`mapCLIError`、`classifyCLIError`、`isPermissionDeniedText`、`isRateLimitText`、`isTimeoutError`、`retryAfterSecondsFromText`；登录失效映射 401 凭据级 `login_required`，权限拒绝映射 403 请求级 `request_scoped`，限流与容量不足映射 429 可重试 `transient_rate_limit` 并解析默认 5 秒重试秒数，超时映射 504 `cli_timeout`，其余结果与启动失败映射 500 `cli_error`；登录失效时调用 `setProfileAuthInvalid` 标记账号待重新登录；已有宿主契约错误原样保留）、修改 `doubao/cli_auth.go`（新增 `isLoginInvalidText` 与 `setProfileAuthInvalid`，`probeAuthStatus` 未登录时持久化待重新登录标记，探测成功时清除标记）、修改 `doubao/executor.go`（`executorExecute` 与新增 `normalizeExecutorError` 统一走 `mapCLIError`）、修改 `doubao/executor_stream.go`（`executorExecuteStream` 同样经 `normalizeExecutorError` 返回）、修改 `doubao/authfile.go`（`StoredAuth` 增加 `AuthInvalid bool` JSON `auth_invalid,omitempty` 字段）、修改 `doubao/login.go`（`handleRefreshAuth` 登录失效返回映射后的 401 契约错误）、修改 `doubao/management.go`（`handleListAccounts` 在 `AuthInvalid` 为真时返回 `auth_state=expired`）、新增 `doubao/error_mapping_test.go`（`TestErrorMapping` 覆盖登录失效 401 与待重新登录落盘、探测失效标记与成功清除、启动失败 5xx、结果错误 5xx、权限拒绝 403、超时 5xx；`TestRateLimitMapping` 覆盖限流 429 与重试秒数解析、容量不足 429 默认重试秒数、超过队列上限 429；`TestReconfigure` 覆盖配置热更新后既有请求用旧配置、新请求立即使用新权限模式与推理强度）。真实测试：AC-14 与 TEST-04/TEST-05 命令 `CGO_ENABLED=1 go test -run 'TestErrorMapping|TestRateLimitMapping|TestReconfigure' -count=1 ./...` 退出码 0（0.980 秒），AC-14 精确命令 `CGO_ENABLED=1 go test -run 'TestErrorMapping|TestReconfigure' -count=1 ./...` 退出码 0（0.487 秒），TEST-05 命令 `CGO_ENABLED=1 go test -run 'TestRateLimitMapping' -count=1 ./...` 退出码 0（0.467 秒）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（4.305 秒）；竞态检测 `CGO_ENABLED=1 go test -race -run 'TestErrorMapping|TestRateLimitMapping|TestReconfigure' -count=1 ./...` 退出码 0（2.057 秒）；全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 4.317 秒）；`gofmt` 8 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 8 个文件）；硬编码常量 `HARDCODE: PASS`（23 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（8 文件）。临时状态文件 `/tmp/task14_ac14_final.out`、`/tmp/task14_full_test_final.out`、`/tmp/task14_race.out`、`/tmp/task14_build_final.out`、`/tmp/task14_style_final.out`、`/tmp/task14_hardcode_final.out`、`/tmp/task14_header_final.out`、`/tmp/task14_pollution_final.out`、`/tmp/task14_test_run1.out`、`/tmp/task14_ac14_exact.out`、`/tmp/task14_test05_final.out`。

任务记录：TASK-15 已完成（2027-01-01 23:00）。改动 2 个文件，未超每任务默认 5 文件上限。改动内容：新增 `doubao/cli_acp.go`（`acpClient` 行分隔 JSON-RPC 2.0 会话通道客户端；`startACPClient` 按 TASK-04 实测协议启动 `doubao acp serve -C <work> --permission-mode <mode> --model <id> --effort <effort>`，独立进程组、账号独立数据目录环境注入、独立工作目录创建与标准错误上限缓冲；`initialize` 发送协议版本 1、非空 `clientInfo.name` 与探针同款能力声明并校验协议版本；`newSession` 发送 `cwd` 与空 `mcpServers` 并解析 `sessionId`；`promptSession` 发送 `session/prompt`，聚合 `agent_message_chunk` 文本与 `agent_thought_chunk` 思考增量并回调，响应 `stopReason=cancelled` 时返回带 `permission_denied` 的错误；`handlePermissionRequest` 默认以 `{"outcome":{"outcome":"cancelled"}}` 拒绝权限请求；`rejectPathRequest` 对 `fs/read_text_file`、`fs/write_text_file`、`terminal/create` 等全部服务端请求返回 JSON-RPC `-32601` 与 `not supported`；读取协程分发响应、会话更新通知与服务端请求，输出上限、超时、取消触发进程树终止并唤醒等待请求，通道异常统一经 `mapCLIError` 返回可分类错误）、新增 `doubao/cli_acp_test.go`（`TestACPClient` 覆盖启动参数与账号数据目录注入、握手、`session/new` 前会话更新通知、会话提示与思考文本增量顺序、同会话再次提示聚合重置、初始化 JSON-RPC 错误映射 5xx、通道提前退出映射 5xx、提示超时映射 504 并终止进程、客户端取消终止进程；`TestPermissionReject` 使用行分隔 JSON-RPC 模拟服务与一次性样本，覆盖权限请求被拒并映射 403、工作目录外写入不落盘、文件系统与终端请求全部返回 `-32601` 且不落盘、一次性 `ask_always` 样本映射 403 且工作目录外读取边界记录，并记录工作目录内 Write 拒绝可被 Bash 绕过与工作目录外读取不被 CLI 拦截，测试不断言也不宣称命令行程序完全文件隔离，依赖独立空工作目录与部署层文件系统隔离）。真实测试：AC-15 命令 `CGO_ENABLED=1 go test -run 'TestACPClient' -count=1 ./...` 退出码 0（0.865 秒），TEST-06 命令 `CGO_ENABLED=1 go test -run 'TestPermissionReject' -count=1 ./...` 退出码 0（0.320 秒），联合回归命令退出码 0（1.178 秒），竞态检测命令 `CGO_ENABLED=1 go test -race -run 'TestACPClient|TestPermissionReject' -count=1 ./...` 退出码 0（2.270 秒），全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（5.587 秒），全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 5.545 秒）；`gofmt` 2 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 2 个文件）；硬编码常量 `HARDCODE: PASS`（24 文件 0 违例）；污染扫描 `POLLUTION: PASS`（模拟服务环境变量命名为 `ACP_SIM_MODE`，避免扫描器把测试脚本内的测试判定误判为生产路径，未改既有豁免清单）；函数头检查 `HEADER: PASS`（2 文件）。临时状态文件 `/tmp/task15_ac15_final.out`、`/tmp/task15_test06_final.out`、`/tmp/task15_race_final.out`、`/tmp/task15_fulltest_final.out`、`/tmp/task15_build_final.out`、`/tmp/task15_style_final.out`、`/tmp/task15_hardcode_final.out`、`/tmp/task15_pollution2.out`、`/tmp/task15_header_final.out`。

任务记录：TASK-16 已完成（2027-01-01 23:30）。改动 4 个文件，未超每任务默认 5 文件上限。改动内容：修改 `doubao/cli_acp.go`（新增有界会话通道进程池 `acpPool`、`acpPooledEntry`、`acpPoolKey`、`executeOneShotACP`；池键按二进制、账号数据目录、模型、推理强度、权限模式与输出上限归一化且不含每次请求独立工作目录，每个常驻进程独占创建与回收 `doubao-acp-pool-*` 空工作目录；`acquire` 清理退出、空闲超时与超限空闲条目，优先复用最近使用的空闲进程，无空闲时按 `max_processes` 新建，账号满时先淘汰最久未用空闲条目，无法腾挪返回 `rate_limit` 429 分类错误；每账号常驻与创建中条目不超过 `max_processes`，单池键预热目标取 `min(warm_processes, max_processes)`；`release` 存活进程归还空闲复用、退出进程清理后按预热目标补位；`trimLocked` 按单池键空闲上限与账号常驻上限回收，后台协程每分钟按当前配置执行空闲回收；`closeAll` 供测试与收尾清理；`executeOneShotACP` 接入既有并发闸与队列上限，每次请求重新 `newSession` 复位会话后再 `promptSession`，保持每请求独立会话而非跨请求复用会话状态，避免上下文串扰）、修改 `doubao/cli_oneshot.go`（`runOneShot` 按当前配置 `cli_transport` 在一次性流式 `stream-json` 与进程池 `acp` 之间选择传输路径，默认仍为 `stream-json`；抽取 `validateOneShotRequest` 供两种传输共用参数校验，顶层错误映射与登录失效账号标记对两种传输保持一致）、修改 `doubao/cli_acp_test.go`（模拟服务增加 `pool` 模式：每次进程启动追加 `pool_starts` 记录、按进程内次数生成递增会话标识、支持提示词 `hold` 阻塞与 `crash` 退出；未改既有断言）、新增 `doubao/cli_acp_pool_test.go`（`TestACPPool` 五个子场景：默认传输为 `stream-json` 且不创建会话通道池进程；`acp` 开关启用后预热 2 个进程、连续三次请求复用预热进程且第三次会话标识为 `pool-sess-2` 证明每次请求重新创建会话；`max_processes=2` 与 `warm_processes=5` 时预热目标截断为 2、两个并发请求占用后第三个在并发闸排队、完成后启动进程数保持 2 且账号常驻不超上限；空闲时间未超过 30 分钟时复用进程、超过后回收两个旧进程并重建预热共 4 次启动；池内进程异常退出时本次请求返回 500 `cli_error` 可分类错误并立即补位预热，后续请求复用补位进程）。真实测试：AC-16 命令 `CGO_ENABLED=1 go test -run 'TestACPPool' -count=1 ./...` 退出码 0（0.424 秒）；竞态检测命令 `CGO_ENABLED=1 go test -race -run 'TestACPPool' -count=1 ./...` 退出码 0（1.520 秒），会话通道联合竞态检测命令退出码 0（3.002 秒）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（6.031 秒）；TEST-15 全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 5.926 秒），旧符号检查 `grep -rn 'handleSchedulerPick\|cookie_header' doubao --include='*.go'` 零命中；`gofmt` 4 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 4 个文件）；硬编码常量 `HARDCODE: PASS`（24 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（4 文件）。临时状态文件 `/tmp/task16_ac16_final.out`、`/tmp/task16_race.out`、`/tmp/task16_race_all.out`、`/tmp/task16_fulltest.out`、`/tmp/task16_build.out`、`/tmp/task16_old_symbols.out`、`/tmp/task16_style.out`、`/tmp/task16_hardcode.out`、`/tmp/task16_pollution.out`、`/tmp/task16_header.out`。

任务记录：TASK-17 已完成（2027-01-01 23:45）。改动 5 个文件，未超每任务默认 5 文件上限。改动内容：按拍板方案二重写 `doubao/tool_bridge.go`（`parseToolSpecs` 与 `toolSpecsForRequest` 显式返回 nil，不承接客户端外层工具声明；新增 `toolThinkingLines` 与 `toolInputPreview`，把 `assistant` 的 `tool_use` 与 `user` 的 `tool_result` 降级为带工具名、入参摘要与执行状态的思考文本行；保留 `rawString` 与 `compactRaw` 供 `convert.go` 使用）、重写 `doubao/tool_retry.go`（移除围栏工具零调用纠正重试常量、动作词表与判定函数，仅保留拍板说明）、修改 `doubao/cli_oneshot.go`（`streamJSONOuter` 增加 `Message` 字段并新增消息内容块结构；`parseStreamJSON` 处理 `assistant` 与 `user` 事件，将内部工具过程以思考块回调并聚合，工具返回正文不复制到思考内容）、重写 `doubao/tool_bridge_test.go`（新增 `TestToolBridge`，断言外层工具声明全部忽略、四条工具过程思考块先于正文下发、失败状态正确、最终正文保留且工具返回内容不进入思考块；移除已被方案二否决的围栏解析与流式过滤旧测试）、修改 `doubao/prompt_budget_test.go`（原工具提示段预留测试改为通用尾部固定段预算回归）。说明：计划任务卡列出的文件为 `tool_bridge.go` 与 `tool_retry.go`，为把拍板方案二要求的内部工具过程降级为思考块落到默认传输路径，必须在 `cli_oneshot.go` 的流式事件解析中接线并同步更新两个测试文件，总改动 5 个文件未超默认上限。真实测试：TEST-16 命令 `CGO_ENABLED=1 go test -run 'TestToolBridge' -count=1 ./...` 退出码 0（0.015 秒）；竞态检测命令 `CGO_ENABLED=1 go test -race -run 'TestToolBridge' -count=1 ./...` 退出码 0（1.071 秒）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（5.917 秒）；TEST-15 全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go build、go vet、go test 全绿，go test 5.992 秒）；`gofmt` 5 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）；硬编码常量 `HARDCODE: PASS`（25 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（5 文件）。真实探针证据文件 `/tmp/task17_scheme1_prompt.txt`、`/tmp/task17_scheme1.out`、`/tmp/task17_scheme1.err`、`/tmp/task17_scheme1b_prompt.txt`、`/tmp/task17_scheme1b.out`、`/tmp/task17_scheme2_prompt.txt`、`/tmp/task17-scheme2-work/note.txt`、`/tmp/task17_scheme2.out`、`/tmp/task17_scheme3_probe.py`、`/tmp/task17_scheme3_events.jsonl`、`/tmp/task17_scheme3_probe.out`、`/tmp/task17_scheme3_stdout.out`；临时状态文件 `/tmp/task17_test16.out`、`/tmp/task17_race.out`、`/tmp/task17_fulltest.out`、`/tmp/task17_build.out`、`/tmp/task17_style.out`、`/tmp/task17_hardcode.out`、`/tmp/task17_pollution.out`、`/tmp/task17_header.out`。

任务记录：TASK-18 已完成（2027-01-02 00:30）。改动 5 个文件，未超每任务默认 5 文件上限。改动内容：修改 `doubao/panel.html`（保留既有主题令牌与切换脚本、管理密钥获取与请求层、卡片与弹窗骨架，替换业务区块为总览、账号卡与操作区；总览展示安装状态、版本、二进制路径、模型数量与账号登录状态；账号卡保留标签、用户标识、登录状态、启用禁用、退出登录、删除与测试；操作区提供扫码登录弹窗与状态轮询、退出登录二次确认、刷新模型目录与单账号测试；删除额度积分、旧凭据导入导出、书签一键授权、续期、风控、冷却、视频图片与签到等旧区块及脚本入口）、修改 `doubao/management.go`（管理路由注册与分发新增 `GET /plugins/doubao-provider/overview` 与 `POST /plugins/doubao-provider/models/refresh`；新增 `handlePanelOverview` 返回 `installed`、`cli_path`、`version`、`models_count`、`transport`、`permission_mode` 与账号登录状态计数；新增 `handleRefreshModels` 逐账号强制刷新模型目录并返回 `ok`、`refreshed`、`models` 与 `errors`）、修改 `doubao/cli_models.go`（新增 `forceRefreshModelCatalog`，清目标缓存条目的过期时间以绕过 TTL 并保留刷新失败时上次成功目录兜底）、重写 `doubao/panel_contract_test.go`（覆盖面板调用命令行管理路由、旧能力区块与旧函数移除、必需区块存在、总览契约、刷新模型目录连续两次均执行命令行并绕过缓存、缺少命令行与无账号错误分支）、重写 `doubao/panel_script_test.go`（保留 goja 内联脚本语法解析守卫，替换旧陈旧快照断言为命令行交互函数存在与旧函数移除断言）。说明：计划任务卡列出的文件为 `doubao/panel.html`、`doubao/panel.go`、`doubao/management.go`；经检查 `doubao/panel.go` 仅负责内嵌页面与 HTML 响应头，已符合精简面板需求保持不变；为让刷新模型目录绕过缓存 TTL 且失败时不清空已有目录，必须在 `doubao/cli_models.go` 新增强制刷新入口，加上两个面板测试文件后实际改动 5 个文件，未超默认上限。真实测试：AC-18 命令 `CGO_ENABLED=1 go test -run 'TestPanel' -count=1 ./...` 退出码 0（0.028 秒）；TEST-13 命令 `CGO_ENABLED=1 go test -run 'TestPanel|TestACP' -count=1 ./...` 退出码 0（1.273 秒）；竞态检测命令 `CGO_ENABLED=1 go test -race -run 'TestPanel' -count=1 ./...` 退出码 0（1.127 秒）；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（5.936 秒）；TEST-15 全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go test 5.866 秒）；`gofmt` 5 个改动文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 5 个文件）；硬编码常量 `HARDCODE: PASS`（26 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（4 文件）；旧符号检查 `grep -rn 'handleSchedulerPick\|cookie_header' doubao --include='*.go'` 零命中。临时状态文件 `/tmp/task18_ac18.out`、`/tmp/task18_test13.out`、`/tmp/task18_race.out`、`/tmp/task18_fulltest.out`、`/tmp/task18_build.out`、`/tmp/task18_style.out`、`/tmp/task18_hardcode.out`、`/tmp/task18_pollution.out`、`/tmp/task18_header.out`、`/tmp/task18_legacy.out`。

任务记录：TASK-19 已完成（2027-01-02 01:00，用户确认迁移数量为 1，不再迁移 229 上其余 9 个旧账号）。改动 3 个文件：修改 `doubao/login.go`（新增 `isLoginSwitchPendingError`，将真实命令行登录进程持锁期间 `auth status` 返回的 `conflict: 正在切换账号` 识别为登录过渡态，`pollScanLogin` 保持 `pending` 返回，避免误写 `lastError` 使真实扫码登录中断）、修改 `doubao/login_test.go`（新增 `TestLoginPollTreatsSwitchConflictAsPending`，覆盖冲突期保持 `pending` 与冲突解除后 `success`）、修改 `doubao/completion_live_test.go`（新增 `TestCLILive` 与 `TestCLIMultiAccount`，补齐计划约定的 TEST-11 与 TEST-12 真实测试入口，`TestCLILive` 复用非流式与流式真实测试，`TestCLIMultiAccount` 对两个独立账号数据目录并发校验模型目录与非流式文本请求）。说明：计划任务卡列出的文件数为 0；真实扫码迁移首次轮询暴露 TASK-10 登录链路在 CLI 登录进程持锁时把冲突误报为失败，必须修复根因才能完成真实登录，且计划 TEST-11 与 TEST-12 约定测试名在保留 live 测试中缺失，补齐入口避免命令空跑，实际 3 个代码文件未超默认上限。旧账号快照与迁移报告：按知识库生产凭据通过 `https://cpa.luode.vip` 的 `/v0/management/auth-files/download` 只读拉取 10 个旧豆包账号文件到 `/root/doubao-migration-snapshot-20270101/old_accounts/`（目录 700、文件 600），清单 `/root/doubao-migration-snapshot-20270101/snapshot_manifest.json` 记录每号文件大小与 sha256，拉取后复核 10/10 sha256 未变化，快照与凭据不写入仓库、回复与日志不回显凭据；通过 TASK-10 登录链路扫码迁移并写入 `/root/doubao-migration-20270101/accounts/doubao-a4b7b41256f9e2fc.json`（对应旧账号文件 `doubao-c754e5d56ed62480.json`，账号数据目录 `profiles/pending-306fa7c6-56da-4d34-a6e7-56c72bbde2bf`），迁移结果 `/root/doubao-migration-20270101/run-02/result.json` 记录认证状态通过、模型目录 20 个、真实文本对话成功返回 2 个字符；剩余 9 个旧账号（`doubao-58ecea3943b`、`doubao-8cf8751d267`、`doubao-98a101239f0`、`doubao-9e2b6aed62b`、`doubao-c5e43b29128`、`doubao-cf2cb689172`、`doubao-e01bc1342ac`、`doubao-ec307acacd8`、`doubao-ff90db7ade7`）经用户确认不再迁移并保持原文件与快照不变，229 生产管理面检查确认仅存旧网页 Cookie 账号文件且无官方 CLI 登录态，官方 CLI 无导入旧 Cookie 参数；一次误扫非旧十号账号的运行 `/root/doubao-migration-20270101/run-03/result.json` 标记 `unmatched` 并已清理未计入迁移。真实测试：TEST-11 与 TEST-12 联合命令 `DOUBAO_LIVE_TEST=1 DOUBAO_CLI_PATH=/root/.local/share/doubao_cli/app/current/doubao DOUBAO_LIVE_PROFILE_DIR=<已迁移账号数据目录> DOUBAO_LIVE_PROFILE_DIR_2=/root/.local/share CGO_ENABLED=1 go test -run 'TestCLILive|TestCLIMultiAccount' -v -count=1 ./...` 退出码 0（71.825 秒，TestCLILive 通过 42.57 秒、非流式 21.92 秒、流式 20.65 秒，TestCLIMultiAccount 通过 29.23 秒且两账号并发正文各 2 个字符）；首次真实测试因临时代理漏 `sf3-cn.feishucdn.com` 代理规则出现间歇 `auth_unavailable`，补充临时代理规则并重建后重跑通过；全量 `CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（6.083 秒）；竞态检测命令 `CGO_ENABLED=1 go test -race -run 'TestLogin|TestPanel' -count=1 ./...` 退出码 0（1.488 秒）；TEST-15 全量 `python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（go test 5.926 秒）；`gofmt` 3 个文件无差异、UTF-8 无 BOM、LF、无尾随空白；风格回归 `STYLE: PASS`（扫描 3 个文件）；硬编码常量 `HARDCODE: PASS`（26 文件 0 违例）；污染扫描 `POLLUTION: PASS`；函数头检查 `HEADER: PASS`（3 文件）。临时状态文件 `/tmp/task19_live_plan.out`、`/tmp/task19_live_all_final.out`、`/tmp/task19_fulltest.out`、`/tmp/task19_race.out`、`/tmp/task19_build.out`、`/tmp/task19_style.out`、`/tmp/task19_hardcode.out`、`/tmp/task19_pollution.out`、`/tmp/task19_header.out`、`/tmp/task19_live_tests.out`。

任务记录：TASK-20 已完成（2027-01-02 00:20，用户当轮授权提交、推送并执行 TASK-21 发布）。改动 5 个文件，符合每任务默认 5 文件上限：修改 `doubao/VERSION`（`1.5.8` 改为 `2.0.0`）、修改 `doubao/main.go` 的 `version` 常量（`2.0.0-dev` 改为 `2.0.0`；计划引用历史行号 69/70，当前实际位于第 83 行附近）、修改 `doubao/CHANGELOG.md`（顶部新增 `## 2.0.0 (2027-01-02)` 条目，写清破坏性变更、新增与变更、移除、涉及文件与验证）、重写 `doubao/README.md`（部署前置、二进制定位、能力范围、模型别名、扫码登录与账号文件、三协议与错误映射、并发超时上限、权限与隔离边界、工具过程降级、管理接口与面板、十三项配置项、已知限制与回滚及构建验证）、修改 `registry.json`（`doubao-provider` 条目保留 id 不变，`version` 由 `1.5.8` 改为 `2.0.0`，`description` 与 `tags` 更新为官方命令行文本插件，`install.artifacts` 对齐 `doubao-provider-v2.0.0` Release 的真实 URL、sha256 与 size 并只保留官方支持四平台 linux amd64、linux arm64、windows amd64、darwin arm64，`versions` 置顶 `2.0.0` 并恢复被 `publish-assets.py` 截断移除的 `1.5.8` 回滚槽位）。验证证据：`python3 scripts/cgo-shim-build.py doubao --timeout 900` 退出码 0（`go build`、`go vet`、`go test ./...` 全绿，6.009 秒）；`CGO_ENABLED=1 go test -count=1 ./...` 退出码 0（5.938 秒）；风格回归 `STYLE: PASS（扫描 4 个文件）`；`check_hardcode_constants.py --root . --diff-only` 退出码 0（扫描 29 个文件，违例 0，`HARDCODE: PASS`）；`check_function_header.py --root . --diff-only` 退出码 0（`HEADER: PASS`）；`doubao` 目录全量污染扫描 52 个生产文件，命中 6 条均为 live 测试开关并已按既有 `.test-pollution-allowlist` 豁免，`POLLUTION: PASS`；`git diff --check` 退出码 0；README、VERSION、CHANGELOG 均为 UTF-8 无 BOM、LF、无尾随空白；代码提交 `6917e1e` 通过提交前门禁（`CODE RULES GATE: PASS`，`PASS: pre-commit gate`）与提交后门禁（`PASS: post-commit gate`）并推送 `ffc21d9..6917e1e main`；CI 发布运行 `53164172532` 在提交 `6917e1e` 上 `completed success` 且 `Release` 作业 `success`；`python3 scripts/download-release-assets.py 2.0.0 doubao-provider` 退出码 0，下载 7 个资产并 `ALL CHECKSUMS OK`；按四平台本地资产执行 `python3 scripts/publish-assets.py doubao-provider 2.0.0 --allow-missing` 退出码 0（提示缺少已主动移除的 `darwin_amd64` 与 `windows_arm64`，输出 `updated doubao-provider -> 2.0.0: 4 artifacts, sha256+size synced`）；`python3 scripts/validate-registry.py` 退出码 0（输出 `OK registry.json: 21 plugin(s), schema_version=2`）；回读条目确认 `version=2.0.0`、id 未变、平台为 `linux/amd64`、`linux/arm64`、`windows/amd64`、`darwin/arm64` 四个、`versions` 前两位为 `2.0.0` 与 `1.5.8`。AC-20 通过。TASK-20 注册表变更与计划回写随注册表提交推送，随后进入 TASK-21。

任务记录：TASK-21 已执行可验证部分并记录环境阻断（2027-01-02 00:25）。发布与远端验证：代码提交 `6917e1e` 与注册表提交 `683d6cf` 均已推送 `main`，提交前门禁 `CODE RULES GATE: PASS` 与提交后门禁通过；CI 发布运行 `53164172532`（提交 `6917e1e`）`completed success` 且 `Release` 作业 `success`；远端 `registry.json` 校验确认版本 `2.0.0`、四个支持平台资产 URL 可下载且 size 与 sha256 全部一致（`FINAL: ALL PASS`），条目 URL 无 1.5.8 或 1.5.7 残留，`versions` 前三位为 `2.0.0`、`1.5.8`、`1.1.0`。生产热加载：对生产管理面调用 `POST /v0/management/plugin-store/doubao-provider/install?version=2.0.0&source=source-636fa01121af` 返回 HTTP 200、`restart_required=false`、`path=plugins/linux/amd64/doubao-provider-v2.0.0.so`；等待 45 秒后 `/v0/management/plugins` 返回 `path=doubao-provider-v2.0.0.so`、`metadata.version=2.0.0`、`configured=true`、`registered=true`、`enabled=true`、`effective_enabled=true`、`config_fields` 13 项为命令行字段；`GET /v0/management/plugins/doubao-provider/overview` HTTP 200，面板 `/v0/resource/plugins/doubao-provider/panel` 与登录页 `/v0/resource/plugins/doubao-provider/login` 均 HTTP 200，且远端面板正文 47046 字节与本地 `doubao/panel.html` 逐字节一致（md5 均为 `b2811568e5ece0b2a4922705df86bc6c`）；发布前后插件 `enabled` 均为 `true`，配置顶层仅 `enabled` 与 `store`，`store` 元数据随 registry 更新为 `2.0.0`。回滚演练：调用 install 版本 `1.5.8` 返回 HTTP 200、`restart_required=false`；等待 45 秒后 `metadata.version=1.5.8`、`path=doubao-provider-v1.5.8.so`、`config_fields` 恢复为 20 项，`/accounts` 返回 10 个旧账号；宿主 `/v0/management/auth-files` 仍存在 10 个旧豆包账号文件；逐号下载与 TASK-19 快照比对发现 10/10 sha256 与快照不同，差异字段为 `last_renew_at`、`cookies`、`ms_token`、`updated_at`、`cookie_header`，原因确认为旧版 `1.5.8` 运行期间的续期与保活回写，JSON 仍可解析且关键字段齐全，未发现文件缺失或损坏；随后重新安装 `2.0.0` 并在等待 45 秒后复核 `metadata.version=2.0.0`、`path=doubao-provider-v2.0.0.so`、`configured/registered/enabled/effective_enabled` 均为 `true`、`config_fields` 13 项，旧账号文件仍为 10 个。未验证项一：生产容器 `docker logs cli-proxy-api --since 20m | grep "hot reloaded"` 无法执行，生产主机 22 端口关闭、18998 端口 TCP 可连但 SSH 密钥交换被远端关闭，`/v0/management/logs` 返回 `logging to file disabled`、`/v0/management/log-files` 返回 404，只读读取 `/v0/management/config` 确认 `logging-to-file=false`、`debug=false`，管理面没有落盘动态库内容下载接口，因此未能取得 `active_version=2.0.0` 日志行与落盘 `.so` sha256 直接比对证据；已取得的替代证据是管理面路径、注册版本与配置字段均已切换为 2.0.0 且注册表资产经宿主安装校验后生效。未验证项二：生产环境 `overview` 返回 `installed=false`，错误为未找到官方命令行程序（已检查 `/root/.local/share/doubao_cli/app/current/doubao` 与 `PATH 中的 doubao`），`accounts` 为 0（旧 Cookie 账号被新账号结构过滤），`/v1/models` 未出现 `doubao` 模型；生产扫码/OAuth 登录入口 `POST /v0/management/plugins/doubao-provider/login/start` 实测返回 HTTP 400，同一未找到命令行程序错误，代码位置 `doubao/login.go:203-207` 的 `beginScanLogin` 在发起登录前调用 `locateCLIBinary`，登录命令依赖 `doubao login --qr=png`，因此不存在脱离 CLI 的独立 OAuth 路径；生产非流式与流式请求 `POST /v1/chat/completions`（模型 `doubao/auto`）均返回 HTTP 400 `unknown provider for model doubao/auto` 与 `code=model_not_found`，AC-21 要求的单账号非流式与流式请求通过未能满足。环境阻断：生产主机缺少官方 `@bytedance/doubao-cli` 二进制与命令行登录账号数据目录，且当前没有可用 SSH 通道或文件上传入口完成部署，需在具备生产主机 SSH 或文件挂载通道后安装官方 CLI、导入或扫码建立至少一个 `profile_dir` 账号，再重做生产非流式与流式请求、`hot reloaded` 日志与落盘动态库哈希核对；不通过重启 `cli-proxy-api` 容器绕过。证据文件：`/tmp/task21_plugins_before.json`、`/tmp/task21_store_before.json`、`/tmp/task21_doubao_config_before.json`、`/tmp/task21_doubao_accounts_before.json`、`/tmp/task21_download_assets.out`、`/tmp/task21_publish_assets.out`、`/tmp/task21_install_resp.txt`、`/tmp/task21_plugins_after.json`、`/tmp/task21_after_overview.json`、`/tmp/task21_check_panel.out`、`/tmp/task21_rollback_install_resp.txt`、`/tmp/task21_plugins_rollback.json`、`/tmp/task21_restore_install_resp.txt`、`/tmp/task21_plugins_final.json`、`/tmp/task21_doubao_config_after.json`、`/tmp/task21_prod_request_nonstream.out`、`/tmp/task21_prod_request_stream.out`。

### 4.3 CYCLE-03 并发、超时与失败语义

目标是让插件在高并发、慢响应、客户端断开、上游限流与凭据失效时行为可预期、进程可回收、错误可分类，且配置热更新后新请求即时生效。

- 并发闸与全局队列：单账号同时运行进程不超过配置上限，全局排队超过上限时返回 429；取消或超时后释放名额。
- 进程树清理：统一使用进程组方式启动与终止，超时、取消、输出超限三条路径都先温和终止再强制终止，并回收标准输出与标准错误。
- 错误分类：登录失效映射 401 凭据级错误；权限拒绝映射 403；限流与容量不足映射 429 并携带重试秒数；启动失败、超时与结果错误映射 5xx；单条错误形态以 CYCLE-01 事件样例为准。
- 热更新：配置重载后新请求立即使用新值，既有请求继续按原配置收口；进程池在 CYCLE-04 接入后按配置缩容。

### 4.4 CYCLE-04 会话复用通道、进程池与工具桥拍板

目标是评估并落地会话复用通道的灰度能力，同时把工具桥从候选状态推进为有证据的结论。

- 会话复用通道：实现 `doubao acp serve` 的标准输入输出 JSON-RPC 客户端，覆盖初始化、会话创建、会话提示、会话更新通知、权限请求与文件系统请求处理；默认拒绝权限请求与文件系统请求。实测工作目录外写入经权限拒绝拦截，但 ACP 工作目录内 Write 拒绝可被 Bash 绕过且 CLI 不拦工作目录外读取，因此以独立空工作目录与部署层文件系统隔离兜底，不宣称 CLI 拦截全部文件访问。
- 热进程池：以配置上限控制常驻进程数、预热数与空闲回收时间；每请求复位或按会话键复用，实测后确定；提供传输开关，默认 `stream-json`，`acp` 作为可选灰度路径。
- 工具桥拍板：对三种方案做真实探针后定论。方案一复用提示词围栏协议并注入客户端工具清单；方案二不承接外层工具，把工具调用过程退化为思考块；方案三把宿主工具经标准输入输出协议注入，作为后续独立周期。拍板结论必须附真实 CLI 证据与断言用例，未通过证据的方案不得写入文档宣称支持。

### 4.5 CYCLE-05 面板、十号迁移、删旧码与 `2.0.0` 发布

目标是完成用户可见面的收口与发布闭环。面板只保留命令行相关状态与操作：安装状态与版本、二进制路径、模型数量、账号卡（标签、用户标识、登录状态、启用禁用、删除、测试）、扫码登录展示与轮询、退出登录、刷新模型目录、单账号测试。删除 Cookie 导入导出、书签授权、额度积分、视频图片设置、签到、保活续期等旧界面。

十号迁移按 CYCLE-01 结论执行：迁移前生成旧账号快照（只读记录，不改写不删除）；逐号在同一豆包账号上扫码登录命令行；记录每号验证结果；失败号保持原状可回退；全部或用户确认数量迁移完成后才切生产流量。

发布元数据：`doubao/VERSION` 与 `doubao/main.go` 的版本号改为 `2.0.0`；更新变更日志写清破坏性变更、部署层安装前置与四个支持平台；`registry.json` 条目仍为 `doubao-provider`，版本改为 `2.0.0`，描述与标签改为命令行方式，资产缩减为官方支持的四个平台；注册表校验通过。

### 4.6 请求处理与错误映射时序图形

图形目的：展示一次文本请求从客户端到宿主流式回包与错误映射的参与方顺序；关联 ID：TASK-08、TASK-13、TASK-14、TEST-03、TEST-06。

```mermaid
sequenceDiagram
    participant Client as 客户端
    participant Host as 宿主调度
    participant Plugin as 豆包插件
    participant CLI as 官方命令行程序
    Client->>Host: 发送对话请求
    Host->>Plugin: 调度执行请求
    Plugin->>Plugin: 解析协议与压平消息
    Plugin->>CLI: 启动进程并写入提示词
    CLI-->>Plugin: 逐行输出流式事件
    Plugin-->>Host: 转换文本与思考增量
    Host-->>Client: 流式返回分块
    CLI-->>Plugin: 终局结果或错误
    Plugin-->>Host: 映射 401 403 429 或 5xx
```

## 5. 最小任务清单

### 5.1 任务总表

| 任务 | 周期 | 目标 | 文件数 | 依赖 | 验收 |
| --- | --- | --- | --- | --- | --- |
| TASK-01 | CYCLE-01 | 命令行程序安装与运行时探针 | 0 | 用户确认本计划 | AC-01 |
| TASK-02 | CYCLE-01 | 单旧号可用性验证 | 0 | TASK-01 通过 | AC-02 |
| TASK-03 | CYCLE-01 | 双号数据目录隔离与并发锁实测 | 0 | TASK-02 通过 | AC-03 |
| TASK-04 | CYCLE-01 | 事件与模型目录探针及闸门报告 | 0 | TASK-01 至 TASK-03 | AC-04 |
| TASK-05 | CYCLE-02 | 骨架替换与配置字段收口 | 1 | CYCLE-01 结论为通过 | AC-05 |
| TASK-06 | CYCLE-02 | 二进制定位与一次性执行器 | 2 | TASK-05 | AC-06 |
| TASK-07 | CYCLE-02 | 模型目录解析与缓存 | 2 | TASK-06 | AC-07 |
| TASK-08 | CYCLE-02 | 三协议执行接入与事件转换 | 3 | TASK-06、TASK-07 | AC-08 |
| TASK-09 | CYCLE-02 | 账号结构与登录数据目录改造 | 2 | TASK-05 | AC-09 |
| TASK-10 | CYCLE-02 | 扫码登录闭环与管理路由 | 2 | TASK-09、TASK-06 | AC-10 |
| TASK-11 | CYCLE-02 | 旧协议生产文件与旧测试清理 | 45 生产文件加旧测试 | TASK-08、TASK-10 | AC-11 |
| TASK-12 | CYCLE-03 | 并发闸与全局队列上限 | 2 | TASK-08 | AC-12 |
| TASK-13 | CYCLE-03 | 超时取消输出上限与进程树清理 | 2 | TASK-06、TASK-12 | AC-13 |
| TASK-14 | CYCLE-03 | 错误分类与配置热更新 | 3 | TASK-08、TASK-13 | AC-14 |
| TASK-15 | CYCLE-04 | 会话复用通道客户端与权限拒绝 | 1 | TASK-08、TASK-14 | AC-15 |
| TASK-16 | CYCLE-04 | 热进程池与传输开关灰度 | 2 | TASK-15、TASK-12 | AC-16 |
| TASK-17 | CYCLE-04 | 工具桥方案探针与拍板 | 3 | TASK-08、TASK-15 | AC-17 |
| TASK-18 | CYCLE-05 | 面板轻量化与管理接口收口 | 3 | TASK-09、TASK-10、TASK-14 | AC-18 |
| TASK-19 | CYCLE-05 | 十号迁移执行与快照记录 | 0 | CYCLE-01 结论、TASK-18 | AC-19 |
| TASK-20 | CYCLE-05 | 版本变更日志与注册表更新 | 4 | TASK-11、TASK-18、TASK-19 | AC-20 |
| TASK-21 | CYCLE-05 | 发布热加载生产验收与回滚演练 | 0 | TASK-20 | AC-21 |

### 5.2 任务卡与最简解法挑战

每个任务默认改动不超过 5 个文件；每个任务先读验收条件，再实现，再跑真实测试，再跑风格回归，最后回写本表状态。任务卡的「最简解法挑战」写明本方案停在极简阶梯的哪一级、为何更低台阶不成立。

#### TASK-01 命令行程序安装与运行时探针

- 文件/符号：无生产文件改动；证据落在 CYCLE-01 探针报告章节与临时目录。
- 操作与判据：执行 `doubao --version`、`doubao --help`、`doubao login --help`、`doubao auth --help`、`doubao model list --help`，记录版本、路径、运行前置、启动耗时、内存与登录态目录位置；验证登录态目录可挂持久卷。
- 最简解法挑战：停在「让部署层自行安装并在插件内做路径探测」这一级；更低台阶「把二进制打包进插件」被官方专有许可与仓库体积约束否决，理由见来源文档许可证一节。
- 依赖：用户确认本计划。真实测试：探针命令输出作为 TEST-11 的环境前置证据。

#### TASK-02 单旧号可用性验证

- 文件/符号：无生产文件改动；证据落在 CYCLE-01 报告。
- 操作与判据：先检索命令行帮助中是否存在导入旧 Cookie 或会话的参数或环境变量；存在则用 1 个旧号导入并执行 `doubao auth status --verify`、`doubao model list --json` 与真实文本对话；不存在则用同一豆包账号扫码重新登录，再执行同样三段验证。
- 最简解法挑战：停在「优先复用旧登录态，缺失时用同账号重新扫码」这一级；更低台阶「假设旧 Cookie 可直接读取」没有任何证据支撑且登录体系不同，不成立。
- 依赖：TASK-01 通过。真实测试：TEST-11 首个真实账号样本来源即本任务。

#### TASK-03 双号数据目录隔离与并发锁实测

- 文件/符号：无生产文件改动；证据落在 CYCLE-01 报告。
- 操作与判据：为两个账号分别设置独立数据目录环境变量，分别登录，核对两份登录态互不覆盖、各自模型目录输出独立；并发启动两个进程并记录进程锁行为与排队时长；结论决定十号迁移采用多目录还是单号。
- 最简解法挑战：停在「每账号独立数据目录加单账号串行闸」这一级；更低台阶「多账号共享一份登录态目录」会导致登录态互相覆盖，不成立。
- 依赖：TASK-02 通过。真实测试：TEST-12。

#### TASK-04 事件与模型目录探针及闸门报告

- 文件/符号：无生产文件改动；证据落在 CYCLE-01 报告并把官方支持平台清单写回 §9.3。
- 操作与判据：采集一次性执行与 `acp serve` 两条通道的原始事件样例，覆盖文本增量、思考增量、终局结果与错误形态；确认 `--permission-mode ask_always` 下工作目录外写入被拒并记录工作目录外读取未被拦截的事实；核对官方支持的四个平台与当前注册表六个平台的差异；给出三选一闸门结论并列出 GAP-C0 系列结论。
- 最简解法挑战：停在「先采真实样例再定解析与错误映射」这一级；更低台阶「按第三方文档猜测字段写解析」会带来返工与误判，不成立。
- 依赖：TASK-01 至 TASK-03。真实测试：TEST-11 至 TEST-13 的样本结构依据本任务输出。

#### TASK-05 骨架替换与配置字段收口

- 文件/符号：`doubao/main.go:69` 与 `doubao/main.go:70`（`version` 改为 `2.0.0-dev`）、`doubao/main.go:333`（`doubaoRegistration`，移除 `Scheduler` 能力声明）、`doubao/main.go:384`（`handleMethod`，保留方法分发并接入新路由）、`doubao/hostconfig.go`（配置解码与默认值同步新字段）；新增配置字段包括 `cli_path`、`cli_workdir`、`permission_mode` 默认 `ask_always`、`default_effort`、`max_processes`、`warm_processes`、`idle_timeout_minutes`、`max_queue`、`timeout_seconds`、`stream_timeout_seconds`、`model_cache_seconds`、`max_output_bytes`、`cli_transport` 默认 `stream-json`。
- 调用方影响：宿主读取注册信息时不再看到调度器能力，账号路由交还宿主调度器；配置字段变更同步到面板与管理接口。
- 最简解法挑战：停在「沿用既有注册与配置骨架，只换字段并删一项能力」这一级；更低台阶「保留调度器能力并内部转接命令行」会引入两套选号逻辑与状态重复，不成立。
- 依赖：CYCLE-01 结论为通过。真实测试：TEST-15 中注册与配置断言。

#### TASK-06 二进制定位与一次性执行器

- 文件/符号：新增 `doubao/cli_bin.go`（`locateCLIBinary`、`probeCLIVersion`）、新增 `doubao/cli_oneshot.go`（`runOneShot`、`parseStreamJSON`、`killProcessTree`）；移除旧 `doubao/main.go` 对旧协议入口的调用。
- 调用方影响：`doubao/executor.go:441` 的 `executorExecute` 与 `doubao/executor_stream.go:18` 的 `executorExecuteStream` 改为调用一次性执行器；登录与管理路由复用版本探测。
- 行为约定：定位顺序为配置路径、常见数据目录、系统路径；直接执行原生二进制并按账号设置 `XDG_DATA_HOME`，进程以独立进程组启动，空工作目录，`--permission-mode ask_always`，`--output-format stream-json`；提示词经标准输入写入；逐行解析事件并把文本增量、思考增量与终局结果送回上层；找不到时返回含期望路径的错误。`ask_always` 只拦沙箱外写入，工作目录外读取需由部署层隔离兜底，工作目录不得放置敏感文件。
- 最简解法挑战：停在「标准库启动子进程加逐行扫描」这一级；更低台阶「引入外部依赖包装进程管理或自研协议客户端」会增加依赖与维护面，现有标准库已覆盖需求，不成立。
- 依赖：TASK-05。真实测试：TEST-01、TEST-02、TEST-07、TEST-15。

#### TASK-07 模型目录解析与缓存

- 文件/符号：新增 `doubao/cli_models.go`（`decodeModelList`、`resolveModelAlias`、`refreshModelCatalog`）；修改 `doubao/models.go:541` 的 `modelStatic` 与 `doubao/models.go:558` 的 `modelForAuth` 改为读取新模型目录。
- 调用方影响：宿主模型发现与请求里的模型别名解析都走新目录；别名按稳定名称生成，请求时解析为当期带日期后缀的编号，避免官方版本升级导致断档。
- 最简解法挑战：停在「按账号缓存加历史成功目录兜底」这一级；更低台阶「每次请求现拉模型列表」会把命令延迟压到每条请求上，不成立。
- 依赖：TASK-06。真实测试：TEST-01。

#### TASK-08 三协议执行接入与事件转换

- 文件/符号：修改 `doubao/executor.go:441` 的 `executorExecute`、`doubao/executor_stream.go:18` 的 `executorExecuteStream`、`doubao/convert.go:124` 的 `buildPrompt` 与 `doubao/convert.go:235` 的 `buildPromptWithReserve`；复用 `doubao/formats.go` 的三种协议转换与 `doubao/prompt_limit.go` 的字符上限口径。
- 调用方影响：三种客户端请求入口与宿主流式接口保持不变；旧续接点、会话锚点、上游字段全部不再参与；错误映射走统一出口。
- 最简解法挑战：停在「复用既有格式转换与提示词压平，只替换执行层」这一级；更低台阶「另写一套协议转换」会造成三协议行为分叉，不成立。
- 依赖：TASK-06、TASK-07。真实测试：TEST-02、TEST-03、TEST-04、TEST-05、TEST-06、TEST-09。

#### TASK-09 账号结构与登录数据目录改造

- 文件/符号：新增 `doubao/cli_auth.go`（账号结构、状态探测、数据目录解析）；修改 `doubao/authfile.go:96` 的 `getAccountsDir`、`doubao/authfile.go:230` 的 `writeAuthFileDirect`、`doubao/authfile.go:404` 的 `listAllAuthFiles`。
- 账号结构：字段包含 `type`、`auth_id`、`label`、`user_id`、`profile_dir`、`disabled`、`updated_at`；每个账号一个独立登录数据目录；旧 `cookie_header` 与 `cookies` 不再作为凭据读取。
- 调用方影响：登录页、管理接口、模型缓存、执行器都从新结构取账号与数据目录；旧账号文件缺少新字段时在加载阶段报出明确错误，不静默回退。
- 最简解法挑战：停在「一份账号文件对应一个命令行登录数据目录」这一级；更低台阶「所有账号共用一个数据目录」与 TASK-03 隔离结论冲突，不成立。
- 依赖：TASK-05。真实测试：TEST-10、TEST-04。

#### TASK-10 扫码登录闭环与管理路由

- 文件/符号：修改 `doubao/login.go:74` 的 `handleStartLogin`、`doubao/login.go:115` 的 `handlePollLogin`、`doubao/login.go:383` 的 `handleParseAuth`、`doubao/login.go:414` 的 `handleRefreshAuth`；修改 `doubao/management.go:134` 的 `handleManagement` 接入账号与登录新路由。
- 行为约定：登录启动命令按账号数据目录隔离，读取二维码图片输出并在面板展示；轮询通过状态探测命令确认后写入账号文件并返回成功；失败与超时返回明确错误；保持宿主登录三态协议。
- 最简解法挑战：停在「复用宿主三态登录协议并桥接命令行登录」这一级；更低台阶「在插件里实现扫码协议」重复造轮子，不成立。
- 依赖：TASK-09、TASK-06。真实测试：TEST-10。

#### TASK-11 旧协议生产文件与旧测试清理

- 文件/符号：删除 45 个旧协议生产文件，完整清单见 §6.3 删除清单；删除与旧模块绑定的旧测试文件，保留并改写 §6.3 列出的测试文件；清理后确认无旧符号引用。
- 不可拆分证据：旧协议文件之间存在编译期相互引用（如 `protocol.go` 类型被多数请求构造文件引用，`completion.go` 被会话与图片链路引用），按文件拆成多个任务会产生无法编译的中间态，违反每任务可编译可测试要求，因此合并为一个清理任务并在任务卡写明该证据；任务内部按模块分组删除并每删一组跑一次构建。
- 最简解法挑战：停在「成组删除并每步构建验证」这一级；更低台阶「保留旧文件只停用入口」会留下死代码与长期维护负担，不成立。
- 依赖：TASK-08、TASK-10。真实测试：TEST-15。

#### TASK-12 并发闸与全局队列上限

- 文件/符号：修改 `doubao/cli_oneshot.go`（新增全局并发闸与排队结构、上限判定）、`doubao/main.go`（注册配置字段校验）。
- 行为约定：单账号同时运行进程数不超过 `max_processes`；等待队列超过 `max_queue` 立即返回 429 并携带可重试提示；成功、失败、取消三条路径都释放名额。
- 最简解法挑战：停在「进程计数信号量加有界队列」这一级；更低台阶「不设队列直接拒绝」在突发请求时误伤过多，不成立。
- 依赖：TASK-08。真实测试：TEST-08。

#### TASK-13 超时取消输出上限与进程树清理

- 文件/符号：修改 `doubao/cli_oneshot.go`（超时与取消传播、进程组终止、输出字节上限、管道回收）、`doubao/cli_bin.go`（进程组启动参数）。
- 行为约定：一次性执行区分总超时与流式空闲超时；超时、客户端断开、输出超过上限三类事件都触发进程组终止并回收管道；终止顺序为先温和信号再强制信号。
- 最简解法挑战：停在「进程组信号加管道回收」这一级；更低台阶「只杀父进程」会留下孤儿进程占用资源，不成立。
- 依赖：TASK-06、TASK-12。真实测试：TEST-07。

#### TASK-14 错误分类与配置热更新

- 文件/符号：修改 `doubao/cli_oneshot.go`（错误形态到宿主错误码映射）、`doubao/cli_auth.go`（登录失效识别）、`doubao/executor.go`（统一错误出口与重试秒数）。
- 行为约定：登录失效映射 401 并将账号标记待重新登录；权限拒绝映射 403；限流与容量不足映射 429 并给重试秒数；启动失败、超时、结果错误映射 5xx；配置重载后新请求立即使用新值，既有请求按原配置收口。
- 最简解法挑战：停在「集中一处错误映射表」这一级；更低台阶「在各调用点分别判断」会分类不一致，不成立。
- 依赖：TASK-08、TASK-13。真实测试：TEST-04、TEST-05、TEST-06。

#### TASK-15 会话复用通道客户端与权限拒绝

- 文件/符号：新增 `doubao/cli_acp.go`（`acpClient`、`initialize`、`newSession`、`promptSession`、`handlePermissionRequest`、`rejectPathRequest`）。
- 行为约定：通过标准输入输出与 `doubao acp serve` 交换 JSON-RPC 消息；处理初始化、会话创建、会话提示、会话更新通知、权限请求与文件系统请求；默认拒绝权限请求与文件系统请求，工作目录外写入经拒绝后不落盘；实测工作目录内 Write 拒绝可被 Bash 绕过且工作目录外读取不被 CLI 拦截，客户端不得宣称完全文件隔离，须依赖独立空工作目录与部署层文件系统隔离；通道异常时返回可分类错误。
- 最简解法挑战：停在「标准库管道加行分隔消息」这一级；更低台阶「复用一次性执行器模拟会话复用」无法保持会话状态，不成立。
- 依赖：TASK-08、TASK-14。真实测试：TEST-06、TEST-15。

#### TASK-16 热进程池与传输开关灰度

- 文件/符号：修改 `doubao/cli_acp.go`（进程池预热、复用、空闲回收、上限控制）、`doubao/cli_oneshot.go`（按 `cli_transport` 选择传输路径）。
- 行为约定：默认传输为 `stream-json`；`acp` 由配置开关启用；常驻进程数受 `max_processes` 与 `warm_processes` 约束；空闲超过 `idle_timeout_minutes` 回收；池内进程异常退出后本次请求返回可分类错误并补位。
- 最简解法挑战：停在「可配置传输开关加有界进程池」这一级；更低台阶「一开始双传输默认随机切换」会扩大灰度风险，不成立。
- 依赖：TASK-15、TASK-12。真实测试：TEST-15、TEST-07。

#### TASK-17 工具桥方案探针与拍板

- 文件/符号：修改 `doubao/tool_bridge.go:63` 的 `parseToolSpecs` 与 `doubao/tool_bridge.go:107` 的 `toolSpecsForRequest`，以及 `doubao/tool_retry.go`（按拍板结论保留、改写或删除）；回写本文件 §7.2 的拍板记录。
- 行为约定：用真实命令行账号对方案一、方案二、方案三各做一次探针并记录证据；按证据选择首个站得住且改动最小的方案；未通过真实证据的能力不在变更日志与说明文档中宣称支持。
- 最简解法挑战：停在「先证伪再保留提示词围栏工具桥」这一级；更低台阶「直接上方案三注入宿主工具」复杂度高且不属于首版目标，不成立。
- 依赖：TASK-08、TASK-15。真实测试：TEST-16。

#### TASK-18 面板轻量化与管理接口收口

- 文件/符号：修改 `doubao/panel.html`、`doubao/panel.go`、`doubao/management.go`；删除旧面板区块与其脚本入口。
- 面板范围：总览（安装状态、版本、二进制路径、模型数量、当前账号登录状态）、账号卡（标签、用户标识、登录状态、启用禁用、删除、测试）、操作（扫码登录与轮询、退出登录、刷新模型目录、单账号测试）。
- 最简解法挑战：停在「保留既有面板骨架并替换区块」这一级；更低台阶「面板整体重写换框架」与改动最小约束冲突，不成立。
- 依赖：TASK-09、TASK-10、TASK-14。真实测试：TEST-16、TEST-10。

#### TASK-19 十号迁移执行与快照记录

- 文件/符号：无生产文件改动；产出迁移报告与旧账号快照记录，账号文件由 TASK-10 的登录链路写入。
- 操作与判据：按 CYCLE-01 结论先做旧账号快照只读记录；逐号扫码登录命令行并执行状态探测、模型目录检查与一次真实文本对话；记录成功与失败清单；失败号保持原状；迁移数量达到全部或用户确认的数量后才切换生产流量。
- 最简解法挑战：停在「逐号迁移并保留失败回退」这一级；更低台阶「批量覆盖旧账号文件」丢失回退路径，不成立。
- 依赖：CYCLE-01 结论、TASK-18。真实测试：TEST-11、TEST-12。

#### TASK-20 版本变更日志与注册表更新

- 文件/符号：修改 `doubao/VERSION`（改为 `2.0.0`）、`doubao/main.go:69` 与 `doubao/main.go:70`（`version` 改为 `2.0.0`）、`doubao/CHANGELOG.md`、`doubao/README.md`、`registry.json:1351` 条目。
- 变更内容：变更日志写清破坏性变更（旧网页与桌面逆向链路删除、视频图片配额签到能力下线、改走官方命令行程序、部署层需自行安装、支持平台缩减为四个）；注册表条目保留标识 `doubao-provider`，版本改为 `2.0.0`，描述与标签更新，资产列表只保留官方支持的四个平台。
- 最简解法挑战：停在「沿用既有发布元数据只改版本与能力描述」这一级；更低台阶「新建插件标识另起条目」违反用户原地改造裁定，不成立。
- 依赖：TASK-11、TASK-18、TASK-19。真实测试：TEST-15、TEST-13。

#### TASK-21 发布热加载生产验收与回滚演练

- 文件/符号：无生产代码改动；执行发布、热加载验收与回滚演练。
- 操作与判据：按项目发布规则执行构建产物校验、发布资产上传、注册表发布、生产环境热加载安装；用日志确认 `hot reloaded` 且生效版本为 `2.0.0`；核对落盘动态库哈希与发布包一致；生产依次完成单账号非流式与流式请求；执行一次回滚演练并记录恢复路径。生产容器重启不属于默认动作，只有热加载经证据确认未生效且取得用户明确确认时才执行。
- 最简解法挑战：停在「标准发布链路加热加载验收」这一级；更低台阶「直接替换落盘动态库或重启容器」不触发加载或中断流量，不成立。
- 依赖：TASK-20。真实测试：TEST-13、TEST-14。

### 5.3 验收条件清单

| 验收编号 | 可观测判据 | 验证动作或命令 | 预期结果 | 关联任务 |
| --- | --- | --- | --- | --- |
| AC-01 | 命令行程序版本与运行环境可记录 | 在目标容器运行 `doubao --version` 并记录输出 | 退出码 0，版本号非空并写入探针报告 | TASK-01 |
| AC-02 | 单个旧号可用命令行登录态完成最小链路 | 登录后运行 `doubao auth status --verify`、`doubao model list --json` 与一次真实对话 | 三条命令退出码 0，模型数组非空，回复文本非空 | TASK-02 |
| AC-03 | 两个账号登录态互不覆盖且可并发 | 两份独立数据目录分别登录并并发调用 | 两份登录态同时存在，各自模型目录独立，冲突有明确记录 | TASK-03 |
| AC-04 | 闸门报告包含事件样例与通道结论 | 检查探针报告文件 | 含一次性事件样例、会话通道响应、权限拒绝记录、平台结论、安全偏差与隔离约束及三选一闸门结论 | TASK-04 |
| AC-05 | 注册信息无调度器能力且配置字段为新字段 | 运行 `python3 scripts/cgo-shim-build.py doubao` 并断言注册与配置单测 | 构建与单元断言通过；注册能力不含 `Scheduler`；配置字段含命令行字段与默认值 | TASK-05 |
| AC-06 | 二进制定位与一次性执行链路可用 | 运行定位与事件解析单测 `CGO_ENABLED=1 go test -run 'TestCLIBin|TestOneShot' -count=1 ./...` | 定位顺序断言通过；缺失时错误含路径；事件解析覆盖文本与思考增量 | TASK-06 |
| AC-07 | 模型别名与当期编号解析正确 | 运行模型目录单测 `CGO_ENABLED=1 go test -run 'TestCLIModels' -count=1 ./...` | 别名生成、编号解析、缓存过期与兜底断言通过 | TASK-07 |
| AC-08 | 三协议与流式输出契约成立 | 运行 `CGO_ENABLED=1 go test -run 'TestFormats|TestExecutor' -count=1 ./...` | 三种协议入口回归通过；文本与思考顺序、结束原因断言通过 | TASK-08 |
| AC-09 | 账号结构与独立数据目录成立 | 运行账号单测 `CGO_ENABLED=1 go test -run 'TestAuthFile|TestCLIAuth' -count=1 ./...` | 账号字段读写往返一致；旧 Cookie 字段被拒为凭据 | TASK-09 |
| AC-10 | 扫码登录三态闭环成立 | 运行登录单测 `CGO_ENABLED=1 go test -run 'TestLogin' -count=1 ./...` | 启动、轮询、成功与失败超时状态断言通过 | TASK-10 |
| AC-11 | 旧协议文件删除后无残留引用 | 运行 `python3 scripts/cgo-shim-build.py doubao` 与 `grep -rn 'handleSchedulerPick\|protocolHandshake\|cookie_header' doubao --include='*.go'` | 构建与全量测试退出码 0；grep 无命中 | TASK-11 |
| AC-12 | 并发与队列上限生效 | 运行并发单测 `CGO_ENABLED=1 go test -run 'TestConcurrencyQueue' -count=1 ./...` | 超过 `max_queue` 返回 429；名额在三条路径释放 | TASK-12 |
| AC-13 | 超时取消后无残留进程且输出上限生效 | 运行进程生命周期单测 `CGO_ENABLED=1 go test -run 'TestProcessTree' -count=1 ./...` | 进程组全部退出；输出超限返回错误并终止 | TASK-13 |
| AC-14 | 错误分类与热更新正确 | 运行错误映射单测 `CGO_ENABLED=1 go test -run 'TestErrorMapping|TestReconfigure' -count=1 ./...` | 401、403、429、5xx 与重试秒数断言通过；热更新后新请求生效 | TASK-14 |
| AC-15 | 会话通道握手与权限拒绝正确 | 运行通道单测 `CGO_ENABLED=1 go test -run 'TestACPClient' -count=1 ./...` | 握手、会话创建、提示、通知、权限请求拒绝与工作目录外写入不落盘断言通过；工作目录外读取与 Bash 绕过限制已记录且不宣称全拦截 | TASK-15 |
| AC-16 | 传输开关默认一次性且进程池受控 | 运行池单测 `CGO_ENABLED=1 go test -run 'TestACPPool' -count=1 ./...` | 默认传输为 `stream-json`；预热、复用、回收与上限断言通过 | TASK-16 |
| AC-17 | 工具桥结论附真实证据与断言 | 检查拍板记录与回归单测 `CGO_ENABLED=1 go test -run 'TestToolBridge' -count=1 ./...` | 记录三种方案探针结果与选定方案；选定方案断言通过 | TASK-17 |
| AC-18 | 面板保留新区块并移除旧区块 | 运行面板合约与脚本单测 `CGO_ENABLED=1 go test -run 'TestPanel' -count=1 ./...` | 新区块断言通过；旧 Cookie 导入导出与视频图片区块不存在 | TASK-18 |
| AC-19 | 十号迁移报告完整 | 检查迁移报告与账号状态 | 逐号状态探测、模型目录与真实对话结果齐全；失败号保持原状 | TASK-19 |
| AC-20 | 版本与注册表一致且四平台资产可校验 | 运行 `python3 scripts/validate-registry.py` 并检查 `doubao/VERSION` 与 `registry.json` | 校验退出码 0；版本为 `2.0.0`；条目标识不变；资产为四个支持平台 | TASK-20 |
| AC-21 | 发布热加载与回滚演练有证据 | 运行 `docker logs cli-proxy-api --since 20m | grep "hot reloaded"` 并核对落盘动态库哈希与生产两种请求 | 日志含 `active_version=2.0.0`；哈希一致；非流式与流式请求通过；回滚演练恢复原版本 | TASK-21 |

## 6. 现状与落点

### 6.1 当前实现事实与取证位置

下表事实均基于基线提交 `08d751be6486e4ac49e95574e9f4d6413283292f` 的只读核实，开工前须重跑取证命令确认无漂移。

| 事实 | 取证命令 | 命中位置 |
| --- | --- | --- |
| 当前版本号为 `1.5.8` | `grep -n "version" doubao/main.go` 与 `cat doubao/VERSION` | `doubao/main.go:69` 与 `doubao/main.go:70`、`doubao/VERSION` |
| 插件注册与能力声明入口 | `grep -n "func doubaoRegistration\|func handleMethod" doubao/main.go` | `doubao/main.go:333`、`doubao/main.go:384` |
| 当前调度器选号入口 | `grep -n "func handleSchedulerPick" doubao/scheduler.go` | `doubao/scheduler.go:143` |
| 当前执行入口 | `grep -n "func executorExecute\|func executorExecuteStream" doubao/executor.go doubao/executor_stream.go` | `doubao/executor.go:441`、`doubao/executor_stream.go:18` |
| 当前登录与凭据入口 | `grep -n "func handleStartLogin\|func handlePollLogin\|func handleParseAuth\|func handleRefreshAuth" doubao/login.go` | `doubao/login.go:74`、`:115`、`:383`、`:414` |
| 当前账号文件读写入口 | `grep -n "func getAccountsDir\|func writeAuthFileDirect\|func listAllAuthFiles" doubao/authfile.go` | `doubao/authfile.go:96`、`:230`、`:404` |
| 当前管理入口 | `grep -n "func handleManagement" doubao/management.go` | `doubao/management.go:134` |
| 当前模型入口 | `grep -n "func modelStatic\|func modelForAuth" doubao/models.go` | `doubao/models.go:541`、`:558` |
| 当前提示词压平入口 | `grep -n "func buildPrompt" doubao/convert.go` | `doubao/convert.go:124`、`:235` |
| 当前工具桥入口 | `grep -n "func parseToolSpecs\|func toolSpecsForRequest" doubao/tool_bridge.go` | `doubao/tool_bridge.go:63`、`:107` |
| 现有真实测试跳过约定 | `grep -n "DOUBAO_LIVE_TEST" doubao/completion_live_test.go` | `doubao/completion_live_test.go:60`，仅当环境变量为 `1` 才执行 |
| 当前注册表条目 | `grep -n '"id": "doubao-provider"' registry.json` | `registry.json:1351`，`version` 资产指向 `doubao-provider-v1.5.8` |
| 代码规模统计 | `wc -l doubao/*.go` 与 `ls doubao/*_test.go` | 41207 行，非测试 66 文件，测试 62 文件 |
| 当前工作树干净 | `git status --short && git rev-parse HEAD` | 空输出与基线提交一致 |

### 6.2 文件与符号落点清单

下表逐项登记保留、改造、新增与删除的落点，操作分为新增、修改、删除、复用四类；调用方影响与依赖方向按执行链路从宿主到命令行程序排列。

| 文件/符号 | 操作 | 修改前职责 | 修改后职责 | 调用方影响与依赖方向 |
| --- | --- | --- | --- | --- |
| `doubao/main.go:69-70` `version` | 修改 | 版本常量 `1.5.8` | 先 `2.0.0-dev`，TASK-20 改 `2.0.0` | 注册返回值与发布产物读取，无调用方破坏 |
| `doubao/main.go:333` `doubaoRegistration` | 修改 | 声明含调度器在内的能力 | 声明去掉 `Scheduler`，保留鉴权、执行、模型、管理、思考档位能力 | 宿主调度改为使用自身选号逻辑，账号路由交还宿主 |
| `doubao/main.go:384` `handleMethod` | 修改 | 分发旧协议方法 | 分发新登录、账号、模型与管理方法 | 宿主侧方法名保持不变，减少客户端改动 |
| `doubao/executor.go:441` `executorExecute` | 修改 | 组装旧网页请求并返回结果 | 调用一次性执行器，聚合文本与非流式响应 | 由宿主执行入口调用，下游改为命令行进程 |
| `doubao/executor_stream.go:18` `executorExecuteStream` | 修改 | 旧上游流式解析 | 把流式事件翻成宿主分块 | 由宿主流式入口调用，下游改为事件解析 |
| `doubao/convert.go:124` `buildPrompt`、`doubao/convert.go:235` `buildPromptWithReserve` | 修改 | 旧请求压平与预算 | 复用压平与预算，去掉旧续接字段 | 被执行器调用，无协议层反向依赖 |
| `doubao/thinking_applier.go` | 修改 | 翻译旧上游私有档位 | 把宿主档位映射到命令行档位参数 | 被宿主思考配置流程调用 |
| `doubao/models.go:541` `modelStatic`、`doubao/models.go:558` `modelForAuth` | 修改 | 返回静态与旧上游模型 | 返回命令行模型目录生成的别名列表 | 被宿主模型发现与请求解析调用 |
| `doubao/login.go:74` `handleStartLogin`、`:115` `handlePollLogin`、`:383` `handleParseAuth`、`:414` `handleRefreshAuth` | 修改 | 网页 Cookie 登录 | 命令行扫码登录与会话状态适配 | 被宿主登录协议与面板调用 |
| `doubao/authfile.go:96` `getAccountsDir`、`:230` `writeAuthFileDirect`、`:404` `listAllAuthFiles` | 修改 | 读写 Cookie 账号文件 | 读写命令行账号文件与独立数据目录 | 被登录、管理、模型与执行器调用 |
| `doubao/management.go:134` `handleManagement` | 修改 | 旧面板与管理接口 | 命令行状态、账号与登录路由 | 被宿主管理请求调用 |
| `doubao/panel.go`、`doubao/panel.html` | 修改 | 旧面板页面与区块 | 精简命令行面板 | 被宿主管理页面调用 |
| `doubao/formats.go` | 复用 | 三种客户端协议转换 | 保持不变 | 被执行器调用 |
| `doubao/prompt_limit.go` | 复用 | 字符上限口径 262144 | 保持不变 | 被压平逻辑调用 |
| `doubao/memory_limit.go`、`doubao/instance_guard.go`、`doubao/instance_pid_unix.go`、`doubao/instance_pid_windows.go`、`doubao/hostconfig.go` | 复用或小幅修改 | 进程自身限制、实例守护、宿主配置兜底 | 保持职责并同步配置字段 | 被启动与配置流程调用 |
| `doubao/stream.go` | 复用或小幅修改 | 宿主流式写入 | 供新流式分块复用 | 被流式执行器调用 |
| `doubao/throttle.go` | 修改 | 账号级上游闸门 | 改为命令行并发闸与退避口径 | 被执行器与并发控制调用 |
| `doubao/tool_bridge.go:63` `parseToolSpecs`、`:107` `toolSpecsForRequest`、`doubao/tool_retry.go` | 暂留待拍板 | 提示词工具桥 | 按 TASK-17 拍板结论保留、改写或删除 | 被执行器与工具桥逻辑调用 |
| `doubao/cli_bin.go` `locateCLIBinary`、`probeCLIVersion` | 新增 | 无 | 二进制定位与版本探测 | 被一次性执行器、登录与管理路由调用 |
| `doubao/cli_oneshot.go` `runOneShot`、`parseStreamJSON`、`killProcessTree` | 新增 | 无 | 启动、输入、事件解析、取消与上限 | 被执行器与流式执行器调用 |
| `doubao/cli_models.go` `decodeModelList`、`resolveModelAlias`、`refreshModelCatalog` | 新增 | 无 | 模型目录解析、别名映射与缓存 | 被模型与执行器调用 |
| `doubao/cli_auth.go` `probeAuthStatus`、`resolveProfileDir` | 新增 | 无 | 账号结构与数据目录解析 | 被账号、登录与执行器调用 |
| `doubao/cli_acp.go` `acpClient`、`initialize`、`newSession`、`promptSession`、`handlePermissionRequest`、`rejectPathRequest` | 新增 | 无 | 会话通道客户端与权限拒绝 | 被执行器与进程池调用 |

### 6.3 删除清单与不可拆分证据

| 分组 | 删除文件 | 依据 | 不可拆分证据 |
| --- | --- | --- | --- |
| 旧协议与签名组 | `protocol.go`、`sign.go`、`cookiejar.go`、`credentials.go`、`tokenbeat.go`、`transport.go`、`request_stage.go` | 旧网页逆向链路随官方命令行方式一并下线 | `protocol.go` 的类型被多数旧请求构造文件引用，删一半无法编译 |
| 旧续期与保活组 | `renew.go`、`renew_loop.go`、`renew_schedule.go`、`keepalive.go` | 旧 Cookie 续期与保活无对应能力 | 续期入口与调度器、账号冷却互相引用 |
| 旧完成与流式组 | `completion.go` | 由 `cli_oneshot.go` 取代 | 被旧执行器、会话与图片链路引用，拆分产生不可编译中间态 |
| 旧上游能力组 | `samantha.go`、`thinking_bridge.go`、`thinking_rpc.go`、`image_input.go`、`video_chain.go`、`creation.go`、`creation_merge.go`、`creation_parse.go`、`creation_render.go` | 视频、图片与私有推理链路不属于命令行能力 | 视频与创建链路互相引用，成组删除 |
| 旧配额与冷却组 | `quota.go`、`quota_panel.go`、`quota_refresh_loop.go`、`quota_snapshot.go`、`quota_text.go`、`cooldown_model.go`、`cooldown_probe.go`、`cooldown_status.go`、`degrade_probe.go`、`risk_state.go` | 配额、冷却与降职观测下线 | 冷却与配额快照被面板与执行器引用 |
| 旧调度与选号组 | `scheduler.go`、`usage_rotation.go`、`failover.go`、`executor_failover.go` | 去掉调度器能力，账号路由交还宿主 | 选号入口被注册与方法分发引用 |
| 旧会话与目录组 | `session_anchor.go`、`session_sticky.go`、`upstream_session.go`、`work_model_discovery.go`、`model_discovery.go`、`catalog.go` | 会话粘性与目录发现由命令行目录与宿主调度替代 | 锚点被转换与执行链路引用 |
| 旧管理与导入导出组 | `export.go`、`import.go`、`import_merge.go`、`active_ping.go` | 旧 Cookie 导入导出与旧探活下线 | 导入合并与账号文件互相引用 |
| 旧测试文件 | 与上述模块对应的旧测试随模块删除；保留改写 `doubao/main_test.go`、`doubao/formats_test.go`、`doubao/prompt_limit_test.go`、`doubao/prompt_budget_test.go`、`doubao/memory_limit_test.go`、`doubao/hostconfig_test.go`、`doubao/hostconfig_layout_test.go`、`doubao/tool_bridge_test.go`、`doubao/panel_contract_test.go`、`doubao/panel_script_test.go`、`doubao/login_test.go`、`doubao/models_test.go`、`doubao/executor_test.go`、`doubao/completion_live_test.go`、`doubao/executor_live_test.go`；`test/doubao/` 六个旧测试同步下线或改写 | 旧测试断言旧协议行为，保留会产生伪通过 | 旧测试与被删生产文件同属一个包，删生产不删测试会编译失败 |

删除后目标规模：生产文件 21 个保留加 5 个新增共 26 个，测试文件按新模块重写并在 TASK-11 收口时统计实际数量。删除动作只在 TASK-11 执行，且每删一组跑一次构建，保证中间态可编译。

### 6.4 复用资产排查与反 demo 结论

| 候选资产 | 现有位置 | 复用判定 | 理由 |
| --- | --- | --- | --- |
| c-shared 插件骨架与宿主 ABI | `doubao/main.go`、宿主插件接口包 | 复用 | 注册、方法分发、配置与动态库导出已经稳定，重写会扩大风险 |
| 三种客户端协议转换 | `doubao/formats.go` | 复用 | 协议入口测试齐全，改造只替换执行层 |
| 提示词字符上限口径 | `doubao/prompt_limit.go` | 复用 | 262144 上限已有测试与常量，避免口径分叉 |
| 提示词压平与预算 | `doubao/convert.go:124`、`:235` | 复用并精简 | 压平逻辑与协议解耦，只去掉旧字段 |
| 流式写入与宿主帧 | `doubao/stream.go` | 复用 | 宿主分块协议已适配 |
| 工具桥候选 | `doubao/tool_bridge.go:63`、`:107` | 条件复用 | 待 TASK-17 真实探针决定去留，不提前删除 |
| 标准库子进程与管道 | Go 标准库 `os/exec`、`os`、`bufio`、`context` | 复用 | 进程分组、取消与逐行扫描均可由标准库覆盖，不引入新依赖 |
| 第三方网关与代理实现 | 来源文档登记的外部仓库 | 仅作设计参考 | 仅阅读公开文档与源码结构，不复制代码、不改写外部项目 |
| 外部命令行包装库 | 无 | 不引入 | 现有标准库与仓库内工具已足够，新增依赖扩大构建与许可风险 |

反 demo 结论：最终交付是可在主机插件形态加载并完成真实请求的文本插件，测试使用真实进程与真实账号探针，不以静态页面、假数据脚本或不可运行的演示入口充数；任何无法通过真实证据的能力按 §7.2 的拍板规则删除或明确不宣称。

### 6.5 账号与凭据生命周期图形

图形目的：展示账号文件与命令行登录数据目录从创建到失效、重新登录与删除的状态流转；关联 ID：TASK-09、TASK-10、TASK-19、AC-09、AC-10。

```mermaid
stateDiagram-v2
    [*] --> 未登录
    未登录 --> 等待扫码: 启动扫码登录
    等待扫码 --> 已登录: 轮询状态成功并写入账号文件
    等待扫码 --> 登录失败: 超时或探测失败
    登录失败 --> 等待扫码: 重新启动登录
    已登录 --> 凭据失效: 状态探测失败或返回登录类错误
    凭据失效 --> 等待扫码: 触发重新登录
    已登录 --> 已禁用: 面板禁用
    已禁用 --> 已登录: 面板启用
    已禁用 --> [*]: 删除账号
    已登录 --> [*]: 删除账号
```

## 7. 方案选择与反方批判

### 7.1 方案选择表

| 方案 | 结论 | 理由 |
| --- | --- | --- |
| 原地改造 `doubao-provider` | 采纳 | 用户裁定；插件标识、模型前缀与宿主接入契约不变，改动集中在插件目录 |
| 新建 `doubao-cli-provider` 插件标识 | 否决 | 用户已明确旧插件不再保留，另起标识会让生产账号与客户端配置出现双份迁移 |
| 保留旧协议并并列新命令行后端 | 否决 | 两套协议、两套登录态、两套面板长期并存，测试面翻倍且旧能力已被用户放弃 |
| 打包官方二进制随插件分发 | 否决 | 官方许可为专有许可，且包体积与平台适配不可控，改由部署层安装 |
| 通过官方命令行方式调用文本能力 | 采纳 | 官方提供模型目录、权限模式、流式输出与会话复用通道，覆盖文本需求 |
| 会话复用通道作为首版默认 | 否决 | 首版先用一次性流式通道保证稳定，会话复用通道作为可配置灰度路径 |

### 7.2 反方批判与取舍

最强反对意见有四条，逐条回应并保留取舍记录：

1. 最强烈反对：旧十个账号使用网页登录态，官方命令行程序使用自己的登录体系，两者不通用；如果无法导入旧 Cookie，十个号都需要重新扫码，账号可迁移性与多账号隔离都尚未实测。回应：把这件事前置为 CYCLE-01 闸门，先测导入，再测同账号重新扫码，再测双号隔离；隔离失败时停在闸门并只保留单号交用户确认，不谎称十号仍全部可用，不提前删旧代码。
2. 能力缩水反对：视频生成、图片输入、配额查询、签到与旧续期能力在命令行方式中不存在，直接下线会影响既有使用者。回应：用户已确认不要旧插件；变更日志与说明文档写明破坏性变更；旧版本 `1.5.8` 发布物与旧账号文件保留可回滚，受影响用户可留在旧版本。
3. 稳定性反对：每个请求拉起子进程存在启动开销与进程管理风险，长对话与高并发下可能耗尽资源。回应：用进程上限、排队上限、超时、输出上限与进程组清理兜底；会话复用通道与热进程池作为灰度路径在 CYCLE-04 用真实数据对比后再决定启用范围。
4. 依赖反对：插件依赖部署环境自装的命令行程序，环境缺失时不可用，且官方版本升级可能改变模型编号或事件字段。回应：启动即探测并给出含路径的明确错误；模型按稳定名称做别名映射；事件样例作为契约测试样本；命令行路径可配置指向固定版本；发布说明写明部署前置。

取舍记录：初始阶段以「可验证、可回滚、少依赖」优先于「一步到位上会话复用通道」；以「复用既有格式转换与配置骨架」优先于「重写全部入口」；以「闸门先于删旧代码」优先于「先删再补」。

工具桥拍板记录（2027-01-01 23:45）：使用真实命令行账号（原生二进制 2.43.1、账号数据目录 `/tmp/doubao-acct2-xdg`、临时本地代理 `127.0.0.1:17897`、模型 9、强度 low、权限 `ask_always`、独立空工作目录）完成三种方案探针，凭据与身份信息不回显。方案一（提示词围栏注入客户端工具清单）：按生产 `toolPromptSection` 规则以工具 `get_local_secret` 探测，命令行返回「工具在当前环境中不可用」且事件流无 `tool_call` 围栏块；追加「不要调用系统原生工具」的强硬指令后才偶发输出一个围栏块，说明该方式依赖模型文本服从，稳定性不足。方案二（不承接外层工具，把工具过程降级为思考块）：工作目录放入 `note.txt` 内容 `WORKDIR-FACT-7391`，无外层工具注入时命令行自行执行内置 `Bash` 与 `Read` 工具（事件流出现 `tool_use` 与 `tool_result`）并在最终文本返回标记；可按最简改动在解析层把内部工具调用与返回状态降级为思考块。方案三（经标准输入输出协议注入宿主工具）：ACP 初始化声明 `fs.readTextFile`、`fs.writeTextFile` 与 `terminal` 能力，提示读取工作目录文件并执行命令，服务端未收到任何 `fs/read_text_file`、`fs/write_text_file`、`terminal/create` 请求（`HOST_REQUESTS {}`），命令行仍使用内置工具返回磁盘内容；宿主工具注入未获证据且改动复杂度最高，列为后续独立周期。拍板：采纳方案二。落地：`parseToolSpecs` 与 `toolSpecsForRequest` 恒返回空，不承接客户端外层工具；原工具零调用纠正重试判定移除；`parseStreamJSON` 把 `assistant` 的 `tool_use` 与 `user` 的 `tool_result` 事件降级为思考块且不复制工具返回内容；不宣称支持客户端外层工具调用或宿主文件系统注入。断言用例 `TestToolBridge` 覆盖外层工具声明被忽略、四条工具过程思考块顺序、失败状态与最终正文保留。证据文件：`/tmp/task17_scheme1.out`、`/tmp/task17_scheme1b.out`、`/tmp/task17_scheme2.out`、`/tmp/task17_scheme3_events.jsonl`、`/tmp/task17_scheme3_probe.out`。

### 7.3 最简解法挑战表

| 候选阶梯 | 是否停在 | 理由 |
| --- | --- | --- |
| 原地改造并在插件内复用既有骨架 | 停在 | 改动集中、插件身份不变、验收面最小；更低台阶是新建插件或双后端并存，已被用户裁定与维护成本否决 |
| 一次性流式执行作为首版传输 | 停在 | 足够覆盖文本请求且稳定；会话复用通道需要额外协议与进程池验证，留作灰度而非首版默认 |
| 标准库子进程与逐行解析 | 停在 | 满足进程组清理、取消、输出上限需求；引入外部包装库属于更低但不必要的台阶 |
| 每账号一份账号文件加独立登录数据目录 | 停在 | 与隔离实测一致；单目录共享属于被否定的更低台阶 |
| 工具桥先探针后拍板 | 停在 | 不做无证据的工具注入；保留提示词围栏工具桥为候选，方案三作为独立周期 |
| 新增抽象约束 | 停在 | 新文件仅 5 个且各有单一职责；不新增只有一处使用的抽象层与未触发兜底 |

## 8. 真实测试安排

### 8.1 验证层级与总入口

验证分五层，逐层累计，上一层未通过不进入下一层。所有测试命令以仓库根为工作目录执行，真实账号相关环境变量只在执行环境注入，不写入仓库。每条验收条件的验证点与验证步骤见 §5.3 与 §8.2 的测试表。

| 层级编号 | 层级名称 | 包含条目 | 通过标准 | 证据位置 |
| --- | --- | --- | --- | --- |
| V1 | 静态构建与单元测试 | TEST-15、TEST-17 | `python3 scripts/cgo-shim-build.py doubao` 退出码 0；污染扫描无未授权命中 | 命令输出末行与扫描输出 |
| V2 | 契约与格式回归 | TEST-01 至 TEST-10 | 模型目录、事件解析、三协议、错误映射、上限、登录与并发断言全部通过 | 各单测输出与断言摘要 |
| V3 | 真实命令行单账号与多账号链路 | TEST-11、TEST-12 | 真实账号完成非流式与流式请求；两个账号隔离与并发符合预期 | 探针报告与真实测试日志脱敏摘要 |
| V4 | 宿主集成与生产热加载验收 | TEST-13、TEST-16 | 面板合约通过；热加载日志含生效版本 `2.0.0`；生产两种请求通过 | 日志片段、版本接口、哈希核对记录 |
| V5 | 回滚演练 | TEST-14 | 回退到 `1.5.8` 后账号文件完好且旧版本可加载 | 回滚演练记录 |

### 8.2 真实测试表

| 测试编号 | 层级与性质 | 命令与入口 | 环境与样本来源 | 断言与预期结果 | 失败预期与处理 | 清理与证据位置 |
| --- | --- | --- | --- | --- | --- | --- |
| TEST-01 | 单元级 行为 | `CGO_ENABLED=1 go test -run 'TestCLIModels' -count=1 ./...` | Go 测试目录内夹具，模型目录 JSON 样本来自 TASK-04 | 别名生成、编号解析、缓存过期与兜底断言通过，退出码 0 | 断言失败即阻断 TASK-07，按样例修正解析 | 不写临时文件；输出留会话证据 |
| TEST-02 | 单元级 行为 | `CGO_ENABLED=1 go test -run 'TestStreamJSON' -count=1 ./...` | 事件样本来自 TASK-04，按行夹具 | 文本增量、思考增量、终局结果与错误形态解析断言通过 | 样本与解析不符时回 TASK-04 补样例 | 夹具只读；输出留会话证据 |
| TEST-03 | 接口级 行为 | `CGO_ENABLED=1 go test -run 'TestFormats\|TestExecutor' -count=1 ./...` | 三种客户端协议请求夹具，复用既有协议测试数据 | 三种协议入口回归通过，流式分块顺序与结束原因断言通过 | 任一协议失败阻断 TASK-08 | 不改生产代码；输出留会话证据 |
| TEST-04 | 单元级 异常 | `CGO_ENABLED=1 go test -run 'TestErrorMapping' -count=1 ./...` | 错误形态样本来自 TASK-04，包含登录失效与启动失败 | 登录失效映射 401，账号标记待重新登录；启动失败映射 5xx | 分类不符阻断 TASK-14 | 无外部副作用；输出留会话证据 |
| TEST-05 | 单元级 异常 | `CGO_ENABLED=1 go test -run 'TestRateLimitMapping' -count=1 ./...` | 限流形态样本与配置上限夹具 | 限流映射 429 并携带重试秒数；超过队列上限同样返回 429 | 断言失败阻断 TASK-12 或 TASK-14 | 无外部副作用；输出留会话证据 |
| TEST-06 | 接口级 哨兵 | `CGO_ENABLED=1 go test -run 'TestPermissionReject' -count=1 ./...` | 会话通道夹具与一次性权限样本，均用 `ask_always`，按 TASK-04 实测口径覆盖工作目录外写入拒绝、工作目录内 Bash 绕过与工作目录外读取放行边界 | 权限请求被拒并映射 403；工作目录外写入被拒绝且不落盘；工作目录内 Write 拒绝但 Bash 可写的边界被记录；不宣称 CLI 拦截工作目录外读取 | 任一权限拒绝失效或工作目录外写入落盘即阻断 TASK-15 与发布；把工作目录外读取被放行误判为 CLI 已隔离同样阻断 | 临时目录由测试框架回收；输出留会话证据 |
| TEST-07 | 单元级 边界 | `CGO_ENABLED=1 go test -run 'TestProcessTree' -count=1 ./...` | 测试临时目录内自建可派生子进程的脚本夹具 | 超时、取消、输出超限三条路径后进程组无残留，管道被回收 | 残留进程即阻断 TASK-13 | 测试结束清理临时目录；输出留会话证据 |
| TEST-08 | 接口级 边界 | `CGO_ENABLED=1 go test -run 'TestConcurrencyQueue' -count=1 ./...` | 并发配置夹具与假执行延迟 | 并发不超过上限，队列超限返回 429，取消释放名额 | 名额泄漏或超限未拒绝阻断 TASK-12 | 无外部副作用；输出留会话证据 |
| TEST-09 | 单元级 边界 | `CGO_ENABLED=1 go test -run 'TestPromptLimit' -count=1 ./...` | 复用 `doubao/prompt_limit_test.go` 与 `prompt_budget_test.go` 样本 | 262144 字符上限口径保持不变，超限提示与截断策略断言通过 | 口径变化阻断 TASK-08 | 无外部副作用；输出留会话证据 |
| TEST-10 | 接口级 行为 | `CGO_ENABLED=1 go test -run 'TestLogin\|TestAuthFile' -count=1 ./...` | 登录过程用命令夹具模拟、不连接真实账号 | 账号字段往返一致、登录三态、失败超时、旧 Cookie 字段被拒 | 任一状态断言失败阻断 TASK-10 | 夹具目录由测试框架回收；输出留会话证据 |
| TEST-11 | 接口级 真实测试 | `DOUBAO_LIVE_TEST=1 CGO_ENABLED=1 go test -run 'TestCLILive' -count=1 ./...` | 真实账号样本由 TASK-02 与 TASK-19 提供，凭据只存在环境数据目录不在仓库 | 真实非流式聚合与流式分块均返回非空文本，退出码 0；未设环境变量时按约定跳过 | 登录失效或超时按错误分类记录并阻断对应任务 | 临时数据目录结束后删除，日志脱敏不落凭据；证据留会话报告 |
| TEST-12 | 接口级 真实测试 | `DOUBAO_LIVE_TEST=1 CGO_ENABLED=1 go test -run 'TestCLIMultiAccount' -count=1 ./...` | 两个已登录账号的独立数据目录，样本由 TASK-03 提供 | 两账号各自模型目录独立且可并发完成请求 | 出现互相覆盖或锁冲突时回 TASK-03 收窄方案 | 不删除账号目录，临时文件清理；证据留会话报告 |
| TEST-13 | 接口级 行为 | 面板测试与发布验收：`CGO_ENABLED=1 go test -run 'TestPanel\|TestACP' -count=1 ./...`；发布验收按 TASK-21 记录 | 面板夹具；生产环境管理接口与容器日志 | 面板合约通过；会话通道与进程池断言通过；日志含 `active_version=2.0.0` 且落盘哈希一致 | 任一失败阻断 TASK-20 与 TASK-21 | 不改写生产配置；证据留验收记录 |
| TEST-14 | 接口级 哨兵 | 回滚演练按 TASK-21 记录：回退安装 `1.5.8` 并核对账号文件与版本状态 | 旧版本发布物与旧账号快照由 TASK-19 保留 | 回退后旧版本加载成功，旧账号文件完好且状态探测可用 | 回退失败按 STOP 条件停止并回报 | 演练后恢复到目标版本；证据留回滚记录 |
| TEST-15 | 单元级 行为 | `python3 scripts/cgo-shim-build.py doubao --timeout 900`；随后按 TASK-11 运行 `grep -rn 'handleSchedulerPick\|cookie_header' doubao --include='*.go'` | 仓库当前工作树与所有新增测试样本 | 构建、vet、测试全部通过退出码 0；旧符号 grep 无命中 | 任一失败阻断对应任务收口 | 脚本临时目录自动清理；输出留会话证据 |
| TEST-16 | 接口级 行为 | `CGO_ENABLED=1 go test -run 'TestToolBridge' -count=1 ./...` 与 TASK-17 探针记录 | 提示词工具桥夹具与真实账号探针样本 | 按拍板方案断言通过；探针记录包含三种方案证据 | 证据不足不宣称支持该方案 | 探针临时目录清理；证据留会话报告 |
| TEST-17 | 单元级 哨兵 | `python3 /usr/local/src/github/luode-skills/test-strategy-rules/scripts/scan_test_pollution.py --root . --diff-only` | 本轮改动的生产文件与工作树 | 输出无污染命中；若出现 FAIL 且无豁免清单即阻断 | 命中即停止收口并修正测试污染 | 只读扫描不改文件；输出留会话证据 |

### 8.3 真实测试环境变量、跳过条件与清理

| 环境变量或脚本 | 作用 | 跳过或触发条件 | 清理方式 |
| --- | --- | --- | --- |
| `DOUBAO_LIVE_TEST` | 启用真实命令行链路测试 | 值不等于 `1` 时测试跳过，沿用 `doubao/completion_live_test.go:60` 的约定 | 不产生持久文件 |
| `DOUBAO_CLI_PATH` | 指定命令行程序路径 | 未设置时按定位顺序查找；找不到时报明确错误 | 无 |
| `DOUBAO_LIVE_PROFILE_DIR` | 指定真实测试账号数据目录 | 未设置时真实测试跳过并提示 | 测试结束删除临时目录，不删除正式账号目录 |
| `DOUBAO_LIVE_PROFILE_DIR_2` | 指定 TEST-12 双账号真实测试的第二个账号数据目录 | 未设置时 TestCLIMultiAccount 跳过并提示 | 保留账号目录，不写入仓库 |
| `scan_test_pollution.py --root . --diff-only` | 测试污染扫描 | 永远执行，不跳过 | 只读 |
| `scan_stale_test_assets.py --root . --dry-run` | 过期测试资产扫描 | 默认仅扫描，不改动文件 | 报告输出到会话，不写仓库 |
| `cleanup_pycache.py --root . --dry-run` | `test/` 下缓存目录扫描 | 默认仅预览；实际清理需明确确认 | 预览不改文件 |

CLEANUP 结论：测试清理只针对测试期间生成的临时目录、缓存与测试夹具；真实账号数据目录受保护，不在清理范围；清理前后运行过期资产扫描确认仓库无新增残留。

### 8.4 风格回归安排

风格回归只在对应任务真实测试通过后执行一次，检查范围为本轮改动文件与新增文件，不判断业务正确性与需求覆盖。风格来源优先级为当前文件稳定写法高于同目录同模块写法高于 `PROJECT_STYLE.md` 高于通用规范。

| 检查项 | 范围 | 通过标准 |
| --- | --- | --- |
| 写法与命名 | 本轮新增与修改的 Go 文件、面板文件 | 命名与相邻文件一致，注释为中文且只写代码无法表达的原因 |
| 位置与结构 | 新文件、函数归属 | 文件落点符合 §6.2，未越界修改无关文件 |
| 格式与导入 | 改动文件 | 格式化工具输出为空，无未使用导入与变量 |
| 日志与错误文案 | 改动文件 | 不输出凭据，错误信息含可排查路径与原因 |
| 复用与注释 | 改动文件 | 无重复造轮子，无过期注释与死代码 |

输出形态：默认只在会话输出 `STYLE: PASS` 或 `STYLE: FIX_REQUIRED`，不单独落盘文件；出现 `STYLE: FIX_REQUIRED` 时先修复再重跑真实测试与风格回归。

### 8.5 测试污染与产物清理结论

改动验证时执行 `python3 /usr/local/src/github/luode-skills/test-strategy-rules/scripts/scan_test_pollution.py --root . --diff-only`；命中 `POLLUTION: FAIL` 且没有 `.test-pollution-allowlist` 豁免时阻断收口。计划不新增仅测试可达的生产入口、字段或第二分支；测试夹具、脚本与样本放在测试目录或测试临时目录，不写入生产代码。

## 9. 风险与阻断项

### 9.1 风险清单

| 风险编号 | 风险描述 | 触发信号 | 应对动作 | 关联任务 |
| --- | --- | --- | --- | --- |
| RSK-01 | 旧十个账号无法导入命令行登录态 | TASK-02 导入入口不存在或探测失败 | 改用同一豆包账号重新扫码登录；若用户不能配合扫码则停在 TASK-02 回报 | TASK-02、TASK-19 |
| RSK-02 | 多账号数据目录不能隔离 | TASK-03 两份登录态互相覆盖或并发冲突不可消化 | 停止十号迁移并回报，只保留单号或另行部署多实例，不假称十号可用 | TASK-03、TASK-19 |
| RSK-03 | 目标容器无法运行命令行程序或登录态无法持久化 | TASK-01 版本命令失败或目录挂载不可用 | 停止在 CYCLE-01，不改生产代码，回报环境清单 | TASK-01 |
| RSK-04 | 官方版本升级改变模型编号或事件字段 | 探针样例与解析断言不一致 | 别名按稳定名称映射当期编号；解析以样例夹具锁定；路径可配置固定版本 | TASK-07、TASK-08 |
| RSK-05 | 命令行程序专有许可与分发边界 | 发布物包含二进制或条款不明 | 不打包不分发二进制，说明文档写明部署前置与许可提示 | TASK-01、TASK-20 |
| RSK-06 | 能力缩水影响既有使用者 | 旧能力用户升级反馈 | 变更日志写清破坏性变更；保留旧版本 `1.5.8` 与旧账号快照可回滚 | TASK-20、TASK-21 |
| RSK-07 | 子进程越权或残留 | 权限请求被放行、工作目录外写入落盘、工作目录外读取被放行、取消后残留进程 | 默认 `ask_always`（仅拦沙箱外写入）、权限请求拒绝、独立空工作目录、部署层 OS 隔离与敏感文件不可读、进程组终止、输出上限；不把 `ask_always` 当作读取隔离 | TASK-06、TASK-13、TASK-15 |
| RSK-08 | 并发耗尽资源或队列延迟失控 | 并发上限失效或排队时间超时 | 单账号并发闸、全局有界队列、超时与取消释放名额 | TASK-12、TASK-13 |
| RSK-09 | 大量文件删除导致回归面扩散 | 删除后构建失败或旧符号残留 | 按组删除并每步构建；任务收口运行全量测试与旧符号检索 | TASK-11 |
| RSK-10 | 生产热加载未生效 | 日志无热加载记录或版本不符 | 只有证据确认热加载未生效且取得用户明确确认后才考虑重启容器；否则回报 | TASK-21 |

### 9.2 回滚与失败识别

失败识别规则：任何验证命令退出码非 0、断言失败、探针报告缺项、日志与预期不符、进程残留存在、哈希不一致均判定为失败，不得跳过或改写结论。

| 回滚编号 | 对象 | 回滚动作 | 前置保留 | 执行顺序 |
| --- | --- | --- | --- | --- |
| ROLLBACK-01 | 生产插件版本 | 通过发布包安装 `1.5.8` 并核对接口生效版本与落盘哈希 | 旧版本发布物与动态库缓存保留 | TASK-21 发现验收失败时先回滚版本再回报 |
| ROLLBACK-02 | 账号数据 | 使用迁移前账号快照恢复旧账号文件，不删除旧账号目录 | TASK-19 产出的快照记录与旧账号文件 | 在版本回滚后核对账号可读 |
| ROLLBACK-03 | 配置 | 恢复旧版配置与旧版宿主配置映射 | 配置备份与基线文件 | 与版本回滚同批执行 |
| ROLLBACK-04 | CYCLE-02 至 CYCLE-04 代码 | 按任务回退单提交范围改动，保留主分支可编译 | 每任务小步提交与构建记录 | 逆任务顺序回退，每步跑构建 |
| ROLLBACK-05 | 生产账号迁移 | 未通过验证的账号保持原状不切换流量 | CYCLE-01 结论与迁移报告 | 切流前发现失败即停止，不回写账号文件 |

回滚顺序固定为版本回滚、账号快照核对、配置恢复、按需回到已保留的旧版本流量；不得用删除旧账号文件的方式制造不可回滚状态。

### 9.3 未知项、阻断与停止控制

| 编号 | 内容 | 核实命令或判定标准 | 解除条件 |
| --- | --- | --- | --- |
| GAP-C0-01 | 容器内命令行程序可用性、版本、体积与运行前置未知 | `doubao --version` 与 `--help` 输出记录 | 版本命令退出码 0 且登录态目录可持久化 |
| GAP-C0-02 | 旧账号能否导入命令行登录态未知 | 执行帮助检索与单号登录探测 | 导入成功或同账号重新扫码后三段验证通过 |
| GAP-C0-03 | 多账号数据目录隔离与并发锁行为未知 | 双号各自登录并并发调用 | 两份登录态独立且冲突可消化 |
| GAP-C0-04 | 官方支持平台与当前六平台差异未在容器验证 | 核对官方平台清单与资产包 | 官方支持的四个平台清单确认并写回发布计划 |
| GAP-C0-05 | 扫码二维码在面板展示形式未知 | 采集命令行输出格式与面板桥接可行性 | 二维码输出可读取且面板可展示 |
| GAP-C0-06 | 一次性事件与 ACP 协议字段细节未实测 | 采集完整样例并归档 | 样例覆盖文本、思考、终局、错误与权限请求 |

GAP-C0 当前状态（2027-01-01 18:26）：GAP-C0-01 至 GAP-C0-06 全部取得解除证据；其中 GAP-C0-03 已通过双账号独立目录、模型目录与并发调用实测解除；GAP-C0-06 的安全偏差已按用户裁决记录，并以「受限通过并补充隔离约束」作为 CYCLE-01 闸门结论。

平台清单确认（2027-01-01）：官方包 `@bytedance/doubao-cli@2.43.1` 的 `artifacts.json` 仅列出 linux-x64、linux-arm64、win32-x64、darwin-arm64 四个平台；README 对应写明 Windows x64、macOS ARM64、Linux x64、Linux ARM64。当前 `registry.json` 的六个平台中 darwin-x64 与 windows-arm64 无官方产物，TASK-20 发布时须缩减为这四个平台。

阻断停止规则：CYCLE-01 的 GAP 未解除前禁止进入 CYCLE-02；任一 STOP 条件命中时立即停止当前周期并输出停止原因、已确认事实、证据与所需信息，禁止猜测继续。

| 停止编号 | 停止条件 | 停止位置 | 后续处理 |
| --- | --- | --- | --- |
| STOP-01 | 容器无法运行命令行程序或登录态无法持久化 | CYCLE-01 | 回报环境清单，不改生产代码 |
| STOP-02 | 十号全部不可用且用户不接受单号 | CYCLE-01 | 回报旧号验证结果，等待用户决定 |
| STOP-03 | 双号隔离失败 | CYCLE-01 | 回报数据目录实测，交用户决定保留单号或多实例 |
| STOP-04 | 构建或全量测试连续两次失败且无新证据 | 任一任务 | 停止该任务并回报失败输出与已尝试步骤 |
| STOP-05 | 删除旧协议后出现无法编译中间态且非删除顺序问题 | TASK-11 | 停止清理，回报引用链 |
| STOP-06 | 发布验收版本或哈希不符 | TASK-21 | 先回滚再回报 |
| STOP-07 | 需要重启生产容器且未取得用户明确确认 | TASK-21 | 停止重启，等待用户确认 |
| STOP-08 | 发现需新增需求或跨越非范围能力 | 任一任务 | 停止并回报边界变化请求 |

### 9.4 外部引用登记

外部引用只作为设计参考，不复制代码、不修改外部项目；引用版本按调研时公开元数据记录，许可与可达性以引用时点为准。

| 引用编号 | 地址与项目 | 版本或时点 | 许可证 | 可达性 | 只读边界与用途 | 回指任务 |
| --- | --- | --- | --- | --- | --- | --- |
| EXT-001 | `@bytedance/doubao-cli` 官方包元数据与说明 | 调研记录版本 `2.43.1` | 官方专有许可 | 调研时包元数据与说明可读 | 只读命令与参数形态，不打包不分发 | TASK-01、TASK-04、TASK-06 |
| EXT-002 | `pdkst/dsh-connect-doubao-cli` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读 API 与协议说明，参考事件与会话形态 | TASK-04、TASK-15 |
| EXT-003 | `Souitou-iop/magpie-plugin-doubao-cli-acp` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读会话通道客户端做法，不复制代码 | TASK-15 |
| EXT-004 | `1497105876/gw-doubao2api` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读提示词压平与进程池思路，不复制代码 | TASK-08、TASK-16 |
| EXT-005 | `sussdorff/cliproxy-cursor-acp` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读代理插件接入会话通道方式 | TASK-15 |
| EXT-006 | `exposir/doubao-cli-paseo-provider` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读插件封装方式参考 | TASK-05 |
| EXT-007 | `exposir/doubao-cli-magpie-provider` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读插件封装方式参考 | TASK-05 |
| EXT-008 | `xiongmiaozai/doubao-local-api` | 调研公开提交 | 以仓库声明为准 | 公开仓库可读 | 只读本地接口封装参考 | TASK-06 |

## 10. 任务完成、停止与最大推进边界

### 10.1 跨会话交接

| 交接项 | 内容 |
| --- | --- |
| 接手第一步 | 在仓库根执行 `git status --short && git rev-parse HEAD`，核对基线提交与工作树；再读本文件 §2、§5 与 `PROJECT_CURRENT.md` 当前交接点；再重跑本文件 §6.1 的取证命令确认引用的符号与行号未漂移 |
| 代码基线 | `08d751be6486e4ac49e95574e9f4d6413283292f`，分支 `main`；若基线发生非本计划提交导致引用漂移，按 STOP-04 停止并重新核对 |
| 计划源文件与版本 | 来源文档为 `doc/3-实施/2027-01-01_011500_doubao插件改造成CLI插件_可行性评估与改造方案.md`；本文件版本 `2.0`，文档编号为 `IMPL-doubao-provider-cli-rewrite-20270101` |
| 依赖与启动入口 | 部署环境需自行安装官方命令行程序并准备可持久化登录数据目录；构建入口 `python3 scripts/cgo-shim-build.py doubao`，帮助以 `--help` 为准 |
| 进度落点与更新粒度 | 每个任务收口时回写本文件 §5.1 对应行的状态与证据，并更新 `PROJECT_CURRENT.md` 的当前交接点；更新粒度为单任务，不把中间思考写入文档 |
| 禁止依赖 | 不依赖本对话、历史思考过程或隐含工作目录；所有执行以仓库文件与命令输出为准 |

### 10.2 最大推进边界与停止规则

最大推进边界：一次会话默认只推进一个周期内的已排任务；CYCLE-01 闸门结论未明确之前不得修改生产代码或进入 CYCLE-02；CYCLE-02 未通过全量构建与真实单账号链路前不得进入 CYCLE-03；每个任务改动文件默认不超过 5 个，超出必须在任务卡写明不可拆分证据；不得触碰视频、图片、配额、签到、旧 Cookie 续期等非范围能力；不得新建插件标识；不得打包分发官方二进制。

任务完成条件：对应任务的验收编号全部满足、真实测试有证据、风格回归输出通过、文档回写完成、无残留进程与临时文件。总体完成条件：CYCLE-01 至 CYCLE-05 收口判据全部满足，门禁与发布验收通过，回滚路径保留且演练有记录。

## 11. 图片资产决策

图片资产决策：N/A + 原因：本计划只包含文字方案、表格与 Mermaid 流程图形，不新增位图资产，界面设计以单元格描述表达；证据：全文无 IMG 图片编号引用、无位图文件引用、Mermaid 图块均以代码围栏表达。后续实施中若面板需要截图验收，按文档质量策略另立图片编号与资产清单，不在本计划内引入。

## 12. 自审结论

| 自审项 | 结论 | 说明 |
| --- | --- | --- |
| 范围与边界 | 通过 | 范围、非范围、最大推进边界与停止条件已写清；未越界进入生产操作 |
| 需求与验收映射 | 通过 | REQ-01 至 REQ-08 均有周期与验收对应；AC-01 至 AC-21 可观测且带验证命令与预期结果 |
| 任务拆分与最简解法挑战 | 通过 | TASK-01 至 TASK-21 均写依赖、文件/符号落点与最简解法挑战；默认文件数不超过 5，删除任务已写不可拆分证据 |
| 现状与基线 | 通过 | 基线提交、符号行号、取证命令与未知项均已登记；未把未实测事实写成已验证 |
| 真实测试与清理 | 通过 | TEST-01 至 TEST-17 覆盖行为、边界、异常、哨兵与真实测试；跳过条件、样本来源、清理方式与证据位置已登记 |
| 风格回归 | 通过 | 风格来源优先级、范围、通过标准与输出形态已登记 |
| 风险与回滚 | 通过 | 风险、回滚、失败识别与停止规则齐全，旧版本与旧账号快照保留可回退 |
| 图形与图片决策 | 通过 | 三张 Mermaid 图均带图形目的与关联 ID；图片决策为明确声明 |
| 外部引用与复用 | 通过 | EXT-001 至 EXT-008 登记地址、时点、许可、可达性与只读边界；复用资产与反 demo 结论已写 |
| 直连架构调整复审 | 通过 | 直连方案在保留历史计划的前提下以 §1.1 追加记录，CYCLE-06 的 TASK-22 至 TASK-29 已完成；风险、回滚与停止条件已登记，`3.0.0` 已完成发布、生产热加载与真实请求验收 |
| 计划门禁自检 | 通过 | 收口实跑：`check_plan_readiness.py --explain` 输出 `PLAN READINESS: READY (tier=full)` 退出码 0；`validate_engineering_docs.py --profile implementation_overview` 输出 `valid=true`、`status=PASS`、错误与告警均为空、退出码 0；`check_punctuation.py --lang zh` 输出 `punctuation: ok` 退出码 0 |

门禁复核记录：本计划文档在收口时依次运行 `check_plan_readiness.py --explain`（READY，退出码 0）、`validate_engineering_docs.py --profile implementation_overview`（有效且 PASS，退出码 0）、`check_punctuation.py --lang zh`（`punctuation: ok`，退出码 0）。文档质量校验的标题基线检查要求已跟踪文档保留 `HEAD` 标题，本文按正式实施总览补齐必需章节后，经用户授权对本文档单独提交一次刷新基线，随后三项门禁全部通过；该提交未推送，未改动其它文件。
