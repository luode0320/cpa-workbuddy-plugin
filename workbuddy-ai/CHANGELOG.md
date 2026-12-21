# WorkBuddy AI Plugin Changelog

## 1.0.4 (2026-12-21)

### Fix - 修复账号积分快照未持久化 / 被抹除，导致面板显示「暂无积分数据」

- 现象: 生产面板中部分 workbuddy-ai 账号始终显示「暂无积分数据，点「刷新」获取」，而 sweep 日志报 `total=4 refreshed=4 failed=0`、auth 文件 mtime 也确被改写。
- 根因: 积分快照曾成功写入磁盘，但随后被多条落盘路径抹掉，且写入失败被静默吞掉：
  1. 宿主回存通道抹除 `credits_snapshot`：`handleParseAuth` 与 `handleAuthRefresh` 走 `carryFailoverKeysIntoMetadata` 只搬运 failover 三键；
  2. 插件自身的「读盘 → 改键 → 整文件写回」路径（计数器 flush、keepalive 续期/会话失效、`reenableLegacyExhaustedAuth` 等）只补 failover 三键，不补积分快照；
  3. `resolveAuthIndexAndID` 只认 `workbuddy-<uid>.json` 前缀，对真实文件名 `workbuddyai-<uid>.json` 永不命中，被迫走 `hostAuthGet` 慢路径，且 `flushCreditsSnapshots` 吞掉失败无日志；
  4. 兜底文件名前缀写成 `workbuddy-`，与实际不符。
- 改动:
  - `failover_disable.go`: 新增 `restoreCreditsSnapshotIntoDoc` / `creditsSnapshotForPersistKey` / `failoverPersistWithMarker`，写盘前统一补齐 failover 标记与积分快照；`carryFailoverKeysIntoMetadata` 回传 `credits_snapshot`；
  - `credits_persist.go`: `flushCreditsSnapshots` 失败新增 `credits snapshot persist failed` 日志；`persistCreditsSnapshot` 改走 `failoverPersistWithMarker`；兜底名改 `authFilePrefix`；注入点 `creditsPersistResolveFn` / `creditsPersistGetPhysFn`；
  - `counter.go`: 计数器 flush 补写积分快照；兜底名改 `authFilePrefix`；
  - `lifecycle.go`: `resolveAuthIndexAndID` / `invalidateAccountCredits` 的 `wantName` 改 `authFilePrefix`；`listEntryMatchesUID` 兼容 `workbuddyai-` 与 `workbuddy-`；`reenableLegacyExhaustedAuth` 改走 `failoverPersistWithMarker`；
  - `keepalive.go`: `persistAuthTokens` 改走 `failoverPersistWithMarker`；`markSessionDead` 补写标记与快照；
  - `credits_handler.go`: `handleImportAuth` 补注释说明快照搬运沿用 `putFailoverMarkersIntoExtra`。
- 影响范围: 仅积分快照持久化与 auth 文件落盘路径；请求转发、模型发现、计费主链路零改动。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` build / vet / test 全绿（`all green (workbuddy-ai)`）；新增 `TestCarryFailoverKeysCarriesCreditsSnapshot`、`TestRestoreCreditsSnapshotIntoDocRefillsPendingSnapshot`、`TestCreditsSnapshotSurvivesCounterFold`、`TestPersistCreditsSnapshotSurvivesHostRebuild`；`scan_test_pollution.py --diff-only` PASS；`check_function_header.py` / `check_hardcode_constants.py` PASS；`gofmt -l` 无输出。

## 1.0.3 (2026-12-19)

### Feat - 补齐「每 8 小时自动续期 + 授权到期展示」，与国内版 workbuddy 对齐

- 背景: 国际版 workbuddy-ai 原先只在固定的签到时间点（0/4/8/12/16/20 时）顺带续期，且没有授权到期时间展示；国内版 workbuddy 已实现「至少每 8 小时主动续一次 + 到期前 24h 临期兜底」并展示授权到期，两版能力出现差异。
- 改动:
  - `keepalive.go`: 新增 `keepaliveActiveInterval`（缺省 8h、上限 8h）、`keepaliveRefreshThreshold`（= 承诺间隔 − 1h，下限 1 分钟）、`keepaliveDue`（到期/临期/无基准三种判定）与 `keepaliveLoop`（每分钟 tick、每小时一个检查点跑 `runTokenKeepalive(false)`），并从 `schedulerLoop` 的 4 小时 tick 中摘除续期调用，避免两套调度重复触发；
  - `keepalive.go`: `refreshOneAuth` 成功后续写 `RefreshedAt` 并持久化；`runTokenKeepalive(force)` 支持 `force=true` 忽略开关与判定全量刷新（`/keepalive` 无 auth_index 分支走此路径）；`runTokenKeepalive` 改用 `hostAuthListFn` / `hostAuthGetFn` 测试接缝，回归测试可真正驱动刷新分支；
  - `main.go`: `storedAuth` / `parseStored` 增 `refreshedAt` 字段；配置项新增 `keepalive_interval_hours`（0 用缺省、>8 夹到 8），`token_keepalive` 描述改为新口径；
  - `usage_config.go`: 解析 `keepalive_interval_hours:` 并下发到 `setKeepaliveIntervalHours`，非法值回落缺省；
  - `authfile.go`: `mergeAuthDoc` 保留顶层 `refreshedAt`，避免写回时丢续期基准；
  - `panel.go` / `panel.html`: 账号卡片新增 `expires_at`（RFC3339）与「授权到期」展示行。
- 语义: 检查粒度 1h，续期阈值 = 承诺间隔 − 1h，实际刷新间隔稳定落在 [7h, 8h]；`/keepalive/status` 保留 `schedule` 兼容字段并新增 `check_interval_hours` / `active_interval_hours` / `requested_interval_hours` / `refresh_threshold_hours`。
- 影响范围: 仅续期调度、配置解析、auth 文件合并与面板展示；请求转发、模型发现、计费链路零改动。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` build / vet / test 全绿（`all green (workbuddy-ai)`）；新增 `keepalive_refresh_interval_test.go`（11 个用例，覆盖 due 判定、间隔夹取、检查点网格、force 绕过判定、手动刷新忽略开关、`mergeAuthDoc` 保留 `refreshedAt`）、`keepalive_interval_config_test.go`（配置解析边界、`expires_at` JSON 契约与面板模板渲染）与 `keepalive_persist_roundtrip_test.go`（`mergeAuthDoc` + `persistAuthDirect` 真实落盘后 `parseStored` 重读，`refreshedAt` 与其余顶层键均保留；扁平形态凭据同样能读回 `refreshedAt`）。

### Feat - 补齐国内版既有能力模块（实例守卫、上下文裁剪、关键词中和、积分分档、永久封禁）

- 背景: 国际版 workbuddy-ai 相比国内版 workbuddy 缺失多项运行期能力模块，本轮按模块分批移植并接线，逐批跑门禁。
- 改动:
  - 实例守卫: 新增 `instance_guard.go` / `instance_pid_unix.go` / `instance_pid_windows.go`（标记文件名国际版专属 `cpa-workbuddy-ai-provider-instance`，日志前缀 `[workbuddy-ai]`），`main.go` init 首行 `claimPluginInstance()`，四个常驻循环（watchdog / keepalive / failoverReconcile / failoverProbe）循环体接入 `retireIfSuperseded`；配套 `instance_guard_test.go` / `instance_guard_orphan_test.go`；
  - 第三方凭据解析: 新增 `auth_thirdparty.go`，`main.go` 的 `parseStored` 增加 `isThirdPartyStored` 分支；
  - 上下文预算裁剪: 新增 `context_budget.go` + `context_budget_test.go`；`usage_config.go` 解析 `context_char_budget` / `context_keep_head_messages` / `context_keep_tail_messages` 并下发；`main.go` ConfigFields 注册这三项与 `dsh_fingerprint_neutralize`；`payload.go` 新增 `trimMessagesAnyToBudget` / `messageCharsAny` 并在 `prepareUpstreamBody` 第 8 步裁剪（默认 0 = 关闭裁剪、全量透传）；
  - 关键词中和: 新增 `keyword_neutralize.go`，`payload.go` 的 `rewriteContentField` 改为按 role 分派 `neutralizeForRole`，`sanitizeBlockedTemplates` 改为 `neutralizeBlockedPhrases`；配套 `dsh_fingerprint_test.go`；
  - 积分三模块: 新增 `credits_snapshot.go` / `credit_disable.go` / `credits_sweep.go`，`policy.go` 补阈值段（`minRoutableCredits` / `lowCreditDisableBelow` 及其判定）；`failover_disable.go` 的 `failoverAuthDoc` 补 `exhaustedDisable` / `lowCreditDisable` / `permanent`; `accountFailover.go` 抽出 `resetCooldownState`；`main.go` init 启动 `creditSweepLoop`；接入 `cache.go` / `checkin.go` / `credits_handler.go` 三处积分写点；
  - 永久封禁（11140）: 新增 `account_key.go` / `permanent_ban.go` / `failover_state.go`；`model_circuit.go` 的 `noteUpstreamBlockHit` 增 11140 分支（`isPermanentBanError` / `markPermanentBan` / `writePermanentMarkerToAuthDoc`）；`credits_handler.go` 新增 `handleClearPermanentBan`，`management.go` 注册 `POST /permanent/clear`；`main.go` init 载入 sidecar 与清理退役条目；`accountFailover.go` 的 `isAccountCoolingDown` 前置 `isPermanentBanned` 判据；
  - 面板: `panel.go` 新增 `Permanent` / `PermanentModel` / `OrphanDisable` 字段与读盘、渲染循环填充。
