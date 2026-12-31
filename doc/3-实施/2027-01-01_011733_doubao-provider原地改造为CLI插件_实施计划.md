# doubao-provider 原地改造为 CLI 插件 · 实施计划

- 计划编号：2027-01-01_011733
- 状态：计划成稿，**尚未进入编码**
- 用户裁定（2027-01-01 01:16）：**原地改当前 `doubao-provider`**，不新建插件 id；旧 `doubao-provider` 已不想要，但生产还有 10 个号，若 CLI 可用则继续用这些号
- 改造目标：`doubao/` 目录、registry id `doubao-provider` 原地换成基于官方 `@bytedance/doubao-cli` 的 CLI Provider，版本按破坏性升级走 `2.0.0`
- 参考：`doc/3-实施/2027-01-01_011500_doubao插件改造成CLI插件_可行性评估与改造方案.md`

## 0. 边界与硬原则

1. **插件身份不变**：目录仍是 `doubao/`，registry id 仍是 `doubao-provider`，模型前缀仍用 `doubao/`；生产客户端尽量少改。
2. **先过旧号闸门，再删旧代码**：现有 10 个号是网页/桌面 Cookie 账号（`doubao-*.json` 里的 `cookie_header` / `cookies`），CLI 默认用自己的 passport 扫码登录态，两者不通用。CYCLE-0 必须先验证这 10 个号如何继续用，闸门未过不进入删除旧代码/发布。
3. **旧协议层最终删除**：HTTP 逆向协议、Cookie 导入/续期、msToken 保温、视频两段式、图片上传、配额查询、会话锚点/降职观测等不保留；旧能力随 2.0.0 一并下线（用户已确认不要旧插件）。
4. **不打包官方二进制**：官方 CLI 由部署环境自行安装（专有许可，见可行性评估 §1），插件只负责定位并启动它。
5. **安全默认**：`--permission-mode ask_always`、ACP 权限请求一律拒绝、独立空工作目录、进程树终止、输出上限、并发/队列上限。

## 1. 10 个生产旧号如何“尽量继续用”

现状：生产 `doubao-provider` 的 10 个号来自网页/桌面 Cookie 登录态；官方 CLI 的登录态是 CLI passport 扫码体系，存在 `doubao_cli/doubao-cli-pc-login/...`，**不能假设直接读取或复用旧 Cookie**。

实施前置探针（CYCLE-0，按顺序尝试）：

1. **看 CLI 是否有导入旧 Cookie/会话的入口**：在容器里执行 `doubao --help`、`doubao auth --help`、`doubao login --help`，确认是否有 `--cookie` / `--session` / token 导入参数或环境变量；有则用 1 个旧号实测导入，跑通 `model list --json` 与一次真实对话。
2. **若无导入入口：用原账号重新扫码登录 CLI**：在面板走 `doubao login --qr=png`，拿同一个豆包账号（豆包 App / 飞书 App 扫码确认）重登，登录后 `auth status --verify`、`model list --json`、真实对话逐个验证。账号、额度、订阅都还是原来的号，只是换 CLI 登录态，不需要换号。前提是用户能配合扫 10 个号的码。
3. **多账号隔离验证**：用两个号分别设置独立数据目录（Linux 用 `XDG_DATA_HOME`/`HOME` 隔离，Windows 用 `LOCALAPPDATA`）各自 `doubao login`，验证能否同时存在、各自 `model list` 是否独立、能否并发调用。
   - 可用：10 个号逐个登录成 10 个 CLI profile，`doubao-provider` 每个号一份 CPA auth 文件，宿主调度器轮转。
   - 不可用（CLI 只认单登录态且不遵守数据目录环境变量）：只能单号运行，此时**停下来向用户确认**是只保留 1 个号，还是另行部署多实例；不得假装 10 个号还能全部用。
4. **判定记录**：把“10 个号中几个可继续用、用什么方式、扫码是否成功、模型目录是否正常、真实对话是否出字”写进 CYCLE-0 报告。

