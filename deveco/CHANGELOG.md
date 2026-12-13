# Changelog

## 0.2.0 (2026-12-14)

### Feat - 账号续期：贴齐上游实际到期时间 + 插件侧失败退避闸门

- 新增 `deveco/renew_gate.go`（插件侧退避闸门）与 `deveco/renew_backoff.go`（退避阶梯）。
- 根因：宿主刷新失败路径固定按 `refreshFailureBackoff`（5 分钟）重试并**覆盖**插件给出的
  `NextRefreshAfter`，插件自己算的退避窗口完全失效；现改为在 `handleRefreshAuth` 入口做闸门，
  窗口内直接拒绝续期且不打上游。
- 到期贴齐：上游给到期时刻时取 `expiresAt - renewBackoffSafetyMargin`（5 分钟），
  并钳制在 `[now + minRefreshIntervalSecs(300s), expiresAt]`；无 JWT 的凭据不参与贴齐；
  上游不给到期时刻时保留固定 1200 秒兜底节奏。
- 退避阶梯：5 分钟基数、30 分钟封顶；窗口结束时刻同时回写进 `NextRefreshAfter`。

### Feat - 余额耗尽禁用与余额刷新后启用恢复

- 新增 `deveco/balance_guard.go`、`balance_write.go`、`balance_scan.go`、`balance_loop.go`。
- 判据：用账号级 `userHourly` 折叠池；存在任一池 `Total > 0 && Remaining <= 0` 即判定耗尽；
  快照缺失、`Enabled=false`、无有效池（`Total <= 0`）时视为未知且**不动账号**。
- 归属：自有顶层键 `deveco_balance_guard` + `note` 指纹双判据，只改顶层 `disabled`、
  自有键与 `note`，其余字段逐字不动（未改键用 `json.RawMessage` 保留原始字节）。
- 写盘：临时文件 + `os.Rename` 原子替换 + `chmod 0600`；不以 `host.auth.save` 作主通道。
- 同步：禁用与恢复都走「先落盘、再 PATCH 宿主管理 API」；管理 API 失败时保留落盘结果并告警、不回滚；
  `cpa_management_key` 未配置时静默只落盘。
- 手动禁用优先、永不自动恢复：只有带插件归属指纹（`DisabledByBalanceGuard == true`）的账号才允许自动解禁。
- 轮询器：`deveco/balance_loop.go`，周期默认 900 秒、下限 60 秒，独立于面板打开；
  `plugin.quiesce` / `plugin.shutdown` 必须停循环，并配世代守卫 + 活跃实例自检
  （路径前缀 `deveco-provider-v` + `.so`）；宿主查不到自身 path 时放行（未知 ≠ 已退役）。

### Feat - 模型级失败冷却

- 新增 `deveco/cooldown.go`（状态机）、`failure_class.go`（失败分类）、`executor_cooldown.go`（执行器接线）、
  `scheduler.go`（候选剔除）。
- 分类优先级：先看 HTTP 状态码（401/403 → 账号级；404/405 → 模型级；429 → 继续看响应体），
  再看响应体关键词（模型关键词优先于账号关键词）；两者都判不准 → `failureClassNone`，不进冷却表。
- 冷却只存内存、不写盘、不写 DB；键为「账号 ID × 归一化模型名」；阶梯 60 秒基数、10 分钟封顶、成功清零；
  有容量上限（512）与过期清理。
- 生效路径：deveco 声明 `Scheduler: true`，处理 `pluginabi.MethodSchedulerPick`；
  只在本 provider 候选内取号，剔除禁用与冷却候选，返回候选 `ID` 原值（含 `.json`）；
  无候选返回 `Handled:false` 让位宿主内建调度。

### Feat - 模型支持思考推理

- 新增 `deveco/thinking_mode.go`（上游 `thinking_mode` 翻译）、`thinking_inject.go`（请求体注入）。
- 上游唯一有效形态是 `thinking: {"type": "enabled"}`；`enable_thinking` 与 `reasoning_effort` 被静默忽略；
  `disabled` → 403、`auto` → 400。`thinkingPayload()` 直接返回 `{"type":"enabled"}`，不得再套 `thinking` 键。
- `thinking_mode` 的 `on` 与 `configurable` 都判为可开思考；`staticModels` 兜底三条同步补真值。
- 默认开启，但仅对上游声明支持的模型注入；客户端显式传入的 `thinking` 字段原样透传不覆盖。
- 注入落在共享请求体准备层 `prepareModelPayload`；`ThinkingSupport` 只声明 `ZeroAllowed: true`。
- `modelSupportsThinking` 只读缓存 + `staticModels` 兜底，绝不回源发现。

### 涉及文件

- 新增：`thinking_mode.go`、`thinking_inject.go`、`model_catalog_cache.go`、`balance_guard.go`、
  `balance_write.go`、`balance_scan.go`、`balance_loop.go`、`active_guard.go`、`host_bridge.go`、
  `cooldown.go`、`failure_class.go`、`executor_cooldown.go`、`scheduler.go`、`renew_backoff.go`、
  `renew_gate.go`、`config_guard_accessors.go`、`plugin_config_fields.go`、`stream_frames.go`
- 修改：`auth_data.go`、`config.go`、`executor.go`、`login_setup.go`、`model_registry.go`、`models.go`、
  `plugin.go`、`registration.go`、`stream.go`、`upstream_decode.go`、`upstream_models.go`
- 测试：`test/deveco/` 下 9 个测试文件，用例总数 181

### 测试

- 本地门禁：`python -X utf8 scripts/cgo-shim-build.py deveco`（build / vet / test 全绿）。
- 竞态：`CGO_ENABLED=1 go test -race ./...` 通过，无竞争报告。
- 生产 Linux（交叉编译 + nobody 身份执行）：181 PASS / 0 FAIL / 0 SKIP。
- 变异体验证：7 个变异体全部 KILLED。
- 风格回归：`doc/6-review/2026-12-14_002000_deveco-provider五项加固_6-review.md`，结论 `STYLE: PASS`。