- 语义: 积分持久化唯一真相源仍是国际版既有 `credits_persist.go`（auth 顶层 `credits_snapshot`），不落 sidecar；调度器不引入三档分档排除——保持国际版「零积分仍可路由、面板选中优先」既有口径，积分只影响排序；永久封禁为独立层，永不自动恢复，只能人工清除。
- 未移植: 国内版 `growth*.go`（成长中心，14 文件）跳过——其 `growth_handler.go` 对 global 域账号直接 `skipped_global`，而国际版账号 Domain 恒为 `www.workbuddy.ai`，照搬对本插件全部账号恒不生效。
- 影响范围: 实例生命周期、出站请求体裁剪/中和、积分快照与分级、失败处置与永久封禁、面板展示；请求转发主链路与模型发现零改动。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` build / vet / test 全绿（`all green (workbuddy-ai)`，7.5s）；`gofmt -l` 对本轮改动文件无输出。

## 1.0.2 (2026-12-17)

### Fix - Codex 流量 100% 失败（上游 11128 unapproved channel）：出站前把 developer 角色归一化为 system

- 现象: 经 CPA 转发 `deepseek-v4.1-flash` 的 workbuddy-ai 请求**全部失败**，生产日志只有一行 `[workbuddy-ai] channel-level block (11128 unapproved channel)`，用量看板全部标红；**插件面板内测试却成功**（面板走内部直连路径，请求体只有 system+user）。
- 根因: 上游 www.workbuddy.ai 在**角色层**拒绝 `role=developer`，直接回 400 / 11128。生产一手二分证据（同一 token、同一 endpoint、同一模型，唯一变量是消息角色）：`developer` → 400/11128；`system` / `user` / 带 tool_calls 配对的 `tool` / 多模态 content 数组 / 超长上下文 → **全部 200**。Codex 客户端的请求体首个消息就是 developer，因此该插件承载的 Codex 流量 100% 命中。
- 与国内版的差异: CN 版 workbuddy 早已有 `role_normalize.go` 做同样归一化，国际版 workbuddy-ai **缺失该能力**，导致同一客户端在两个插件间行为不一致。
- 改动:
  - 新增 `workbuddy-ai/role_normalize.go`：出站前把 `messages[].role` 的 `developer` 改写为 `system`（大小写不敏感），**只动 role 一个字段**，content / tool_calls / name 原样保留；
  - 接入 `workbuddy-ai/payload.go` 的 `prepareUpstreamBody` 单一入口（第 3 步），覆盖 executor / stream / 换号重试 / 面板探活全部出站路径。
- 语义: OpenAI 规范中 developer 本就是 system 的别名（2024-12 规范），改写语义等价；上游日后放宽角色限制时该改写仍是等价变换，不改变请求语义。
- 影响范围: 仅出站请求体的 role 字段；账号管理、模型发现、计费、面板其余功能零改动。
- 验证: `cgo-shim-build.py` build / vet / test 全绿；新增 `role_normalize_test.go` 覆盖基础改写、多条 developer、大小写漂移、tool_calls 保留、无 developer 不改写、出站入口端到端六类断言；**反证**（临时禁用归一化）测试必失败；生产一手对照：同一凭据同一模型，修复前 `developer` 请求 400/11128，修复后（developer→system）**200**。

## 1.0.1 (2026-12-03)

### Fix - 模型发现失败不再导致宿主注销该账号全部模型（生产 400 unknown provider）

- 现象: 经 CPA 转发请求 `deepseek-v4.1-flash` 返回 `400 unknown provider for model`，而插件面板内测试成功——面板走的是插件内部直连路径，绕过了宿主的模型注册表，因此"面板成功"不能作为模型可路由的证据。
- 根因链: 上游 `/models` 偶发 401 → 动态模型缓存是**全局单例**，任一账号失败即触发全局负缓存（5 分钟）→ 窗口内所有账号的 `model.for_auth` 返回**空列表** → 写死模型已剔除且无静态兜底 → 宿主收到空列表即 `unregisterModelsForAuthFenced` **注销该账号登记的全部模型** → 全局目录丢失该模型 → 路由层 400。
- 改动:
  - 模型缓存改为**按账号分片**（键为宿主 `req.AuthID`），单账号 token 失效不再污染整个账号池；
  - 新增 **stale-while-error 兜底**：动态发现失败时回退该账号最近一次成功的模型列表，绝不返回空列表；
  - 负缓存同步降级为按账号，保留防请求风暴能力；
  - `model.static` 聚合视图取所有账号缓存中模型最多的一份，避免全局目录漏项。
- 影响范围: 仅模型目录解析链路；模型请求、计费、面板其它功能零改动。
- 验证: `cgo-shim-build.py` build / vet / test 全绿；新增回归测试覆盖分片隔离、失败回退、静态聚合、负缓存按账号四类断言。

## 0.1.41 (2026-11-27)

### Fix - 插件自限内存上限并错峰启动，抑制容器 OOM

- 背景: 每个 CPA 插件以 `-buildmode=c-shared` 编译、各自链接一份完整 Go runtime，宿主的 `GOMEMLIMIT` 会被每个 runtime 独立读取，形不成整进程总预算；容器内存上限才是唯一硬约束。启动与批量高峰时多个 runtime 同时扩张，整进程会被 OOM 杀掉（生产实测：启动 23 秒内被 OOM，稳态仅 476MB）。
- 改动: 新增 `memory_limit.go`——插件 `init()` 里 `debug.SetMemoryLimit` 给自身堆设独立软上限（默认 128MiB，可用 `CPA_PLUGIN_MEMORY_LIMIT_MB` 覆盖），并提供 `goAfterStartupJitter` / `waitStartupJitter` 两个启动错峰助手（随机 0~3s）。watchdog/失败探活/外部启用对账循环错峰启动；积分刷新并发 10→4、保号并发 4→2。
- 语义: 软上限只作用于本插件自己的 runtime，超限只触发本插件 GC，不影响宿主与其它插件；错峰只推迟后台循环的首轮启动，不改变任何周期与业务语义；需要「停止即返回」的循环（doubao 续期、通知类）用 ctx 感知等待，不受睡眠影响。
- 验证: `cgo-shim-build.py` build+vet+test 全绿；新增 `memory_limit_test.go` 覆盖「默认/覆盖/非法值回落」「runtime 实际生效上限」「错峰后确实执行」「取消时立即返回」四类断言。

## 0.1.40 (2026-11-14)

### Fix - 面板搜索框被浏览器表单历史自动填回上次搜索词

- 缺陷(用户反馈 2026-11-14): 面板刷新后搜索框会自动填入上次的搜索词，账号列表被旧关键字过滤，看起来像账号丢失。根因是浏览器把 `type="search"` 输入框当成可记忆的表单字段，重载时用表单历史恢复 `value`，与 `autocomplete="off"` 无关——浏览器对同名字段的恢复不受该属性约束。
- 修复: `panel.html` 新增 `searchInputNoAutofill()` 自执行函数——加载时把输入框 `name` 改成每次随机的 `q<random>`，浏览器无法用固定字段历史命中它；同时补齐 `autocorrect="off"`/`autocapitalize="off"`/`spellcheck="false"`/`data-form-type="other"`，压掉移动端与密码管理器启发式填充。
- 放行真输入: 用 `pointerdown` / `keydown` 记录「用户确实操作过」，只有未操作过才在 `focus`、`pageshow` 与 0/60/200/600/1200/2500ms 六个短窗口内清空 `value` 并复位 `currentSearch` + 重渲染，避免浏览器在首帧之后才恢复历史值；用户主动输入的搜索词不会被清掉。
- 影响范围: 仅面板前端——搜索输入框属性与上述自执行清理函数，账号列表渲染、筛选语义、签到/导入/导出等全部链路零改动；后端与插件协议无变化。
- 验证: `python scripts/cgo-shim-build.py` build / vet / test 全绿；10 个插件面板同源改动逐一落地（`searchInputNoAutofill` 与 `data-form-type` 各命中 2 处）。

## 0.1.39

### Fix - cleanChunkJSON 整帧丢弃「空 delta + 顶层 usage」的终止计费帧，致下游 Tokens 记 "-" 零计费

- 背景（2026-11-08 生产实证）: 同源缺陷（qwenwork 0.2.8 已修，本插件副本仍是旧版）。
  上游把 usage 挂在 `delta:{}` 且无 `finish_reason` 的 chunk 上，旧逻辑整帧丢弃 →
  宿主与 new-api 拿不到 token 数，Tokens 列显示 `-`、该段流量零计费。
- 根因: `cleanChunkJSON` 在 `len(delta)==0` 且 `finish_reason` 为空时 `return ""`，
  连带抹掉顶层 `usage`。
- 修复: 该分支内先查 `obj["usage"]`，存在则 `continue` 保留整帧，否则维持原丢弃语义。
- 测试: `cleanchunk_test.go` 新增两条用例（保留既有 7 条）；变异验证：删掉 `hasUsage`
  分支后两条精确 FAIL，还原后 `cgo-shim-build.py workbuddy-ai` 全绿。


## 0.1.38

### Fix - 失败禁用与手动启用联动（与 workbuddy 0.21.13 同批整改）

- 背景: workbuddy 侧 2026-11-07 生产事故（一次渠道级 11128 把 19 个账号逐个写盘禁用；手动启用后失败不再禁用）在本插件存在同型缺陷，按同一口径整改。
- 修复内容:
  - 新增 `isChannelBlockError`（11128 + `unapproved channel` / `Illegal API invocation`）→ `failureScopeUpstreamBusy`：不记冷却、不写盘禁用、不换号；普通 11128 仍按账号×模型拦截处理。三处调用点（main.go / stream.go ×2）统一走 `noteUpstreamBlockHit`。
  - 恢复路径无论宿主 API 成败都落盘清理 `failover_disable*` 三键：API 只改 `disabled`，不清理会让盘上长期留下 `disabled:false + 旧标记`，用户之后手动禁用会被探活误认成本机制的禁用而自动解禁。
  - 探活候选按 `auth_index` 去重（宿主可能返回重复条目，一轮内对同一个号重复打上游）。
  - 对账逻辑重写：按 `auth_index` 去重读盘、只认盘上确实 `disabled:false` 的号，清本地集合 + 盘上陈旧标记，且只对确曾归属本机制的号重置连续失败计数（健康号计数不受影响）；新增独立 2 分钟对账循环（启动即跑一轮），不再依赖 10 分钟探活 tick。
  - 新增全池保底：禁用会把池内可用账号降到 0 时拒绝写盘（单账号池、宿主列表不可用时不阻断）。
  - 宿主已禁用但盘上无本机制标记（归属丢失）时清掉本地排除记录。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` build / vet / test 全绿；新增 `failover_sync_test.go` 10 组用例。