## 2. 分阶段计划

### CYCLE-0：环境与旧号闸门（不改生产代码）

- **运行时**：在生产/测试 CPA 容器里安装官方 CLI：
  - 优先 `npm install -g @bytedance/doubao-cli --foreground-scripts`（需 Node >= 18 + 访问 npm/CDN），或下载官方平台原生包解压到 `$XDG_DATA_HOME/doubao_cli/app/current/`；
  - 记录二进制体积、启动耗时、内存占用；验证能否不依赖 Node 直接执行原生二进制；
  - 确认登录态目录可挂持久卷（容器重建不丢登录态）。
- **协议探针**：
  - `doubao --version`
  - `doubao model list --json` 输出结构与字段
  - `doubao -C <workdir> -p - --model <id> --effort <level> --permission-mode ask_always --output-format stream-json` 逐行事件样例
  - `doubao acp serve` 握手、`session/new`、`session/prompt`、`session/update`、`request_permission`
  - 确认 `--permission-mode ask_always` 下本地工具请求会被拒绝、不会读写工作目录外文件
- **并发/隔离**：单进程多并发、多进程并发、进程锁冲突、取消/超时后进程树是否清理干净。
- **交付**：CYCLE-0 探针报告（环境、10 号可用性、数据目录隔离方式、并发上限、CLI 版本固定）。
- **停止条件**：容器跑不起 CLI、登录不了/二维码无法在面板展示、10 号全不可用且用户不接受、或 CLI 无法在 CPA 运行环境稳定运行 → 停下来回报，不改生产代码。

### CYCLE-1：原地最小文本插件（`doubao/` 骨架替换，版本 `2.0.0-dev`）

在 CYCLE-0 闸门通过后执行。按“先换能编译的骨架、再删旧协议文件”的顺序，保证每个任务都能 `go build` / `go vet` / `go test`。

**保留并改造**：
- `main.go`：c-shared ABI、方法分发、`PluginRegister/Reconfigure`；`Config` 与 `ConfigFields` 全部换成 CLI 字段；`version` 升到 `2.0.0`。
- `management.go` / `panel.html`：只保留管理路由骨架与轻量面板外壳（CYCLE-4 填 UI）。
- `formats.go`：复用 OpenAI / Claude / Responses 请求与响应格式翻译（三协议入口不变）。
- `prompt_limit.go`：保留 262,144 字符上限口径；`memory_limit.go`、`instance_guard.go` 按需保留。
- `tool_bridge.go`：先保留作提示词围栏工具桥候选，CYCLE-3 用真实 CLI 验证后决定去留。
- `thinking_applier.go` 的宿主档位解析思路：改为映射 CLI `--effort`，不保留旧上游档位字段。

