# workbuddy-ai-provider 全量失败（上游 11128 unapproved channel）根因诊断

## 入口

- **现象**：经 CPA 转发的 `workbuddy-ai-provider` / `deepseek-v4.1-flash` 请求**全部失败**，用量看板该来源 100% 标红（2026-12-17 01:10~01:29 共 21 次请求，全部 `failed=true`）。
- **影响范围**：该插件承载的全部 Codex 流量；同插件的 CN 版 `workbuddy-provider`、其它 provider 均正常，不受影响。
- **出现环境**：生产 45.207.222.65（`cpa-server`），容器 `cli-proxy-api`，插件 `workbuddy-ai-provider` 1.0.1（2026-12-16 20:56 加载）。
- **触发条件**：请求体首个（或任意一条）消息的 `role` 为 `developer`。
- **期望结果**：Codex 请求正常推理。**实际结果**：上游 400 / 11128，请求全败。
- **修复状态**：**已关闭**（2026-12-17 02:41 发布 1.0.2 并生产热重载验证通过，详见「发布后验证」）。

## 复现

### 最小复现（生产一手，真实凭据）

前置条件：生产 `workbuddyai-3fc6f2d8-e27e-47ae-83c5-14cdb4480924.json`（nickname=luode0322，domain=www.workbuddy.ai）；直接 `POST https://www.workbuddy.ai/v2/chat/completions`，请求头按插件 `backendHeaders` 复刻。

| 编号 | 请求体 messages | 结果 |
|---|---|---|
| A | `system` + `user` | **200** |
| B | `user` only（无 system） | 400 / 11128（文案 `first message is not system prompt`） |
| C | `developer` + `user` | **400 / 11128（unapproved channel）** |
| D | `system` + `developer` + `user` | **400 / 11128** |
| E | `developer`（空 content）+ `user` | **400 / 11128** |
| F | `developer` → 改写为 `system` + `user` | **200** |
| G | `system` + `user` + `assistant` 多轮 | 200 |
| H | `system` + `user`（content 为多模态数组） | 200 |
| I | `system` + `user` + `tools` + `tool_choice` | 200 |
| J | `system` + `user` + 超长上下文 / 超长 system | 200 |

**稳定性**：稳定复现（条件复现——仅当请求体含 `role=developer` 时必现，100% 命中）。

### 快速反馈回路

面板「测试」按钮**不能**作为复现手段：它走插件内部直连路径（`sendActivePingWorkbuddy`），请求体只有 `system` + `user`，恒 200。真实流量走宿主 executor 路径，宿主把客户端的 messages 原样透传，`developer` 被保留 → 必败。这解释了「面板测试成功但实际全败」的表象矛盾。

## 根因定位

### 生产日志原文

```
[2026/12/17 01:10:19] [workbuddy-ai] channel-level block (11128 unapproved channel): auth=workbuddyai-3fc6f2d8-e27e-47ae-83c5-14cdb4480924.json model=deepseek-v4.1-flash
[2026/12/17 01:10:19] [warn ] [conductor_execution.go:3574] upstream execution failed: provider=workbuddy-ai-provider model=deepseek-v4.1-flash auth_file=workbuddyai-3fc6f2d8-...json duration=860ms err=upstream 400: {"code":11128,"msg":"Illegal API invocation from an unapproved channel",...}
```

### 逐步排除

1. **账号被封？** 否。面板测试用**同一账号同一凭据**直连上游返回 200；且上游拒的文案是「角色/渠道」而非「账号无效」。
2. **请求头 / 域名 / 并发？** 否。复刻实验用与插件完全相同的请求头（含 `X-Conversation-*` 追踪头），带 `system` 恒 200。
3. **模型 / 额度？** 否。`deepseek-v4.1-flash` 与 `deepseek-v4.1-flash-sg` 均 200；`hy4dstd` 报的是 11102（模型不存在）、`gpt-6.3-astra` 报的是「not allowed for user type」，属另一类错误，与本次无关。
4. **消息角色？** **是。** 二分证据见上表：唯一变量是 `role`，`developer` 必败、改写为 `system` 必成。

### 根因

上游 www.workbuddy.ai 在**角色层**拒绝 `role=developer`，直接返回 400 / 11128「Illegal API invocation from an unapproved channel」，与账号、域名、请求头、内容、并发均无关。

Codex 客户端的请求体首个消息即为 `role=developer`（身份行 + Memory 段），宿主转成 messages 后角色原样保留，因此该插件承载的 Codex 流量 100% 命中该拒绝条件。

**代码层缺口**：CN 版 `workbuddy/role_normalize.go` 已有「developer → system」归一化（2026-12-04 生产实测后加入），国际版 `workbuddy-ai` **没有对应实现**——`workbuddy-ai/payload.go` 的 `prepareUpstreamBody` 依次做 forceStream / normalizeTools / rewriteSystem / ensureSystemMessage / rewriteModel / normalizeMaxTokens，**独缺角色归一化**。这是两个同族插件的行为不一致，不是上游新变化。

> 补充判据：`developer` 被上游拒绝时**内容无关**（空 content 也 400），因此内容风控（关键词中和）根本没有机会介入——这解释了此前按内容做的全部消融都无效。

## 修复建议

### 主方案（已实施）

对齐 CN 版实现，在国际版出站前把 `developer` 归一化为 `system`：

- 新增 `workbuddy-ai/role_normalize.go`：`normalizeDeveloperRoleInPlace`，只改 `role` 一个字段，content / tool_calls / name 原样保留，角色比较大小写不敏感；
- 接入 `workbuddy-ai/payload.go` 的 `prepareUpstreamBody` 第 3 步——这是**唯一出站入口**，覆盖 executor（`main.go:661`）、换号重试（`main.go:689`/`:745`）、stream（`main.go:806`）、面板探活（`active_ping.go:178`）全部路径。