- 涉及文件: `failure_class.go`、`model_circuit.go`、`main.go`、`stream.go`、`failover_disable.go`、`failover_disable_test.go`、`failover_sync_test.go`。

## 0.1.37

### Fix - 删除自研 max_tokens 控制，改为「显式值零干预」（对齐社区共识）

- 背景: 实拉 GitHub 七家 WorkBuddy 反代项目（tonny0812/workbuddy2api、lovingfish/workbuddy-cliproxy、sixzjd/dsh-workbuddy-connect、dingminhua/dsh-connect-workbuddy、linguo2625469/workbuddy2api-panel、ardeyouxipianyi/workbuddy2api-hub、ithtelab/workbuddy-manager）源码核对，**无一做「抬升客户端显式 max_tokens」或「统一输出地板」**；叠加本方 2026-11-07 生产事故（`max_tokens=2000` 被放宽到 128000，实际生成 12000~22000 tokens / 80~145 秒被判超时）。
- 删除的四类控制: ①`minMaxTokensFloor=32768` 统一最低输出底线；②`defaultMaxOutputTokens` / `defaultReasoningMaxTokens=128000` 统一上限；③推理模式下把客户端 `<=8192` 放宽到 128000；④模型元数据 `MaxCompletionTokens` 无条件抬至 128000。
- 保留的两条归一化: `max_completion_tokens` → `max_tokens` 别名翻译（显式 `max_tokens` 优先，别名一律删除、非正整数不翻译）、GPT 系 `max_tokens < 16` 抬至 16（上游 `code=11133`，两家独立实测 15 拒 / 16 过）。
- 元数据: `maxOutputTokens()` 改为原样透传上游值，上游未提供时留 0（不虚报、不猜值）。
- 未传语义: 客户端不传时不写 `max_tokens`，由上游默认值决定。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` 的 build / vet / test 全绿；`max_tokens_test.go` 重写，覆盖生产事故回归（显式 2000 → 2000）、不放宽（8192 → 8192）、不套地板（100 → 100）、不预截断（200000 → 200000）、别名翻译、畸形值不洗白、GPT 下限。
- 涉及文件: `model_specs.go`（重写为最小干预）、请求侧（`payload.go` / `body.go` / `upstream.go` / `executor.go` 之一）、`models.go`（元数据侧）、`max_tokens_test.go`。

## 0.1.36

### Feat - 非推理输出上限由 64000 抬升至 128000

- 变更: `defaultMaxOutputTokens` 由 64000 抬升至 128000，与 `defaultReasoningMaxTokens` 齐平；`minMaxTokensFloor` 保持 32768、`defaultContextWindow` 保持 1048576 不变。
- 动机: 模型元数据广播层（`models.go` 的 `maxOutputTokens()`）自 2026-10-30 起对全部模型已宣称 128000，而请求体自适应层在非推理模式仍只发 64000，形成「元数据 128k、实际 64k」的自相矛盾，长总结与上下文压缩场景被提前截断。
- 影响: 客户端未传 `max_tokens` 时，非推理请求的补足值由 64000 变为 128000；传入超过 128000 的值截断至 128000；传入低于 32768 的值仍抬升至 32768 底线；推理模式行为不变。
- 验证: `python scripts/cgo-shim-build.py workbuddy-ai` 的 build/vet/test 全绿；`max_tokens_test.go` 全部期望值同步更新。

## 0.1.35

### Fix - 失败治理对齐：5 维度分类 + 写盘禁用门限 + 探活兜底

- 背景: 本插件的失败处理长期停留在 3 个冷却维度（none / account / account×model），且「一次失败即写盘禁用」、失败模型标记缺失时探活永久跳过。三者在高峰期叠加会造成两类事故：单个健康号被一次上游抖动摘出路由（2026-10-29 单次 429 后禁用 8 小时零探活），以及误把非账号故障按账号级罚号。
- 修复一（分类维度）: `failure_scope` 扩展为 5 值，新增 `failureScopeModelRateLimit`（上游 6004 模型级限流：账号健康、只隔离该账号×模型，切模型即可用）与 `failureScopeUpstreamBusy`（上游 6021 渠道满载：不冷却、不罚号，罚号只会缩小可用池并放大拥堵）。判定顺序把这两个更具体的信号放在通用限流与 5xx 之前。新增 `recordsCooldown()` / `disablesAccount()` 两个派生判据，把「是否冷却」与「是否写盘禁用」从维度枚举中解耦，避免后续新增维度时漏改其中一侧。
- 修复二（禁用门限）: 新增 `failover_disable_min_count` 配置项（默认 3，填 1 恢复旧行为）。瞬时类失败（传输错误 / 5xx / 限流文案 / 零字节断流）需连续达到门限才写盘禁用；确定性失败（401/403/404/405 凭据问题、402 额度耗尽、11128 模型拦截）不受门限约束——它们在同一个号上必然重演，多等只会让用户多失败两次。
- 修复三（探活兜底）: 盘上标记、sidecar 与内存都没记失败模型时，不再永久跳过探活，而是兜底回放一个可解析的模型：探通即解禁，探不通保持禁用。代价是可能探错一次模型，远小于健康号永久失联。
- 影响范围: 失败记账、冷却维度、写盘禁用与 10 分钟禁用探活；请求转发、鉴权与账号数据格式不变。默认配置下行为变化为「更少误罚号」，需要旧行为时配置 `failover_disable_min_count: 1`。
- 验证: `cgo-shim-build.py` build/vet/test 全绿；新增分类边界表、维度×副作用矩阵、门限端到端（1/2/3 次阶梯、确定性失败豁免、6004 豁免优先于门限）、探活兜底成功/失败双侧、拥堵免罚等用例，并改写两个固化旧缺陷的既有测试。

## 0.1.34

### Fix - 兼容宿主主面板 enc::v2:: 密钥格式（修复面板 401）

- 背景: 宿主主面板 `management.html` 于 2026-10-31 自动更新后，把 `cli-proxy-auth` 的密钥混淆格式从 `enc::v1::` 升级为 `enc::v2::`，XOR key 由 `salt|host|userAgent` 改为 `salt|host`。
- 问题: 插件面板 `deobfuscate()` 只识别 `enc::v1::`，遇到 v2 前缀时原样返回密文，`JSON.parse` 失败导致取不到管理密钥。若 sessionStorage 里还残留旧流程写入的密文，面板会持续用错误 Bearer 请求管理接口，停在「management key 无效或缺失（将自动重试）」并无法自愈。
- 修复: 新增 `ENC_PREFIX_V2` 与带版本参数的 `_keyBytes(v2)`；`deobfuscate()` 先按 v2 解、再回退 v1，兼容升级前写入的旧值；新增 `readSessionKey()`，读取 sessionStorage 时若命中 `enc::` 密文前缀即判定为脏值并清除，让 `getKey()` 回落到 localStorage / URL / 手动输入。
- 影响范围: 仅前端 `panel.html`，后端零改动；账号数据、路由与鉴权语义不变。
- 验证: 复刻宿主真实算法构造 v1 / v2 双格式密文，10 个插件面板在「干净 v2」「sessionStorage 残留 v2」「旧版 v1」三种场景下均解出正确密钥；`node new Function` 语法校验通过；`cgo-shim-build.py` build/vet/test 全绿。

## 0.1.33

### Feat - 输出上限统一为推理 128k / 非推理 64k

- 变更: 删除逐模型官方规格表，改为四个全局常量（`minMaxTokensFloor=32768`、`defaultMaxOutputTokens=64000`、`defaultReasoningMaxTokens=128000`、`defaultContextWindow=1048576`）。所有模型一律按「推理模式 128000 / 非推理模式 64000」自适应，动态发现（上游 /models 返回但未收录）的模型同样适用。
- 自适应规则: 客户端未传 max_tokens（<=0）取目标上限；推理模式且客户端传 <=8192 时放宽到 128000，避免思维链吃满配额提前截断；客户端传值超过目标上限时安全截断，防止上游 400；其余保留客户端原值但受 32768 底线保护。
- 影响: 净删除约 340 行逐模型规格代码；`lookupOfficialModelSpec` 保留签名，恒返回可用规格，调用方零改动。

### Feat - 新增每账号一个 JSON 的 zip 导出

- 新增 `GET /export/zip` 管理接口：把每个账号的原始凭证打成 zip，包内每个账号一个独立 JSON 文件，便于按账号分发或迁移。
- 与既有 `/export` 的区别：`/export` 返回单个汇总 JSON（accounts[] 数组），适合整库备份；`/export/zip` 解压后直接得到一组 `<name>.json`，可逐个拖进导入弹窗，也可直接放进 auth 目录。
- 容错: 单账号读取失败不影响其余账号，失败项以 `<name>.error.txt` 记录原因；无账号时返回 404 JSON 错误。
- 文件名: 取宿主 auth 文件名 basename，为空回退 auth_index，再回退固定名；同名冲突追加 `-2`、`-3` 序号，避免 zip 内条目覆盖。
- 面板: 账号工具栏新增「导出 ZIP」按钮，走原生 `fetch` + `blob()` 下载。

### 验证

- `cgo-shim-build.py workbuddy-ai` build / vet / test 全绿；新增 `credits_export_zip_test.go` 覆盖文件名生成、同名去重、每账号一文件、单账号失败容错、空账号列表、宿主列表报错六条路径。

## 0.1.32

### Fix - 失败禁用状态改由 CPA 管理接口写入宿主路由真相源

- 缺陷(生产实证 2026-10-28): 失败禁用原本只直写物理 auth 文件的 `disabled` 字段。宿主用 MySQL 存储时物理文件只是镜像，路由真相源在 DB；宿主下一次 persist 会用内存态把镜像覆盖回 `disabled:false`，插件写的归属标记也被白名单裁剪丢弃，导致插件认为已禁用、宿主照样把请求发过来。
- 修复: 新增 `cpa_disable_sync.go`，禁用/恢复改为调用 `PATCH /v0/management/auth-files/status`——与认证文件管理页 toggle 同一条链路（`applyAuthDisabledState` + `authManager.Update` → `persist` → `store.Save`），宿主内存态与 MySQL 同时被改写。
- 兜底: 未配置密钥时该通道整体不启用（行为与 0.1.31 完全一致）；配置了但调用失败时回落原写盘路径，并打 `cpa disable api failed, fallback to disk` 降级日志。
- 配置: 新增 `cpa_management_url`（默认 `http://127.0.0.1:8317`）与 `cpa_management_key`（config_yaml 优先 → env `WB_CPA_MANAGEMENT_KEY`）。密钥只用于请求头，任何日志与回显都不输出其值。
- 边界: 只改造插件自动写入的失败禁用；manual_disable（用户在宿主手动关的号）不由本插件调用该接口。
- 验证: `cgo-shim-build.py workbuddy-ai` build / vet / test 全绿；新增用例锁定「配密钥走 API 且不写盘」「未配密钥写盘零回归」「API 非 2xx 回落写盘」。