**新增**：
- `cli_bin.go`：定位 `doubao` 二进制（配置 `cli_path` → `$XDG_DATA_HOME/doubao_cli/app/current/doubao` / `~/.local/share/...` / Windows `%LOCALAPPDATA%...` / `PATH`）；找不到返回清晰错误。
- `cli_oneshot.go`：启动 `doubao -C <空workdir> -p - --model <id> --effort <lv> --permission-mode ask_always --output-format stream-json`；提示词 stdin 写入；逐行解析 `system/stream_event/assistant/user/result`；文本增量与 `thinking_delta` 回调；超时/取消时杀进程树；stdout 字节上限。
- `cli_models.go`：`doubao model list --json` 解析 `result.models[]`（`id/name/is_default/efforts/default_effort`）；按账号缓存（默认 300 秒）+ 上次成功兜底；对外生成 `doubao/<alias>`，调用时按稳定 `name` 解析当前带日期后缀的 `id`。
- `cli_auth.go` / `authfile.go` 改造：CLI 账号文件结构与磁盘落点（`type`、`auth_id`、`label`、`user_id`、`profile_dir`、`disabled`、`updated_at`）；每账号一个独立数据目录；`auth.parse` / `auth.refresh` 适配；旧 `cookie_header` 字段不再作为凭据。
- `login.go` 改造：`auth.login.start` 返回二维码登录桥页或面板二维码；启动 `doubao login --qr=png`（按账号数据目录隔离），读取 `QR_IMAGE=...` 展示；轮询 `auth status --verify` 成功后回传 auth；`auth.login.poll` 保持宿主三态协议。
- `executor.go` / `executor_stream.go` 改造：`decodeExecutorRequest` 不再解析旧续接点/锚点/上游会话；`buildPrompt` 复用现有 messages 压平逻辑（参考 `gw-doubao2api/lib/prompt.js` 的中性铺开）；流式把 CLI 事件翻成 `pluginapi.ExecutorStreamChunk`；非流式聚合最终文本；`result.is_error/errors/退出码` 映射 `pluginapi.Error`（401 登录失效、403 权限、429 限流、5xx 运行失败）；usage 先沿用估算并在 `result` 有真实 usage 时透传。
- `config.go`（或在 `main.go`）：`cli_path`、`cli_workdir`、`permission_mode`（默认 `ask_always`）、`default_effort`、`max_processes`、`warm_processes`、`idle_timeout_minutes`、`max_queue`、`timeout_seconds`、`stream_timeout_seconds`、`model_cache_seconds`、`max_output_bytes`。

**删除（在 CYCLE-1 末或 CYCLE-4 统一清理，最终不留死代码）**：
`protocol.go`、`sign.go`、`cookiejar.go`、`credentials.go`、`renew*.go`、`renew_schedule.go`、`keepalive.go`、`completion.go`、`stream.go`、`convert.go` 中的旧扩展、`samantha.go`、`thinking_rpc.go`、`thinking_bridge.go`、`image_input.go`、`video_chain.go`、`creation*.go`、`quota*.go`、`cooldown_model.go`、`cooldown_probe.go`、`cooldown_status.go`、`degrade_probe.go`、`session_anchor.go`、`upstream_session.go`、`work_model_discovery.go`、`model_discovery.go`、`catalog.go`、`active_ping.go` 中旧上游校验、`failover.go`、`executor_failover.go`、`risk_state.go`、`risk_envelope_test.go` 等及其测试。

**能力声明调整**：
- 保留 `AuthProvider` / `Executor` / `ModelProvider` / `ManagementAPI` / `ThinkingApplier`（若 effort 需要宿主思考档位）。
- **去掉 `Scheduler`**：每份 CPA auth 文件即一个 CLI 账号，账号路由/冷却/失败换号交还宿主调度器（与 lobster 等插件同模式），不再维护自定义 `scheduler.pick` 与账号负载表。
- 模型能力只保留文本对话；`doubao/video`、`doubao/image` 移除并在 README/CHANGELOG 明确破坏性变更。

**交付标准**：`go build` / `go vet` / `go test ./...` 全绿；至少一条真实 CLI 账号完成非流式 + 流式真实请求；三种客户端格式入口回归通过；旧协议文件清理后无死代码、无未用符号。

### CYCLE-2：并发、超时与失败语义

- 单账号并发闸 + 全局队列：超出 `max_queue` 返回 429；请求取消/超时/输出超限时杀 CLI 进程树（`Setpgid` + `SIGTERM`→`SIGKILL`）。
- 错误分类：登录失效（`auth status --verify` 失败/`result` 登录类错误）→ 401 凭据级错误；限流/容量 → 429 带 `RetryAfterSeconds`；权限拒绝 → 403；启动失败/超时 → 5xx。
- 宿主换号：账号被 401 后由宿主凭据级错误处理；插件不自己维护冷却表（或只在管理态展示）。
- 配置热更新：`Reconfigure` 后新请求即时生效，进程池按需缩容。
- 交付：并发/取消/超时/429 用例与真实压测记录。

### CYCLE-3：ACP 通道、进程池与工具桥拍板

