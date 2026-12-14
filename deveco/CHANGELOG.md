# Changelog

## 0.4.0 (2026-12-14)

### Feat - 令牌续期双保险：7 小时主动 + 24 小时兜底，宿主 401 应急不误拦

- 删除宿主入口的「未到期跳过」：定时调度、401 应急续期、管理端强制刷新三条路径在插件侧
  收到的请求完全一致，入口一律真换票，保住 401 救急路径（详见
  `doc/4-bugs/2026-12-14_092000_deveco换票节奏20分钟空打与24小时兜底无锚点根因分析.md`）。
- 新增插件自起续期循环（每分钟 tick、每小时槽位判定、世代号守卫、热重载实例守卫）：
  距上次成功换票满 7 小时（8 小时承诺间隔 − 1 小时判定粒度）即换票，
  实际间隔落在 [7h, 8h]，满足「每 8 小时至少主动续一次」。
- 24 小时兜底改为「距上次换票满 24 小时」：上游换票响应无任何有效期字段、
  access token 为不可反解的加密二进制，「到期前 24 小时」无锚点可用，经裁定改用距上次换票口径，
  作为阈值配置失守时的最后保险。
- `refreshed_at` 三处持久化：凭据顶层 `refreshedAt`、metadata `refreshed_at`、落盘白名单；
  续期结果原子写回并保留原有顶层键，只改受管字段。
- 彻底移除死配置 `refresh_interval_seconds`：不再下发、不再暴露面板配置，
  落盘时从物理文件删除陈旧值，杜绝宿主按 20 分钟节奏空打上游。
- 从 `toAuthData` 移除 `metadata["disabled"]=false` 硬编码，避免后台续期把手工禁用账号重新启用。
- 新增手动「保号刷新」入口 `POST /renew`（单账号或全量、force 忽略 due 判定）
  与 `GET /renew/status`，面板加「保号刷新」按钮。
- 单元测试从仓库根 `test/deveco/` 迁入 `deveco/`，CI 的 `go test ./...` 直接执行；
  补 401 应急回归、7h/24h 判据、refreshedAt 往返用例；6 项变异验证全部被杀。

## 0.3.1 (2026-12-14)

### Fix - 502 与超时风暴：失败分类、响应头超时、错误状态码透传、调度拒绝

针对生产实测「错误率与延迟惨不忍睹」的根因链修复（详见 `doc/4-bugs/2026-12-14_001500_deveco面板不可见与推理巨慢根因分析.md`）。

- **失败分类补全**：新增 `deveco/failure_class_transient.go`，5xx 一律判为瞬时故障，
  连接层超时（`timeout awaiting response headers` / `TLS handshake timeout` /
  `use of closed network connection` 等）也判为瞬时故障；`deveco/failure_class.go`
  的 `classifyFailure` 改为「状态码 → 正文 → 网络错误」三级判定。
- **请求体错误不再冻账号**：新增 `isRequestFaultStatus`（400/409/413/422），
  判定顺序前置于正文关键词匹配。上游 400 正文常含 `invalid request`/`parameter`/`model`，
  原实现会误判成模型级故障，把健康账号冻掉。
- **冷却接线**：`deveco/executor_cooldown.go` 放行 `failureClassTransient`，
  502 与超时从此进入模型级冷却表。
- **响应头超时可配置**：`deveco/upstream.go` 移除硬编码的 60 秒，
  改为读取 `response_header_timeout_seconds`（新增配置项，默认 180 秒）。
  60 秒硬编码会在拿到响应之前掐断慢请求，把本可成功的请求变成超时失败。
- **thinking 注入改为可配置**：新增 `thinking_mode` 配置项（`auto` 默认不注入 /
  `on` 注入 enabled / `off` 不注入），`deveco/thinking_inject.go` 按配置决定。
  原实现无条件注入 `enabled`，让每个请求都背上最重的推理开销。
- **错误状态码透传宿主**：`deveco/envelope.go` 的错误信封新增 `http_status`，
  `deveco/executor_error.go`（新增）把上游真实状态码带回宿主。
  缺省状态码时宿主只能按 500 处理，会把请求体错误也轮换一遍账号。
- **调度在候选全冷却时显式拒绝**：`deveco/scheduler.go` 返回 `Reject`
  而不是 `Handled:false`。后者会让宿主回退到内建调度器，而内建调度器不认插件冷却表，
  刚冷却掉的账号会被立刻重新选中。