## 0.1.31

### Feat - 慢速账号 TTFT 拥堵自动冷却（账号 × 模型级）

- 背景: 同模型下首字延迟显著高于同池水平的账号，在该模型上让出流量。这类账号每次都能返回 200，既有失败冷却完全抓不到。与 workbuddy / traework / qoderwork / zcode 同源实现。
- 判据: 同模型、窗口内样本达标的账号，其 TTFT 中位数达到「全池基准 × 倍数阈值」且高于绝对下限时判慢。基准取各账号中位数的**下四分位（P25）**——用中位数会在「慢号占多数」的池子里被抬到慢号水平、一个也判不出来。
- 状态: 独立 `slow_account.go`，与失败冷却三者互不干扰；**只走内存、不写盘禁用**（慢是性能问题不是故障），到期自动恢复。
- 可观测性: 四类日志——判定取证、防抽干放开清单、到期恢复、配置变更生效值；全部在解锁后写，避免持锁 I/O 阻塞路由判定。

### Fix - per-attempt TTFT 计时隔离（阻断项）

- 缺陷: `ttftNS(started)` 用**请求级**时间戳，跨重试 attempt 复用。账号 A 失败耗时 10s 后换到 B、B 首帧 2s，被记成 **12s**——A 的失败耗时算到健康号 B 头上。慢速判据直接吃这个样本会误禁健康账号。
- 修复: collector 新增 `attemptStarted` 与 `markAttemptStart`；异步流每个 attempt 起点调用，同步 collect 路径在循环内重设（collector 由调用方跨 attempt 复用，不重设就会累积）。
- 验证: 新增 `ttft_attempt_test.go` 3 用例；变异「退回请求级基准」KILLED。

### Fix - 非流式路径 TTFT 恒为 0

- 缺陷: 非流式 `publishUsage(..., 0)` 恒传 TTFT=0，慢速冷却完全没有样本可判——纯非流式流量永远达不到样本门槛，机制对它们等同不存在。
- 修复: 非流式请求函数返回 per-attempt TTFT；聚合函数新增 `firstByteAt *time.Time` 出参，在**首个可解析分片**处打点（不是读完正文的时刻）。三处成功路径（非流式 / 同步流 / 异步流）统一调用 `noteSlowObservation` 打点。
- 验证: 非流式成功分支的 TTFT 不再恒 0；cgo-shim build+vet+test 全绿。

### 配置

- 新增 7 个 `slow_*` 配置键并登记进 `ConfigFields`：`slow_account_enabled` / `slow_ttft_ratio_x10` / `slow_window_minutes` / `slow_min_samples` / `slow_cooldown_minutes` / `slow_min_ttft_ms` / `slow_min_pool_size`。
- 默认值：开启 / 2.5 倍 / 15 分钟窗 / 5 样本 / 10 分钟冷却 / 3000ms 下限 / 账号池 > 20。
- 七个键共同决定判定结果，任一出现即整套写入，避免「阈值改了、窗口还是旧值」的中间态；全缺时保持当前值，防止无关 reconfigure 冲掉显式关闭。


### Feat - 账号池准入闸门（默认 > 20）

- 背景: 慢速判据是各账号中位数的下四分位（P25）。池子太小时该统计量退化成「取较小值」——两个账号里任一次网络抖动就会让其中一个被判慢、两号互相顶替；池内单个毛刺账号即可拉低基准。2026-10-25 生产实证：激进参数下池内 TTFT 仅 1.26 倍差却持续判慢，冷却主体在两号之间反复跳变。
- 闸门: 账号总数（**启用 + 停用**）须严格大于 `slow_min_pool_size`（默认 20）才触发判定。计数含停用账号——停用多是临时的（额度耗尽、探活中），池子真实规模应按归属算；否则一次批量临时禁用就会让机制忽开忽关。
- 位置: 闸门放在**打点之前**而非只在判定里。账号数不足时连样本都不记——池子长大后若拿着欠账的陈旧样本立刻判一轮，等于用不成立的历史数据误判。
- 取数: 账号枚举走宿主 RPC（跨进程），绝不能放每请求热路径。改为独立 ticker 每 10 分钟探测一次，判定入口只读内存缓存。探测失败保留上一次已知值（RPC 偶发失败不该让闸门忽开忽关）；首轮立即探测，不留盲区。
- 未探测状态: 缓存零值一律视为不达标（保守关闭）。宁可晚一个刷新周期生效，也不能在未知规模下用退化基准误判。
- 配置: 新增 `slow_min_pool_size` 配置项与面板字段。
- 验证: 新增 4 个用例（≤20 不判 / 21 放行 / 闸门在打点前 / 未探测保守关闭 / 阈值可配置）；变异「闸门恒放行」「闸门只拦判定不拦打点」「> 改 >=」全部 KILLED。

## 0.1.30

### Fix - 失败禁用标记被宿主 persist 抹掉后自动补回