- 新增 `cli_acp.go`：`doubao acp serve` stdio JSON-RPC 客户端：
  - `initialize` → `session/new {cwd, mcpServers}` → `session/prompt`；处理 `session/update` 通知、`session/request_permission`（默认 `reject_once`）、`fs/*`（默认拒绝或限制在工作目录内）；
  - 热进程池：`max_processes` 上限、`warm_processes` 预热、`idle_timeout_minutes` 回收；每请求结束 `session/new` 复位或按会话键复用（实测后决定）。
  - 先做可配置后端开关 `cli_transport: stream-json | acp`，默认先 `stream-json`（稳定），ACP 灰度。
- **工具桥拍板**（必须实测后再定）：
  - 方案 ①：复用旧 `tool_bridge.go` 的提示词围栏协议，把客户端 `tools` 注入提示词并解析 `tool_call` 围栏块 → 保持现有 Codex/Claude 客户端工具调用体验；需验证 CLI 自带 agent 不会抢做本地工具（`ask_always` 拒绝审批）。
  - 方案 ②：不做外层工具，返回明确错误/忽略工具清单，读取工具过程作为思考块（最稳但改变客户端行为）。
  - 方案 ③（后期独立周期）：ACP + stdio MCP Server 注入宿主工具（参考 `dsh-connect` 的 `acp-native-runner`），复杂度高，不塞进 2.0.0 首版。
- 交付：ACP 池单测 + 真实 ACP 调用；工具桥方案在文档中拍板并固定断言；未能通过真实测试的方案不得写入 README 作已支持能力。

### CYCLE-4：面板、10 号迁移、删旧码与 2.0.0 发布

- **面板（`panel.html` 轻量化）**：
  - 总览：CLI 安装状态/版本/二进制路径、当前登录账号状态、模型数量；
  - 账号卡：账号标签/user_id、登录状态（有效/过期/未登录）、启用/禁用、删除、测试；
  - 操作：扫码登录（展示二维码 + 轮询结果）、退出登录、刷新模型目录、单账号真实测试；
  - 删除：Cookie 导入/导出、书签授权页、额度/积分、视频/图片设置、签到、保活/续期设置等旧 UI。
- **10 个旧号迁移**（按 CYCLE-0 结论执行）：
  1. 涉及迁移前产出旧账号快照（只做记录，不删除不改写）；
  2. 逐号在面板扫码登录同一豆包账号，验证 `auth status --verify`、`model list --json`、真实对话；
  3. 记录成功/失败账号清单，失败号保留原状可回退；
  4. 全部（或用户确认接受的数量）迁完后，切生产流量。
- **清理与文档**：
  - 删除 CYCLE-1 列出的旧文件与对应旧测试；新增 CLI 测试目录覆盖（模型目录解析、事件解析、错误映射、登录态、并发、进程树清理、三协议格式）；
  - 更新 `doubao/VERSION` 与 `main.go` 的 `version` 为 `2.0.0`；`CHANGELOG.md` 写清 2.0.0 破坏性变更：删除旧网页/桌面逆向链路与视频/图片/配额等能力、改走官方 CLI、需部署层安装 CLI、平台缩为官方 CLI 支持的 4 平台；
  - `registry.json`：`id` 仍 `doubao-provider`，`version=2.0.0`，`description`/`tags` 更新为 CLI provider，`artifacts` 只保留可支持平台（生产 linux amd64 优先）；
  - `README.md` 若提到 `doubao-provider` 的能力描述同步更新（README 目前只展开六插件，可只在评估/CHANGELOG 说明）。
- **发布与验收**（沿用项目 release 规则）：
  - 本地 `python scripts/cgo-shim-build.py doubao` 全绿；`test/` 新增用例通过；哨兵验证（如错误码映射、事件解析、登录失效）通过；
  - commit → push → CI/release 产物校验 → `publish-assets.py` 更新 registry → 生产 `plugin-store install` 热重载；
  - 生产验证：先开 1 个 CLI 账号测 `/v1/chat/completions` 非流式+流式，再逐步切其余可用账号；确认 `installed_version=2.0.0`、`enabled/effective_enabled=true`；
  - **回滚**：保留旧 1.5.8 的 Release 与本地 `.so` 路径，必要时 `plugin-store install?version=1.5.8` 回退；旧账号 Cookie 文件不删除，回退后仍可用。