- **余额落盘幂等性修复**（既有缺陷）：`deveco/balance_write.go` 原先每次写入都把
  `ExhaustedAt` 刷成当前时间，而落盘精度是 RFC3339 秒级，跨秒时同一状态的内容
  必然不同，幂等写入被误判成「内容已变化」。改为只在首次判定为耗尽时写入该时刻，
  重复写入保留首次判定的时刻。

## 0.3.0 (2026-12-14)

### Feat - 面板配额持久化：进入面板不再回源上游

- 新增 `deveco/quota_persistence.go`（快照结构、版本号、落点推导）与 `deveco/quota_persistence_write.go`
  （键级合并写盘、唯一临时名 + 原子 rename、0600 权限）。
- 落点 `/root/.cli-proxy-api/.deveco-provider-quota`（与 auth 目录同盘，宿主重建容器不丢）；
  文件名不以 `deveco-` 开头、不以 `.json` 结尾，避免被宿主当成账号凭据扫描。
- 面板默认只读持久化快照，**进入面板不再打上游**；只有显式「刷新配额」才回源并原子落盘。
- 余额轮询器（`deveco/balance_scan.go`）拿到最新配额后顺带刷新快照。
- 快照缺失只表示额度未知，**不改变账号可用性状态**（不再把可用账号误判为 0）。

### Feat - 动态模型发现：补齐「面板模型多、可选模型少」的缺口

- 根因：上游按 `pluginVersion` 前缀返回不同模型视图，原实现只取 `CLI.` 视图，
  该视图只有 `openai/mep` 分组的 3 个模型；`IDE.` 等非 CLI 视图返回的 `inner/mass` 分组被整体漏掉。
- 新增 `deveco/model_discovery.go`（双视图并行发现 + 按 model id 合并去重，CLI 视图优先）与
  `deveco/model_discovery_views.go`（单视图抓取与有限重试）。
- 只取内层托管模型（`inner_models`），**绝不发布第三方 provider 的外层模型清单**。
- 每视图最多 2 次尝试、单次超时 4 秒，适配宿主 10 秒模型注册预算。
- 兜底清单（`deveco/model_spec.go`）扩到 5 个已验证模型：
  `DeepSeek-V4.1-Flash-1017`、`GLM-5.3`、`Qwen3_5_397B_A17B_w8a8_single`、
  `deepseek-v4.1-flash-1017`、`glm-5.2`；发现失败时仍返回非空清单。
- 规格透传不猜值（`deveco/model_specs.go`）：只有 `mep` 组的上游声称上下文与输出上限可信，
  `mass` 组缺失时留 0 表示未知，不抬升也不压低。

### Feat - 面板总览：新增总余额卡片，总览固定 5 个卡片

- 新增 `deveco/quota_total.go`（账号级余额换算与总余额汇总）与 `deveco/quota_totals_apply.go`
  （配额池 → 账号级汇总数值）。
- 总览固定 5 个卡片：账号总数、可用账号、已禁用、异常、总余额；宽屏一行 5 列
  （`repeat(5, minmax(0,1fr))`），1100px 降 3 列、720px 降 2 列。
- 总余额按账号级真实配额池求和，排除已禁用账号；未知余额显示「—」。
- 余额 0 是「已知耗尽」，与「未知」必须区分：用 `*float64` 承载，前端按 `!== undefined && !== null` 判断。

### Change - 账号卡片不再展示模型名（BREAKING）

- `accountRow.Models` 改为 `json:"-"`，**`/accounts` 接口响应体不再输出上游模型名**，
  只输出账号级汇总数值（`quota_remaining` / `quota_amount` / `quota_used`）。
- 面板（`deveco/panel.html`）移除账号卡片上的模型名与别名列表，保留测试模型入口。
- 新增账号级字段：`quota_fetched_at`、`quota_remaining`、`quota_amount`、`quota_used`、
  `quota_snapshot_missing`；`stale` 语义调整为「配额来自快照而非本次真实回源」。

### 涉及文件

- 新增：`quota_persistence.go`、`quota_persistence_write.go`、`quota_total.go`、
  `quota_totals_apply.go`、`dashboard_quota.go`、`model_discovery.go`、
  `model_discovery_views.go`、`model_spec.go`、`model_specs.go`
- 修改：`dashboard.go`、`dashboard_accounts.go`、`management.go`、`balance_scan.go`、
  `models.go`、`upstream_models.go`、`panel.html`、`config.go`、`VERSION`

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