- 背景: 宿主在**每次请求结束后**都会用内存里的 `Auth.Metadata` 重建物理 auth 文件（`MySQLStore.Save` → `auth.Storage.SaveTokenToFile`，白名单语义，未列出的顶层键一律丢弃）。插件直写的禁用归属标记不在该白名单内，于是「插件写禁 → 宿主 persist」之后盘上只剩 `disabled:true`，归属标记消失。标记一丢，探活循环按标记挑候选就再也找不到这个号，账号停在「宿主禁用、插件不认领」的死角。
- 生产实证（workbuddy-provider 0.20.2）: 2026-10-25 三个账号带着 `failover_disable_at` 存活且 DB `disabled=true`（写盘链路本身可用）；另三个在 24 毫秒内被批量重写为 `disabled:false` 且标记全无，DB `updated_at` 分别早于文件 mtime —— 证明最后一笔不经 MySQL，是插件自身周期性落盘写回了已被宿主重建过的脏文档。
- 修复: `persistCounterDelta`（watchdog 周期性落盘）在写盘前调用 `restoreFailoverMarkersIntoDoc` 补齐 `failover_disable` / `_model` / `_at` 三键。补写条件严格限定为「本进程写过禁用」且「盘上确实 `disabled:true`」——前者防止替用户手动禁用或额度耗尽禁用伪造归属，后者防止把已恢复的账号重新标成禁用。`at` 时刻从内存新增的 `failoverDisableAtLocal` 取，保证重建的标记仍是原始禁用时刻。
- 面板: 新增 `failover_unconfirmed` 字段。盘上写着禁用而宿主列表仍 `enabled` 时，徽标显示「写盘未生效·仍在接流量」而不是「10 分钟探活中」。
- 验证: 新增 `failover_marker_restore_test.go` 5 用例；变异验证（去掉本地归属判据 / 断开 `persistCounterDelta` 的补标记调用 / 丢弃原始禁用时刻 / 面板判据忽略宿主状态）全部 KILLED；cgo-shim build+vet+test 全绿；gofmt 干净。
- 涉及文件: `counter.go`、`failover_disable.go`、`panel.go`、新增 `failover_marker_restore_test.go`

## 0.1.29

### Refactor - 移除失败冷却前置探活，与国际版对齐

- 背景: 0.1.24 从国内版移植「失败即写盘禁用 + 探活解禁」时，一并带上了国内版已于 2026-10-22 删除的冷却探活（`cooldown_probe*.go`），导致国际版同时跑两条恢复通道——内存冷却到期前 20 秒回放一次（1 秒 tick），盘上禁用账号每 10 分钟回放一次。两条都对同一账号发请求、判据不同，且 `failover_disable.go` 的头注释早已写明该机制已移除，注释与实现不一致。
- 删除: `cooldown_probe.go`、`cooldown_probe_test.go`、`cooldown_probe_cycle_test.go`；`main.go` 的 `init()` 不再启动 `cooldownProbeLoop`。恢复通道收敛为唯一一条：10 分钟禁用探活，只回放失败模型，探通才解禁。
- 补齐移植时漏掉的路由判据: `isAccountCoolingDown` 增加「本进程已写盘禁用」这层判据。国内版有、国际版缺失，后果是内存阶梯封顶 10 分钟到期后，插件会把一个盘上仍 `disabled:true` 的账号判为可用——直到禁用探活恢复它为止，这期间路由判据与宿主实际状态不一致。
- 注释对齐: `accountFailover.go`、`failure_class.go`、`model_circuit.go`、`stream.go`、`main.go` 中指向「冷却探活到期前回放」的说明统一改为禁用探活口径。
- 测试: `model_circuit_test.go` 三个冷却探活用例改写为禁用探活版（`TestModelBlockedDualWritesCooldownAndDisable` / `TestProbeSuccessClearsBothCooldownAndDisable` / `TestProbeFailureKeepsAccountDisabled`），并补回国内版已有的 `TestAccountLevelFailureDualWritesCooldownAndDisable`、`TestRepeatedFailuresDoNotRewriteDisk`。
- 变异验证: 临时移除 `isAccountCoolingDown` 中新增的写盘禁用判据 → 相关用例立即 FAIL；还原后全绿，确认该判据确实被测试覆盖。
- 涉及文件: 删除 `cooldown_probe.go` / `cooldown_probe_test.go` / `cooldown_probe_cycle_test.go`；修改 `accountFailover.go`、`failure_class.go`、`main.go`、`model_circuit.go`、`model_circuit_test.go`、`stream.go`、`VERSION`。

## 0.1.28

### Feature - 面板不再自动刷新，默认只展示持久化积分

- 背景: 接 0.1.26/0.1.27 的积分持久化后，面板打开仍会自动触发一轮全量后台刷新（`enterPanel` → `POST /refresh`），并每 10 分钟定时再刷一轮，随后 2s 轮询 `/refresh/status`。账号规模后续会明显变大，这个「打开即对全池打一轮上游」的成本随账号数线性增长，且多数时候用户只是想看一眼余额。
- 改为: 面板打开只渲染后端已有数据（`accountCache` 优先，缺失时用盘上 `credits_snapshot` 兜底），不再发任何刷新请求，也不注册定时刷新器。要看最新积分时点卡片上的「刷新」——该按钮走 `GET /credits?auth_index=`，只刷一个账号。
- 连带清理: 随自动刷新一起失效的死代码整体移除——卡片刷新三态（`data-refresh-state` / `.ref-tag` CSS）、顶部「后台刷新中 N/M」进度、2s 状态轮询、`startBackgroundRefresh` 及其 429 退避，以及仅供静默刷新使用的 `api()` `__silent` 通道。后端 `POST /refresh`、`GET /refresh/status` 与 10 分钟 watchdog 巡检按用户裁定**保留不动**（巡检同时承担定时探活与「测试」标签维护）。
- 修复（移除自动刷新暴露的三处连带缺陷）:
  1. **手动刷新不落盘**: `handleCreditsQuery` 取到新积分后只更新内存，没打持久化标记。自动刷新在时可被后续 flush 顺带写盘，移除后面板唯一的上游取数入口不再写盘 → 下次打开仍显示旧快照。现在取到即 `tagCreditsPersist` + `flushCreditsSnapshots`。
  2. **签到积分不落盘**: 签到新增积分包后同样只更新内存，重启即丢。自动巡检路径补同样的打标与落盘。
  3. **缓存过期 GC 会掏空活账号**: `buildDashboardEx` 原本删除 `fetched` 超过 4×TTL（3 分钟）的条目。该策略依赖「面板一打开就全量刷新补回」，移除后能补数据的只剩 10 分钟巡检，两次巡检之间打开面板会让 plan / 签到态越刷越空。现改为只回收「账号已从宿主列表消失」的残留（抽成 `pruneAccountCacheForLive`）。
- 顺带修正: 默认渲染分支不再调用会打上游的 `resolveRegisteredState`，改用新增的纯缓存版 `cachedRegisteredState`；否则账号越多，打开面板的上游请求越多，与本次目标直接冲突。真实注册态探测仍由显式刷新与「补注册」按钮承担。
- 面板文案: 无快照账号不再显示会永久转圈的「加载中…」，改为「暂无积分数据，点「刷新」获取」。注意判据只认「没有快照对象」——三项全 0 是真实零余额（0.1.25 已确认零积分仍可用），仍照常渲染为「可用 0」。
- 测试: 新增 `test/workbuddy-ai/panel_no_auto_refresh_repro.mjs`（Node vm 真实执行面板 JS，断言打开面板零刷新请求、无长周期定时器、单卡刷新仍生效、零余额不被误判为无数据）；新增 `panel_cache_test.go`（渲染路径不触网 + 活账号缓存不被过期清除 + 渲染路径确实调用缓存版）；`credits_persist` 接线审计期望上调为 tag×2 / flush×3。
- 变异验证: ①把 `startBackgroundRefresh` 与 10 分钟定时器加回面板 → 前端回归 6 条断言 FAIL；②删掉手动刷新的打标与落盘 → 接线审计 FAIL（tag 1/2、flush 2/3）；③恢复按 `fetched` 年龄删缓存 → `TestPruneAccountCacheKeepsLiveStaleEntry` FAIL；④把渲染路径换回 `resolveRegisteredState` → 首轮**存活**（纯函数单测覆盖不到调用点），补 `TestDashboardRenderPathUsesCachedRegistration` 后捕获。
- 涉及文件: 修改 `panel.html`、`panel.go`、`credits_handler.go`、`checkin.go`、`credits_persist_test.go`、`main.go`、`VERSION`；新增 `panel_cache_test.go`、`test/workbuddy-ai/panel_no_auto_refresh_repro.mjs`。

## 0.1.27

### Fix - 积分快照在备注刷新时被白名单重建抹掉（0.1.26 的补漏）

