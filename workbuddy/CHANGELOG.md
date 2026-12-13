# Changelog

## 1.2.2 (2026-12-14)

### 修复：令牌续期实际间隔可达 12 小时，改为稳定落在 7~8 小时

背景：1.2.1 的续期口径是「阈值 8h + 判定点每 4 小时一档（挂在 4 小时签到 tick 上）」。判定是离散采样 —— 实际刷新间隔 = 阈值 + 采样间隔，所以间隔必然落在 (8h, 12h]。生产实测印证：00:52 手动刷新后，04:00 与 08:00 两轮都判「not due」，下一次刷新在 12:00（≈11.1h），直接违反用户口径「每 8 小时至少主动续一次」。这不是配置问题，是「单阈值 + 粗采样」在数学上就不成立。

- **判定粒度提到每小时**：新增 `keepaliveCheckInterval`（1h）与每小时一个的检查点网格（`keepaliveCheckHours`），并新增独立的 `keepaliveLoop`（每分钟 tick、每小时命中一个检查点、带实例守卫）。原先续期挂在 4 小时签到 tick 上，只有六个唤醒点，采样间隔压不下来。
- **阈值 = 承诺间隔 − 判定粒度**：新增 `keepaliveRefreshThreshold()`（8h − 1h = 7h）。判定点每小时一个，从「满阈值」到「下一次判定点」最多再等 1h，因此**实际刷新间隔稳定落在 [7h, 8h]**，严格满足「每 8 小时至少主动续一次」。
- **8h 红线不可突破**：`keepaliveActiveInterval()` 把配置值夹到 `maxKeepaliveActiveInterval`（8h）。配置填 24 也只生效 8h —— 用户口径是上限而非目标值。
- **可观测**：`/keepalive/status` 增加 `check_interval_hours`、`requested_interval_hours`（配置原值）、`refresh_threshold_hours`（内部阈值），`active_interval_hours` 恒为实际生效的承诺间隔。生产可直接核对三者是否一致。
- **手动「保号刷新」修复**：此前手动路径复用定时轮的到期判定，点下去会对所有账号返回「not due for refresh yet」——按钮等于无效；且手动路径还额外被 `token_keepalive` 开关挡住。现改为 `runTokenKeepalive(force bool)`：定时轮 `force=false` 走判定，手动全量 `force=true` 强制刷新，不受判定与开关限制（开关只管定时轮）。
- **上游实际刷新次数**：1.2.1 是「4 小时判一次、满 8 小时才刷」——稳态下实际约 2 次/天，但间隔可达 12h；本版实际约 3 次/天（间隔 7~8h）。刷新次数略增，但每次都落在承诺窗口内，覆盖密度更高、间隔上限可控。
- **测试**：新增 `TestKeepaliveActualGapBounded`（按真实判定网格枚举刷新相位，断言实际间隔 ≤8h）、`TestKeepaliveCheckGridMatchesGranularity`（网格间距与声明粒度一致、阈值+网格 ≤承诺间隔）、`TestKeepaliveActiveIntervalClamped`（8h 夹取）、`TestRunTokenKeepaliveForceBypassesDueCheck` 与 `TestRunTokenKeepaliveManualIgnoresToggle`（手动强制语义）。变异验证：阈值不回退采样补偿 / 判定网格退回 4h / 移除 8h 夹取 / force 语义失效 全部被 KILLED。
- 涉及文件: keepalive.go / keepalive_refresh_interval_test.go / checkin.go / main.go / VERSION

## 1.2.1 (2026-12-14)

### 变更：令牌续期改为「每 8 小时主动续一次 + 到期前 24h 临期兜底」

背景：workbuddy 原先是每 4 小时无条件全量刷新。生产实测 access token 有效期约 28 天、refresh token 更长，4 小时全量刷属于过度调用；同时它缺少「续期基准」这一可观测事实，无法回答"上次什么时候续的"。本次与 traework 统一口径：按「距上次成功续期」判定，而不是按固定节奏无脑刷。

- **续期判定**：新增 `keepaliveDue` —— access token 到期前 24h 临期兜底，或距上次成功续期满 8 小时（`keepalive_interval_hours` 可配）即刷新；到期时间未知按保守处理，保持旧的全量刷行为。
- **续期基准落盘**：新增顶层 `refreshedAt`（unix 秒），续期成功后写盘；`mergeAuthDoc` 保留该键与其它全部顶层键（`disabled`/`note`/`manual_disable` 等不被擦）。
- **调度不变**：仍每 4 小时（00/04/08/12/16/20）一轮触发，判定在轮内生效；手动「保号刷新」仍强制刷新全部账号。
- **行为变化提示**：定时刷新频率由每 4 小时降为每 8 小时（上游调用量减半）。若线上出现 Keycloak 12153 离线会话失效变多，把 `keepalive_interval_hours` 调回 4 即可恢复原节奏，无需改代码发版。
- **可观测**：`/keepalive/status` 增加 `active_interval_hours`。
- 涉及文件: keepalive.go / main.go / authfile.go / usage_config.go / keepalive_refresh_interval_test.go / VERSION
## 1.2.0 (2026-12-14)

### 变更：账号失败处置从「写盘禁用 + 禁用探活」退役为「纯内存冷却模型」

背景：写盘禁用把账号从宿主路由彻底摘除，而恢复的唯一通道是「10 分钟一轮的禁用探活循环」。该循环在 2026-12-12 16:51 因热重载退出后未再重建，导致 5 个账号卡在禁用态 1–2 天。改成冷却模型后，账号恢复不再依赖任何后台循环。

- **退役写盘禁用**：失败不再写 `disabled:true` 与 `failover_disable` 三键，只写内存阶梯冷却（账号级 / 账号×模型级双层，保留 10 分钟基数、60 分钟封顶、cap 6）。
- **退役禁用探活**：删除探活循环、探活模型回放、外部启用对账循环。冷却到期自动回路由，不需要任何探活或人工动作。
- **退役配置项**：`failover_disable_enabled` 与 `failover_disable_min_count` 不再解析，存量 `config.yaml` 中的残留键**静默忽略**（不报错、不生效），可从配置中移除。
- **永久封禁（11140）换落点**：路由排除改由内存集合 + sidecar 承担，auth 文档顶层键 `failover_permanent` 继续写盘管宿主回存。取 A 语义——人工启用不解除插件侧排除，直到插件重启或用户在面板显式清除。
- **统一账号标识口径**：新增 `account_key.go`，所有账号级状态一律以「归一化后的 UID」为键；宿主 `f.ID`（`workbuddy-<uid>.json`）归一化后与之同键。此前失败记账用 AccessToken 当键，与路由判据对不上，冷却形同虚设且令牌明文会落进 sidecar。令牌形态不再允许入键。
- **补齐流式路径前置冷却拦截**：`pumpUpstreamStream` 此前漏了前置冷却判定（含轮换冷却）。宿主选择器看不见插件内存冷却，退役写盘禁用后必须由插件自己挡住并换号，否则每次都会白打一次上游往返。
- **存量 sidecar 清理**：插件启动时清理退役的禁用条目并真正重写文件（只保留 permanent 条目）。盘上 `disabled:true` 但无归属标记的**孤儿禁用不自动启用**，只在面板给出可读提示，交由人工核查上游状态后处理。
- **面板改造**：移除「失败禁用」三字段与徽章；新增模型级冷却展示「冷却中 · <model> · <剩余>s」、永久封禁标记、「清除永久封禁标记」按钮与孤儿禁用提示。
- **失败分类谓词重命名**：`disablesAccount()` → `accountLevelScope()`，真值集收窄为 `{failureScopeAccount}`。`isTransientUpstreamFailure` 判据与分类语义保持不变。
- **新增管理端点**：`POST {base}/permanent/clear`，落盘失败返回 `{ok:false,error:...}` 供前端提示。
- **测试**：新增 `account_key.go` / `permanent_ban.go` 两个生产文件与两个测试文件（`failover_testhelpers_test.go` / `stream_failover_cooldown_test.go`），改写 9 个受影响的测试文件，删除探活专属的 `probe_guard_test.go`。
- 涉及文件: accountFailover.go / failover_disable.go / failover_state.go / model_circuit.go / usage_config.go / failure_class.go / main.go / stream.go / panel.go / panel.html / credit_disable.go / host_auth.go / failover_retry.go / management.go / credits_handler.go / counter.go / lifecycle.go / account_key.go / permanent_ban.go / VERSION / main.go

## 1.1.1 (2026-12-12)

### 变更：账号面板新增 token 授权到期时间展示

- 需求：面板账号卡片直接展示 token 授权过期时间，便于判断账号可用状态。
- 改动：`wbAccount` 新增 `expires_at` 字段（RFC3339）；`buildDashboardEx` 从 `sa.Auth.ExpiresAt`（unix 秒）转换，0 表示未知/旧账号不展示。
- 面板 `panel.html` 复用 `fmtCST` 渲染「授权到期」条件行，无授权时间则隐藏。
- 仅透传已有数据，不新增采集链路、不改令牌刷新/保活逻辑。
- 涉及文件: panel.go / panel.html / VERSION / main.go
## 1.1.0 (2026-12-11)

### 变更：session 模式新会话分配引入积分充裕度分档（对齐 traework）

背景：`scheduler_mode=session` 的新会话分配原先只看「该账号是否已有绑定」，与各自额度存量无关——额度小的号和额度大的号承担同样多的会话，于是小号先被磨到底。traework 已上线同类机制，本版将 workbuddy 对齐。

- 新增 `creditAbundanceRank` 四档判定：充裕(0) / 中等(1) / 偏低(2) / 未测(3)。阈值 `defaultCreditAbundanceHigh = 70`、`defaultCreditAbundanceMedium = 30`（沿用 traework 按日额度 100 的 70%/30% 口径），负值按 0 处理。
- 新增会话分配先锁定可用账号中的最高积分档位，再在该档内按未绑定会话数平摊；该档全部已绑定满时依次降档，低积分号退化为溢出档。**粘性命中路径不变**（仍在档位逻辑之前直接返回），会话仍按 1h TTL 固定在其账号上。
- 面板选中账号不再无条件直通：`pickActiveAuth` 仅在池中不存在档位更高的健康账号时才保留选中，避免选中项绕过排序独占流量。workbuddy 无在跑请求数记账，因此以积分档位作为唯一客观判据。
- 订正 `active_auth.go` 注释矛盾：`ensureDefaultActiveAuth` 原注释写「选 LOWEST-credit」，而 `accountHigherCredits` 实际选最高积分，已统一为 HIGH-CREDIT-FIRST 口径。
- 新增可配置键 `credit_abundance_high` / `credit_abundance_medium`（`config_yaml`），缺键时保持当前值，不会被无关重载重置。
- 新增单测 8 个：档位边界、阈值可配置、高积分优先、档内平摊、档满降档、粘性命中不变、全档满载退化。
- 涉及文件: policy.go / session_auth.go / active_auth.go / usage_config.go / session_auth_credit_tier_test.go / VERSION / main.go

### 修复：模型冷却不再牵连同账号其它模型

- 现象：某个模型命中上游 11128 拦截后，同账号的其它模型也被判定冷却，路由无法切到健康模型。
- 根因：`isAuthModelCoolingDown` 第一层直接复用账号级判据 `isAccountCoolingDown`，任一模型被 11128 双写禁用即让该账号所有模型让位。
- 改动：拆出锁内判据 `coolingDownLocked`（调用方须持 `failoverMu`，避免重复取锁死锁），账号级来源展开为三层内联判定；模型维度只认 `modelStates` 中真正记录的那个模型。
- 涉及文件: accountFailover.go / model_circuit.go

### 升级提示

- `scheduler_mode=session`（默认）的部署升级后，新会话分配结果会变化：高积分账号优先承接，低积分账号只在较高档分不出来时补位。粘性会话不受影响。
- 如需关闭分档优先，可把 `credit_abundance_high` 与 `credit_abundance_medium` 都设为 0——此时所有可测账号同属充裕档，行为退化为档内平摊。
## 1.0.4 (2026-12-10)

### 变更：上下文字符预算默认关闭（全量透传），三插件统一口径

用户决策：不再默认裁剪历史，缺省即全量透传；需要启用时显式配置。workbuddy / traework / qwenwork 三插件同步。

- `defaultContextCharBudget` 1177600 → **0**（0 = 关闭裁剪，messages 原样透传）。
- 裁剪机制本身零改动：头部保留 2 条并 clamp 到首个工具调用之前、尾部保留最近 20 条、工具调用与结果成对清理，填正数即按原逻辑生效。
- 推荐启用值 `context_char_budget: 290000`（≈512KB 请求体，直测首字 >10s 约 11%）；1177600 ≈ 512k token / 2042KB 请求体，首字长尾暴露面明显更高。
- 影响：完全未配置该键的部署，重启/热重载后从「静默裁剪」变为「全量透传」，请求体变大、首字长尾风险上升；显式配置了正数的部署行为不变。
- 面板描述同步为「默认 0 = 关闭裁剪，填正数才启用」。
- 新增回归 `TestContextBudgetDefaultDisabled`：锁定默认常量为 0，且 `trimMessagesToBudget(msgs, 0)` 必须原样返回、dropped=0。
- 涉及文件: context_budget.go / payload.go / main.go / VERSION / context_budget_config_test.go

## 1.0.1 (2026-12-03)

### 修复：模型发现失败不再导致宿主注销该账号全部模型（生产 400 unknown provider）

- 现象: 通过 CPA 转发请求 `deepseek-v4.1-flash` 返回 `400 unknown provider for model`，但插件面板内「测试模型」成功（5186ms）。生产 `/v1/models` 实测只剩 2 个模型且均属 qwenwork，workbuddy 的模型目录整体消失。
- 根因链: ①上游 `/models` 接口偶发 401 → ②动态模型缓存是**全局单例**，任一账号失败即记入全局负缓存（5 分钟）→ ③负缓存窗口内所有账号的 `model.for_auth` 返回**空列表** → ④写死模型已剔除、配置列表为空，`resolveModels` 无兜底可退 → ⑤宿主 `service_models.go` 收到空列表即调用 `unregisterModelsForAuthFenced` **注销该账号登记的全部模型** → ⑥全局模型目录丢失该模型 → ⑦路由层返回 `unknown provider`。
- 改动:
  - 模型缓存改为**按账号分片**（键为宿主 `req.AuthID`），一个账号 token 失效不再污染整个账号池；
  - 新增 **stale-while-error 兜底**：动态发现失败时回退到该账号最近一次成功的模型列表，而不是返回空列表——上游 401 与网络抖动是常态，但模型集合不应因此消失；
  - 负缓存同步降级为按账号，保留防请求风暴能力且互不影响；
  - `model.static` 聚合视图改为取所有账号缓存中**模型最多的一份**（健康账号 ⊇ 额度耗尽账号），避免全局目录漏项。
- 影响范围: 仅模型目录解析链路；模型请求、计费、面板其它功能零改动。
- 验证: `cgo-shim-build.py` build / vet / test 全绿；新增回归测试覆盖「分片隔离」「失败回退上次成功值」「静态聚合取最全」「负缓存按账号生效」。

## 0.21.41 (2026-12-01)

### 变更：上下文字符预算翻倍至 512K token（1,177,600 字符）

用户决策：预算在 588,800 基础上再翻一倍。

- `defaultContextCharBudget` 588800 → **1177600**（512,000 token × 2.30）。
- 对应请求体约 2042KB。这个量级接近首版 1,200,000 字符——首版当年正因「仍落在
  高暴露区」被下调到 460,000、再降到 290,000，本值等于把那轮取舍反转回来：
  ①首字长尾概率回到首版水平（远高于 810KB 档的 44%）；②若上游 maxInputTokens
  小于 512K，超出部分由上游截断，插件侧的裁剪结构未必保得住。回退改回 588800。

### 修复：退化分支不再丢弃 system 与首轮

头尾合计超预算时走「只保留尾部」的退化分支，此前会把整个头部丢掉，system（全局
指令）与首轮需求（原始目标）一并消失，表现为「AI 突然跑偏」且极难归因。

- 退化时补回 `messages[:head]`（head 已 clamp 到首个工具调用之前，不会引入残缺配对）。
- 面板描述同步：`context_char_budget` 的默认值与「最近 20 条」口径（原文写的是 12 条）。
- 新增回归 `TestTrimKeepsHeadWhenHeadOverBudget`；qwenwork 的既有契约测试
  `TestPlanContextTrim_HeaderTailExceedsBudgetFallsBackToTail` 原断言「system 不应出现
  在结果里」，按新契约改为「system 与首轮必须逐字保留」。

## 0.21.40 (2026-11-30)

### 修复：头部保留条数回退至 2，并锁定头部边界不切工具调用链

0.21.37 把 `contextKeepHeadMessages` 由 2 调到 4 时引入了结构性风险：头部是「从前往后
连续保留」，落点停进一组并行工具调用内部时，会切出「声明 N 个调用、只有 1 个结果」的
assistant（0.21.39 已用严格配对清理兜住，请求不再 400，但配额被白烧）。

同构造实测（首轮并发 3 个调用、40 组串行后续、预算 1500 字符）：

| head | 裁剪后保留 | 头部停在 |
|---|---|---|
| 2 | 43 条 | system + 首轮 user（链外） |
| 3 | 41 条 | assistant（声明 3 个调用） |
| 4 | 39 条 | assistant + 第 1 个结果 |

调大 head 反而少保留 4 条——落在链内的配额会被严格配对清理整条删掉，属于纯损耗。

- 默认值由 4 回退至 2（三插件同口径）。
- 新增 `clampHeadBeforeToolChain`：head 只是「意愿上限」，实际生效值压到首个工具调用
  之前，任何偏大的配置都不会切进工具链内部。
- 新增回归 `TestHeadConfigNeverCutsParallelToolChain`：head=2/3/4/8/16 的裁剪结果必须
  与 head=2 完全一致；禁用 clamp 时该用例 FAIL（已哨兵验证）。

## 0.21.39 (2026-11-30)

### Fix - 上下文裁剪放过「部分配对」的并行工具调用，导致全渠道 400 code 11148 复发

- 现象（用户 2026-11-30 22:37 反馈「更新新版本后基本无法使用」）：`auth_unavailable: 无认证可用`，底层错误体与 0.21.34 事故完全一致——`{"code":11148,"msg":"tool calls and tool results do not match, please start a new conversation and retry"}`，`retry_policy.retry=false`。
- 时序：22:31:44 热加载 0.21.38；22:34 起 11148 出现，90 分钟窗口 72 次，单会话（591b59af）连续 17 次换号重试全部失败并最终打空账号池——这就是用户看到的 `auth_unavailable`。
- 与 11148 强相关的是 `[workbuddy] context trimmed`：日志里每条 11148 前后都紧跟裁剪记录（`dropped_messages=661 kept=617`），裁剪后输入仍在 147 万字符量级。
- 根因：`dropOrphanToolMessages` 只删除「一个结果都不剩」的 assistant 调用。0.21.37 把头部保留条数由 2 调到 4 后，边界会切进**并行工具调用链**：
  ```
  0=system 1=user 2=assistant(tool_calls: A,B,C) 3=tool A 4=tool B 5=tool C
  head=4 ⇒ 保留 [0..3]，tool B/C 落入可丢弃区间
  ⇒ 请求声明 3 个调用、只有 1 个结果 ⇒ 上游 11148
  ```
  head=2 时头部只有 system+user，整组调用与结果同属中间段，要么全留要么全丢，配对天然一致——所以 0.21.35 不会中招，0.21.37 才暴露。旧注释把「部分缺失」判断为「裁剪前就存在的形态」直接放行，生产证伪。
- 修复：`dropOrphanToolMessages` 改为严格配对闭合——任一调用没有对应结果即整条删除该 assistant，其残留结果一并在输出阶段清除（避免转成无主 tool 消息）。判定标准从「至少一条结果」改为「结果集完整」。
- 评估过并放弃的方案：给头部边界加 `snapHeadToToolChain`（把 head 收缩到工具链边界）。实测在触发裁剪的场景里最旧中间段必然被丢弃，整组调用同样是全丢，行为用例无法区分二者价值，属不可验证的冗余逻辑，未保留。
- 测试：新增 `tool_pair_parallel_test.go` 两条——`TestTrimHeadBoundaryKeepsParallelToolPairing`（走 `trimMessagesAnyToBudget` 生产 `[]any` 形态，head 边界切并行链）与 `TestDropOrphanToolMessagesDropsPartialPairing`（部分配对必须清理）。修复前双双 FAIL（`悬空 tool_calls：id="call_pC"` / `部分配对未被清理：call="call_b"`）。
- 哨兵验证：把完整判定放宽为「至少一条结果」⇒ 两条用例均 FAIL，证明非空转。另：一度加入的 snap 逻辑在哨兵中无法被击穿（用例仍 PASS），据此判定冗余并移除。
- 顺带修复：`context_budget_test.go` 中 `const tail = contextKeepTailMessages` 在该常量改为可配置变量后无法编译（`go vet` 报 not constant），改为 `loadedContextKeepTailMessages()`。
- 待查（未闭环）：生产日志 `budget_chars=600000`，而二进制内只有默认值 588800、config.yaml 无 `context_char_budget` 项，来源未定位（疑为面板写入的插件 config_yaml）。不影响本次根因判定。

## 0.21.38 / 0.21.37 (2026-11-30，补录)

- `defaultContextCharBudget` 290,000 → 588,800（约 256K token，三插件统一口径）；头部保留 2 → 4、尾部保留 12 → 20。**0.21.37 的 head=4 是本轮 11148 的直接触发条件**，详见 0.21.39。

## 0.21.36 (2026-11-29)

### Fix - 响应 model 字段回显请求名，消除「upstream served model ... for requested model ...」告警

- 现象(用户 2026-11-29 反馈「一并查一下」): 生产日志持续刷 `workbuddy-provider executor: upstream served model "hy4-flash-free" for requested model "hy4flash-free" (auth_index=...)`。近 30 分钟 9 次 `hy4flash-free` 请求里 7 次命中，且**全部落在同一 auth_index**。
- 排查结论（首先排除故障猜想）: 三种模型名实测——`hy4flash-free` → 200、`hy4` → 200、`hy4-flash-free` → **400 model_not_found**。即上游真实注册 ID 反而被宿主拒收，`hy4flash-free` 才是可用路由名。告警**不影响请求结果**，但持续刷日志、且让 token-usage 面板 model 列与 alias 列对不上。
- 根因: `config.yaml` 的 `oauth-model-alias` 写 `name=hy4flash-free`，上游 CodeBuddy 的该模型注册 ID 实际是 `hy4-flash-free`（多一个连字符），两者天然不等。插件发请求前用 `rewriteModelInPlace` 把 `body.model` 换成上游 ID，上游按该 ID 回包并把它自己的名字写进响应 `model` 字段；宿主拿响应 `model` 与 `req.Model` 逐字比对，不等就 warn。`aggregateCompletion` 此前的取值顺序是 `firstNonEmpty(respModel, model)`——**优先上游自报值**，正是告警的直接来源。
- 修复（响应是插件的输出契约，上游内部 ID 不应外泄）:
  - `aggregateCompletion` 取值顺序改为 `firstNonEmpty(model, respModel)`，优先回显调用方请求名；`requested` 为空时仍回落上游值。
  - 流式 chunk 新增 `cleanChunkJSON(s, requestedModel)`：chunk 顶层 `model` 存在且与请求名不同时改写；**不存在时不凭空补字段**，保持"上游没说就不说"。
  - 非流式成功路径新增 `restoreResponseModel(completion, req.Model)` 兜底（见 `payload.go`），覆盖不经过 `aggregateCompletion` 的场景。
  - 同步收集路径 `collectUpstreamStream` / `collectUpstreamStreamOnce` / `aggregateSSEWithCollector` 逐层透传 `requestedModel`。
- 测试: 新增 `response_model_echo_test.go`（4 条：非流式改写、三条 noop 边界即已相同/上游无 model/请求名为空、聚合路径回显、chunk 路径回显且不补字段）。
- 哨兵验证: ① 还原 `firstNonEmpty(respModel, model)` + 移除 `restoreResponseModel` 的赋值 ⇒ `TestRestoreResponseModel_RewritesUpstreamIDToRequested` 与 `TestAggregateCompletion_ModelEchoesRequested` 双双 FAIL；② 移除 chunk 层赋值 ⇒ `TestCleanChunkJSON_RewritesModelKeepsAbsence` FAIL。**注意**：单独击穿任一层不会失败——两层互为兜底，故哨兵必须分别击穿（聚合层 与 chunk 层），否则用例看似通过实则空转。这一坑已在本轮实测踩到并纠正。
- 验证: `python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿。

## 0.21.35 (2026-11-29)

### Fix - 上下文裁剪把工具结果全删光，导致上游 11148「tool calls and tool results do not match」

- 缺陷(用户 2026-11-29 反馈「看不到突破」，让查 workbuddy-token-usage 日志): 0.21.34 上线后 workbuddy 全渠道 400，30 分钟内 136 次失败 / 27 次成功，7 个账号各命中 17~18 次。错误体固定为 `{"code":11148,"msg":"tool calls and tool results do not match, please start a new conversation and retry"}`。同窗口 traework、qwenwork 各 **0** 次——三者共用同一份 `context_budget.go`，说明缺陷与算法无关，与**消息形态**有关。
- 时序证据: 容器 21:29 启动（0.21.34 上线）；首条 `[workbuddy] context trimmed` 出现在 21:33:40（dropped_messages=2138），首条 11148 出现在 21:33:47。裁剪生效与报错起点只差 7 秒，此前 8 小时内 0 次 11148。
- 根因一（形态断言只认一种，主因）: `dropOrphanToolMessages` 用 `m["tool_calls"].([]map[string]any)` 收集已知 id，而 `prepareUpstreamBody` 的 messages 来自 `json.Unmarshal`，`tool_calls` 实际是 `[]any`。断言恒失败 ⇒ `known` 集合恒空 ⇒ **所有** tool 结果被判定为孤儿删光，留下 32 条只有调用、没有结果的 assistant。traework 之所以没事，是它的 `toTraeMessages` 把 tool_calls 重建成 `[]map[string]any`；qwenwork 的清理按 `[]any` 写、与其来源一致。只有 workbuddy 是「按 []map 断言 + 按 []any 传数据」的组合。
- 根因二（只清一个方向，防御补齐）: 原实现只删「无主 tool 结果」，不处理「悬空 assistant 调用」。裁剪边界若落在相邻的调用与结果之间，会留下只有调用没有结果的 assistant，同样触发 11148。已补反向清理：assistant 的 tool_calls 若一条结果都不剩则整条删除；部分缺失时不扩大改动面（那种形态在裁剪前就存在）。
- 修复: 新增 `toolCallList`，把 `[]map[string]any` / `[]any` 两种形态统一成 `[]map[string]any`；`dropOrphanToolMessages` 的收集与判定全部走它。
- 测试: 新增 `tool_pair_trim_test.go`（走完整 `prepareUpstreamBody`，输入为 `json.Unmarshal` 后的 `[]any` 生产形态，断言裁剪后工具调用双向配对且**至少留下一条成对调用**——只断言「配对一致」不够，把调用和结果全删光也能过，那是另一种失真）与 `orphan_tool_cleanup_test.go`（锁定两种形态识别、双向清理与保留顺序）。
- 哨兵验证: ① 把 `toolCallList` 的 `[]any` 分支改成返回 nil ⇒ `TestPrepareUpstreamBodyKeepsToolPairing` FAIL「裁剪后一条工具调用都没留下」；② 移除第 3 步反向清理 ⇒ `TestDropOrphanToolMessagesDropsBothDirections` FAIL。两个哨兵都触发，证明用例真的覆盖主流程而非空转。
- 验证: `python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿（含既有 40s 全量用例）。

## 0.21.34 (2026-11-29)

### Fix - 宿主桥 open 加 6s 看门狗 + 直连重试，补上下文裁剪（本版引入 0.21.35 的 11148 缺陷）

- 背景: 三渠道横向对比（近 24h）workbuddy 失败 23.7%、首字 >8s 占 48.4%、p90=41.6s；决定性差异是只有 traework 有「6s 单次 open 预算 + 最多 3 次换连接重试」。
- 改动: `hostHTTPDoStream` 第 1 次仍走宿主桥并套 open 看门狗，重试全部走插件直连客户端；新增 `hostHTTPDoStreamDirectWithContext`。默认 6s / 3 次，最坏上界约 18s，4xx/5xx 明确错误不重试。
- 改动: 移植 traework 的 `context_budget.go`（默认 290,000 字符 ≈ 126k token），把请求体压到 512KB 量级。
- 已知副作用（0.21.35 修复）: 移植时只把 `messageChars` 改成同时识别 `[]any`，漏了 `dropOrphanToolMessages` 里同样的 `[]map[string]any` 断言，导致裁剪一触发就把所有 tool 结果删光，上游 11148 报「tool calls and tool results do not match」。
- 验证: `python scripts/cgo-shim-build.py workbuddy / qwenwork` 均全绿。

## 0.21.33 (2026-11-27)

### Fix - 插件自限内存上限并错峰启动，抑制容器 OOM

- 背景: 每个 CPA 插件以 `-buildmode=c-shared` 编译、各自链接一份完整 Go runtime，宿主的 `GOMEMLIMIT` 会被每个 runtime 独立读取，形不成整进程总预算；容器内存上限才是唯一硬约束。启动与批量高峰时多个 runtime 同时扩张，整进程会被 OOM 杀掉（生产实测：启动 23 秒内被 OOM，稳态仅 476MB）。
- 改动: 新增 `memory_limit.go`——插件 `init()` 里 `debug.SetMemoryLimit` 给自身堆设独立软上限（默认 128MiB，可用 `CPA_PLUGIN_MEMORY_LIMIT_MB` 覆盖），并提供 `goAfterStartupJitter` / `waitStartupJitter` 两个启动错峰助手（随机 0~3s）。watchdog/积分扫描/失败探活/外部启用对账/池规模循环全部错峰启动；积分刷新并发 10→4、保号并发 4→2。
- 语义: 软上限只作用于本插件自己的 runtime，超限只触发本插件 GC，不影响宿主与其它插件；错峰只推迟后台循环的首轮启动，不改变任何周期与业务语义；需要「停止即返回」的循环（doubao 续期、通知类）用 ctx 感知等待，不受睡眠影响。
- 验证: `cgo-shim-build.py` build+vet+test 全绿；新增 `memory_limit_test.go` 覆盖「默认/覆盖/非法值回落」「runtime 实际生效上限」「错峰后确实执行」「取消时立即返回」四类断言。

## 0.21.32 (2026-11-25)

### Change - 「失败即写盘禁用」链路默认关闭，改由 failover_disable_enabled 显式开启

- 需求(用户 2026-11-25): 关闭 workbuddy 插件「一次失败就禁用 + 禁用探活」这条链路，默认关闭，允许通过更新配置重新开启。
- 改动: 新增总开关 `failover_disable_enabled`（布尔，默认 `false`）。关闭时 `disableAccountForFailover` 在入口直接返回，既不写 `disabled: true`，也不记探活模型、不产生任何探活对象；失败只走内存阶梯冷却（10m 起、60m 封顶），数分钟内自愈，账号始终留在宿主路由里。
- 为什么默认关闭: 写盘禁用会把账号从宿主路由彻底摘掉，恢复只能靠每 10 分钟一轮的禁用探活，禁用期间账号零流量、探活本身还烧上游额度。2026-10-29 事故即为单次 429 被禁 8 小时零探活；本次把「坏了就摘掉」降级为可选策略。
- 开关正交性: 与既有 `account_failover`（控制整个冷却机制）正交——后者管内存阶梯 + 写盘禁用两半，本键只控写盘禁用这一半。两个键都开启时才恢复旧行为。
- 门限仍有效: `failover_disable_min_count` 语义不变（默认 3、填 1 即首次失败禁用），但**仅在 `failover_disable_enabled: true` 时生效**，面板描述已同步标注。
- 确定性失败一并收口: 401/403/404/405/402 与 11128 模型拦截此前完全绕过门限、一次即写盘禁用；关闭总开关后这类失败同样不再摘号，只保留内存冷却与模型级隔离。
- 测试: 新增 `failover_disable_switch_test.go` 7 个用例——默认值锁定、关闭后连 5 次 500 写盘数为 0 且内存冷却照常记账、关闭后 11128 确定性路径也不写盘、开启后仍按门限禁用、`configure` 七种取值（true/1/yes/on/"true"/false/键缺失回落默认）、ConfigField 已登记且类型为布尔。`accountFailover_test.go` 的 `resetFailover(t)` 同步接管该开关的备份与恢复，既有约 180 处依赖写盘禁用的用例在测试内固定开启，语义不变。`python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿，哨兵法确认新测试真实进入编译链路。
- 涉及文件: `accountFailover.go` / `failover_disable.go` / `usage_config.go` / `main.go` / `accountFailover_test.go` / 新增 `failover_disable_switch_test.go` / `CHANGELOG.md` / `VERSION`。

## 0.21.31 (2026-11-24)

### Change - 保活线由 400 下调到 50、硬禁用线由 100 下调到 20

- 需求(用户 2026-11-24): 保活线 400 太高，生产 42 个账号里大量 200~400 分的可用号被整批打「保活」标让位，实际可用余额被压在 1251 / 8467（消耗占比 85%），池子闲着。用户裁定「禁用 20、保活 50」。
- 改动: `policy.go` 的 `defaultMinRoutableCredits` 400 → 50、`defaultLowCreditDisableBelow` 100 → 20；`main.go` 两条 ConfigField 描述与 `panel.go` 的 `low_credits` 字段注释同步为新区间 20~50。
- 为什么必须同时下调禁用线: `creditTierFor` 先判禁用线再判保活线，若只改保活线为 50 而禁用线仍是 100，配置归一（`usage_config.go` 把禁用线夹到保活线）后两线相等 ⇒ 保活档成为空集，「保活」标在任何积分下都不会出现，症状表现为「保活标集体消失」而不是「保活线变低」。新配比 20 < 50 使三档完整可达。
- 未配置即生效: 生产 `config.yaml` 从未显式配置这两个键（`grep` 无命中），默认值改动直接落到运行时；已显式配置的环境不受影响（配置值仍优先）。
- 文档: `workbuddy/README.md` 配置示例与说明、`workbuddy/README_CN.md` 三档分级两条、仓库根 `README.md` 积分生命周期条目同步为新默认值。
- 测试: `credits_sweep_test.go` 边界用例改为 19/20/49/50 四点，保活档用例余量改 30、低于线用例改 19、手动刷新与签到后用例改 10；`min_routable_credits_test.go` 默认阈值断言改 50/20，配置覆盖用例改 120 以与默认值区分。`python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿。
- 涉及文件: `policy.go` / `main.go` / `panel.go` / `README.md` / `README_CN.md` / `CHANGELOG.md` / `VERSION` 及上述两个测试文件。