## 3. 验证计划（最低覆盖）

| 项 | 方式 |
|---|---|
| CLI 二进制/登录/模型目录/对话（前置） | CYCLE-0 生产/测试容器实测，样例事件与 JSON 落报告 |
| 旧 10 号可用性 | CYCLE-0 先 1 个号（导入或扫码重登）跑通，再验证 2 号隔离，最后批量 10 号 |
| 非流式/流式 | 真实 `doubao -p - stream-json` 与宿主 `/v1/chat/completions`，核对 `reasoning`/`content` 顺序与 `finish_reason` |
| 三协议入口 | OpenAI / Claude / Responses 各至少 1 条回归请求，复用旧 `formats.go` 测试 |
| 错误映射 | 登录失效 → 401、限流 → 429、权限拒绝 → 403、启停失败 → 5xx 单测 + 真实样本 |
| 进程生命周期 | 客户端断开/超时/输出超限时无残留 CLI 进程（`pgrep` 检查） |
| 并发/队列 | `max_processes`、`max_queue` 边界并发测试，超限返回 429 |
| 安全 | `--permission-mode ask_always`；ACP 权限请求被拒；工作目录外文件不被读写；无 `always_allow` 默认 |
| 回归/发布 | `cgo-shim-build.py doubao` 全绿；registry 校验；生产热重载与真实请求；旧 1.5.8 回滚路径可用 |

## 4. 主要风险与应对

| 风险 | 应对 |
|---|---|
| 旧 10 号不能直接导入 CLI | CYCLE-0 先实测；不行就用相同账号重新扫码登录（额度不换号），并测试多账号目录隔离；隔离失败则停下向用户确认只保留单号 |
| CPA 容器没有 CLI 运行时/无法持久化登录态 | 部署层安装到镜像或挂持久卷；插件只做二进制定位与状态探测；CYCLE-0 不通不写生产代码 |
| CLI 版本升级改模型 id/协议 | 按稳定 `name` 映射当期 `id`；记录探测到的 CLI 版本；配置 `cli_path` 指向固定版本；CI 加真实探针 |
| 官方 CLI 专有许可/条款 | 不打包二进制、不随插件分发；README 说明需用户自行安装并接受 `doubao.com/legal/terms` |
| 能力缩水（视频/图片/配额等） | 用户已确认旧 `doubao-provider` 不要；2.0.0 文档写清破坏性变更；旧 1.5.8 可回滚 |
| 平台缩表（无 win-arm64/darwin-x64） | registry 只发布 CLI 支持的 4 平台；受影响平台用户留在 1.5.8 |
| 本地 Agent 工具越权 | 默认 `ask_always` + 拒绝审批 + 空隔离工作目录 + 进程树/输出上限；不开放 `always_allow` 给公网 |
| 并发/进程锁冲突 | 单账号串行闸、全局队列、池上限；CYCLE-0 实测冲突行为后再定默认值 |
| 重大删除导致回归面大 | 分 CYCLE 提交，旧文件未清理前保持 `go build` 通过；清理后再跑全量测试；保留旧 Release 供回滚 |

## 5. 执行入口与前置门禁

- **本轮只落计划，不改 `doubao/` 代码、不改 registry、不提交发布代码、不触碰生产容器**。
- 开工许可：用户确认本计划后，从 **CYCLE-0** 开始；CYCLE-0 报告通过即进入 CYCLE-1 原地编码。
- 若 CYCLE-0 发现 10 号全部不可用且无法用原号重新扫码、或 CLI 无法在 CPA 生产容器运行，则暂停并回报，不删除旧插件。