- 背景: 0.1.26 把积分写进顶层键 `credits_snapshot` 后，生产实测发现文件里该键会被周期性清除。根因是 `buildAuthFileJSON` 走**白名单重建**——只输出 `type/provider/logo/disabled/note/auth/account` 加 `extra`，任何未显式搬运的顶层键都会消失。`lifecycle.syncAuthNote` 在 4 小时巡检里 routinely 重建文档，于是「刚持久化的积分」最多存活一个巡检周期。
- 修复: 把快照搬运并入既有的 `putFailoverMarkersIntoExtra`，与 failover 三个标记统一走同一条搬运路径。这样所有 `buildAuthFileJSON` 调用点**自动**受保护，不需要每个调用点各记一份键清单——少记一处就是一次静默丢数据。
- 新增 `creditsSnapshotRawFromJSON`：按原始 JSON 值搬运而非反序列化成 `*creditsSummary` 再序列化，避免 `omitempty` 让空包列表在往返中消失。
- 测试: `TestCreditsSnapshotSurvivesWhitelistRebuild` 锁住「重建后快照与 failover 标记都在、数值不漂移」；`TestPutFailoverMarkersNilWhenNothingToCarry` 保住「无可搬运键返回 nil」的既有语义（新登录取依赖它）。变异验证：删掉快照搬运后该用例立即 FAIL。
- 涉及文件: 修改 `failover_disable.go`、`credits_persist_test.go`、`main.go`、`VERSION`。

## 0.1.26

### Feature - 积分快照持久化（照搬计数器的内存优先 + 盘上备份模型）

- 背景: 积分原本只活在 `accountCache`（纯内存 `sync.Map`），容器重启或插件热重载后全丢，面板首屏积分列退回「加载中…」，要等一轮上游刷新才恢复。同插件的成功/失败计数早已有 `success_count` / `failed_count` 落盘 + 启动回读，积分缺这一层。
- 落盘: 新增顶层键 `credits_snapshot`，由 `foldCreditsSnapshotIntoDoc` 并入物理 auth JSON，**保留其余所有顶层键**（禁用标记、计数器、备注等）。走 `persistAuthDirect` 而非 `host.auth.save`——后者按宿主类型重建记录，会丢掉它不认识的键。
- 启动回灌: `loadCreditsFromDisk` 在 watchdog 启动时紧跟 `loadCountersFromDisk` 执行，把盘上快照写回 `accountCache`，使面板首屏立刻有数字。`fetched` 取当前时间，避免刚回灌就被 45s TTL 判为过期。
- 落盘节奏: watchdog tick（默认 10 分钟）调用 `flushCreditsSnapshots`；另在 refresh runner 每轮刷新收尾时补一次，让「刚重启就取到的新积分」不必等满一个 tick 才进盘。
- 面板兜底: `/accounts` 在 `fetchCredits=false` 且缓存缺失时直接读盘上快照并顺手回灌缓存，覆盖「刚重启」「缓存被 4×TTL GC 清掉」两种窗口。
- 幂等与新鲜度契约: 积分是**快照**不是累加量，故用 `serial` / `persistedSerial` 对齐而非增量折叠。`ensureCreditsPersistLoaded` 在内存已有更新快照时**保留内存值**，绝不让盘上旧值覆盖实时数据；`seedCreditsCacheFromDisk` 同样只填空缓存、不覆盖已有条目。
- 测试: 新增 `credits_persist_test.go` 共 12 例——解析四形态（缺失/坏 JSON/空账本/零余额有用量）、落盘保留既有键、坏 JSON 容忍、nil 快照不写、serial 递增、回灌不覆盖新值、幂等、读取优先级、round-trip 保留积分包。另加 `TestCreditsPersistWiringIsPresent` 静态审计（扫生产源码、排除定义行与注释），守护五个接缝不被静默删除。变异验证：盘上值覆盖内存、覆盖已有缓存、删掉打标调用三处回退分别被对应用例捕获。
- 涉及文件: 新增 `credits_persist.go`、`credits_persist_test.go`；修改 `cache.go`、`watchdog.go`、`refresh_runner.go`、`panel.go`、`main.go`。

## 0.1.25

### Fix - 移除「耗尽」标签与按额度排除逻辑（零积分同样可用）

- 背景: WorkBuddy AI 账号即使积分为 0 也能正常推理，但插件沿用了国内版的额度语义——面板打「耗尽」红标、调度与换号按剩余额度排除候选、`lifecycle_auto` 把耗尽账号自动禁用。用户实测 `luode0322@gmail.com`（free，已用 100/100）被标「耗尽」且不再承载流量，与实际可用性冲突。
- 路由: `scheduler.go` 候选过滤、`active_auth.go` 的 `accountRoutable` / `ensureDefaultActiveAuth`、`session_auth.go` 会话可用性、`failover_retry.go` 同请求换号候选，全部移除积分判据。零积分账号正常参与路由与会话粘性；积分仅保留为排序依据（高积分优先，未测排最后）。
- 生命周期: 删除 `disableAuth` / `deleteAuth` / `applyExhaustedPolicy` / `lifecycleActionFor` / `shouldReenable` 全套按额度禁用删除逻辑；执行器硬额度错误（402 / 额度文案）只做失败冷却记账，不再触发禁用。新增一次性解禁：盘上带 `exhausted_disable` 标记的历史账号由其自动恢复为 `disabled:false` 并清除标记；`manual_disable` 与无标记禁用保持不动。
- 面板与 API: 移除「耗尽」徽标、「耗尽」过滤器、「低额保护」徽标与统计项，`/accounts` 与 `/credits` 不再下发 `exhausted` / `low_credits`，汇总不再输出 `exhausted_count`。「可用」口径收敛为「未打测试标签」。
- 配置: 移除 `min_routable_credits` 解析（存量配置写该键将被忽略，不再影响任何行为）；`lifecycle_auto` 描述改写为备注维护 + 历史标记解禁。
- 测试: 新增零积分可路由回归（调度保留选中项、全池零积分仍 handled、会话粘性不受额度影响、面板选中不跳过零积分）；`shouldReenableLegacyExhausted` 判据新增 6 组用例（含 manual 优先、无标记不认领）。变异验证：注入「零积分排除」「accountRoutable 判零」「manual 不再优先」三处回退，分别被 3 / 5 / 1 个用例捕获。
- 涉及文件: 修改 `policy.go`、`scheduler.go`、`active_auth.go`、`session_auth.go`、`failover_retry.go`、`lifecycle.go`、`billing.go`、`panel.go`、`panel.html`、`credits_handler.go`、`usage_config.go`、`main.go`、`main_test.go`、`scheduler_test.go`、`session_auth_test.go`、`routing_exclusion_test.go`、`min_routable_credits_test.go`；新增 `lifecycle_legacy_test.go`。

## 0.1.24

### Feature - 对齐国内版：连续使用轮换、失败即写盘禁用 + 探活解禁

- 背景: 国际版此前只有「冷却」一层，缺少国内版已上线的两项能力：单账号长期承流无让位机制、账号级失败只冷却不落盘（宿主重启后失效）。本次按国内版语义补齐，积分分级体系按产品裁定不同步。
- 连续使用轮换（新增 `usage_rotation.go`）: 单个账号**连续**承流满 `rotation_serve_minutes`（默认 60）后主动让位，进入 `rotation_cooldown_minutes`（默认 60）冷却，后续请求改由其它账号承接。计时取「连续使用」——距上次使用超过 `rotation_idle_reset_minutes`（默认 10）即视为新一轮。因换号发生在插件入口而非依赖宿主 selector，**已绑定会话同样生效**。防抽干：冷却前若除本号外池内已全部冷却，先按冷却结束时间放开一半（向上取整）。
- 轮换接线覆盖: 调度候选过滤、同请求换号候选（`pickNextAuthForModel`）、执行入口前置拦截（非流式与流式各一处）、成功路径打点（非流式 / 同步流式 / 异步流式三条）。
- 失败即写盘禁用（新增 `failover_disable.go`）: 账号级失败除写内存冷却阶梯外，同时把 `disabled:true` + `failover_disable` 标记写入物理 auth 文档；每 10 分钟串行遍历被本机制禁用的账号，回放**失败当时的模型**探活，成功即解禁。只认自己写的标记，manual / exhausted 一律不接管。
- 顺带修复三个既有缺口（迁移测试暴露）:
  1. **后台刷新会静默解封禁用号**：原 `toAuthData(sa)` 固定回 `disabled:false`，禁用中的号被一次 token 刷新绕开探活直接解封。改为沿用盘上禁用状态并搬运标记。
  2. **7 个白名单重建调用点会抹掉 failover 标记**：`buildAuthFileJSON` 不搬运标记会让探活循环认不出被禁用的号（静默遗忘）。已补齐 `credits_handler`、`lifecycle`（4 处）、`management`。
  3. **失败记账未触发写盘**：`recordFailureScoped` 原先只写内存冷却，现拆出 `recordCooldownScoped` 作为纯内存写入，外层补上写盘调用。
