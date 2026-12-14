# Changelog

本文件只记录 `opencode-provider` 插件的行为变更。版本号以 `opencode/VERSION` 为准，
发布 tag 形如 `opencode-provider-v<version>`。

## 1.0.16 — 2026-12-14（流式收尾顺序修正：消除 HTTP 499 误报）

用量看板里 opencode-provider 大面积显示「失败 / HTTP 499」，但客户端侧与上游侧都判定请求成功。
根因不在上游，而是插件流式收尾的顺序：用量快照落盘被排在了关闭下游流之前。

### 修复 - 先关下游流，再落盘用量

- **顺序**：原实现是 `commitUsage(...)` → `host.stream.close`；现改为
  `host.stream.close` → `commitUsage(...)`（`executor_stream.go`）。
- **为什么**：客户端收到终止帧后立刻关闭连接，会取消宿主的请求上下文。若终止帧与
  关闭之间还有耗时工作，关闭动作就落进「上下文已取消」的窗口，宿主因此把一个
  已经成功完成的请求记成失败（HTTP 499）。用量快照要序列化全部近期事件并重写文件，
  实测耗时几十毫秒，正好把这个窗口撑开。
- **不改判定逻辑**：宿主与客户端的成功/失败判定口径都没动，只调整插件侧的收尾次序。
- **不做宽泛兜底**：没有采用「忽略所有 downstream closed 错误」的做法，避免掩盖真正的
  流中断。

### 新增 - 收尾顺序回归测试

- `executor_stream_test.go` 固定住可观察契约：下游关闭到达宿主时，本请求的 usage 事件
  **尚未**落库；流结束后**恰好**记录一条 usage 事件。
- 变异验证：把顺序调回旧写法后该用例立即失败（`usage was committed before the
  downstream close`），恢复修复后重新全绿。

### 验证

- `go build ./...` / `go vet ./...` / `go test ./...` 全绿（cgo-shim 门禁）。
- 生产验证：复现客户端（收到终止帧后立即断开）在修复后不再产生 499 误报，
  用量看板成功率恢复正常。

## 1.0.15 — 2026-12-11（额度窗口打满即自动停用 / 释放后自动恢复）

账号可用性不再靠人工盯：任一滚动窗口打满就停用，释放后自动恢复。

### 新增 - `quota_guard.go`：配额守卫

- 每次面板刷新与 `quota.fetch` 都会对账号级三个窗口（5 小时 / 每周 / 每月）做一次判定，
  **任一窗口 `used_pct >= 100`** 即通过 `host.auth.save` 把 `disabled: true` 写回物理
  auth 文件，宿主调度器随即跳过该凭据。用 `>=` 而不是 `>`：上游常在 99.95% 就报满，
  取整后的 100 与真实的 100 都要触发。
- **官方表计优先**：只要 `/v1/usage` 返回了任一 meter，就完全按官方百分比判断，不与
  本地估算混用——两者口径不同（官方是共享额度真实占比，本地按各模型公布上限折算），
  混起来会把 50% 的账号误判成 100%。官方不可用时退回本地估算。
- 多个窗口同时打满时取**释放最晚**的那个，账号要等最长的一根窗口也回落到 100% 以下
  才算真正恢复。
- 回写用 `sjson` 只改 `disabled` / `status` / `status_message` 三个键，**逐字保留**
  `refresh_token`、`access_token` 等其余字段：`host.auth.save` 会把整份 payload 当新
  凭据重新解析，少写一个字段就等于把账号废掉。已是目标状态时直接跳过，避免每次复查
  都触发一次宿主热加载。
- 恢复只认自己写的原因：`status_message` 带 `opencode-quota-guard:` 前缀的停用才允许
  自动翻回 `false`，运维手工停用的账号不归守卫管。
- 复查间隔按该窗口的 `resetsAt` 排（+1 分钟缓冲），钳在 30 秒 ~ 5 分钟之间，既不把
  已释放的账号长时间挂着，也不会变成忙轮询。

### 新增 - 请求路径短路

- `executeNonStream` 与 `executeStream` 两个入口都先过 `guardRejectAuth`：已确认停用
  且未到复查时刻的账号直接返回 `429 quota_window_exhausted`，不去上游撞一次 429/402。
- 复查截止**最先判断**：时刻一到就放行，让下一次推理触达上游、由守卫重新判定窗口是否
  已释放。否则账号会被永久卡死——这是开发过程中实测到的真实缺陷，已随本版修复。
- 短路读内存索引，不做任何宿主 RPC；键统一走 `resolveUsageKey`，auth_index、文件名、
  裸账号名三种拼写都能命中同一账号。

### 新增 - 面板字段

`GET /v0/management/plugins/opencode-provider/accounts` 的账号行新增：

| 字段 | 含义 |
|---|---|
| `quota_guard` | `{blocked, window, label, percent, source, observed, release_at, release_in_sec}` |
| `auto_disabled` | 该停用是否由守卫写入（`true` 才会被自动恢复） |
| `status_message` | 停用原因原文，便于排查为什么账号不参与调度 |

### 验证

- `go build ./...` / `go vet ./...` 通过（Windows amd64，gcc 16.2.0，c-shared 产物可编出）。
- `go test -count=1 ./...` 全绿；新增 `quota_guard_test.go` 8 个用例，覆盖任一窗口触发、
  取最晚释放、官方优先于本地估算、官方不可用降级、凭据字段保全、非法 payload 拒绝、
  手工停用不被误恢复、复查间隔与复查到期放行。
- 生产安装与热重载验收见 `scripts/prod-install-opencode.sh`、`scripts/prod-accept-opencode.sh`。