### 风险与语义

- **语义等价**：OpenAI 规范中 developer 本就是 system 的别名（2024-12 规范），归一化不改变请求语义；上游日后放宽角色限制时该改写仍是等价变换。
- **无副作用**：只动 role 字段，不触碰 content / tool_calls，不影响工具调用配对（已用测试锁定）。
- **同类不复现**：所有出站路径共用同一入口，单点修复即全覆盖；无其它路径可发出 `developer`。
- **未采用**「按错误文案特判」或「吞错误兜底」：那是外围绕过，不消除根因。

## 修复验证

### 代码级

- `python scripts/cgo-shim-build.py workbuddy-ai`：build / vet / test **全绿**。
- 新增 `workbuddy-ai/role_normalize_test.go` 六类断言：基础改写、多条 developer（Codex 身份行+Memory 段形态）、大小写漂移、tool_calls 保留、无 developer 时不改写、出站入口端到端。
- **反证**：临时把归一化赋值改为空操作后 `go test` **必失败**，恢复后全绿——证明测试确实覆盖该行为。

### 生产一手对照（同一凭据、同一 endpoint、同一模型）

| 请求体 | 结果 |
|---|---|
| `developer` 身份行 + `developer` Memory 段 + `user`（修复前形态） | **400 / 11128 unapproved channel** |
| 同上，developer → system（修复后形态） | **200** |

### 发布后验证（已完成，2026-12-17 02:41）

发布 1.0.2 → CI → assets → registry → 生产 `plugin-store install` 热重载，实际证据：

| 验证项 | 证据 |
|---|---|
| CI | run `49868805725`，19 个 Test 全 success，Release job success，release `workbuddy-ai-provider-v1.0.2` 已产出资产 |
| 资产校验 | 本地 `download-release-assets.py` 下载后 `ALL CHECKSUMS OK`（4 平台，checksums.txt 逐条 OK） |
| registry 远端 | raw URL 复查为 `version=1.0.2`，4 平台资产 size 与 sha256 全部一致，无 1.0.1 残留 URL |
| 热重载 | `plugin hot reloaded plugin_id=workbuddy-ai-provider active_version=1.0.2 retired_version=1.0.1` |
| 落盘二进制 | 生产 `workbuddy-ai-provider-v1.0.2.so` sha256 `332e9fe1e298758d49226d6fc112d1f6d202fc25fca1a78c4cf567b2c722e560`（8316384 字节），与本地 release zip 内 `.so` **完全一致**（1.0.1 为 `dcae6e87...`，确认非旧二进制改名） |
| 真实流量 | 以 `role=developer` 打生产入口 `/v1/chat/completions` → **HTTP 200**，流式正常返回 `PONG` |
| 用量看板 | `token-usage-tracker` 记录 `provider=workbuddy-ai-provider ... failed=false`（修复前同形态为 `failed=true`） |
| 错误计数 | install 时点之后 `docker logs` 中 `11128` 命中 **0** 次（修复前 24 小时内 52 次） |
| 启用态 | install 前后均为 `registered=true enabled=true effective_enabled=true`，路径切到 `...-v1.0.2.so`，**未被 install 意外激活或停用** |
| 容器 | `RestartCount=0`，`StartedAt=2026-12-14T17:39:46Z` 未变——**全程未重启**，走热重载路径 |

### 平台覆盖说明

- 本次 CI 首轮 `darwin/amd64` 作业被 GitHub 取消，标注为 `The job was not acquired by Runner of type hosted even after multiple attempts`；`darwin/arm64` 为 `The configuration 'macos-14-arm64-us-default' is not supported`。**这是 GitHub macOS runner 池的供给问题，不是本次代码问题**——历史上 doubao 1.5.6 等多次发布同样缺该平台。
- 首轮 dispatch 又因**漏传 `allow_partial=true`** 导致 `Release` job 被 skip、零资产（`darwin/arm64` 被取消 → `build != success`）。补传该参数重跑后 Release job 成功产出资产。
- `darwin/amd64` 单独 `gh run rerun --job` 后于 2026-12-17 02:46 构建成功，release 补齐该平台资产；registry 已增量回填，最终 **5 平台**（linux_amd64 / linux_arm64 / windows_amd64 / windows_arm64 / darwin_amd64）。
- `darwin/arm64` 仍缺：该 runner 标签在当前 GitHub 池中不受支持，属长期既有状态（1.0.1 亦无此平台），不影响本次故障修复。
- **对本次故障修复无影响**：生产宿主运行在 linux/amd64，修复所需的 `linux_amd64` 资产已就位且已验证生效。

### 未覆盖说明

- 面板「测试」成功**不能**作为修复证据（请求体形态不同）；唯一有效证据是真实流量在看板转 `failed=false`。
- 本插件当前仅 1 个账号（`luode0322`），无法验证多账号换号场景的归一化覆盖（换号路径复用同一入口，代码层面已保证）。

### 复盘

- **什么能阻止这个 Bug**：同族插件的能力对齐检查。CN 版与国际版共享同一上游家族却各自实现 payload 改写，缺口只在一侧时必然出现「一个能用一个全败」的非对称故障。
- **架构后续项**：workbuddy-ai 与 workbuddy 的 `payload.go` 已是两份近似实现（角色归一化、system 注入、模型改写等逻辑重叠），后续可考虑把「出站请求改写」抽成共享包，让同族插件行为强制一致。
- **本次不做的重构**：共享包抽取会牵动 4+ 插件的发布节奏，超出本次 Bug 修复范围，按「最小改动 + 完整验证」原则仅对齐缺失能力。