- 配置项（4 个，全部可在面板配置）: `rotation_enabled`（默认 true）、`rotation_serve_minutes`（60）、`rotation_cooldown_minutes`（60）、`rotation_idle_reset_minutes`（10）。`serve` 或 `cooldown` 填 0 等同关闭。
- 测试护栏: 新增 `failover_disable_test.go`（含「失败记账必须触发写盘」接线用例，已做变异验证确认能捕获断线）与轮换相关用例。
- 涉及文件: 新增 `usage_rotation.go`、`failover_disable.go`、`failover_disable_test.go`；修改 `main.go`、`scheduler.go`、`stream.go`、`failover_retry.go`、`accountFailover.go`、`lifecycle.go`、`oauth.go`、`management.go`、`credits_handler.go`、`usage_config.go`。

## 0.1.23

### Fix - 客户端标识对齐真实客户端：UA 改为 `WorkBuddy/<版本>`、按日同步版本号、补 X-IDE-Version

- 背景: 插件长期发送 `User-Agent: CLI/2.63.2 WorkBuddy/2.63.2`。从官方 CLI 产物反查确认上游真实 UA 形态是 `${X-IDE-Name}/${版本}`，双产品名前缀的写法在当前 bundle 中已不存在；且 `2.63.2` 停留在 2026-03-17，落后当时最新版 181 个稳定版。
- UA: 改为 `WorkBuddy/<产品版本>`，品牌名与 `X-IDE-Name` 复用同一常量 `ideNameHeaderValue`。
- 版本来源: 官方 COS `releases/latest` 每 24 小时拉取（24h + ≤30min 抖动），npm registry 备用；失败保留当前值，兜底编译期常量 `builtinClientVersion`。
- 安全边界: 只升不降，只接受三段纯数字，拒绝预发布后缀与 `v` 前缀。
- X-IDE-Version: 补上并固定 `0.0.0`（该字段是宿主 IDE 版本语义，独立客户端无宿主 IDE；与 UA 产品版本号是两套语义，有专项不变量测试守护）。
- 配置项: 新增 `client_version`，留空每日自动更新，填写则钉死。
- 覆盖点: `commonHeaders`、`backendHeaders`、模型发现链路三处头部构造。
- 涉及文件: `main.go`、`models.go`、`usage_config.go`、新增 `client_version.go` 与 `client_version_test.go`。

## 0.1.22

### Fix - 补齐会话追踪头，修复国际版部分账号 11128

- 变更要点:
  1. 现象：国际版部分账号聊天返回 `HTTP 400 / code 11128`（request illegal，未通过渠道校验），同一出口与同一模型下只有部分账号持续失败。
  2. 根因：`backendHeaders` 缺少上游渠道校验所要求的会话追踪头，请求被判为非法来源。
  3. 修复：在 `backendHeaders` 统一补齐 `X-Conversation-ID`、`X-Conversation-Request-ID`、`X-Conversation-Message-ID`、`X-Root-Request-ID` 四个头；用标准库生成 UUID v4，根请求 ID 与当前请求 ID 关联。普通聊天、流式、换号重试与主动探活共用该入口，不新增依赖，不改 UA / 模型 / 提示词 / 账号配置。
  4. 边界说明：本修复针对已复现的渠道校验失败，不把所有 11128 归为同一原因（账号级 11128 仍走既有账号×模型冷却）。
  5. 新增回归用例校验四个头存在、UUID v4 格式与跨请求唯一性。
- 涉及文件: `main.go` `conversation_headers_test.go` `VERSION`

## 0.1.21

### Fix - 11128 模型级拦截并入账号×模型冷却，移除独立熔断

- 变更要点:
  1. 根因：`classifyUpstreamFailure(400, 11128)` 返回 `failureScopeNone`——11128 从未进入冷却体系。旧实现另建独立熔断状态机（跨 3 账号命中 → 打开 60 秒闸门），但该闸门只拒绝请求、**不改变路由**，宿主仍把请求派给已被拦截的账号×模型，且逐条在本地失败（生产实测 duration 55–160ms），形成「一整片账号全失败」的记录。
  2. 改造：11128 归入 `failureScopeAuthModel`，写入账号×模型冷却，由既有阶梯（60s×次数、上限 10 分钟）与冷却探活复用同一套恢复验证；`model_circuit.go` 由状态机降为记账薄（`noteModelBlockedHit` / `resetModelBlockedState`），独立熔断状态与 `model circuit open` 短路闸门全部删除。
  3. 探活覆盖模型维度：`cooldownProbeTargets` 同时挑账号级与账号×模型级冷却，同一账号多条记录按归一化键去重、只探最近到期那条；探活成功按候选来源精确清除对应维度（模型级成功不清账号级冷却）。
  4. 探活周期标记改用归一化键：生产日志证实同一账号以原始键与别名键成对存在时会被重复探测（间隔约 1 秒），修复后按 `normalizeFailoverKey` 统一标记。
  5. 探活调度参数：提前量 5s → 20s、粒度 5s → 1s。原组合下窗口宽度恰等于 tick 间隔，窗口内只落得进一个 tick，一旦被「上一轮未结束就跳过」吃掉，该冷却周期永不再被探测；现窗口内 20 个机会，并新增 `TestCooldownProbeIntervalFitsWindow` 防回退。

- 涉及文件: `failure_class.go` `model_circuit.go` `accountFailover.go` `cooldown_probe.go` `main.go` `stream.go` 及对应测试

## 0.1.19

### Fix - 正文已泄漏的断流改为 length 收尾（new-api 可恢复计费）

- 变更要点:
  1. 根因：0.1.18 只解决了「仅思考分片时换号」，但**正文已发出后断流**仍走 `streamEmitError` 发 `event: error`。宿主 `forwardResponsesStream` 对非 Codex 客户端只输出 `event: error`（`writeTerminalError`），而 new-api 的 `OaiResponsesStreamHandler` 只从 `response.completed / incomplete / done / failed / cancelled` 提取 usage；`event: error` 不在其列 → 走正文估算兜底，但正文为空时 `CompletionTokens=0` → 打出「上游没有返回计费信息，无法扣费」并 `$0`。
  2. 收尾策略改为合成终止分片：正文已泄漏且无法换号时，不再发 error，改为 emit 一个 `finish_reason=length` 的空 delta 分片并正常关流。宿主补 `[DONE]` 后，转译层 `incompleteByFinishReason` 把 `length` 映射为 `response.incomplete`（含 `incomplete_details.reason=max_output_tokens`），该事件属终态（`responsesSSETerminalEvent`）不会触发 502 兜底。
  3. 计费恢复链路：new-api 收到 `response.incomplete` 后从终态事件提 usage；若无 usage 则回退到 `response.output_text.delta` 累计正文估算（`relay_responses.go:146`），正文已泄漏场景可正常出 token。
  4. 语义边界：**只有正文已泄漏才合成 length**；零泄漏或仅思考分片仍走换号，换号失败仍透传 error（保持可观测性，不把真实失败伪装成成功截断）。
  5. 同步路径（`StreamID == ""`）不改：宿主 `rpcPluginAdapter.ExecuteStream` 恒填 `StreamID`（`rpc_client_stream.go:16`），该分支仅为防御性 fallback；其调用方在 `err == nil` 时把请求记为成功，若在此合成终止分片会让截断在 dashboard 上伪装成成功。
- 验证: 新增 `TestBuildStreamTerminalChunk`（校验 object/model/finish_reason=length/空 delta/不被判为内容泄漏）与 `TestBuildStreamTerminalChunkFraming`（SSE 前缀差异）；两次变异反证精确命中（`finish_reason` 改 `stop` → 1 例 FAIL；`delta` 改非空 → 1 例 FAIL）；cgo-shim build/vet/test 全绿。
- 已知代价: 客户端会看到「成功但内容被截断」的 incomplete 状态，而非显式错误；这是保留已生成内容的必然取舍，日志侧仍有 `publishUsage(failed=true)` 记录可追溯。
- 依据: 用户裁定「traework 式收尾作为正文已泄漏分支的补充」；宿主与 new-api 链路已逐行核验（`responsesSSETerminalEvent`、`buildResponsesCompletedEvent`、`relay_responses.go:91-153`）。
- 涉及文件: workbuddy-ai/policy.go、workbuddy-ai/stream.go、workbuddy-ai/stream_read_error_failover_test.go、workbuddy-ai/main.go、workbuddy-ai/VERSION

## 0.1.18

### Fix - 断流分级换号（补齐 0.16.5 同源修复）+ 断流不再误伤账号冷却

- 变更要点:
  1. 根因：本插件此前**完全没有断流换号路径**——`pumpUpstreamStream` 的 `scanner.Err()` 分支只记录失败并透传错误，同步路径同样直接返回；连零泄漏场景也不会换号。同时错误信封无 `http_status`，宿主无法据此跨 provider 轮转。
  2. 补齐断流识别与分级换号：新增 `isStreamReadError` / `shouldRotateOnStreamReadError` / `streamChunkHasContent` / `streamChunksHaveContent`，异步与同步两条路径均在「正文零泄漏」时换号续试。
  3. 细化泄漏语义：仅思考分片已下发时打 `reasoning only, no content` 标记并允许换号；正文已发出时打 `after partial output`，抑制换号与状态码。避免 qwen-3.8-flash 在 `reasoning_effort=max` 下思考阶段断流被误判为不可重试。
  4. 信封补 502：新增 `envelopeHTTPStatusForError`，断流时携带 `http_status=502`，让宿主识别为网关失败并可跨 provider 轮转。
  5. 断流不再对账号记账：断流是上游网络/服务抖动，与账号凭据健康度无关，移除 `noteAccountFailure(curAuthID, 0, ...)`，避免健康账号被阶梯冷却。