## 0.21.30 (2026-11-22)

### Fix - 定时积分刷新偶发不生效：多实例并写覆盖 + 共用临时名互删 + 载入失败不再重试

- 缺陷(用户反馈 2026-11-22): 积分快照的 `fetched_at` 有时集体停在某个较早时刻，而文件 `updated_at` 却是新的——看起来刷新跑了，账号数据却没更新。生产排查确认不是上游拉取失败，而是**同一份快照被多代实例轮流整文件覆盖**。
- 实证: 进程内同时 mmap 着 0.21.27 / 0.21.28 / 0.21.29 三代 `.so`（`/proc/1/maps` 中前两代带 `(deleted)`）；每小时固定跑出 3 轮 `credits sweep done`（单实例 `creditsSweepInterval = time.Hour` 只应 1 轮，`grep -c` 累计 548 条）；快照 43 条账号里 42 条 `fetched_at` 停在 `09:05:52~09:06:17Z`，而文件 `updated_at` = `09:21:09Z`、`mtime` = `17:21:09.785`；`2026/11/20 02:07:36~37` 连出 7 条 `credits snapshot persist failed: rename ...workbuddy-credits.json.tmp ...: no such file or directory`。
- 根因一（实例守卫缺「持有者存活」判据）: `pluginInstanceSuperseded()` 只比对标记内容与自身 ID，一旦标记被某个已退出的短命进程写下，后续实例会永远把自己判成「已被取代」而停摆；反向地，守卫此前只铺在 failover 三处，`creditSweepLoop` / `watchdogLoop` 完全没有闸门，旧实例的循环在热重载后继续跑。修复: `instance_guard.go` 新增 `orphanOwnerMarker()`，按标记尾部 pid 判「所有者进程是否还活着」（新增 `instance_pid_unix.go` / `instance_pid_windows.go` 的 `processAlive`），死进程留下的标记直接接管；新增 `retireIfSuperseded(loop)` 统一闸门，`creditSweepTickOnce()` 与 `watchdogLoop` 每轮先判实例再干活。
- 根因二（落盘共用固定临时名）: `persistCreditSnapshot` 原来写死 `path + ".tmp"`，两个写者同时落盘时后到的会先删掉前一个的临时文件，导致对方的 `rename` 拿到 `ENOENT`。修复: 临时名带上 pid 与纳秒唯一化；写盘前先读磁盘做**键级合并**（磁盘有、内存没有的账号保留），把整文件覆盖降级为合并覆盖，多实例并存时不再互相抹账号；`rename` 失败清理临时文件并在 `ErrNotExist` 场景重试一次。
- 根因三（载入失败后永不重试）: `ensureCreditSnapshotLoaded` 先置 `loaded = true` 再读盘，一次瞬时 IO 错误就让本进程此后永远拿到空镜像，落盘时把磁盘上真实数据整片覆盖掉。修复: 读完拿到确定结论才置位——文件不存在、内容为空、JSON 损坏、版本不认识都按「磁盘无可用数据」定稿；真实 IO 错误保持未载入并记录到新增的 `creditSnapshotLoadErr`，交给下一次调用重试；`persistCreditSnapshot` 见到未消解的载入错误时**拒绝落盘**，宁可少写一轮也不拿不完整镜像覆盖磁盘。
- 附带修正: 载入时同键已有内存值则跳过，避免磁盘旧值倒灌覆盖本轮刚拉到的积分。
- 影响范围: 仅 `workbuddy/` 的实例守卫、积分扫描/落盘与定时探活三个面；协议、路由、面板、failover 行为零改动。
- 测试: 新增 `instance_guard_orphan_test.go`（未知标记不判孤儿、死 pid 标记被接管、活 pid 标记仍判取代）、`credits_snapshot_persist_test.go`（落盘无 `.tmp` 残留、键级合并保留磁盘条目、载入失败可重试且失败期拒绝落盘）、`credits_sweep_guard_test.go`（`creditSweepTickOnce` 被取代时不下发扫描、仍属主时照常扫描）。`python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿。
- 涉及文件: `instance_guard.go` / `instance_pid_unix.go` / `instance_pid_windows.go` / `credits_snapshot.go` / `credits_sweep.go` / `watchdog.go` / `main.go` / `VERSION` / `CHANGELOG.md` 及上述三个新增测试。

## 0.21.27 (2026-11-14)

### Fix - 面板搜索框被浏览器表单历史自动填回上次搜索词

- 缺陷(用户反馈 2026-11-14): 面板刷新后搜索框会自动填入上次的搜索词，账号列表被旧关键字过滤，看起来像账号丢失。根因是浏览器把 `type="search"` 输入框当成可记忆的表单字段，重载时用表单历史恢复 `value`，与 `autocomplete="off"` 无关——浏览器对同名字段的恢复不受该属性约束。
- 修复: `panel.html` 新增 `searchInputNoAutofill()` 自执行函数——加载时把输入框 `name` 改成每次随机的 `q<random>`，浏览器无法用固定字段历史命中它；同时补齐 `autocorrect="off"`/`autocapitalize="off"`/`spellcheck="false"`/`data-form-type="other"`，压掉移动端与密码管理器启发式填充。
- 放行真输入: 用 `pointerdown` / `keydown` 记录「用户确实操作过」，只有未操作过才在 `focus`、`pageshow` 与 0/60/200/600/1200/2500ms 六个短窗口内清空 `value` 并复位 `currentSearch` + 重渲染，避免浏览器在首帧之后才恢复历史值；用户主动输入的搜索词不会被清掉。
- 影响范围: 仅面板前端——搜索输入框属性与上述自执行清理函数，账号列表渲染、筛选语义、签到/导入/导出等全部链路零改动；后端与插件协议无变化。
- 验证: `python scripts/cgo-shim-build.py` build / vet / test 全绿；10 个插件面板同源改动逐一落地（`searchInputNoAutofill` 与 `data-form-type` 各命中 2 处）。

## 0.21.26

### Feature - 导入直接兼容第三方导出的 auth_raw/profile_raw 记录，免手工转换

- 背景: 第三方导出工具给出的账号记录是顶层数组，令牌藏在 `auth_raw` 对象里、
  账号信息藏在 `profile_raw` 里，过期时间 `expiresAt` 是**毫秒**；而插件
  `parseStored` 只认插件自己落盘的嵌套 `{"auth":{...},"account":{...}}` 与
  CPA-Manager-Plus 的扁平 `{"accessToken":...}`，两种都不匹配，逐条报
  `parse_error: missing accessToken`。生产上一份 10 账号的导出文件必须先手工跑
  脚本映射字段才能导入。
- 修复:
  1. `main.go` `parseStored` 改为按顶层键三分发：有 `auth` 键走嵌套分支，命中
     第三方特征键走新分支，其余仍走扁平分支；三种形态末尾统一校验
     `accessToken` 非空，报错文案不变。
  2. 新增 `auth_thirdparty.go`：`isThirdPartyStored` 判定 `auth_raw` /
     `profile_raw` / `access_token` 任一顶层键；`parseThirdPartyStored` 把记录
     归一化成 `storedAuth`——令牌优先取 `auth_raw` 并回落顶层 snake_case 字段，
     账号信息优先取 `profile_raw` 的 `uid` / `nickname` / 企业字段并回落顶层，
     `domain` 原样保留；`epochsToSeconds` 把毫秒时间戳换算成秒（`> 1e11` 判毫秒）。
  3. `panel.html` 导入弹窗提示补一种可识别形态，写清 `auth_raw` / `profile_raw`。
- 为什么不改上游或调用方: 该格式由第三方导出工具决定，插件是唯一能把它读成
  内部凭证结构的位置；`parseStored` 是导入、认领、执行、导出四类链路共用的
  唯一解析入口，改一处即全线兼容，不需要在每个调用方分别兜底。
- 测试: 新增 `test/workbuddy/auth_thirdparty_test.go`，5 个测试函数覆盖第三方
  形态主路径、缺 `auth_raw` 的回落、嵌套与扁平两形态回归、三种形态缺令牌统一
  报错、毫秒与秒双向换算。真实数据级验证用一份 10 账号的第三方导出文件逐条过
  `parseStored`，10/10 解析成功且 uid、昵称、秒级过期时间、domain、令牌长度全部
  与原值一致。

## 0.21.25

### Fix - 客户端发大写模型名导致上游 11102，一次拼写问题被放大成整池换号

- 背景: 上游 CodeBuddy 的模型 ID **大小写敏感**，注册 ID 全是小写
  （`deepseek-v4-pro` / `glm-5.3-flash` 等）。CPA 的 provider 路由对模型名大小写
  **不敏感**，会把 `DeepSeek-V4-Pro` 正常认领到 workbuddy-provider；但插件旧实现
  在两处按「忽略大小写」判断相等，于是把大写名原样透传上游，上游返回
  `11102 model service info not found`。
- 放大链路: 11102 被归为账号级故障 → 插件逐个换号重试 → 20 个账号全遍历一遍
  → 单次请求打满整池、全部失败，客户端只看到一次普通报错。生产实测 60 分钟内
  workbuddy 请求 1196 次、失败 1014 次（84.8%），其中 11102 占 1007 次。
- 修复:
  1. `models.go` 新增上游模型 ID 归一表 `upstreamModelIDCache`
     （`strings.ToLower(id)` → 注册时原样 ID），由 `refreshUpstreamModelIDCache()`
     从配置模型列表与动态发现列表**整体重建**，`setConfiguredModels` /
     `clearConfiguredModels` / `storeDynamicModels` 在释放各自写锁后触发刷新。
  2. `models.go` 新增 `canonicalUpstreamModelID(model string) string`，把任意
     大小写写法折回上游注册 ID；**归一表未命中时只去空白、原样返回，绝不猜测
     大小写**（上游列表未拉到时表为空，此时保持透传语义）。
  3. `models.go` `resolveUpstreamModel` 的三条返回路径（alias 属性命中、全局
     alias 表命中、末尾 fallback）全部经过归一。
  4. `payload.go` `rewriteModelInPlace` / `rewriteModelInBody` 的「当前值是否已是
     目标模型」判断，由忽略大小写的 `strings.EqualFold` 改为**逐字节精确相等**——
     只差大小写时也要真正写回 body，把目标名写成上游注册 ID。
- 为什么不改上游或调用方: 客户端直发大写名这一行为不受插件控制，也可能来自
  任何上游调用方；插件是唯一能保证「发给上游的 model 字段逐字节等于注册 ID」
  的位置，修在这里才是根治。
- 测试: 新增 `model_case_normalize_test.go`，10 个测试函数覆盖 7 种大小写变体、
  归一表未命中透传、空表保大小写、alias 目标归一、四种 body 重写形态、两个
  缓存刷新入口。变异验证两组（把 `payload.go` 精确比较改回 `EqualFold`、
  把 `resolveUpstreamModel` 末尾 fallback 改回直接返回原值）均被测试捕获。

## 0.21.24

### Fix - 内容审核拦截未进入失败分类，100% 被审模型无法退出路由

- 背景: 上游把「输出被安全策略判定违规」以 `finish_reason=content_filter` 终止流
  （宿主转译后客户端呈现为 `Response incomplete: content_filter`）。该分片是
  **正常终止**而非错误帧，`sseErrorFrame` 捕获不到，旧实现因此既不记账也不冷却——
  模型 100% 被审时，插件没有任何机制让它退出路由，用户每一轮都白等一次完整生成。
- 生产实证（2026-11-12，会话 `session-3304f06f`）: 42 次 `content_filter`，
  占全部 `finish=error` 的 **84%**（42/50），覆盖 **31/37** 个 turn，
  时间跨度 2026-11-10 23:24 → 2026-11-12 00:55。**42/42 已产出正文**
  （14 次还产出了 tool-call）——活干完了，最后一帧被判违规。
- 判据（`policy.go` 新增 `isContentModerationFailure`）: 覆盖三层书写形态
  （宿主直出的 `finish_reason` 值、`incomplete_details.reason`、错误帧内的
  `sensitive content` 文案），并**精确排除**长度截断（`max_output_tokens` /
  `finish_reason=length`），避免把长度截断记成审核。
- 精度要求: 判据运行在**每一个流式分片**上，正文即用户内容。因此审核文案只在
  具备错误语境标记（`upstream N:` / `finish reason` / `"error"`）时才成立——
  正文里出现同名词组不会被误判成审核（本仓库正是中文小说正文场景）。
  变异验证: 放宽为无条件认词，3 条防误判用例立即 FAIL。
- 分类落点（`failure_class.go`）: 新增**第 0.5 步**，排在账号级 4xx **之前**，
  归 `failureScopeModelRateLimit`。若放在账号级分支之后，上游改用 403 承载审核
  结论时会被 `isAccountLevel4xxExcludingRateLimit` 无条件吞成 `failureScopeAccount`
  ——这正是 traework 0.5.46 修复在生产上未生效的根因（同源缺陷）。
- 落 model_rate_limit 而非 account 的理由: 审核与账号健康无关，`disablesAccount()`
  为 true 会把整池健康号逐个摘掉；但 `recordsCooldown()` 必须为 true，否则
  100% 被审的模型无法退出路由。
- 流式记账（`stream.go`）: 在 emit 前识别审核终止分片并 `noteSSEErrorFailure`，
  同时置 `contentEmitted = true`——审核发生在正文产出之后，换号重试会产生两份
  语义冲突的回答（与 `streamReadErrorLeakedMarker` 同一取舍）。分片照常 emit，
  客户端仍拿到终止信号。非流式路径（`doExecuteOnce`）出口同步补记一次。
- 记账维度修正（`accountFailover.go`）: `recordSSEErrorFailureForModel` 原先把
  scope **写死**为 `failureScopeAuthModel`，会让审核失败写盘禁用账号。改为走
  `classifyUpstreamFailure` 统一判据；渠道满载仍显式返回不记账（罚号只会放大拥堵）。
  变异验证: 把 scope 改回写死 `AuthModel`，`TestRecordSSEErrorFailureKeepsAccountEnabled`
  立即 FAIL（需桩化 `failoverResolveIndexFn`，否则 `disableAccountForFailover`
  在 auth_index 解析为空时直接返回 false，断言会假通过）。
- 测试: 新增 `content_moderation_test.go`（6 个测试函数、21 条用例），覆盖判据边界、
  分类落点、流式识别前提、聚合不丢正文、记账不禁号、拥堵不记账。
- 验证: `python scripts/cgo-shim-build.py workbuddy` build/vet/test 全绿；
  3 组变异（分类改回 None、scope 写死 AuthModel、判据放宽为无条件认词）全部 KILLED。

## 0.21.23

### Fix - DSH 客户端 @ 文件引用段触发 11128，账号模式整轮不可用

- 背景: DeepSeek-Harness（DSH）客户端接入本插件的 CN 账号池后，每轮第一条消息稳定
  返回 `400 {"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`。
  既有品牌词改写只处理 `DeepSeek-Harness` 词形，无法覆盖 DSH 内核注入的
  `@deepseek-ai/dsh-file-reference` 说明段（`Tokens prefixed with @ are paths ...`）。
- 一手证据（2026-11-10 真实 CN 账号直连上游消融，同一 token/请求头，唯一变量是消息体）：
  system 含该段 → 400/11128；assistant 含该段 → 400/11128；**user 含该段 → 200**；
  仅把锚点 `Tokens prefixed with @` 换成 `(at)` → 200；整段 @ 全换 → 200；
  `You are a coding agent powered by ...` → 200；Web GUI 句式 → 200（后两者当前上游
  不拦，故不引入改写，避免无证据地改变模型自我认知）；身份句连字符化 → 200、
  挪到 system 中段 → 200（确认位置锚定）。
- 修复: `keyword_neutralize.go` 新增 DSH 文件引用段锚点规则，按角色分派 ——
  `system` / `developer` / `assistant` 三类（上游实测扫描面）执行锚点改写，
  `user` / `tool` 一字不动；品牌词与 Claude Code 模板规则保持对所有角色生效，
  不回退既有能力。
- 可观测/回退: 新增配置项 `dsh_fingerprint_neutralize`（默认开启），关闭后行为回到
  0.21.22；配置变化时打印 `dsh fingerprint neutralize: enabled=`，便于排查误关。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增
  `dsh_fingerprint_test.go` 八组用例（锚点最小介入与尾部保留、幂等、大小写与空白容错、
  裸 @/邮箱/装饰器/here-string 不误伤、角色边界、品牌规则跨角色不回退、开关回退、
  端到端 system+assistant 改而 user 不改、多模态 text part）；变异（函数直返原串）
  等价于开关关闭用例，已被 `TestNeutralizeForRole_SwitchOff` 捕获。
- 涉及文件: `keyword_neutralize.go`、`payload.go`、`usage_config.go`、`main.go`、
  `dsh_fingerprint_test.go`（新增）。

## 0.21.22

### Fix - 账号级永久封禁（11140）不再进入探活候选

- 背景: 2026-11-09 生产观测到被封禁账号 `33d23f97` 在 60 分钟内被探活 **66 次**，
  全部返回 `403 {"code":11140,"msg":"request illegal"}`，纯属浪费上游调用。
- 根因: `failoverProbeTargets` 的候选判据只看「是否被本机制禁用」，不区分禁用原因。
  11140 表示**凭据已被上游封死**（账号级永久封禁），换模型、等冷却、人工启用都不会
  解除；它却与可恢复的临时禁用（限流/额度/抖动）走同一条 10 分钟探活路径。
- 修复: 新增 `failover_permanent` 盘上标记与 `isPermanentBanError` 判据（只认 11140，
  与 11128 渠道级拦截、6004 模型限流严格区分）；`noteUpstreamBlockHit` 命中时写入该
  标记；`failoverProbeTargets` 跳过带该标记的账号。
- 语义边界: 只写 `failover_permanent`，不改变 `disabled` 语义 —— 账号仍由既有
  `failover_disable` 机制禁用，人工启用后该标记仍在，探活继续跳过。这是刻意的：
  上游封禁不会因人工启用而解除。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增 `permanent_ban_test.go`
  三组用例（11140 识别边界 6 条、盘上标记解析、探活候选端到端排除）；变异移除候选
  筛选中的 `doc.permanent` 判断后 `TestFailoverProbeTargetsSkipsPermanentBan` 失败。
- 涉及文件: `failover_disable.go`、`model_circuit.go`、`permanent_ban_test.go`（新增）。

## 0.21.21

### Fix - 补实例所有权守卫，热重载后旧实例不再并行探活

- 背景: 2026-11-08 观测到 workbuddy 单账号 `33d23f97` 在 60 分钟内被探活 **54 次**
  （探活周期为 10 分钟，应为 6 次）；同期 18 条 11128 渠道级拦截日志也来自探活
  逐账号触发。
- 根因: 本插件缺少实例所有权守卫。宿主热重载只把旧 `.so` 记入 retired 列表、
  **不调用 `plugin_shutdown`**，旧实例的 `for range ticker.C` 常驻循环不会结束；
  而 `failoverTickMu` 是**进程内** mutex，旧实例与新实例各有独立副本，TryLock
  完全无法跨实例去重。
- 修复: 新增 `instance_guard.go`（与 traework 同源，标记文件名按插件区分）；
  `init()` 抢占实例所有权；探活循环每轮与**逐账号**两处检查，被取代的旧实例
  在探到下一个账号前即退出；外部启用对账循环同样加守卫。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增
  `instance_guard_test.go` 与 `probe_guard_test.go`（被取代实例零探测、活跃实例正常
  探测、标记缺失放行）；变异移除逐账号守卫后测试失败。
- 涉及文件: `instance_guard.go`（新增）、`instance_guard_test.go`（新增）、
  `probe_guard_test.go`（新增）、`main.go`、`failover_disable.go`。

## 0.21.20

### Fix - 改用可见连字符改写 system prompt 黑名单品牌词（0.21.19 的零宽方案经上游实测无效）

- 背景: 0.21.19 采用社区流传的「在品牌词中间插入零宽空格 U+200B 打断子串匹配」方案。
  发布前用生产真实 token 对上游做三组 A/B（同一 endpoint、同一账号、唯一变量是
  system prompt 词形），结果是：对照组 200、原样 `DeepSeek Harness` → 400/11128、
  **插入零宽空格后仍然 400/11128**。社区方案在本链路上不成立。
- 一手二分证据（2026-11-08，`copilot.tencent.com/v2/chat/completions`，请求体 >1KB
  以稳定触发；上游对短 prompt 会放过，这是最容易误判成偶发抖动的地方）:

  | system prompt 中的词形 | HTTP | code |
  |---|---|---|
  | `You are an AI agent.`（对照） | 200 | — |
  | `DeepSeek Harness` | 400 | 11128 |
  | `deepseek harness`（小写） | 400 | 11128 |
  | `DeepSeek  Harness`（双空格） | 400 | 11128 |
  | `DeepSeek\u00a0Harness`（NBSP） | 400 | 11128 |
  | `DeepSeek\u200b Harness`（零宽空格） | 400 | 11128 |
  | `DeepSeek\u200c Harness`（零宽非连接符） | 400 | 11128 |
  | **`DeepSeek-Harness`（可见连字符）** | **200** | — |
  | 只写 `DeepSeek` / 只写 `Harness` / `DSH` | 200 | — |

- 根因修正: 上游在匹配前会先把不可见字符（零宽族 U+200B/U+200C、BOM 等）归一化
  剥离，再做子串匹配，所以零宽方案不可能生效；只有**可见**分隔符才能真正打断。
- 修复: 规则改为把 `DeepSeek` 与 `Harness` 之间的空白与零宽族统一替换为连字符，
  产出 `DeepSeek-Harness`——实测 200，且仍是同一产品名，模型侧语义不变。
- 保留: 路径语境跳过（匹配前后紧邻 `/` 或 `\` 时原样保留，避免把坏路径交给工具）；
  Claude Code 身份行继续用插入可见词 `tool` 的历史改写；删除 `Default branch`
  那条 old == new 的历史 no-op（从未生效，留着只会误导）。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增 12 条回归测试
  （九种词形、幂等性、输出不含任何不可见字符、路径保留、多模态 part、端到端 body）。
- 涉及文件: `keyword_neutralize.go`、`payload.go`、`sanitize_test.go`、`main.go`、`VERSION`。

## 0.21.19（已被 0.21.20 取代）

> 状态: 该版本采用零宽空格方案，经上游真机 A/B 证明**无效**（零宽字符被归一化剥离后
> 仍命中子串）。保留本条以记录结论，实际生效的修复见 0.21.20。

### Fix - 出站前无损中和 system prompt 黑名单品牌词，修复 DSH 客户端 11128「渠道未获批准」全量失败

- 背景（2026-11-08 用户实证）: DSH（DeepSeek Harness）客户端经本插件调用 workbuddy
  账号模型时，全部请求返回 `HTTP 400 {"code":11128,"msg":"Illegal API invocation from
  an unapproved channel"}`。换账号、换域名、补齐 13 个请求头均无效。
- 根因: 上游对 `messages` 内容做**子串级**关键词风控，命中 `DeepSeek Harness` 即整
  请求拒绝；`unapproved channel` 文案与实际原因无关（短 prompt 且正文 <1KB 时可能不触发，
  容易误判成偶发抖动）。0.21.18 只做到「不把这类失败记到账号头上」，请求本身仍然每次失败。
- 修复: 新增 `keyword_neutralize.go`，接在 `rewriteSystemInPlace` 既有清洗链路上，对所有
  消息文本做无损中和——在敏感短语内部插入零宽空格 `U+200B`。上游子串匹配不再命中，而零宽
  空格不参与分词，模型读到的语义与上下文完全不变（无裁剪、无改写、无降级）。
- 路径保护: 匹配前后紧邻 `/` 或 `\` 时跳过，避免把运行时注入的真实路径
  （如 `D:\10_COD\DeepSeek Harness\resources\app.asar\dsh\`）改成不可见坏路径，导致
  工具调用全部失败且肉眼无法排查。
- 同时修复: `sanitizeBlockedTemplates` 原有两条替换中，`Default branch` 一条 old == new
  属 no-op、`Claude Code` 一条与自身单测互相矛盾（单测恒红）。统一改为同一套零宽中和机制，
  并补 9 条回归测试（无损性、路径保留、混合文本、大小写/非常规空白、端到端
  `prepareUpstreamBody`）。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；哨兵法确认新测试真实参与编译。
- 涉及文件: `keyword_neutralize.go`（新增）、`payload.go`、`sanitize_test.go`、`main.go`、`VERSION`。

## 0.21.18

### Fix - 失败信封补 http_status 字段，上游拦截不再跨凭据扇出（真正的根因）

- 背景: 0.21.15 / 0.21.16 两次修复后，生产复验仍观测到单请求扇出 17 个账号
  （19:24 两个请求各 17 次 `upstream execution failed`），日志中错误文本始终
  是未包装的 `upstream 400: {"code":11128,...}`，说明前两次改动没有实际生效。
- 根因: `envelopeError` 结构体只有 `code` + `message` 两个字段，
  **没有 http_status**。`errorEnvelope` 因此从未把状态码写进信封，
  宿主 `statusCodeFromError` 恒得 0、`isRequestInvalidError` 判否，
  `executeMixedOnce` 逐个凭据重试。0.21.15 加在
  `envelopeHTTPStatusForError` 里的 400 分支等于死代码。
- 修复: `envelopeError` 补 `HTTPStatus int \`json:"http_status,omitempty"\``，
  `errorEnvelope` 用 `envelopeHTTPStatusForError(message)` 赋值。
  既有的 11128 → 400 判据随之生效，宿主按请求级故障处理，不再换凭据。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增
  `TestErrorEnvelopeCarriesChannelBlockStatus`（信封带 400、普通失败不带）；
  变异移除 HTTPStatus 赋值后测试失败。生产 .so `strings` 校验确认含新代码。
- 涉及文件: `main.go`、`stream_error_envelope_test.go`。

## 0.21.17

### Fix - cleanChunkJSON 整帧丢弃「空 delta + 顶层 usage」的终止计费帧，致下游 Tokens 记 "-" 零计费

- 背景（2026-11-08 生产实证）: 同一份 `cleanChunkJSON` 在 qwenwork 已于 2026-10-18 修过
  （0.2.8），但 workbuddy / workbuddy-ai / qoderwork / qoder-ai 四个插件的副本仍是修复前版本。
  上游把 usage 挂在 `delta:{}` 且无 `finish_reason` 的 chunk 上，旧逻辑把这类「全空 delta」
  一律当噪声整帧丢弃 → 宿主与 new-api 拿不到 token 数，使用日志 Tokens 列显示 `-`、
  该段流量零计费。当日 feed 里 workbuddy 有 6 条「成功但零用量」记录（05:35–05:48Z，均为
  `deepseek-v4.1-flash`），new-api 同时段出现「上游没有返回计费信息，无法扣费」。
- 根因: [stream.go](file:///F:/cpa-plugin/workbuddy/stream.go) 的 `cleanChunkJSON` 在
  `len(delta)==0` 且 `finish_reason` 为空时直接 `return ""`，而顶层 `usage` 是终止计费帧的
  唯一载体，被连带抹掉。
- 修复: 该分支内先查 `obj["usage"]`，存在则 `continue`（保留整帧、仍清空 `function_call` /
  空 `tool_calls` 噪声），否则维持原丢弃语义。
- 测试: `cleanchunk_test.go` 新增 `TestCleanChunkJSONKeepsUsageOnlyFrame` 与
  `TestCleanChunkJSONDropsEmptyNoSignalFrameWithoutUsage`（既有 7 个用例全部保留）。
  变异验证：把 `hasUsage` 分支删掉后两条 usage 用例**精确 FAIL**，还原后
  `cgo-shim-build.py workbuddy` build/vet/test 全绿。


## 0.21.16

### Fix - 上游拦截（11128）在流式路径同样不再跨凭据扇出

- 背景: 0.21.15 给失败信封补了 http_status=400，但生产复验显示 11128 仍单请求扇出
  17 个账号（部署后 25 分钟 65 个请求）。112 已归零，说明非流式路径修好了，
  流式路径没修好。
- 根因: 宿主流式 emit 通道（`rpcStreamEmitRequest`）只有 `stream_id` / `payload` /
  `error` 三个字段，**没有 http_status**；`error` 被映射为 `chunk.Err` 纯文本，
  宿主 `statusCodeFromError` 恒得 0，`isRequestInvalidError` 判否，
  `executeStreamWithModelPool` 继续换下一个凭据。
- 修复: `marshalStreamErrorEnvelope` 在命中上游拦截时把 `error` 改写成标准
  OpenAI 错误 JSON（`{"error":{"code":"invalid_request_error","type":"invalid_request_error","message":...}}`）。
  宿主 `clienterror.IsRequestFault` 的第二条通路要求错误文本本身是合法 JSON 且
  `error.code` 命中其白名单，命中即判请求级故障，不冷却凭据、不跨凭据轮转。
  普通错误仍以纯文本发送，行为不变。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增
  `TestMarshalStreamErrorEnvelopeChannelBlockJSON`（JSON 合法性、code 白名单、
  保留 11128 便于排障、普通错误不包装四条断言）；变异移除包装后测试失败。
- 涉及文件: `stream.go`、`stream_error_envelope_test.go`。

## 0.21.15

### Fix - 上游拦截（11128）不再跨凭据扇出整池

- 背景: 2026-11-08 生产观测发现单请求扇出 **17 个账号**，3 小时内 62 个请求产生 583 条
  `upstream 400: {"code":11128,...}` 失败；上游报文自带 `retry_policy:{"retry":false}`。
- 根因: 插件侧已由 `noteUpstreamBlockHit` 停止同请求换号且不罚号，但失败信封
  （`envelopeError`）没有 `http_status` 字段，宿主 `statusCodeFromError` 恒得 0，
  `isRequestInvalidError` 判否，`executeMixedOnce` / `executeStreamMixedOnce` 于是逐个
  凭据重试，把一次请求放大成 N 次上游调用。
- 修复: `envelopeHTTPStatusForError` 在断流 502 之外新增「上游拦截 → 400」分支，
  使宿主 `IsRequestFault(400)` 命中请求级故障，既不冷却凭据也不跨凭据轮转。
  判据复用 `isModelBlockedError`（11128 且非 11140），账号级封禁不受影响。
- 验证: `python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿；
  新增 `TestEnvelopeHTTPStatusForChannelBlock` 覆盖渠道级拦截 400、11140 不误判、
  普通 400 无状态码三条边界；变异验证移除该分支后测试失败。
- 涉及文件: `policy.go`、`stream_error_envelope_test.go`。

## 0.21.13

### Fix - 失败禁用与手动启用联动（生产整池被禁用的根因）

- 背景: 2026-11-07 19:49 生产全池 19 个 workbuddy 账号在 3 秒内被逐个写盘禁用；手动全部启用后，后续失败不再触发禁用，两侧状态无法配合。
- 根因一（整池清零）: 上游 `400 {"code":11128,"msg":"Illegal API invocation from an unapproved channel"}` 被 `isModelBlockedError` 判为「账号×模型拦截」，走 `recordFailureScoped` 无条件写盘禁用。该错误惩罚的是**调用渠道**，同进程换任何账号都会重演，一次请求逐号换号就把池摘光。
- 根因二（失败不再禁用）: 走宿主管理 API 恢复成功后不写盘，`failover_disable` 标记永久残留在物理文档；探活候选按标记枚举，已启用的号每 10 分钟被重新「恢复」一次，`resetCooldownState` 顺带把连续失败计数清零，真实失败永远攒不到写盘门限（生产 16 个号带着 10-31 / 11-03 / 11-07 的陈旧标记反复被探活）。
- 根因三（手动启用不联动）: 对账只在 10 分钟探活 tick 里跑，且只清内存与 sidecar、不清盘上标记，手动启用后最长 10 分钟仍被插件排除。
- 修复:
  - 新增 `isChannelBlockError`（11128 + `unapproved channel` / `Illegal API invocation`）→ 归入 `failureScopeUpstreamBusy`：不记冷却、不禁用、不换号；普通 11128 仍按账号×模型拦截处理。三处调用点统一走 `noteUpstreamBlockHit`，新增调用点无法绕过判据。
  - 恢复路径无论 API 成败都落盘清理三个标记键；新增 `persistFailoverMarkersCleared` / `clearFailoverMarkersInDoc`。
  - 探活候选判据收紧为「盘上 `disabled:true` 且带本机制标记」或「sidecar 记禁用」，`disabled:false` + 残留标记一律视为陈旧标记；候选按 `auth_index` 去重（生产日志里同号一轮被探两次）。
  - 新增独立对账循环（2 分钟）与启动即对账：外部启用后清内存 / sidecar / 盘上标记，并对确曾归属本机制的号重置连续失败计数；健康号的计数不受影响。
  - 新增全池保底：禁用会把池内可用账号降到 0 时拒绝写盘（单账号部署与列表不可用时不阻断）。
  - 宿主已禁用但盘上无本机制标记（归属已丢失）时，探活清理插件侧 sidecar，避免账号在手动启用后仍被永久排除。
- 验证: `python scripts/cgo-shim-build.py workbuddy` build / vet / test 全绿；新增 `failover_sync_test.go` 9 组用例覆盖渠道级拦截不罚号、陈旧标记不进候选、候选去重、API 恢复清盘上标记、对账清标记与计数、健康号计数保留、全池保底、单账号放行、归属丢失自愈。
- 涉及文件: `failure_class.go`、`model_circuit.go`、`main.go`、`stream.go`、`failover_disable.go`、`failover_disable_test.go`、`failover_sync_test.go`。

## 0.21.12

### Fix - 删除自研 max_tokens 控制，改为「显式值零干预」（对齐社区共识）

- 背景: 实拉 GitHub 七家 WorkBuddy 反代项目（tonny0812/workbuddy2api、lovingfish/workbuddy-cliproxy、sixzjd/dsh-workbuddy-connect、dingminhua/dsh-connect-workbuddy、linguo2625469/workbuddy2api-panel、ardeyouxipianyi/workbuddy2api-hub、ithtelab/workbuddy-manager）源码核对，**无一做「抬升客户端显式 max_tokens」或「统一输出地板」**；叠加本方 2026-11-07 生产事故（`max_tokens=2000` 被放宽到 128000，实际生成 12000~22000 tokens / 80~145 秒被判超时）。
- 删除的四类控制: ①`minMaxTokensFloor=32768` 统一最低输出底线；②`defaultMaxOutputTokens` / `defaultReasoningMaxTokens=128000` 统一上限；③推理模式下把客户端 `<=8192` 放宽到 128000；④模型元数据 `MaxCompletionTokens` 无条件抬至 128000。
- 保留的两条归一化: `max_completion_tokens` → `max_tokens` 别名翻译（显式 `max_tokens` 优先，别名一律删除、非正整数不翻译）、GPT 系 `max_tokens < 16` 抬至 16（上游 `code=11133`，两家独立实测 15 拒 / 16 过）。
- 元数据: `maxOutputTokens()` 改为原样透传上游值，上游未提供时留 0（不虚报、不猜值）。
- 未传语义: 客户端不传时不写 `max_tokens`，由上游默认值决定。
- 验证: `python scripts/cgo-shim-build.py workbuddy` 的 build / vet / test 全绿；`max_tokens_test.go` 重写，覆盖生产事故回归（显式 2000 → 2000）、不放宽（8192 → 8192）、不套地板（100 → 100）、不预截断（200000 → 200000）、别名翻译、畸形值不洗白、GPT 下限。
- 涉及文件: `model_specs.go`（重写为最小干预）、请求侧（`payload.go` / `body.go` / `upstream.go` / `executor.go` 之一）、`models.go`（元数据侧）、`max_tokens_test.go`。

## 0.21.11

### Fix - 客户端显式 max_tokens 不再被放大到 128k（长推理卡死的根因）

- 背景: 2026-11-07 生产压测（`deepseek-v4.1-flash`，同一 prompt、`max_tokens=2000`、`reasoning_effort=max`）实测单请求生成 **12030~21943 tokens**、耗时 **81~145 秒**，调用方判为超时/卡死。
- 根因: `computeAdaptiveMaxTokens` 第 2 步「思考模式下客户端传保守小值（<=8192）一律放宽至 `defaultReasoningMaxTokens`」把 2000 放大 64 倍到 128000，模型因此可以无限推理；输出上限本属调用方显式契约，插件不应单方面扩大。
- 修复: 客户端显式传入 `max_tokens` 时原样尊重，仅做上限截断；只有未传（<=0）时才补足为该模式统一上限。`applyMaxTokensFloor` 不再作用于显式值（非推理档传 8192 也从「抬到 32768」改为「保留 8192」）。
- 影响面: 显式传 `max_tokens` 的全部请求；未传时行为不变（仍补足 128000）。
- 验证: `max_tokens_test.go` 断言同步（推理档 8192 保留、2000 保留、非推理档 8192 保留、`relaxMaxTokensInPlace` 对显式值不再改写 payload）；`cgo-shim-build.py workbuddy` build/vet/test 全绿。

## 0.21.10

### Feat - 非推理输出上限由 64000 抬升至 128000

- 变更: `defaultMaxOutputTokens` 由 64000 抬升至 128000，与 `defaultReasoningMaxTokens` 齐平；`minMaxTokensFloor` 保持 32768、`defaultContextWindow` 保持 1048576 不变。
- 动机: 模型元数据广播层（`models.go` 的 `maxOutputTokens()`）自 2026-10-30 起对全部模型已宣称 128000，而请求体自适应层在非推理模式仍只发 64000，形成「元数据 128k、实际 64k」的自相矛盾，长总结与上下文压缩场景被提前截断。
- 影响: 客户端未传 `max_tokens` 时，非推理请求的补足值由 64000 变为 128000；传入超过 128000 的值截断至 128000；传入低于 32768 的值仍抬升至 32768 底线；推理模式行为不变。
- 验证: `python scripts/cgo-shim-build.py workbuddy` 的 build/vet/test 全绿；`max_tokens_test.go` 全部期望值同步更新。

## 0.21.9

### Fix - 兼容宿主主面板 enc::v2:: 密钥格式（修复面板 401）

- 背景: 宿主主面板 `management.html` 于 2026-10-31 自动更新后，把 `cli-proxy-auth` 的密钥混淆格式从 `enc::v1::` 升级为 `enc::v2::`，XOR key 由 `salt|host|userAgent` 改为 `salt|host`。
- 问题: 插件面板 `deobfuscate()` 只识别 `enc::v1::`，遇到 v2 前缀时原样返回密文，`JSON.parse` 失败导致取不到管理密钥。若 sessionStorage 里还残留旧流程写入的密文，面板会持续用错误 Bearer 请求管理接口，停在「management key 无效或缺失（将自动重试）」并无法自愈。
- 修复: 新增 `ENC_PREFIX_V2` 与带版本参数的 `_keyBytes(v2)`；`deobfuscate()` 先按 v2 解、再回退 v1，兼容升级前写入的旧值；新增 `readSessionKey()`，读取 sessionStorage 时若命中 `enc::` 密文前缀即判定为脏值并清除，让 `getKey()` 回落到 localStorage / URL / 手动输入。
- 影响范围: 仅前端 `panel.html`，后端零改动；账号数据、路由与鉴权语义不变。
- 验证: 复刻宿主真实算法构造 v1 / v2 双格式密文，10 个插件面板在「干净 v2」「sessionStorage 残留 v2」「旧版 v1」三种场景下均解出正确密钥；`node new Function` 语法校验通过；`cgo-shim-build.py` build/vet/test 全绿。

## 0.21.7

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

- `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增 `credits_export_zip_test.go` 覆盖文件名生成、同名去重、每账号一文件、单账号失败容错、空账号列表、宿主列表报错六条路径。

## 0.21.6

### Fix - 禁用状态改由 CPA 管理接口写入宿主路由真相源

- 缺陷(生产实证 2026-10-28): 三类禁用（failover / low_credit / exhausted）原本只直写物理 auth 文件的 `disabled` 字段。宿主用 MySQL 存储时物理文件只是镜像，路由真相源在 DB；宿主下一次 persist 会用内存态把镜像覆盖回 `disabled:false`，插件写的归属标记也被白名单裁剪丢弃。结果是插件认为已禁用、宿主照样把这个号发给插件，双源长期分叉；被污染的号还会被探活反复回放、每次 429，sidecar 记录永远清不掉。
- 修复: 新增 `cpa_disable_sync.go`，把禁用/恢复的权威落点改为 `PATCH /v0/management/auth-files/status`——它与认证文件管理页 toggle 走同一条链路（`applyAuthDisabledState` + `authManager.Update` → `persist` → `store.Save`），因此宿主内存态与 DB 同时被改写，宿主选择器真正跳过该账号。
- 归属不变: 归属判断（谁的禁用谁负责恢复）仍只靠 sidecar + 物理文件标记，API 只承载 `disabled`。manual_disable（用户手动禁用）分支不调用该接口。
- 兜底: 未配置密钥时该通道整体不启用（行为与 0.21.5 完全一致）；配置了但调用失败时回落原写盘路径，并打 `cpa disable api failed, fallback to disk` 降级日志。
- 配置: 新增 `cpa_management_url`（默认 `http://127.0.0.1:8317`，末尾斜杠自动裁除）与 `cpa_management_key`（config_yaml 优先 → env `WB_CPA_MANAGEMENT_KEY` → `CPA_MANAGEMENT_KEY`）。密钥只用于请求头，任何日志与回显都不输出其值。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；新增用例锁定「配密钥走 API 且不写盘」「未配密钥写盘零回归」「API 非 2xx 回落写盘」「恢复请求 disabled=false」「API 成功时不产生写盘」「真实 HTTP 服务校验方法/路径/Bearer 头」，并用引用新符号的必失败哨兵确认新测试真实进编译。

## 0.21.5

### Change - 失败冷却阶梯放宽为 10 分钟起、60 分钟封顶

- 背景: 旧阶梯是 `60s × 连续失败次数`、10 分钟封顶（10 档封顶）。生产实证（2026-10-27）：某账号 429「今日额度已超」后已 21 次连续失败，稳定压在 10 分钟封顶档，于是每约 10 分钟就被路由撞一次、再失败一次——症状是「每 10 分钟一条 429」的周期性噪音。
- 变更: `failoverCooldownBase` 60s → 10 分钟；`failoverCooldownMax` 10 分钟 → 60 分钟。阶梯变为 10m / 20m / 30m / 40m / 50m / 60m，封顶档由 10 降为 6（`failoverCooldownLadderCap` 仍由 `Max / Base` 推导，无需另改）。
- 影响: 持续失败的坏账号被撞频率降为原来的 1/6；代价是真正需要恢复的账号在封顶后最多等 60 分钟。一次成功仍立即清零回落，`pruneFailoverStates` 只在计数归零时清理，冷却变长不会误清状态。
- 边界: 只改内存阶梯冷却时长，未改禁用写盘、探活周期（仍为 10 分钟）、失败分类与归因维度。各插件独立版本，本轮只改 workbuddy。
- 验证: `cgo-shim-build.py workbuddy` build / vet / test 全绿；`TestFailoverCooldownFor_Ladder` 锁定新的 6 档阶梯与封顶值，同步 4 个旧时长断言用例（403 阶梯、业务 4xx 排除、冷却到期递增、账号×模型维度、软失败阶梯）。

## 0.21.4

### Fix - 失败禁用状态跨插件重启存活（新增 sidecar 真相源）

- 缺陷: 失败禁用的路由判据只读内存集合 `failoverDisabledLocal`，插件热重载或进程重启后该集合为空且**没有任何从盘上重建的载入路径**——被禁用的账号会重新接流量。这正是面板「写盘未生效·仍在接流量」长期无法根治的直接原因之一。
- 缺陷: 禁用探活候选只认宿主列表的 `f.Disabled`。宿主没吸收写盘时列表仍报 enabled，该号既被路由排除、又永远进不了探活候选，只能人工启用——比不排除更糟的死角。
- 缺陷: 周期对账按「宿主报 enabled」清排除集合。写盘未落地时宿主同样报 enabled，于是刚摘掉的坏号被放回流量。
- 修复: 新增 `failover_state.go`，把禁用状态落到插件自有 sidecar `<CPA root>/data/workbuddy-failover.json`，与积分快照**分文件**（高频整份替换会冲掉低频故障态）。禁用 / 解除 / 成功恢复 / 外部启用对账四处同步维护。
- 路由: `isAccountCoolingDown` 增加第二层判据 `failoverStateIsDisabled`，排在内存集合之后、阶梯冷却之前。这条链路不经过宿主，不受宿主 persist 抹标记与 fsnotify 失效影响。
- 探活: 候选判据改为「sidecar 记禁用」或「盘上带本机制标记」；模型名在内存集合为空时从 sidecar 取，保证重启后仍知道该回放哪个模型。
- 对账: 判据由「宿主报 enabled」改为「盘上确实 `disabled:false`」，写盘未吸收不再被误判成用户启用。
- 容错: sidecar 读取一律按空状态处理（缺失 / 损坏 / 版本不认识），写盘失败只记日志不阻断——丢一次禁用只会让号多接一点流量，panic 会让整插件不可用。
- 验证: 新增 10 个用例，核心为「禁用后清空全部内存（模拟重启），`isAccountCoolingDown` 仍返回 true」。变异「移除 sidecar 路由判据」「禁用不落盘」「对账按宿主 enabled 清」「探活退回只认盘上标记」四个方向全部 KILLED。

## 0.21.3

### Feat - 账号池准入闸门（默认 > 20）

- 背景: 慢速判据是各账号中位数的下四分位（P25）。池子太小时该统计量退化成「取较小值」——两个账号里任一次网络抖动就会让其中一个被判慢、两号互相顶替；池内单个毛刺账号即可拉低基准。2026-10-25 生产实证：激进参数下池内 TTFT 仅 1.26 倍差却持续判慢，冷却主体在两号之间反复跳变。
- 闸门: 账号总数（**启用 + 停用**）须严格大于 `slow_min_pool_size`（默认 20）才触发判定。计数含停用账号——停用多是临时的（额度耗尽、探活中），池子真实规模应按归属算；否则一次批量临时禁用就会让机制忽开忽关。
- 位置: 闸门放在**打点之前**而非只在判定里。账号数不足时连样本都不记——池子长大后若拿着欠账的陈旧样本立刻判一轮，等于用不成立的历史数据误判。
- 取数: 账号枚举走宿主 RPC（跨进程），绝不能放每请求热路径。改为独立 ticker 每 10 分钟探测一次，判定入口只读内存缓存。探测失败保留上一次已知值（RPC 偶发失败不该让闸门忽开忽关）；首轮立即探测，不留盲区。
- 未探测状态: 缓存零值一律视为不达标（保守关闭）。宁可晚一个刷新周期生效，也不能在未知规模下用退化基准误判。
- 配置: 新增 `slow_min_pool_size` 配置项与面板字段。
- 验证: 新增 4 个用例（≤20 不判 / 21 放行 / 闸门在打点前 / 未探测保守关闭 / 阈值可配置）；变异「闸门恒放行」「闸门只拦判定不拦打点」「> 改 >=」全部 KILLED。

## 0.21.2

### Fix - 慢速冷却到期日志重复刷屏

- 缺陷: `recordSlowSample` 检测到冷却已过期时只记 `expiredAfter` 而**没有清零** `cooldownUntil`。于是「已过期」条件在后续每条成功请求上都成立，同一账号 1 分钟内刷了 8 条重复的 `slow cooldown expired` 日志。
- 修复: 打点后立即把 `cooldownUntil` 清零——到期是一次性事件，恢复日志只应出现一次。
- 验证: 新增 `TestSlowCooldownExpiryLogsOnce`（连续 3 次成功只允许 1 条日志）；变异「去掉清零」KILLED。
- 说明: 该缺陷同时存在于本轮新移植的 traework / qoderwork / zcode，已一并修复并各加同款用例。

## 0.21.1

### Fix - 慢速冷却补判定日志（可观测性缺口）

- 背景: 0.21.0 上线后排查误判时发现该模块**零日志输出**，线上只能靠轮询 `/accounts` 的 `slow_cooling_models` 与反推 token-usage 数据，无法回答「判了谁、为什么判、参数什么时候被改的」。生产曾因临时调低的测试阈值被遗留而持续误伤正常账号，且无任何痕迹可查。
- 判定取证: 进入冷却时打印 `auth / model / median / baseline / ratio / threshold / samples / cooldown / released`，把判据的三个输入一次记全，可直接区分「账号真慢」与「阈值配错」。
- 防抽干留痕: 同模型全池被判慢时放开一半的行为单独打印被放开的账号清单。该行为与「到期自然恢复」在面板上都表现为不再冷却，成因完全不同，必须可区分。
- 到期恢复留痕: 冷却过期后账号再次成功时打印 `expired_after` 与本次 TTFT。检测点放在 `recordSlowSample`（本就持写锁、只在真实成功时走到），**没有**放进 `slowCoolingDown`——后者挂在每请求路由热路径，必须保持纯读语义。
- 配置变更留痕: 6 个 `slow_*` 键任一变化时打印生效值。插件配置重载是宿主侧高频动作，因此只在真正变化时打印，避免刷屏。
- 锁纪律: 三条日志全部移到 `slowMu` 解锁之后。`log.Printf` 会做 I/O，持锁期间写日志会让所有路由判定排队。
- 修复一处实现缺陷（由新用例暴露）: `recordSlowSample` 原先先判断「冷却中」再判断到期，导致过期后的第一条样本被当作仍在冷却而提前返回，恢复事件永远不会被记录。
- 验证: 新增 `slow_logging_test.go` 6 用例；**5 项变异全部 KILLED**（删除判定日志 / 删除防抽干日志 / 替换到期日志文案 / 配置日志条件恒假 / `slowCoolingDown` 改为写操作）。其中两项首轮被**编译期**拦截（删日志后变量未使用），据此改用可通过编译的语义变异重跑。cgo-shim build+vet+test 全绿，gofmt 干净。
- 边界: 只补日志与可观测性，未改判定算法与阈值；`slowCooldownSnapshot`（剩余冷却时长 + 窗口平均 TTFT）仍未暴露到 API，面板只能显示「在冷却」看不到慢到什么程度。

## 0.21.0

### Feat - 慢速账号 TTFT 拥堵自动冷却（账号 × 模型级）

- 背景: 生产 Token 用量面板显示同一模型 `deepseek-v4.1-flash` 的首字延迟在 13s~21s 之间明显分层，慢的一批集中在固定账号。这类账号每次都能返回 200，现有失败冷却完全抓不到，会一直留在路由池里持续拉低整体响应速度。
- 关键判读: **绝对阈值不可用**。同一批请求的 input 普遍在 33 万 tokens 量级，prefill 本身就落在十几秒，按「TTFT > 10s 就冷却」会把整池健康账号一次禁光。判据必须是**同模型横向相对对比**。
- 判据: 同模型、窗口内样本达标的账号，其 TTFT 中位数达到「全池基准 × 倍数阈值」且高于绝对下限时判慢。基准取各账号中位数的**下四分位（P25）**——用中位数会在「慢号占多数」的池子里被抬到慢号水平、一个也判不出来；取最小值又会被单个超快号压到地板、批量误伤正常号。
- 状态: 全新独立的 `slow_account.go`，与失败冷却、轮换冷却三者互不干扰。慢速冷却**只走内存、不写盘禁用**——慢是性能问题不是故障，写盘禁用要求探活恢复，对慢账号过重。到期自动恢复。
- 接入: `scheduler.pick` / `pickNextAuthForModel` / 非流式前置拦截 / 流式前置拦截四处，与轮换冷却并列；同模型全池被判慢时放开一半防抽干。
- **前置缺陷修复（阻断项）**: `started` 在 executor 入口只取一次且跨 attempt 复用，而 `collector` 每轮新建，导致「账号 A 失败耗时 10s → 换到 B、B 首帧 2s」被记成 12s，**A 的失败耗时被算到健康账号 B 头上**。慢速判据直接吃这个数会误禁健康账号，故先改为 per-attempt 计时基准。
- 非流式路径补齐: `doExecuteOnce` 早已算出 `firstByteAt` 却直接丢弃，改为上抛并在成功时写入 `publishUsage`（此前该路径 TTFT 恒为 0）。
- 配置: 6 个键全部登记进 `ConfigFields`（`slow_account_enabled` / `slow_ttft_ratio_x10` / `slow_window_minutes` / `slow_min_samples` / `slow_cooldown_minutes` / `slow_min_ttft_ms`），默认 2.5 倍 / 15 分钟窗 / 5 样本 / 10 分钟冷却 / 3s 下限。
- 面板: 新增 `slow_cooling_models` 清单字段与「慢速让位 · <模型>」徽章。慢速冷却按账号×模型生效，不是账号整体停用，因此必须逐模型列出而非折叠成布尔徽章。
- 验证: 新增 4 个测试文件共 20 个用例；**5 项变异全部 KILLED**（去掉绝对下限 / 断开 `scheduler.pick` 过滤调用 / 去掉样本门槛 / 基准退化为最小值 / 基准改回中位数）。其中「断开调度过滤」与「基准退化」首轮**存活**，据此补了调度路径用例与基准敏感性用例。cgo-shim build+vet+test 全绿；`panel.html` 两块脚本 `node --check` PASS。
- 边界: 本轮只在 workbuddy 落地，其它 provider 插件未同步；生产默认开启但需观察 `slow_cooling_models` 是否出现批量增长以确认阈值合适。

## 0.20.2

### Fix - 失败禁用的盘上标记被宿主 persist 抹掉后自动补回，并暴露「写盘未生效」

- 背景: 宿主在**每次请求结束后**都会 `m.persist(ctx, auth)`，用内存里的 `Auth.Metadata` 重建物理 auth 文件。那份 Metadata 只含插件 `auth.parse` 白名单键（`type`/`provider`/`logo`/`note`/`disabled`），本机制的 `failover_disable` / `failover_disable_model` / `failover_disable_at` 不在其中，于是「插件写禁 → 宿主 persist」之后盘上只剩 `disabled:true`。标记一旦丢失，10 分钟探活按标记挑候选就再也找不到这个号，账号停在「宿主禁用、插件不认领」的死角，只能人工启用。
- 生产实证: 2026-10-25 三个账号（`2ca400e3`/`5e6050ba`/`242e1dde`）带着 `failover_disable_at` 存活且 DB `disabled=true`，证明写盘链路本身可用；另三个（`700fd592`/`59667798`/`7b251fe4`）在 `03:33:55.74~.765` 这 24 毫秒内被批量重写为 `disabled:false` 且标记全无，DB 更新时间分别停在 `03:28:23`/`03:31:08`/`03:33:52`——文件 mtime 晚于 DB，证明最后一笔写盘不经 MySQL，是插件自身的周期性落盘写回了已被宿主重建过的脏文档。
- 修复: `persistCounterDelta`（watchdog 每 10 分钟一次的唯一插件驱动落盘）在写盘前调用 `restoreFailoverMarkersIntoDoc` 补齐三个标记。补写条件严格限定为「本进程写过禁用」且「盘上确实 `disabled:true`」——前者防止替用户手动禁用或额度耗尽禁用伪造归属，后者防止把已恢复的账号重新标成禁用。`at` 时刻从内存新增的 `failoverDisableAtLocal` 取，保证重建的标记仍是原始禁用时刻而非当前时间。
- 面板: 新增 `failover_unconfirmed` 字段。盘上写着禁用而宿主列表仍 `enabled` 时，徽标改显示「写盘未生效·仍在接流量」而不是「10 分钟探活中」——此前这种情况会把「插件以为禁了、宿主照常路由」显示成「已禁用」，是 6 vs 3 显示分叉的直接来源。
- 验证: 新增 `failover_marker_restore_test.go` 6 个用例；**5 项变异全部 KILLED**（去掉本地归属判据 / 去掉 `disabled` 判据 / 断开 `persistCounterDelta` 的补标记调用 / 丢弃原始禁用时刻 / 面板判据忽略宿主状态）。其中「断开调用」首轮**存活**，暴露纯函数测试不覆盖调用点的缺口，据此为 `counter.go` 补宿主注入点并新增 `TestPersistCounterDelta_RestoresMarkersOnDisk`。cgo-shim build+vet+test 全绿；gofmt 干净（`panel.go` 的既有对齐差异一并修掉）；`panel.html` 两块脚本 `node --check` PASS。
- 边界: 本轮只做「补标记 + 暴露分叉」，不改写禁用通道。宿主 persist 与插件写盘的竞态窗口依然存在（补标记只保证最后一笔不丢），彻底消除需改用 `PATCH /v0/management/auth-files/status` 走宿主自己的禁用通道，属后续独立改动。
- 涉及文件: `counter.go`、`failover_disable.go`、`panel.go`、`panel.html`、新增 `failover_marker_restore_test.go`

## 0.20.1

### Fix - 客户端标识对齐真实客户端：UA 改为 `WorkBuddy/<版本>`、按日同步版本号、补 X-IDE-Version

- 背景: 插件长期发送 `User-Agent: CLI/2.63.2 CodeBuddy/2.63.2`。从官方 CLI 产物（`@tencent-ai/codebuddy-code` 的 `dist/codebuddy.js` 与 `dist/codebuddy-lite-wb.mjs`）反查发现两处偏差：① 上游真实 UA 形态是 `${X-IDE-Name}/${版本}`，双产品名前缀的写法在当前 bundle 中已不存在；② `2.63.2` 停留在 2026-03-17，落后当时最新版 181 个稳定版。真实客户端每次启动都会检查更新，版本长期不动本身就是可观测的异常特征。
- UA: 改为 `WorkBuddy/<产品版本>`。品牌名直接复用 `X-IDE-Name` 的同一常量 `ideNameHeaderValue`，避免 UA 与头部各自为政。
- 版本来源: 从官方发布源 `https://acc-1258344699.cos.accelerate.myqcloud.com/@tencent-ai/codebuddy-code/releases/latest`（纯文本 8 字节，腾讯云 COS）每 24 小时拉取一次并叠加不超过 30 分钟抖动；npm registry 作为备用源；两个源都失败时保留当前值，启动兜底为编译期常量 `builtinClientVersion`。
- 安全边界: 只升不降——新版本必须严格大于当前值且符合三段纯数字（拒绝 `v` 前缀与 `-beta`/`-next` 预发布后缀），失败与脏响应一律不采纳，避免上游发布回退或返回异常内容时削弱现有 UA。
- X-IDE-Version: 补上该头并固定为 `0.0.0`。该字段语义是「宿主 IDE 版本」：官方桌面客户端与 CLI 的缺省值都是 `0.0.0`（bundle 中写作 `IDE_VERSION_HEADER] = ideVersion || "0.0.0"`），独立应用没有宿主 IDE；只有作为 VS Code 等插件运行时才填宿主版本。**该值与 UA 里的产品版本号是两套语义，不随其变化**（有专项不变量测试守护）。
- 配置项: 新增 `client_version`，留空表示每日自动更新；填合法版本号则钉死（自动更新整体让位）。
- 覆盖点: `commonHeaders`（登录/签到/成长/保活等全部通用请求）、`backendHeaders`（聊天补全）、模型发现链路三处头部构造，确保所有上游请求口径一致。
- 涉及文件: `main.go`、`models.go`、`usage_config.go`、新增 `client_version.go` 与 `client_version_test.go`。

## 0.20.0

### Feature - 连续使用轮换：单账号连续承流 1 小时后让位冷却 1 小时（默认开启）

- 背景: 生产实测单个账号在 1000 次请求量级会触发上游频率限制（`6004`），而会话亲和命中后无限滑动续期，导致负载长期压在少数账号上，其余账号几乎无流量。priority 分层对此无效——宿主 `SessionAffinitySelector` 命中缓存时跨所有 priority 层校验绑定，已绑定会话不受 priority 影响。
- 机制: 插件在请求入口独立记账，账号**连续**承流满 `rotation_serve_minutes`（默认 60）后主动让位，进入 `rotation_cooldown_minutes`（默认 60）冷却；冷却期内该账号不再作为调度候选，后续请求改由其它账号承接。因换号发生在插件入口而非依赖宿主 selector，**已绑定会话同样生效**。
- 计时语义: 取「连续使用」而非「累计使用」——距上次使用超过 `rotation_idle_reset_minutes`（默认 10）即视为新一轮并从当前请求重新计时，避免全天零散流量被误判为持续负载。
- 防抽干: 冷却前做一次全冷检查，若除本号外池内账号已全部冷却，先按冷却结束时间从晚到早放开一半（向上取整）再冷却本号；只有本号一个候选时不放开，避免全池无冷却。
- 配置项（4 个，全部可在面板配置）：`rotation_enabled`（默认 true）、`rotation_serve_minutes`（60）、`rotation_cooldown_minutes`（60）、`rotation_idle_reset_minutes`（10）。`serve` 或 `cooldown` 填 0 等同关闭。
- 覆盖点: 插件调度器候选过滤、跨请求换号候选（`pickNextAuthForModel`）、执行入口前置冷却拦截（非流式与流式各一处）、成功路径打点（非流式 / 流式同步 / 异步流式三条）。
- 与失败冷却相互独立: 轮换状态单独存储，不被成功路径的 `resetAccountFailover` 清零，避免 1 小时让位冷却被一次成功立刻抹掉。
- 验证: `usage_rotation_test.go` 8 项单测全绿；三处变异（关闭全冷放开 / 忽略 serve 阈值 / 取消中断重置）均被精准捕获。cgo-shim build + vet + test 全绿。
- 涉及文件: 新增 `usage_rotation.go` `usage_rotation_test.go`；修改 `main.go` `stream.go` `scheduler.go` `failover_retry.go` `usage_config.go` `VERSION`

## 0.19.0

### Feature - 重新接入成长中心（修复旧版「任务永远完不成」的两个根因）

- 背景: 0.16.0 引入的成长中心在 0.17.0 整体移除，原因是用户反馈「成长计划没有生效，任务都没有完成」，生产日志连续 6 轮恒报 `14 accepted, 0 claimed`。本轮实测定位到两个根因后重新接入。
- 根因一（本轮新发现，是真正的第一性原因）: **旧版从未调用 `buddy/first` 领养 Buddy**。未领养时上游对每个任务的 accept 都返回 `prerequisite not met: first_buddy (no buddy instance found)`，因此任务永远锁死。领养后同一批任务立刻转 `accepted` 并带出 `progress{current,target}`。
- 根因二: 旧版完全没有行为上报（`POST /v2/report`）。成长任务进度由服务端行为事件点亮，不发上报则 `current` 永远不动。
- 变更要点:
  1. **Buddy 领养前置链**：`report → buddy/agreement → buddy/first`，排在所有任务操作之前（`growth_run.go` / `growth_run_segments.go`）。
  2. **通用行为上报**（`growth_report.go`）：完整 `chat_request_send` 事件形状，`userId` 必填（缺失时上游返回 200 但静默丢弃，故在发送前拦截）。
  3. **进度口径领奖**：判据改为 `!claimed && target>0 && current>=target`，不再用 `accept_status == "completed"`（该状态会短暂回填后回滚，据此领奖会误领）。
  4. **逐条接单判定**：读 `data.results[i].status`，失败按原因聚合并回显，不再只认 HTTP 状态码。
  5. 七段编排：签到 → Buddy 领养 → 旅行 → 任务 → 补登 → 兑换 → 抽奖 → 盲盒 → 汇总；单账号 180s 预算，分段容错。
  6. 新增 `growth_auto` 配置（默认 true），与签到共用 4 小时 tick；关闭后仅保留面板手动执行。
  7. 面板账号卡片新增「成长中心」按钮与结果摘要行（仅 CN 账号），摘要行同时渲染失败原因。
- 端点契约: 2026-10-24 真实账号实测冻结，见 `doc/2-需求/2026-10-24_120000_workbuddy成长中心重新接入需求.md` §3。四个 base（codebuddy.cn/v2、workbuddy.cn、copilot.tencent.com 带/不带 /v2）全部可用，旧版路径本身无问题；本轮沿用 `{billingBase}/v2/activity/growth`。
- 验证: 单测 15 项全绿（含三处变异自测）；真实 CN 账号经 c-shared 真实 `.so` + ctypes 驱动跑通完整七段，返回 `success:true`、`buddy_unlocked:true`、`errors:null`。详见 `doc/5-tests/2026-10-24_120000_workbuddy成长中心重新接入验证.md`。
- 测试资产: 新增 `scripts/probe_growth_endpoints.py`（端点契约探针，只读优先）与 `scripts/drive_growth_e2e.py`（ctypes 驱动真实插件端到端）。
- 涉及文件: `growth.go` `growth_tasks.go` `growth_status.go` `growth_actions.go` `growth_report.go` `growth_run.go` `growth_run_segments.go` `growth_run_streak.go` `growth_schedule.go` `growth_handler.go` 及 4 个测试文件；`checkin.go` `management.go` `management_test.go` `usage_config.go` `main.go` `panel.html` `README.md` `README_CN.md` `VERSION`

## 0.18.2

### Fix - 面板单卡「刷新」不写积分快照，新加账号永远显示「加载中…」

- 现象: 新加账号后点卡片上的「刷新」，积分确实拉到了（toast 显示剩余额度），但重新进入面板该卡片仍显示「加载中…」，整张卡没有任何积分、额度与徽标。
- 根因: 单卡刷新走 `GET /credits?auth_index=<idx>`，该分支只更新内存缓存 `accountCache`，**从不写 sidecar 快照**；而面板进入是轻载，只读 `data/workbuddy-credits.json`。新账号不在快照里 → 轻载查不到 → 回落为「未知」。其它三条入口（批量刷新 `doFetchOne` / 签到 / 每小时扫描）都写快照，唯独单卡刷新被漏掉。
- 修复: 单卡刷新成功后补与另三条入口同口径的三步——`recordCreditSnapshot` + `gradeCreditsForAuth` + `persistCreditSnapshot`；并把 `hostAuthList`/`hostAuthGet` 改为走既有测试接缝 `hostAuthListFn`/`hostAuthGetFn`（签到与刷新链路早已如此）。
- 验证: 新增 `TestHandleCreditsQuerySingleAccountWritesSnapshot`（端到端驱动 handler，断言快照收录 + 落盘）与 `TestHandleCreditsQuerySingleAccountPersistsOnFailure`（上游失败不得用「未知」覆盖）；变异删除写快照两行 → 前者精确 FAIL，还原后全绿。
- 影响范围: 仅 `/credits` 单账号分支；批量查询（无 `auth_index`，面板无调用方）行为不变。
- 涉及文件: `credits_handler.go` `credits_sweep_test.go` `CHANGELOG.md` `VERSION` `main.go`

## 0.18.1

### Feature - 积分三档分级：落盘快照 + 每小时串行扫描 + 低于 100 硬禁用

- 变更要点:
  1. **积分快照落盘**：新增 sidecar `data/workbuddy-credits.json`，跨重启保存每个账号的积分与档位。不写进 auth 文件——每小时全量刷新若逐个改 auth 文件，会让宿主 fsnotify 每小时触发几十次整池 reload。
  2. **每小时串行全量扫描**（`credits_sweep.go`）：全部账号（不分启用/禁用）逐个拉取，整轮只在末尾原子写盘一次；上一轮未结束时本轮直接丢弃，不排队。
  3. **三档分级**：低于 `low_credit_disable_below`（默认 100，新增配置项）写盘 `disabled: true`；介于该线与 `min_routable_credits`（默认 400，语义由硬排除改为保活线）之间打「保活」标，可路由但在正常档存在时整体让位；以上为正常档。解禁要求积分回到线上**且**探活成功。
  4. **标记认领边界**：`manual_disable` > `failover_disable` > `low_credit_disable`，各管各的恢复；白名单重建时同步搬运低额标记，避免账号永久卡在禁用态。
  5. **watchdog 职责收窄**：不再驱动全量积分刷新（改由小时扫描负责），只保留「测试」标签镜像同步与 10 分钟定时探活，消除两条路径重复打上游。
  6. **面板与签到接入**：面板进入直接读落盘快照（不再进页面就打上游），仍支持手动刷新；手动刷新与签到成功后都会立即重跑分级检查并落盘。
- 影响范围: `scheduler.pick`、请求内换号链、面板选中、会话粘性的积分判据统一收窄为「低于禁用线或已耗尽」；`min_routable_credits` 从硬排除改为保活降级。
- 涉及文件: `credits_snapshot.go` `credits_sweep.go` `credit_disable.go` `credits_sweep_test.go` `policy.go` `scheduler.go` `active_auth.go` `failover_retry.go` `lifecycle.go` `refresh_runner.go` `watchdog.go` `checkin.go` `credits_handler.go` `main.go` `usage_config.go` `panel.go` `panel.html` `README.md` `README_CN.md` `VERSION`

## 0.18.0

### Breaking - 下线 Global 耗尽自动删号；低额红线改为可配置项

- 变更要点:
  1. **删除「Global 账号耗尽自动删除凭据」**：国际版改由 `workbuddy-ai` 插件专门承载，本插件不再对 Global 物理删号。耗尽与 CN 一致只写盘 `disabled: true` + `exhausted_disable` 标记，凭据保留，额度恢复后自动重新启用。
  2. 生命周期语义随之统一：`lifecycleActionFor` 去掉 region 分叉（Global→delete），恢复分支不再限定 CN；`shouldReenableCN` 更名 `shouldReenable`。
  3. 联动删除孤儿实现：`lifecycleDelete` 枚举与 String 分支、`applyExhaustedPolicy`、`deleteAuth`、`peerAuthDir`、`hostAuthPersist`、`hostAuthPersistMigrate`、`hostAuthSaveJSON`（后三者在删号链移除后已无任何调用方）。
  4. **`min_routable_credits` 登记为插件配置项**（Integer，默认 400，显式 `0` 关闭）：此前只能被 `configure()` 解析、未进 `ConfigFields`，管理端看不到该键，用户无法在配置文件/管理界面修改。默认值本身不变。
  5. 文档口径同步：根 `README.md`、`workbuddy/README.md`、`README_CN.md`、`docs/architecture.md`、面板副标题不再出现「Global 删除」，并把红线描述改为「可在配置文件配置修改」。
  6. 新增守卫用例：`TestMinRoutableCredits_RegisteredAsConfigField`（配置项必须登记且类型/默认值口径一致）、`TestNoAutomaticAccountDeletion`（生产源码不得再出现自动删除通道）。两项均经变异反证确认可捕获回归。
- 涉及文件: `policy.go` `lifecycle.go` `authfile.go` `main.go` `lifecycle_test.go` `min_routable_credits_test.go` `panel.html` `README.md` `README_CN.md` `docs/architecture.md` `VERSION` `../../README.md`

## 0.17.1

### Fix - 安全缓冲额度红线默认值 20 → 400

- 变更要点:
  1. `min_routable_credits` 默认值由 20 提升到 400：剩余积分低于该值的账号视为残血，摘出路由池（调度初筛、请求内换号链、面板选中卡、会话粘性四类判据共用同一红线）。旧值 20 已低于单次推理实际消耗量级，一次长推理就能把刚过线的账号打到耗尽，等于红线没起作用。
  2. 面板不再自带一份硬编码阈值：低额判定、徽标文案、统计分段全部改为消费 `/accounts` 新增的 `min_routable_credits` 字段，避免前后端各存一份副本导致口径漂移。
  3. 阈值仍可通过配置 `min_routable_credits` 覆盖（显式 0 关闭低额保护），本次不写生产配置，走代码默认。
  4. 测试改用相对红线的 `lowCredits()` / `healthyCredits()` 构造账号数据，并新增默认值锚定与 399/400 分界用例，锁定「严格小于」的比较方向。
- 涉及文件: `policy.go` `panel.go` `panel.html` `min_routable_credits_test.go` `routing_exclusion_test.go` `scheduler_test.go` `VERSION` `main.go`

## 0.17.0

### Feat - 账号故障改为写盘禁用 + 每 10 分钟只探失败模型

- 变更要点:
  1. 失败双写：一次上游失败同时写内存阶梯冷却与盘上 `disabled: true`（宿主路由判据），冷却只负责写盘生效前的毫秒窗口与写盘失败时的兜底。
  2. 探活只回放失败的那一个模型，它探通才写回 `disabled: false`；没有记录到失败模型则跳过该账号，不退化为全量轮测。
  3. 探活周期固定 10 分钟（账号规模将到 200 个，60 秒扫一轮不可行）；单轮串行、上一轮未完成则本轮直接跳过。
  4. 删除冷却探活（`cooldown_probe*.go`）与 `failover_disable` 之外的第二条恢复通道。
  5. 写盘后轮询 `host.auth.list` 确认宿主内存已吸收新状态：写盘成功但宿主未吸收等于「写了就算禁了」，请求仍会打到已知坏号。
  6. token 刷新与保活路径原样带回 `disabled` 与本机制标记：宿主挑刷新候选不看 `Disabled`，插件若在回传里固定 `disabled:false`，禁用中的号会被一次后台刷新静默解封、完全绕开探活。
  7. 面板新增「失败禁用 · <模型>（10 分钟探活中）」段与筛选口径，与冷却倒计时分开显示，避免把冷却误读成到期自动恢复。

### Feat - 移除成长中心，只保留签到

- 变更要点:
  1. 下线成长中心全部玩法（每日签到、Buddy 旅行、成长任务接单领奖、断签补登卡、连登阶梯兑换、盲盒抽奖、Buddy 能量盲盒），面板卡片不再渲染「成长中心」按钮与结果摘要行。
  2. 删除实现与测试：`growth.go`、4 个 `growth_*_test.go`、`test/workbuddy/growth_endpoints_mirror_test.go`、`test/workbuddy/panel_growth_repro.mjs`、`scripts/probe_growth_endpoints.py`。
  3. 删除管理入口：`POST /plugins/<id>/growth` 路由、分派分支与写路径判定；删除配置项 `growth_auto`（旧配置里残留该键会被忽略）。
  4. 4 小时定时 tick 只做签到与 lifecycle：`runAutoCheckin` 的提前返回条件与取号条件不再包含 growth 分支。
  5. 新增 `TestGrowthRouteRemoved` 守卫：路由表或写路径判定里再次出现 `/growth` 即失败。
- 涉及文件: `failover_disable.go`（新增）`failover_disable_test.go`（新增）`accountFailover.go` `auth_identity_test.go` `checkin.go` `credits_handler.go` `failure_class.go` `lifecycle.go` `management.go` `management_test.go` `model_circuit.go` `model_circuit_test.go` `oauth.go` `panel.go` `panel.html` `stream.go` `usage_config.go` `main.go` `VERSION` `README.md` `README_CN.md`，删除 `growth*.go`（5 个）与 `cooldown_probe*.go`（3 个）

## 0.16.9

### Fix - 11128 模型级拦截并入账号×模型冷却，移除独立熔断

- 变更要点:
  1. 根因：`classifyUpstreamFailure(400, 11128)` 返回 `failureScopeNone`——11128 从未进入冷却体系。旧实现另建独立熔断状态机（跨 3 账号命中 → 打开 60 秒闸门），但该闸门只拒绝请求、**不改变路由**，宿主仍把请求派给已被拦截的账号×模型，且逐条在本地失败（生产实测 duration 55–160ms），形成「一整片账号全失败」的记录。
  2. 改造：11128 归入 `failureScopeAuthModel`，写入账号×模型冷却，由既有阶梯（60s×次数、上限 10 分钟）与冷却探活复用同一套恢复验证；`model_circuit.go` 由状态机降为记账薄（`noteModelBlockedHit` / `resetModelBlockedState`），独立熔断状态与 `model circuit open` 短路闸门全部删除。
  3. 探活覆盖模型维度：`cooldownProbeTargets` 同时挑账号级与账号×模型级冷却，同一账号多条记录按归一化键去重、只探最近到期那条；探活成功按候选来源精确清除对应维度（模型级成功不清账号级冷却）。
  4. 探活周期标记改用归一化键：生产日志证实同一账号以原始键与别名键成对存在时会被重复探测（间隔约 1 秒），修复后按 `normalizeFailoverKey` 统一标记。
  5. 探活调度参数：提前量 5s → 20s、粒度 5s → 1s。原组合下窗口宽度恰等于 tick 间隔，窗口内只落得进一个 tick，一旦被「上一轮未结束就跳过」吃掉，该冷却周期永不再被探测；现窗口内 20 个机会，并新增 `TestCooldownProbeIntervalFitsWindow` 防回退。

- 涉及文件: `failure_class.go` `model_circuit.go` `accountFailover.go` `cooldown_probe.go` `main.go` `stream.go` 及对应测试

## 0.16.7

### Fix - 正文已泄漏的断流改为 length 收尾（new-api 可恢复计费）

- 变更要点:
  1. 根因：0.16.6 只解决了「仅思考分片时换号」，但**正文已发出后断流**仍走 `streamEmitError` 发 `event: error`。宿主 `forwardResponsesStream` 对非 Codex 客户端只输出 `event: error`（`writeTerminalError`），而 new-api 的 `OaiResponsesStreamHandler` 只从 `response.completed / incomplete / done / failed / cancelled` 提取 usage；`event: error` 不在其列 → 走正文估算兜底，但正文为空时 `CompletionTokens=0` → 打出「上游没有返回计费信息，无法扣费」并 `$0`。
  2. 收尾策略改为合成终止分片：正文已泄漏且无法换号时，不再发 error，改为 emit 一个 `finish_reason=length` 的空 delta 分片并正常关流。宿主补 `[DONE]` 后，转译层 `incompleteByFinishReason` 把 `length` 映射为 `response.incomplete`（含 `incomplete_details.reason=max_output_tokens`），该事件属终态（`responsesSSETerminalEvent`）不会触发 502 兜底。
  3. 计费恢复链路：new-api 收到 `response.incomplete` 后从终态事件提 usage；若无 usage 则回退到 `response.output_text.delta` 累计正文估算（`relay_responses.go:146`），正文已泄漏场景可正常出 token。
  4. 语义边界：**只有正文已泄漏才合成 length**；零泄漏或仅思考分片仍走换号，换号失败仍透传 error（保持可观测性，不把真实失败伪装成成功截断）。
  5. 同步路径（`StreamID == ""`）不改：宿主 `rpcPluginAdapter.ExecuteStream` 恒填 `StreamID`（`rpc_client_stream.go:16`），该分支仅为防御性 fallback；其调用方在 `err == nil` 时把请求记为成功，若在此合成终止分片会让截断在 dashboard 上伪装成成功。
- 验证: 新增 `TestBuildStreamTerminalChunk`（校验 object/model/finish_reason=length/空 delta/不被判为内容泄漏）与 `TestBuildStreamTerminalChunkFraming`（SSE 前缀差异）；两次变异反证精确命中（`finish_reason` 改 `stop` → 1 例 FAIL；`delta` 改非空 → 1 例 FAIL）；cgo-shim build/vet/test 全绿。
- 已知代价: 客户端会看到「成功但内容被截断」的 incomplete 状态，而非显式错误；这是保留已生成内容的必然取舍，日志侧仍有 `publishUsage(failed=true)` 记录可追溯。
- 依据: 用户裁定「traework 式收尾作为正文已泄漏分支的补充」；宿主与 new-api 链路已逐行核验（`responsesSSETerminalEvent`、`buildResponsesCompletedEvent`、`relay_responses.go:91-153`）。
- 涉及文件: workbuddy/policy.go、workbuddy/stream.go、workbuddy/stream_read_error_failover_test.go、workbuddy/main.go、workbuddy/VERSION

## 0.16.6

### Fix - 思考阶段断流允许换号 + 断流不再误伤账号冷却

- 变更要点:
  1. 根因：0.16.5 引入的零泄漏守卫以 `emitted`（是否发出任意分片）判定，把「仅思考分片已下发、正文尚未开始」也视为已泄漏。生产会话 `5fa71566` 的 `qwen-3.8-flash` 请求（new-api ID `202610171844095432303748268d9d6vrvyri6H`）在 `reasoning_effort=max` 下思考 33.99s 后 `connection reset by peer`，正文未开始却因 `emitted=true` 拒绝换号，整条请求失败且 new-api 零计费。
  2. 细化泄漏语义：新增 `streamChunkHasContent` 判定分片是否承载正文/工具调用/refusal；异步与同步两条断流路径改以 `contentEmitted` 作为换号守卫。**仅思考分片允许换号重放，正文已发出仍一律不换号**（保持原有不变量）。
  3. 错误文本标记分级：正文已泄漏仍打 `after partial output`（抑制换号与信封状态码）；仅思考泄漏改打 `reasoning only, no content`，不再抑制 502 信封，宿主可据此跨 provider 轮转。
  4. 断流不再对账号记账：断流是上游网络/服务抖动，与账号凭据健康度无关。移除 `noteAccountFailure(curAuthID, 0, ...)`，避免健康账号被阶梯冷却后无法承载流量（48h 内 2 次断流均来自同一上游 IP `47.86.185.172`，账号本身全程正常）。
- 验证: `TestShouldRotateOnStreamReadError` 扩至 10 例（新增「仅思考分片仍可换号」「正文已泄漏不换号」）；新增 `TestStreamChunkHasContent`（11 例）；两次变异反证精确命中预期用例（守卫退回 `emitted` → 1 例 FAIL；正文判定漏掉 tool_calls/refusal → 2 例 FAIL）；cgo-shim build/vet/test 全绿。
- 已知代价: 思考阶段换号会让客户端看到两段思考摘要（宿主 ABI 无清空已发内容通道）。

## 0.16.5

### Fix - 流式中途断流时零泄漏换号重试 + 断流信封补状态码

- 变更要点:
  1. 根因：`pumpUpstreamStream` 与 `collectUpstreamStream` 的 `scanner.Err()` 分支此前只记录失败并透传错误，**没有任何换号路径**。上游中途断流后，即便池中还有健康账号也不会续试，客户端直接收到截断流。与 qoderwork / qoder-ai 同款缺陷，本轮同步修复。
  2. 零泄漏换号：新增纯决策函数 `isStreamReadError`（识别 `stream read error` / `connection reset by peer` / `INTERNAL_ERROR`）与 `shouldRotateOnStreamReadError`（`emitted` 守卫 + 预算 + 可重建请求体 + 存在候选四条件）。异步路径以 `emitted` 判定是否已向客户端发出分片，并用 `curReq.GetBody != nil` 运行时判定请求体可重建性；同步路径以 `len(chunks) > 0` 反推。**已泄漏分片时一律不换号**，避免客户端收到双份输出。
  3. 断流信封补 `http_status=502`：该插件此前完全没有 `envelopeHTTPStatusForError`，本轮新增并接入 `marshalStreamErrorEnvelope`；已泄漏时在错误文本中打 `after partial output` 标记抑制该状态码，防止宿主据此重试造成重复输出。
  4. 同步路径的断流分支插在 `shouldRotateOnUpstreamErr` 判定之前，避免断流错误被既有 4xx/5xx 分类吞掉。
- 验证: 新增 `TestIsStreamReadError`（8 例）、`TestShouldRotateOnStreamReadError`（8 例）、`TestMarshalStreamErrorEnvelopeCarriesResetStatus`（502 / 已泄漏无状态码 / 普通错误无状态码）；哨兵反证确认测试真实进编译；`cgo-shim-build.py workbuddy` build/vet/test 全绿。
- 边界说明: `pickNextAuth` 实际选号依赖 host RPC，shim 环境不可注入，未做单测；端到端「断流 → 换号 → 第二次请求成功」未在真实上游复现。
- 依据: 用户裁定「同轮修 workbuddy / qoder-ai 的同构缺陷」，零泄漏断流策略选「换号重试」。
- 涉及文件: workbuddy/policy.go、workbuddy/stream.go、workbuddy/stream_error_envelope_test.go、workbuddy/stream_read_error_failover_test.go、workbuddy/main.go、workbuddy/VERSION

## 0.16.4

### Fix - 账号故障冷却改为 30s 递增阶梯、上限 10 分钟

- 变更要点:
  1. 根因：`failoverCooldownFor` 此前对所有失败一律返回固定 15 秒，无法区分「偶发单次抖动」与「账号持续不可用」。连续失败时账号每 15 秒就被重新拉回路由、再次失败，形成「快速轮转但始终打不通」的抖动，既浪费配额也放大上游压力。
  2. 冷却窗口改为随连续失败次数线性递增：`30s × 连续失败次数`，在 10 分钟封顶（`failoverCooldownLadderCap = 10min / 30s = 20` 档）。偶发单次失败只冷 30 秒，持续失败的账号逐步退到 10 分钟，一次成功即清零回落。
  3. 软失败与硬失败共用同一计数阶梯：429 无额度标记、软限流文案、零字节断流（上游在首个 payload 前关闭流）三类瞬时限流形态，此前只做固定冷却、不推进连续失败计数；现统一走 `noteAccountFailure` 计入阶梯，与硬失败口径一致。
  4. 阶梯时长按「先比较后相乘」计算，避免计数极大时整数溢出。
  5. 回归用例补强：`TestRecordAccountFailure_LadderCapsAtMax` 覆盖封顶档位；`TestTransientThrottle_Soft429LadderCooldown` 与 `TestTransientThrottle_ZeroByteStreamCountsOnLadder` 改为断言计数推进与阶梯时长。
- 边界说明: 业务类 4xx（400 等）仍不计入阶梯；Qoder 系排队帧红线不在本插件范围内。
- 涉及文件: workbuddy/accountFailover.go、workbuddy/accountFailover_test.go、workbuddy/accountFailover_softfail_test.go、workbuddy/stream.go、workbuddy/anomaly_purge.go、workbuddy/keepalive.go、workbuddy/retry_config.go、workbuddy/main.go、workbuddy/VERSION

## 0.16.3

### Fix - 修正成长中心接单失败被虚报为成功 + 错误原因可见化

- 变更要点:
  1. 修正计数失真缺陷：`acceptGrowthTasks` 此前只校验 HTTP 状态码与 envelope `code`，**不读上游 `data.results` 逐条 `status`**，把「发出的任务码数量」当成「接单成功数」上报。上游对前置未满足的任务返回 HTTP 200 + code=0，把单条失败写在 `data.results[i].status=error`（典型 `prerequisite not met: first_buddy (no buddy instance found)`）。生产实证：账号 `700fd592` 连续 6 轮（10-16 04:00 → 10-17 00:00）恒报 `14 accepted, 0 claimed`，数值完全不变——接单从未真正成功却被每轮记为 14 项成功。
  2. 返回值改为结构化汇总 `growthAcceptOutcome{Accepted, Errors}`：逐条判定 `status`，失败原因**按 message 聚合**（附条数）后再上浮，避免 14 条逐项铺开撑爆面板 toast 与日志；原因文本统一经 `truncateRedacted` 脱敏截断。`results` 缺失或为空时回退整批成功，不把契约省略当成失败。
  3. 调用方 `growthRunTasks` 改用真实成功数记账（`out.Accepted`），逐条失败原因一并计入本段 `Errors`。
  4. 错误原因可见化：定时 tick 在既有汇总行后逐条打印 `[workbuddy] growth error for <uid>: <原因>`，使「任务未完成」可自查；面板摘要行在有失败原因时显示「N 项失败」而非「今日已领完」，不再把失败掩盖成「无事可做」。
  5. 回归用例补强：新增 `TestAcceptGrowthTasks_ReportsPerItemFailures`（逐条失败只计成功项且原因上浮）、`TestAcceptGrowthTasks_EmptyResultsFallsBackToBatch`（results 缺失回退整批）、镜像 `TestGrowthMirror_AcceptAggregatesFailures`（同因合并带条数、异因各自成行）。
- 验证: `cgo-shim-build.py workbuddy` build/vet/test 全绿；变异自测（临时把 `results` 判定退回整批计成功）确认两条新断言均 FAIL（`Accepted = 2, want 1` 与 `Accepted = 4, want 1`），回滚后复验全绿；面板内联 JS 经 `node` 语法校验通过。
- 边界说明: 任务「未完成」本身含上游业务前置——EXT-1 与插件均只有 `/tasks`、`/tasks/accept`、`/tasks/{code}/claim` 三个端点，**不存在「完成任务」端点**，任务 `completed` 依赖用户在客户端真实操作；本修复只修正插件对自身动作结果的陈述真实性，不改变上游任务状态机。
- 涉及文件: workbuddy/growth.go、workbuddy/checkin.go、workbuddy/panel.html、workbuddy/growth_test.go、test/workbuddy/growth_endpoints_mirror_test.go、workbuddy/main.go、workbuddy/VERSION

## 0.16.2

### Fix - 修正能量余额被误当收益显示 + 成长中心默认自动开启

- 变更要点:
  1. 修正记账语义缺陷：`runGrowthForAccount` 汇总段此前把 `/energy` 的 `balance`（账号能量**余额**快照）累加进 `EnergyGained`（**本轮收益**），导致零领取轮次也显示「+N 能量」误导用户。生产实测对同一账号连跑两次：第二次零领取动作（`segments: ["streak=0"]`）仍报 `+3 能量`，即为余额污染证据。现余额改记独立字段 `energy_balance`，`energy_gained` 只统计各段实发值（任务/兑换/抽奖/盲盒返回值）。
  2. 面板摘要行同步：能量收益与余额分开展示（`+N 积分 / +M 能量 / K 任务（能量余额 B）`），无收益时仍显示「今日已领完」。
  3. `growth_auto` 默认值由 `false` 改为 `true`（0.16.2 起自动开启）：成长中心面向无人值守场景，随每 4 小时 tick 与签到同槽执行；用户可用 `growth_auto: false` 显式关闭。Global 账号无成长中心能力，分支提前返回、不发任何上游请求。
  4. 修复带引号键静默失效缺陷：宿主持久化会保留 YAML 键的引号样式（生产 spool 中现存 `"lifecycle_auto": false` 形态），下发插件的 `config_yaml` 原样带引号，而解析器用裸前缀匹配会整行忽略——用户无法关闭开关。新增 `normalizeConfigKeyLine` 在解析前剥离键名两端引号，`usage_config.go` 全部开关与 `usage_feed.go` 的 feed 配置一并覆盖。
  5. 回归用例补强：全绿路径断言能量收益只含各段实发值（6）且余额落 `EnergyBalance`（42）；二次执行（零领取）断言能量收益为 0——变异自测确认该断言能捕获余额污染回退；新增引号键用例覆盖 `"growth_auto": false/true`、`"checkin_auto"`、`"lifecycle_auto"` 三种形态（先红后绿）。
- 验证: `cgo-shim-build.py workbuddy` build/vet/test 全绿；变异自测（临时把余额改回累加进收益）确认两条新断言均 FAIL、回滚后复验全绿；引号键用例先红（`quoted growth_auto: false must disable growth`）后绿；面板内联 JS 经 `node --check` 语法通过。
- 涉及文件: workbuddy/growth.go、workbuddy/credits_handler.go、workbuddy/usage_config.go、workbuddy/usage_feed.go、workbuddy/panel.html、workbuddy/growth_orchestration_test.go、workbuddy/growth_config_test.go、workbuddy/README.md、workbuddy/README_CN.md、workbuddy/main.go、workbuddy/VERSION

## 0.16.1

### Fix - 修复旅行域 record_id 类型不匹配致整段解析失败

- 变更要点:
  1. 生产行为验收（0.16.0 上线后对生产真实入口执行 `POST /growth`）暴露真实缺陷：上游 `/buddy/travel/status` 的 `record_id` 返回 **JSON number**，而 `growthTravelStatus.RecordID` 声明为 `string`，`json.Unmarshal` 报 `cannot unmarshal number into Go struct field ... of type string`，导致 **10/10 CN 账号旅行段整段失败**（收礼与派出均未执行）。
  2. 修复方式：`RecordID` 与 `growthTravelLocation.ID` 改用 `json.RawMessage` 原样保留上游原始 JSON，写端点（`/buddy/travel/claim`、`/buddy/travel/depart`）回传时不做任何类型转换——数字形态保持数字、字符串形态保持字符串，同时避免大整数经 `float64` 中转丢精度。
  3. 新增 `growthIDEmpty` 判空辅助：字段缺失 / `null` / 空串 / 纯空白串一律在发请求前拦截，杜绝用无效 ID 打写端点。
  4. 删除两个从未被读取的字段 `arrive_at` / `server_now`（同样为数值时间戳形态，属同类定时炸弹）；`arrive_at` 仅为外部项目的展示用途，插件侧无消费方。
  5. 回归用例改为按上游真实形态断言：`record_id` 同时覆盖 number 与 string 两种形态；写端点断言 body 内 `record_id` 仍为数字（`float64(9001)`）而非被强转成字符串。
- 验证: `cgo-shim-build.py workbuddy` build/vet/test 全绿；修复后对生产真实入口再次执行 `POST /growth`，旅行段错误归零（见发布后生产再验收）。
- 涉及文件: workbuddy/growth.go、workbuddy/growth_test.go、workbuddy/growth_orchestration_test.go、workbuddy/growth_handler_test.go、workbuddy/main.go、workbuddy/VERSION

## 0.16.0

### Feat - 接入国内版成长中心全自动领奖（7 类玩法）

- 变更要点:
  1. 新增 `growth.go`：成长中心客户端（`{billingBase}/v2/activity/growth` 前缀）与编排函数 `runGrowthForAccount`，覆盖每日签到、Buddy 旅行（收礼 + 派出）、成长任务（接单 + 领奖）、断签补登卡、连登阶梯兑换、盲盒抽奖、Buddy 能量盲盒 7 类玩法；每段独立执行，单段失败只记入 `Errors`，不影响其余段。
  2. 写语义按外部项目对齐：GET 遇 5xx 走既有重试；**写操作一律不重试**（幂等性未经证实，避免重复扣减）；补登卡每轮最多 1 张、抽奖每轮最多 1 次；账号间 1~3s 随机延迟；单账号总时长预算 180s；账号级互斥锁 `growthLocks` 与签到锁分离。
  3. 新增配置项 `growth_auto`（默认 `false`，需用户显式开启，支持 `true/1/yes/on`）：开启后并入既有每 4 小时 tick，与签到共用调度槽；Global 账号无成长中心能力，分支提前返回、不发任何上游请求。
  4. 新增管理路由 `POST /v0/management/plugins/workbuddy-provider/growth`：单账号（`auth_index`）或全量 CN 扇出（sem=4），返回 `{results, summary}`，summary 含 `total/success/fail/skipped_global/credits_gained/energy_gained`。
  5. 面板 CN 卡片新增「成长中心」按钮与结果摘要行（`+N 积分 / +M 能量 / K 任务`，无收益显示「今日已领完」）；Global 卡片不渲染该按钮。
  6. 新增只读探针 `scripts/probe_growth_endpoints.py`：逐个端点打印 HTTP 状态与响应顶层字段名，**不回显任何 token / UID / 凭据原值**。
- 验证: `cgo-shim-build.py workbuddy` build/vet/test 全绿；面板两段内联脚本经 `node --check` 语法通过；成长中心端点契约取自外部项目 EXT-1 并用 httptest 桩逐端点断言（本机无 CN 账号凭据，真实账号只读探针记为环境阻断，未以 test/prod 凭据替代）。
- 涉及文件: workbuddy/growth.go、workbuddy/growth_test.go、workbuddy/growth_orchestration_test.go、workbuddy/growth_config_test.go、workbuddy/growth_handler_test.go、workbuddy/checkin.go、workbuddy/credits_handler.go、workbuddy/management.go、workbuddy/usage_config.go、workbuddy/panel.html、workbuddy/main.go、workbuddy/VERSION、scripts/probe_growth_endpoints.py、test/workbuddy/growth_endpoints_mirror_test.go

## 0.15.10

### Chore - 修正面板签到时刻文案漂移（后端调度本为每 4 小时）

- 变更要点:
  1. `panel.html` 副标题与自动签到开关提示由 `09:00/21:00` 修正为 `00/04/08/12/16/20`：后端 `checkinHours` 一直是每 4 小时六槽，面板文案自早期版本起即未同步，属纯文案漂移修正，调度行为无任何变化。
  2. README_CN / README / docs/architecture.md 同步修正同一处时刻描述。
- 验证: 面板内联 JS 经 vm + DOM 桩真实执行无 ReferenceError；`cgo-shim-build.py workbuddy` build/vet/test 全绿（文案改动经 `go:embed` 进二进制，无 Go 逻辑变更）。
- 涉及文件: workbuddy/panel.html、workbuddy/README.md、workbuddy/README_CN.md、workbuddy/docs/architecture.md、workbuddy/VERSION

## 0.15.9

### Chore - 定时探活降频至 4 小时并修正失败账号节流缺陷

- 变更要点:
  1. `defaultActivePingInterval` 由 30 分钟放宽至 4 小时：真实推理与探活共享账号调用配额，探活只服务 `test_failed` 标签的健康判定，30 分钟一轮过于频繁。
  2. 修正失败账号节流缺陷：`recordActivePing` 由「仅成功时刷新」改为「无论成败都刷新」。此前失败账号不计时，会在每个 watchdog tick（10 分钟）被反复全量重测，反而比健康账号更频繁地消耗账号配额。
  3. 新增 `TestDoActivePingFailureStillThrottles` 回归用例：断言失败后立即再次调用被节流拦截、不再发起模型请求。
- 涉及文件: workbuddy/active_ping.go、workbuddy/active_ping_test.go

## 0.15.8

### Feat - max_tokens 统一 32768 最低输出底线 + 定时探活改全量模型按序测试

- 变更要点:
  1. 设立 `minMaxTokensFloor=32768` 统一最低输出底线：规格表兜底 `ReasoningMax` 由 8192 对齐至 32768；`computeAdaptiveMaxTokens` 四个出口（未传补足 / 保守放宽 / 超限 clamp / 区间保留）全部经 `applyMaxTokensFloor` 收敛，杜绝任何路径回落到 32768 以下的过小输出上限。
  2. 广播层同步：`models.go` 的静态模型列表与 `maxOutputTokens()` 输出的 `MaxCompletionTokens` 一并保底，保证宿主面板看到的输出上限不低于 32768。
  3. 定时探活改为全量模型按序测试：废除「随机取 ≤5 个」与 30s 整轮预算熔断，`doActivePing` 取该账号全部候选模型依次测试；任一模型成功即判定健康并立即终止本轮（清 `test_failed`），仅当全部模型均失败才打 `test_failed` 标签。
  4. 探活负载 `max_tokens` 经 `applyMaxTokensFloor` 抬升，避免过小上限被上游业务拒绝。
  5. 新增 `TestDoActivePingAllModelsBeyondLegacyCap` 回归用例（7 模型仅第 7 个成功，断言全部 7 个按序尝试）。
- 涉及文件: workbuddy/model_specs.go、workbuddy/models.go、workbuddy/active_ping.go、workbuddy/*_test.go

## 0.15.7

### Fix - 修复官方规格自适应 max_tokens 未随 0.15.6 二进制发布（内嵌 vcs.revision 取证）

- 变更要点:
  1. 根因：0.15.6 发布 tag (`workbuddy-provider-v0.15.6`) 指向 commit `5f12b41`，早于自适应引擎提交 `2206b9f` 9 分钟；CI 打包的 `.so` 内嵌 `vcs.revision=5f12b41`，二进制符号探针中 `computeAdaptiveMaxTokens` / `model_specs.go` 全部 MISS——线上实际运行的是旧的「一刀切 128k」`relaxMaxTokensInPlace` 实现，官方规格自适应从未真正生效。
  2. 本版重新打包发布，使 `model_specs.go` 官方规格矩阵与 `computeAdaptiveMaxTokens` 真正进入线上二进制：未传时补齐官方最大值，推理模型且客户端传 <= 8192 时放宽至官方 ReasoningMax（DeepSeek 64k / GLM 128k / Claude 64k），超出官方上限安全 clamp。
  3. 验证方式：构建产物内嵌 `vcs.revision` 必须指向本版提交，且二进制符号探针须命中 `computeAdaptiveMaxTokens`。

## 0.15.6

### Feat & Fix - 设立安全缓冲额度红线 (minRoutableCredits=20)、健康平摊轮询与官方规格自适应 max_tokens

- 变更要点:
  1. 设立安全缓冲额度红线 (`min_routable_credits`，默认 20，可配置)：剩余额度 `< 20` 的账号视为低额保护态，不再分配新推理流量，防止推理中途因额度耗尽断开。
  2. 调度策略逆转：废除残血优先（Low-Credit-First）升序排序，在 `scheduler.pick` 初筛中硬排除低额与耗尽账号，存活健康候选按充裕优先并结合平摊轮询（Round-Robin）均衡负载。
  3. 请求内换号链过滤：`pickNextAuth` 跳过 `remain < min_routable_credits` 账号；`hardCreditMarkers` 补齐 `exceeded the quota` 与 `14018` 触发换号重试。
  4. 按模型官方规格自适应计算 `max_tokens`：引入 `model_specs.go` 维护各大主流模型官方规格矩阵，未传时补齐官方最大值，推理模型且客户端传 <= 8192 时自适应放宽至官方 ReasoningMax（如 DeepSeek 64k / GLM 128k / Claude 64k），超出官方上限安全 clamp，避免思维链思考耗尽 token 截断。
  5. 面板状态与视觉对齐：新增 `low_credits` 字段与「低额保护」黄色徽标展示，与调度口径完全一致。

## 0.15.5

### Feat - 自动探活支持随机 5 模型轮测与 20s 超时

- 变更要点:
  1. 定时活跃探活改为随机挑选最多 5 个模型依次测试，单次请求超时从 10s 放宽至 20s，叠加 30s 整轮预算熔断。
  2. 探活成功判定改为 any-success：任意一个模型成功即判定账号健康并立即终止后续测试，只有全部候选模型均失败才判定为探活失败。
  3. 大幅降低因单模型瞬时故障或下线导致的正常账号被误打「测试」标签并被调度硬排除的误杀率。
  4. 面板手动「测试」按钮保持指定模型或随机兜底行为不变。
- 涉及文件: workbuddy/active_ping.go、workbuddy/active_ping_test.go、workbuddy/main.go、workbuddy/VERSION、workbuddy/CHANGELOG.md

### Feat - 推理请求补齐使用端标识头

- 变更要点:
  1. 聊天补全请求新增 `X-IDE-Type`、`X-IDE-Name`（值 `WorkBuddy`）与 `X-Agent-Purpose`（值 `conversation`），与官方客户端请求头契约一致。
  2. 上游用量记录的 `client`（使用端）字段由空值变为 `WorkBuddy`，请求可被上游正确归属。
  3. 单变量对照证实 `client` 由 `X-IDE-Name` 决定、`agentPurpose` 由 `X-Agent-Purpose` 决定，两字段相互独立。
- 涉及文件: workbuddy/main.go、workbuddy/VERSION、workbuddy/CHANGELOG.md、test/workbuddy/backend_headers_test.go

## 0.15.4

### Feat - 「测试」按钮支持选择指定模型

- 变更要点:
  1. 面板卡片「测试」按钮改为弹出模型小窗口：点击后按账号拉取可用模型列表，点选指定模型即按该模型发起一次活跃测试。
  2. 新增只读路由 GET /models?auth_index=：优先读动态模型缓存，缺失时回退实时拉取，末尾兜底追加随机模型，去空去重后返回 {"models":[...]}。
  3. POST /test-active 新增可选 model 字段：非空用指定模型，为空保持随机模型（兼容旧面板与定时 watchdog）。
  4. 新增面板回归脚本 test/workbuddy/panel_test_model_repro.mjs（Node vm + DOM 桩，4 场景）。
- 涉及文件: workbuddy/panel.html、workbuddy/models.go、workbuddy/active_ping.go、workbuddy/management.go、workbuddy/active_ping_test.go、workbuddy/management_test.go、workbuddy/main.go、workbuddy/VERSION、workbuddy/CHANGELOG.md、test/workbuddy/panel_test_model_repro.mjs

## 0.15.3

### Feat - 生命周期自动停用默认关闭

- 变更要点:
  1. lifecycle_auto 默认值由 true 改为 false：新装 / 未显式配置的部署不再自动停用积分耗尽的 CN 账号、不再自动删除耗尽的 Global 账号、也不再自动重新启用回血账号；账号停用与恢复改由面板手动操作。
  2. 三处默认值同步：包级 lifecycleAuto 初值、configure() 的 nextLifecycleAuto 每次重配置默认值、ConfigField 描述文案（「默认开启」→「默认关闭」）。
  3. 显式 lifecycle_auto: true 行为不变，仍可开启自动停用 / 删除 / 恢复。
  4. 无配置项新增，配置键与解析逻辑不变，仅默认值变更。
- 涉及文件: workbuddy/policy.go、workbuddy/usage_config.go、workbuddy/main.go、workbuddy/VERSION、workbuddy/README.md、workbuddy/README_CN.md

## 0.15.1

### Fix - 面板筛选标签计数随积分回填重算

- 根因：`updateFilterCounts()` 只在 `load()` 里调用一次，后台刷新把 `/credits` 回填进账号对象后只经由 `renderSummary()` 重画汇总卡，标签计数不再重算；冷启动缓存为空时所有账号积分未知，首屏把所有账号判为「可用」，标签长期停在 `可用=全部 / 耗尽=0`。
- 修复：标签计数挂到统一渲染入口 `renderSummary()`（`filterRegion` / `renderGrid` / `updateOneCard` 的重绘都经过它），`load()` 去掉重复调用。
- 修复：新增 `isAccountExhausted()`，把标签计数、`accountsForFilter`、卡片徽标、汇总卡四处各自展开的「耗尽」判定收敛为单一函数，与后端 `isCreditsExhausted` 同口径。
- 验证：新增 `test/workbuddy/panel_filter_counts_repro.mjs`（Node vm + DOM 桩，支持 workbuddy / traework / qoderwork 三插件），修复前 FAIL 3 项、修复后 PASS；`cgo-shim-build.py` build/vet/test 全绿。
- 涉及文件: workbuddy/panel.html、test/workbuddy/panel_filter_counts_repro.mjs

## 0.15.0

### Breaking Change - 移除保号池（preserve），路由健康闸门改由「测试」标签承担

- 变更要点:
  1. 删除保号池机制: `preserve.go` 整文件删除；`watchdog` 不再按 `preserve_threshold` 翻转账号状态，只保留「刷新积分 + 定时活跃测试」两项职责。
  2. 配置项移除: `preserve_threshold` / `preserve_watchdog_interval` / `preserve_watchdog_enabled` 不再解析，`panel` 也不再输出 `preserve_*` 字段。
  3. 路由硬排除收敛为两类: `scheduler.pick` 只排除 `test_failed`（「测试」标签）与 failover cooldown；`accountRoutable`、`pickNextAuth`、`pickActiveAuth`、`ensureDefaultActiveAuth`、会话选号同步收敛。
  4. 面板移除保号 UI: 删除保号徽标、保号筛选按钮、`data-preserve` 属性与 `保号 N` 计数；「测试」标签与筛选保持既有行为。
  5. 保留定时活跃测试: 定时探测失败且 `TotalRemain > 0` 时仍写 `test_failed: true`，成功时清除；手动「测试」按钮与 `token_keepalive` 不变。
- 涉及文件: workbuddy/preserve.go（删除）、workbuddy/watchdog.go、workbuddy/scheduler.go、workbuddy/active_auth.go、workbuddy/failover_retry.go、workbuddy/session_auth.go、workbuddy/usage_config.go、workbuddy/panel.go、workbuddy/panel.html、workbuddy/credits_handler.go、workbuddy/anomaly_purge.go、workbuddy/lifecycle.go、workbuddy/main.go、workbuddy/watchdog_test.go、workbuddy/routing_exclusion_test.go、workbuddy/auth_delete_test.go、workbuddy/README.md、workbuddy/README_CN.md

## 0.14.43

### Feat - 路由「硬排除三类标签 + 低积分优先」，可用账号优先承载流量

- 变更要点:
  1. 硬排除：`test_failed`（测试）/ 保号（preserve）/ 冷却（failover cooldown）三类账号不再参与任何路由，全部候选被排除时直接 `Handled:false` 交还宿主机做跨 provider 失败切换；移除旧版「全部保号时回退全量列表」的兜底（该兜底会让已声明不可用的账号重新承载流量）。
  2. 低积分优先：存活候选按缓存剩余积分升序排序（未测积分排最后），先把临近耗尽的账号用完，再交由保号 watchdog 归池，取代 0.14.40 的「高积分优先」。
  3. 统一判定：新增 `accountRoutable` / `accountLowerCredits`，`pickActiveAuth`、`ensureDefaultActiveAuth`、`pickSessionAuth` 与 `scheduler.pick` 共用同一「可用」口径；请求内换号 `pickNextAuth` 同样跳过测试/保号账号，但保持宿主顺序不排序以保证重试链可预测。
  4. 面板选中项改为「可用账号中积分最低者」，与调度口径一致。
  5. 内存镜像：新增 `testFailedSet` 镜像与 `refreshTestFailedSetFromDisk`，在面板构建、保号 watchdog tick、标签直写三处同步，重启后仍能正确排除。
- 涉及文件: workbuddy/scheduler.go、workbuddy/active_auth.go、workbuddy/session_auth.go、workbuddy/failover_retry.go、workbuddy/panel.go、workbuddy/watchdog.go、workbuddy/active_ping.go、workbuddy/test_failed_tag.go

## 0.14.42

### Fix - 面板创建时间改为账号真实创建时间（JWT auth_time）

- 根因：面板「创建」时间此前取宿主 HostAuthFileEntry.CreatedAt，该字段由宿主文件 watcher 每次扫描时用 time.Now() 重新赋值，因此会随积分刷新 / 保号 keepalive / 活跃测试写入漂移到「最近写入时刻」，并非账号创建时间。
- 修复：新增 created_at.go 解析 accessToken JWT payload 的 auth_time（账号真实授权时间，登录时写定、token 刷新不变），面板优先采用；仅当 token 缺 auth_time 时回退宿主值。
- 涉及文件：workbuddy/created_at.go、workbuddy/created_at_test.go、workbuddy/panel.go

## 0.14.41

### Fix - 面板创建时间独立成行显示北京时间 + 测试标签账号排除出可用过滤

- 面板卡片创建时间从 uid 行拆出独立成行（此前被 nowrap+ellipsis 截断不可见）
- 新增 fmtCST()：创建时间与积分快照时间统一转北京时间（Asia/Shanghai）展示
- 「可用」过滤、计数、汇总全部排除 test_failed 账号（测试失败账号不再算可用）
- 涉及文件：workbuddy/panel.html

## 0.14.40

### Feat - 路由优先使用「可用」账号 + 保号阈值降至 10

- 变更要点:
  1. scheduler.pick 新增健康层筛选：优先从缓存积分高于保号阈值的「可用」账号中选号，与面板「可用」过滤口径对齐。
  2. 低积分/耗尽/无缓存账号降级为兜底层，仅当所有可用账号不可路由时才会被使用（避免好号被坏号占流量）。
  3. 保号阈值默认值从 50 降为 10：低于 10 积分自动进入保号池。
  4. 面板选中账号若低于阈值，同样会被降级切换到健康账号。
- 涉及文件: workbuddy/scheduler.go、workbuddy/scheduler_test.go、workbuddy/watchdog.go、workbuddy/watchdog_test.go。

## 0.14.39

### Feat - 面板展示账号创建时间 + 默认按创建时间倒序

- 变更要点:
  1. `wbAccount` 新增 `created_at` 字段（host 凭据创建时间，RFC3339），卡片 UID 行尾追加「创建 <时间>」展示。
  2. 面板排序默认改为「创建时间倒序」（新账号在前）；点击排序按钮依次切换：创建倒序 → 积分升序 → 积分降序 → 创建倒序。
  3. 无创建时间的账号排在最后。
- 涉及文件: workbuddy/panel.go、workbuddy/panel.html。

## 0.14.38

### Fix - 移除管理层令牌桶限流 + 刷新改并发 10

- 变更要点:
  1. 彻底移除管理层 per-IP 令牌桶限流（v0.6.31 引入），面板并发刷新/签到/测试不会再被限流误杀。
  2. 账号刷新队列从串行（1 账号/秒）改为并发 10（`refreshConcurrency = 10`），大幅缩短全量刷新耗时。
  3. 通过 `inFlight` 标志保留幂等性：已有刷新轮在跑时，新的 EnqueueAll / EnqueueOne 调用被忽略。
- 涉及文件: workbuddy/management.go、workbuddy/refresh_runner.go、workbuddy/refresh_runner_test.go。

## 0.14.37

### Fix - 面板并发操作触发管理层限流

- 变更要点:
  1. 将管理层令牌桶限流从「所有 POST 均消耗 token」修正为「仅鉴权失败时消耗 token」，与 traework / qoderwork 行为对齐。
  2. 修复面板加载时并发刷新、签到、测试等操作在容量 5 / 6 秒回填 1 的限流下被误杀（rate limit exceeded）的问题。
- 涉及文件: workbuddy/management.go。

## 0.14.36

### Feat - 定时活跃测试失败自动标记「测试」标签 + 面板支持按测试标签过滤

- 变更要点:
  1. 定时活跃测试失败且账号仍有积分时，自动向物理 auth JSON 直写顶层 `test_failed: true` 标签，便于人工识别和清理后续无法使用的账号；积分未知或已耗尽的账号不打标签。
  2. 定时活跃测试成功后自动清除既有 `test_failed` 标签；字段不存在时不产生额外写盘。
  3. 面板手动「测试」按钮失败不会打标签，保持手动测试与定时自动标记职责分离。
  4. 账号列表新增 `test_failed` 字段，面板过滤条新增「测试」标签按钮、计数、卡片 badge、显隐过滤与用量汇总标题联动。
- 涉及文件: workbuddy/test_failed_tag.go、workbuddy/test_failed_tag_test.go、workbuddy/active_ping.go、workbuddy/panel.go、workbuddy/panel.html。

## 0.14.35

### Feat - 账号刷新自动发起轻量活跃探测(hi) + 面板新增手动测试按钮

- 变更要点:
  1. 刷新自动活跃探测: 在账号积分刷新(Watchdog 周期巡检、单卡刷新按钮、面板全量刷新)后，若该账号距上次活跃超过 30 分钟，自动挑选该账号可用的动态模型随机发起一次轻量推理探测(user: "hi", max_tokens: 5)，保持账号活跃度。
  2. 故障与生命周期隔离: 自动活跃探测采用异步安全模式，失败仅记录 warning 日志，绝不阻断正常刷新链路，亦不污染账号的连续失败计数与故障降级状态。
  3. 面板新增手动「测试」按钮: 在面板每张卡片底部的操作栏(刷新与签到按钮右侧)新增「测试」按钮，点击通过 POST /test-active 立即发起一次真实推理探测(绕过 30 分钟防抖限制)，成功后即时展示探测模型与响应耗时并更新最后活跃时间，失败友好反馈错误原因。
- 涉及文件: workbuddy/active_ping.go、workbuddy/active_ping_test.go、workbuddy/refresh_runner.go、workbuddy/management.go、workbuddy/panel.html。

## 0.14.34

### Fix — 去除写死模型列表完全依靠自动拉取 + 兼容上游 contextWindow 对象结构根治动态拉取失败

- **根因**：
  1. 上游 `/console/enterprises/personal/models` 近期将 `contextWindow` 字段变更为对象形态 `{"defaultLength": 300000, "supportedLengths": [300000, 1000000]}`，而插件的 `upstreamModelEntry` 历史将其声明为 `ContextWindow *int64`，导致 Go 的 JSON 反序列化报 `json: cannot unmarshal object into Go struct field upstreamModelEntry.data.models.contextWindow of type int64`，动态发现调用全线报错失败。
  2. 动态拉取失败后系统回退到 `wbModels()`，展示出写死的 10 个老模型列表（包含已下线的幽灵模型，缺少 `deepseek-v4.1-flash`、`kimi-k2.8-preview` 等全部新模型）。
- **修复**：
  - **兼容上游 `contextWindow` 双形态**：`ContextWindow` 字段类型调整为 `json.RawMessage`，新增 `contextWindowVal()` 辅助解析，既兼容对象形态（优先取 `supportedLengths` 最大值或 `defaultLength`）又兼容传统数值形态，彻底杜绝类型不匹配导致的 unmarshal 崩溃。
  - **去除硬编码写死模型**：清空 `wbModels()` 硬编码模型列表，函数返回 `nil`，模型完全依靠自动获取；无配置且动态不可用时返回空列表。
  - **静态路径主动探测补位**：`handleModelStatic` 接入 `dynamicModelsFromCacheOrAuth()`，当全局动态缓存未命中时，主动读取宿主已有有效凭据向外部拉取一次并填补缓存，保证 `model.static` 与 `model.for_auth` 均可完整呈现上游实时全量模型。
- **测试**：更新 `upstreamModelsFixture` 并新增 `TestParseModelsAPIResponse_ContextWindowObject`、`TestParseModelsAPIResponse_ContextWindowInt`，修改静态兜底断言用例。`python scripts/cgo-shim-build.py workbuddy` 全部通过。

## 0.14.33

### Fix — 执行器前置冷却拦截 + 多形态账号别名规范化匹配，彻底终结冷却中账号被反复打上游报错

- **根因**：
  1. 宿主（CLIProxyAPI）具备 LCP 会话亲和缓存，当会话此前命中某账号时，宿主将请求持续指定给该账号。
  2. 插件的执行器（`pumpUpstreamStream` / `collectUpstreamStream` / `handleExecExecute`）收到宿主指定账号时，**从未在发起上游网络请求前检查 `isAccountCoolingDown`**——即使该账号已在 15s 冷却中（连败），插件依然盲目发起网络调用，必定被上游拒绝并记录一条红色的失败（HTTP 403），然后再换号重试。
  3. `isAccountCoolingDown` 历史实现仅对传入 key 做精确 map 查找，当宿主传入带 `.json` 或前缀的文件名、而内部使用 UID 查询时（反之亦然），冷却判定漏网。
- **修复**（三插件同步）：
  - **前置冷却拦截（Fast-switch）**：在所有流式与非流式执行器循环发起网络请求前，无条件检查初始账号是否处于冷却期；若正在冷却中，直接调用 `pickNextAuth` 无感切换至健康可用账号发起第一次请求，**彻底消除针对冷却中账号的无效网络开销与刷屏失败日志**（`stream.go` / `main.go`）。
  - **跨别名规范化匹配**：新增 `normalizeFailoverKey`，剥离 `.json` 后缀与各 provider 前缀，在 `isAccountCoolingDown`、`recordAccountFailure`、`resetAccountFailover` 中全维度互通（`accountFailover.go` / `failover_retry.go`）。
- 测试：新增跨别名冷却断言测试 `TestIsAccountCoolingDown_NormalizedAlias`。cgo-shim 全绿。

## 0.14.32

### Fix — SSE 错误帧 HTTP 200 不再绕过冷却与 CPAMP 状态码标注

- **根因**：上游业务错误（配额/限流）以 SSE 错误帧包装在 HTTP 200 响应体内，但 `isAccountFailure(200, body)` 在不含 rate-limit/credit 关键词时返回 false → 账号的 15s 冷却与失败计数器均不触发；同时 `forwardUsageToCPAMP` 的 `failCode` 默认 200，失败路径中原样传出，CPAMP 看到 `status_code: 200` 而非真实失败码。
- **修复**（三插件同步）：
  - `forwardUsageToCPAMP` 失败路径 `statusCode=200` 映射为 403（`usage.go`）
  - 同步流式路径（handleExecStream）：statusCode=200 补充 `noteAccountFailure(id, 403, err)`（`main.go`）
  - 异步泵送路径（pumpUpstreamStream）：sseErr 分支先调 `noteAccountFailure(id, 403, sseErr)`（`stream.go`）
  - 非流式完成路径：同款补充（`main.go`）
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.31

### Fix — 全部账号失败后调度器不再阻塞宿主跨平台失败切换（对齐 traework 0.1.60）

- **背景**：与 traework 插件同装且两插件注册了重叠模型（如 `deepseek-v4-flash` / `glm-5.2`）时，会话首次选中 workbuddy 账号；当**全部 workbuddy 账号**失败（15s 失败冷却 / 积分耗尽）后，本插件调度器仍以 `Handled: true` 返回 pin/第一个候选（一个必死账号），宿主内置调度器的跨平台兜底被短路——请求把重试预算全部烧在 workbuddy 死账号上后直接失败，traework 的健康账号全程没机会接管。
- **修复**（三处，与 traework 对称）：
  - `scheduler.go`：cooldown 过滤全滤光时不再"保留全列表回退 pin"，直接 `Handled: false` 延迟给宿主；preserve 过滤语义不变（preserved 账号是活账号，兜底路由保留）。
  - `session_auth.go` `pickSessionAuth`：`len(usable)==0`（全部 exhausted/cooling）时返回 `""` 而非 pin/first；会话绑定保留，账号恢复后 sticky 命中自动回到原绑定。
  - `active_auth.go` `pickActiveAuth`：无健康候选时返回 `""` 且**不改面板选中账号**（恢复后钉选自动生效）。
- **效果**：workbuddy 全灭 → 宿主内置调度器在全部平台可用候选（含 traework）里轮询重试；若另一平台也无账号，则由宿主返回标准 cooldown/unavailable 错误（含恢复时间），语义干净。单插件部署行为等价（宿主本来也只能选这些账号）。
- 测试：`TestPickSessionAuth_AllExhaustedDefers`（含恢复再绑定断言）、`TestSchedulerPick_AllCoolingDown_Defers` 与 `TestSchedulerPick_AllExhausted_Defers`（候选混入 traework 账号的跨平台回归用例）。
- 验证：cgo-shim build+vet+test 全绿。

### Fix — 终态错误改走宿主流错误通道（chunk.Err），请求内池耗尽可跨平台自动接管（对齐 traework 0.1.60）

- **背景**（生产实证 2026-09-13 traework 全灭现场）：异步流终态错误原以 payload 数据帧（`{"error": ...}` SSE 事件）发到宿主流，宿主 conductor 把它当**正常流内容**——请求以 HTTP 200 "成功"告终，conductor 全程不知情：不轮换下一个凭据、不冷却记账、**不切换 traework 账号**，客户端直接收到内嵌错误的流。
- **修复**：`streamEmitError` 改为经 `host.stream.emit` 信封的 `error` 字段发送（宿主映射为执行器流 `chunk.Err`，message 保留 `redactSecrets` 脱敏）。conductor 收到真正的错误 chunk 后：首包前失败 → 同请求内换下一个账号（可跨 provider）；流中失败 → 记账 + 下发错误。
- 测试：`stream_error_envelope_test.go`（信封字段断言 + payload 泄漏哨兵）。
- 验证：cgo-shim build+vet+test 全绿（与调度器修复同树合并验证）。

## 0.14.30

### Fix — host.http.do 非流式桥接响应状态码恒为 0（动态发现/积分失效的真正根因）

- **根因**：宿主 `callHostHTTPDo` 返回的 `pluginapi.HTTPResponse` **无 JSON tag**（v7.2.x），线上序列化为 PascalCase `{"StatusCode":200,...}`；插件解析结构用 `json:"status_code"` tag，tag 精确名与 case-insensitive 名（`statuscode`）都无法匹配含下划线的 key → **StatusCode 恒解析为 0**，而 `Headers`/`Body` 因 case-insensitive 匹配侥幸成功（body 其实拿到了，状态码被判 0）。
- **为何长期潜伏**：① 流式路径 `rpcHostHTTPStreamResponse` 有正确 tag → chat 一直正常；② Windows 端 `hostHTTPDo` 因栈漂移缓解直接直连不走桥接 → 本地开发从未暴露；③ 旧版失败静默回落静态列表。0.14.29 观测日志（`-> 0`）使其现形。
- **修复**：解析结构对齐宿主真实线格式（无 tag PascalCase 字段），并防御性兼容未来宿主加 `status_code` tag 的变体；解析段抽为纯函数 `parseHostHTTPDoResult`，以宿主真实序列化形状（无 tag struct 经 `json.Marshal`）为夹具回归测试，另含 snake_case 变体与畸形 payload 用例。
- **预期效果**：生产 Linux 上动态模型发现与积分查询首次真正走通；模型列表应出现 `deepseek-v4.1-flash` 等 15 个上游模型，账号 note 脱离「积分未知」。

## 0.14.29

### Fix — 动态发现/积分链路可观测性（定位"自动拉取未生效"的生产根因）

- **背景**：0.14.28 部署后用户反馈移除 `models:` 配置后模型列表回落到 10 个硬编码（含已下线幽灵模型），且全部账号 note 停留「积分未知」。实测证据：① 上游对生产全部账号 token 均返回 200 + 15 个模型（两个 CN realm 域都正常）；② chat 流式（`host.http.do_stream` 桥接）正常出量；③ 积分（billing）与模型发现（`host.http.do` 非流式桥接）全部静默失败。失败点在运行时环境（桥接层），但旧版零日志无法定位。
- **观测点**（全部经 `log.Printf` 进宿主 stderr → docker logs）：
  - `hostHTTPDo`：桥接 transport 错误、坏 envelope、direct 降级决策、direct HTTP 失败——非流式桥接健康度的直接信号；
  - `fetchDynamicModelsFromStorage`：StorageJSON 无 token（跳过）、上游失败原因、成功模型数——三态区分"没调用 / 调用失败 / 调用成功"；
  - `callModelsAPI`：transport 失败与非 200 状态码（含 URL）；
  - `billingCall`：重试耗尽后的最终失败（账号 UID + 路径）。
- **行为无变化**：纯日志新增，逻辑与 0.14.28 完全一致。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.28

### Fix — 模型优先级反转为「动态 > 配置 > 静态」并打通静态路径（自动拉取不到新模型）

- **根因实测坐实**（2026-09-12，真实 token 打 `copilot.tencent.com` 上游取证）：上游响应 `code:0` 正常，`agents[cli].models` **确实包含 `deepseek-v4.1-flash`**，15 个白名单模型在 `Data.Models` 中全部可匹配、无缺失。即**上游没问题，是插件侧从未真正取到动态列表**。上游 15 个模型 vs 硬编码 10 个的差异：硬编码缺失 `auto / hy4-preview / hy3-x / deepseek-v4.1-flash / glm-5.3 / glm-5.3-flash / kimi-k3-1 / kimi-k2.6`，且含 3 个上游已下线的（`hy3-preview` / `hy3-preview-agent` / `deepseek-v4-flash`）。
- **背景**：用户反馈自动拉取拿不到上游新增模型，必须手工配 `models:` 才能用。根因有二：① 原语义是「配置优先合并」，用户一旦手工配过模型，旧配置条目会**永久遮蔽**上游新增模型；② `handleModelStatic` 只返回 `wbModels()`（10 个硬编码模型）**从不打上游**，与 `handleModelForAuth` 行为不对称。
- **优先级反转**：新增 `resolveModels(dynamic, configured, fallback)` 三态优先级链，**动态发现有结果时完全忽略配置与静态默认**（上游是权威全集，不做合并）；动态不可用时才用配置；配置也为空才回退静态。原 `mergeConfiguredAndDynamic` 及其「配置优先合并」语义整体下线。
- **打通静态路径**：`handleModelStatic` 接入 `dynamicModelsFromCache()`，与 `handleModelForAuth` 统一走同一优先级链，消除两路径行为不对称。`StaticModelRequest` 不带凭据，故只复用已有缓存（5 分钟 TTL），未命中即正常回退。
- **取消静默兜底**：`fetchDynamicModelsFromStorage` 失败时由返回 `wbModels()` 改为返回 `nil`，把"上游调用失败"与"上游确实只有这些模型"区分开，由 `resolveModels` 统一兜底；只含空 ID 的动态列表视同"没有结果"，不遮蔽配置。
- **字段名对齐真实上游**（同批实测发现的独立缺陷）：上游返回的长度字段是 `maxInputTokens` / `maxAllowedSize` / `maxOutputTokens`，而原实现读 `contextWindow` / `maxTokens` —— **这两个字段上游从不返回**，导致所有动态模型的 `ContextLength` 与 `MaxCompletionTokens` **恒为 0**。新增 `upstreamModelEntry` 结构 + `firstPositive` 取值链（新字段优先、旧字段名兼容），修正为真实字段。
- **可测性**：上游响应解析抽取为纯函数 `parseModelsAPIResponse(body)`，新增真实上游响应夹具回归测试（15 个模型全量 + `deepseek-v4.1-flash` 存在性 + 长度字段非 0 + disabled 不泄漏）与 4 态错误用例。
- 测试：`models_config_test.go` 重写合并用例为优先级链用例（动态胜出 / 配置保底 / 静态兜底 / 空 ID 过滤 / 入参不被修改 / 静态路径动态优先 / for_auth 动态优先忽略配置），新增 `resetDynamicModelsCache` 隔离全局缓存。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.27

### Feat — 耗尽自动停用 + 每 4 小时签到自动恢复（策略更新：耗尽停用保留，但必须能自愈）

- **策略反转**（2026-09-08 用户指令）：耗尽→停用机制保留，但增加自动恢复——CN 账号积分耗尽（remain<=0）自动写 `disabled:true` + **新标记 `exhausted_disable:true`**（独立顶层字段，不依赖 note 文本匹配）；每 4 小时签到循环的 reconcile（`processAutoCheckinAccount` → `reconcileOneAccount(force=true)`，既有挂点）刷新积分后，**积分恢复>0 即清标志对并重新启用**。手动停用（`manual_disable:true`）与宿主侧无标记停用（面板无停用路由，手动操作走宿主管理 UI，落盘无标记）永不自动覆盖。
- **`disableAuth` 自动路径翻转**：enabled→disabled 转换写 `disabled+exhausted_disable`（可自动恢复）；已停用文件分三态——带 `manual_disable` 只透传（用户意图优先）、带 `exhausted_disable` 透传（恢复保持武装）、无标记不添加（宿主 UI 手动停用，sticky）；`reenableAuth`（extra=nil 重建）天然清除两个意图标记；`syncAuthNote` 透传双标记（note 刷新不得解除恢复武装）；`deleteAuth` 无 path fallback 同步透传。
- **`reconcileOneAccount` 恢复分支标记门控**：仅 `exhausted_disable:true` 的停用文件参与自动恢复；manual_disable / 无标记停用一律只刷 note。
- **新增 `exhaustedDisableFromAuthJSON`**（authfile.go，与 manualDisableFromAuthJSON 同构）；写通道保持 `persistAuthDirect`（host.auth.save 丢未知顶层字段，标记会丢）。
- 测试：`TestExhaustedDisableFromAuthJSON` + `TestBuildAuthFileJSONExhaustedMarker`（标记 set/clear 往返断言）。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.26

### Feat — 移除异常池机制：失败一律走固定 15s 冷却，停用入口固化 MANUAL-TOGGLE-ONLY POLICY

- 背景：用户确认异常池容易误触发（连续失败即永久隔离，需手动解冻），决定彻底移除；账号故障统一交给固定 15s 失败冷却 + 换号兜底。
- **删除** `anomaly.go` / `anomaly_config.go`（含既有测试）：连败冻结（`freezeAccountForAnomaly`）、异常集合（`anomalySet`）、每日 00:00 自动复活、`/unfreeze` 管理路由与 `anomaly_pool_threshold` / `anomaly_refresh_enabled` 配置全部下线。
- `accountFailover.go`：`recordAccountFailure` 删除冻结判定，任何失败只推进冷却；连败计数保留（面板展示用），不再触发任何冻结。
- `scheduler.go` / `active_auth.go` / `failover_retry.go` / `session_auth.go`：删除全部 anomaly 过滤层与谓词，路由过滤只剩 preserve + cooldown。
- `usage_config.go`：删除 anomaly 两个配置键的解析与应用（Seen-pattern 块整体移除）。
- **新增** `anomaly_purge.go`：watchdog 启动时一次性遍历物理 auth 文件剥离遗留 `anomaly:true` 死字段（`stripAnomalyKey` 纯函数 + 幂等清扫，坏文件不盲写）；配套 `anomaly_purge_test.go` 四态断言。
- `panel.html`：删除异常徽标 / 解冻按钮 / 异常筛选 chip / 异常计数与汇总口径中的 anomaly 维度（JS node --check 全绿）。
- 停用复扫：`disableAuth` 的自动生命周期路径（extra=nil）只更新 note、透传既有 disabled，从不写 true；插件无停用路由，手动停用由宿主管理；入口固化 **MANUAL-TOGGLE-ONLY POLICY** 注释（任何自动路径——请求失败 / 401/403 / token 失效 / 连败 / 耗尽 / keepalive 错误——均不得写 disabled）。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.25

### Feat — 自动签到与 token 保活调度从每日改为每 4 小时

- `checkin.go`：`checkinHours` 从每日两班（09:00 / 21:00）改为每 4 小时六班（00:00 / 04:00 / 08:00 / 12:00 / 16:00 / 20:00，本地时间），签到频次提升 3 倍；`nextCheckinTime` / `schedulerLoop` 注释与「runAutoCheckin」生命周期注释同步。
- `keepalive.go`：`keepaliveHours` 从每日 22:00 单次改为与签到同节奏的每 4 小时（0/4/8/12/16/20），两班制合并为单一节奏，缩小 Keycloak 离线会话失效窗口；面板「schedule」展示与 `token_keepalive` / `checkin_auto` ConfigFields 描述同步。
- 测试：`json_helper_test.go` 的 `nextCheckinTime` 三用例对齐新班表（07:00→08:00 / 10:00→12:00 / 22:00→次日 00:00）。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.24

### Fix — 停用策略改为 manual-toggle-only：自动生命周期不再写 disabled

- 背景：2026-09-06 用户确认策略——**停用只能由面板手动控制**；账号故障（refresh token 死亡、积分耗尽等）交由 failover 换号兜底（不可用账号会被自动切换，不影响请求），不再自动停用。生产实锤：账号 392978863762272 被 keepalive 自动停用（ExchangeToken 10101 refresh token 失效），非人工操作。
- `keepalive.go`：`markSessionDead` 不再写 `disabled:true`，只更新 note（`Session expired (refresh token dead): re-login required`）并记日志，路由层按失败核算自然避开该账号。
- `lifecycle.go`：`disableAuth` 拆分手动/自动双路径——仅面板手动停用（extra 含 `manual_disable:true`）写 `disabled:true`；自动生命周期路径（extra=nil）保留磁盘现有 disabled 标志不变，只更新 note；已手动停用账号的 `manual_disable` 标记在自动 note 刷新时永远携带（防抹掉用户选择）；`deleteAuth` 的无 path fallback 不再强制写 disabled。
- 修复过程中消除 nil pointer 隐患：磁盘文件不可读（phys=nil）时 `parseDisabledFromAuthJSON` 不再解引用。
- 验证：cgo-shim build+vet+test 全绿。

## 0.14.23

### Fix — 瞬时过载类失败（429/soft rate limit/零字节断流）与硬失败拆分

- 新增 `isTransientThrottle`（policy.go）：429 非 credit marker、soft rate limit 文案、上游零字节断流文案（宿主 empty_stream 口径）归为瞬时过载；429 + credit marker 仍判账号耗尽（硬）。
- `recordAccountFailure` 拆软/硬双通道（accountFailover.go）：瞬时过载只做固定 15s 冷却 + 换号（新增 `coolDownAccount`），**不推进连续失败计数、不冻结异常池**；硬失败（credit / 401/403/404/405 / 5xx / transport）维持原语义。
- 流泵零字节断流记账修正（stream.go）：成功分支 `emitted=false`（上游在首个 payload 前关闭流）从「记成功 + 重置 failover」改为按瞬时过载软失败记账（`publishUsage` 记失败 + `noteAccountFailure` 固定冷却）；流关闭行为不变，宿主 empty_stream Retryable 防线继续负责跨账号重试。
- 背景：2026-09-06 生产实证（trae 网关瞬时故障窗口内 4 账号相继零字节断流，宿主跨池兜底成功）。
- 测试：新增 `accountFailover_softfail_test.go`；既有记账测试 429 fixture 改 403 以匹配硬语义。

## 0.14.22

### Fix — HTTP 200 承载的 SSE 业务错误（配额/限流）换号（防御性同构同步）

上游可能把业务错误以 **HTTP 200 + SSE 错误帧**（OpenAI 惯例 `{"error":...}`）下发，此前流式路径只检查 HTTP statusCode ≥ 400，200 内错误帧会被当作普通 chunk 透传给客户端。traework 生产实锤（feed「失败（HTTP 200）」零泄漏日志）后全插件同构加固：

- **`accountFailover.go`**：新增统一换号判定 `shouldRotateOnUpstreamErr(status, body)`——200 走 `isAccountFailure` body marker 分类（credit/rate-limit），其余状态维持 `isAccountLevel4xx` 启发式。
- **`stream.go`**：新增 `sseErrorFrame` 错误帧提取（`{"error":{"message":...}}`/`{"error":"..."}`，非错误帧返回 ""）；`pumpUpstreamStream` 成功分支检测错误帧，零泄漏（`emitted=false`）+ 账号级命中 + 预算允许时 `evictSessionBindingsForAuth` + `pickNextAuth` + 重建签名换号续试，已泄漏则透传；`collectUpstreamStream`/`aggregateSSEWithCollector`/`aggregateCompletion` 同步检测，错误以 canonical `upstream 200: ...` 形态 fail-fast。
- **`main.go`**：`handleExecExecute` 循环换号判定改用 `shouldRotateOnUpstreamErr`（200 错误帧纳入）。
- **测试**：`stream_errorframe_test.go` 新增 5 组表驱动测试（提取契约/换号边界/聚合 fail-fast/健康流零误伤）。
- 同构修复同步自 traework-provider 0.1.51（根源修复）/ qoderwork-provider 0.9.10。

## 0.14.21

### Fix — 失败冷却改为固定 15s，不再指数退避（1/3/10 分钟）

账号失败后的冷却窗口从「按连续失败次数指数退避（1/3/10 分钟封顶）」改为**每次失败一律固定 15s**。连续失败计数 count 仍保留并继续驱动异常池冻结（anomaly 阈值默认连续 10 次不变），只是 count 不再拉长冷却时间——路由层更快放行账号参与再次调度，缓解上游限流窗口比分钟级冷却更短时的可用性损失。

- 涉及文件：`accountFailover.go`（删 `failoverTiers` 档位数组，改常量 `failoverCooldown = 15 * time.Second`；`failoverCooldownFor` 固定返回）、`accountFailover_test.go`（断言同步为固定 15s）、`retry_config.go`/`stream.go` 注释同步。
- 同构修复同步至 qoderwork-provider 0.9.9 / traework-provider 0.1.49。

## 0.14.20

### Fix — 删除确认按钮 busy 状态泄漏导致无法连续删除账号

删除账号成功后，确认弹窗的「删除」按钮停留在「处理中…」禁用态且从未被复位；弹窗 DOM 是静态复用的，下次打开确认框时按钮不可点击，表现为「一直处理中、删不了下一个」。失败/异常分支原本就有复位，唯独成功分支遗漏。

- 涉及文件：`panel.html`（`confirmDeleteAuth()` 成功分支补 `busy(btn,false)`；`openDeleteModal()` 打开时防御性复位按钮，双路径闭环）。
- 防御复位固化不变量「弹窗打开即按钮可用」，未来任何分支漏写复位也不再复发。
- 同构修复同步至 qoderwork-provider 0.9.7 / traework-provider 0.1.41。

## 0.14.19

### Feat — 账号面板恢复「进入即触发异步刷新」，保留 10 分钟定时兜底

账号面板打开时先渲染缓存数据，随后立即自动触发一轮后台异步刷新（1s/账号、幂等、前端无感知）；数据新鲜度由「进入即刷 + 每 10 分钟定时兜底」双层保证。0.14.17 曾移除进入触发、仅保留 10 分钟定时，本次恢复并叠加——两机制互不冲突（`POST /refresh` 幂等，一轮在跑时后端忽略重复请求）。

- 涉及文件：`panel.html`（`enterPanel()` 恢复 `startBackgroundRefresh()` 调用；`load()` / 入口注释同步 2 处）。
- 首屏体验不变：`load()` 先读 `/accounts` 缓存态直接渲染，异步刷新在后台进行，不拖慢打开速度。
- 与 qoderwork / traework 面板行为对齐（两插件一直保留进入即刷新，workbuddy 是唯一被移除的插件）。
- 0.14.18 稳定性加固全部继承：`__silent` 后台请求不参与全局熔断、`/refresh` 429 退避 15s×2、`load()` 出错保留已有网格不清空。
- 验证：两段内联 `<script>` node --check 语法通过。

## 0.14.18

### Fix — 面板定时刷新的稳定性：不再清空数据、不再中断请求

0.14.17 引入每 10 分钟定时后台刷新后暴露两类故障：定时刷新偶发不生效；偶发出现面板数据被清空、随后所有请求被中断。根因全部位于前端状态机，后端刷新队列（`refresh_runner.go`）与缓存（`cache.go`）经复核无缺陷。

- **URL key 一次性消费**（所有请求中断主因）：`readUrlKey()` 读取 `?key=` 后立刻用 `history.replaceState` 抹掉该参数，但 key 不落 `sessionStorage`（仅手工输入才写）。首次 `getKey()` 之后即永久返回空，`api()` 抛「需要管理密钥」并弹鉴权框，面板所有后续请求被拦断。新增 `persistKey()`，三条来源解析成功后统一落盘；同时改为只删除 `key` 参数，不再连带抹掉其它 query。
- **401 无条件清 key**：`api()` 401 分支直接 `removeItem(SS_KEY)` + `showAuth()`，单次偶发 401（宿主层 key 轮换 / 重启中，插件层对 GET 不鉴权但宿主 middleware 会）即把面板永久打回鉴权态。改为累计 3 次才清 key 并退避 60s；`sessionStorage` 读写全部包 try/catch（iframe opaque origin 会抛）。
- **高频轮询放大熔断**：`/refresh/status` 每 2s 轮询，其失败共享全局 `authFailCount`，连续 3 次即触发全局熔断 —— 6 秒内把一次局部故障升级成整站不可用。`api()` 新增 `__silent` 选项：后台静默请求（`/refresh`、`/refresh/status`、轮询链路 `/credits`）不累加失败计数、不清 key、不弹鉴权框；403 `IP banned` 仍强制退避（属全局事实）。
- **`load()` 全量覆盖网格**（数据被清空）：`d.error`、`accounts.length===0`、`catch` 三个分支都无条件 `g.innerHTML=`，一次偶发失败或刷新期空返回即抹掉整个面板。改为有 `lastAccounts` 时保留网格并 toast 提示，仅无历史数据时才显示占位。
- **限流静默丢弃整轮**（定时刷新不生效）：`POST /refresh` 属 mutating 端点，走每 IP 令牌桶（burst 5、1 token/6s），与手动操作撞窗口返回 429 时前端直接 return 且无提示。改为退避 15s 重试，最多 2 次。
- 涉及文件：`panel.html`（`persistKey()` / `readUrlKey()` / `getKey()` / `api()` / `load()` / `fetchAndPatchCredits()` / `startBackgroundRefresh()` 共 7 处）。后端零改动。
- 验证：两段内联 `<script>` node `new Function()` 解析通过；`cgo-shim-build.py workbuddy` 的 build / vet / test 全绿。

## 0.14.17

### Feat — 进面板不再触发异步刷新，改为每 10 分钟定时刷新

账号面板打开时直接读取现有数据（`/accounts` 缓存态）渲染展示，不再进入页面就触发一轮后台异步刷新；数据新鲜度由每 10 分钟的定时机制保证。打开面板即加载、即展示，无等待。

- 涉及文件：`panel.html`（`enterPanel()` 移除 `startBackgroundRefresh()` 调用；新增 `PERIODIC_REFRESH_MS=10min` + `setInterval` 定时触发；注释同步 2 处）。
- 后端零改动：`POST /refresh` 本为幂等设计（已有一轮在跑时忽略重复请求），天然兼容定时触发。
- 生效范围：定时器仅在页面打开期间运行，关闭面板即停止，不会在无人查看时空打上游。
- 手动「刷新」按钮、冷却倒计时等既有交互不受影响。
- 验证：node 提取全部 `<script>` `new Function()` 语法检查通过；`cgo-shim-build.py workbuddy` 全绿（vet + test）。

## 0.14.16

### Feat — 账号面板新增「失败」筛选

账号面板筛选条在「异常」后新增「失败」chip：一键筛出**累计失败 > 0 或连败中（fail_count > 0）**的账号，chip 自带计数。筛选口径与卡片上的「失败 / 连败 / 冷却」数据段同源，后端零改动（`wbAccount` 已暴露 `failed` / `fail_count`）。

- 涉及文件：`panel.html`（filter-bar chip / `card()` 增加 `data-failed` / `applyCardVisibility` / `updateFilterCounts` / `accountsForFilter` / 汇总标题「失败账号」共 6 处）。
- 边界：`fail_count` / `cooling` 为进程内存态（插件重启清零），累计 `failed` 为宿主持久计数——连败部分重启后归零属既有行为。
- 验证：抽取全部 `<script>` 后 node `new Function()` 语法检查通过。

## 0.14.15

### Fix — models 配置支持 YAML block sequence 落库形态

线上排查（服务器 config_store 取证）发现：宿主面板把用户粘贴的 JSON 数组**反序列化成 YAML block sequence** 落库下发，`models:` 下面是缩进 `- context: 2000000` / `id: ...` 逐行条目，而非 JSON。此形态对 0.14.14 的括号配对解析永不闭合 → 静默忽略 → 回退默认列表。本版新增 `parseModelsYAMLBlock`：JSON 解析失败时按缩进收集 `- key: value` 条目，输出与 `json.Unmarshal` 同构的 `[]any{map[string]any{...}}` 复用 `parseModelsConfig`。

- 涉及文件：`usage_config.go`（models 分支 JSON 失败后回退 YAML block 解析）。
- 语义保持：纯字符串 YAML 条目（`- hy4-preview`）仍不解析（非对象形态，回归保护）；JSON 形态走原路径，两套互补不重复。
- 测试：`models_config_test.go` +4 用例（YAML block configure 全链路 / enabled:false 过滤 / 缩进收集单测 / 纯字符串条目拒绝）。
- 实证：用服务器真实落库的 config_store 数据端到端验证，18 个模型完整解析、字段正确。

## 0.14.14

### Fix — models 配置支持多行 pretty-print JSON

配置面板保存时会把单行 JSON 自动格式化（美化）成多行，而原解析是逐行扫描、只取 `models:` 行冒号后的内容，`models: [` 单独一行解析失败被**静默跳过** → 整段配置未生效、回退默认列表，且无日志。本版新增 `parseModelsValue`：单行解析失败时按**括号配对**（跳过字符串内 `{}[]`、处理转义）跨行收集直到 JSON 闭合再整体解析。

- 涉及文件：`usage_config.go`。
- 语义保持：未闭合/非法 JSON → 保持现状（不误吞后续配置行）；多行 YAML 列表（`models:` 换行逐行 `- xxx`）仍不解析。
- 测试：`models_config_test.go` +5 用例（单行回归 / 多行解析 / 未闭合拒绝 / configure 全链路 / YAML 列表仍忽略）。

### Feat — models 合并语义：配置优先 + 自动获取补充

原行为：配置了非空 `models` 就**完全替换**自动获取的模型列表。现改为**合并去重、配置优先**：同 ID 用配置条目（name / context / max_tokens 以配置为准），配置没有但自动获取有的模型追加保留（配置在前）。`models: []` 仍等于纯自动获取。

- 关键改动：`fetchDynamicModelsFromStorage` 移除配置短路（否则合并拿不到动态基数）；新增 `mergeConfiguredAndDynamic`（按 ID 去重、返回新切片、不污染动态缓存共享底层数组）；`handleModelStatic` / `handleModelForAuth` 先取基数再合并。
- 边界：`model.static` 入口的 SDK 请求无 StorageJSON，其合并基数为静态默认 `wbModels()`；`model.for_auth` 才有上游动态列表。
- 测试：更新 2 个覆盖断言 + 新增 4 个（同 ID 配置胜出 / 独有模型追加 / 入参不被修改 / 动态缓存全链路）。

## 0.14.13

### Feat — models 配置面板化（补记）

上一版发布时未记 CHANGELOG，此处补记：models 支持 `config_yaml` 显式配置（`models:` 键，字符串或对象条目，`enabled:false` 跳过，`models: []` 显式清空），优先链 config > dynamic > static；配置面板字段全中文化。


### Fix — 登录轮询返回重复账号（ID 与 watcher 双 key）

`handlePollLogin` 成功路径原先直接返回 `toAuthData(sa)`（ID=UID），而 CPA 宿主的 watcher 以 `ID=<filename>` 注册同一 auth 文件，导致同一文件出现两个内存 key → 面板出现重复账号。本版与 `handleParseAuth`（main.go） / `toAuthDataForRefresh`（oauth.go）对称修复：改用 `toAuthDataOpts(sa, nil, false)` 后显式 `ad.ID = ""`，让宿主按文件路径（`authIDForPath`）计算 ID，消除双 key。

- 涉及文件：`oauth.go`。

## 0.14.11

### Refactor — 计数持久化改为「内存为主 + 跟随保号落盘」

上一版（0.14.10）用独立的 10s 后台 flusher 折入 json，面板每次渲染都 `parseCountersFromAuthJSON` 读 json。本版按「内存累计为主、json 兜底持久化」重构：

- **内存累计为真相源**（`counter.go`）：`counterEntries`（UID → `counterEntry{success,failed,persistedSuccess,persistedFailed}`）取代原 `counterDeltas`。`recordOutcome` 纯内存递增累计值；`ensureCounterLoaded` 首次从 json 初始化（合并可能先到的进程内增量，不丢）；`counterSnapshot` 供面板读取，不再每次解析 json。
- **落盘跟随保号节奏**（`watchdog.go`）：删除独立 `startCounterFlusher` 与 `counterFlushInterval`，改为 `preserveWatchdogLoop` 启动时 `loadCountersFromDisk()` 恢复历史，并在每次醒来后 `flushCounters()`（启用时默认 10 分钟一次，禁用时 30s 兜底）。`flushCounters` 计算 `total - persisted` 增量折入 json 后回写 `persisted`，失败保留待下次重试。
- **面板读取**（`panel.go`）：UID 账号改 `ensureCounterLoaded` + `counterSnapshot` 读内存累计值；legacy 无 UID 账号仍回退宿主 recent 窗口（行为不变）。
- **测试**（`counter_test.go`）：覆盖内存递增、启动合并（含增量先到场景）、幂等去重、delta 计算、parse / fold 纯函数。
- 涉及文件：`counter.go` / `counter_test.go` / `watchdog.go` / `main.go` / `panel.go`。

## 0.14.10

### Feat — 成功/失败计数持久化（重启不丢）

面板账号卡片的「成功 N / 失败 N」原先来自 CPA 宿主的 recent 窗口（`HostAuthFileEntry.Success/Failed`），而宿主的 `Auth.Success/Failed` 是 `json:"-"` 的纯内存态，永不写盘 —— 容器重启即归零。本版本改为插件自维护累计计数并持久化到 auth 文件顶层字段。

- **计数器模块**（`counter.go` 新增）：`recordOutcome(uid, success)` 内存递增（key=账号 UID，与调度 / failover / preserve / anomaly 同键）；后台 flusher（`counterFlushInterval`=10s）把增量折入物理 auth 文件顶层 `success_count` / `failed_count`（`foldCounterIntoDoc` 保留其余顶层字段）；`parseCountersFromAuthJSON` 容错读取；`startCounterFlusher` 于 `init()` 启动。
- **埋点**（`usage.go`）：`publishUsage` 每次请求统一 `recordOutcome(authID, !failed)`，同步递增（不依赖 fire-and-forget goroutine），成功 / 失败语义与既有 usage 上报一致。
- **面板读取**（`panel.go`）：`buildDashboardEx` 对 UID 账号改用 `parseCountersFromAuthJSON(phys.JSON)` + `counterPendingDelta` 合并的累计值；UID 缺失的 legacy 账号回退到宿主 recent 窗口（行为不变）。
- **落盘通道**：`persistAuthDirect`（直写物理文件，非 `host.auth.save`），与 preserve / anomaly / manual_disable 同规则，避免宿主重建记录时丢弃未识别顶层字段。
- 涉及文件：`counter.go` / `counter_test.go`（新增）、`usage.go` / `main.go` / `panel.go`。

## 0.14.9

### Feat — 账号面板异步节流刷新（去按钮 + 进入自动触发 + 幂等）

把「打开面板触发全量并发拉上游」和「刷新按钮同步阻塞」统一收敛为进程内 `RefreshRunner` 单例，1s/账号硬编码节流、异步入队即返回；并去掉手动刷新按钮，改为进入面板自动触发一次后台刷新（前端无感知）。

- **打开面板不再拉上游**：仅渲染 `accountCache` / 账号 JSON 已有数据，无 credits 缓存的账号显示「加载中…」占位，绝不自动并发请求 billing API。
- **去按钮 + 进入自动刷新**：删除「刷新数据」按钮；`init` 与 `saveKey` 走 `enterPanel()`（先 `load()` 渲染缓存 → `startBackgroundRefresh()` 静默 `POST /refresh` + `pollRefreshStatus()`），完成收尾不再 toast。
- **刷新轮幂等**：`EnqueueAll` / `EnqueueOne` 改为「运行中则忽略」（`idx < len(batch)` 时返回 0/false，不再替换 / 追加批次），进入面板 / watchdog 10m / 单卡 track 多路并发触发只跑一轮，绝不重复一轮。
- **后端**（`refresh_runner.go` 新增 + `refresh_runner_test.go`）：`RefreshRunner` 单例，1s/账号节流（`time.Ticker`）、`pending/running/done/failed` 状态机、generation 防串写；`POST /refresh` 改异步立即返回 `{started,queued}`、新增 `GET /refresh/status`、`GET /credits?track=1` 走队列。
- **watchdog**（`watchdog.go`）：`runPreserveWatchdogTick` 改 `cachedCredits` 缓存读做 preserve flip + `EnqueueAll(source="watchdog")` 立即返回，不再串行 force 拉上游。
- **前端**（`panel.html`）：`pollRefreshStatus()` 2s 轮询 + 卡片 `data-refresh-state` 三态（pending/running/done/failed）高亮。
- 涉及文件：`refresh_runner.go` / `refresh_runner_test.go`（新增）、`management.go` / `credits_handler.go` / `watchdog.go` / `panel.html`。

## 0.14.8

### Refactor — 移除账号面板「启用/禁用」手动开关

账号面板原有的「启用 / 禁用」按钮已不再需要——保号（`preserve`）机制接管了账号保护职责。本次移除面板上的手动开关及其全部显式化组件，同时严格保证「认证文件管理」页面的启用/停用能力不受影响。

- **前端**（`panel.html`）：删除 `toggleBtn` 按钮、「已禁用」筛选 tab、`已禁用` 徽标、`data-disabled` 卡片属性、`toggleAuth` 函数及事件绑定、`.badge.disabled` 孤儿 CSS，以及 `applyCardVisibility` / `updateFilterCounts` / `accountsForFilter` / `renderSummary` 中所有 `disabled` 判定与「禁用 N」计数。
- **后端**（`credits_handler.go` / `management.go`）：删除 `handleToggleAuth` 整函数，并移除 `/toggle` 的路由注册、switch 分发与 `mutatingManagementPath` 登记。
- **保留项**：`disableAuth` / `reenableAuth`（生命周期 CN 耗尽自动禁用 / 积分恢复自动启用 / keepalive 自动禁用仍复用）、`disabled` 顶层字段持久化链路（认证文件管理开关直接写该字段）、`disabled_count` 后端统计字段。保号 / 耗尽 / 异常徽标与筛选 tab 完全未动。

## 0.14.7

### Feat — 账号面板支持删除账号（带二次确认 + 后端严格校验）

账号卡片右上角新增 `×` 删除入口，删除前弹出二次确认，删除后刷新账号列表：

- **前端**（`panel.html`）：卡片标题右侧新增 `.card-del` 删除按钮；
  `bindCardActions` 增加 `delete` 分支打开 `#deleteModal` 确认框；取消 / 遮罩 /
  Escape 均只关闭模态框、不发请求；确认路径先 `busy` 再 `POST /delete`，
  失败保留卡片并 Toast，成功先本地过滤再 `load(false)` 刷新。
- **后端**（`management.go` / `credits_handler.go`）：新增 `POST /delete`
  管理接口，只收 `{auth_index}`，纳入 `mutatingManagementPath` 鉴权 + 限流。
  `handleDeleteAuth` 严格校验链：`auth_index` 非空 → 账号存在 → 文件名归属
  （`isWorkbuddyAuthFileName`）→ 内容解析 → `phys.AuthIndex` 一致 → 路径非空 →
  `isSafeWorkbuddyAuthPath` → `deleteAuthFileInDir` 物理删除；任一不满足即拒绝，
  不信任前端任意路径或标识。
- **状态清理**（`lifecycle.go` / `accountFailover.go`）：新增
  `clearDeletedAccountState(keys ...string)` 统一清理函数，删除后清除
  lifecycleState / accountCache / activeAuthID / preserve / anomaly / failover /
  session 路由绑定（覆盖 `auth.ID` / `auth_index` / `UID` 三键维度）；生命周期
  `deleteAuth()` 与面板删除共用该清理。新增 `clearFailoverStateForAuth` 单账号
  failover 清理。
- **测试**：新增 `auth_delete_test.go`，覆盖 `isWorkbuddyAuthFileName`、
  `clearFailoverStateForAuth`、`clearDeletedAccountState`（含空键幂等）。

## 0.14.4

### Feat — 用量汇总拆分「剩余(可用)/剩余(不可用)」+ 新增「可用」筛选标签

用量汇总从 4 卡片扩展为 5 卡片，修正「剩余(可用)」口径：

- **口径修正**：`剩余(可用)` 不再等于所有账号积分之和，而只统计「可用账号」
  （排除异常池 / 保号池 / 已禁用 / 已耗尽）的积分——这些账号即使有积分
  也不能参与路由，不属可用积分。
- **新增卡片**：`剩余(不可用)` 插在「剩余(可用)」右侧，独立汇总不可用账号
  的积分（灰色 + 删除线视觉区分）。
- 同组口径统一：`已用(消耗)` / `额度池` / `消耗占比` 均按可用账号统计，
  保持「占比 = 已用 ÷ 额度池」自洽。
- 统计行同步更新为 `X 个账号 · 可用 N · 不可用 M · 禁用 K · 耗尽 ...`。
- **筛选条**：「全部」右侧新增「可用」标签，筛选出不属于异常池 / 保号池 /
  被禁用 / 被停用的账号；计数、卡片可见性、汇总联动。

涉及文件：

- `panel.html`：筛选条新增 `available` 标签与 `cntAvailable` 计数；新增
  `.v.muted` 不可用卡片样式；`renderSummary` 拆分可用/不可用累加器并输出
  5 卡片；`applyCardVisibility` / `accountsForFilter` / `updateFilterCounts`
  增加 `currentFilter === "available"` 分支。

## 0.14.3

### Fix — 流式路径切号链在第 2 次 rebuild 断裂（GetBody == nil）

0.14.2 把 429 纳入同请求切号循环后，用户实测仍"连续 2 次 429 即中断"，
日志暴露直接原因：`retry rebuild failed: rebuildRequestWithSA: original
request has no GetBody (rebuild not possible)`。

根因在 `rebuildRequestWithSA` 的 body 重建方式：

- 首次请求由 `handleExecStream` 用 `bytes.NewReader(body)` 构造，Go 的
  `http.NewRequestWithContext` 对 `*bytes.Reader` 静态类型自动填充
  `GetBody`（第 1 跳安全）。
- 第 1 次切号时 rebuild 用 `orig.GetBody()` 拿回 body——它返回的是
  `io.NopCloser` 包装的 `io.ReadCloser`，**静态类型不是
  `*bytes.Reader`/`*bytes.Buffer`/`*strings.Reader`**，`NewRequestWithContext`
  不会填充 GetBody → rebuild 产物的 `GetBody == nil`。
- 第 2 次 429（切到的下一个账号也失败）再次 rebuild 时，`curReq.GetBody`
  已是 nil → 直接报错中断。**即使账号池有 20 个账号，切号链最多走 1 次。**

只有流式 pump 路径（`pumpUpstreamStream` → `hostHTTPDoStream` 会读空并
关闭 `req.Body`，只能靠 `GetBody` 取回 body）中招；同步 collect 路径与
`handleExecExecute` 每次用原始 `[]byte` 重建请求，天然免疫。qoderwork
0.9.1 在循环前快照 `encodedBody`，也免疫——本次仅 workbuddy 需要修复。

修复：`rebuildRequestWithSA` 先 `io.ReadAll(orig.GetBody())` 取回字节，
再用 `bytes.NewReader(bodyBytes)` 构造新请求，确保 rebuild 产物的
`GetBody` 始终可用，切号链可连续走满 `retry_on_4xx` 预算。

- `failover_retry.go`：`rebuildRequestWithSA` body 重建改为
  "GetBody() → ReadAll → bytes.NewReader"；注释补充回归原因。
- `failover_retry_test.go`：新增 `TestRebuildRequestWithSA_GetBodyChain`
  —— 3 连 rebuild 断言每次产物 GetBody 非 nil 且 body 字节一致，锁定
  "第 2 次切号不再断裂"的回归。

## 0.14.2

### Fix — `retry_on_4xx` 同请求切号循环纳入 429（Too Many Requests）

0.14.0 设计的同请求切号循环只 cover 账号级 4xx（401/403/404/405），
429 / 402 / 5xx / 状态 0 全部强制走 cooldown 跨请求路径。用户实测遇到
"切了 N 个账号就不再切"的现象在 429 场景下**不是配置失效**,而是 429
压根不进 retry 循环（截图两个账号是两次相邻请求分别踩中的，不是同一个
请求内切号）。本次把 429 显式纳入 `isAccountLevel4xx` 的 case，让上游
软限流（通常按账号/租户维度分配）也可以通过切下一个候选账号在**同一个
请求**内恢复。cooldown 阶梯（1/3/10 分钟）继续作用于失败账号，与
retry 循环并存——失败的账号既被切走也进入冷却，下次请求路径一致。

- `accountFailover.go`：`isAccountLevel4xx` 增加 `http.StatusTooManyRequests`
  case；注释说明 429 现在与 401/403/404/405 同等进入 retry 循环，并指出
  "上游限额是全局共享时切号会烧完预算不前进"的已知风险（pickNextAuth 在
  池耗尽时返回 ok=false）。
- `retry_config.go`：文件头注释新增 429 说明。
- `main.go` (handleExecExecute) / `stream.go` (pumpUpstreamStream,
  collectUpstreamStream)：循环注释更新为"401/403/404/405 或 429"，与
  代码同步；行为由 `isAccountLevel4xx` 集中控制，三处调用点不动。
- `accountFailover_test.go`：`TestIsAccountLevel4xx_Classification` 中
  429 由 false 改为 true；新增 `TestIsAccountLevel4xx_429Rotatable` 锁
  定 v0.14.2 行为（429 进切号；500/402/400 仍排除）。
- `README.md` / `README_CN.md`：retry_on_4xx 字段说明补齐 429 行为；
  中文 README 原本完全没有该字段，本版一并补齐。
- 双插件同步：`qoderwork-provider` `accountFailover.go` 整文件同步；
  `main.go` retry 段 / `stream.go` 同步更新注释，CHANGELOG、README、
  VERSION 同步到 v0.9.1。
- 不在范围：429 配额感知（上游共享限流时的快速失败信号）；429 → 切换但
  不计 cooldown 的开关（默认行为下 cooldown 一定累计）。

## 0.14.1

### Fix — 面板顶部筛选栏补充"异常"tab

修复 0.14.0 发布遗漏：filter-bar 缺渲染 `data-region="anomaly"` 的筛选
按钮（JS 侧 `cntAnomaly` 绑定、`accountsForFilter("anomaly")` 过滤分支、
计数统计均已就绪，仅缺 HTML 元素），导致异常账号无法通过顶部 tab 筛选。
补齐后与 qoderwork 0.9.0 面板对称。

## 0.14.0

### Feature — 异常池（anomaly pool）：连续失败的账号永久冻结 + 每日刷新

新增"异常池"机制：当账号连续触发账号级 4xx（401/403/404/405）、5xx、
429 软限流、402 硬积分或传输错误达 N 次（默认 10，可通过
`anomaly_pool_threshold` 配置，范围 1-50），自动移入异常池、不再被路由
层选到；面板显示"异常"过滤区和单账号/全量"解除冻结"按钮；每日本地 0 点
自动刷新全池（可通过 `anomaly_refresh_enabled: false` 关闭）。

- 新增 `anomaly.go`：内存 `anomalySet` + 物理 auth JSON 顶层布尔
  `anomaly: true` 双镜像（仿 `preserve.go` 直写模式）；`isAnomaly` /
  `anomalySetPut` / `anomalySetClear` / `persistAnomalyToggle` /
  `refreshAnomalySetFromDisk` / `clearAllAnomalies`；
  `freezeAccountForAnomaly` 在 `recordAccountFailure` 内
  `count >= threshold` 时异步触发。
- `anomaly_config.go`：阈值常量与 `clampAnomalyThreshold` / 解析器
  （仿 `retry_config.go` 风格）。`setAnomalyConfig(0, _)` 不会覆盖阈值，
  与 retry_on_4xx 同样的 kill-switch 安全惯例。
- `accountFailover.go`：`recordAccountFailure` 在已释放 `failoverMu` 后
  根据 `isAnomaly` + 阈值判定是否异步调用 `freezeAccountForAnomaly`，
  不阻塞请求热路径。
- `scheduler.go` 过滤链：`disabled → preserve → anomaly → cooldown`；
  `pickNextAuth` / `pickActiveAuth` / `pickSessionAuth` /
  `ensureDefaultActiveAuth` 各补 `isAccountAnomaly` 跳过。
- `usage_config.go`：`configure()` 仿 retry_on_4xx 的 Seen 模式增加
  `anomaly_pool_threshold` / `anomaly_refresh_enabled` 解析。
- `main.go` ConfigFields 注册两个新配置键；`version` 0.13.1 → 0.14.0。
- `panel.go` wbAccount 加 `Anomaly bool`；`buildDashboardEx` 加
  `anomaly_pool_size` / `anomaly_pool_threshold` / `anomaly_refresh_enabled`。
- `panel.html`：过滤栏新增"异常"tab；每张卡显示 `.badge.anomaly`；异常
  卡增"解除冻结"按钮；工具栏增"全部解冻"按钮；`updateFilterCounts` /
  `applyCardVisibility` / `accountsForFilter` / `renderSummary` 同步支持。
- 新增管理端点 `POST /unfreeze`：body 含 `auth_index` 则清单个；空 body
  则清全部（与每日刷新等价）。`/toggle` 同款的 host-watcher 同步语义。
- `anomalyRefreshLoop`（init 启动）：每分钟检测本地 0 点触发
  `clearAllAnomalies`，`lastDay` 防重入；可通过
  `anomaly_refresh_enabled: false` 关闭。
- 双插件同步：`qoderwork-provider` 同款改动（`accountFailover.go`
  整文件同步；其余逐函数适配）。
- 测试：`anomaly_config_test.go`（阈值/解析/setter 边界） +
  `anomaly_test.go`（set 镜像/persist 解析/阈值触发/并发安全）。
- 不在范围：自动 watchdog 积分检测解冻（每日刷新已覆盖）；跨账号聚合
  指标；用户自定义冻结时长。

### Feature — retry_on_4xx 预算上限与默认值 5/3 → 10（随本次发版）

账号级 40x 同请求切号重试的预算上限由 5 提升到 10、默认值由 3 提升
到 10：`retry_on_4xx` 配置范围从 0-5 扩展为 0-10，默认即最多连续
切换 10 次账号（0 仍是 kill switch；`pickNextAuth` 仍跳过冷却中的
账号，实际可切次数受账号池可用数约束）。

- `retry_config.go`：`retryOn4xxMax` 5 → 10、`retryOn4xxDefault`
  3 → 10（workbuddy / qoderwork 同步）。
- `retry_config_test.go`：clamp 边界补 10（含）/ 11（超限），parse
  补 `retry_on_4xx: 10` 用例（默认值断言均走常量，自动适配）。
- `README.md`：默认值与范围描述 0-5 → 0-10（两插件同步）。

## 0.13.1

### Feature — 请求明细展示会话 ID（session_key 替换 Tier 占位列）

token-usage-tracker 请求明细页的 `Tier` 列此前是空数据占位（workbuddy
从未写入上游 service tier）。现改为展示**会话 ID**（截取前 8 位），用于
回答"这条请求来自哪个会话、和上一条是不是同一个会话"——正常会话粘性
路由下，同一会话的所有请求应命中同一前缀，跨会话一眼可辨。

- `session_auth.go`：抽出 `extractSessionKeyFromSources(headers, metadata)`
  纯函数，`extractSessionKey(req)` 改为薄包装（复用同一份优先级逻辑：
  execution session metadata > 客户端 session 头 > derived session id）。
- `usage.go` / `usage_feed.go`：`publishUsage` / `recordUsageFeed` 末位
  追加 `sessionKey` 形参，NDJSON 记录新增 `session_key` 字段。
- `main.go` / `stream.go`：`handleExecExecute` / `handleExecStream` 入口
  各抓取一次会话键并透传全部调用点。
- tracker 侧：`Dimensions.ServiceTier` → `SessionKey`（json `session_key`），
  请求明细列 `Tier` → `会话`（前 8 位），定价查询不再误用该字段。
- 兼容：旧 NDJSON 行无 `session_key` → 空串 → 列表显示 `—`，零迁移。

### UI — 账号卡片对齐与筛选增强（panel.html）

- 卡片宽度与"用量汇总 · 全部账号"对齐：`.grid` 由 `repeat(3,1fr)`
  改为 `repeat(3, minmax(0, 1fr))`，避免卡片内容（长 uid/进度元信息）
  撑破列宽导致卡片超出容器。
- 移除卡片上"选用"按钮与"使用中" badge：路由已按会话粘性自动切换，
  手动选用不再需要（后端 `/select` API 与 `selectAuth` 保留）。
- 筛选栏新增"已禁用"、"保号"两个 tab：卡片增加 `data-disabled` /
  `data-preserve` 属性，`applyCardVisibility` / `accountsForFilter` /
  `updateFilterCounts` 同步支持新筛选与计数。

### 涉及文件

- `workbuddy/session_auth.go` / `usage.go` / `usage_feed.go` / `main.go` /
  `stream.go` / `usage_feed_test.go`
- `workbuddy/panel.html`
- `token-usage-tracker/usage_stats/`（feed_import.go / usage.go /
  aggregate.go / api.go / cost.go / dashboard.go / preferences.go /
  usage_record_test.go）+ `locales/{zh-CN,zh-TW,en,ru}.json`

## 0.13.0

### Feature — 40x 同请求切号重试（retry_on_4xx 预算）

账号级 40x（401/403/404/405）不再直接中断会话：同一请求在
`retry_on_4xx` 预算内（默认 3，范围 0-5）自动切换到下一个可用账号重建
请求重试，直到成功或预算耗尽。解决"坏号有积分但任何请求都 40x，会
话被立刻打断"的场景——坏号被快速跳过，会话不中断。

- 新建 `failover_retry.go`：同请求切号循环（`pickNextAuth` +
  `rebuildRequestWithSA` 重建请求重试）。
- 新建 `retry_config.go`：`retry_on_4xx` 配置加载与缓存（0 为 kill
  switch，全局中断恢复期可一键关闭）。
- `stream.go`：请求循环接入 40x 切号；预算耗尽或非账号级 4xx 才直返
  `streamEmitError`。400 业务错误仍直通不重试。
- `accountFailover.go`：40x 同时计入账号级故障，进入跨请求 cooldown
  阶梯退避（1/3/10 分钟），后续请求跳过坏号。
- `usage_config.go`：`retry_on_4xx` 配置项（缺省键保持当前值，kill
  switch 安全）。
- `accountFailover_test.go` / `failover_retry_test.go` /
  `retry_config_test.go`：新增表格驱动测试覆盖白名单、预算边界、配置
  缺省与 0 值开关。

### 涉及文件

- `workbuddy/failover_retry.go`（新增）
- `workbuddy/retry_config.go`（新增）
- `workbuddy/failover_retry_test.go`（新增）
- `workbuddy/retry_config_test.go`（新增）
- `workbuddy/stream.go` / `accountFailover.go` / `usage_config.go` /
  `accountFailover_test.go`
- `qoderwork/` 同构整批（逐函数适配，非整体覆盖）
- `qoderwork-patches/` 补丁备份

## 0.12.1

### Fix — 保号 watchdog 首 tick 与宿主初始化竞态

`init()` 启动的 watchdog goroutine 早于宿主调用 `cliproxy_plugin_init`
设置 `hostAPI`，导致首 tick 的 `hostAuthList()` 走到 `host API unavailable`
分支被吞、下一次要等满 `preserve_watchdog_interval`（默认 10m）。期间任意
跌破 `preserve_threshold`（默认 50）的账号都看不到保号 badge，会被路由
继续吃光积分。10 分钟后才被"补上"，体验割裂。

三道防线确保"插件生效即识别保号"：

1. **`watchdog.go` 首 tick 等宿主就绪** — 新增
   `hostReadyForWatchdog()` 探针（`hostBridgeAvailable()` +
   `hostAuthList()` 双信号），`preserveWatchdogLoop` 启动时先调用
   `waitHostReadyForWatchdog(15s, ...)` 轮询 250ms；首 tick 之前 drain
   一次 `preserveTickCh` 防止与 wait 期间排队的 trigger 立即双跑。
2. **`configure()` register/reconfigure 触发一次 tick** — 在
   `setPreserveConfig` 之后调用 `requestPreserveTick()`，保证新阈值/间隔
   立即生效，也保证首次注册时无须再等 10 分钟。`preserveTickCh` 是
   buffered cap 1，reconfigure 风暴自动合并为单次。
3. **面板强制刷新同步 reconcile** — `buildDashboardEx(force=true)` 用
   本次响应已拉到的 `credits`（无需再打上游）调
   `preserveReconcileFromAccounts(out)`，紧接重镜像一次
   `refreshPreserveSetFromDisk()`，让本次响应的 badge 与磁盘完全一致。
   用户主动点"刷新"看到的 badge 永远正确。

### 涉及文件

- `workbuddy/watchdog.go` — `hostReadyForWatchdog` /
  `waitHostReadyForWatchdog` / `preserveTickCh` / `requestPreserveTick` /
  `preserveFlipDecision` / `preserveFlipsNeeded` / `preserveApplyFlips` /
  `preserveReconcileFromAccounts`；`preserveWatchdogLoop` 重写为
  `timer + chan select`。
- `workbuddy/usage_config.go` — `configure()` 末尾
  `requestPreserveTick()`。
- `workbuddy/panel.go` — `buildDashboardEx` 在 `force=true` 时
  `preserveReconcileFromAccounts(out)` + 重镜像。
- `workbuddy/watchdog_test.go` — 新增 3 个测试：
  `TestWaitHostReadyForWatchdog`（4 case 覆盖立即 true / 第二次 true /
  maxWait=0 假 / 超时 false）、`TestRequestPreserveTickCoalesces`（3 发
  合并为 1）、`TestPreserveFlipsNeeded`（5 case 覆盖进入/退出/不动/无 credits）。

## 0.12.0


### Breaking Change — 移除三池路由（priority / default / fallback），只留保号池

v0.10.0 引入的三池路由（面板三态按钮 + `POST /pool` + auth 文件 `pool`
字段 + 三桶级联）在 v0.12.0 中**整体移除**。实测反馈：手动归池需要
逐账号点击维护，远不如保号池"自动扫描归池"省心。路由收敛为两种状态：

- **正常**：未保号账号按既有 session/credits 逻辑正常参与路由（等同旧
  default 池行为）。
- **保号**：watchdog 每 `preserve_watchdog_interval`（默认 10m）刷新全部
  账号积分，剩余 < `preserve_threshold`（默认 50）自动保号、不参与路由；
  恢复 ≥ 阈值自动解除——**0.11.0 引入的保号机制完整保留，无任何行为
  变化**。

移除明细：

- `pool.go` / `pool_test.go` 整套删除（池内存镜像、三桶级联、12 个测试）。
- 面板三态按钮（默认→优先→兜底循环）与优先/兜底 badge 删除，只保留
  **保号** badge 与汇总计数。
- `POST /plugins/workbuddy-provider/pool` 端点删除；`management.go` 路由表、
  mutating 白名单同步清理。
- `scheduler.pick` 不再分桶：候选链路收敛为「收集 → 剔除 disabled →
  剔除保号（全保号保留全量防锁死）→ 剔除冷却（全冷却保留全量保 pin）→
  session/credits 选择」。
- 旧错误函数 `errAuthIndexRequired` / `errAuthMissing` 内联进 `preserve.go`
  （原本定义在 pool.go 但被 preserve.go 复用）；测试辅助 `storeCredits`
  迁入 `watchdog_test.go`。

存量数据说明：auth 文件上遗留的 `pool` / `priority` 字段**不再解析**
（忽略式读取，零风险），也不做批量写盘清理——字段本身无害，保留原样。

### 涉及文件

- 删除：`pool.go`、`pool_test.go`
- `preserve.go`：内联错误函数；`watchdog_test.go`：迁移 `storeCredits`、
  清理 `resetAuthPool` 引用、`pool` 字段反例改为"不影响保号解析"语义
- `scheduler.go`：删三桶级联与 `anyCandidateUsable`
- `credits_handler.go`：删 `/pool` 端点与单卡 `pool` 字段
- `management.go`：删 `/pool` 路由注册与 mutating 白名单条目
- `lifecycle.go`：删两处 `clearPoolFor`
- `authfile.go`：删 `parsePoolFromAuthJSON`（含 legacy priority 迁移）
- `panel.go` / `panel.html`：删 Pool 字段、pool_sizes、三态按钮与 badge
- `README.md` / `README_CN.md`：删三池章节与配置注释，更新保号章节措辞

## 0.11.0

### Feature — 凭证导出 + 账号搜索 + 按积分排序

面板工具栏新增三项能力，配合既有的一键导入形成凭证备份/恢复闭环：

1. **导出凭证**（`导入凭证` 右侧新按钮）：新增 `GET /plugins/workbuddy-provider/export`
   端点，遍历宿主全部 workbuddy 账号，返回
   `{version, exported_at, count, accounts:[{name, auth_index, uid, nickname, region, credential}]}`
   —— 其中 `credential` 是每个账号的**原始物理文件 JSON**（nested 形式），
   面板一键下载为 `workbuddy-credentials-YYYY-MM-DD.json`。单账号加载/解析
   失败不影响整批（内联 `load_error` / `parse_error` 标记）。该端点纳入
   `mutatingManagementPath`，配置了 management key 时同样要求 Bearer 认证
   并受速率限制（返回敏感凭证，不应与 /accounts 同级透传）。
2. **搜索**（`全部领取` 右侧搜索框）：按 **nickname 模糊匹配**（大小写不敏感
   子串），同时匹配 label / 文件名 / UID（昵称为空时按 UID 找号更实用）。
   输入即过滤，与区域过滤（全部/CN/Global/耗尽）叠加生效，无需重新加载。
3. **排序**（搜索框右侧 `积分 ↕` 按钮）：按可用积分 `total_remain` 三态循环
   切换：关闭 → 升序（剩余少→多）→ 降序（剩余多→少）→ 关闭。未知积分的
   账号视为 -1（升序排最前、降序排最后）。排序开启时，卡片积分懒加载完成
   会触发整格重排，保证顺序实时正确。
4. **批量导入兼容**：导入弹窗（粘贴或选文件）现在自动识别
   「导出凭证」文件（`accounts[].credential` 包装）、纯 JSON 数组、以及单个
   nested/flat 凭证，统一展开为逐条凭证走既有 `/import` 管道——导出的文件
   可直接拖回导入框完成恢复（含 7s 限流重试）。

### 行为说明

- 搜索/排序为纯前端状态（`currentSearch` / `currentSort`），不新增后端
  查询参数；排序仅影响展示顺序，不改动账号卡原始顺序（关闭后还原）。
- `filterRegion` 与 `applyCardVisibility` 合并：区域过滤 + 搜索统一走
  卡片可见性切换，避免两套 display 逻辑互相覆盖。

### Feature — 保号池（积分阈值看护，自动暂停低积分账号路由）

系统此前只在请求发生时读取账号积分缓存（全事件驱动，无定时刷新）：
账号积分在两次请求之间悄悄跌破阈值时，路由依旧会把它当作可用账号继续
分发请求，直到下一次真实请求才触发耗尽处理——此时剩余积分往往已被
耗尽。本次新增**保号池**机制，把"健康看护"从请求路径中剥离出来：

1. **定时刷新**：新增后台 watchdog（默认每 10 分钟，可配置），遍历全部
   workbuddy 账号，经既有 singleflight 通道拉取真实积分
   （`/v2/billing/meter/get-user-resource`），首轮立即执行（插件启动即
   同步一次，无需等待一个完整周期）。
2. **阈值保号**：积分剩余 < `preserve_threshold`（默认 50）的账号被标记
   为**保号状态**（写物理 auth 文件顶级 `preserve: true`，宿主 watcher
   自动接管、重启不丢），并**立即驱逐**所有绑定到该账号的会话
   （`evictSessionBindingsForAuth`）——正在使用该账号的对话，下一次请求
   自动路由到其他健康账号。
3. **不参与路由**：保号账号在 `scheduler.pick` 中被整体剔除（与 disabled
   同级过滤，先于冷却过滤），仅在**全部账号都保号**时保留全列表回落到
   当前 pin，避免全库保号把路由锁死。
4. **自动恢复**：积分恢复 ≥ 阈值后，watchdog 自动清除保号标记
   （删除 `preserve` 字段），账号回到正常池继续参与路由——保号是运行时
   健康闸门，与账号的池归属完全解耦（v0.12.0 起池归属仅剩"正常"一态）。

### 保号池配置

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `preserve_threshold` | `50` | 剩余积分低于该值即保号（严格小于） |
| `preserve_watchdog_interval` | `10m` | watchdog 刷新间隔（首轮立即执行） |
| `preserve_watchdog_enabled` | `true` | 总开关；关闭时不再新增保号成员 |

面板账号卡片新增**保号**徽标（积分不足被看护的账号），汇总栏同步显示
`保号 N` 计数。

### 涉及文件（保号池）

- `preserve.go`：保号集合（内存镜像）+ 物理文件 `preserve` 字段读写 +
  配置 getter/setter
- `watchdog.go`：定时看护循环 + 阈值翻转决策（`preserveShouldFlip`）
- `scheduler.go`：候选收集后剔除保号账号（全部保号时保留全列表回落）
- `session_auth.go`：`evictSessionBindingsForAuth` 会话驱逐
- `usage_config.go`：三个保号配置键解析
- `panel.go` / `panel.html` / `credits_handler.go`：保号徽标 + 汇总计数 +
  单卡 `preserve` 字段
- `watchdog_test.go`：决策表/配置/路由过滤/会话驱逐测试

### 涉及文件

- `credits_handler.go`：新增 `handleExportAuth` / `errString`
- `management.go`：注册 `/export` 路由 + 加入 mutating 名单
- `panel.html`：工具栏按钮/搜索框/排序按钮、`exportAuth`、`expandCredentials`、
  `queuedImportItems`、`sortedAccounts` / `renderGrid` / `applyCardVisibility`

## 0.10.1

### Fix — 三池按钮文案错 + 点击无反应

`panel.html` 的三池循环按钮实现有两处缺陷：

1. **文案错**：按钮显示 `设优先 / 设兜底 / 设默认`（动作描述），
   用户期望显示当前状态名 `默认 / 优先 / 兜底`。
2. **点击无反应**：`nextPool` / `poolNames` 映射被错误地声明在
   `card()` 函数内（const 块作用域），但 `togglePool()` 事件处理
   函数是模块级，访问不到 → `ReferenceError` → 被 try/catch 吞掉
   → 按钮看起来"无反应"，仅短暂闪烁"池设置失败: nextPool is not
   defined"toast。

修复：将四个映射 (`POOL_NAMES` / `POOL_NEXT` / `POOL_BTN_LABEL` /
`POOL_BTN_TITLE`) 提到模块作用域；按钮文案改为当前状态名；保持
点击切换目标 (`POOL_NEXT`) 不变。

### 后端零改动

## 0.10.0

### Feature — 三池路由（priority / default / fallback 级联）

会话路由（scheduler_mode=session / credits）此前只有"选用"（单选 sticky
active）一种偏好：面板选中哪个账号，路由就粘在哪个账号上。本次新增
**三池划分**（写 auth 文件顶级 `pool` 字段，宿主 watcher 自动接管，重启
不丢），按钮三态循环切换：

- **优先池（priority）**：路由第一优先级。**只要优先池里还存在可用账号
  （未禁用、未耗尽、未冷却），路由就只在优先池内选择**——默认/兜底池
  账号不会随机漏入，即使面板"选用"的是默认账号。
- **默认池（default）**：所有未标记账号的默认归属。优先池为空、或全部
  优先账号 disabled / exhausted / cooling-down 时，路由级联到默认池。
- **兜底池（fallback）**：最后防线。仅当优先池与默认池都没有可用账号
  时，路由才使用兜底池，保证不因池级耗尽而 4xx/5xx 级联。
- **三级回落**：优先池内仍按原有规则跳过 exhausted / cooling-down 成员；
  逐级回落（优先 → 默认 → 兜底），全部不可用才 defer 内置调度。
- **live 切换**：面板按钮三态循环（默认 → 优先 → 兜底 → 默认），即点即
  生效（`POST /plugins/workbuddy/pool` body `{auth_index, pool}`），无需
  重启；每次 /accounts 刷新从磁盘重建 pool，手工改 auth 文件同样生效。
- **兼容迁移**：v0.9.x 的旧 `priority: true` 布尔标记自动映射为优先池，
  写入时统一收敛为 `pool` 字段。
- **session 粘性联动**：会话已 pin 到默认账号时，一旦优先账号出现，下次
  pick 自动把 binding 迁移到优先池；优先池耗尽后再迁回默认池。
- **删除清理**：删除账号时自动从 pool 移除，不会残留幽灵路由。

### API

- 新增管理端点 `POST /plugins/workbuddy/pool`（幂等，body
  `{auth_index, pool: default|priority|fallback}`，返回 `pool` 与
  `pool_sizes`）。
- `/accounts` 响应每账号新增 `pool`（default|priority|fallback）与
  `pool_sizes`（{priority: N, fallback: N}）；单卡 `/credits` 响应新增
  `pool`。

## 0.9.9

### Feature — 账户级 Failover：429/耗尽自动切换（阶梯指数退避）

会话粘性路由（scheduler_mode=session / credits）此前只认"耗尽/禁用"两种
不可用状态：账户返回 429 等错误时被当作软限流直接忽略，同一会话的后续
请求仍粘在同一个故障账户上，连续失败无法自动换账户。

本次新增按账户的运行时失败计数 + cooldown（`accountFailover.go`）：

- **阶梯指数退避**（按账户连续失败次数，成功一次即清零）：
  - 1 次失败 → cooldown 1 分钟
  - 2 次失败 → cooldown 3 分钟
  - 3 次失败 → cooldown 10 分钟
  - 4 次及以上 → 保持 10 分钟（封顶）
- **计入失败**：HTTP 429、402、5xx、传输层错误（status 0）、body 含
  rate limit / insufficient credit 等标记；**4xx 业务错误不计**。
- **生效范围**：cooldown 期间，`scheduler.pick` 直接跳过该账户（任何会话
  的新请求都路由到健康账户）；正在推理中的请求不中断；全账户 cooldown
  时保留当前 pin（与全耗尽 fallback 语义一致），不 defer。
- **会话粘性联动**：账户进入 cooldown 时 `evictSessionBindingsForAuth`
  立即清除指向该账户的所有 session binding，同会话下一次 pick 自动重分配。
- **成功即恢复**：该账户任何一次上游成功立即清零计数并解除 cooldown。
- **不写 auth 文件**：cooldown 仅内存标记（进程重启即重置），与现有
  lifecycle 的 disable/delete（402 硬耗尽）互不干扰。
- **开关**：plugin config `account_failover: false` 可整体关闭，恢复旧行为
  （默认开启）。
- 错误路径统一经 `noteAccountFailure`（`lifecycle.go`）记录并异步回填
  UID → auth.ID 规范键；`main.go` / `stream.go` 的传输层错误与同步流
  错误分支均已接入。

## 0.9.8

### Fix — 插件面板"暂无 WorkBuddy 账号"（账号列表为空）

v0.9.6 重命名 `providerName` 为 `workbuddy-provider` 后，`host_auth.go` 的
列表过滤使用 `providerName + "-"` → `"workbuddy-provider-"`；但
`authFileNameFor` 写入的文件名是硬编码 `"workbuddy-<uid>.json"`，**前缀
对不上**——`host.auth.list` 过滤后是空数组 → `/accounts` 返回
`accounts: []` → 面板渲染"暂无 WorkBuddy 账号"，且签到/领取/选择账号都
跟着失败。同时模型能正常用，因为 host 端调度器使用另一种读取路径，
不受 plugin 内部 prefix 过滤影响。

- **`authFilePrefix` 单一真相源**（`authfile.go:34`）：抽出文件名前缀为
  公共常量 `"workbuddy-"`。`authFileNameFor` 与 `host_auth.go` 都引用它，
  **解耦 plugin id 与文件前缀**——以后改名 providerName 不再撞。
- **`host_auth.go:54`**：列表过滤从 `prefix := providerName + "-"` 改为
  `prefix := authFilePrefix`。
- **测试守护**（`auth_prefix_test.go`）：锁死 prefix 常量值，断言
  `authFileNameFor` 输出 = `authFilePrefix + uid + ".json"`，断言 legacy
  无 UID 文件名也以同一 prefix 开头。

## 0.9.7

### Fix — 批量导入 UI 报错 `Failed to execute 'json' on 'Response'`

v0.9.6 起批量导入（多文件选择）面板在批量循环中常报
`Failed to execute 'json' on 'Response': Unexpected end of JSON input`，
6 个文件整批失败。两层根因，均已修：

**① 真根因（404）：panel API 常量未随 plugin id 更名**
0.9.6 plugin id 从 `workbuddy` 改为 `workbuddy-provider`，后端管理路由变为
`/v0/management/plugins/workbuddy-provider/*`，但 `panel.html:246` 的
`const API` 仍是旧路径 `/v0/management/plugins/workbuddy` → 面板**所有**
请求（导入/刷新/签到/领取/账号列表）全部 404，响应空 body / HTML 错误页，
前端解析必然失败。已改为 `workbuddy-provider`。

**② 放大（SyntaxError 吞真因）：`api()` 直接 `return r.json()`**
`api()` 在响应 body 为空或非 JSON 时抛 `SyntaxError`，把"哪个文件 / 哪次
请求失败 + HTTP 状态 + body 预览"吞成 JS 异常，单次坏响应拖垮整批。

- **`api()` 健壮化**（`panel.html:636-650`）：改为先 `await r.text()`，按
  `Content-Type` 分流——空 body / 非 JSON / JSON 解析失败均返回结构化
  `{error: "<HTTP 状态> (<content-type>): <body 前 200 字>"}`，不再 throw。
  401/403 仍按原语义 throw（认证/IP 封禁是终态，不该被批量循环吞掉）。
- **失败可观察**：批量导入的失败明细现在能告诉用户"第 3 个文件 HTTP 404
  empty response"这类真因，而不是千篇一律的 SyntaxError。
- 其他插件面板端点（accounts / credits / checkin / trial / select / toggle
  / keepalive / refresh）共享同一 `api()`，同步受益——任意端点拿到空或非
  JSON 响应时 UI 不再白屏。

## 0.9.6

### Rename — plugin `id` `workbuddy` → `workbuddy-provider`

Cpa 客户端按 `providerName` 常量显示插件侧栏名字；按 `<id>.so/.dylib/.dll`
加载插件身份。这次 id 改名后，老 plugin（如 `workbuddy.so`）仍可在侧栏共存，
但 `管理 → 安装` 列表里看到的是新插件 `WorkBuddy Provider`。

- `workbuddy/main.go: providerName` 由 `"workbuddy"` 改为 `"workbuddy-provider"`
- `var version` / `VERSION`：0.9.5 → **0.9.6**
- `registry.json`：plugin id 同步改为 `workbuddy-provider`
- build.yml 发布矩阵同步改为 `id: workbuddy-provider`
- 配套：`qoderwork` 0.2.7 → **0.2.8** （id `qoderwork-provider`）、`token-usage-tracker`
  0.1.6 → **0.1.7** （id `workbuddy-token-usage`）

## 0.9.5

### Rename — 插件显示名 `WorkBuddy` → `WorkBuddy Provider`

3 插件因 cpa-workbuddy-plugin 项目整体改名，registry 显示名一起区分避免
与旧同名插件混淆。`id` 保持 `workbuddy` 不变，所以已装的旧实例不会被新
release 替换（安装记录靠 `id` 寻址）。

- `registry.json`：`name` 字段 `WorkBuddy` → `WorkBuddy Provider`
- `var version`/`VERSION`：0.9.4 → 0.9.5
- 历史 release `workbuddy-v0.9.4` 已 delete，新 release `workbuddy-v0.9.5` 接管 registry

> 配套改动同 commit：`qoderwork` 0.2.6 → 0.2.7（显示名 `QoderWork Provider`）、
> `token-usage-tracker` 0.1.5 → 0.1.6（显示名 `WorkBuddy Token Usage`）。

## 0.9.4

### Fix — 共享 feed 中 `source` / `service_tier` 字段语义对调

`token-usage-tracker` dashboard 的"请求明细"在 0.8.9 拆出后出现了列值错
位：每条记录的「来源」列恒为字面量 `workbuddy`，而「Tier」列被填的是账
号 UID（`17625821743` 等）。根因是 workbuddy 在 feed 里把账号身份
（`sa.Account.Nickname`，兜底 `authUID`）误塞进了 `service_tier` 字段，
而 `source` 被硬编码成 `"workbuddy"`，导致 dashboard 把账号身份渲染到了
价格 tier 列里。

- **调整**（`workbuddy/usage_feed.go:165-189`）：
  - `source` 现在写入 `accountLabel`（`sa.Account.Nickname`，没设昵称
    时回退到 `authUID`）—— 此即用户在 dashboard「来源」列想要看到的
    "workbuddy 内的账号名"。
  - `service_tier` 写空串 —— workbuddy 当前调用链没有从上游 chat 接口
    解出真正的 tier，保留原"语义错位"反而误导用户。cost 侧在空
    `service_tier` 时直接走默认价表（`token-usage-tracker/usage_stats/cost.go:437-443`），
    不会因 tier 空值而报错。
- **形参重命名**（`publishUsage` / `pumpUpstreamStream` / `recordUsageFeed`
  最后位置参）：`serviceTier → accountLabel`，让"形参名"和它传递的真实含
  义（workbuddy 内的账号标签）对齐。调用方 `main.go:683, 755`、`stream.go:71`
  同步更新变量名 + 注释。
- **消费侧零改动**：`token-usage-tracker` 列绑定（`source → 来源`、
  `service_tier → Tier`）本就正确，UI 不需要任何修改。
- **存量数据**：本地 bbolt 里旧的 `service_tier` 字段不会被改写，dashboard
  上历史行仍按旧值（UID）显示；如需完全切到新列含义，可走
  `token-usage-tracker` 的"重置统计"。新增请求立即以新语义记录。
- **测试**：`usage_feed_test.go` 同步更新断言——`source` 期望账号标签、
  `service_tier` 期望空串。

### Feature — 多 JSON 凭证文件一键批量导入

「导入凭证」弹窗在保留原有粘贴 JSON 的基础上，新增多文件选择入口：

- **文件选择**：`📁 选择 JSON 凭证文件`（`<input type=file multiple>`），一次可
  选多个 `.json`，选完即展示待导入清单（文件名 + 大小），可一键清除。
- **批量语义**：每个文件独立走现有单凭证 `/import` 端点（逐条串行），单文件
  失败跳过继续，不因一个坏文件中断整批。
- **限流兼容**：插件层 per-IP token bucket（capacity 5 / refill 1/6s）对批量
  突发会返回 429，前端识别 `rate limit` 后自动退避 7s 重试（最多 3 次），不
  再把限流误报为导入失败。
- **结果报告**：全部成功自动关弹窗刷新面板；有失败时弹窗内展示
  `N 成功 / M 失败` 明细清单（文件名 + 原因），供修正后重试。
- **边界**：非 `.json` / 超 2MB / 空内容文件在选择阶段即跳过并提示；粘贴内容
  与文件可混用，按「先粘贴后文件」顺序导入。
- 纯前端改动（`panel.html`），后端 `/import` 契约不变。

## 0.8.9

### Change — 本地用量统计拆分为独立插件 token-usage-tracker(v0.1.0)

v0.8.8 把社区插件 `cap-token-usage-tracker` 合并进 workbuddy 的方向被撤回:
用量统计与 dashboard 由本项目**第三个插件** `token-usage-tracker` 独立提供
(与 workbuddy、qoderwork 并列),workbuddy 只负责产出数据。

- **移除**:`usage_stats/` 子包、`usage_stats_bridge.go`、`/usage` 页面与
  全部统计路由、`usage_stats_*` 配置项。`/v0/resource/plugins/workbuddy/*`
  只剩积分面板 `/panel`,此前的 dashboard API 404 不再出现。
- **新增共享 usage feed**(workbuddy → token-usage-tracker 的唯一数据通道):
  `publishUsage` 在转发 CPAMP 的同时,把每次请求的 `usage.Detail` 以
  NDJSON 追加写至 `<CLIProxyAPI root>/data/token-usage-feed.ndjson`(默认),
  打开即写即关(O_APPEND),超过 128MB 自动截断轮转。之所以不用共享 bbolt
  库:两个长驻进程无法同时持有 bbolt 排它文件锁。
- **新配置项**(`config_yaml`,均可选):
  - `usage_feed_enabled`(boolean,默认 true)
  - `usage_feed_path`(string,默认 `<CLIProxyAPI root>/data/token-usage-feed.ndjson`;需与 token-usage-tracker 的 `usage_feed_path` 一致)
- **配套插件**:安装 `token-usage-tracker` v0.1.0 后,在插件商店打开其
  dashboard("Token 用量" 菜单,`/v0/resource/plugins/token-usage-tracker/usage`)
  即可看到 workbuddy 账户的实时 token 消耗(轮询间隔默认 5s)。

## 0.8.8

### Feature — 本地 Token 用量统计(合并 cap-token-usage-tracker)

把社区插件 `cap-token-usage-tracker`(AITNR)合并进 workbuddy,解决"插件
executor 请求宿主 UsagePlugin 广播为空、独立 token 统计插件检测不到消耗"
的根因问题。

- **数据源改造**:统计不再依赖宿主 `UsagePlugin` 广播(插件 executor 适配器
  不发布 usage,广播队列恒为空),改为 workbuddy 执行链路内部采集——
  `usage.go` 的 `publishUsage`(非流式/流式全部请求的汇聚点)在转发 CPAMP
  的同时,把同一份 `usage.Detail` 写入本地 bbolt 库(`usage_stats` 子包,
  actor 异步落盘,256 缓冲,不阻塞热路径)。
- **新子包 `usage_stats/`**:移植 tracker 的存储/聚合/解码模块(usage、
  aggregate、persistence、cost、pricing、modelsdev、exchange_rate、config、
  preferences、dashboard、request_log、compression、handover + 4 语言
  locales)。裁剪:full-mode 管理密钥会话、API Key 加密/指纹、
  authRuntimeLookup 身份解析(改为直接用 auth_index=UID)。
- **新配置项**(`config_yaml`,均可选,默认开箱即用):
  - `usage_stats_enabled`(boolean,默认 true)
  - `usage_stats_path`(string,默认 `<CLIProxyAPI root>/data/usage-stats.db`)
  - `usage_retention_days`(integer,1-3650,默认 365)
  - `usage_flush_interval`(string,1s-1h,默认 5s)
  - `usage_flush_max_records`(integer,1-1000000,默认 100)
- **新页面**:`/v0/resource/plugins/workbuddy/usage`(菜单 "Token 用量"),
  与积分面板 `/panel` 并存。读接口(统计/趋势/分组/请求/成本/价格/偏好/
  汇率)走 resource 路由,写接口(价格、重置)走 management 路由,纳入既有
  `management_key` 鉴权/限流门。
- **降级语义**:统计库打开失败仅禁用本地统计,chat 与 CPAMP 上报不受影响。
- **测试**:新增 `usage_stats` 冒烟测试(bridge 调用链黑盒回归);
  主包与子包全量测试通过。

## 0.8.7

### Change — `session` is now the default scheduler mode

- `scheduler_mode` 默认值从 `off` 改为 `session`:多账户部署开箱即用按会话
  轮询(同一会话 1h 粘性同一账户,不同会话分散)。单账户无感知。
- `usage_config.go` — `configure()` 未配置 `scheduler_mode`(或值非法)时
  回落到 `session`;`scheduler.go` 全局初值同步。
- `main.go` — ConfigField 枚举顺序与描述更新(session 标注 DEFAULT)。
- 行为变化提示:默认不再 defer 给 CPA 内置调度。若想完全交给内置调度,
  需显式配置 `scheduler_mode: off`。

## 0.8.6

### Feature — per-conversation account routing (`scheduler_mode: session`)

多账户会话级轮询:同一会话 1 小时内粘性绑定同一账户,不同会话轮询分配
不同账户,避免所有流量压在一个面板选中账户上。

- `session_auth.go` (new) — 会话粘性路由核心:
  - `sessionKey → {AuthID, ExpiresAt}` 映射,默认 1h TTL,`RWMutex` 保护,
    后台 janitor 每 5 分钟清理过期绑定;
  - 会话键提取优先级(仅用 scheduler.pick 请求 Options 中宿主可见信号):
    `execution_session_id`(显式执行会话) > 客户端会话头
    (`X-Claude-Code-Session-Id` / `Session-Id` / `Session_id` /
    `X-Session-ID` / `X-Session-Affinity` / `X-Client-Request-Id`) >
    `derived_session_id`(宿主从会话根派生的稳定哈希);
  - 分配策略:未绑定账户优先 → 全绑定后轮询取模;绑定过期或账户被
    禁用/耗尽时自动重分配;所有账户不可用时保留现有 pin;
  - 无会话标识的请求回落面板选中账户(与 `credits` 模式行为一致)。
- `scheduler.go` — `handleSchedulerPick` 支持 `schedulerModeSession` 分支;
  新增 `schedulerModeSession = "session"` 常量。
- `usage_config.go` — `configure()` 解析 `scheduler_mode: session`。
- `main.go` — `scheduler_mode` ConfigField 枚举增加 `session` 并更新说明。
- `panel.go` — `/accounts` 响应新增 `scheduler_mode` 字段(面板可感知当前
  路由模式)。
- `session_auth_test.go` (new) — 12 个用例:会话键提取优先级、同会话粘性、
  异会话均匀分配、TTL 过期释放复用、账户耗尽重分配、无会话回落面板、
  全耗尽保 pin、完整 `handleSchedulerPick` 链路。

## 0.8.2

### Concurrency + lifecycle hardening

- `lifecycle.go` — P0-2: `reconcileOneAccount` now routes credits fetch
  through `cachedAccountDetails(force=true)` so singleflight serializes
  concurrent writers, eliminating a Load→Store race that could clobber
  newer plan/checkin values.
- `lifecycle.go` — P1-4: Global `lifecycleDelete` now requires a second
  `fetchUserResource` confirmation before deleting. Prevents transient 402
  from irreversibly removing an account.
- `checkin.go` — P1-5: after a successful checkin the credits cache is
  refreshed immediately (was only updating the checkin field). Panel now
  shows updated balance without waiting for the async reconcile pass.
- `cache.go` — P1-1 documented trade-off: force=true callers still join
  singleflight (skipping would re-introduce P0-2).
- `main.go` — P0-5: `scheduler_mode` ConfigField description now warns that
  `off + lifecycle_auto=false` leaves exhausted accounts routable.

## 0.8.1

### Bug fixes + compliance polish

- `keepalive.go` (new) — daily 22:00 access-token refresh to prevent Keycloak
  offline-session expiry; reuses `schedulerLoop`, routes via `host.http.do`,
  uses CPA native `disabled` field for session-dead auths.
- `models.go` — fix `filterExcludedModels` slice aliasing that corrupted
  `dynamicModelsCache` (P0).
- `billing.go` — route all billing API calls through `hostHTTPDo` (was missed
  in v0.7.0); improve "parse failed" error to include a redacted body snippet.
- `checkin.go` — avoid double `fetchCheckinStatus` in classify already-branch.
- `billing.go` — `performCheckinCall` now sets `success=true` as bool to avoid
  downstream type-mismatch when upstream returns a string.
- `host_auth.go` — fresh slice in `hostAuthList` to avoid aliasing RPC response.
- `oauth.go` — route `handleRefreshAuth` via `hostHTTPDo` (last path still on
  `sharedHTTPClient()`); make OAuth error messages actionable.

## 0.8.0

### Refactor — community-grade file layout

完成 v0.7.0 合规改造后的代码组织大重构，把两个超大主档拆成单一职责的
小文件，对齐 CPA 原生 plugin 案例的"一个能力一个文件"原则。

**File splits (main.go 2940 → 809, management.go 2263 → 349, lifecycle.go 980 → 535)：**

- `redact.go` (49) — redactSecrets + 4 个 regex + truncate
- `usage.go` (242) — handleUsage + publishUsage + forwardUsageToCPAMP + sseUsageCollector
- `payload.go` (469) — prepareUpstreamBody + 4 个 InPlace mutator + 4 个 legacy 包装
- `stream.go` (452) — streamEmit/Close + pumpUpstreamStream + collectUpstreamStream + aggregate*
- `models.go` (443) — callModelsAPI + fetchDynamicModels + resolveUpstreamModel + alias 反解
- `oauth.go` (240) — handleStartLogin/PollLogin/RefreshAuth + newLoginClient + doJSON
- `host_bridge.go` (388) — hostHTTPDo/DoStream/Read/Close + hostStreamReader + Direct fallbacks
- `billing.go` (486) — billing API + fetch* + perform* + JSON helpers
- `cache.go` (183) — accountCache + accountDetailFlight singleflight + prune
- `host_auth.go` (73) — hostAuthList/Get/GetBundle (host auth-store RPC)
- `usage_config.go` (202) — configure + resolveUsageReport + probe* + config vars
- `checkin.go` (515) — handleManualCheckin + runAutoCheckin + schedulerLoop + classify/execute/summarize
- `credits_handler.go` (285) — handleImportAuth/CheckinConfig/ClaimTrial/SelectAuth/CreditsQuery
- `panel.go` (266) — buildDashboardEx + summarizeCredits + servePanel + panelHTML
- `policy.go` (188) — lifecycleAction decisions + displayNote + labelForAuth
- `authfile.go` (299) — authFileNameFor/sanitizeUIDForFileName/hostAuthPersist/deleteAuth + path safety

**保留的小文件**：`scheduler.go` (138)、`active_auth.go` (158) — 本来就够小。

**文档（社区标准）：**

- `README.md` — 英文版，Features / Quickstart / Configuration / Lifecycle / Development / License
- `README_CN.md` — 中文版
- `LICENSE` — MIT
- `Makefile` — build / test / lint / clean / release / tag 目标
- `.gitignore` — 忽略 `*.so` / `*.h` / `bin/` / `dist/`
- `docs/architecture.md` — 模块图 + 数据流 + 关键设计决策 + 与 CPA 的集成点
- `docs/development.md` — 本地构建 / 测试 / 调试 / 发布流程
- `docs/definition-of-done.md` — v0.8.0 验收标准（量化可测）

### Lint / style

- `gofmt -l .` → 0 files
- `go vet ./...` → 0 issues
- `gocritic check ./...` → 0 issues（修复 policy.go 的 ifElseChain）
- `staticcheck` 真实代码问题 0（工具链版本噪音已过滤）

### Bug Fixes (carried over from v0.6.31 / v0.7.0)

本次重构完整保留了之前所有 bug 修复：
- UID 路径穿越白名单（authfile.go sanitizeUIDForFileName）
- refresh_token 不再泄露到 chat 上游（main.go backendHeaders）
- invalidateAccountCredits 数据竞争修复（值拷贝）
- handleManualCheckin early-already merge（不丢 credits/plan）
- configure 嵌套锁修复（parse-then-lock）
- scheduler_mode off 接通（handleSchedulerPick 读取配置）
- deleteAuth 调 clearActiveAuthIfMatch
- runAutoCheckin 串行改并发（sem=4）
- cachedAccountDetails singleflight
- panel.html XSS 修复（addEventListener + dataset）
- panel.html CSRF（fetch credentials:omit）
- redactSecrets 裸 JWT 兜底
- pumpUpstreamStream context cancel
- out[:0] 共享底层数组改新 slice
- 热路径 4 次 JSON 序列化合并为 1 次
- 冒泡排序改 sort.Slice
- usageReportConfigured/buildDashboard 死代码删除
- handleManualCheckin 三段拆分（classify/execute/summarize）
- management BasePath 缓存（register 时读取宿主注入）

### Tests

- 115/115 tests pass (`go test -race`)
- 新增 `TestSchedulerPick_OffMode_Defers` 覆盖 scheduler_mode=off 行为

## 0.7.0

### Compliance — CPA native patterns
本次大版本把「自建通道」全部替换为 CPA 官方提供的 RPC / 能力接口，
对齐 `sdk/pluginapi` 的设计意图。生产路径 100% 走宿主桥接，插件不再
绕过宿主审计 / request-log / transport policy。

- **所有上游 HTTP 调用走 `host.http.do` / `host.http.do_stream`**：
  - `models API`、`billing API`、`usage 上报`、`chat completions`（流式 + 非流式）
    全部从 `sharedHTTPClient().Do` 切到 `hostHTTPDo` / `hostHTTPDoStream`。
  - 宿主 request-log 现在能捕获插件的出站请求和原始响应（之前完全看不到）。
  - 宿主 transport policy（proxy、超时、连接池）对插件上游调用生效。
  - `sharedHTTPClient` 降级为 fallback 专用：仅当宿主桥不可用（单元测试 /
    老版本 CPA）时使用。新代码直接调用 `sharedHTTPClient` 视为合规 bug。
- **`hostStreamReader` 适配层**：把宿主桥的 32KB 任意字节块适配为 `io.Reader`，
  `bufio.Scanner` 的 SSE 行切分逻辑不变，pump / collect / aggregate 全部透明迁移。
- **`UsagePlugin` 能力声明 + `handleUsage` RPC handler**：
  - 注册能力 `usage_plugin: true`，宿主每次请求完成后会把规范化的
    `pluginapi.UsageRecord` 推送给插件。
  - 插件在 `handleUsage` 里把 record 转发到 CPAMP，与宿主 `DefaultManager`
    的记录并行，不再重复也不遗漏。
  - 旧路径 `publishUsage` 保留向后兼容（老版本 CPA 没接 UsagePlugin 时仍可
    上报），新路径 `handleUsage` 同步触发，CPAMP 侧基于 (timestamp + auth +
    model + total_tokens) 幂等去重。
- **`reportUsageToCPAMP` 重命名为 `forwardUsageToCPAMP` 并走 host.http.do**：
  CPAMP 上报自身也走宿主桥，宿主能看到插件的运维流量。

### Architecture notes
- `hostBridgeAvailable()` 检查 `hostAPI.call` 是否为 nil，统一决定是否
  fallback。生产环境永远为 true，单元测试永远为 false（无宿主）。
- 所有 `*Direct` 函数仅服务测试；生产路径不经过。
- 宿主侧 `sanitizePluginRequest` 会把 `ExecutorRequest.HTTPClient` 置 nil
  （跨 c-shared 边界接口无法传输），所以**插件不可能用宿主注入的
  HTTPClient**——`host.http.*` RPC 是 c-shared 插件访问宿主 transport 的
  唯一合规方式，本版本全部采用。

## 0.6.31

### Security
- **UID 路径穿越修复**：`authFileNameFor` 新增 `sanitizeUIDForFileName` 白名单
  （`[^a-zA-Z0-9_-]+` → `_`、长度 ≤64、拒绝 `.`/`..`），导入凭证的
  `workbuddy-<uid>.json` 不再可能被 `../` 注入到任意路径。
- **refresh_token 停止泄露到 chat 上游**：`backendHeaders` 移除
  `X-Refresh-Token`。refresh_token 是长期凭证，只在 refresh 端点用；之前每次
  chat completion 都附带它，上游日志一旦记录请求头即等同账号被盗。
- **插件层 management 鉴权 + 限流**：`handleManagement` 入口对所有 POST /
  写端点新增插件层防护：constant-time Bearer 比对（`crypto/subtle`），
  per-IP token-bucket 限流（容量 5、每 6s 1 个）。配置方式：
  `config_yaml management_key:` 或 env `WB_MANAGEMENT_KEY`。空则保持
  历史行为（仅依赖宿主鉴权）。
- **panel.html XSS 修复**：4 处 `onclick="...('${esc(auth_index)}',this)"`
  改为 `data-action` + `data-auth-index` + `addEventListener`。`esc()` 只
  转义 HTML 不防 JS 字符串上下文注入。
- **panel.html CSRF 缓解**：`fetch` 显式 `credentials:'omit'`，面板纯靠
  Authorization Bearer，不再隐式带 cookie。
- **redactSecrets 兜底裸 JWT**：新增 `redactREJWTLoose` 正则，匹配不带
  `Bearer` 前缀、`access_token` key 的 `eyJ…` 两段/三段 JWT。

### Bug Fixes
- `invalidateAccountCredits` 数据竞争：直接改 sync.Map 共享 entry 的字段
  （`e.credits = nil`），并发 dashboard / reconcile / chat 后置 invalidate
  会拿到撕裂状态。改为 `fresh := *e; Store(&fresh)` 值拷贝，与其他 4 处
  写法一致。
- `handleManualCheckin` "early already" 路径丢 credits/plan：直接构造
  `accountCacheEntry{checkin: ci}` 覆盖整个 entry，签到后面板积分消失。
  改为 merge prev 的 credits/plan。
- `configure` 嵌套锁：在 `checkinAutoMu` 内嵌套获取 `lifecycleAutoMu` /
  `schedulerModeMu`，未来加反向获取路径即死锁。改为两阶段：无锁解析到
  局部变量，再分别单锁写入。
- `scheduler_mode: off` 配置断链：configure 解析但 `handleSchedulerPick`
  从不读取，"off" 实际表现为 "credits"。现在 off 正确 defer 给内置 scheduler。
- 删除 Global 账号后 `activeAuthID` 残留指向已删 ID：`deleteAuth` 两个成功
  路径现在都调 `clearActiveAuthIfMatch(authID)`。
- `runAutoCheckin` 重复 `fetchCheckinStatus` + 变量 shadow：原代码内层
  `ci` shadow 外层，且第二次调用与第一次状态可能不一致。改为单次调用，
  签到成功才 refresh。
- `out[:0]` 共享底层数组：`filtered := out[:0]` 复用底层数组在 range 中
  写入，改为 `make([]wbAccount, 0, len(out))`。
- `pumpUpstreamStream` 无 context：`http.NewRequest` 无 context，客户端
  断开后 goroutine 一直读到 120s 超时。改为 `NewRequestWithContext` +
  cancel 传入 pump，所有退出路径释放。

### Performance
- **热路径 4 次 JSON 序列化合并为 1 次**：新增 `prepareUpstreamBody` 统一
  `forceStreamBody` + `normalizeToolsForUpstream` + `rewriteSystemForUpstream`
  + `ensureSystemMessage` + `rewriteModelInBody`，单次 unmarshal + 单次
  marshal。每次 chat completion 省 4-5 个 JSON 往返。
- **`runAutoCheckin` 串行改并发**：抽出 `processAutoCheckinAccount`，主循环
  `sem=4` 并发。N 账号从 3N 串行 HTTP 降到并发 4 路。
- **`cachedAccountDetails` 加 singleflight**：per-authID `sync.Map` + done
  channel。并发 dashboard / reconcile 对同一账号只跑 1 次上游 fetch，
  其他 goroutine 等结果，消除 6x upstream QPS + last-writer-wins。
- **冒泡排序改 sort.Slice**：`pruneAccountCacheSoftCap` 从 O(n²) 降到 O(n log n)。

### Refactor
- **handleManualCheckin 273 行拆分**：`classifyCheckinTargets` /
  `executeCheckinBatch` / `summarizeCheckinResults` 三段独立函数，各自
  单一职责，便于单测。
- **management BasePath 不再硬编码**：register 时缓存宿主注入的 BasePath，
  handleManagement 用 cached 值。宿主未来版本化路径不会失效。
- 死代码清理：删 `upstreamBase` legacy 常量、`usageReportConfigured` 无人
  调用、`buildDashboard` 包装函数。

### Tests
- 新增 `TestSchedulerPick_OffMode_Defers` 覆盖 scheduler_mode=off 行为。
- 全套 115 tests + `-race` 通过。

## 0.6.29

### Fixed
- 修复签到后按钮不变"已签到"、套餐标记丢失的问题
  根因：handleManualCheckin/runAutoCheckin/handleClaimTrial 在签到/领取成功后
  accountCache.Delete(f.ID) 把 cache 清了，light load 时 checkin/plan 是 nil。
  handleCreditsQuery 的 cache merge 逻辑从 prev.plan（空）取值而不是用刚获取的
  fetchPaymentType(sa) 结果，导致 plan 在 light load 后丢失。
  修复：签到/领取成功后把 checkinSummary 存回 cache 而不是删除；
  handleCreditsQuery cache merge 用刚获取的 plan；runAutoCheckin/handleClaimTrial
  改为 invalidate credits（置 nil）而不是删除整个 cache entry。

## 0.6.28

### Fixed
- 修复面板选中卡片与实际路由账号不一致的根本问题
  根因：activeAuthID 存的是 auth.Index（运行时 SHA256 hash），但 scheduler
  的 SchedulerAuthCandidate.ID 是 auth.ID（持久化 UUID），两者永远不匹配，
  导致 pickActiveAuth 永远走 fallback 选第一个，面板显示选中第一个但实际
  路由到别的账号。同时 cachedCreditsScore 用 auth.ID 查 accountCache（key
  是 auth.Index）也查不到，exhausted 判断也坏了。
  修复：全链路统一用 auth.ID — activeAuthID、accountCache key、
  lifecycleState key、面板 selected 判断、/select API 返回值全部改用
  auth.ID。lifecycle 函数（reconcileOneAccount/disableAuth/reenableAuth/
  deleteAuth/syncAuthNote）加 authID 参数，resolveAuthIndex 改为
  resolveAuthIndexAndID 同时返回 index+ID。
- 修复首次加载面板时选中耗尽账号的问题
  首次 GET /accounts 不拉 credits（fetchCredits=false），所有卡片
  Exhausted=false，ensureDefaultActiveAuth 选第一个。lazyLoadCredits
  异步获取积分后发现第一个已耗尽，但选中状态不会更新。
  修复：lazyLoadCredits 全部完成后前端静默再拉一次 /accounts（此时
  cache 已有 credits，light load 能拿到正确 exhausted 和 selected），
  重新渲染卡片。

## 0.6.27

### Fixed
- ensureDefaultActiveAuth 也检查 Exhausted：面板刷新时选中账号已耗尽会同步切换
  修复 scheduler.pick 切了但面板 ensureDefaultActiveAuth 又选回去的 race
  现在 pickActiveAuth 和 ensureDefaultActiveAuth 用同一套规则，选中状态不会漂移

## 0.6.26

### Fixed
- 选中账号积分耗尽时自动切换到第一个可用账号，并同步更新选中状态
  全部耗尽时留在当前账号不 flip-flop
  修复 v0.6.25 过度 sticky 导致耗尽后一直报错的问题

## 0.6.25

### Fixed
- 选中账号 sticky：scheduler 不会因缓存过期/积分耗尽自动切换到别的账号
  只有 host 把选中账号从候选列表移除（disabled/deleted）才切换
  修复面板显示选中A但实际路由到B、静默消耗积分的问题

## 0.6.24

### Fixed
- model.static / model.for_auth 现在尊重 CPA 的 oauth-excluded-models 配置
  在 config.yaml 的 oauth-excluded-models.workbuddy 里列出的模型不再出现在 /models

## 0.6.23

### Fixed
- usage import URL 自动探测：先试 127.0.0.1:18317（裸机/Docker host），再试 Docker 服务名 cpa-manager-plus:18317
  不再写死 Docker 服务名，裸机安装也能自动找到 CPAMP

## 0.6.22

### Fixed
- ExecutorModelScope 改为 OAuth：插件只处理 workbuddy auth 绑定的模型
  不再拦截其他 openai-compatible 供应商的同名裸模型（如 deepseek-v4-flash、glm-5.2）
  修复启用 workbuddy 后自定义供应商模型请求不进监控的问题

## 0.6.21

### Fixed
- 积分懒加载改为并发：所有卡片同时请求，不再逐个排队

## 0.6.20

### Fixed
- 懒加载积分时同时拉取 plan（套餐类型），修复 plan 徽章显示「-」不更新

## 0.6.19

### Added
- 每张卡片新增「刷新」按钮：单独查询积分并即时更新该卡

## 0.6.18

### Added
- 积分懒加载：进页面先渲染骨架卡（加载中…），逐卡异步拉积分，失败自动重试一次
- 后端 `/accounts` 默认不再并发拉所有账号 credits（避免上游 500）
- `/credits?auth_index=` 单账号查询返回完整字段（region/exhausted/trial_claimed）

### Fixed
- 缓存有效时仍返回缓存的 credits，不再触发上游请求

## 0.6.17

### Fixed
- 流式路径也强制 `stream:true`：WorkBuddy API 现仅支持 stream 模式，`stream:false` 会报 "Non-stream chat request is currently not supported"

## 0.6.16

### Fixed
- 夜间模式：用量汇总卡与账号卡统一 `--card` 底色；内部指标格改用 `--surface`，避免汇总卡看起来更深/发黑

## 0.6.15

### Added
- 面板「选用」账号：默认第一张可用卡；选中卡决定 CN/Global 路由（读 domain，不解码 JWT）
- 选中账号耗尽/禁用/消失时随机切换下一张可用卡并记住

### Changed
- scheduler.pick 改为始终跟随 active 选中账号（不再依赖 credits 排行模式）

## 0.6.14

### Fixed
- Global 账号聊天 401/400 修复：JWT iss=workbuddy.ai 必须走 www.workbuddy.ai 端点（copilot.tencent.com 会对 Global token 返回 401）
- Global 请求自动注入 system message（www.workbuddy.ai 对 user-only 请求返回 code 11101）
- token 刷新和 models 发现也走域名感知端点

## 0.6.13

### Changed
- 请求监控 key 自动探测：config → env（CPAMP_ADMIN_KEY/USAGE_REPORT_KEY）→ docker secret `/run/secrets/cpamp_admin_key`，无需手写 usage_report_key

## 0.6.12

### Changed
- 删除无效 `usage.PublishRecord` 路径，请求监控仅走 CPAMP `/v0/management/usage/import`

## 0.6.11

### Fixed
- **请求监控**：c-shared 隔离导致 `usage.PublishRecord` 进不了宿主 redisqueue；改为异步 POST CPA-Manager-Plus `/v0/management/usage/import`（`usage_report_url`/`usage_report_key`）
- 补全 ExecutorType/AuthType/Source；配置字段暴露于管理面板

## 0.6.10

### Fixed
- **批量签到先过滤再操作**：Global 不参与；今日已签跳过；仅对 CN 未签账号调用 daily-checkin
- 返回 `summary{success,already,skipped_global,fail,eligible}`，面板文案不再把 Global/已签当失败
- 分类/签到并发（限流），降低「全部签到」卡到 502 context canceled

## 0.6.9

### Changed
- **Panel theme adaptive**: CSS variables now default to light (paper) theme; `[data-theme="white"]` and `[data-theme="dark"]` overrides align with CPA management panel tokens. Embedded iframe mirrors parent `data-theme` via MutationObserver; standalone page follows `prefers-color-scheme`. All hardcoded dark colors (toast, modal, input, buttons) replaced with theme-aware CSS variables.

## 0.6.3

### Fixed
- Auth identity: parse/refresh leave ID empty; regression tests (A-01)
- Stream pump: emit failure is failed usage; defer streamClose (A-06)
- No dual-write after host.auth.save (A-15)
- Scheduler skips host-disabled candidates (A-04)
- Global delete reconstructs path via peer auth dir (A-07)
- Panel IP ban wait parses upstream window (A-08)
- accountCache concurrent errs race + soft cap (A-02)
- Dashboard single host.auth.get per row (A-05)
- Instant check-in/trial button state (panel)

## 0.6.2

### Fixed
- **Credits look frozen after chat**: cache TTL 5m→45s; invalidate cache after successful chat (stream + non-stream)
- **Spend math**: package used = cycle size−remain; account total_size from package sizes; TotalDosage treated as capacity pool (not consumption)
- **Check-in packs inflate "available"**: UI labels 可用/已用/额度池 so grant vs spend is visible; note shows 余/已用/池

## 0.6.1

### Added
- WorkBuddy panel **用量汇总**：筛选范围内 剩余/已用/总量/占比 + 进度条；全部视图附 CN/Global 分项
- Dashboard API `summary` 字段：`total_remain` / `total_used` / 分区域统计

### Notes
- CPAMP Auth 页进度条仅支持内置 `codex/claude/kimi/xai/antigravity`（`QUOTA_PROVIDER_TYPES` 白名单）；workbuddy 无法靠 `note` 注入进度条，完整用量看插件面板

## 0.6.0

### Added
- **Credit lifecycle** (plugin-only, no CPA/CPAMP source changes):
  - CN exhausted → write auth file `disabled:true` (host skips scheduling)
  - Global exhausted → **delete** auth file (`os.Remove` on path from `host.auth.get`)
  - CN disabled + credits return (after check-in / refresh) → `disabled:false`
  - Executor hard credit errors → async reconcile; pure 429 does not delete Global
  - Unknown credits → no-op (safe default)
- Auth file **note** / **label** enrichment: `CN · 余 x · …` / `Global · …` / 已禁用
- Panel: CN/Global filter tags + counts; disabled badge; lifecycle toast on refresh
- Panel: management-key discipline to avoid CPA IP ban (no request without key; 401/403 backoff)
- Config field `lifecycle_auto` (default true)

### Changed
- Scheduled tick **no longer auto-claims Global trial** (one-shot; manual `/trial` / panel only)
- Tick = CN check-in (if `checkin_auto`) + lifecycle reconcile for all regions
- Import/save writes top-level `type`/`logo`/`note`/`disabled` with nested auth/account
- Force dashboard refresh runs lifecycle and may drop deleted Global rows

### Notes (CPAMP Auth page)
- Filter letter **「W」** / brand typeBadge colors cannot be fixed from the plugin (frontend static icon table)
- Plugin sets `Metadata.logo` + registration Logo; Auth cards show **note** for region/credits summary
- Full UX: WorkBuddy side panel

## 0.5.0

### Added
- International (Global) WorkBuddy account support (`www.workbuddy.ai` domain)
- Domain-aware billing API routing: CN accounts → `codebuddy.cn`, Global → `workbuddy.ai`
- Expert trial pack claim API: `POST /plugins/workbuddy/trial` (Global only, one-time 250 credits / 14 days)
- Panel region badges: light green `CN` (daily checkin) + light orange `Global` (expert trial)
- "全部领取" batch claim button for Global accounts
- Auto-scheduler region branch: CN → daily checkin, Global → claim expert trial if unclaimed
- `wbAccount.region` and `wbAccount.trial_claimed` fields in accounts API response
- `hasTrialPack()` helper detects trial pack from `get-user-resource` packages

### Changed
- `billingBase` selection is now domain-driven via `billingBaseFor(sa)`
- `backendHeaders` Origin/Referer dynamically set per account domain via `originRefererFor(sa)`
- Panel card buttons: CN → 签到, Global → 领取专家加油包 / 已领取
- "全部签到" button only triggers CN accounts (Global accounts are skipped with a message)
- `runAutoCheckin` branches by region: CN daily checkin, Global trial claim

## 0.4.3

### Changed
- Panel import modal: white surface + dark text for readable contrast (was dark-on-dark)

## 0.4.2

### Changed
- Panel: credential import is a toolbar button (left of 刷新数据) opening a modal, instead of an always-visible card

## 0.4.1

### Added
- Panel **耗尽** badge + `exhausted` field on accounts API (shared with scheduler)
- Credential **import** API `POST /plugins/workbuddy/import` + panel paste UI
- Per-account check-in lock (multi-tab safe)
- `executor.count_tokens` stub (`input_tokens:0` — upstream has no API)
- LICENSE (MIT), VERSION file, GitHub Actions multi-arch release workflow

### Changed
- SSE cleanChunk strips empty `extra_fields` / `refusal` / `reasoning_content`
- Scheduler credits mode prefers non-exhausted accounts first

## 0.4.0

### Added
- CPA **Scheduler** capability with `scheduler_mode`: `off` (default) | `credits`
- Credits-aware multi-account pick using panel credit cache

## 0.3.18

### Fixed
- ConfigFields use SDK `ConfigFieldType*` constants

## 0.3.17

### Fixed
- `FrontendAuthProvider` set false; remove dead frontend-auth handlers

## 0.3.16

### Fixed
- Panel refresh toast + busy feedback

## 0.3.15

### Fixed
- Normalize OpenAI object `tool_choice` for CodeBuddy upstream