- 验证: 新增 `TestIsStreamReadError`（8 例）、`TestShouldRotateOnStreamReadError`（10 例，含「仅思考分片仍可换号」「正文已泄漏不换号」）、`TestStreamChunkHasContent`（11 例）；变异反证（守卫退回 `emitted`）精确命中 1 例；cgo-shim build/vet/test 全绿。
- 已知代价: 思考阶段换号会让客户端看到两段思考摘要（宿主 ABI 无清空已发内容通道）。

## 0.1.17

### Fix - 账号故障冷却改为 30s 递增阶梯、上限 10 分钟

- 变更要点:
  1. 根因：`failoverCooldownFor` 此前对所有失败一律返回固定 15 秒，无法区分「偶发单次抖动」与「账号持续不可用」。连续失败时账号每 15 秒就被重新拉回路由、再次失败，形成「快速轮转但始终打不通」的抖动，既浪费配额也放大上游压力。
  2. 冷却窗口改为随连续失败次数线性递增：`30s × 连续失败次数`，在 10 分钟封顶（`failoverCooldownLadderCap = 10min / 30s = 20` 档）。偶发单次失败只冷 30 秒，持续失败的账号逐步退到 10 分钟，一次成功即清零回落。
  3. 软失败与硬失败共用同一计数阶梯：429 无额度标记、软限流文案、零字节断流三类瞬时限流形态，此前只做固定冷却、不推进连续失败计数；现统一计入阶梯，与硬失败口径一致。
  4. 阶梯时长按「先比较后相乘」计算，避免计数极大时整数溢出。
  5. 回归用例补强：`TestFailoverCooldownFor_Ladder`（含封顶档位）、`TestRecordAccountFailure_LadderCooldown`、`TestRecordAccountFailure_LadderCapsAtMax`。
- 边界说明: 业务类 4xx（400 等）仍不计入阶梯。
- 涉及文件: workbuddy-ai/accountFailover.go、workbuddy-ai/accountFailover_test.go、workbuddy-ai/policy.go、workbuddy-ai/stream.go、workbuddy-ai/keepalive.go、workbuddy-ai/retry_config.go、workbuddy-ai/main.go、workbuddy-ai/VERSION

## 0.1.16

### Feat - 国际版 OAuth 授权后自动补注册地，修复新账号无可用额度

- 变更要点:
  1. 修复根因：插件以 `platform=CLI` 调 `auth/state`，官方登录页据此主动跳过注册地选择页，新账号以 `areaInfoComplete=false` 落盘，云账号未注册、无额度池（面板表现为 plan 为空、可用积分 0）。
  2. 新增 `registration.go` 补注册链路：查 `areaInfoComplete` → 按出口 IP 推导注册地（`CN` 映射为 `HK`）→ 取国家完整条目 → 提交注册地 → 注册云账号 → 尽力领试用包，全流程 Bearer 鉴权，无需官方客户端或浏览器会话。
  3. 授权钩子接入：`handlePollLogin` 在返回凭证前调用 `ensureAccountRegistered`，已注册账号零额外调用直接跳过；补注册失败只记录状态、不阻断授权落盘（授权本身已成功）。
  4. 面板状态透出：`wbAccount` 新增 `registered` 字段，无 plan 时才探测注册态并回写缓存；新增「未注册」徽标与「补注册」按钮，对应管理路由 `POST /register`。
  5. 新增 `registration_test.go` 六个用例（嵌套 JSON 解包、CN→HK 映射、已注册跳过、完整链路、提交失败、UID 缺失），并完成 CN→HK 哨兵反证。
- 涉及文件: workbuddy-ai/registration.go、workbuddy-ai/registration_test.go、workbuddy-ai/oauth.go、workbuddy-ai/management.go、workbuddy-ai/credits_handler.go、workbuddy-ai/panel.go、workbuddy-ai/panel.html、workbuddy-ai/cache.go

## 0.1.15

### Chore - 定时探活降频至 4 小时并修正失败账号节流缺陷

- 变更要点:
  1. `defaultActivePingInterval` 由 30 分钟放宽至 4 小时：真实推理与探活共享账号调用配额，探活只服务 `test_failed` 标签的健康判定，30 分钟一轮过于频繁。
  2. 修正失败账号节流缺陷：`recordActivePing` 由「仅成功时刷新」改为「无论成败都刷新」。此前失败账号不计时，会在每个 watchdog tick（10 分钟）被反复全量重测，反而比健康账号更频繁地消耗账号配额。
  3. 新增 `TestDoActivePingFailureStillThrottles` 回归用例：断言失败后立即再次调用被节流拦截、不再发起模型请求。
- 涉及文件: workbuddy-ai/active_ping.go、workbuddy-ai/active_ping_test.go

## 0.1.14

### Feat - max_tokens 统一 32768 最低输出底线 + 定时探活改全量模型按序测试

- 变更要点:
  1. 设立 `minMaxTokensFloor=32768` 统一最低输出底线：规格表兜底 `ReasoningMax` 由 8192 对齐至 32768；`computeAdaptiveMaxTokens` 四个出口全部经 `applyMaxTokensFloor` 收敛，杜绝任何路径回落到 32768 以下的过小输出上限。
  2. 广播层同步：`models.go` 的静态模型列表与 `maxOutputTokens()` 输出的 `MaxCompletionTokens` 一并保底。
  3. 定时探活改为全量模型按序测试：废除「随机取 ≤5 个」与整轮预算熔断，`doActivePing` 取该账号全部候选模型依次测试；任一成功即判定健康并立即终止本轮（清 `test_failed`），仅当全部失败才打标签。
  4. 探活负载 `max_tokens` 经 `applyMaxTokensFloor` 抬升。
  5. 新增 `TestDoActivePingAllModelsBeyondLegacyCap` 回归用例。
- 涉及文件: workbuddy-ai/model_specs.go、workbuddy-ai/models.go、workbuddy-ai/active_ping.go、workbuddy-ai/*_test.go

## 0.1.13

### Fix - 修复官方规格自适应 max_tokens 未随 0.1.12 二进制发布（内嵌 vcs.revision 取证）

- 变更要点:
  1. 根因：0.1.12 发布 tag (`workbuddy-ai-provider-v0.1.12`) 指向 commit `5f12b41`，早于自适应引擎提交；构建产物内嵌 `vcs.revision=5f12b41`，二进制符号探针中 `computeAdaptiveMaxTokens` / `model_specs.go` 全部 MISS——线上运行的是旧的写死 128k 实现。
  2. 本版重新打包发布，使 `model_specs.go` 官方规格矩阵与 `computeAdaptiveMaxTokens` 真正进入线上二进制：未传补齐官方最大值，推理模型在 <= 8192 时放宽至 ReasoningMax，超限截断。
  3. 验证方式：构建产物内嵌 `vcs.revision` 必须指向本版提交，且二进制符号探针须命中 `computeAdaptiveMaxTokens`。

## 0.1.12

### Feat & Fix - 设立安全缓冲额度红线 (minRoutableCredits=20)、健康平摊轮询与官方规格自适应 max_tokens

- 变更要点:
  1. 设立安全缓冲额度红线 (`min_routable_credits`，默认 20，可配置)：剩余额度 `< 20` 的账号视为低额保护态，不再分配新推理流量。
  2. 调度策略逆转：废除残血优先（Low-Credit-First）升序排序，在 `scheduler.pick` 初筛中硬排除低额与耗尽账号，存活健康候选平摊轮询（Round-Robin）。
  3. 请求内换号链过滤：`pickNextAuth` 跳过 `remain < min_routable_credits` 账号；`hardCreditMarkers` 补齐 `exceeded the quota` 与 `14018` 触发换号重试。
  4. 按模型官方规格自适应计算 `max_tokens`：引入 `model_specs.go`，未传补齐官方最大值，推理模型在 <= 8192 时放宽至 ReasoningMax，超限截断，根治推理模型 token 耗尽问题。
  5. 面板状态与视觉对齐：新增 `low_credits` 字段与「低额保护」黄色徽标展示。

## 0.1.11

### Feat - 补齐 checkin_auto 配置声明与全套路由与基础设施回归单测

- 变更要点:
  1. 补齐 `main.go` 中 `ConfigFields` 的 `checkin_auto` 配置字段声明，打通宿主管理界面对国际版自动签到调度器的可视化配置。
  2. 全面补充 11 套核心单测资产（涵盖会话粘性路由、低积分优先调度、全灭 defer、计数持久化、Token 保活、测试标签与看门狗）。
- 涉及文件: workbuddy-ai/main.go、workbuddy-ai/VERSION、workbuddy-ai/*_test.go
